package service

import (
	"context"
	"fmt"
	"sort"

	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	"github.com/docker/docker/errdefs"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/model"
)

// builtInNetworkOrder 预置网络的固定展示顺序，保证默认 bridge 始终排在最前。
var builtInNetworkOrder = map[string]int{
	"bridge": 0,
	"host":   1,
	"none":   2,
}

// ListNetworks 返回节点上的网络列表。
// 创建容器时把自定义网络名填入 HostConfig.NetworkMode 即可接入，故这里只需提供可选清单。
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
		out = append(out, dockclient.ToNetworkDTO(item))
	}
	sortNetworks(out)
	return out, nil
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
