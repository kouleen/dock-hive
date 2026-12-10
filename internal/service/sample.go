package service

import (
	"context"
	"sync"
	"time"

	"github.com/docker/docker/api/types"

	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/hoststats"
	"github.com/kouleen/dock-hive/internal/model"
)

// SnapshotProvider 由后台采样器实现，供 HTTP 层读取内存中最近一次采样结果，
// 让页面初次打开即可渲染上次指标而不必空等一整轮采样。service 只依赖该接口，
// 不反向依赖 sampler 包，避免形成循环引用。
type SnapshotProvider interface {
	Snapshot(nodeID uint) (node *dockclient.NodeStats, containers map[string]*dockclient.ContainerStats, sampledAt time.Time)
}

// HistoryProvider 由持有指标环形缓冲的后台采样器实现，供 HTTP 层查询节点历史序列。
// 与 SnapshotProvider 同理只定义在 service 侧，避免 service 反向依赖 sampler/metrics 包。
type HistoryProvider interface {
	MetricsHistory(nodeID uint) dockclient.MetricsHistory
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
// 整轮受 StatsTimeout 约束。主机指标（仅 SSH 节点）必须先于 Docker API 批次单独采集：
// 主机 CPU 是 300ms 窗口的差分占比，若与 StatsBatch 并发，窗口会精确覆盖面板自身经
// SSH 隧道发起的 stats 风暴（sshd/dockerd/frpc 突发占用），每轮都测到「自己造成的负载」，
// 形成数十个百分点的系统性正偏差。先采集让测量窗口落在静默期；容器批次与磁盘占用随后
// 并发执行，各路失败互不阻断（部分结果容忍），任何一路异常都不会拖垮其余指标。
func (s *Service) SampleNode(ctx context.Context, n *model.Node) (*NodeSample, error) {
	// 整轮时间盒 = 各支路独立预算之和，而非让所有支路共享同一个 StatsTimeout 截止时间：
	// SSH 节点支路零的主机采集（最多 hoststats.CmdTimeout）此前会先吃掉一块预算，
	// 导致 StatsBatch 在 16 容器节点上拿不到完整 StatsTimeout，尾部容器批量撞线被静默跳过。
	ctx, cancel := context.WithTimeout(ctx, sampleBudget(s.cfg, n.Mode == model.NodeModeSSH))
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

	var (
		wg sync.WaitGroup

		batch map[string]*dockclient.ContainerStats

		dockerDataUsage int64

		host *dockclient.HostStats
	)

	// 支路零（仅 SSH 节点）：宿主机指标最先、单独采集。
	// 此时 StatsBatch 与 DiskUsage 尚未发起，300ms CPU 窗口落在主机静默期，
	// 测到的是节点真实业务负载，而非面板采样动作本身诱发的 sshd/dockerd 突发。
	// 采集失败仅令 Host 保持 nil（前端回退 Docker 口径），不阻断后续支路。
	if n.Mode == model.NodeModeSSH {
		hs, err := hoststats.Collect(ctx, s.manager, n)
		if err == nil && hs != nil {
			host = toHostStats(hs)
		}
	}

	// 支路一：限并发容器采样。失败按空批次处理，节点仍可返回主机维度信息。
	wg.Add(1)
	go func() {
		defer wg.Done()
		b, err := s.StatsBatch(ctx, n)
		if err != nil || b == nil {
			batch = map[string]*dockclient.ContainerStats{}
			return
		}
		batch = b
	}()

	// 支路二：Docker 数据目录占用（镜像层 + 构建缓存 + 卷）。
	// 与容器批次并发而非排在其后：容器很多的慢节点上，串行时 StatsBatch 会吃满
	// StatsTimeout 预算，DiskUsage 拿到已超时的 ctx 必然失败且错误被吞，磁盘恒为 0。
	wg.Add(1)
	go func() {
		defer wg.Done()
		usage, err := cli.DiskUsage(ctx, types.DiskUsageOptions{})
		if err != nil {
			return
		}
		total := usage.LayersSize
		for _, bc := range usage.BuildCache {
			total += bc.Size
		}
		for _, v := range usage.Volumes {
			if v.UsageData != nil {
				total += v.UsageData.Size
			}
		}
		dockerDataUsage = total
	}()
	wg.Wait()

	nodeStats := &dockclient.NodeStats{
		MemTotal:        info.MemTotal,
		DockerDataUsage: dockerDataUsage,
		Host:            host,
		ContainerCount:  info.Containers,
		RunningCount:    info.ContainersRunning,
		SampledAt:       time.Now(),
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

	return &NodeSample{
		NodeID:         n.ID,
		NodeStats:      nodeStats,
		ContainerStats: batch,
	}, nil
}

// toHostStats 把主机命令采集结果换算为对外 DTO：内存已用量 = 总量 - 可用量，
// 百分比统一夹在 [0,100]，任何异常输入都不产生超界或负值。
func toHostStats(hs *hoststats.Stats) *dockclient.HostStats {
	out := &dockclient.HostStats{
		CPUPercent: clampPercent(hs.CPUPercent),
		MemTotal:   hs.MemTotal,
		MemUsage:   hs.MemTotal - hs.MemAvailable,
		DiskTotal:  hs.DiskTotal,
		DiskUsage:  hs.DiskUsage,
	}
	if hs.MemTotal > 0 {
		out.MemPercent = clampPercent(float64(out.MemUsage) / float64(hs.MemTotal) * 100)
	}
	if hs.DiskTotal > 0 {
		out.DiskPercent = clampPercent(float64(hs.DiskUsage) / float64(hs.DiskTotal) * 100)
	}
	return out
}

// clampPercent 把百分比夹在 [0,100]，防止采集抖动产生超界值撑爆前端进度条。
func clampPercent(v float64) float64 {
	switch {
	case v < 0:
		return 0
	case v > 100:
		return 100
	default:
		return v
	}
}

// sampleBudget 计算单节点整轮采样的总时间盒：Info 拨号预算 + Docker 批次预算，
// SSH 节点再加主机命令预算。各支路内部仍有自己的独立超时，这里只是它们的上界之和，
// 保证任一慢支路不会挤占另一支路的截止时间。抽成纯函数便于无依赖单测预算口径。
func sampleBudget(cfg *config.Config, ssh bool) time.Duration {
	budget := cfg.NodeDialTimeout + cfg.StatsTimeout
	if ssh {
		budget += hoststats.CmdTimeout
	}
	return budget
}
