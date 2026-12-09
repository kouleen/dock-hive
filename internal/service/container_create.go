package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/strslice"
	"github.com/docker/docker/client"
	"github.com/docker/go-connections/nat"

	"github.com/kouleen/dock-hive/internal/model"
)

// PortInput 端口映射入参：主机 IP/端口 → 容器端口/协议。
type PortInput struct {
	HostIP        string `json:"host_ip"`
	HostPort      string `json:"host_port"`
	ContainerPort string `json:"container_port"`
	Protocol      string `json:"protocol"`
}

// BindInput bind 挂载入参（宿主路径 → 容器路径）。
type BindInput struct {
	HostPath      string `json:"host_path"`
	ContainerPath string `json:"container_path"`
	ReadOnly      bool   `json:"read_only"`
}

// CreateContainerInput 创建容器请求模型，容器管理/克隆/镜像生成三个入口共用。
type CreateContainerInput struct {
	Name          string      `json:"name"`
	Image         string      `json:"image"`
	Env           []string    `json:"env"`
	Cmd           []string    `json:"cmd"`
	Entrypoint    []string    `json:"entrypoint"`
	Ports         []PortInput `json:"ports"`
	Binds         []BindInput `json:"binds"`
	RestartPolicy string      `json:"restart_policy"`
	NetworkMode   string      `json:"network_mode"`
	// Networks 容器要接入的网络列表（有序，第一个作为主网络经 NetworkMode 接入，
	// 其余在容器创建后通过 NetworkConnect 追加）。为空时回退到 NetworkMode，再为空默认 bridge。
	Networks   []string          `json:"networks"`
	WorkingDir string            `json:"working_dir"`
	User       string            `json:"user"`
	Labels     map[string]string `json:"labels"`
	Tty        bool              `json:"tty"`
	OpenStdin  bool              `json:"open_stdin"`
	AutoRemove bool              `json:"auto_remove"`
	// Start 为 true 时创建成功后立即启动。
	Start bool `json:"start"`
}

// CreateContainer 在指定节点上创建（并按需启动）容器，全程记录审计。
func (s *Service) CreateContainer(ctx context.Context, n *model.Node, in CreateContainerInput) (container.CreateResponse, error) {
	nets, err := resolveContainerNetworks(in)
	if err != nil {
		return container.CreateResponse{}, err
	}
	cfg, hostCfg, err := buildContainerConfig(in)
	if err != nil {
		return container.CreateResponse{}, err
	}
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return container.CreateResponse{}, err
	}

	// 自定义网络不存在时自动以 bridge 驱动创建（前端已就未知网络向用户确认）；
	// 内置 bridge/host/none 跳过。逐个 ensure 保证后续主网络接入与 NetworkConnect 不会因 not found 失败。
	createdNets := make([]string, 0)
	for _, netName := range nets {
		created, ensureErr := s.ensureNetwork(ctx, cli, netName)
		if ensureErr != nil {
			s.recordAudit(ctx, n.ID, n.Name, model.ResourceContainer, in.Name, "container.create",
				fmt.Sprintf("image=%s network=%s ensure_failed=%v", in.Image, netName, ensureErr), ensureErr)
			return container.CreateResponse{}, ensureErr
		}
		if created {
			createdNets = append(createdNets, netName)
		}
	}

	// 主网络（nets[0]）经 HostConfig.NetworkMode 在创建时接入，networkingConfig 传 nil。
	resp, err := cli.ContainerCreate(ctx, cfg, hostCfg, nil, nil, strings.TrimSpace(in.Name))
	if err != nil {
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceContainer, in.Name, "container.create", in.Image, err)
		return container.CreateResponse{}, err
	}

	// 其余网络在容器落地后逐个连接；单网络时 nets[1:] 为空，跳过。
	if connectErr := s.connectExtraNetworks(ctx, cli, resp.ID, nets[1:]); connectErr != nil {
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceContainer, resp.ID, "container.create",
			fmt.Sprintf("image=%s networks=%v connect_failed=%v", in.Image, nets, connectErr), connectErr)
		return resp, fmt.Errorf("容器 %s 已创建但接入附加网络失败: %w", resp.ID[:min(12, len(resp.ID))], connectErr)
	}

	if in.Start {
		if startErr := cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); startErr != nil {
			// 容器已落地，仅启动失败：保留 ID 并审计失败，错误信息明确提示容器实际已创建。
			s.recordAudit(ctx, n.ID, n.Name, model.ResourceContainer, resp.ID, "container.create",
				fmt.Sprintf("image=%s start_failed=%v", in.Image, startErr), startErr)
			return resp, fmt.Errorf("容器 %s 已创建但启动失败: %w", resp.ID[:min(12, len(resp.ID))], startErr)
		}
	}
	detail := fmt.Sprintf("image=%s start=%v networks=%s", in.Image, in.Start, strings.Join(nets, ","))
	if len(createdNets) > 0 {
		detail += " net_created=" + strings.Join(createdNets, ",")
	}
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceContainer, firstNonEmptyStr(in.Name, resp.ID),
		"container.create", detail, nil)
	return resp, nil
}

// connectExtraNetworks 把容器接入主网络之外的其余网络；任一失败立即返回，便于上层保留容器并提示。
func (s *Service) connectExtraNetworks(ctx context.Context, cli *client.Client, cid string, nets []string) error {
	for _, netName := range nets {
		if err := cli.NetworkConnect(ctx, netName, cid, nil); err != nil {
			return fmt.Errorf("连接网络 %s 失败: %w", netName, err)
		}
	}
	return nil
}

// buildContainerConfig 把前端入参转换为 Docker SDK 的 Config/HostConfig。
// 纯函数、不接触客户端，便于在无 Docker 环境下单测端口/挂载/重启策略的组装逻辑。
func buildContainerConfig(in CreateContainerInput) (*container.Config, *container.HostConfig, error) {
	image := strings.TrimSpace(in.Image)
	if image == "" {
		return nil, nil, errors.New("镜像不能为空")
	}

	exposed := nat.PortSet{}
	bindings := nat.PortMap{}
	for _, p := range in.Ports {
		containerPort := strings.TrimSpace(p.ContainerPort)
		if containerPort == "" {
			continue // 允许前端提交空白占位行
		}
		proto := strings.TrimSpace(p.Protocol)
		if proto == "" {
			proto = "tcp"
		}
		port, err := nat.NewPort(proto, containerPort)
		if err != nil {
			return nil, nil, fmt.Errorf("端口 %s/%s 非法: %w", containerPort, proto, err)
		}
		exposed[port] = struct{}{}
		bindings[port] = append(bindings[port], nat.PortBinding{
			HostIP:   strings.TrimSpace(p.HostIP),
			HostPort: strings.TrimSpace(p.HostPort),
		})
	}

	binds := make([]string, 0, len(in.Binds))
	for _, b := range in.Binds {
		hostPath := strings.TrimSpace(b.HostPath)
		containerPath := strings.TrimSpace(b.ContainerPath)
		if hostPath == "" || containerPath == "" {
			continue
		}
		spec := hostPath + ":" + containerPath
		if b.ReadOnly {
			spec += ":ro"
		}
		binds = append(binds, spec)
	}

	policy, err := parseRestartPolicy(in.RestartPolicy)
	if err != nil {
		return nil, nil, err
	}
	nets, err := resolveContainerNetworks(in)
	if err != nil {
		return nil, nil, err
	}
	networkMode := nets[0]

	cfg := &container.Config{
		Image:        image,
		Env:          compactLines(in.Env),
		Cmd:          strslice.StrSlice(compactLines(in.Cmd)),
		Entrypoint:   strslice.StrSlice(compactLines(in.Entrypoint)),
		WorkingDir:   strings.TrimSpace(in.WorkingDir),
		User:         strings.TrimSpace(in.User),
		Labels:       in.Labels,
		Tty:          in.Tty,
		OpenStdin:    in.OpenStdin,
		ExposedPorts: exposed,
	}
	hostCfg := &container.HostConfig{
		NetworkMode:   container.NetworkMode(networkMode),
		AutoRemove:    in.AutoRemove,
		PortBindings:  bindings,
		Binds:         binds,
		RestartPolicy: policy,
	}
	return cfg, hostCfg, nil
}

// resolveContainerNetworks 归一化容器目标网络：
// Networks 数组优先，为空时回退单值 NetworkMode，再为空默认 bridge；去空白、去重并保持顺序。
// host/none 是独占网络栈，不能与任何其他网络（含默认 bridge）同时接入。
func resolveContainerNetworks(in CreateContainerInput) ([]string, error) {
	raw := in.Networks
	if len(raw) == 0 && strings.TrimSpace(in.NetworkMode) != "" {
		raw = []string{in.NetworkMode}
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		name := strings.TrimSpace(item)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	if len(out) == 0 {
		out = []string{"bridge"}
	}
	for _, name := range out {
		if (name == "host" || name == "none") && len(out) > 1 {
			return nil, fmt.Errorf("网络 %s 为独占模式，不能与其他网络同时使用", name)
		}
	}
	return out, nil
}

// parseRestartPolicy 把前端字符串白名单映射为 SDK 重启策略，空值默认 no。
func parseRestartPolicy(raw string) (container.RestartPolicy, error) {
	switch strings.TrimSpace(raw) {
	case "", "no":
		return container.RestartPolicy{Name: container.RestartPolicyDisabled}, nil
	case "always":
		return container.RestartPolicy{Name: container.RestartPolicyAlways}, nil
	case "unless-stopped":
		return container.RestartPolicy{Name: container.RestartPolicyUnlessStopped}, nil
	case "on-failure":
		return container.RestartPolicy{Name: container.RestartPolicyOnFailure}, nil
	default:
		return container.RestartPolicy{}, fmt.Errorf("不支持的重启策略: %s", raw)
	}
}

// compactLines 去掉首尾空白并丢弃空行，用于清洗 env/cmd/entrypoint 的多行输入。
func compactLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if t := strings.TrimSpace(l); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func firstNonEmptyStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
