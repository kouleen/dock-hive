package service

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/distribution/reference"
	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/pkg/stdcopy"

	"github.com/kouleen/dock-hive/internal/model"
)

// Docker Compose 托管容器统一携带的 label 键（compose CLI 自动写入），
// 是 SDK 路径在无主机 shell 的节点上反向聚合项目/服务的唯一依据。
const (
	labelComposeProject     = "com.docker.compose.project"
	labelComposeService     = "com.docker.compose.service"
	labelComposeConfigFiles = "com.docker.compose.project.config_files"
	labelComposeWorkingDir  = "com.docker.compose.project.working_dir"
)

// defaultComposeLogTail 项目日志每个容器默认拉取的尾部行数，避免全量日志撑爆响应体。
const defaultComposeLogTail = 200

// maxComposeStreamOutput 流式 pull 在面板侧累积的输出上限（仅用于结束帧回显，
// 实时行不受此限——每行即时经 SSE 推走），防止异常刷屏把结果体撑大。
const maxComposeStreamOutput = 1 << 20

// projectLifecycleActions SDK 项目级生命周期动作白名单（不依赖主机 shell，四种节点模式通用）。
var projectLifecycleActions = map[string]bool{
	"start": true, "stop": true, "restart": true,
}

// composeCLIActions 仅 SSH 节点可用的 compose CLI 编排动作白名单。
// start/stop/restart 由 SDK 项目级动作承接，故不在此列；down 刻意不提供 -v 选项以保护数据卷。
var composeCLIActions = map[string]bool{
	"up": true, "down": true, "pull": true, "config": true,
}

// ComposeProject 一个 compose 项目的聚合视图，由项目内容器的 compose label 归并得到。
type ComposeProject struct {
	Name         string   `json:"name"`
	WorkingDir   string   `json:"working_dir"`
	ConfigFiles  []string `json:"config_files"`
	ServiceCount int      `json:"service_count"`
	RunningCount int      `json:"running_count"`
	TotalCount   int      `json:"total_count"`
	// Status 聚合态：running 全部运行 / partial 部分运行 / stopped 全部停止。
	Status string `json:"status"`
	// Source 固定 sdk：项目发现始终走 Docker API 的 label 聚合，与节点接入模式无关。
	Source string `json:"source"`
}

// ComposeService 项目下单个服务对应的容器视图。
type ComposeService struct {
	Service       string `json:"service"`
	ContainerID   string `json:"container_id"`
	ShortID       string `json:"short_id"`
	ContainerName string `json:"container_name"`
	State         string `json:"state"`
	Status        string `json:"status"`
	Image         string `json:"image"`
	Running       bool   `json:"running"`
}

// ComposeLogLine 项目聚合日志中归属到具体服务的一行，Stream 取 stdout/stderr 用于前端着色，
// Line 在 Timestamps=true 时带 Docker 注入的 RFC3339 时间戳前缀（与单容器日志口径一致）。
type ComposeLogLine struct {
	Service string `json:"service"`
	Stream  string `json:"stream"`
	Line    string `json:"line"`
}

// ComposeLogOptions 项目日志查询参数，字段与单容器 container.LogsOptions 对齐，
// 由 compose 日志端点在每个服务容器上分别应用。
type ComposeLogOptions struct {
	Follow     bool
	Tail       string
	Timestamps bool
	Since      string
	Until      string
}

// ComposeCapability 描述当前节点对 compose 能力的支持情况，供前端决定编排按钮是否置灰。
type ComposeCapability struct {
	Mode          string `json:"mode"`
	Orchestration bool   `json:"orchestration"`
	// ComposeBinary 探测到的 CLI 形态：docker compose（V2）/ docker-compose（V1）；不可用为空串。
	ComposeBinary string `json:"compose_binary"`
}

// ComposeActionInput compose 编排动作入参。Files 为节点上 compose 文件的绝对路径；
// Services 可选，限定动作作用的服务子集；Project 可选，显式指定 -p 项目名；
// EnvFile 可选，节点上 .env 的绝对路径，映射 compose 顶层 --env-file 选项（变量插值）。
type ComposeActionInput struct {
	Action   string   `json:"action"`
	Project  string   `json:"project"`
	Files    []string `json:"files"`
	EnvFile  string   `json:"env_file"`
	Services []string `json:"services"`
	Tail     int      `json:"tail"`
	// 可选私有仓库凭据，仅 pull 动作生效：Username 留空即匿名拉取，走节点已有 docker login 状态。
	// 仓库地址不让用户手填，由后端从 compose 文件的 image 字段自动解析；
	// 凭据仅在本次请求内存活，不入库不入审计，远端登录态写入 mktemp 临时目录并在命令结束时清理。
	Username string `json:"username"`
	Password string `json:"password"`
}

// ComposeCommandResult 一次 compose 动作的执行结果。命令只要真正下发执行，
// 无论退出码是否为 0 都通过本结构回显，错误详情写在 Error 字段而非 Go error，
// 让前端能完整展示 compose 的 stderr 诊断输出。
type ComposeCommandResult struct {
	Action  string `json:"action"`
	Command string `json:"command"`
	Output  string `json:"output"`
	Error   string `json:"error,omitempty"`
	Success bool   `json:"success"`
	// Mode 执行通道：cli（SSH compose 命令）或 sdk（Docker API 项目级动作）。
	Mode string `json:"mode"`
}

// shellQuote 以 POSIX 单引号规则包裹任意外部输入，封死 shell 注入：
// 单引号内除单引号外所有字符均为字面量，内部单引号转义为 '\” 后重新开引号。
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// validateComposePath 校验 compose 文件路径：必须非空、绝对路径且不含换行/空字节等控制字符。
// 属纵深防御——即便如此，拼命令时所有路径仍一律经 shellQuote 转义。
func validateComposePath(p string) error {
	if strings.TrimSpace(p) == "" {
		return errors.New("compose 文件路径不能为空")
	}
	if !strings.HasPrefix(p, "/") {
		return fmt.Errorf("compose 文件路径必须是节点上的绝对路径: %s", p)
	}
	if strings.ContainsAny(p, "\n\r\x00") {
		return fmt.Errorf("compose 文件路径包含非法控制字符: %s", p)
	}
	return nil
}

// buildComposeCommand 依据白名单动作构造完整 compose 命令。action 来自固定白名单，
// 文件路径/项目名/服务名等一切外部输入均经 shellQuote 转义，杜绝自由 shell 拼接。
// EnvFile 可选：非空时作为 compose 顶层选项 --env-file 放在 action 之前，留空则完全不出现该选项。
func buildComposeCommand(binary string, in ComposeActionInput) (string, error) {
	if !composeCLIActions[in.Action] {
		return "", fmt.Errorf("不支持的 compose 编排动作: %s", in.Action)
	}
	if len(in.Files) == 0 {
		return "", errors.New("至少需要指定一个 compose 文件路径")
	}
	var b strings.Builder
	b.WriteString(binary)
	if strings.TrimSpace(in.Project) != "" {
		b.WriteString(" -p ")
		b.WriteString(shellQuote(strings.TrimSpace(in.Project)))
	}
	for _, f := range in.Files {
		if err := validateComposePath(f); err != nil {
			return "", err
		}
		b.WriteString(" -f ")
		b.WriteString(shellQuote(f))
	}
	if env := strings.TrimSpace(in.EnvFile); env != "" {
		if err := validateComposePath(env); err != nil {
			return "", err
		}
		b.WriteString(" --env-file ")
		b.WriteString(shellQuote(env))
	}
	// action 已通过白名单校验，可直接拼接；up 固定后台化 -d，避免命令长期挂起占用 SSH 会话。
	b.WriteString(" ")
	b.WriteString(in.Action)
	if in.Action == "up" {
		b.WriteString(" -d")
	}
	for _, svc := range in.Services {
		if strings.TrimSpace(svc) == "" {
			continue
		}
		b.WriteString(" ")
		b.WriteString(shellQuote(strings.TrimSpace(svc)))
	}
	return b.String(), nil
}

// composeAuthHereDoc 是向 docker login --password-stdin 喂密码的 here-doc 定界符。
// 单引号定界符阻止 shell 对密码内容做变量/命令替换；密码不得包含该定界符串。
const composeAuthHereDoc = "DOCKHIVE_REG_AUTH_EOF"

// composeImageLineRe 匹配 YAML 中的 image 字段，兼容缩进与单/双引号：
//
//	image: ghcr.io/kouleen/app:v1
//	image: "nginx:1.27"
var composeImageLineRe = regexp.MustCompile(`(?m)^\s*image:\s*['"]?([^\s'"]+)['"]?\s*$`)

// extractRegistryHosts 从 compose YAML 文本中提取所有镜像引用对应的 registry 主机，去重保序。
// 规则：
//   - 含 $ 的条目（compose 变量插值，如 ${IMAGE}、$REGISTRY/app）无法静态解析，跳过；
//   - 显式 registry 前缀（含端口）原样返回，如 ghcr.io、registry.example.com:5000；
//   - Docker Hub 短名（nginx:1.27、library/redis:7）归一为空串——CLI 执行 docker login
//     时省略 registry 参数即表示 Hub，避免把 docker.io 这种 API 口径传给 CLI；
//   - 非法引用静默跳过，不阻断整体识别。
func extractRegistryHosts(yamlText string) []string {
	matches := composeImageLineRe.FindAllStringSubmatch(yamlText, -1)
	seen := make(map[string]bool)
	var hosts []string
	for _, m := range matches {
		ref := strings.TrimSpace(m[1])
		if ref == "" || strings.Contains(ref, "$") {
			continue
		}
		named, err := reference.ParseNormalizedNamed(ref)
		if err != nil {
			continue
		}
		host := reference.Domain(named)
		if host == "docker.io" {
			host = ""
		}
		if !seen[host] {
			seen[host] = true
			hosts = append(hosts, host)
		}
	}
	return hosts
}

// dedupStrings 跨多个 compose 文件的 registry 识别结果再做一次去重，保持首次出现顺序。
func dedupStrings(items []string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(items))
	for _, it := range items {
		if !seen[it] {
			seen[it] = true
			out = append(out, it)
		}
	}
	return out
}

// buildComposePullAuthCommand 为带私有仓库凭据的 compose pull 构造一次性 shell 脚本。
// 安全设计：
//  1. mktemp 建独立 HOME 目录，docker login 与 compose 都经 HOME 重定向使用它，
//     绝不污染节点真实 ~/.docker/config.json，trap EXIT 保证任何退出路径都清理；
//  2. 密码经 here-doc 走 --password-stdin，不出现在进程 argv（ps 不可见）；
//  3. 用户名/registry 一律 shellQuote 转义；密码拒绝换行/空字节/定界符串；
//  4. 返回 full（实际执行，含密码）与 safe（回显/审计，密码替换为 ***）两个版本，
//     调用方必须只把 safe 写入 ComposeCommandResult.Command 与审计日志。
//
// hosts 为空时登录 Docker Hub（login 省略 registry 参数）。
func buildComposePullAuthCommand(binary string, in ComposeActionInput, hosts []string) (full, safe string, err error) {
	if in.Action != "pull" {
		return "", "", fmt.Errorf("仓库凭据仅支持 pull 动作，当前动作: %s", in.Action)
	}
	if strings.TrimSpace(in.Username) == "" {
		return "", "", errors.New("仓库用户名不能为空")
	}
	if strings.ContainsAny(in.Password, "\n\r\x00") || strings.Contains(in.Password, composeAuthHereDoc) {
		return "", "", errors.New("仓库密码包含换行或非法字符，无法经 stdin 安全传递")
	}
	base, err := buildComposeCommand(binary, in)
	if err != nil {
		return "", "", err
	}
	if len(hosts) == 0 {
		// 全部是 Hub 短名或变量插值无法识别时，回退 Docker Hub 登录。
		hosts = []string{""}
	}

	var fb, sb strings.Builder
	// 前缀不含任何敏感信息，两版一致。
	fmt.Fprintln(&fb, "set -e")
	fmt.Fprintln(&fb, `AUTH_DIR=$(mktemp -d)`)
	fmt.Fprintln(&fb, `trap 'rm -rf "$AUTH_DIR"' EXIT`)
	sb.WriteString(fb.String())

	for _, host := range hosts {
		loginLine := `HOME="$AUTH_DIR" docker login`
		if host != "" {
			loginLine += " " + shellQuote(host)
		}
		loginLine += " -u " + shellQuote(strings.TrimSpace(in.Username)) +
			" --password-stdin <<'" + composeAuthHereDoc + "'"
		fmt.Fprintln(&fb, loginLine)
		fmt.Fprintln(&fb, in.Password)
		fmt.Fprintln(&fb, composeAuthHereDoc)

		fmt.Fprintln(&sb, loginLine)
		fmt.Fprintln(&sb, "***")
		fmt.Fprintln(&sb, composeAuthHereDoc)
	}
	fmt.Fprintf(&fb, `HOME="$AUTH_DIR" %s`+"\n", base)
	fmt.Fprintf(&sb, `HOME="$AUTH_DIR" %s`+"\n", base)
	return fb.String(), sb.String(), nil
}

// splitConfigFiles 解析 config_files label：该值为逗号分隔的绝对路径，可能含空格。
func splitConfigFiles(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// aggregateComposeProjects 纯函数：把容器列表按 com.docker.compose.project label 聚合成项目视图。
// 无 compose label 的独立容器忽略；输出按项目名排序，保证前端列顺序稳定不跳动。
func aggregateComposeProjects(list []types.Container) []ComposeProject {
	type acc struct {
		workingDir  string
		configFiles string
		total       int
		running     int
	}
	order := make([]string, 0)
	groups := make(map[string]*acc)
	for _, c := range list {
		name := c.Labels[labelComposeProject]
		if name == "" {
			continue
		}
		a, ok := groups[name]
		if !ok {
			a = &acc{}
			groups[name] = a
			order = append(order, name)
		}
		a.total++
		if c.State == "running" {
			a.running++
		}
		if a.workingDir == "" {
			a.workingDir = c.Labels[labelComposeWorkingDir]
		}
		if a.configFiles == "" {
			a.configFiles = c.Labels[labelComposeConfigFiles]
		}
	}
	sort.Strings(order)
	out := make([]ComposeProject, 0, len(order))
	for _, name := range order {
		a := groups[name]
		status := "stopped"
		if a.running == a.total {
			status = "running"
		} else if a.running > 0 {
			status = "partial"
		}
		out = append(out, ComposeProject{
			Name:         name,
			WorkingDir:   a.workingDir,
			ConfigFiles:  splitConfigFiles(a.configFiles),
			ServiceCount: a.total,
			RunningCount: a.running,
			TotalCount:   a.total,
			Status:       status,
			Source:       "sdk",
		})
	}
	return out
}

// extractComposeServices 纯函数：过滤出指定项目的服务容器视图，按服务名排序。
func extractComposeServices(list []types.Container, project string) []ComposeService {
	out := make([]ComposeService, 0)
	for _, c := range list {
		if c.Labels[labelComposeProject] != project {
			continue
		}
		svc := c.Labels[labelComposeService]
		if svc == "" {
			svc = "-"
		}
		name := ""
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		out = append(out, ComposeService{
			Service:       svc,
			ContainerID:   c.ID,
			ShortID:       truncateID(c.ID),
			ContainerName: name,
			State:         c.State,
			Status:        c.Status,
			Image:         c.Image,
			Running:       c.State == "running",
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Service < out[j].Service })
	return out
}

// truncateID 取容器 ID 前 12 位作为短 ID；不足 12 位时原样返回。
func truncateID(id string) string {
	if len(id) <= 12 {
		return id
	}
	return id[:12]
}

// ComposeCapability 返回节点的 compose 能力。非 SSH 节点无主机 shell，编排能力关闭；
// SSH 节点进一步探测 V2/V1 CLI 是否就位，结果按节点缓存避免每次操作都探测。
func (s *Service) ComposeCapability(ctx context.Context, n *model.Node) ComposeCapability {
	cap := ComposeCapability{Mode: n.Mode}
	if n.Mode != model.NodeModeSSH {
		return cap
	}
	cap.Orchestration = true
	cap.ComposeBinary = s.detectComposeBinary(ctx, n)
	return cap
}

// detectComposeBinary 优先 docker compose（V2 子命令），回退 docker-compose（V1 独立二进制）。
// 仅缓存探测成功的结果；失败不缓存，节点后续安装 compose 后无需重启面板即可生效。
func (s *Service) detectComposeBinary(ctx context.Context, n *model.Node) string {
	if cached, ok := s.composeBinaryCache.Load(n.ID); ok {
		return cached.(string)
	}
	for _, bin := range []string{"docker compose", "docker-compose"} {
		if _, err := s.manager.RunCommandContext(ctx, n, bin+" version"); err == nil {
			s.composeBinaryCache.Store(n.ID, bin)
			return bin
		}
	}
	return ""
}

// ListComposeProjects 经 Docker API 列出节点上全部 compose 项目，四种接入模式通用。
func (s *Service) ListComposeProjects(ctx context.Context, n *model.Node) ([]ComposeProject, error) {
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	list, err := cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, err
	}
	return aggregateComposeProjects(list), nil
}

// ListComposeServices 经 Docker API 列出某项目下的服务容器。
func (s *Service) ListComposeServices(ctx context.Context, n *model.Node, project string) ([]ComposeService, error) {
	if strings.TrimSpace(project) == "" {
		return nil, errors.New("项目名不能为空")
	}
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	list, err := cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, err
	}
	return extractComposeServices(list, project), nil
}

// prepareComposeCommand 构造实际执行的 shell 命令与脱敏版命令（供回显/审计），
// 阻塞执行与流式执行共用同一构造逻辑：
// pull 且带用户名时走私有仓库凭据链路（读 compose 文件解析 registry + 临时 HOME 登录脚本），
// 其余动作/匿名拉取走标准 compose 命令。
func (s *Service) prepareComposeCommand(ctx context.Context, n *model.Node, binary string, in ComposeActionInput) (cmd, safeCmd string, err error) {
	useRegistryAuth := in.Action == "pull" && strings.TrimSpace(in.Username) != ""
	if !useRegistryAuth {
		cmd, err = buildComposeCommand(binary, in)
		return cmd, cmd, err
	}
	var hosts []string
	for _, f := range in.Files {
		view, readErr := s.ReadComposeFile(ctx, n, f)
		if readErr != nil {
			return "", "", fmt.Errorf("读取 compose 文件以识别镜像仓库失败: %w", readErr)
		}
		hosts = append(hosts, extractRegistryHosts(view.Content)...)
	}
	hosts = dedupStrings(hosts)
	return buildComposePullAuthCommand(binary, in, hosts)
}

// RunComposeCLI 在 SSH 节点上执行 compose 编排命令（up/down/pull/config）。
// 命令构造走白名单 + shellQuote 转义；非 SSH 节点或未安装 compose 时返回明确的 Go error。
// 命令一旦实际执行，退出码非零不转成 Go error，而写入 result.Error 供前端回显诊断。
func (s *Service) RunComposeCLI(ctx context.Context, n *model.Node, in ComposeActionInput) (*ComposeCommandResult, error) {
	if n.Mode != model.NodeModeSSH {
		return nil, errors.New("当前节点非 SSH 接入，没有主机 shell 通道，不支持 up/down/pull/config 编排；可使用项目级启动/停止/重启")
	}
	binary := s.detectComposeBinary(ctx, n)
	if binary == "" {
		return nil, errors.New("节点上未检测到 docker compose（V2）或 docker-compose（V1），请先在节点安装后重试")
	}
	cmd, safeCmd, err := s.prepareComposeCommand(ctx, n, binary, in)
	if err != nil {
		return nil, err
	}
	execCtx, cancel := context.WithTimeout(ctx, s.cfg.ComposeTimeout)
	defer cancel()

	output, runErr := s.manager.RunCommandContext(execCtx, n, cmd)
	result := &ComposeCommandResult{
		Action:  in.Action,
		Command: safeCmd,
		Output:  output,
		Success: runErr == nil,
		Mode:    "cli",
	}
	if runErr != nil {
		// 上下文超时/取消属基础设施故障，直接作为 error 返回；其余为 compose 退出码非零，归入结果回显。
		if execCtx.Err() != nil {
			s.recordComposeAudit(ctx, n, in, safeCmd, runErr)
			return result, runErr
		}
		result.Error = runErr.Error()
		result.Output = strings.TrimSpace(output + "\n" + runErr.Error())
	}
	// config 为只读校验，不写审计；up/down/pull 属变更动作落审计。
	if in.Action != "config" {
		s.recordComposeAudit(ctx, n, in, safeCmd, runErr)
	}
	return result, nil
}

// withMergedStderr 用子 shell 把远端命令的 stderr 合入 stdout 流。
// docker compose pull 的全部进度行（Pulling/Downloading/Extract/Pull complete）都写 stderr，
// 而 RunCommandStream 只转发 stdout，不合并则实时日志窗在成功路径下全程空白。
// 子 shell 对单行命令与多行登录脚本均生效，退出码原样透传，不影响 Wait 的成败判定。
// 仅限流式展示通道使用：构建上下文 tar 流若合并 stderr，错误字节会污染 tar 归档，那条链路必须保持原样。
func withMergedStderr(cmd string) string {
	return "(" + cmd + ") 2>&1"
}

// normalizeStreamLine 剥离非 TTY 进度输出残留的回车符；调用方另对空白行跳过，避免黑窗出现无意义空行。
func normalizeStreamLine(line string) string {
	return strings.TrimRight(line, "\r")
}

// RunComposeCLIStream 在 SSH 节点上流式执行 compose pull：远端命令的 stdout+stderr 经子 shell
// 2>&1 合并后由 RunCommandStream 逐行读出，通过 onLine 实时回调（handler 转 SSE 推送），不再等命令结束才一次性回显。
// 非交互 SSH 没有 PTY，compose 在管道下输出纯文本进度行（Pulling/Downloading/Extract/Pull complete），
// 逐行推送即可看清每一步；终端里靠回车刷新的动态百分比条依赖 TTY，此通道天然不产生。
// 命令退出码非零不转 Go error，写入 result.Error；仅上下文取消/超时等基础设施故障返回 error。
// 输出另有 1 MiB 有界累积用于结束帧回显，实时行不受限；凭据链路与阻塞路径完全同源。
func (s *Service) RunComposeCLIStream(ctx context.Context, n *model.Node, in ComposeActionInput, onLine func(string)) (*ComposeCommandResult, error) {
	if in.Action != "pull" {
		return nil, fmt.Errorf("流式执行仅支持 pull 动作，当前动作: %s", in.Action)
	}
	if n.Mode != model.NodeModeSSH {
		return nil, errors.New("当前节点非 SSH 接入，没有主机 shell 通道，不支持 compose 编排")
	}
	binary := s.detectComposeBinary(ctx, n)
	if binary == "" {
		return nil, errors.New("节点上未检测到 docker compose（V2）或 docker-compose（V1），请先在节点安装后重试")
	}
	cmd, safeCmd, err := s.prepareComposeCommand(ctx, n, binary, in)
	if err != nil {
		return nil, err
	}
	execCtx, cancel := context.WithTimeout(ctx, s.cfg.ComposeTimeout)
	defer cancel()

	// 子 shell 合并 stderr 后执行；tar 构建上下文走另一条链路，不会带上此重定向。
	stream, err := s.manager.RunCommandStream(execCtx, n, withMergedStderr(cmd))
	if err != nil {
		return nil, err
	}
	var output strings.Builder
	truncated := false
	scanner := bufio.NewScanner(stream)
	// 单行上限 2 MiB，与镜像推送流扫描器同量级，兼容超长进度行。
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for scanner.Scan() {
		line := normalizeStreamLine(scanner.Text())
		// 合并 stderr 后可能出现纯空白进度行，跳过以免黑窗被空行稀释。
		if strings.TrimSpace(line) == "" {
			continue
		}
		if onLine != nil {
			onLine(line)
		}
		if truncated {
			continue
		}
		if output.Len()+len(line)+1 > maxComposeStreamOutput {
			truncated = true
			continue
		}
		output.WriteString(line)
		output.WriteByte('\n')
	}
	// Close 阻塞到 SSH Wait 收尾，waitErr 携带退出码，是成败的权威结论。
	closeErr := stream.Close()

	result := &ComposeCommandResult{
		Action:  in.Action,
		Command: safeCmd,
		Output:  output.String(),
		Success: closeErr == nil,
		Mode:    "cli-stream",
	}
	var auditErr error
	if closeErr != nil {
		if execCtx.Err() != nil {
			// 基础设施故障（超时/客户端取消）作为 Go error 返回；错误文本脱敏，不含远端命令原文。
			timeoutErr := errors.New("compose pull 被上下文终止（超时或客户端取消）")
			s.recordComposeAudit(ctx, n, in, safeCmd, timeoutErr)
			return result, timeoutErr
		}
		// stderr 已合并进实时输出，compose 的错误细节在输出区可见；
		// 不回显 closeErr——其文本内嵌完整执行命令，凭据模式会带上密码 heredoc。
		auditErr = errors.New("compose pull 退出码非零，详细错误见上方输出")
		result.Error = auditErr.Error()
		result.Output = strings.TrimSpace(output.String())
	}
	if truncated {
		result.Output = strings.TrimSpace(result.Output) + "\n... 输出超过 1 MiB 上限已截断（实时日志已完整推送）"
	}
	s.recordComposeAudit(ctx, n, in, safeCmd, auditErr)
	return result, nil
}

// ProjectLifecycle 经 Docker API 对项目下全部容器执行 start/stop/restart，四种接入模式通用，
// 与 compose CLI 的区别：不解析 YAML、不创建/销毁编排资源，仅驱动已存在的项目容器。
func (s *Service) ProjectLifecycle(ctx context.Context, n *model.Node, project, action string) (*ComposeCommandResult, error) {
	if !projectLifecycleActions[action] {
		return nil, fmt.Errorf("不支持的项目级动作: %s", action)
	}
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	list, err := cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, err
	}
	services := extractComposeServices(list, project)
	if len(services) == 0 {
		return nil, fmt.Errorf("项目 %s 下没有可操作的容器", project)
	}

	timeout := 15
	var failed []string
	var operated int
	for _, svc := range services {
		var opErr error
		switch action {
		case "start":
			opErr = cli.ContainerStart(ctx, svc.ContainerID, container.StartOptions{})
		case "stop":
			opErr = cli.ContainerStop(ctx, svc.ContainerID, container.StopOptions{Timeout: &timeout})
		case "restart":
			opErr = cli.ContainerRestart(ctx, svc.ContainerID, container.StopOptions{Timeout: &timeout})
		}
		if opErr != nil {
			failed = append(failed, svc.Service+": "+opErr.Error())
			continue
		}
		operated++
	}

	result := &ComposeCommandResult{
		Action:  action,
		Command: fmt.Sprintf("sdk project %s %s（%d 个容器）", action, project, len(services)),
		Mode:    "sdk",
		Success: len(failed) == 0,
	}
	if len(failed) > 0 {
		result.Error = strings.Join(failed, "\n")
		result.Output = fmt.Sprintf("成功 %d / %d，失败容器：\n%s", operated, len(services), result.Error)
	} else {
		result.Output = fmt.Sprintf("已对项目 %s 的 %d 个容器执行 %s", project, len(services), action)
	}
	var auditErr error
	if result.Error != "" {
		auditErr = errors.New(result.Error)
	}
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceCompose, project, "compose."+action, result.Command, auditErr)
	return result, nil
}

// tailOrDefault 规范化每个容器的 tail 入参：空串回退默认尾部行数，其余原样透传（含 "all"）。
func tailOrDefault(tail string) string {
	if strings.TrimSpace(tail) == "" {
		return strconv.Itoa(defaultComposeLogTail)
	}
	return tail
}

// splitLogLines 把一次读取得到的日志字节切成单行，去掉末尾多余换行；空输入返回 nil。
func splitLogLines(raw []byte) []string {
	trimmed := strings.TrimRight(string(raw), "\n")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

// RenderComposeLogSections 把结构化日志行还原为「按服务分节」的纯文本，供下载导出；
// 服务名变化时才输出新分节头，兼容历史按服务分组、follow 交错两种输入顺序。
func RenderComposeLogSections(lines []ComposeLogLine) string {
	var sb strings.Builder
	cur := ""
	for _, l := range lines {
		if l.Service != cur {
			if cur != "" {
				sb.WriteString("\n")
			}
			fmt.Fprintf(&sb, "===== %s =====\n", l.Service)
			cur = l.Service
		}
		sb.WriteString(l.Line)
		sb.WriteString("\n")
	}
	return strings.TrimRight(sb.String(), "\n")
}

// SafeLogName 把项目名规整为可用于 Content-Disposition 文件名的安全字符，空/非法回退 compose。
func SafeLogName(name string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	if out == "" {
		return "compose"
	}
	return out
}

// composeLineSplitter 是 io.Writer：缓冲字节并按换行切分，每完整一行回调 emit。
// 历史采集与 follow 流共用同一套切分逻辑，仅 emit 的落点不同（切片 vs 通道）。
type composeLineSplitter struct {
	service string
	stream  string
	buf     []byte
	emit    func(ComposeLogLine)
}

func (w *composeLineSplitter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		idx := bytes.IndexByte(w.buf, '\n')
		if idx < 0 {
			break
		}
		line := w.buf[:idx]
		w.buf = w.buf[idx+1:]
		w.emit(ComposeLogLine{Service: w.service, Stream: w.stream, Line: string(line)})
	}
	return len(p), nil
}

// FlushRemainder 输出末尾不带换行的残余行（Docker 日志最后一行常无换行符）。
func (w *composeLineSplitter) FlushRemainder() {
	if len(w.buf) == 0 {
		return
	}
	line := string(w.buf)
	w.buf = nil
	w.emit(ComposeLogLine{Service: w.service, Stream: w.stream, Line: line})
}

// ProjectLogLines 一次性聚合项目各服务容器的历史日志，返回带服务/流标签的结构化行，
// 四种接入模式通用。TTY 容器为无头原始字节流，非 TTY 为 8 字节多路复用流，读取方式必须区分。
// 非 TTY 用两个 splitter 分别承接 stdout/stderr，既保留到达顺序又不丢失流标签。
func (s *Service) ProjectLogLines(ctx context.Context, n *model.Node, project string, opts ComposeLogOptions) ([]ComposeLogLine, error) {
	if strings.TrimSpace(project) == "" {
		return nil, errors.New("项目名不能为空")
	}
	services, err := s.ListComposeServices(ctx, n, project)
	if err != nil {
		return nil, err
	}
	if len(services) == 0 {
		return nil, fmt.Errorf("项目 %s 下没有容器，无日志可拉取", project)
	}
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}

	lines := make([]ComposeLogLine, 0)
	for _, svc := range services {
		detail, inspectErr := cli.ContainerInspect(ctx, svc.ContainerID)
		isTTY := inspectErr == nil && detail.Config != nil && detail.Config.Tty
		reader, logErr := cli.ContainerLogs(ctx, svc.ContainerID, container.LogsOptions{
			ShowStdout: true,
			ShowStderr: true,
			Tail:       tailOrDefault(opts.Tail),
			Timestamps: opts.Timestamps,
			Since:      opts.Since,
			Until:      opts.Until,
		})
		if logErr != nil {
			// 单服务失败不影响其余服务，作为一行 stderr 诊断回传，前端就地可见。
			lines = append(lines, ComposeLogLine{
				Service: svc.Service, Stream: "stderr", Line: "日志读取失败: " + logErr.Error(),
			})
			continue
		}
		collect := func(l ComposeLogLine) { lines = append(lines, l) }
		if isTTY {
			w := &composeLineSplitter{service: svc.Service, stream: "stdout", emit: collect}
			_, _ = io.Copy(w, reader)
			w.FlushRemainder()
		} else {
			stdoutW := &composeLineSplitter{service: svc.Service, stream: "stdout", emit: collect}
			stderrW := &composeLineSplitter{service: svc.Service, stream: "stderr", emit: collect}
			_, _ = stdcopy.StdCopy(stdoutW, stderrW, reader)
			stdoutW.FlushRemainder()
			stderrW.FlushRemainder()
		}
		_ = reader.Close()
	}
	return lines, nil
}

// ProjectLogStream 以 follow 模式并发订阅项目下各服务容器，把多路日志 fan-in 到单一 emit 回调，
// 由 handler 在唯一线程内编码 SSE（避免并发写 ResponseWriter）。emit 首次返回错误即取消全部容器读取。
func (s *Service) ProjectLogStream(ctx context.Context, n *model.Node, project string, opts ComposeLogOptions, emit func(ComposeLogLine) error) error {
	if strings.TrimSpace(project) == "" {
		return errors.New("项目名不能为空")
	}
	services, err := s.ListComposeServices(ctx, n, project)
	if err != nil {
		return err
	}
	if len(services) == 0 {
		return fmt.Errorf("项目 %s 下没有容器，无日志可拉取", project)
	}
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return err
	}

	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch := make(chan ComposeLogLine, 128)
	var wg sync.WaitGroup

	for _, svc := range services {
		detail, inspectErr := cli.ContainerInspect(streamCtx, svc.ContainerID)
		isTTY := inspectErr == nil && detail.Config != nil && detail.Config.Tty
		reader, logErr := cli.ContainerLogs(streamCtx, svc.ContainerID, container.LogsOptions{
			ShowStdout: true,
			ShowStderr: true,
			Follow:     true,
			Tail:       tailOrDefault(opts.Tail),
			Timestamps: opts.Timestamps,
			Since:      opts.Since,
			Until:      opts.Until,
		})
		if logErr != nil {
			select {
			case ch <- ComposeLogLine{Service: svc.Service, Stream: "stderr", Line: "日志读取失败: " + logErr.Error()}:
			case <-streamCtx.Done():
			}
			continue
		}
		wg.Add(1)
		go func(svc ComposeService, reader io.ReadCloser, isTTY bool) {
			defer wg.Done()
			defer reader.Close()
			// 通道发送在 streamCtx 取消后立即放弃，避免客户端断开时 goroutine 泄漏。
			send := func(l ComposeLogLine) {
				select {
				case ch <- l:
				case <-streamCtx.Done():
				}
			}
			if isTTY {
				w := &composeLineSplitter{service: svc.Service, stream: "stdout", emit: send}
				_, _ = io.Copy(w, reader)
				w.FlushRemainder()
				return
			}
			stdoutW := &composeLineSplitter{service: svc.Service, stream: "stdout", emit: send}
			stderrW := &composeLineSplitter{service: svc.Service, stream: "stderr", emit: send}
			_, _ = stdcopy.StdCopy(stdoutW, stderrW, reader)
			stdoutW.FlushRemainder()
			stderrW.FlushRemainder()
		}(svc, reader, isTTY)
	}

	// 所有读取 goroutine 退出后关闭通道，pump 随之结束；关闭动作独立 goroutine，不阻塞读取侧。
	go func() {
		wg.Wait()
		close(ch)
	}()

	var emitErr error
	for line := range ch {
		if emitErr != nil {
			continue // 首个 emit 失败后仍持续排空通道，防止读取 goroutine 阻塞
		}
		if err := emit(line); err != nil {
			emitErr = err
			cancel()
		}
	}
	return emitErr
}

// recordComposeAudit 记录 compose 编排动作审计，resource 取项目名或首个 compose 文件路径。
func (s *Service) recordComposeAudit(ctx context.Context, n *model.Node, in ComposeActionInput, cmd string, err error) {
	resource := firstNonEmptyStr(in.Project, firstOfSlice(in.Files))
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceCompose, resource, "compose."+in.Action, cmd, err)
}

// firstOfSlice 取切片首个非空元素，全空时返回空串。
func firstOfSlice(items []string) string {
	for _, it := range items {
		if strings.TrimSpace(it) != "" {
			return it
		}
	}
	return ""
}
