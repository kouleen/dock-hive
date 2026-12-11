package service

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/distribution/reference"
	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/image"

	"github.com/kouleen/dock-hive/internal/model"
)

// 镜像构建相关的安全边界与默认值，统一收敛为包常量，避免硬编码散落在处理器里。
const (
	// MaxUploadContextBytes 浏览器上传构建上下文的总字节上限（50 MiB），
	// 超过直接拒绝，防止巨型上下文经面板中转把内存与请求拖垮。
	MaxUploadContextBytes = 50 << 20
	// maxUploadContextFiles 单次上传的文件数量上限，规避万个小文件的 tar 头开销与界面刷屏。
	maxUploadContextFiles = 2000
	// maxBuildTagCount 一次构建允许打的标签数上限。
	maxBuildTagCount = 16
	// maxBuildLogBytes 落库构建日志的字节上限（256 KiB），超出后保留前部并标注截断。
	maxBuildLogBytes = 256 << 10
	// defaultBuildPageSize / maxBuildPageSize 构建历史分页口径，与审计/告警列表一致。
	defaultBuildPageSize = 10
	maxBuildPageSize     = 100
)

// BuildMessage 构建/推送过程中的一帧进度，字段同时覆盖经典 builder 与 BuildKit 的 JSON 形态：
// 经典 builder 主要发 stream；BuildKit 发 id/status/progress；aux 携带构建产物镜像 ID。
type BuildMessage struct {
	Stream   string `json:"stream,omitempty"`
	Status   string `json:"status,omitempty"`
	Progress string `json:"progress,omitempty"`
	ID       string `json:"id,omitempty"`
	AuxID    string `json:"aux_id,omitempty"`
	Error    string `json:"error,omitempty"`
}

// BuildOptions 一次镜像构建的入参，两种上下文模式共用：
//   - remote：ContextDir 为 SSH 节点上的绝对目录，DockerfilePath 为相对该目录的路径；
//   - upload：Files 为浏览器上传的相对路径文件表，InlineDockerfile 可覆盖/提供 Dockerfile。
type BuildOptions struct {
	ContextMode      string
	ContextDir       string
	DockerfilePath   string
	Tags             []string
	BuildArgs        map[string]string
	NoCache          bool
	PullBase         bool
	Platform         string
	Files            map[string][]byte
	InlineDockerfile string
}

// RegistryCredential 推送私有仓库的临时凭据，仅在请求内存活、不落库；
// Username 为空时表示匿名推送（自用 http 仓库等场景）。
type RegistryCredential struct {
	Server   string `json:"server"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// BuildRecordFilter 构建历史查询条件：节点/状态过滤 + 分页；零值表示不过滤。
type BuildRecordFilter struct {
	NodeID   uint
	Status   string
	Page     int
	PageSize int
}

// Normalize 把分页参数夹到合法区间，handler 与 service 共用同一口径。
func (f *BuildRecordFilter) Normalize() {
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PageSize < 1 || f.PageSize > maxBuildPageSize {
		f.PageSize = defaultBuildPageSize
	}
}

// normalizeBuildTags 规整构建标签：去空白、去重、保序，并做最小合法性校验。
// 纯函数，标签矩阵用例可离线断言。
func normalizeBuildTags(tags []string) ([]string, error) {
	out := make([]string, 0, len(tags))
	seen := make(map[string]struct{}, len(tags))
	for _, raw := range tags {
		ref := strings.TrimSpace(raw)
		if ref == "" {
			continue
		}
		if err := validateImageReference(ref); err != nil {
			return nil, err
		}
		if _, ok := seen[ref]; ok {
			continue
		}
		seen[ref] = struct{}{}
		out = append(out, ref)
		if len(out) >= maxBuildTagCount {
			break
		}
	}
	if len(out) == 0 {
		return nil, errors.New("至少需要一个镜像标签（如 app:v1.0）")
	}
	return out, nil
}

// validateImageReference 构建/推送标签的通用校验：拒绝空、悬空占位、空白控制字符与超长引用。
func validateImageReference(ref string) error {
	if ref == "" {
		return errors.New("镜像名不能为空")
	}
	if ref == noneImageTag {
		return errors.New("悬空镜像（<none>）不能作为构建标签")
	}
	if len(ref) > 255 {
		return errors.New("镜像名长度不能超过 255 字符")
	}
	if strings.ContainsAny(ref, " \t\r\n") {
		return fmt.Errorf("镜像名 %q 含有空白字符", ref)
	}
	return nil
}

// safeContextPath 把上传条目名规整为上下文内的相对路径：
// Windows 反斜杠转正斜杠；拒绝绝对路径与任何 .. 越界段，封死 tar 条目路径穿越。
func safeContextPath(name string) (string, error) {
	p := strings.TrimSpace(name)
	if p == "" {
		return "", errors.New("文件路径不能为空")
	}
	p = strings.ReplaceAll(p, "\\", "/")
	if path.IsAbs(p) || strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("不支持绝对路径: %s", name)
	}
	p = path.Clean(p)
	if p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return "", fmt.Errorf("非法的上下文相对路径: %s", name)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", fmt.Errorf("路径包含越界段: %s", name)
		}
	}
	return p, nil
}

// tarUploadContext 用标准库 archive/tar 把浏览器上传的文件表打成 Docker 构建上下文。
// 路径先经 safeContextPath 消毒，总量受 maxUploadContextBytes/maxUploadContextFiles 约束；
// inlineDockerfile 非空时覆盖/新增根目录 Dockerfile。返回的 tar 全在内存（已受上限约束）。
func tarUploadContext(files map[string][]byte, inlineDockerfile string) ([]byte, error) {
	if len(files) == 0 && strings.TrimSpace(inlineDockerfile) == "" {
		return nil, errors.New("构建上下文为空：请上传文件或在编辑器填写 Dockerfile")
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	var total int64
	writeEntry := func(name string, content []byte) error {
		safe, err := safeContextPath(name)
		if err != nil {
			return err
		}
		total += int64(len(content))
		if total > MaxUploadContextBytes {
			return fmt.Errorf("上下文总大小超过上限 %d 字节", MaxUploadContextBytes)
		}
		hdr := &tar.Header{
			Name: safe,
			Mode: 0o644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err = tw.Write(content)
		return err
	}

	count := 0
	for _, name := range names {
		if count >= maxUploadContextFiles {
			return nil, fmt.Errorf("文件数量超过上限 %d", maxUploadContextFiles)
		}
		count++
		if err := writeEntry(name, files[name]); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(inlineDockerfile) != "" {
		if err := writeEntry("Dockerfile", []byte(inlineDockerfile)); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// dockerHubAuthServer 是 docker login 写入 ~/.docker/config.json 的 Docker Hub 标准 serveraddress，
// 对 Docker Hub 镜像做凭据认证时必须用它，而不是归一化后的 docker.io。
const dockerHubAuthServer = "https://index.docker.io/v1/"

// registryServerFromReference 从镜像引用中解析注册中心地址，作为 RegistryAuth 的 serveraddress。
// 镜像标签本身已携带 registry 前缀（如 ghcr.io/kouleen/app:v1），daemon 按此前缀路由，
// 因此无需用户手填仓库地址：显式前缀原样返回（含端口），无前缀的短名归一为 Docker Hub。
// 解析失败时返回空串兜底，凭据仍可编码，最终由 daemon 按引用自行裁决。
func registryServerFromReference(ref string) string {
	named, err := reference.ParseNormalizedNamed(strings.TrimSpace(ref))
	if err != nil {
		return ""
	}
	if domain := reference.Domain(named); domain != "" && domain != "docker.io" {
		return domain
	}
	return dockerHubAuthServer
}

// encodeRegistryAuth 按 Docker API 要求把仓库凭据编码为 base64(JSON)，
// 供 ImagePush 的 RegistryAuth 使用；用户名为空时返回空串表示匿名推送。
func encodeRegistryAuth(cred RegistryCredential) (string, error) {
	if strings.TrimSpace(cred.Username) == "" {
		return "", nil
	}
	raw, err := json.Marshal(struct {
		Username      string `json:"username"`
		Password      string `json:"password"`
		ServerAddress string `json:"serveraddress"`
	}{
		Username:      cred.Username,
		Password:      cred.Password,
		ServerAddress: cred.Server,
	})
	if err != nil {
		return "", fmt.Errorf("编码仓库凭据失败: %w", err)
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

// buildTarCommand 构造远端目录打包命令：-C 切到上下文目录后把当前目录整体打到 stdout，
// 输出经 SSH 流式回传面板，再喂给 Docker ImageBuild；路径经 shellQuote 转义防注入。
func buildTarCommand(dir string) string {
	return "tar -C " + shellQuote(dir) + " -cf - ."
}

// logAccumulator 有界收集构建日志：超过上限后停止追加并记录截断标记，避免撑爆 SQLite 行。
type logAccumulator struct {
	buf       strings.Builder
	truncated bool
}

func (l *logAccumulator) append(s string) {
	if l.truncated || s == "" {
		return
	}
	if l.buf.Len()+len(s) > maxBuildLogBytes {
		l.truncated = true
		return
	}
	l.buf.WriteString(s)
}

func (l *logAccumulator) String() string {
	if l.truncated {
		return l.buf.String() + "\n…日志超过 " + fmt.Sprintf("%d", maxBuildLogBytes) + " 字节已截断，完整输出请以构建终端为准"
	}
	return l.buf.String()
}

// buildFrame 对应 Docker 构建流的单行 JSON，errorDetail 与 aux 为经典 builder 专有字段。
type buildFrame struct {
	Stream      string `json:"stream"`
	Status      string `json:"status"`
	Progress    string `json:"progress"`
	ID          string `json:"id"`
	Error       string `json:"error"`
	ErrorDetail *struct {
		Message string `json:"message"`
	} `json:"errorDetail"`
	Aux *struct {
		ID string `json:"ID"`
	} `json:"aux"`
}

// parseBuildStream 逐行解析 Docker 构建 JSON 流：转换为 BuildMessage 回调，
// 同时把人类可读文本累积进日志收集器；出现 error/errorDetail 行时返回错误。
func parseBuildStream(r io.Reader, onProgress func(BuildMessage), log *logAccumulator) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	var buildErr error
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var fr buildFrame
		if err := json.Unmarshal(line, &fr); err != nil {
			// 非 JSON 行（个别 daemon/代理混入的纯文本）不致命，原样落到日志即可。
			log.append(string(line) + "\n")
			continue
		}
		msg := BuildMessage{
			Stream:   fr.Stream,
			Status:   fr.Status,
			Progress: fr.Progress,
			ID:       fr.ID,
		}
		if fr.Aux != nil {
			msg.AuxID = fr.Aux.ID
		}
		if fr.Error != "" {
			msg.Error = fr.Error
			buildErr = errors.New(fr.Error)
		} else if fr.ErrorDetail != nil && fr.ErrorDetail.Message != "" {
			msg.Error = fr.ErrorDetail.Message
			buildErr = errors.New(fr.ErrorDetail.Message)
		}
		if fr.Stream != "" {
			log.append(fr.Stream)
		} else if fr.Status != "" {
			log.append(strings.TrimSpace(fr.Status) + "\n")
		}
		if onProgress != nil {
			onProgress(msg)
		}
	}
	if scanErr := scanner.Err(); scanErr != nil && buildErr == nil {
		buildErr = scanErr
	}
	return buildErr
}

// BuildImage 在目标节点上构建镜像并持久化构建记录：
//   - remote 模式经 SSH 流式 tar 远端目录（不落临时文件），upload 模式内存打包上传文件；
//   - 两种模式最终都走同一 Docker SDK ImageBuild，四种接入模式能力对等；
//   - 记录在构建前以 building 落库，结束后回写 success/failed 与日志，失败也保留历史。
func (s *Service) BuildImage(ctx context.Context, n *model.Node, opts BuildOptions, onProgress func(BuildMessage)) (*model.BuildRecord, error) {
	tags, err := normalizeBuildTags(opts.Tags)
	if err != nil {
		return nil, err
	}
	switch opts.ContextMode {
	case model.BuildContextRemote, model.BuildContextUpload:
	default:
		return nil, fmt.Errorf("未知构建上下文模式: %q", opts.ContextMode)
	}
	dockerfile := strings.TrimSpace(opts.DockerfilePath)
	if dockerfile == "" {
		dockerfile = "Dockerfile"
	} else {
		safe, err := safeContextPath(dockerfile)
		if err != nil {
			return nil, fmt.Errorf("Dockerfile 路径非法: %w", err)
		}
		dockerfile = safe
	}

	tagsJSON, _ := json.Marshal(tags)
	contextPath := opts.ContextDir
	if opts.ContextMode == model.BuildContextUpload {
		contextPath = fmt.Sprintf("上传 %d 个文件", len(opts.Files))
	}
	rec := &model.BuildRecord{
		NodeID:      n.ID,
		NodeName:    n.Name,
		Reference:   tags[0],
		Tags:        string(tagsJSON),
		TagList:     tags,
		ContextMode: opts.ContextMode,
		ContextPath: contextPath,
		Dockerfile:  dockerfile,
		NoCache:     opts.NoCache,
		Platform:    opts.Platform,
		Status:      model.BuildStatusBuilding,
		StartedAt:   time.Now(),
	}
	if err := s.store.DB.Create(rec).Error; err != nil {
		return nil, fmt.Errorf("写入构建记录失败: %w", err)
	}

	buildErr := s.runImageBuild(ctx, n, opts, tags, dockerfile, onProgress, rec)
	finish := time.Now()
	rec.FinishedAt = &finish
	rec.DurationMs = finish.Sub(rec.StartedAt).Milliseconds()
	if buildErr != nil {
		rec.Status = model.BuildStatusFailed
		rec.ErrorMessage = truncate(buildErr.Error(), 2000)
	} else {
		rec.Status = model.BuildStatusSuccess
	}
	// 日志回写失败不掩盖构建本身的成败。
	_ = s.store.DB.Model(&model.BuildRecord{}).Where("id = ?", rec.ID).Updates(map[string]interface{}{
		"status":        rec.Status,
		"logs":          rec.Logs,
		"error_message": rec.ErrorMessage,
		"finished_at":   rec.FinishedAt,
		"duration_ms":   rec.DurationMs,
	}).Error
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, rec.Reference, "image.build",
		fmt.Sprintf("mode=%s tags=%s", opts.ContextMode, strings.Join(tags, ",")), buildErr)
	return rec, buildErr
}

// runImageBuild 构建内核：准备上下文 tar 流并调用 Docker API，过程帧实时回调。
func (s *Service) runImageBuild(ctx context.Context, n *model.Node, opts BuildOptions, tags []string, dockerfile string,
	onProgress func(BuildMessage), rec *model.BuildRecord) error {
	var contextReader io.Reader
	var remoteStream io.Closer
	switch opts.ContextMode {
	case model.BuildContextRemote:
		if n.Mode != model.NodeModeSSH {
			return errors.New("远端目录构建仅支持 SSH 接入节点；非 SSH 节点请改用本地上传上下文")
		}
		if err := validateComposePath(opts.ContextDir); err != nil {
			return err
		}
		stream, err := s.manager.RunCommandStream(ctx, n, buildTarCommand(opts.ContextDir))
		if err != nil {
			return fmt.Errorf("打开远端上下文流失败: %w", err)
		}
		remoteStream = stream
		contextReader = stream
	case model.BuildContextUpload:
		tarBytes, err := tarUploadContext(opts.Files, opts.InlineDockerfile)
		if err != nil {
			return err
		}
		contextReader = bytes.NewReader(tarBytes)
	}
	if remoteStream != nil {
		defer func() { _ = remoteStream.Close() }()
	}

	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return err
	}
	// Docker SDK 的 BuildArgs 约定为 map[string]*string，nil 指针表示只声明不覆盖的 ARG，
	// 入参 DTO 用 map[string]string 便于 JSON 交互，这里统一取地址转换。
	var buildArgs map[string]*string
	if len(opts.BuildArgs) > 0 {
		buildArgs = make(map[string]*string, len(opts.BuildArgs))
		for k, v := range opts.BuildArgs {
			val := v
			buildArgs[k] = &val
		}
	}
	resp, err := cli.ImageBuild(ctx, contextReader, types.ImageBuildOptions{
		Tags:        tags,
		Dockerfile:  dockerfile,
		BuildArgs:   buildArgs,
		NoCache:     opts.NoCache,
		PullParent:  opts.PullBase,
		Platform:    opts.Platform,
		Remove:      true,
		ForceRemove: true,
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	log := &logAccumulator{}
	buildErr := parseBuildStream(resp.Body, onProgress, log)
	rec.Logs = log.String()
	// 远端 tar 命令中途失败（目录不存在/权限拒绝）时 daemon 往往先报错，
	// 只有 daemon 未报错时才用 SSH 侧退出错误补结论，避免覆盖更具体的构建错误。
	if remoteStream != nil {
		if closeErr := remoteStream.Close(); closeErr != nil && buildErr == nil {
			buildErr = fmt.Errorf("读取远端构建上下文失败: %w", closeErr)
		}
	}
	if buildErr == nil {
		buildErr = ctx.Err()
	}
	return buildErr
}

// PushImage 把节点上已有镜像推送到仓库，进度帧协议与构建一致；
// buildID 大于 0 时（构建后联动推送）回写构建记录的推送结果。凭据仅用于本次请求，不落库。
func (s *Service) PushImage(ctx context.Context, n *model.Node, ref string, cred RegistryCredential,
	buildID uint, onProgress func(BuildMessage)) error {
	if err := validateImageReference(ref); err != nil {
		return err
	}
	// 仓库地址统一从镜像引用解析，忽略调用方传入值，避免手填与标签前缀不一致。
	cred.Server = registryServerFromReference(ref)
	authB64, err := encodeRegistryAuth(cred)
	if err != nil {
		return err
	}
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return err
	}
	rc, err := cli.ImagePush(ctx, ref, image.PushOptions{RegistryAuth: authB64})
	if err != nil {
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, ref, "image.push", cred.Server, err)
		return err
	}
	defer rc.Close()

	// 推送流的 JSON 结构与拉取一致（status/id/progress/error），复用 PullMessage 解析再转构建帧。
	var pushErr error
	scanner := bufio.NewScanner(rc)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var msg PullMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		if msg.Error != "" {
			pushErr = errors.New(msg.Error)
		}
		if onProgress != nil {
			onProgress(BuildMessage{Status: msg.Status, Progress: msg.Progress, ID: msg.ID, Error: msg.Error})
		}
	}
	if scanErr := scanner.Err(); scanErr != nil && pushErr == nil {
		pushErr = scanErr
	}
	if pushErr == nil {
		pushErr = ctx.Err()
	}
	if pushErr == nil && buildID > 0 {
		_ = s.store.DB.Model(&model.BuildRecord{}).Where("id = ?", buildID).
			Updates(map[string]interface{}{"pushed": true, "push_target": ref}).Error
	}
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, ref, "image.push", cred.Server, pushErr)
	return pushErr
}

// fillTagList 把记录里的 JSON 标签文本回填到非持久化 TagList，坏数据降级为空切片而非报错。
func fillTagList(rec *model.BuildRecord) {
	rec.TagList = []string{}
	if rec.Tags == "" {
		return
	}
	var tags []string
	if err := json.Unmarshal([]byte(rec.Tags), &tags); err == nil {
		rec.TagList = tags
	}
}

// ListBuildRecords 分页查询构建历史；非 admin 的 NodeScope 强制节点过滤，空 scope 返回空页。
func (s *Service) ListBuildRecords(scope *NodeScope, filter BuildRecordFilter) ([]model.BuildRecord, int64, error) {
	filter.Normalize()
	query := s.store.DB.Model(&model.BuildRecord{})
	if scope != nil && !scope.All {
		if len(scope.IDs) == 0 {
			return []model.BuildRecord{}, 0, nil
		}
		ids := make([]uint, 0, len(scope.IDs))
		for id := range scope.IDs {
			ids = append(ids, id)
		}
		query = query.Where("node_id IN ?", ids)
	}
	if filter.NodeID > 0 {
		query = query.Where("node_id = ?", filter.NodeID)
	}
	if filter.Status != "" {
		query = query.Where("status = ?", filter.Status)
	}

	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var records []model.BuildRecord
	if err := query.Order("id desc").
		Offset((filter.Page - 1) * filter.PageSize).
		Limit(filter.PageSize).
		Find(&records).Error; err != nil {
		return nil, 0, err
	}
	for i := range records {
		fillTagList(&records[i])
	}
	return records, total, nil
}

// GetBuildRecord 读取单条构建记录（含完整日志）；节点不在 scope 内按不存在处理，避免泄露存在性。
func (s *Service) GetBuildRecord(scope *NodeScope, id uint) (*model.BuildRecord, error) {
	var rec model.BuildRecord
	if err := s.store.DB.First(&rec, id).Error; err != nil {
		return nil, err
	}
	if scope != nil && !scope.All && !scope.CanAccess(rec.NodeID) {
		return nil, errors.New("构建记录不存在或无权访问")
	}
	fillTagList(&rec)
	return &rec, nil
}

// DeleteBuildRecord 删除构建记录；同样受 NodeScope 约束。
func (s *Service) DeleteBuildRecord(scope *NodeScope, id uint) error {
	rec, err := s.GetBuildRecord(scope, id)
	if err != nil {
		return err
	}
	return s.store.DB.Delete(&model.BuildRecord{}, rec.ID).Error
}
