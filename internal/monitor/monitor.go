// Package monitor 周期性探测全部节点的连通性，刷新节点状态与主机信息，
// 状态发生变化时通过事件总线推送给前台，并在连续失败时失效重建底层连接。
package monitor

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/docker/docker/api/types/system"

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

	// failCounts 记录每个节点连续心跳失败次数。单次抖动不立即销毁 SSH 连接，
	// 只有连续失败达到阈值才 Invalidate，避免反复昂贵的 SSH 重新握手拖慢正常请求。
	failMu     sync.Mutex
	failCounts map[uint]int
}

// New 创建监控器。
func New(cfg *config.Config, st *store.Store, mgr *dockclient.Manager, b *event.Broker) *Monitor {
	return &Monitor{cfg: cfg, store: st, manager: mgr, broker: b, failCounts: make(map[uint]int)}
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
	alive := make(map[uint]struct{}, len(nodes))
	var wg sync.WaitGroup
	for _, n := range nodes {
		alive[n.ID] = struct{}{}
		wg.Add(1)
		go func(node model.Node) {
			defer wg.Done()
			m.checkOne(ctx, node)
		}(n)
	}
	wg.Wait()
	m.pruneFailCounts(alive)
}

// bumpFailCount 累加并返回节点的连续失败次数。
func (m *Monitor) bumpFailCount(id uint) int {
	m.failMu.Lock()
	defer m.failMu.Unlock()
	m.failCounts[id]++
	return m.failCounts[id]
}

// resetFailCount 探测成功或已判定离线后清零。
func (m *Monitor) resetFailCount(id uint) {
	m.failMu.Lock()
	delete(m.failCounts, id)
	m.failMu.Unlock()
}

// pruneFailCounts 清理已删除节点遗留的计数，避免 map 随节点增删无限增长。
func (m *Monitor) pruneFailCounts(alive map[uint]struct{}) {
	m.failMu.Lock()
	defer m.failMu.Unlock()
	for id := range m.failCounts {
		if _, ok := alive[id]; !ok {
			delete(m.failCounts, id)
		}
	}
}

func (m *Monitor) checkOne(ctx context.Context, n model.Node) {
	oldStatus := n.Status

	cli, err := m.manager.Get(ctx, &n)
	if err == nil {
		pingCtx, cancelPing := context.WithTimeout(ctx, m.cfg.NodeDialTimeout)
		_, pingErr := cli.Ping(pingCtx)
		cancelPing()
		if pingErr != nil {
			err = pingErr
		}
	}

	var info system.Info
	if err == nil {
		// Info 同样补上超时：根 ctx 没有 deadline，隧道卡住时不能让这一轮无限挂起。
		infoCtx, cancelInfo := context.WithTimeout(ctx, m.cfg.NodeDialTimeout)
		var infoErr error
		info, infoErr = cli.Info(infoCtx)
		cancelInfo()
		if infoErr != nil {
			err = fmt.Errorf("读取主机信息失败: %w", infoErr)
		}
	}

	if err != nil {
		m.handleFailure(&n, oldStatus, err)
		return
	}

	// 探测成功：清零连续失败计数，刷新在线信息。
	m.resetFailCount(n.ID)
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

// handleFailure 处理一次心跳失败：未达阈值时保留连接与当前状态（吸收瞬时抖动），
// 达到阈值才销毁底层连接并标记离线。这样可避免一次 Ping 超时就触发 SSH 重新握手，
// 进而拖慢随后到达的用户请求。
func (m *Monitor) handleFailure(n *model.Node, oldStatus string, cause error) {
	fails := m.bumpFailCount(n.ID)
	if fails < m.cfg.HeartbeatFailThreshold {
		return
	}
	m.resetFailCount(n.ID)
	m.manager.Invalidate(n.ID)
	n.Status = model.StatusOffline
	n.LastError = truncate(cause.Error(), 500)
	now := time.Now()
	n.LastHeartbeat = &now
	m.persist(n)
	if oldStatus != model.StatusOffline {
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
