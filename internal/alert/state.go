// Package alert 是告警评估引擎：订阅事件总线消费节点上下线与采样事件，
// 用纯函数状态机完成阈值比较、持续时长去抖、firing 去重、冷却抑制与容器退出宽限判定。
// 引擎只产出 fire/resolve 决策并交给 Sink，落库与通知副作用在 Task 5 注入，
// 从而让全部核心逻辑都能脱离 Docker/网络做表驱动单测（NFR-3）。
package alert

import (
	"time"

	"github.com/kouleen/dock-hive/internal/model"
)

// targetPhase 单目标状态机相位。
type targetPhase int

const (
	// phaseNormal 正常态：当前未越限，或处于 resolve 后的冷却抑制窗口。
	phaseNormal targetPhase = iota
	// phasePending 越限观察中：已开始连续越限但尚未达到规则持续时长。
	phasePending
	// phaseFiring 告警中：已发出 fire，期间重复越限不重复通知，恢复才 resolve。
	phaseFiring
)

// Decision 一次评估产出的动作。
type Decision int

const (
	DecisionNone Decision = iota
	DecisionFire
	DecisionResolve
)

// TargetKey 内存评估态的唯一键：规则 + 节点 + 容器名（节点规则容器名为空）。
type TargetKey struct {
	RuleID    uint
	NodeID    uint
	Container string
}

// targetState 单规则单目标的状态机内存态，随进程存活；
// 重启后由库里未 resolve 的 firing 事件重建为 phaseFiring 基准，避免通知风暴。
type targetState struct {
	phase         targetPhase
	breachSince   time.Time
	firedAt       time.Time
	resolvedAt    time.Time
	cooldownUntil time.Time
	// missingRounds 容器连续缺失的采样轮数，仅供 container.exited 宽限判定。
	missingRounds int
}

// compareBreach 按比较符判定观测值是否越限；非法比较符一律视为未越限，避免误报。
func compareBreach(op string, value, threshold float64) bool {
	switch op {
	case model.OperatorGT:
		return value > threshold
	case model.OperatorGTE:
		return value >= threshold
	case model.OperatorLT:
		return value < threshold
	case model.OperatorLTE:
		return value <= threshold
	default:
		return false
	}
}

// resolveToNormal 收敛到正常态并设置冷却窗口，返回 resolve 决策。
func resolveToNormal(st *targetState, now time.Time, cooldown time.Duration) (Decision, *targetState) {
	st.phase = phaseNormal
	st.breachSince = time.Time{}
	st.resolvedAt = now
	st.cooldownUntil = now.Add(cooldown)
	st.missingRounds = 0
	return DecisionResolve, st
}

// evaluateThreshold 阈值类指标的纯函数状态机：
// 连续越限达到 Duration 才 fire；恢复即 resolve；firing 期重复越限不重复通知；
// resolve 后的 Cooldown 窗口内再次越限一律抑制（FR-11）。
func evaluateThreshold(st *targetState, rule *model.AlertRule, value float64, now time.Time) (Decision, *targetState) {
	if st == nil {
		st = &targetState{phase: phaseNormal}
	}
	breach := compareBreach(rule.Operator, value, rule.Threshold)

	switch st.phase {
	case phaseFiring:
		if breach {
			// firing 期去重：同周期内不重复通知。
			return DecisionNone, st
		}
		return resolveToNormal(st, now, rule.Cooldown)

	case phasePending:
		if !breach {
			// 持续时长未达标即恢复：撤销观察，不产生告警。
			st.phase = phaseNormal
			st.breachSince = time.Time{}
			return DecisionNone, st
		}
		if now.Sub(st.breachSince) >= rule.Duration {
			st.phase = phaseFiring
			st.firedAt = now
			return DecisionFire, st
		}
		return DecisionNone, st

	default: // phaseNormal
		if !breach {
			return DecisionNone, st
		}
		// 冷却窗口内的重新越限视为边界抖动，抑制本次触发。
		if now.Before(st.cooldownUntil) {
			return DecisionNone, st
		}
		st.phase = phasePending
		st.breachSince = now
		if rule.Duration <= 0 {
			// 持续时长为 0：首轮越限立即 fire。
			st.phase = phaseFiring
			st.firedAt = now
			return DecisionFire, st
		}
		return DecisionNone, st
	}
}

// evaluateState 状态类指标（节点离线）的纯函数状态机：
// active=true（离线）且未 firing 立即 fire；active=false（恢复）且 firing 则 resolve。
// 心跳侧已有连续失败阈值去抖，这里不再叠加 Duration。
func evaluateState(st *targetState, active bool, now time.Time, cooldown time.Duration) (Decision, *targetState) {
	if st == nil {
		st = &targetState{phase: phaseNormal}
	}
	if active {
		if st.phase == phaseFiring {
			return DecisionNone, st
		}
		st.phase = phaseFiring
		st.firedAt = now
		return DecisionFire, st
	}
	if st.phase == phaseFiring {
		return resolveToNormal(st, now, cooldown)
	}
	return DecisionNone, st
}

// evaluateExited 容器异常退出的纯函数状态机：
// 容器连续缺失达到 graceRounds 轮才 fire，避免瞬时采样缺失误报（FR-12）；
// 容器重新出现立即 resolve；firing 期持续缺失不重复通知。
func evaluateExited(st *targetState, present bool, graceRounds int, now time.Time, cooldown time.Duration) (Decision, *targetState) {
	if st == nil {
		st = &targetState{phase: phaseNormal}
	}
	if present {
		st.missingRounds = 0
		if st.phase == phaseFiring {
			return resolveToNormal(st, now, cooldown)
		}
		st.phase = phaseNormal
		return DecisionNone, st
	}

	st.missingRounds++
	if st.phase == phaseFiring {
		return DecisionNone, st
	}
	if st.missingRounds >= graceRounds {
		st.phase = phaseFiring
		st.firedAt = now
		return DecisionFire, st
	}
	return DecisionNone, st
}
