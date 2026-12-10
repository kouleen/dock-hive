package service

import (
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/model"
)

// newComposeOnlyService 构造不触网的 Service：下列用例全部在首个 SSH/入参校验处返回，
// 不会用到 manager/store/broker，故依赖留空即可，避免为纯校验测试搭建完整夹具。
func newComposeOnlyService() *Service {
	return New(&config.Config{}, nil, nil, nil)
}

func composeNode(name, mode string) *model.Node {
	return &model.Node{Name: name, Mode: mode}
}

// TestChunkEncoded 分块边界：空串、单块、恰好整除与末块余数。
func TestChunkEncoded(t *testing.T) {
	if got := chunkEncoded("", 10); got != nil {
		t.Fatalf("空串应返回 nil，实际 %v", got)
	}
	if got := chunkEncoded("abcdef", 0); len(got) != 1 || got[0] != "abcdef" {
		t.Fatalf("size 非正应回退默认块大小单块返回，实际 %v", got)
	}
	got := chunkEncoded("abcdefghij", 4)
	want := []string{"abcd", "efgh", "ij"}
	if len(got) != len(want) {
		t.Fatalf("块数=%d，期望 %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 块 got=%q want=%q", i, got[i], want[i])
		}
	}
	// 拼接还原必须与原文一致。
	if strings.Join(got, "") != "abcdefghij" {
		t.Fatal("分块拼接后无法还原原文")
	}
}

// TestBuildDecodeChunkCommand 首块截断、后续追加，且 chunk 与目标路径都被单引号包裹。
func TestBuildDecodeChunkCommand(t *testing.T) {
	first := buildDecodeChunkCommand("QUJD", "/opt/a/compose.yml", false)
	if !strings.Contains(first, "base64 -d > '/opt/a/compose.yml'") {
		t.Fatalf("首块应使用 > 截断写入，实际 %s", first)
	}
	if !strings.Contains(first, "printf '%s' 'QUJD'") {
		t.Fatalf("chunk 应被单引号包裹，实际 %s", first)
	}
	next := buildDecodeChunkCommand("REVG", "/opt/a/compose.yml", true)
	if !strings.Contains(next, "base64 -d >> '/opt/a/compose.yml'") {
		t.Fatalf("后续块应使用 >> 追加，实际 %s", next)
	}
}

// TestBuildReadFileCommand 读命令对路径转义，防止路径中的 shell 元字符逃逸。
func TestBuildReadFileCommand(t *testing.T) {
	cmd := buildReadFileCommand("/opt/a b/c.yml")
	if cmd != "base64 '/opt/a b/c.yml'" {
		t.Fatalf("读命令路径转义错误: %s", cmd)
	}
}

// TestFileLifecycleCommands mkdir/test/cp/mv/rm 全部对外部路径做单引号转义。
func TestFileLifecycleCommands(t *testing.T) {
	cases := map[string]string{
		buildMkdirCommand("/opt/a b"):                  "mkdir -p '/opt/a b'",
		buildFileExistsCommand("/x/c.yml"):             "test -f '/x/c.yml'",
		buildCopyCommand("/x/c.yml", "/x/c.yml.bak.1"): "cp -p '/x/c.yml' '/x/c.yml.bak.1'",
		buildMoveCommand("/x/tmp", "/x/c.yml"):         "mv -f '/x/tmp' '/x/c.yml'",
		buildRemoveCommand("/x/tmp"):                   "rm -f '/x/tmp'",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("命令构造错误:\n got=%s\nwant=%s", got, want)
		}
	}
}

// TestBackupAndTempFileName 备份名带可读时间戳，临时名带纳秒避免同秒冲突，且都在同目录。
func TestBackupAndTempFileName(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 8, 7, 123, time.UTC)
	backup := backupFileName("/opt/app/compose.yml", now)
	if backup != "/opt/app/compose.yml.bak.20261210-090807" {
		t.Fatalf("备份名错误: %s", backup)
	}
	tmp := tempFileName("/opt/app/compose.yml", now)
	if !strings.HasPrefix(tmp, "/opt/app/compose.yml.dockhive-tmp-") {
		t.Fatalf("临时文件应与目标同目录同前缀: %s", tmp)
	}
	if parentDir(tmp) != "/opt/app" {
		t.Fatalf("临时文件父目录错误: %s", parentDir(tmp))
	}
}

// TestParentDir POSIX 路径父目录解析，根目录边界不越界。
func TestParentDir(t *testing.T) {
	cases := map[string]string{
		"/opt/app/compose.yml": "/opt/app",
		"/compose.yml":         "/",
		"/":                    "/",
	}
	for in, want := range cases {
		if got := parentDir(in); got != want {
			t.Errorf("parentDir(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestWriteComposeFileValidation 不入网的入参校验：非 SSH 模式、空内容、超大内容、非法路径全部拒绝。
func TestWriteComposeFileValidation(t *testing.T) {
	s := newComposeOnlyService()
	ctx := t.Context()

	// 非 SSH 节点在任何远端调用前即被拒绝。
	tcpNode := composeNode("tcp-node", "tcp")
	if _, err := s.WriteComposeFile(ctx, tcpNode, ComposeFileInput{Path: "/a.yml", Content: "x: 1"}); err == nil {
		t.Fatal("tcp 节点应拒绝文件写入")
	}
	if _, err := s.ReadComposeFile(ctx, tcpNode, "/a.yml"); err == nil {
		t.Fatal("tcp 节点应拒绝文件读取")
	}

	sshNode := composeNode("ssh-node", "ssh")
	// 非法路径（相对路径/空/控制字符）。
	for _, bad := range []string{"", "compose.yml", "/a\nb.yml"} {
		if _, err := s.WriteComposeFile(ctx, sshNode, ComposeFileInput{Path: bad, Content: "x: 1"}); err == nil {
			t.Fatalf("非法路径 %q 应被拒绝", bad)
		}
	}
	// 空内容。
	if _, err := s.WriteComposeFile(ctx, sshNode, ComposeFileInput{Path: "/a.yml", Content: "   "}); err == nil {
		t.Fatal("空内容应被拒绝")
	}
	// 超上限内容。
	huge := strings.Repeat("a", maxComposeFileSize+1)
	if _, err := s.WriteComposeFile(ctx, sshNode, ComposeFileInput{Path: "/a.yml", Content: huge}); err == nil {
		t.Fatal("超过大小上限应被拒绝")
	}
}

// TestBuildListDirCommand 目录列举命令必须 -1Ap（单列/含隐藏/目录带斜杠）并管道 base64，路径转义。
func TestBuildListDirCommand(t *testing.T) {
	cmd := buildListDirCommand("/opt/a b")
	if cmd != "ls -1Ap '/opt/a b' | base64" {
		t.Fatalf("目录列举命令错误: %s", cmd)
	}
}

// TestParseDirectoryListing 解析 ls -1Ap 的 base64 输出：
// 隐藏 .env 必须可见、目录斜杠识别、. 与 .. 过滤、绝对路径拼接、条目上限截断。
func TestParseDirectoryListing(t *testing.T) {
	// 模拟真实 ls -1Ap：目录带尾部 /，含隐藏文件 .env 与 .env.example，含点号目录项。
	raw := strings.Join([]string{
		".", "..", ".env", ".env.example", "data/", "docker-compose.yml", "override.yaml", "readme.md",
	}, "\n")
	encoded := base64.StdEncoding.EncodeToString([]byte(raw))

	entries, err := parseDirectoryListing(encoded, "/opt/app")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	// . 与 .. 被过滤，剩余 6 条。
	if len(entries) != 6 {
		t.Fatalf("条目数=%d，期望 6（过滤 . 与 ..）", len(entries))
	}

	first := entries[0]
	if first.Name != ".env" || first.IsDir || first.Path != "/opt/app/.env" {
		t.Fatalf("隐藏 .env 解析错误: %+v", first)
	}
	// 目录项 data/ 去尾斜杠后 IsDir=true。
	var data *DirEntry
	for i := range entries {
		if entries[i].Name == "data" {
			data = &entries[i]
		}
	}
	if data == nil || !data.IsDir || data.Path != "/opt/app/data" {
		t.Fatalf("目录项识别错误: %+v", data)
	}
	// 普通文件 IsDir=false。
	var compose *DirEntry
	for i := range entries {
		if entries[i].Name == "docker-compose.yml" {
			compose = &entries[i]
		}
	}
	if compose == nil || compose.IsDir {
		t.Fatalf("compose 文件识别错误: %+v", compose)
	}
}

// TestParseDirectoryListingTruncation 条目超过 maxDirEntries 时截断，避免巨型目录撑爆响应。
func TestParseDirectoryListingTruncation(t *testing.T) {
	lines := make([]string, 0, maxDirEntries+10)
	for i := 0; i < maxDirEntries+10; i++ {
		lines = append(lines, "f"+strconv.Itoa(i)+".log")
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(strings.Join(lines, "\n")))
	entries, err := parseDirectoryListing(encoded, "/var/log")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(entries) != maxDirEntries {
		t.Fatalf("应截断到 %d 条，实际 %d", maxDirEntries, len(entries))
	}
}

// TestParseDirectoryListingBadBase64 非法 base64 输入返回错误而非 panic/空切片伪装成功。
func TestParseDirectoryListingBadBase64(t *testing.T) {
	if _, err := parseDirectoryListing("!!!not-base64!!!", "/x"); err == nil {
		t.Fatal("非法 base64 应返回解码错误")
	}
}

// TestListNodeDirectoryValidation 目录列举的通道与路径校验，不触网。
func TestListNodeDirectoryValidation(t *testing.T) {
	s := newComposeOnlyService()
	ctx := t.Context()

	// 非 SSH 节点直接拒绝。
	if _, err := s.ListNodeDirectory(ctx, composeNode("tcp", "tcp"), "/opt/app"); err == nil {
		t.Fatal("tcp 节点应拒绝目录列举")
	}
	sshNode := composeNode("ssh", "ssh")
	// 相对路径/空路径拒绝。
	for _, bad := range []string{"", "opt/app", "./app"} {
		if _, err := s.ListNodeDirectory(ctx, sshNode, bad); err == nil {
			t.Fatalf("非法目录 %q 应被拒绝", bad)
		}
	}
}
