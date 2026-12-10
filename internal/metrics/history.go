package metrics

import (
	"sync"
	"time"

	"github.com/kouleen/dock-hive/internal/dockclient"
)

const (
	// minCapacity 容量换算的安全下限：窗口/间隔异常（非正、零除）时回退到此值，
	// 保证缓冲至少能保留若干个点，绝不出现零容量。
	minCapacity = 10
	// maxCapacity 安全上限：防止极端配置（超大窗口 / 极小间隔）换算出失控容量，
	// 单节点序列内存占用因此始终有界。
	maxCapacity = 10000
)

// CapacityFor 由历史保留窗口与采样间隔换算每个序列的环形容量（点数）。
// 窗口或间隔非正一律回退 minCapacity；结果夹在 [minCapacity, maxCapacity]，
// 既不零容量也不无限增长（TR-2.3）。
func CapacityFor(window, interval time.Duration) int {
	if window <= 0 || interval <= 0 {
		return minCapacity
	}
	// 四舍五入，避免窗口略小于间隔整数倍时白白少一个点。
	n := int((window + interval/2) / interval)
	return clampCapacity(n)
}

// clampCapacity 把外部传入的容量夹到安全区间。
func clampCapacity(capacity int) int {
	if capacity < minCapacity {
		return minCapacity
	}
	if capacity > maxCapacity {
		return maxCapacity
	}
	return capacity
}

// Engine 按节点持有节点级序列与每容器序列的环形缓冲，全部状态留在进程内，
// 通过互斥锁支持采样 goroutine 写与 HTTP 请求读并发访问。
type Engine struct {
	mu sync.RWMutex

	capacity int
	// nodes 每节点一条节点级指标序列。
	nodes map[uint]*ringBuffer[*dockclient.NodeStats]
	// containers nodes[nodeID][容器名] 一条容器级指标序列。
	containers map[uint]map[string]*ringBuffer[*dockclient.ContainerStats]
}

// New 创建历史引擎；capacity 会被夹到安全区间，传 0/负数也能得到可用缓冲。
func New(capacity int) *Engine {
	c := clampCapacity(capacity)
	return &Engine{
		capacity:   c,
		nodes:      make(map[uint]*ringBuffer[*dockclient.NodeStats]),
		containers: make(map[uint]map[string]*ringBuffer[*dockclient.ContainerStats]),
	}
}

// Capacity 返回实际生效的容量，便于测试与可观测性核对。
func (e *Engine) Capacity() int { return e.capacity }

// AppendNode 追加一帧节点级指标；nil 帧直接忽略，不产生空序列。
func (e *Engine) AppendNode(nodeID uint, stats *dockclient.NodeStats) {
	if stats == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	r, ok := e.nodes[nodeID]
	if !ok {
		r = newRingBuffer[*dockclient.NodeStats](e.capacity)
		e.nodes[nodeID] = r
	}
	r.append(stats)
}

// AppendContainers 追加某节点本轮全部运行容器的指标帧，
// 同时删除本轮已消失容器的序列，避免容器反复增删导致 map 无限增长（TR-2.1）。
// stats 为空 map 时该节点的全部容器序列被清空；nil 元素跳过。
func (e *Engine) AppendContainers(nodeID uint, stats map[string]*dockclient.ContainerStats) {
	e.mu.Lock()
	defer e.mu.Unlock()

	rings := e.containers[nodeID]
	if rings == nil {
		rings = make(map[string]*ringBuffer[*dockclient.ContainerStats])
		e.containers[nodeID] = rings
	}

	alive := make(map[string]struct{}, len(stats))
	for name, st := range stats {
		if st == nil {
			continue
		}
		alive[name] = struct{}{}
		r := rings[name]
		if r == nil {
			r = newRingBuffer[*dockclient.ContainerStats](e.capacity)
			rings[name] = r
		}
		r.append(st)
	}

	for name := range rings {
		if _, ok := alive[name]; !ok {
			delete(rings, name)
		}
	}
}

// Snapshot 返回某节点历史序列的拷贝：节点序列为切片拷贝，容器序列逐容器拷贝，
// 调用方修改返回值不会污染引擎内部。从无数据的节点得到空切片与空 map（非 null）。
// 元素本身为采样链路整份替换的 DTO 指针，不会被原地修改，与 sampler 缓存口径一致。
func (e *Engine) Snapshot(nodeID uint) dockclient.MetricsHistory {
	e.mu.RLock()
	defer e.mu.RUnlock()

	hist := dockclient.MetricsHistory{
		NodeStats:      []*dockclient.NodeStats{},
		ContainerStats: map[string][]*dockclient.ContainerStats{},
	}
	if r, ok := e.nodes[nodeID]; ok {
		hist.NodeStats = r.snapshot()
	}
	for name, r := range e.containers[nodeID] {
		hist.ContainerStats[name] = r.snapshot()
	}
	return hist
}

// PruneNodes 清理离线或已删除节点的全部序列，只保留本轮在线集合，
// 杜绝节点增删后缓冲 map 无限增长。
func (e *Engine) PruneNodes(online map[uint]struct{}) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for id := range e.nodes {
		if _, ok := online[id]; !ok {
			delete(e.nodes, id)
		}
	}
	for id := range e.containers {
		if _, ok := online[id]; !ok {
			delete(e.containers, id)
		}
	}
}
