package alert

import (
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/model"
)

func thresholdRule(duration, cooldown time.Duration, op string, threshold float64) *model.AlertRule {
	return &model.AlertRule{
		ID: 1, TargetType: model.AlertTargetNode, Metric: model.MetricNodeCPU,
		Operator: op, Threshold: threshold, Duration: duration, Cooldown: cooldown,
	}
}

// TestCompareBreach 四种比较符的阈值判定（TR-4.2 阈值分支）。
func TestCompareBreach(t *testing.T) {
	cases := []struct {
		op        string
		value     float64
		threshold float64
		want      bool
	}{
		{model.OperatorGT, 80, 80, false},
		{model.OperatorGT, 80.1, 80, true},
		{model.OperatorGTE, 80, 80, true},
		{model.OperatorLT, 79.9, 80, true},
		{model.OperatorLTE, 80, 80, true},
		{"??", 1, 0, false},
	}
	for _, tc := range cases {
		if got := compareBreach(tc.op, tc.value, tc.threshold); got != tc.want {
			t.Fatalf("compareBreach(%s %v %v) = %v, want %v", tc.op, tc.value, tc.threshold, got, tc.want)
		}
	}
}

// TestThresholdFiresOnlyAfterSustainedDuration TR-4.1：持续达标才 fire。
func TestThresholdFiresOnlyAfterSustainedDuration(t *testing.T) {
	rule := thresholdRule(60*time.Second, 0, model.OperatorGTE, 80)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	dec, st := evaluateThreshold(nil, rule, 90, base)
	if dec != DecisionNone || st.phase != phasePending {
		t.Fatalf("首次越限应进入 pending 不 fire，实际 dec=%d phase=%d", dec, st.phase)
	}
	dec, _ = evaluateThreshold(st, rule, 91, base.Add(30*time.Second))
	if dec != DecisionNone {
		t.Fatalf("持续时长未达标不应 fire，实际 %d", dec)
	}
	dec, st = evaluateThreshold(st, rule, 92, base.Add(60*time.Second))
	if dec != DecisionFire || st.phase != phaseFiring {
		t.Fatalf("持续越限达标应 fire，实际 dec=%d phase=%d", dec, st.phase)
	}
}

// TestRecoveryBeforeDurationResetsPending 时长未达标即恢复，不产生告警且计时重置。
func TestRecoveryBeforeDurationResetsPending(t *testing.T) {
	rule := thresholdRule(60*time.Second, 0, model.OperatorGTE, 80)
	base := time.Now()

	_, st := evaluateThreshold(nil, rule, 90, base)
	dec, st := evaluateThreshold(st, rule, 10, base.Add(30*time.Second))
	if dec != DecisionNone || st.phase != phaseNormal || !st.breachSince.IsZero() {
		t.Fatalf("恢复应撤销 pending，实际 dec=%d phase=%d", dec, st.phase)
	}
	// 再次越限应作为全新观察期，不会沿用上一次的 breachSince。
	dec, st = evaluateThreshold(st, rule, 90, base.Add(40*time.Second))
	if dec != DecisionNone || st.phase != phasePending {
		t.Fatalf("恢复后再越限应重新 pending，实际 dec=%d phase=%d", dec, st.phase)
	}
	// 新观察期自 t0+40s 起算，t0+100s 才满 60s。
	dec, _ = evaluateThreshold(st, rule, 90, base.Add(100*time.Second))
	if dec != DecisionFire {
		t.Fatalf("新观察期满 60s 应 fire，实际 %d", dec)
	}
}

// TestFiringDedupAndResolve TR-4.1：firing 期不重复通知，恢复即 resolve。
func TestFiringDedupAndResolve(t *testing.T) {
	rule := thresholdRule(0, 0, model.OperatorGTE, 80)
	base := time.Now()

	dec, st := evaluateThreshold(nil, rule, 90, base)
	if dec != DecisionFire {
		t.Fatalf("Duration=0 首轮越限应立即 fire，实际 %d", dec)
	}
	if dec, _ = evaluateThreshold(st, rule, 95, base.Add(time.Second)); dec != DecisionNone {
		t.Fatalf("firing 期重复越限不应再通知，实际 %d", dec)
	}
	dec, st = evaluateThreshold(st, rule, 10, base.Add(2*time.Second))
	if dec != DecisionResolve || st.phase != phaseNormal {
		t.Fatalf("恢复应 resolve，实际 dec=%d phase=%d", dec, st.phase)
	}
}

// TestCooldownSuppressesJitter TR-4.1：冷却窗口内抖动被抑制，窗口后允许新周期。
func TestCooldownSuppressesJitter(t *testing.T) {
	const cooldown = 5 * time.Minute
	rule := thresholdRule(0, cooldown, model.OperatorGTE, 80)
	base := time.Now()

	_, st := evaluateThreshold(nil, rule, 90, base)
	_, st = evaluateThreshold(st, rule, 10, base.Add(time.Second)) // resolve，冷却到 base+5m+1s

	dec, st := evaluateThreshold(st, rule, 90, base.Add(2*time.Minute))
	if dec != DecisionNone || st.phase != phaseNormal {
		t.Fatalf("冷却窗口内再越限应被抑制，实际 dec=%d phase=%d", dec, st.phase)
	}
	dec, _ = evaluateThreshold(st, rule, 90, base.Add(6*time.Minute))
	if dec != DecisionFire {
		t.Fatalf("冷却结束后再越限应作为新周期 fire，实际 %d", dec)
	}
}

// TestOfflineStateMachine TR-4.2：离线事件 fire、重复离线去重、恢复 resolve。
func TestOfflineStateMachine(t *testing.T) {
	rule := thresholdRule(0, time.Minute, model.OperatorGTE, 0)
	now := time.Now()

	dec, st := evaluateState(nil, true, now, rule.Cooldown)
	if dec != DecisionFire || st.phase != phaseFiring {
		t.Fatalf("离线应立即 fire，实际 dec=%d phase=%d", dec, st.phase)
	}
	if dec, _ = evaluateState(st, true, now.Add(time.Second), rule.Cooldown); dec != DecisionNone {
		t.Fatalf("持续离线不应重复 fire，实际 %d", dec)
	}
	dec, st = evaluateState(st, false, now.Add(2*time.Second), rule.Cooldown)
	if dec != DecisionResolve || st.phase != phaseNormal {
		t.Fatalf("节点恢复应 resolve，实际 dec=%d phase=%d", dec, st.phase)
	}
	if dec, _ = evaluateState(st, false, now.Add(3*time.Second), rule.Cooldown); dec != DecisionNone {
		t.Fatalf("正常态重复上线事件不应产生决策，实际 %d", dec)
	}
}

// TestContainerExitGraceRounds TR-4.2：连续缺失达到宽限轮次才判 exited，恢复即 resolve。
func TestContainerExitGraceRounds(t *testing.T) {
	const grace = 2
	now := time.Now()
	cooldown := time.Minute

	dec, st := evaluateExited(nil, false, grace, now, cooldown)
	if dec != DecisionNone || st.missingRounds != 1 {
		t.Fatalf("缺失第 1 轮未达宽限不应 fire，实际 dec=%d missing=%d", dec, st.missingRounds)
	}
	dec, st = evaluateExited(st, false, grace, now.Add(time.Second), cooldown)
	if dec != DecisionFire || st.phase != phaseFiring {
		t.Fatalf("连续缺失达到宽限应 fire，实际 dec=%d phase=%d", dec, st.phase)
	}
	if dec, _ = evaluateExited(st, false, grace, now.Add(2*time.Second), cooldown); dec != DecisionNone {
		t.Fatalf("exited firing 期持续缺失不应重复 fire，实际 %d", dec)
	}
	dec, st = evaluateExited(st, true, grace, now.Add(3*time.Second), cooldown)
	if dec != DecisionResolve || st.missingRounds != 0 {
		t.Fatalf("容器重新出现应 resolve 并清零缺失计数，实际 dec=%d missing=%d", dec, st.missingRounds)
	}
	// resolve 后再次缺失：计数重新从 1 开始，不会立即 fire。
	dec, _ = evaluateExited(st, false, grace, now.Add(4*time.Second), cooldown)
	if dec != DecisionNone {
		t.Fatalf("恢复后首次缺失应重新累计宽限，实际 %d", dec)
	}
}

func TestMetricExtractors(t *testing.T) {
	stats := &dockclient.NodeStats{CPUPercent: 12, MemPercent: 30, DockerDataUsage: 4096}
	if v, ok := nodeMetricValue(model.MetricNodeCPU, stats); !ok || v != 12 {
		t.Fatalf("node.cpu 提取错误: v=%v ok=%v", v, ok)
	}
	if v, ok := nodeMetricValue(model.MetricNodeMem, stats); !ok || v != 30 {
		t.Fatalf("node.mem 提取错误: v=%v ok=%v", v, ok)
	}
	if v, ok := nodeMetricValue(model.MetricNodeDockerUsage, stats); !ok || v != 4096 {
		t.Fatalf("node.disk 提取错误: v=%v ok=%v", v, ok)
	}
	if _, ok := nodeMetricValue(model.MetricNodeOffline, stats); ok {
		t.Fatal("离线指标不应走数值提取")
	}
}
