package service

import (
	"context"
	"time"

	"github.com/docker/docker/api/types"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/model"
)

// SnapshotProvider 由后台采样器实现，供 HTTP 层读取内存中最近一次采样结果，
// 让页面初次打开即可渲染上次指标而不必空等一整轮采样。service 只依赖该接口，
// 不反向依赖 sampler 包，避免形成循环引用。
type SnapshotProvider interface {
	Snapshot(nodeID uint) (node *dockclient.NodeStats, containers map[string]*dockclient.ContainerStats, sampledAt time.Time)
}

// NodeSample 单节点一次采样的双份产出：节点级汇总 + 每个运行容器的明细。
// 一次 StatsBatch 同时喂给节点卡片与容器视图，避免两条链路各自重复采样。
type NodeSample struct {
	NodeID         uint
	NodeStats      *dockclient.NodeStats
	ContainerStats map[string]*dockclient.ContainerStats
}

// SampleNode 对单个节点做一次完整采样，复用同一批容器 stats 同时算出节点汇总，
// 避免节点卡片与容器表格分别触发 StatsBatch 造成双倍 SSH 往返。
// 整轮受 StatsTimeout 约束；StatsBatch/DiskUsage 的局部失败按部分结果容忍，
// 与原 NodeStats 的宽松口径保持一致。
func (s *Service) SampleNode(ctx context.Context, n *model.Node) (*NodeSample, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.StatsTimeout)
	defer cancel()

	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}

	// Info 单独补拨号超时：根 ctx 无 deadline，隧道卡住时不能让整轮无限挂起。
	infoCtx, cancelInfo := context.WithTimeout(ctx, s.cfg.NodeDialTimeout)
	info, err := cli.Info(infoCtx)
	cancelInfo()
	if err != nil {
		return nil, err
	}

	// 限并发容器采样（内部再套 StatsTimeout，取父子超时的较小值）。
	// 失败时按空批次处理，节点仍可返回主机维度信息。
	batch, batchErr := s.StatsBatch(ctx, n)
	if batchErr != nil || batch == nil {
		batch = map[string]*dockclient.ContainerStats{}
	}

	nodeStats := &dockclient.NodeStats{
		MemTotal:       info.MemTotal,
		ContainerCount: info.Containers,
		RunningCount:   info.ContainersRunning,
		SampledAt:      time.Now(),
	}
	var cpuSum float64
	var memSum int64
	for _, st := range batch {
		cpuSum += st.CPUPercent
		memSum += st.MemUsage
	}
	nodeStats.CPUPercent = cpuSum
	nodeStats.MemUsage = memSum
	// Docker v28 的 Info 已移除主机空闲内存字段，节点内存口径为
	//「全部运行中容器内存占用之和 / 主机内存总量」。
	if info.MemTotal > 0 {
		nodeStats.MemPercent = float64(memSum) / float64(info.MemTotal) * 100
	}

	// Docker 数据目录占用：镜像层 + 构建缓存 + 卷（空 Types 返回全部类型）。
	// 失败不阻断采样，磁盘卡片沿用上一次成功值或显示 0。
	if usage, err := cli.DiskUsage(ctx, types.DiskUsageOptions{}); err == nil {
		total := usage.LayersSize
		for _, bc := range usage.BuildCache {
			total += bc.Size
		}
		for _, v := range usage.Volumes {
			if v.UsageData != nil {
				total += v.UsageData.Size
			}
		}
		nodeStats.DockerDataUsage = total
	}

	return &NodeSample{
		NodeID:         n.ID,
		NodeStats:      nodeStats,
		ContainerStats: batch,
	}, nil
}
