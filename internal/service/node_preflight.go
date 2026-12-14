package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/model"
)

// hostProbeTimeout 单次主机信息采集的总超时：预检脚本包含 sudo/snap 探测，
// 在慢节点上留足余量，同时避免请求无限挂起。
const hostProbeTimeout = 25 * time.Second

// 预检结论枚举：前端按该值决定提示样式与后续可执行动作。
const (
	PreflightReady         = "ready"
	PreflightNetwork       = "network"
	PreflightAuth          = "auth"
	PreflightHostKey       = "host_key"
	PreflightSSHFailed     = "ssh_failed"
	PreflightProbeFailed   = "probe_failed"
	PreflightDockerMissing = "docker_missing"
	PreflightDockerStopped = "docker_stopped"
	PreflightSocketMissing = "socket_missing"
	PreflightPermission    = "permission"
)

const defaultDaemonJSONPath = "/etc/docker/daemon.json"

// hostProbeScript 一次 SSH 会话内批量采集全部预检项。
//
// 约束：每项输出一行 KEY=VALUE 且值内不含换行（daemon.json 与 drop-in 用 base64 单行传输），
// 只用 POSIX sh 与常见工具，缺失命令一律降级为空值而不是报错退出。
const hostProbeScript = `
echo "HOSTNAME=$(hostname 2>/dev/null)"
echo "ARCH=$(uname -m 2>/dev/null)"
echo "KERNEL=$(uname -r 2>/dev/null)"
echo "WHOAMI=$(id -un 2>/dev/null)"
echo "UID=$(id -u 2>/dev/null)"
if [ -r /etc/os-release ]; then . /etc/os-release; fi
echo "OS_ID=$ID"
echo "OS_VERSION=$VERSION_ID"
echo "OS_NAME=$PRETTY_NAME"
echo "DOCKER_BIN=$(command -v docker 2>/dev/null)"
echo "DOCKERD_BIN=$(command -v dockerd 2>/dev/null)"
echo "DOCKER_VERSION=$(docker --version 2>/dev/null)"
echo "SYSTEMD=$( [ -d /run/systemd/system ] && echo yes || echo no )"
echo "SERVICE_ACTIVE=$(systemctl is-active docker 2>/dev/null)"
echo "SERVICE_ENABLED=$(systemctl is-enabled docker 2>/dev/null)"
echo "SOCKET=$( [ -S /var/run/docker.sock ] && echo yes || echo no )"
echo "SOCKET_RW=$( [ -r /var/run/docker.sock ] && [ -w /var/run/docker.sock ] && echo yes || echo no )"
echo "DAEMON_JSON=$( [ -f /etc/docker/daemon.json ] && echo yes || echo no )"
echo "DAEMON_JSON_B64=$( (cat /etc/docker/daemon.json 2>/dev/null || sudo -n cat /etc/docker/daemon.json 2>/dev/null) | base64 2>/dev/null | tr -d '\n')"
echo "PROXY_DROPIN=$( [ -f /etc/systemd/system/docker.service.d/http-proxy.conf ] && echo yes || echo no )"
echo "SUDO_BIN=$(command -v sudo 2>/dev/null)"
echo "SUDO_NOPASS=$(sudo -n true >/dev/null 2>&1 && echo yes || echo no)"
echo "SNAP_DOCKER=$(snap list docker >/dev/null 2>&1 && echo yes || echo no)"
echo "PODMAN_DOCKER=$(command -v podman-docker >/dev/null 2>&1 && echo yes || echo no)"
echo "SELINUX=$(command -v getenforce >/dev/null 2>&1 && getenforce 2>/dev/null)"
echo "FIREWALLD=$(systemctl is-active firewalld 2>/dev/null)"
echo "PKG_APT=$(command -v apt-get 2>/dev/null)"
echo "PKG_DNF=$(command -v dnf 2>/dev/null)"
echo "PKG_YUM=$(command -v yum 2>/dev/null)"
echo "PKG_APK=$(command -v apk 2>/dev/null)"
echo "END=1"
`

// InstallHint 按发行版生成的 Docker 安装命令（面板不代跑，由用户复制执行后重新检测）。
type InstallHint struct {
	Distro         string   `json:"distro"`
	PackageManager string   `json:"package_manager"`
	Steps          []string `json:"steps"`
	Note           string   `json:"note"`
}

// PreflightReport 节点预检诊断结果：先判 SSH 可达性，再分「未装 Docker / 服务未启动 /
// socket 缺失 / 权限不足 / 就绪」给出明确结论，前端据此渲染诊断卡片与安装指引。
type PreflightReport struct {
	CheckedAt time.Time `json:"checked_at"`
	NodeName  string    `json:"node_name"`
	Address   string    `json:"address"`
	Verdict   string    `json:"verdict"`
	Summary   string    `json:"summary"`

	TCPReachable bool   `json:"tcp_reachable"`
	SSHReachable bool   `json:"ssh_reachable"`
	Error        string `json:"error"`

	Hostname      string `json:"hostname"`
	OSName        string `json:"os_name"`
	OSID          string `json:"os_id"`
	OSVersion     string `json:"os_version"`
	Arch          string `json:"arch"`
	KernelVersion string `json:"kernel_version"`
	LoginUser     string `json:"login_user"`
	IsRoot        bool   `json:"is_root"`
	SudoAvailable bool   `json:"sudo_available"`
	SudoNoPass    bool   `json:"sudo_nopass"`
	Systemd       bool   `json:"systemd"`

	DockerInstalled   bool   `json:"docker_installed"`
	DockerPath        string `json:"docker_path"`
	DockerVersion     string `json:"docker_version"`
	ServiceActive     bool   `json:"service_active"`
	ServiceState      string `json:"service_state"`
	ServiceEnabled    bool   `json:"service_enabled"`
	SocketPath        string `json:"socket_path"`
	SocketExists      bool   `json:"socket_exists"`
	SocketAccessible  bool   `json:"socket_accessible"`
	DaemonJSONPath    string `json:"daemon_json_path"`
	DaemonJSONExists  bool   `json:"daemon_json_exists"`
	DaemonJSONRaw     string `json:"daemon_json_raw"`
	ProxyDropinExists bool   `json:"proxy_dropin_exists"`
	SnapDocker        bool   `json:"snap_docker"`
	PodmanDocker      bool   `json:"podman_docker"`
	SELinux           string `json:"selinux"`
	FirewalldActive   bool   `json:"firewalld_active"`

	Issues  []string     `json:"issues"`
	Install *InstallHint `json:"install"`
}

// Preflight 对给定（可能尚未落库的）SSH 节点配置做预检诊断。
// 连接类失败不返回 error 而是落到 Verdict/Summary，让前端始终能展示结构化结论。
func (s *Service) Preflight(ctx context.Context, n *model.Node) (*PreflightReport, error) {
	if err := validateNode(n); err != nil {
		return nil, err
	}
	if n.Mode != model.NodeModeSSH {
		return nil, errors.New("预检诊断仅支持 SSH 接入节点；本机/TCP/TLS 节点没有主机命令通道")
	}
	socket := n.SocketPath
	if socket == "" {
		socket = "/var/run/docker.sock"
	}
	rep := &PreflightReport{
		CheckedAt:      time.Now(),
		NodeName:       n.Name,
		Address:        n.Address,
		SocketPath:     socket,
		DaemonJSONPath: defaultDaemonJSONPath,
	}

	// 第一阶段：TCP 可达性。与 SSH 握手分开判定，才能区分「网络不通」与「认证失败」。
	dialCtx, cancel := context.WithTimeout(ctx, s.manager.DialTimeout())
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dialCtx, "tcp", n.Address)
	if err != nil {
		rep.Verdict = PreflightNetwork
		rep.Error = err.Error()
		rep.Summary = fmt.Sprintf("无法建立 TCP 连接（%s）：网络不通、端口未开放或被防火墙拦截。", n.Address)
		return rep, nil
	}
	_ = conn.Close()
	rep.TCPReachable = true

	// 第二阶段：SSH 建链（一次性连接，不写入客户端缓存）。
	sshClient, err := s.manager.DialSSH(ctx, n)
	if err != nil {
		rep.Error = err.Error()
		rep.Verdict, rep.Summary = classifySSHError(err)
		return rep, nil
	}
	defer sshClient.Close()
	rep.SSHReachable = true

	// 第三阶段：单脚本批量采集，解析后给出结论。
	probeCtx, probeCancel := context.WithTimeout(ctx, hostProbeTimeout)
	defer probeCancel()
	out, err := dockclient.RunCommandOn(probeCtx, sshClient, hostProbeScript)
	if err != nil {
		rep.Verdict = PreflightProbeFailed
		rep.Error = err.Error()
		rep.Summary = "SSH 已连通，但采集主机信息失败：" + err.Error()
		return rep, nil
	}
	fields := parseProbeOutput(out)
	applyProbeFields(rep, fields)
	finishPreflight(rep, fields)
	return rep, nil
}

// classifySSHError 按错误文本区分主机密钥、认证与其它握手失败。
// dockclient 在建链阶段把 TCP 失败与握手失败分别包装成不同前缀，这里据此归类。
func classifySSHError(err error) (verdict, summary string) {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "主机密钥"):
		return PreflightHostKey, "SSH 主机密钥校验未通过：请在节点设置中勾选「跳过主机密钥校验」或录入指纹后重试。"
	case strings.Contains(msg, "unable to authenticate"), strings.Contains(msg, "no supported methods"),
		strings.Contains(msg, "handshake failed"), strings.Contains(msg, "握手失败"):
		return PreflightAuth, "SSH 认证失败：用户名、密码或私钥与该主机不匹配。"
	default:
		return PreflightSSHFailed, "SSH 连接失败：" + msg
	}
}

// parseProbeOutput 把 KEY=VALUE 行解析为 map；仅取第一个 '=' 之后的内容，值内允许出现 '='。
func parseProbeOutput(out string) map[string]string {
	fields := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		key, value, ok := strings.Cut(line, "=")
		if !ok || key == "" {
			continue
		}
		fields[key] = value
	}
	return fields
}

func applyProbeFields(rep *PreflightReport, p map[string]string) {
	rep.Hostname = p["HOSTNAME"]
	rep.OSName = p["OS_NAME"]
	rep.OSID = p["OS_ID"]
	rep.OSVersion = p["OS_VERSION"]
	rep.Arch = p["ARCH"]
	rep.KernelVersion = p["KERNEL"]
	rep.LoginUser = p["WHOAMI"]
	rep.IsRoot = p["UID"] == "0"
	rep.SudoAvailable = p["SUDO_BIN"] != ""
	rep.SudoNoPass = p["SUDO_NOPASS"] == "yes"
	rep.Systemd = p["SYSTEMD"] == "yes"
	rep.DockerPath = p["DOCKER_BIN"]
	rep.DockerVersion = strings.TrimSpace(p["DOCKER_VERSION"])
	rep.DockerInstalled = p["DOCKER_BIN"] != "" || p["DOCKERD_BIN"] != ""
	rep.ServiceState = strings.TrimSpace(p["SERVICE_ACTIVE"])
	rep.ServiceActive = rep.ServiceState == "active"
	rep.ServiceEnabled = strings.TrimSpace(p["SERVICE_ENABLED"]) == "enabled"
	rep.SocketExists = p["SOCKET"] == "yes"
	rep.SocketAccessible = p["SOCKET_RW"] == "yes"
	rep.DaemonJSONExists = p["DAEMON_JSON"] == "yes"
	rep.DaemonJSONRaw = decodeBase64(p["DAEMON_JSON_B64"])
	rep.ProxyDropinExists = p["PROXY_DROPIN"] == "yes"
	rep.SnapDocker = p["SNAP_DOCKER"] == "yes"
	rep.PodmanDocker = p["PODMAN_DOCKER"] == "yes"
	rep.SELinux = strings.TrimSpace(p["SELINUX"])
	rep.FirewalldActive = strings.TrimSpace(p["FIREWALLD"]) == "active"
}

// finishPreflight 汇总结论与告警项，前端直接消费。
func finishPreflight(rep *PreflightReport, p map[string]string) {
	switch {
	case !rep.DockerInstalled:
		rep.Verdict = PreflightDockerMissing
		rep.Summary = "SSH 已连通，但主机未发现 Docker；按下方命令安装后可点「重新检测」。"
		rep.Install = buildInstallHint(rep, p)
	case rep.SnapDocker:
		rep.Verdict = PreflightDockerStopped
		rep.Summary = "检测到 snap 安装的 Docker：面板可通过 socket 纳管，但 /etc/docker/daemon.json 与 systemd drop-in 对该安装方式不生效。"
	case !rep.Systemd:
		rep.Verdict = PreflightDockerStopped
		rep.Summary = "主机没有运行 systemd，无法用 systemctl 管理 Docker 服务；请确认 Docker 的启动方式（OpenRC/snap）。"
	case !rep.ServiceActive:
		rep.Verdict = PreflightDockerStopped
		rep.Summary = fmt.Sprintf("Docker 已安装但服务未运行（systemctl is-active 返回 %s）；请执行 systemctl start docker 后重新检测。", valueOr(rep.ServiceState, "unknown"))
	case !rep.SocketExists:
		rep.Verdict = PreflightSocketMissing
		rep.Summary = "Docker 服务运行中但未发现 /var/run/docker.sock，请检查 daemon 配置中的 hosts 项。"
	case !rep.IsRoot && !rep.SocketAccessible:
		rep.Verdict = PreflightPermission
		rep.Summary = "当前 SSH 用户无权访问 Docker socket；请改用 root，或把该用户加入 docker 组后重新检测。"
	default:
		rep.Verdict = PreflightReady
		rep.Summary = "节点就绪：SSH 可达、Docker 服务运行中，登录用户可直接访问 socket。"
	}

	if rep.SnapDocker {
		rep.Issues = append(rep.Issues, "检测到 snap 安装的 Docker：daemon.json / systemd drop-in 配置方式不适用。")
	}
	if rep.PodmanDocker {
		rep.Issues = append(rep.Issues, "检测到 podman-docker：docker 命令可能指向 podman，面板需连真正的 Docker daemon。")
	}
	if !rep.Systemd && rep.DockerInstalled {
		rep.Issues = append(rep.Issues, "未运行 systemd：无法用 systemctl 重启/探活 Docker。")
	}
	if rep.SELinux == "Enforcing" {
		rep.Issues = append(rep.Issues, "SELinux 处于 Enforcing：自定义 data-root 等目录变更可能被拒绝，必要时先调整策略。")
	}
	if rep.FirewalldActive {
		rep.Issues = append(rep.Issues, "firewalld 正在运行：容器端口映射需放行对应端口。")
	}
	if !rep.IsRoot && !rep.SudoNoPass && rep.SudoAvailable {
		rep.Issues = append(rep.Issues, "当前用户 sudo 需要密码：daemon 配置写入需要 root 或免密 sudo。")
	}
	if !rep.IsRoot && !rep.SudoAvailable {
		rep.Issues = append(rep.Issues, "当前用户没有 sudo：daemon 配置写入需要 root 或免密 sudo。")
	}
	if rep.DaemonJSONRaw != "" && !daemonJSONValid(rep.DaemonJSONRaw) {
		rep.Issues = append(rep.Issues, "现有 /etc/docker/daemon.json 不是合法 JSON：面板会拒绝写入，请先修正。")
	}
}

// buildInstallHint 按包管理器生成安装命令；非 root 时统一加 sudo 前缀。
func buildInstallHint(rep *PreflightReport, p map[string]string) *InstallHint {
	prefix := ""
	if !rep.IsRoot {
		prefix = "sudo "
	}
	hint := &InstallHint{
		Note: "面板不会自动安装。请复制命令到该主机执行（未使用 root 时命令已带 sudo），完成后点「重新检测」。国内网络可用安装脚本的阿里云镜像；如需代理，先执行 export https_proxy=http://user:pass@host:port 与 export http_proxy=...。",
	}
	switch {
	case p["PKG_APK"] != "":
		hint.Distro = "Alpine（apk）"
		hint.PackageManager = "apk"
		hint.Steps = []string{
			prefix + "apk add docker docker-cli-compose",
			prefix + "rc-update add docker default",
			prefix + "service docker start",
			"docker info --format '{{.ServerVersion}}'",
		}
	default:
		// apt / dnf / yum 统一走官方安装脚本，脚本自身按发行版选源。
		label, pm := "Debian / Ubuntu（apt）", "apt"
		if p["PKG_APK"] == "" && p["PKG_APT"] == "" {
			label, pm = "CentOS / RHEL / Fedora（dnf/yum）", "dnf"
		}
		if p["PKG_DNF"] == "" && p["PKG_YUM"] == "" && p["PKG_APT"] == "" {
			label, pm = "通用（官方安装脚本）", "unknown"
		}
		hint.Distro = label
		hint.PackageManager = pm
		pipe := "sh"
		if !rep.IsRoot {
			pipe = "sudo sh"
		}
		hint.Steps = []string{
			prefix + "curl -fsSL https://get.docker.com | " + pipe + " -s -- --mirror Aliyun",
			prefix + "systemctl enable --now docker",
			"docker info --format '{{.ServerVersion}}'",
		}
	}
	return hint
}

func decodeBase64(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return ""
	}
	return string(raw)
}

func valueOr(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}
