package alert

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/sampler"
	"github.com/kouleen/dock-hive/internal/store"
)

// fakeSink 线程安全记录 fire/resolve 决策，断言通知次数与内容。
type fakeSink struct {
	mu       sync.Mutex
	fired    []*model.AlertEvent
	resolved []*model.AlertEvent
}

func (f *fakeSink) OnFire(_ context.Context, ev *model.AlertEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fired = append(f.fired, ev)
}

func (f *fakeSink) OnResolve(_ context.Context, ev *model.AlertEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolved = append(f.resolved, ev)
}

func (f *fakeSink) fireCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.fired)
}

func newTestEngine(t *testing.T, graceRounds int) (*Engine, *store.Store, *event.Broker, *fakeSink) {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/alert-engine.db")
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	b := event.New()
	sink := &fakeSink{}
	return New(st, b, sink, graceRounds), st, b, sink
}

func mustCreateRule(t *testing.T, st *store.Store, rule model.AlertRule) model.AlertRule {
	t.Helper()
	if rule.Channels == "" {
		rule.Channels = `["in_panel"]`
	}
	if err := st.DB.Create(&rule).Error; err != nil {
		t.Fatalf("建规则失败: %v", err)
	}
	return rule
}

// TestEngineNodeThresholdLifecycle 端到端走事件入口：fire 去重 → resolve 只通知一次。
func TestEngineNodeThresholdLifecycle(t *testing.T) {
	e, st, _, sink := newTestEngine(t, 0)
	rule := mustCreateRule(t, st, model.AlertRule{
		Name: "cpu", Enabled: true, TargetType: model.AlertTargetNode,
		Metric: model.MetricNodeCPU, NodeID: 0, Operator: model.OperatorGTE,
		Threshold: 80, Severity: model.SeverityCritical,
		WebhookURL: "https://hooks.example.com/engine",
	})
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	// 越限 fire。
	e.handleNodeStats(context.Background(), sampler.NodeStatsEnvelope{
		NodeID: 7, Stats: &dockclient.NodeStats{CPUPercent: 90, SampledAt: now},
	})
	if sink.fireCount() != 1 {
		t.Fatalf("首次越限应 fire 1 次，实际 %d", sink.fireCount())
	}
	if sink.fired[0].RuleID != rule.ID || sink.fired[0].NodeID != 7 ||
		sink.fired[0].ObservedValue != 90 || sink.fired[0].Status != model.AlertStatusFiring {
		t.Fatalf("fire 事件内容错误: %+v", sink.fired[0])
	}
	// 规则级 Webhook 地址作为瞬态快照透传给 Sink，不落库。
	if sink.fired[0].WebhookURL != "https://hooks.example.com/engine" {
		t.Fatalf("fire 事件 WebhookURL 透传错误: %q", sink.fired[0].WebhookURL)
	}

	// 持续越限不重复通知。
	e.handleNodeStats(context.Background(), sampler.NodeStatsEnvelope{
		NodeID: 7, Stats: &dockclient.NodeStats{CPUPercent: 95, SampledAt: now.Add(time.Second)},
	})
	if sink.fireCount() != 1 {
		t.Fatalf("firing 期不应重复 fire，实际 %d", sink.fireCount())
	}

	// 恢复 resolve。
	e.handleNodeStats(context.Background(), sampler.NodeStatsEnvelope{
		NodeID: 7, Stats: &dockclient.NodeStats{CPUPercent: 10, SampledAt: now.Add(2 * time.Second)},
	})
	if len(sink.resolved) != 1 || sink.resolved[0].Status != model.AlertStatusResolved ||
		sink.resolved[0].ResolvedAt == nil {
		t.Fatalf("恢复应产生 1 条 resolve 且带 resolved_at，实际 %+v", sink.resolved)
	}
}

// TestEngineRuleNodeScope 节点规则只作用于目标节点，全局规则作用全部节点。
func TestEngineRuleNodeScope(t *testing.T) {
	e, st, _, sink := newTestEngine(t, 0)
	mustCreateRule(t, st, model.AlertRule{
		Name: "scoped", Enabled: true, TargetType: model.AlertTargetNode,
		Metric: model.MetricNodeCPU, NodeID: 5, Operator: model.OperatorGTE, Threshold: 80,
	})
	now := time.Now()

	e.handleNodeStats(context.Background(), sampler.NodeStatsEnvelope{
		NodeID: 7, Stats: &dockclient.NodeStats{CPUPercent: 99, SampledAt: now},
	})
	if sink.fireCount() != 0 {
		t.Fatal("节点 5 的规则不应在节点 7 上触发")
	}
	e.handleNodeStats(context.Background(), sampler.NodeStatsEnvelope{
		NodeID: 5, Stats: &dockclient.NodeStats{CPUPercent: 99, SampledAt: now},
	})
	if sink.fireCount() != 1 {
		t.Fatal("目标节点采样应触发规则")
	}
}

// TestEngineContainerExitedGrace 容器连续缺失达宽限轮次才 fire，重新出现 resolve。
// 夹具复刻生产结构：map 以容器完整 ID 为键，名称挂在 value.Name 上（StatsBatch 口径）。
func TestEngineContainerExitedGrace(t *testing.T) {
	e, st, _, sink := newTestEngine(t, 2)
	mustCreateRule(t, st, model.AlertRule{
		Name: "web-exit", Enabled: true, TargetType: model.AlertTargetContainer,
		Metric: model.MetricContainerExited, NodeID: 0, ContainerMatch: "web",
		Severity: model.SeverityWarning,
	})
	now := time.Now()
	envWithout := sampler.ContainerStatsEnvelope{
		NodeID: 3, SampledAt: now,
		Stats: map[string]*dockclient.ContainerStats{
			"cid-other-0000000000000000000000000000000000000000000000000000001": {Name: "other", CPUPercent: 1},
		},
	}

	e.handleContainerStats(context.Background(), envWithout)
	if sink.fireCount() != 0 {
		t.Fatal("缺失第 1 轮不应 fire")
	}
	envWithout.SampledAt = now.Add(time.Second)
	e.handleContainerStats(context.Background(), envWithout)
	if sink.fireCount() != 1 || sink.fired[0].ContainerName != "web" {
		t.Fatalf("连续缺失 2 轮应 fire web 退出，实际 fire=%d", sink.fireCount())
	}

	// 容器重新出现（ID 键 + Name 回填）→ resolve。
	e.handleContainerStats(context.Background(), sampler.ContainerStatsEnvelope{
		NodeID: 3, SampledAt: now.Add(2 * time.Second),
		Stats: map[string]*dockclient.ContainerStats{
			"cid-web-00000000000000000000000000000000000000000000000000000001": {Name: "web", CPUPercent: 2},
		},
	})
	if len(sink.resolved) != 1 {
		t.Fatalf("容器恢复应 resolve，实际 %d 条", len(sink.resolved))
	}
}

// TestEngineContainerThreshold 容器 CPU 阈值规则按容器名在 ID-keyed map 中定位并评估。
// 回归用例：旧实现直接用名字索引 map（键是完整 ID），导致容器阈值规则静默永不 fire。
func TestEngineContainerThreshold(t *testing.T) {
	e, st, _, sink := newTestEngine(t, 0)
	mustCreateRule(t, st, model.AlertRule{
		Name: "web-cpu", Enabled: true, TargetType: model.AlertTargetContainer,
		Metric: model.MetricContainerCPU, NodeID: 0, ContainerMatch: "web",
		Operator: model.OperatorGT, Threshold: 50,
	})
	now := time.Now()
	e.handleContainerStats(context.Background(), sampler.ContainerStatsEnvelope{
		NodeID: 3, SampledAt: now,
		Stats: map[string]*dockclient.ContainerStats{
			"cid-web-00000000000000000000000000000000000000000000000000000001": {Name: "web", ShortID: "cid-web-0000", CPUPercent: 60},
		},
	})
	if sink.fireCount() != 1 || sink.fired[0].ObservedValue != 60 {
		t.Fatalf("按名称命中 ID-keyed 容器后 CPU 越限应 fire，实际 %+v", sink.fired)
	}
}

// TestFindContainerStats 覆盖容器标识的三种匹配路径与缺失场景。
func TestFindContainerStats(t *testing.T) {
	fullID := "abcdef1234567890abcdef1234567890abcdef1234567890abcdef1234567890"
	stats := map[string]*dockclient.ContainerStats{
		fullID: {Name: "srs-server", ShortID: "abcdef123456", CPUPercent: 15.4},
	}

	cases := []struct {
		name  string
		match string
		ok    bool
	}{
		{"按容器名匹配（规则表单主路径）", "srs-server", true},
		{"按短 ID 匹配", "abcdef123456", true},
		{"按完整 ID 匹配", fullID, true},
		{"不存在的容器名", "ghost", false},
		{"空标识", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, ok := findContainerStats(stats, tc.match)
			if ok != tc.ok {
				t.Fatalf("match=%q ok=%v, want %v", tc.match, ok, tc.ok)
			}
			if ok && st.CPUPercent != 15.4 {
				t.Fatalf("命中错误的容器: %+v", st)
			}
		})
	}
}

// TestEngineContainerThresholdSkipsWhenAbsent 容器本轮缺席时阈值规则不评估、不误报。
func TestEngineContainerThresholdSkipsWhenAbsent(t *testing.T) {
	e, st, _, sink := newTestEngine(t, 0)
	mustCreateRule(t, st, model.AlertRule{
		Name: "web-cpu", Enabled: true, TargetType: model.AlertTargetContainer,
		Metric: model.MetricContainerCPU, NodeID: 0, ContainerMatch: "web",
		Operator: model.OperatorGT, Threshold: 50,
	})
	e.handleContainerStats(context.Background(), sampler.ContainerStatsEnvelope{
		NodeID: 3, SampledAt: time.Now(),
		Stats: map[string]*dockclient.ContainerStats{
			"cid-other-0000000000000000000000000000000000000000000000000000001": {Name: "other", CPUPercent: 99},
		},
	})
	if sink.fireCount() != 0 {
		t.Fatalf("目标容器缺席时不应 fire，实际 %+v", sink.fired)
	}
}

// TestEngineOfflineEvent 节点离线/上线事件驱动 offline 规则 fire/resolve。
func TestEngineOfflineEvent(t *testing.T) {
	e, st, _, sink := newTestEngine(t, 0)
	mustCreateRule(t, st, model.AlertRule{
		Name: "offline", Enabled: true, TargetType: model.AlertTargetNode,
		Metric: model.MetricNodeOffline, NodeID: 0, Severity: model.SeverityCritical,
	})

	e.handleNodeStatus(context.Background(), model.SafeNode{Node: model.Node{ID: 9, Status: model.StatusOffline}})
	if sink.fireCount() != 1 || sink.fired[0].Metric != model.MetricNodeOffline {
		t.Fatalf("离线事件应 fire offline 规则，实际 %+v", sink.fired)
	}
	e.handleNodeStatus(context.Background(), model.SafeNode{Node: model.Node{ID: 9, Status: model.StatusOnline}})
	if len(sink.resolved) != 1 {
		t.Fatalf("上线事件应 resolve，实际 %d 条", len(sink.resolved))
	}
}

// TestRebuildFromFiringBaseline 重启后以库内 firing 事件重建基准，恢复只 resolve 不重复 fire。
func TestRebuildFromFiringBaseline(t *testing.T) {
	e, st, _, sink := newTestEngine(t, 0)
	rule := mustCreateRule(t, st, model.AlertRule{
		Name: "cpu", Enabled: true, TargetType: model.AlertTargetNode,
		Metric: model.MetricNodeCPU, NodeID: 0, Operator: model.OperatorGTE, Threshold: 80,
	})
	firedAt := time.Now().Add(-time.Minute)
	if err := st.DB.Create(&model.AlertEvent{
		RuleID: rule.ID, RuleName: rule.Name, NodeID: 7, Metric: rule.Metric,
		Severity: rule.Severity, Status: model.AlertStatusFiring, FiredAt: firedAt,
	}).Error; err != nil {
		t.Fatal(err)
	}

	e.rebuildFromFiring()

	// 基准已是 firing：再来越限帧不得重复 fire。
	e.handleNodeStats(context.Background(), sampler.NodeStatsEnvelope{
		NodeID: 7, Stats: &dockclient.NodeStats{CPUPercent: 99, SampledAt: time.Now()},
	})
	if sink.fireCount() != 0 {
		t.Fatal("重建基准后重复越限不应再次 fire")
	}
	// 恢复帧应产生 resolve。
	e.handleNodeStats(context.Background(), sampler.NodeStatsEnvelope{
		NodeID: 7, Stats: &dockclient.NodeStats{CPUPercent: 1, SampledAt: time.Now()},
	})
	if len(sink.resolved) != 1 {
		t.Fatalf("重建基准后恢复应 resolve，实际 %d 条", len(sink.resolved))
	}
}

// TestEngineRunStopsOnCancel TR-4.3：ctx 取消后 Run 必须退出，不泄漏 goroutine。
func TestEngineRunStopsOnCancel(t *testing.T) {
	e, _, broker, _ := newTestEngine(t, 0)
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() {
		e.Run(ctx)
		close(done)
	}()
	cancel()
	// 订阅通道存在事件也应能随 ctx 退出。
	broker.Publish(event.Event{Type: event.TypeNodeStatus})

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ctx 取消后引擎 Run 未退出")
	}
}

// TestNodeMetricValueHostPreferred SSH 节点（Host 非空）三个节点指标必须取主机口径，
// 与监控卡片展示值同源，杜绝“卡片 90% 却不告警”。
func TestNodeMetricValueHostPreferred(t *testing.T) {
	st := &dockclient.NodeStats{
		// Docker 容器聚合口径：故意设成低值，证明引擎没有误用它。
		CPUPercent:      2,
		MemPercent:      3,
		DockerDataUsage: 200,
		Host: &dockclient.HostStats{
			CPUPercent:  90,
			MemPercent:  75,
			DiskUsage:   41200,
			DiskTotal:   78400,
			DiskPercent: 52.6,
		},
	}
	cases := []struct {
		metric string
		want   float64
	}{
		{model.MetricNodeCPU, 90},
		{model.MetricNodeMem, 75},
		{model.MetricNodeDockerUsage, 41200},
	}
	for _, c := range cases {
		got, ok := nodeMetricValue(c.metric, st)
		if !ok || got != c.want {
			t.Fatalf("%s 应取 Host 口径 %v, got %v (ok=%v)", c.metric, c.want, got, ok)
		}
	}
}

// TestNodeMetricValueDockerFallback 非 SSH 节点 Host 为 nil，完全回退旧 Docker 口径。
func TestNodeMetricValueDockerFallback(t *testing.T) {
	st := &dockclient.NodeStats{CPUPercent: 12, MemPercent: 34, DockerDataUsage: 5678}
	cases := []struct {
		metric string
		want   float64
	}{
		{model.MetricNodeCPU, 12},
		{model.MetricNodeMem, 34},
		{model.MetricNodeDockerUsage, 5678},
	}
	for _, c := range cases {
		got, ok := nodeMetricValue(c.metric, st)
		if !ok || got != c.want {
			t.Fatalf("%s Host 为空时应回退 Docker 口径 %v, got %v", c.metric, c.want, got)
		}
	}
	if _, ok := nodeMetricValue("unknown.metric", st); ok {
		t.Fatal("未知指标应返回 ok=false")
	}
}

// TestEngineHostCPUFire 端到端复现线上断层：主机 CPU 90% 但容器聚合仅 2%，
// node.cpu >70 规则必须按主机口径 fire，且事件观测值为主机值 90。
func TestEngineHostCPUFire(t *testing.T) {
	e, st, _, sink := newTestEngine(t, 0)
	mustCreateRule(t, st, model.AlertRule{
		Name: "主机CPU大于70", Enabled: true, TargetType: model.AlertTargetNode,
		Metric: model.MetricNodeCPU, NodeID: 0, Operator: model.OperatorGTE,
		Threshold: 70, Severity: model.SeverityCritical,
	})
	now := time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC)

	e.handleNodeStats(context.Background(), sampler.NodeStatsEnvelope{
		NodeID: 9,
		Stats: &dockclient.NodeStats{
			CPUPercent: 2, // Docker 容器聚合口径很低
			Host:       &dockclient.HostStats{CPUPercent: 89.9, MemPercent: 33.2},
			SampledAt:  now,
		},
	})
	if sink.fireCount() != 1 {
		t.Fatalf("主机 CPU 89.9%% 越限应 fire，实际 fire 次数 %d", sink.fireCount())
	}
	if sink.fired[0].ObservedValue != 89.9 {
		t.Fatalf("观测值应为主机口径 89.9, got %v", sink.fired[0].ObservedValue)
	}

	// 主机 CPU 回落但仍高于 Docker 聚合值：resolve 判定同样必须走主机口径。
	e.handleNodeStats(context.Background(), sampler.NodeStatsEnvelope{
		NodeID: 9,
		Stats: &dockclient.NodeStats{
			CPUPercent: 1,
			Host:       &dockclient.HostStats{CPUPercent: 60, MemPercent: 30},
			SampledAt:  now.Add(time.Second),
		},
	})
	if len(sink.resolved) != 1 {
		t.Fatalf("主机 CPU 回落到 60 应 resolve，实际 %d 条", len(sink.resolved))
	}
}
