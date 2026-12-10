// Package sampler 在后台按固定节奏对全部在线节点采样资源指标，
// 结果写入进程内缓存并通过事件总线广播，取代前端高频 HTTP 轮询，
// 从结构上消除慢节点上的请求堆积。
package sampler

import (
	"context"
	"sync"
	"time"

	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/metrics"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/service"
	"github.com/kouleen/dock-hive/internal/store"
)

// nodeConcurrency 限制同一轮采样并发探测的节点数，避免节点多时瞬间打满 SSH 握手。
const nodeConcurrency = 4

// nodeSampler 抽象单节点采样依赖，生产环境由 *service.Service 实现，
// 单测可替换为假实现，从而无需任何真实 Docker 守护进程。
type nodeSampler interface {
	SampleNode(ctx context.Context, n *model.Node) (*service.NodeSample, error)
}

// metricSink 接收采样帧用于持久化（metricstore.Store 实现）。
// 落库失败由实现内部吞掉并重试，采样器不处理错误，保证持久化层故障不阻断采样与 SSE。
type metricSink interface {
	RecordNode(nodeID uint, stats *dockclient.NodeStats)
}

// metricPointReader 按时间窗口读取已落库的节点级历史点，供进程重启后回填曲线，
// 与内存环形缓冲拼接成完整的首屏历史。
type metricPointReader interface {
	QueryNodePoints(nodeID uint, from, to time.Time, limit int) ([]*dockclient.NodeStats, error)
}

// NodeStatsEnvelope 节点级指标的 SSE 载荷。
type NodeStatsEnvelope struct {
	NodeID uint                  `json:"node_id"`
	Stats  *dockclient.NodeStats `json:"stats"`
}

// ContainerStatsEnvelope 单节点全部运行容器指标的 SSE 载荷。
type ContainerStatsEnvelope struct {
	NodeID    uint                                  `json:"node_id"`
	SampledAt time.Time                             `json:"sampled_at"`
	Stats     map[string]*dockclient.ContainerStats `json:"stats"`
}

// EventNodeID 实现 event.NodeScoped，供 SSE 按订阅者节点范围过滤采样事件。
func (e NodeStatsEnvelope) EventNodeID() uint      { return e.NodeID }
func (e ContainerStatsEnvelope) EventNodeID() uint { return e.NodeID }

// Sampler 后台采样器：定时采样、内存缓存、SSE 广播三位一体。
type Sampler struct {
	cfg         *config.Config
	store       *store.Store
	svc         nodeSampler
	broker      *event.Broker
	history     *metrics.Engine
	sink        metricSink
	pointReader metricPointReader

	mu             sync.RWMutex
	nodeStats      map[uint]*dockclient.NodeStats
	containerStats map[uint]map[string]*dockclient.ContainerStats
	sampledAt      map[uint]time.Time
}

// SetHistoryEngine 注入指标历史环形缓冲引擎。未注入时采样链路照常工作，
// 仅历史查询返回空序列，便于旧单测以结构体字面量构造 Sampler。
func (s *Sampler) SetHistoryEngine(e *metrics.Engine) { s.history = e }

// SetMetricStore 注入 SQLite 指标持久化组件（同时满足写 sink 与读 reader 两个角色）。
// 未注入时采样与历史查询维持纯内存态行为，与旧版本完全一致。
func (s *Sampler) SetMetricStore(sink metricSink, reader metricPointReader) {
	s.sink = sink
	s.pointReader = reader
}

// New 创建采样器。
func New(cfg *config.Config, st *store.Store, svc *service.Service, b *event.Broker) *Sampler {
	return &Sampler{
		cfg:            cfg,
		store:          st,
		svc:            svc,
		broker:         b,
		nodeStats:      make(map[uint]*dockclient.NodeStats),
		containerStats: make(map[uint]map[string]*dockclient.ContainerStats),
		sampledAt:      make(map[uint]time.Time),
	}
}

// Run 阻塞运行采样循环直到 ctx 取消。采用「采样完成后再复位定时器」的自驱动结构，
// 慢轮次不会与下一轮重叠，从根本上避免任务堆叠。
func (s *Sampler) Run(ctx context.Context) {
	s.sampleAll(ctx)

	timer := time.NewTimer(s.cfg.SampleInterval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.sampleAll(ctx)
			timer.Reset(s.cfg.SampleInterval)
		}
	}
}

// sampleAll 对全部在线节点并发采样一轮，随后修剪失效缓存。
func (s *Sampler) sampleAll(ctx context.Context) {
	var nodes []model.Node
	if err := s.store.DB.Find(&nodes).Error; err != nil {
		return
	}

	online := make(map[uint]struct{})
	sem := make(chan struct{}, nodeConcurrency)
	var wg sync.WaitGroup
	for i := range nodes {
		n := nodes[i]
		if n.Status != model.StatusOnline {
			continue
		}
		online[n.ID] = struct{}{}
		wg.Add(1)
		go func(node model.Node) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			s.sampleOne(ctx, &node)
		}(n)
	}
	wg.Wait()
	s.prune(online)
}

// sampleOne 采样单个节点：成功才更新缓存并广播两类事件；失败保留上一轮数据，
// 避免一次瞬时超时就让前端指标闪空。
func (s *Sampler) sampleOne(ctx context.Context, n *model.Node) {
	sample, err := s.svc.SampleNode(ctx, n)
	if err != nil || sample == nil {
		return
	}

	s.mu.Lock()
	s.nodeStats[n.ID] = sample.NodeStats
	s.containerStats[n.ID] = sample.ContainerStats
	s.sampledAt[n.ID] = sample.NodeStats.SampledAt
	s.mu.Unlock()

	// 追加进程内历史序列（环形缓冲自带锁，与快照缓存互不嵌套）；
	// 容器帧同时按本轮运行集合 prune 已消失容器，保证内存有界。
	if s.history != nil {
		s.history.AppendNode(n.ID, sample.NodeStats)
		s.history.AppendContainers(n.ID, sample.ContainerStats)
	}

	// 节点级原始点异步入队等待攒批落 SQLite（24h 温数据）；
	// 仅内存入队、无 IO，失败由 metricstore 内部消化，不影响下面的 SSE 广播。
	if s.sink != nil {
		s.sink.RecordNode(n.ID, sample.NodeStats)
	}

	s.broker.Publish(event.Event{
		Type: event.TypeNodeStats,
		Data: NodeStatsEnvelope{NodeID: n.ID, Stats: sample.NodeStats},
	})
	s.broker.Publish(event.Event{
		Type: event.TypeContainerStats,
		Data: ContainerStatsEnvelope{
			NodeID:    n.ID,
			SampledAt: sample.NodeStats.SampledAt,
			Stats:     sample.ContainerStats,
		},
	})
}

// prune 清理离线或已删除节点的缓存，只保留本轮在线集合，防止 map 随节点增删无限增长。
// 在线但本轮采样失败的节点不在此清理，其上次成功值得以保留。
func (s *Sampler) prune(online map[uint]struct{}) {
	s.mu.Lock()
	for id := range s.nodeStats {
		if _, ok := online[id]; !ok {
			delete(s.nodeStats, id)
			delete(s.containerStats, id)
			delete(s.sampledAt, id)
		}
	}
	s.mu.Unlock()

	// 历史引擎持独立锁，在采样锁之外清理，避免与 HTTP 读历史互相阻塞。
	if s.history != nil {
		s.history.PruneNodes(online)
	}
}

// Snapshot 实现 service.SnapshotProvider，返回某节点最近一次采样的缓存。
// 缓存按整份引用替换而非原地修改，因此直接返回内部引用也是并发安全的。
func (s *Sampler) Snapshot(nodeID uint) (*dockclient.NodeStats, map[string]*dockclient.ContainerStats, time.Time) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.nodeStats[nodeID], s.containerStats[nodeID], s.sampledAt[nodeID]
}

// MetricsHistory 实现 service.HistoryProvider，返回节点历史序列：
// 内存环形缓冲承载最近一个历史窗口（默认 60min），SQLite 承载保留期内（默认 24h）
// 的更早原始点。环形缓冲已满时直接返回、零数据库开销；缓冲较短（典型为进程重启后）
// 时用库内早于环形最旧点的记录回填，两者按时间严格拼接、无重叠。
// 容器级点仅存内存环形缓冲，不参与库内回填。未注入任一组件时优雅降级为纯内存口径。
func (s *Sampler) MetricsHistory(nodeID uint) dockclient.MetricsHistory {
	empty := dockclient.MetricsHistory{
		NodeStats:      []*dockclient.NodeStats{},
		ContainerStats: map[string][]*dockclient.ContainerStats{},
	}
	hist := empty
	if s.history != nil {
		hist = s.history.Snapshot(nodeID)
	}
	if s.pointReader == nil || s.cfg == nil {
		return hist
	}

	// 前端只消费最近 capacity 个点（与环形窗口同口径），缓冲已满则无需查库。
	capacity := metrics.CapacityFor(s.cfg.MetricsHistoryWindow, s.cfg.SampleInterval)
	if len(hist.NodeStats) >= capacity {
		return hist
	}

	from := time.Now().Add(-s.cfg.MetricsRetention)
	// to 取环形最旧点时间且查询用严格小于，边界点不重复；缓冲为空时 to 留零值表示无上界。
	var to time.Time
	if len(hist.NodeStats) > 0 {
		to = hist.NodeStats[0].SampledAt
	}
	older, err := s.pointReader.QueryNodePoints(nodeID, from, to, capacity-len(hist.NodeStats))
	if err != nil || len(older) == 0 {
		// 查库失败降级为纯内存结果，监控页仍可由 SSE 续接，绝不因持久层故障返回 500。
		return hist
	}
	merged := make([]*dockclient.NodeStats, 0, len(older)+len(hist.NodeStats))
	merged = append(merged, older...)
	merged = append(merged, hist.NodeStats...)
	hist.NodeStats = merged
	return hist
}

// 编译期保证 Sampler 满足 service 的两个提供者接口，可被注入 Service。
var (
	_ service.SnapshotProvider = (*Sampler)(nil)
	_ service.HistoryProvider  = (*Sampler)(nil)
)
