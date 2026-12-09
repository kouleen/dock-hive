package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	"github.com/docker/docker/errdefs"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/model"
)

// 网络管理的哨兵错误：handler 据此映射 HTTP 状态，前端可按 message 直接展示。
var (
	// ErrNetworkNameRequired 网络名称缺失（创建/删除/连接/断开均必填）。
	ErrNetworkNameRequired = errors.New("网络名称不能为空")
	// ErrNetworkContainerRequired 连接/断开缺少容器标识。
	ErrNetworkContainerRequired = errors.New("容器 ID 不能为空")
	// ErrNetworkBuiltIn 内置网络（bridge/host/none）禁止删除。
	ErrNetworkBuiltIn = errors.New("内置网络禁止删除")
	// ErrNetworkInUse 网络仍被容器占用，删除前必须先断开全部容器。
	ErrNetworkInUse = errors.New("网络仍被容器占用")
)

// builtInNetworkOrder 预置网络的固定展示顺序，保证默认 bridge 始终排在最前。
var builtInNetworkOrder = map[string]int{
	"bridge": 0,
	"host":   1,
	"none":   2,
}

// CreateNetworkInput 创建网络入参；Driver 留空默认 bridge。
type CreateNetworkInput struct {
	Name     string            `json:"name"`
	Driver   string            `json:"driver"`
	Internal bool              `json:"internal"`
	Labels   map[string]string `json:"labels"`
}

// NetworkConnectInput 容器接入网络入参；Aliases 为该端点在网络内的 DNS 别名。
type NetworkConnectInput struct {
	Container string   `json:"container"`
	Aliases   []string `json:"aliases"`
}

// ListNetworks 返回节点上的网络列表。
// Docker 的 NetworkList 摘要不保证回填 Containers 占用清单，这里对每个网络再做一次
// NetworkInspect 聚合占用容器数与创建时间；单个网络 inspect 失败时降级为摘要数据
// （占用数 0），不让个别探测错误拖垮整个列表。
// 排序：预置网络（bridge/host/none）按固定顺序置顶，用户自定义网络按名称升序，保证下拉顺序稳定。
func (s *Service) ListNetworks(ctx context.Context, n *model.Node) ([]dockclient.NetworkDTO, error) {
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	list, err := cli.NetworkList(ctx, network.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]dockclient.NetworkDTO, 0, len(list))
	for _, item := range list {
		dto := dockclient.ToNetworkDTO(item)
		if detail, inspectErr := cli.NetworkInspect(ctx, item.ID, network.InspectOptions{}); inspectErr == nil {
			dto.Containers = len(detail.Containers)
			dto.CreatedAt = detail.Created
		}
		out = append(out, dto)
	}
	sortNetworks(out)
	return out, nil
}

// InspectNetwork 返回单个网络详情（含接入容器清单、子网、标签），只读操作不写审计。
func (s *Service) InspectNetwork(ctx context.Context, n *model.Node, name string) (dockclient.NetworkDetailDTO, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return dockclient.NetworkDetailDTO{}, ErrNetworkNameRequired
	}
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return dockclient.NetworkDetailDTO{}, err
	}
	detail, err := cli.NetworkInspect(ctx, name, network.InspectOptions{})
	if err != nil {
		return dockclient.NetworkDetailDTO{}, fmt.Errorf("查询网络 %s 失败: %w", name, err)
	}
	return dockclient.ToNetworkDetailDTO(detail), nil
}

// CreateNetwork 在节点上创建网络，名称冲突等 daemon 错误原样透传，全程记录审计。
func (s *Service) CreateNetwork(ctx context.Context, n *model.Node, in CreateNetworkInput) (dockclient.NetworkDTO, error) {
	in, err := normalizeCreateNetworkInput(in)
	if err != nil {
		return dockclient.NetworkDTO{}, err
	}
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return dockclient.NetworkDTO{}, err
	}
	resp, createErr := cli.NetworkCreate(ctx, in.Name, network.CreateOptions{
		Driver:   in.Driver,
		Internal: in.Internal,
		Labels:   in.Labels,
	})
	auditDetail := fmt.Sprintf("driver=%s internal=%v", in.Driver, in.Internal)
	if createErr != nil {
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceNetwork, in.Name, "network.create", auditDetail, createErr)
		return dockclient.NetworkDTO{}, fmt.Errorf("创建网络 %s 失败: %w", in.Name, createErr)
	}
	// 重新 inspect 拿全量字段（创建时间、ID 等）；inspect 失败时用入参兜底，不影响创建结果。
	dto := dockclient.NetworkDTO{
		ID: resp.ID, Name: in.Name, Driver: in.Driver,
		Scope: "local", Internal: in.Internal,
	}
	if detail, inspectErr := cli.NetworkInspect(ctx, in.Name, network.InspectOptions{}); inspectErr == nil {
		dto = dockclient.ToNetworkDTO(detail)
	}
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceNetwork, in.Name, "network.create",
		auditDetail+fmt.Sprintf(" id=%s", resp.ID), nil)
	return dto, nil
}

// RemoveNetwork 删除网络：内置网络禁删；仍有容器接入时拒绝并在错误信息中给出占用数量。
func (s *Service) RemoveNetwork(ctx context.Context, n *model.Node, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return ErrNetworkNameRequired
	}
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return err
	}
	detail, err := cli.NetworkInspect(ctx, name, network.InspectOptions{})
	if err != nil {
		wrapped := fmt.Errorf("查询网络 %s 失败: %w", name, err)
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceNetwork, name, "network.remove", "", wrapped)
		return wrapped
	}
	dto := dockclient.ToNetworkDetailDTO(detail)
	if rejectErr := validateNetworkRemoval(dto); rejectErr != nil {
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceNetwork, name, "network.remove", "", rejectErr)
		return rejectErr
	}
	if removeErr := cli.NetworkRemove(ctx, name); removeErr != nil {
		wrapped := fmt.Errorf("删除网络 %s 失败: %w", name, removeErr)
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceNetwork, name, "network.remove", "", wrapped)
		return wrapped
	}
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceNetwork, name, "network.remove",
		fmt.Sprintf("driver=%s", dto.Driver), nil)
	return nil
}

// ConnectNetwork 把容器接入指定网络，支持给该端点设置网络内别名；全程记录审计。
func (s *Service) ConnectNetwork(ctx context.Context, n *model.Node, networkName string, in NetworkConnectInput) error {
	networkName = strings.TrimSpace(networkName)
	containerID := strings.TrimSpace(in.Container)
	if networkName == "" {
		return ErrNetworkNameRequired
	}
	if containerID == "" {
		return ErrNetworkContainerRequired
	}
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return err
	}
	settings := &network.EndpointSettings{Aliases: compactLines(in.Aliases)}
	if connectErr := cli.NetworkConnect(ctx, networkName, containerID, settings); connectErr != nil {
		wrapped := fmt.Errorf("容器 %s 接入网络 %s 失败: %w", containerID, networkName, connectErr)
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceNetwork, networkName, "network.connect",
			fmt.Sprintf("container=%s aliases=%s", containerID, strings.Join(settings.Aliases, ",")), wrapped)
		return wrapped
	}
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceNetwork, networkName, "network.connect",
		fmt.Sprintf("container=%s aliases=%s", containerID, strings.Join(settings.Aliases, ",")), nil)
	return nil
}

// DisconnectNetwork 把容器从指定网络断开，force=true 时强制断开；全程记录审计。
func (s *Service) DisconnectNetwork(ctx context.Context, n *model.Node, networkName, containerID string, force bool) error {
	networkName = strings.TrimSpace(networkName)
	containerID = strings.TrimSpace(containerID)
	if networkName == "" {
		return ErrNetworkNameRequired
	}
	if containerID == "" {
		return ErrNetworkContainerRequired
	}
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return err
	}
	if disconnectErr := cli.NetworkDisconnect(ctx, networkName, containerID, force); disconnectErr != nil {
		wrapped := fmt.Errorf("容器 %s 断开网络 %s 失败: %w", containerID, networkName, disconnectErr)
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceNetwork, networkName, "network.disconnect",
			fmt.Sprintf("container=%s force=%v", containerID, force), wrapped)
		return wrapped
	}
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceNetwork, networkName, "network.disconnect",
		fmt.Sprintf("container=%s force=%v", containerID, force), nil)
	return nil
}

// normalizeCreateNetworkInput 校验并归一化创建入参：名称必填、驱动缺省 bridge。
// 纯函数便于在无 Docker 环境下单测。
func normalizeCreateNetworkInput(in CreateNetworkInput) (CreateNetworkInput, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return in, ErrNetworkNameRequired
	}
	in.Driver = strings.TrimSpace(in.Driver)
	if in.Driver == "" {
		in.Driver = "bridge"
	}
	return in, nil
}

// validateNetworkRemoval 删除前置校验（纯函数）：
// 内置网络一律拒删；自定义网络仍有容器接入时拒绝，错误信息携带占用容器数。
func validateNetworkRemoval(detail dockclient.NetworkDetailDTO) error {
	if detail.BuiltIn {
		return fmt.Errorf("%w: %s 为 Docker 预置网络，不允许删除", ErrNetworkBuiltIn, detail.Name)
	}
	if count := len(detail.AttachedContainers); count > 0 {
		return fmt.Errorf("%w: 网络 %s 仍被 %d 个容器接入，请先断开后再删除", ErrNetworkInUse, detail.Name, count)
	}
	return nil
}

// sortNetworks 内置网络置顶、自定义网络按名称排序；纯函数便于单测。
func sortNetworks(items []dockclient.NetworkDTO) {
	sort.SliceStable(items, func(i, j int) bool {
		oi, iBuilt := builtInNetworkOrder[items[i].Name]
		oj, jBuilt := builtInNetworkOrder[items[j].Name]
		switch {
		case iBuilt && jBuilt:
			return oi < oj
		case iBuilt:
			return true
		case jBuilt:
			return false
		default:
			return items[i].Name < items[j].Name
		}
	})
}

// ensureNetwork 确保目标网络在节点上存在：
// 内置 bridge/host/none 由 Docker 预置，直接跳过；自定义网络先用 inspect 探测，
// 命中 not found 才以 bridge 驱动创建，其余探测错误向上抛，避免把鉴权/连接问题误判成缺网络。
// 返回 created=true 表示本次调用实际新建了网络。
func (s *Service) ensureNetwork(ctx context.Context, cli *client.Client, name string) (bool, error) {
	if _, ok := builtInNetworkOrder[name]; ok {
		return false, nil
	}
	if _, err := cli.NetworkInspect(ctx, name, network.InspectOptions{}); err == nil {
		return false, nil
	} else if !errdefs.IsNotFound(err) {
		return false, fmt.Errorf("检查网络 %s 失败: %w", name, err)
	}
	if _, err := cli.NetworkCreate(ctx, name, network.CreateOptions{Driver: "bridge"}); err != nil {
		return false, fmt.Errorf("创建网络 %s 失败: %w", name, err)
	}
	return true, nil
}
