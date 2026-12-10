package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/kouleen/dock-hive/internal/model"
)

// 面板内 YAML 编辑的文件传输不走 SFTP 协议（避免引入 pkg/sftp 等新依赖），
// 而是复用既有 SSH 命令通道：内容在面板侧 base64 编码后分块经 printf|base64 -d 落临时文件，
// 再走「备份原文件 → mv 原子替换 → 回读校验」的安全写入流程。
const (
	// maxComposeFileSize 单个 compose 文件允许编辑/上传的字节上限（1 MiB）。
	// compose 编排文件通常仅数 KB，上限用于防止误传大文件把 SSH 会话拖垮。
	maxComposeFileSize = 1 << 20
	// base64ChunkChars 单条命令承载的 base64 字符数，远低于 Linux 单参数 MAX_ARG_STRLEN（128KB），
	// 大文件自动拆成多条追加命令，每条都是独立 SSH 会话、失败可整体中止并清理临时文件。
	base64ChunkChars = 20000
	// backupTimeLayout 备份文件名时间戳布局，便于人工按时间排序找回。
	backupTimeLayout = "20060102-150405"
)

// ComposeFileView 从节点读回的 compose 文件内容。
type ComposeFileView struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Size    int    `json:"size"`
}

// ComposeFileInput 保存 compose 文件入参：Path 为节点绝对路径，Content 为 UTF-8 文本。
type ComposeFileInput struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// ComposeFileWriteResult 一次安全写入的结果，BackupPath 仅在覆盖既有文件时非空。
type ComposeFileWriteResult struct {
	Path       string `json:"path"`
	Size       int    `json:"size"`
	Created    bool   `json:"created"`
	BackupPath string `json:"backup_path,omitempty"`
}

// maxDirEntries 单次目录列举返回的条目上限，防止巨型目录（如 /usr/lib）把响应体撑爆；
// 超出部分截断，compose 工作目录通常只有十几个文件，正常使用不会触达。
const maxDirEntries = 500

// DirEntry 节点目录下的一个条目（文件或子目录），Path 已拼为绝对路径供前端直接选用。
type DirEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
}

// chunkEncoded 把 base64 字符串按固定字符数切块；size 非正时回退默认块大小。
// 纯函数，切片边界用例可离线断言。
func chunkEncoded(encoded string, size int) []string {
	if size <= 0 {
		size = base64ChunkChars
	}
	if encoded == "" {
		return nil
	}
	chunks := make([]string, 0, (len(encoded)+size-1)/size)
	for len(encoded) > 0 {
		end := size
		if end > len(encoded) {
			end = len(encoded)
		}
		chunks = append(chunks, encoded[:end])
		encoded = encoded[end:]
	}
	return chunks
}

// buildReadFileCommand 构造远端读文件命令：stdout 输出 base64 文本，规避二进制/特殊字符传输问题。
func buildReadFileCommand(file string) string {
	return "base64 " + shellQuote(file)
}

// buildDecodeChunkCommand 把一段 base64 解码写入目标；append=false 用 > 建/截断文件，true 用 >> 追加。
// chunk 只含 base64 字母表，仍统一经 shellQuote 包裹做纵深防御。
func buildDecodeChunkCommand(chunk, target string, append bool) string {
	redir := ">"
	if append {
		redir = ">>"
	}
	return "printf '%s' " + shellQuote(chunk) + " | base64 -d " + redir + " " + shellQuote(target)
}

// buildMkdirCommand 递归创建父目录，已存在时静默成功。
func buildMkdirCommand(dir string) string {
	return "mkdir -p " + shellQuote(dir)
}

// buildFileExistsCommand 探测普通文件是否存在；不存在时 test 返回非零退出码。
func buildFileExistsCommand(file string) string {
	return "test -f " + shellQuote(file)
}

// buildCopyCommand 保留权限/时间戳复制，用于写入前备份与失败回滚。
func buildCopyCommand(src, dst string) string {
	return "cp -p " + shellQuote(src) + " " + shellQuote(dst)
}

// buildMoveCommand 同目录内 mv 是原子替换，避免半成品文件被 compose 读到。
func buildMoveCommand(src, dst string) string {
	return "mv -f " + shellQuote(src) + " " + shellQuote(dst)
}

// buildRemoveCommand 清理临时文件。
func buildRemoveCommand(file string) string {
	return "rm -f " + shellQuote(file)
}

// buildListDirCommand 构造远端目录列举命令：
// -1 单列输出、-a 包含隐藏文件（.env 必须可见）、-p 给目录名追加 / 后缀；
// 结果管道给 base64，文件名里的空格/中文/特殊字符不会破坏行解析。
func buildListDirCommand(dir string) string {
	return "ls -1Ap " + shellQuote(dir) + " | base64"
}

// parseDirectoryListing 纯函数：解析 ls -1Ap 的 base64 输出为条目列表。
// 行尾 / 判定目录；. 与 .. 始终过滤；条目数超过 maxDirEntries 截断。
// 输出保持 ls 的原始排序（字母序，目录不前置），不做二次重排以免与节点真实观感不一致。
func parseDirectoryListing(encoded, dir string) ([]DirEntry, error) {
	decoded, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, strings.NewReader(encoded)))
	if err != nil {
		return nil, fmt.Errorf("目录列表解码失败: %w", err)
	}
	entries := make([]DirEntry, 0)
	for _, line := range strings.Split(string(decoded), "\n") {
		if line == "" || line == "." || line == ".." {
			continue
		}
		isDir := strings.HasSuffix(line, "/")
		name := strings.TrimSuffix(line, "/")
		if name == "" || name == "." || name == ".." {
			continue
		}
		entries = append(entries, DirEntry{
			Name:  name,
			Path:  path.Join(dir, name),
			IsDir: isDir,
		})
		if len(entries) >= maxDirEntries {
			break
		}
	}
	return entries, nil
}

// backupFileName 生成备份路径：原路径 + .bak. + 可读时间戳。
func backupFileName(file string, now time.Time) string {
	return file + ".bak." + now.Format(backupTimeLayout)
}

// tempFileName 生成同目录临时文件路径，保证 mv 原子性不跨文件系统。
func tempFileName(file string, now time.Time) string {
	return file + ".dockhive-tmp-" + fmt.Sprintf("%d", now.UnixNano())
}

// parentDir 取 POSIX 绝对路径的父目录（path 包恒按正斜杠语义处理，与运行平台无关）。
func parentDir(file string) string {
	return path.Dir(file)
}

// ReadComposeFile 经 SSH 读取节点上的 compose 文件并 base64 解码为文本。
// 仅 SSH 节点可用；文件不存在等远端错误原样上抛，由 handler 返回 502 并展示 stderr。
func (s *Service) ReadComposeFile(ctx context.Context, n *model.Node, file string) (*ComposeFileView, error) {
	if n.Mode != model.NodeModeSSH {
		return nil, errors.New("当前节点非 SSH 接入，没有主机 shell 通道，不支持远端文件读写；请在 SSH 节点上使用 YAML 编辑")
	}
	if err := validateComposePath(file); err != nil {
		return nil, err
	}
	execCtx, cancel := context.WithTimeout(ctx, s.cfg.ComposeTimeout)
	defer cancel()

	out, err := s.manager.RunCommandContext(execCtx, n, buildReadFileCommand(file))
	if err != nil {
		return nil, fmt.Errorf("读取节点文件失败: %w", err)
	}
	// base64 命令默认每 76 列折行，NewDecoder 自动忽略换行符。
	decoded, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, strings.NewReader(out)))
	if err != nil {
		return nil, fmt.Errorf("节点文件内容解码失败: %w", err)
	}
	return &ComposeFileView{Path: file, Content: string(decoded), Size: len(decoded)}, nil
}

// ListNodeDirectory 经 SSH 列举节点目录的一层条目（不递归），用于新建编排项目时选择
// compose 文件与 .env。仅 SSH 节点可用；目录不存在等远端错误原样上抛由 handler 转 502。
// 只读操作不记审计。
func (s *Service) ListNodeDirectory(ctx context.Context, n *model.Node, dir string) ([]DirEntry, error) {
	if n.Mode != model.NodeModeSSH {
		return nil, errors.New("当前节点非 SSH 接入，没有主机 shell 通道，不支持目录列举；请在 SSH 节点上新建编排项目")
	}
	if err := validateComposePath(dir); err != nil {
		return nil, err
	}
	execCtx, cancel := context.WithTimeout(ctx, s.cfg.ComposeTimeout)
	defer cancel()

	out, err := s.manager.RunCommandContext(execCtx, n, buildListDirCommand(dir))
	if err != nil {
		return nil, fmt.Errorf("列举节点目录失败: %w", err)
	}
	return parseDirectoryListing(out, dir)
}

// WriteComposeFile 安全写入 compose 文件，完整时序：
//  1. 路径/大小/非空校验，mkdir -p 父目录；
//  2. base64 分块解码写入同目录临时文件；
//  3. 目标已存在则 cp -p 备份（备份失败即中止，绝不动原文件）；
//  4. mv -f 原子替换；
//  5. 回读 base64 与本地内容逐字节比对，不一致则用备份回滚并报错；
//  6. 任何中途失败都清理临时文件，不留垃圾。
func (s *Service) WriteComposeFile(ctx context.Context, n *model.Node, in ComposeFileInput) (*ComposeFileWriteResult, error) {
	if n.Mode != model.NodeModeSSH {
		return nil, errors.New("当前节点非 SSH 接入，没有主机 shell 通道，不支持远端文件写入；请在 SSH 节点上使用 YAML 编辑")
	}
	if err := validateComposePath(in.Path); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Content) == "" {
		return nil, errors.New("文件内容不能为空")
	}
	if len(in.Content) > maxComposeFileSize {
		return nil, fmt.Errorf("文件大小 %d 字节超过上限 %d 字节，请精简后再上传", len(in.Content), maxComposeFileSize)
	}

	execCtx, cancel := context.WithTimeout(ctx, s.cfg.ComposeTimeout)
	defer cancel()
	run := func(cmd string) error {
		_, err := s.manager.RunCommandContext(execCtx, n, cmd)
		return err
	}

	now := time.Now()
	tmp := tempFileName(in.Path, now)
	cleanup := func() { _ = run(buildRemoveCommand(tmp)) }

	// 1. 父目录。
	if err := run(buildMkdirCommand(parentDir(in.Path))); err != nil {
		return nil, fmt.Errorf("创建父目录失败: %w", err)
	}

	// 2. 探测目标是否已存在（test 非零退出即不存在）。
	existed := run(buildFileExistsCommand(in.Path)) == nil

	// 3. 分块写临时文件：首块 > 建/截断，后续 >> 追加。
	encoded := base64.StdEncoding.EncodeToString([]byte(in.Content))
	for i, chunk := range chunkEncoded(encoded, base64ChunkChars) {
		if err := run(buildDecodeChunkCommand(chunk, tmp, i > 0)); err != nil {
			cleanup()
			return nil, fmt.Errorf("写入临时文件第 %d 块失败: %w", i+1, err)
		}
	}

	// 4. 备份原文件；备份失败立即中止，原文件保持不动。
	backup := ""
	if existed {
		backup = backupFileName(in.Path, now)
		if err := run(buildCopyCommand(in.Path, backup)); err != nil {
			cleanup()
			return nil, fmt.Errorf("备份原文件失败，已中止写入: %w", err)
		}
	}

	// 5. 原子替换。
	if err := run(buildMoveCommand(tmp, in.Path)); err != nil {
		cleanup()
		return nil, fmt.Errorf("原子替换文件失败: %w", err)
	}

	// 6. 回读校验，不一致时尽力回滚。
	verify, err := s.ReadComposeFile(ctx, n, in.Path)
	if err != nil || verify.Content != in.Content {
		if existed {
			_ = run(buildCopyCommand(backup, in.Path))
		}
		if err == nil {
			err = errors.New("回读内容与上传内容不一致，已触发回滚")
		}
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceCompose, in.Path, "compose.file_write",
			"backup="+backup, err)
		return nil, fmt.Errorf("写入校验失败: %w", err)
	}

	result := &ComposeFileWriteResult{
		Path:       in.Path,
		Size:       len(in.Content),
		Created:    !existed,
		BackupPath: backup,
	}
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceCompose, in.Path, "compose.file_write",
		"backup="+backup, nil)
	return result, nil
}
