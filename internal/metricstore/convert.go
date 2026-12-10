// Package metricstore 把节点级原始指标点攒批写入 SQLite，并按保留期定时淘汰，
// 为监控曲线提供跨进程重启的温数据层（默认保留 24h）。
// 热数据（近 60min）仍由 metrics 环形缓冲承载，本组件只做持久化与回填，
// 写入失败一律内部消化并记录日志，绝不阻断采样与 SSE 实时链路。
package metricstore

import (
	"time"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/model"
)

// toMetricPoint 把一帧节点级采样 DTO 展平为宽表行。
// stats 为 nil 时返回零值行（SampledAt 亦为零值），由调用方决定是否入队。
// Host 为 nil 时 HasHost=false，主机口径字段全部留零，语义为「不可得」而非「占用为 0」。
func toMetricPoint(nodeID uint, stats *dockclient.NodeStats) model.MetricPoint {
	if stats == nil {
		// 零值行（仅 NodeID 有意义）；RecordNode 另有一层 nil 拦截，双保险防解引用 panic。
		return model.MetricPoint{NodeID: nodeID}
	}
	p := model.MetricPoint{
		NodeID:          nodeID,
		SampledAt:       stats.SampledAt,
		CPUPercent:      stats.CPUPercent,
		MemUsage:        stats.MemUsage,
		MemTotal:        stats.MemTotal,
		MemPercent:      stats.MemPercent,
		DockerDataUsage: stats.DockerDataUsage,
		ContainerCount:  stats.ContainerCount,
		RunningCount:    stats.RunningCount,
	}
	if stats.Host != nil {
		p.HasHost = true
		p.HostCPUPercent = stats.Host.CPUPercent
		p.HostMemUsage = stats.Host.MemUsage
		p.HostMemTotal = stats.Host.MemTotal
		p.HostMemPercent = stats.Host.MemPercent
		p.HostDiskTotal = stats.Host.DiskTotal
		p.HostDiskUsage = stats.Host.DiskUsage
		p.HostDiskPercent = stats.Host.DiskPercent
	}
	return p
}

// toNodeStats 把宽表行还原为前端消费的 NodeStats DTO；
// HasHost=false 时 Host 保持 nil，与实时采样链路的不可得口径完全一致。
func toNodeStats(p model.MetricPoint) *dockclient.NodeStats {
	s := &dockclient.NodeStats{
		CPUPercent:      p.CPUPercent,
		MemUsage:        p.MemUsage,
		MemTotal:        p.MemTotal,
		MemPercent:      p.MemPercent,
		DockerDataUsage: p.DockerDataUsage,
		ContainerCount:  p.ContainerCount,
		RunningCount:    p.RunningCount,
		SampledAt:       p.SampledAt,
	}
	if p.HasHost {
		s.Host = &dockclient.HostStats{
			CPUPercent:  p.HostCPUPercent,
			MemUsage:    p.HostMemUsage,
			MemTotal:    p.HostMemTotal,
			MemPercent:  p.HostMemPercent,
			DiskTotal:   p.HostDiskTotal,
			DiskUsage:   p.HostDiskUsage,
			DiskPercent: p.HostDiskPercent,
		}
	}
	return s
}

// expiredBefore 纯函数计算淘汰边界：早于该时间的点应被删除。
// 独立成函数便于单测固定 now，不依赖墙钟。
func expiredBefore(now time.Time, retention time.Duration) time.Time {
	return now.Add(-retention)
}
