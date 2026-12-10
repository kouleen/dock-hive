package alert

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/sampler"
	"github.com/kouleen/dock-hive/internal/store"
)

// defaultExitGraceRounds 容器退出宽限默认轮数：连续缺失达到该轮数才判定 exited，
// 吸收单轮采样抖动。可经 New 参数覆盖以便测试。
const defaultExitGraceRounds = 2

// rulesCacheTTL 启用规则的短时缓存有效期，避免每个采样事件都查库；
// 规则变更最坏延迟一个 TTL 生效，自用低 QPS 场景可接受。
const rulesCacheTTL = 10 * time.Second

// Sink 接收引擎的 fire/resolve 决策。落库、SSE 广播与三通道通知由 Task 5 实现；
// 引擎只依赖接口，通知故障不会反噬评估循环（FR-18）。
type Sink interface {
	OnFire(ctx context.Context, ev *model.AlertEvent)
	OnResolve(ctx context.Context, ev *model.AlertEvent)
}

// NoopSink 空实现，Task 5 的真实通知器落地前用于装配，保证进程可独立运行。
type NoopSink struct{}

func (NoopSink) OnFire(context.Context, *model.AlertEvent)    {}
func (NoopSink) OnResolve(context.Context, *model.AlertEvent) {}

// Engine 告警评估引擎：单 goroutine 顺序消费事件，状态机内存态随进程存活。
type Engine struct {
	store       *store.Store
	broker      *event.Broker
	sink        Sink
	graceRounds int
	now         func() time.Time

	mu          sync.Mutex
	states      map[TargetKey]*targetState
	rules       []model.AlertRule
	rulesAt     time.Time
	rulesLoaded bool
}

// New 创建引擎；graceRounds 非正时回退默认宽限轮数。
func New(st *store.Store, b *event.Broker, sink Sink, graceRounds int) *Engine {
	if graceRounds <= 0 {
		graceRounds = defaultExitGraceRounds
	}
	if sink == nil {
		sink = NoopSink{}
	}
	return &Engine{
		store:       st,
		broker:      b,
		sink:        sink,
		graceRounds: graceRounds,
		now:         time.Now,
		states:      make(map[TargetKey]*targetState),
	}
}

// Run 阻塞消费事件直到 ctx 取消；启动时先从库内未 resolve 的 firing 事件重建基准。
func (e *Engine) Run(ctx context.Context) {
	e.rebuildFromFiring()

	ch, cancel := e.broker.Subscribe()
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-ch:
			e.dispatch(ctx, ev)
		}
	}
}

// rebuildFromFiring 把库里仍处 firing 的事件还原为 firing 态基准，
// 重启后只可能产生后续 resolve，不会重复 fire 形成通知风暴（FR-14）。
func (e *Engine) rebuildFromFiring() {
	var firing []model.AlertEvent
	if err := e.store.DB.Where("status = ?", model.AlertStatusFiring).Find(&firing).Error; err != nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ev := range firing {
		key := TargetKey{RuleID: ev.RuleID, NodeID: ev.NodeID, Container: ev.ContainerName}
		e.states[key] = &targetState{phase: phaseFiring, firedAt: ev.FiredAt}
	}
}

func (e *Engine) dispatch(ctx context.Context, ev event.Event) {
	switch data := ev.Data.(type) {
	case sampler.NodeStatsEnvelope:
		e.handleNodeStats(ctx, data)
	case sampler.ContainerStatsEnvelope:
		e.handleContainerStats(ctx, data)
	case model.SafeNode:
		e.handleNodeStatus(ctx, data)
	}
}

// loadEnabledRules 带 TTL 缓存加载启用中的规则。
func (e *Engine) loadEnabledRules() ([]model.AlertRule, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.rulesLoaded && e.now().Sub(e.rulesAt) < rulesCacheTTL {
		return e.rules, nil
	}
	var rules []model.AlertRule
	if err := e.store.DB.Where("enabled = ?", true).Find(&rules).Error; err != nil {
		return nil, err
	}
	e.rules = rules
	e.rulesAt = e.now()
	e.rulesLoaded = true
	return rules, nil
}

// ruleAppliesToNode 全局规则（node_id=0）作用于全部节点，其余只作用指定节点。
func ruleAppliesToNode(rule model.AlertRule, nodeID uint) bool {
	return rule.NodeID == 0 || rule.NodeID == nodeID
}

func (e *Engine) stateOf(key TargetKey) *targetState {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.states[key]
}

func (e *Engine) setState(key TargetKey, st *targetState) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.states[key] = st
}

// handleNodeStatus 消费节点上下线事件，只驱动 node.offline 规则。
func (e *Engine) handleNodeStatus(ctx context.Context, n model.SafeNode) {
	rules, err := e.loadEnabledRules()
	if err != nil {
		return
	}
	now := e.now()
	offline := n.Status == model.StatusOffline
	for _, rule := range rules {
		if rule.Metric != model.MetricNodeOffline || !ruleAppliesToNode(rule, n.ID) {
			continue
		}
		key := TargetKey{RuleID: rule.ID, NodeID: n.ID}
		dec, st := evaluateState(e.stateOf(key), offline, now, rule.Cooldown)
		e.applyDecision(ctx, dec, &rule, key, 0, st, now)
	}
}

// handleNodeStats 消费节点级采样，驱动 node.cpu/node.mem/node.disk 阈值规则。
func (e *Engine) handleNodeStats(ctx context.Context, env sampler.NodeStatsEnvelope) {
	if env.Stats == nil {
		return
	}
	rules, err := e.loadEnabledRules()
	if err != nil {
		return
	}
	now := env.Stats.SampledAt
	if now.IsZero() {
		now = e.now()
	}
	for _, rule := range rules {
		if rule.TargetType != model.AlertTargetNode || rule.Metric == model.MetricNodeOffline {
			continue
		}
		if !ruleAppliesToNode(rule, env.NodeID) {
			continue
		}
		value, ok := nodeMetricValue(rule.Metric, env.Stats)
		if !ok {
			continue
		}
		key := TargetKey{RuleID: rule.ID, NodeID: env.NodeID}
		dec, st := evaluateThreshold(e.stateOf(key), &rule, value, now)
		e.applyDecision(ctx, dec, &rule, key, value, st, now)
	}
}

// handleContainerStats 消费容器级采样：阈值规则按容器名取值评估，
// exited 规则按本轮运行集合做宽限缺失判定。
func (e *Engine) handleContainerStats(ctx context.Context, env sampler.ContainerStatsEnvelope) {
	rules, err := e.loadEnabledRules()
	if err != nil {
		return
	}
	now := env.SampledAt
	if now.IsZero() {
		now = e.now()
	}
	for _, rule := range rules {
		if rule.TargetType != model.AlertTargetContainer || !ruleAppliesToNode(rule, env.NodeID) {
			continue
		}
		key := TargetKey{RuleID: rule.ID, NodeID: env.NodeID, Container: rule.ContainerMatch}

		if rule.Metric == model.MetricContainerExited {
			_, present := findContainerStats(env.Stats, rule.ContainerMatch)
			dec, st := evaluateExited(e.stateOf(key), present, e.graceRounds, now, rule.Cooldown)
			e.applyDecision(ctx, dec, &rule, key, 0, st, now)
			continue
		}

		st, ok := findContainerStats(env.Stats, rule.ContainerMatch)
		if !ok {
			// 阈值规则在容器缺席本轮时不评估，缺失判定统一交给 exited 规则与宽限逻辑。
			continue
		}
		value := containerMetricValue(rule.Metric, st)
		dec, next := evaluateThreshold(e.stateOf(key), &rule, value, now)
		e.applyDecision(ctx, dec, &rule, key, value, next, now)
	}
}

// applyDecision 写回状态机并把 fire/resolve 决策交给 Sink；Sink 异常不得影响引擎，
// 由具体实现自行隔离（Task 5）。
func (e *Engine) applyDecision(ctx context.Context, dec Decision, rule *model.AlertRule, key TargetKey, value float64, st *targetState, now time.Time) {
	if st == nil {
		return
	}
	e.setState(key, st)
	switch dec {
	case DecisionFire:
		ev := e.buildEvent(rule, key, value, now)
		ev.Status = model.AlertStatusFiring
		ev.FiredAt = now
		ev.Message = buildMessage(rule, value)
		e.sink.OnFire(ctx, ev)
	case DecisionResolve:
		ev := e.buildEvent(rule, key, value, now)
		ev.Status = model.AlertStatusResolved
		ev.FiredAt = st.firedAt
		resolvedAt := now
		ev.ResolvedAt = &resolvedAt
		e.sink.OnResolve(ctx, ev)
	}
}

func (e *Engine) buildEvent(rule *model.AlertRule, key TargetKey, value float64, now time.Time) *model.AlertEvent {
	channels := []string{}
	if rule.Channels != "" {
		_ = json.Unmarshal([]byte(rule.Channels), &channels)
	}
	return &model.AlertEvent{
		RuleID:        rule.ID,
		RuleName:      rule.Name,
		NodeID:        key.NodeID,
		NodeName:      e.nodeName(key.NodeID),
		ContainerName: key.Container,
		Metric:        rule.Metric,
		Operator:      rule.Operator,
		ObservedValue: value,
		Threshold:     rule.Threshold,
		Severity:      rule.Severity,
		Channels:      channels,
		WebhookURL:    rule.WebhookURL,
	}
}

// nodeName 尽力查询节点名供事件展示；查询失败返回空串，不阻断评估。
func (e *Engine) nodeName(nodeID uint) string {
	var n model.Node
	if err := e.store.DB.Select("name").First(&n, nodeID).Error; err != nil {
		return ""
	}
	return n.Name
}

// nodeMetricValue 从节点采样帧提取规则对应指标；未知指标返回 ok=false 跳过评估。
//
// 口径必须与监控卡片展示保持一致（所见即所告警）：SSH 节点带 Host 主机真实指标时，
// node.cpu/node.mem 取整机百分比、node.disk 取根分区已用字节；Host 为 nil
// （local/tcp/tls 节点或主机命令采集失败）时回退 Docker 容器聚合/Docker 数据占用口径。
// 否则会出现卡片显示主机 CPU 90% 而引擎评估的容器聚合 CPU 不足 10%、永不告警的断层。
func nodeMetricValue(metric string, st *dockclient.NodeStats) (float64, bool) {
	switch metric {
	case model.MetricNodeCPU:
		if st.Host != nil {
			return st.Host.CPUPercent, true
		}
		return st.CPUPercent, true
	case model.MetricNodeMem:
		if st.Host != nil {
			return st.Host.MemPercent, true
		}
		return st.MemPercent, true
	case model.MetricNodeDockerUsage:
		if st.Host != nil {
			return float64(st.Host.DiskUsage), true
		}
		return float64(st.DockerDataUsage), true
	default:
		return 0, false
	}
}

// containerMetricValue 从容器采样帧提取规则对应指标。
func containerMetricValue(metric string, st *dockclient.ContainerStats) float64 {
	switch metric {
	case model.MetricContainerMem:
		return st.MemPercent
	default:
		return st.CPUPercent
	}
}

// findContainerStats 按规则里的容器标识在采样结果中定位目标容器。
//
// 关键事实：StatsBatch 产出的 map 以容器完整 ID 为键，可读名称只挂在 value.Name 上
// （见 service/container.go 与 dockclient.AttachContainerMeta），而规则的 ContainerMatch
// 来自前端表单，用户填的是容器名。直接用名字索引 ID-keyed map 必然得到 nil，
// 容器阈值规则会静默永不评估、exited 规则则会反向误报「持续缺失」。
// 匹配顺序：完整 ID（map 原生键，兼容粘贴 ID 的规则）→ Name → ShortID。
func findContainerStats(stats map[string]*dockclient.ContainerStats, match string) (*dockclient.ContainerStats, bool) {
	if match == "" {
		return nil, false
	}
	if st, ok := stats[match]; ok {
		return st, true
	}
	for _, st := range stats {
		if st == nil {
			continue
		}
		if st.Name == match || st.ShortID == match {
			return st, true
		}
	}
	return nil, false
}

// buildMessage 生成人类可读的告警消息，状态类指标不带数值比较文案。
func buildMessage(rule *model.AlertRule, value float64) string {
	switch rule.Metric {
	case model.MetricNodeOffline:
		return fmt.Sprintf("节点离线：%s", rule.Name)
	case model.MetricContainerExited:
		return fmt.Sprintf("容器 %s 异常退出：%s", rule.ContainerMatch, rule.Name)
	default:
		target := "节点"
		if rule.TargetType == model.AlertTargetContainer {
			target = "容器 " + rule.ContainerMatch
		}
		return fmt.Sprintf("%s 指标 %s 观测值 %g %s 阈值 %g：%s",
			target, rule.Metric, value, rule.Operator, rule.Threshold, rule.Name)
	}
}
