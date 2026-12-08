// Package monitor 周期性探测全部节点的连通性，刷新节点状态与主机信息，
// 状态发生变化时通过事件总线推送给前台，并在连续失败时失效重建底层连接。
package monitor

import (
	"context"
	"sync"
	"time"

	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/store"
)

// Monitor 节点心跳监控器。
type Monitor struct {
	cfg     *config.Config
	store   *store.Store
	manager *dockclient.Manager
	broker  *event.Broker
}

// New 创建监控器。
func New(cfg *config.Config, st *store.Store, mgr *dockclient.Manager, b *event.Broker) *Monitor {
	return &Monitor{cfg: cfg, store: st, manager: mgr, broker: b}
}

// Run 阻塞运行心跳循环，直到 ctx 取消。
func (m *Monitor) Run(ctx context.Context) {
	// 启动后立即探测一轮，避免前台长时间显示 unknown。
	m.checkAll(ctx)

	ticker := time.NewTicker(m.cfg.HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.checkAll(ctx)
		}
	}
}

// CheckOnce 对外暴露的手动触发入口（节点新建/测试后立即刷新）。
func (m *Monitor) CheckOnce(ctx context.Context) { m.checkAll(ctx) }

func (m *Monitor) checkAll(ctx context.Context) {
	var nodes []model.Node
	if err := m.store.DB.Find(&nodes).Error; err != nil {
		return
	}
	var wg sync.WaitGroup
	for _, n := range nodes {
		wg.Add(1)
		go func(node model.Node) {
			defer wg.Done()
			m.checkOne(ctx, node)
		}(n)
	}
	wg.Wait()
}

func (m *Monitor) checkOne(ctx context.Context, n model.Node) {
	oldStatus := n.Status

	cli, err := m.manager.Get(ctx, &n)
	if err == nil {
		pingCtx, cancel := context.WithTimeout(ctx, m.cfg.NodeDialTimeout)
		_, pingErr := cli.Ping(pingCtx)
		cancel()
		if pingErr != nil {
			err = pingErr
		}
	}

	if err != nil {
		// 连接类失败大概率是隧道/会话失效，丢弃缓存以便下轮重建。
		m.manager.Invalidate(n.ID)
		n.Status = model.StatusOffline
		n.LastError = truncate(err.Error(), 500)
		now := time.Now()
		n.LastHeartbeat = &now
		m.persist(&n)
		if oldStatus != model.StatusOffline {
			m.broker.Publish(event.Event{Type: event.TypeNodeStatus, Data: n.ToView()})
		}
		return
	}

	info, err := cli.Info(ctx)
	if err != nil {
		n.Status = model.StatusOffline
		n.LastError = truncate("读取主机信息失败: "+err.Error(), 500)
		now := time.Now()
		n.LastHeartbeat = &now
		m.persist(&n)
		if oldStatus != model.StatusOffline {
			m.broker.Publish(event.Event{Type: event.TypeNodeStatus, Data: n.ToView()})
		}
		return
	}

	n.Status = model.StatusOnline
	n.LastError = ""
	now := time.Now()
	n.LastHeartbeat = &now
	n.DockerVersion = info.ServerVersion
	n.HostOS = info.OperatingSystem
	n.KernelVersion = info.KernelVersion
	n.Architecture = info.Architecture
	n.Hostname = info.Name
	n.CPUCount = info.NCPU
	n.MemTotal = info.MemTotal
	m.persist(&n)

	if oldStatus != model.StatusOnline {
		m.broker.Publish(event.Event{Type: event.TypeNodeStatus, Data: n.ToView()})
	}
}

// persist 只更新心跳相关列，避免覆盖用户正在编辑的配置。
func (m *Monitor) persist(n *model.Node) {
	m.store.DB.Model(&model.Node{}).Where("id = ?", n.ID).Updates(map[string]interface{}{
		"status":         n.Status,
		"last_error":     n.LastError,
		"last_heartbeat": n.LastHeartbeat,
		"docker_version": n.DockerVersion,
		"host_os":        n.HostOS,
		"kernel_version": n.KernelVersion,
		"architecture":   n.Architecture,
		"hostname":       n.Hostname,
		"cpu_count":      n.CPUCount,
		"mem_total":      n.MemTotal,
	})
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}
