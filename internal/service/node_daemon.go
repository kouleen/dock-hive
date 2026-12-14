package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/kouleen/dock-hive/internal/model"
)

const (
	// daemonJSONPath Docker daemon 主配置文件路径。
	daemonJSONPath = "/etc/docker/daemon.json"
	// daemonProxyDropinPath Docker 服务的 systemd drop-in（代理配置写在这里而不是 daemon.json）。
	daemonProxyDropinPath = "/etc/systemd/system/docker.service.d/http-proxy.conf"
	// daemonApplyTimeout 一次配置应用（含备份、重启、探活、回滚）的总超时。
	daemonApplyTimeout = 3 * time.Minute
)

// daemonConfigScript 读取 daemon 配置现状（含运行中容器数，供重启前影响提示使用）。
const daemonConfigScript = `
echo "UID=$(id -u 2>/dev/null)"
echo "SUDO_NOPASS=$(sudo -n true >/dev/null 2>&1 && echo yes || echo no)"
echo "SNAP_DOCKER=$(snap list docker >/dev/null 2>&1 && echo yes || echo no)"
echo "SYSTEMD=$( [ -d /run/systemd/system ] && echo yes || echo no )"
echo "SERVICE_ACTIVE=$(systemctl is-active docker 2>/dev/null)"
echo "DOCKER_VERSION=$(docker info --format '{{.ServerVersion}}' 2>/dev/null)"
echo "RUNNING=$(docker ps -q 2>/dev/null | wc -l | tr -d ' ')"
echo "DAEMON_JSON_EXISTS=$( [ -f /etc/docker/daemon.json ] && echo yes || echo no )"
echo "DAEMON_JSON_B64=$( (cat /etc/docker/daemon.json 2>/dev/null || sudo -n cat /etc/docker/daemon.json 2>/dev/null) | base64 2>/dev/null | tr -d '\n')"
echo "DROPIN_B64=$( (cat /etc/systemd/system/docker.service.d/http-proxy.conf 2>/dev/null || sudo -n cat /etc/systemd/system/docker.service.d/http-proxy.conf 2>/dev/null) | base64 2>/dev/null | tr -d '\n')"
echo "END=1"
`

// DaemonConfigView 节点 Docker daemon 配置现状：daemon.json 原文/解析结果、
// 代理 drop-in 现状、重启影响（运行中容器数）与可写条件。
type DaemonConfigView struct {
	DaemonJSONPath    string         `json:"daemon_json_path"`
	ProxyDropinPath   string         `json:"proxy_dropin_path"`
	DaemonJSONExists  bool           `json:"daemon_json_exists"`
	DaemonJSONRaw     string         `json:"daemon_json_raw"`
	DaemonJSON        map[string]any `json:"daemon_json"`
	ParseError        string         `json:"parse_error"`
	RegistryMirrors   []string       `json:"registry_mirrors"`
	PreservedKeys     []string       `json:"preserved_keys"`
	ProxyDropinExists bool           `json:"proxy_dropin_exists"`
	ProxyDropinRaw    string         `json:"proxy_dropin_raw"`
	HTTPProxy         string         `json:"http_proxy"`
	HTTPSProxy        string         `json:"https_proxy"`
	NoProxy           string         `json:"no_proxy"`
	DockerActive      bool           `json:"docker_active"`
	DockerVersion     string         `json:"docker_version"`
	RunningContainers int            `json:"running_containers"`
	IsRoot            bool           `json:"is_root"`
	SudoNoPass        bool           `json:"sudo_nopass"`
	SnapDocker        bool           `json:"snap_docker"`
	Systemd           bool           `json:"systemd"`
	CanManage         bool           `json:"can_manage"`
	ManageBlockReason string         `json:"manage_block_reason"`
}

// DaemonConfigInput 应用 daemon 配置的请求体。
//
// RegistryMirrors 为 nil 表示不改动，空数组表示删除该项；代理三项全空表示移除 drop-in。
type DaemonConfigInput struct {
	RegistryMirrors []string `json:"registry_mirrors"`
	HTTPProxy       string   `json:"http_proxy"`
	HTTPSProxy      string   `json:"https_proxy"`
	NoProxy         string   `json:"no_proxy"`
	Restart         bool     `json:"restart"`
}

// DaemonApplyResult 配置应用结果：步骤输出、备份路径、是否重启/回滚。
type DaemonApplyResult struct {
	Success    bool   `json:"success"`
	Message    string `json:"message"`
	Output     string `json:"output"`
	DaemonJSON string `json:"daemon_json"`
	BackupPath string `json:"backup_path"`
	Restarted  bool   `json:"restarted"`
	RolledBack bool   `json:"rolled_back"`
}

// DaemonConfig 读取节点 Docker daemon 配置现状。
func (s *Service) DaemonConfig(ctx context.Context, n *model.Node) (*DaemonConfigView, error) {
	if n.Mode != model.NodeModeSSH {
		return nil, errors.New("daemon 配置管理仅支持 SSH 接入节点；本机/TCP/TLS 节点没有主机命令通道")
	}
	readCtx, cancel := context.WithTimeout(ctx, hostProbeTimeout)
	defer cancel()
	out, err := s.manager.RunCommandContext(readCtx, n, daemonConfigScript)
	if err != nil {
		return nil, err
	}
	f := parseProbeOutput(out)
	raw := decodeBase64(f["DAEMON_JSON_B64"])
	dropin := decodeBase64(f["DROPIN_B64"])

	view := &DaemonConfigView{
		DaemonJSONPath:    daemonJSONPath,
		ProxyDropinPath:   daemonProxyDropinPath,
		DaemonJSONExists:  f["DAEMON_JSON_EXISTS"] == "yes",
		DaemonJSONRaw:     raw,
		ProxyDropinExists: dropin != "",
		ProxyDropinRaw:    dropin,
		DockerActive:      strings.TrimSpace(f["SERVICE_ACTIVE"]) == "active",
		DockerVersion:     strings.TrimSpace(f["DOCKER_VERSION"]),
		IsRoot:            f["UID"] == "0",
		SudoNoPass:        f["SUDO_NOPASS"] == "yes",
		SnapDocker:        f["SNAP_DOCKER"] == "yes",
		Systemd:           f["SYSTEMD"] == "yes",
	}
	fmt.Sscanf(strings.TrimSpace(f["RUNNING"]), "%d", &view.RunningContainers)

	if raw != "" {
		obj, parseErr := parseJSONObject(raw)
		if parseErr != nil {
			view.ParseError = "现有 daemon.json 不是合法 JSON：" + parseErr.Error()
		} else {
			view.DaemonJSON = obj
			view.RegistryMirrors = realStringSlice(obj["registry-mirrors"])
			view.PreservedKeys = preservedDaemonKeys(obj)
		}
	}
	if view.DaemonJSON == nil {
		view.RegistryMirrors = []string{}
		view.PreservedKeys = []string{}
	}
	view.HTTPProxy = proxyEnvValue(dropin, "HTTP_PROXY")
	view.HTTPSProxy = proxyEnvValue(dropin, "HTTPS_PROXY")
	view.NoProxy = proxyEnvValue(dropin, "NO_PROXY")

	switch {
	case view.SnapDocker:
		view.ManageBlockReason = "检测到 snap 安装的 Docker，daemon.json 与 systemd drop-in 对该安装方式不生效"
	case !view.Systemd:
		view.ManageBlockReason = "主机没有运行 systemd，无法 daemon-reload / 重启 Docker"
	case !view.IsRoot && !view.SudoNoPass:
		view.ManageBlockReason = "写入 /etc 需要 root 或免密 sudo，当前 SSH 用户两者都不满足"
	default:
		view.CanManage = true
	}
	return view, nil
}

// ApplyDaemonConfig 合并并写入 daemon.json 与代理 drop-in，重启/探活失败时自动回滚。
// onLine 逐行回调执行过程，由 HTTP 层转成 SSE 帧实时展示。
func (s *Service) ApplyDaemonConfig(ctx context.Context, n *model.Node, in DaemonConfigInput, onLine func(string)) (*DaemonApplyResult, error) {
	if n.Mode != model.NodeModeSSH {
		return nil, errors.New("daemon 配置管理仅支持 SSH 接入节点；本机/TCP/TLS 节点没有主机命令通道")
	}
	if onLine == nil {
		onLine = func(string) {}
	}
	applyCtx, cancel := context.WithTimeout(ctx, daemonApplyTimeout)
	defer cancel()

	res := &DaemonApplyResult{}
	var bufs strings.Builder
	logf := func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		bufs.WriteString(line + "\n")
		onLine(line)
	}

	logf("① 读取现有配置…")
	current, err := s.DaemonConfig(applyCtx, n)
	if err != nil {
		res.Output = bufs.String()
		return res, fmt.Errorf("读取现有 daemon 配置失败: %w", err)
	}
	if current.SnapDocker {
		res.Output = bufs.String()
		return res, errors.New("检测到 snap 安装的 Docker，无法通过 daemon.json 管理配置")
	}
	if !current.Systemd {
		res.Output = bufs.String()
		return res, errors.New("主机没有运行 systemd，无法执行 daemon-reload 与重启")
	}
	if !current.IsRoot && !current.SudoNoPass {
		res.Output = bufs.String()
		return res, errors.New("写入 /etc 需要 root 或免密 sudo，请先用 root 账号接入或为该用户配置免密 sudo")
	}
	if current.ParseError != "" && current.DaemonJSON == nil {
		res.Output = bufs.String()
		return res, errors.New(current.ParseError + "；面板不会覆盖无法解析的文件，请先在主机上修正")
	}
	sudo := ""
	if !current.IsRoot {
		sudo = "sudo -n "
	}
	logf("   现有 daemon.json：%s", describeDaemonFile(current.DaemonJSONExists, len(current.DaemonJSONRaw)))

	// ② 合并：只改 registry-mirrors，其余键原样保留；nil 表示不改动。
	obj := map[string]any{}
	for k, v := range current.DaemonJSON {
		obj[k] = v
	}
	if in.RegistryMirrors != nil {
		mirrors := mergeRegistryMirrors(obj, in.RegistryMirrors)
		logf("② 镜像加速：%s", describeMirrors(mirrors))
	} else {
		logf("② 镜像加速：保持现有 %d 项", len(current.RegistryMirrors))
	}
	mergedRaw, err := marshalDaemonJSON(obj)
	if err != nil {
		res.Output = bufs.String()
		return res, fmt.Errorf("生成 daemon.json 失败: %w", err)
	}

	ts := time.Now().Format("20060102150405")
	backupPath := daemonJSONPath + ".bak." + ts
	if current.DaemonJSONExists {
		if _, err := s.runStep(applyCtx, n, logf, "③ 备份现有 daemon.json → "+backupPath,
			sudo+"cp -a "+daemonJSONPath+" "+backupPath); err != nil {
			res.Output = bufs.String()
			return res, fmt.Errorf("备份 daemon.json 失败: %w", err)
		}
		res.BackupPath = backupPath
	}

	proxyConf := buildProxyDropin(in)
	if _, err := s.runStep(applyCtx, n, logf, "④ 写入 /etc/docker/daemon.json", writeFileCommand(sudo, daemonJSONPath, mergedRaw)); err != nil {
		res.Output = bufs.String()
		return res, fmt.Errorf("写入 daemon.json 失败: %w", err)
	}
	res.DaemonJSON = mergedRaw

	dropinBackup := daemonProxyDropinPath + ".bak." + ts
	dropinHad := current.ProxyDropinExists
	if proxyConf == "" {
		if dropinHad {
			if _, err := s.runStep(applyCtx, n, logf, "⑤ 移除代理 drop-in（代理三项均为空）",
				sudo+"cp -a "+daemonProxyDropinPath+" "+dropinBackup+" && "+sudo+"rm -f "+daemonProxyDropinPath); err != nil {
				s.rollbackDaemon(applyCtx, n, sudo, current, backupPath, dropinBackup, logf)
				res.RolledBack = true
				res.Output = bufs.String()
				return res, fmt.Errorf("移除代理 drop-in 失败: %w", err)
			}
		} else {
			logf("⑤ 代理：未配置，跳过 drop-in")
		}
	} else {
		if dropinHad {
			if _, err := s.runStep(applyCtx, n, logf, "⑤ 备份现有代理 drop-in → "+dropinBackup,
				sudo+"cp -a "+daemonProxyDropinPath+" "+dropinBackup); err != nil {
				s.rollbackDaemon(applyCtx, n, sudo, current, backupPath, dropinBackup, logf)
				res.RolledBack = true
				res.Output = bufs.String()
				return res, fmt.Errorf("备份代理 drop-in 失败: %w", err)
			}
		}
		if _, err := s.runStep(applyCtx, n, logf, "⑤ 写入代理 drop-in "+daemonProxyDropinPath,
			sudo+"mkdir -p /etc/systemd/system/docker.service.d && "+writeFileCommand(sudo, daemonProxyDropinPath, proxyConf)); err != nil {
			s.rollbackDaemon(applyCtx, n, sudo, current, backupPath, dropinBackup, logf)
			res.RolledBack = true
			res.Output = bufs.String()
			return res, fmt.Errorf("写入代理 drop-in 失败: %w", err)
		}
	}

	if _, err := s.runStep(applyCtx, n, logf, "⑥ systemctl daemon-reload", sudo+"systemctl daemon-reload"); err != nil {
		s.rollbackDaemon(applyCtx, n, sudo, current, backupPath, dropinBackup, logf)
		res.RolledBack = true
		res.Output = bufs.String()
		return res, fmt.Errorf("daemon-reload 失败: %w", err)
	}

	if !in.Restart {
		logf("⑦ 未勾选重启：配置已写入，将在 Docker 下次重启后生效")
		res.Success = true
		res.Message = "配置已写入；Docker 未重启，需在下次重启后生效。"
		res.Output = bufs.String()
		s.manager.Invalidate(n.ID)
		s.recordAudit(applyCtx, n.ID, n.Name, model.ResourceNode, n.Name, "node.daemon_config", describeApply(in, false), nil)
		return res, nil
	}

	logf("⑦ 重启 Docker（当前运行 %d 个容器，会短暂中断）", current.RunningContainers)
	if _, err := s.runStep(applyCtx, n, logf, "   systemctl restart docker", sudo+"systemctl restart docker"); err != nil {
		return s.failAndRollback(applyCtx, n, sudo, current, backupPath, dropinBackup, res, &bufs, logf, "重启 Docker 失败", err)
	}
	res.Restarted = true
	if err := s.waitDockerReady(applyCtx, n, sudo, logf); err != nil {
		return s.failAndRollback(applyCtx, n, sudo, current, backupPath, dropinBackup, res, &bufs, logf, "Docker 重启后未就绪", err)
	}

	res.Success = true
	res.Message = fmt.Sprintf("配置已生效：Docker %s 运行中。", valueOr(current.DockerVersion, "已重启"))
	res.Output = bufs.String()
	// Docker socket 随服务重启重建，丢弃缓存连接，后续请求重新拨号。
	s.manager.Invalidate(n.ID)
	s.recordAudit(applyCtx, n.ID, n.Name, model.ResourceNode, n.Name, "node.daemon_config", describeApply(in, true), nil)
	logf("✅ 配置应用成功")
	return res, nil
}

// failAndRollback 统一处理重启类失败：回滚文件并尽量恢复原服务状态。
func (s *Service) failAndRollback(ctx context.Context, n *model.Node, sudo string, current *DaemonConfigView,
	backupPath, dropinBackup string, res *DaemonApplyResult, bufs *strings.Builder, logf func(string, ...any), reason string, cause error) (*DaemonApplyResult, error) {
	logf("❌ %s：%v", reason, cause)
	logf("↩ 开始回滚…")
	s.rollbackDaemon(ctx, n, sudo, current, backupPath, dropinBackup, logf)
	res.RolledBack = true
	res.Output = bufs.String()
	s.manager.Invalidate(n.ID)
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceNode, n.Name, "node.daemon_config", reason+"，已回滚", cause)
	return res, fmt.Errorf("%s: %w（已回滚到修改前配置）", reason, cause)
}

// rollbackDaemon 恢复 daemon.json 与代理 drop-in 到修改前状态，并尽力重启服务。
func (s *Service) rollbackDaemon(ctx context.Context, n *model.Node, sudo string, current *DaemonConfigView,
	backupPath, dropinBackup string, logf func(string, ...any)) {
	if current.DaemonJSONExists {
		if _, err := s.runStep(ctx, n, logf, "   恢复 daemon.json", sudo+"cp -a "+backupPath+" "+daemonJSONPath); err != nil {
			logf("   恢复 daemon.json 失败：%v", err)
		}
	} else {
		if _, err := s.runStep(ctx, n, logf, "   删除新建的 daemon.json", sudo+"rm -f "+daemonJSONPath); err != nil {
			logf("   删除 daemon.json 失败：%v", err)
		}
	}
	if current.ProxyDropinExists {
		if _, err := s.runStep(ctx, n, logf, "   恢复代理 drop-in", sudo+"cp -a "+dropinBackup+" "+daemonProxyDropinPath); err != nil {
			logf("   恢复代理 drop-in 失败：%v", err)
		}
	} else {
		if _, err := s.runStep(ctx, n, logf, "   删除代理 drop-in", sudo+"rm -f "+daemonProxyDropinPath); err != nil {
			logf("   删除代理 drop-in 失败：%v", err)
		}
	}
	if _, err := s.runStep(ctx, n, logf, "   daemon-reload", sudo+"systemctl daemon-reload"); err != nil {
		logf("   daemon-reload 失败：%v", err)
	}
	if _, err := s.runStep(ctx, n, logf, "   restart docker", sudo+"systemctl restart docker"); err != nil {
		logf("   重启 Docker 失败：%v", err)
		return
	}
	if err := s.waitDockerReady(ctx, n, sudo, logf); err != nil {
		logf("   回滚后 Docker 仍未就绪：%v", err)
	}
	logf("↩ 已回滚到修改前配置")
}

// waitDockerReady 重启后轮询服务状态与 Docker 版本，最多等 10 秒。
func (s *Service) waitDockerReady(ctx context.Context, n *model.Node, sudo string, logf func(string, ...any)) error {
	var lastErr error
	for i := 0; i < 10; i++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
		state, err := s.manager.RunCommandContext(ctx, n, sudo+"systemctl is-active docker")
		if err != nil {
			lastErr = err
			continue
		}
		if strings.TrimSpace(state) != "active" {
			lastErr = fmt.Errorf("systemctl is-active 返回 %s", strings.TrimSpace(state))
			continue
		}
		version, err := s.manager.RunCommandContext(ctx, n, sudo+"docker info --format '{{.ServerVersion}}'")
		if err != nil {
			lastErr = err
			continue
		}
		logf("   探活通过：Docker %s", strings.TrimSpace(version))
		return nil
	}
	if lastErr == nil {
		lastErr = errors.New("等待超时")
	}
	return lastErr
}

// runStep 执行一条维护命令并回显输出；空输出不额外打行，避免刷屏。
func (s *Service) runStep(ctx context.Context, n *model.Node, logf func(string, ...any), label, cmd string) (string, error) {
	logf("→ %s", label)
	out, err := s.manager.RunCommandContext(ctx, n, cmd)
	out = strings.TrimSpace(out)
	if err != nil {
		return out, err
	}
	if out != "" {
		logf("   %s", truncateLines(out, 6, 400))
	}
	return out, nil
}

// writeFileCommand 用 base64 传输文件内容，规避引号/换行在远端 shell 中的转义问题。
func writeFileCommand(sudo, path, content string) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(content))
	return "printf '%s' '" + encoded + "' | base64 -d | " + sudo + "tee " + path + " > /dev/null"
}

// buildProxyDropin 生成 systemd drop-in 内容；三项全空返回空串表示移除。
func buildProxyDropin(in DaemonConfigInput) string {
	httpProxy := strings.TrimSpace(in.HTTPProxy)
	httpsProxy := strings.TrimSpace(in.HTTPSProxy)
	noProxy := strings.TrimSpace(in.NoProxy)
	if httpProxy == "" && httpsProxy == "" && noProxy == "" {
		return ""
	}
	var envs []string
	if httpProxy != "" {
		envs = append(envs, `"HTTP_PROXY=`+escapeEnvValue(httpProxy)+`"`)
	}
	if httpsProxy != "" {
		envs = append(envs, `"HTTPS_PROXY=`+escapeEnvValue(httpsProxy)+`"`)
	}
	if noProxy != "" {
		envs = append(envs, `"NO_PROXY=`+escapeEnvValue(noProxy)+`"`)
	}
	return "[Service]\nEnvironment=" + strings.Join(envs, " ") + "\n"
}

// escapeEnvValue 去掉会破坏 systemd Environment 引号语法的字符。
func escapeEnvValue(v string) string {
	return strings.NewReplacer(`"`, "", "\n", "", "\r", "").Replace(v)
}

func describeDaemonFile(exists bool, size int) string {
	if !exists {
		return "不存在"
	}
	return fmt.Sprintf("存在（%d 字节）", size)
}

func describeMirrors(mirrors []string) string {
	if len(mirrors) == 0 {
		return "清空"
	}
	return fmt.Sprintf("%d 项：%s", len(mirrors), strings.Join(mirrors, ", "))
}

func describeApply(in DaemonConfigInput, restarted bool) string {
	parts := []string{fmt.Sprintf("registry-mirrors=%d 项", len(normalizeMirrors(in.RegistryMirrors)))}
	if strings.TrimSpace(in.HTTPProxy) != "" || strings.TrimSpace(in.HTTPSProxy) != "" || strings.TrimSpace(in.NoProxy) != "" {
		parts = append(parts, "已配置代理 drop-in")
	} else {
		parts = append(parts, "未配置代理")
	}
	if restarted {
		parts = append(parts, "已重启 Docker")
	} else {
		parts = append(parts, "未重启")
	}
	return strings.Join(parts, "；")
}

// parseJSONObject 解析 daemon.json 为对象；UseNumber 保证未改动的数值键原样写回。
func parseJSONObject(raw string) (map[string]any, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return nil, err
	}
	if obj == nil {
		return nil, errors.New("顶层不是 JSON 对象")
	}
	return obj, nil
}

func marshalDaemonJSON(obj map[string]any) (string, error) {
	raw, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return "", err
	}
	return string(raw) + "\n", nil
}

// daemonJSONValid 判断一段文本是否为合法 JSON 对象。
func daemonJSONValid(raw string) bool {
	_, err := parseJSONObject(raw)
	return err == nil
}

// preservedDaemonKeys 列出本次不会被面板改写的键，用于前端提示「其余配置原样保留」。
func preservedDaemonKeys(obj map[string]any) []string {
	keys := make([]string, 0, len(obj))
	for k := range obj {
		if k == "registry-mirrors" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// mergeRegistryMirrors 把镜像加速合并进 daemon.json 对象：空列表表示删除该键，其余键不动。
func mergeRegistryMirrors(obj map[string]any, in []string) []string {
	mirrors := normalizeMirrors(in)
	if len(mirrors) == 0 {
		delete(obj, "registry-mirrors")
		return mirrors
	}
	obj["registry-mirrors"] = mirrors
	return mirrors
}

// normalizeMirrors 去空白、去重并保持输入顺序。
func normalizeMirrors(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, m := range in {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		if _, ok := seen[m]; ok {
			continue
		}
		seen[m] = struct{}{}
		out = append(out, m)
	}
	return out
}

// realStringSlice 把 JSON 数组值转为字符串切片，非数组或含非字符串元素时降级为空。
func realStringSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		if ss, ok := v.([]string); ok {
			return ss
		}
		return []string{}
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// proxyEnvValue 从 systemd drop-in 文本中读取某个代理环境变量的值。
func proxyEnvValue(raw, key string) string {
	idx := strings.Index(raw, key+"=")
	if idx < 0 {
		return ""
	}
	rest := raw[idx+len(key)+1:]
	end := strings.IndexAny(rest, "\" \n\r")
	if end < 0 {
		return rest
	}
	return rest[:end]
}

// truncateLines 按行数/字符数截断命令输出，避免大段内容把前端日志区刷爆。
func truncateLines(s string, maxLines, maxChars int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > maxLines {
		lines = append(lines[:maxLines], fmt.Sprintf("…（省略 %d 行）", len(lines)-maxLines))
	}
	out := strings.Join(lines, "\n")
	if len(out) > maxChars {
		out = out[:maxChars] + "…"
	}
	return out
}
