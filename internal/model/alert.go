package model

import (
	"encoding/json"
	"strings"
	"time"
)

// 告警规则目标类型。
const (
	AlertTargetNode      = "node"
	AlertTargetContainer = "container"
)

// 告警指标标识：节点离线/节点三类资源/容器两类资源/容器异常退出（FR-7）。
const (
	MetricNodeOffline     = "node.offline"
	MetricNodeCPU         = "node.cpu"
	MetricNodeMem         = "node.mem"
	MetricNodeDockerUsage = "node.disk"
	MetricContainerCPU    = "container.cpu"
	MetricContainerMem    = "container.mem"
	MetricContainerExited = "container.exited"
)

// 阈值比较符；状态类指标（offline/exited）不使用比较符。
const (
	OperatorGT  = ">"
	OperatorGTE = ">="
	OperatorLT  = "<"
	OperatorLTE = "<="
)

// 告警严重级别。
const (
	SeverityInfo     = "info"
	SeverityWarning  = "warning"
	SeverityCritical = "critical"
)

// 通知通道：面板内默认始终可用，邮件/Webhook 为可选外部通道。
const (
	ChannelInPanel = "in_panel"
	ChannelEmail   = "email"
	ChannelWebhook = "webhook"
)

// 告警事件状态。
const (
	AlertStatusFiring   = "firing"
	AlertStatusResolved = "resolved"
)

// AlertRule 告警规则：静态阈值 + 持续时长判定，通道集合以 JSON 文本数组存储，
// 与 Role.Permissions 同风格，不引入独立关联表。
type AlertRule struct {
	ID uint `gorm:"primarykey" json:"id"`

	Name    string `gorm:"size:128;not null;index" json:"name"`
	Enabled bool   `gorm:"not null;default:true" json:"enabled"`

	// TargetType 目标类型 node/container，须与 Metric 归属一致。
	TargetType string `gorm:"size:16;not null;index" json:"target_type"`
	Metric     string `gorm:"size:32;not null;index" json:"metric"`

	// NodeID 规则作用节点；0 表示全部节点的全局规则，仅 admin 可建/改。
	NodeID uint `gorm:"not null;default:0;index" json:"node_id"`
	// ContainerMatch 容器名精确匹配；容器规则必填，节点规则忽略。
	ContainerMatch string `gorm:"size:128" json:"container_match"`

	// Operator/Threshold 阈值类指标必填；状态类指标 Operator 留空、Threshold 忽略。
	Operator  string  `gorm:"size:8" json:"operator"`
	Threshold float64 `json:"threshold"`

	// Duration 持续时长：指标连续越限达到该时长才 fire；0 表示首轮即触发。
	Duration time.Duration `gorm:"not null;default:0" json:"-"`
	// Cooldown 冷却时间：一次 firing 周期结束后，边界抖动在该窗口内被抑制。
	Cooldown time.Duration `gorm:"not null;default:0" json:"-"`

	Severity string `gorm:"size:16;not null" json:"severity"`
	// Channels 通知通道 JSON 文本数组，如 ["in_panel","email"]。
	Channels string `gorm:"type:text;not null;default:'[]'" json:"-"`

	// WebhookURL 规则级 Webhook 地址，可选；为空时回退全局 DOCKHIVE_ALERT_WEBHOOK_URL。
	WebhookURL string `gorm:"size:512" json:"-"`

	CreatedBy uint `gorm:"not null;default:0;index" json:"created_by"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TableName 显式指定表名。
func (AlertRule) TableName() string { return "alert_rules" }

// AlertRuleView 规则对外视图：时长以秒暴露、通道解码为切片，
// 避免前端直接消费 duration 纳秒与 JSON 文本字符串。
type AlertRuleView struct {
	ID              uint     `json:"id"`
	Name            string   `json:"name"`
	Enabled         bool     `json:"enabled"`
	TargetType      string   `json:"target_type"`
	Metric          string   `json:"metric"`
	NodeID          uint     `json:"node_id"`
	ContainerMatch  string   `json:"container_match"`
	Operator        string   `json:"operator"`
	Threshold       float64  `json:"threshold"`
	DurationSeconds int64    `json:"duration_seconds"`
	Severity        string   `json:"severity"`
	Channels        []string `json:"channels"`
	// WebhookURL 规则级地址，空串表示回退全局环境变量配置。
	WebhookURL      string    `json:"webhook_url"`
	CooldownSeconds int64     `json:"cooldown_seconds"`
	CreatedBy       uint      `json:"created_by"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// ToView 把持久化模型转为对外视图；通道 JSON 损坏时降级为空数组而非 500。
func (r AlertRule) ToView() AlertRuleView {
	channels := []string{}
	if r.Channels != "" {
		_ = json.Unmarshal([]byte(r.Channels), &channels)
	}
	if channels == nil {
		channels = []string{}
	}
	return AlertRuleView{
		ID:              r.ID,
		Name:            r.Name,
		Enabled:         r.Enabled,
		TargetType:      r.TargetType,
		Metric:          r.Metric,
		NodeID:          r.NodeID,
		ContainerMatch:  r.ContainerMatch,
		Operator:        r.Operator,
		Threshold:       r.Threshold,
		DurationSeconds: int64(r.Duration / time.Second),
		Severity:        r.Severity,
		Channels:        channels,
		WebhookURL:      r.WebhookURL,
		CooldownSeconds: int64(r.Cooldown / time.Second),
		CreatedBy:       r.CreatedBy,
		CreatedAt:       r.CreatedAt,
		UpdatedAt:       r.UpdatedAt,
	}
}

// AlertRuleInput 规则新增/编辑请求体，与持久化模型分离：
// 时长用秒、通道用切片，落库前由 ToModel 转换为 Duration 与 JSON 文本。
type AlertRuleInput struct {
	Name            string   `json:"name"`
	Enabled         *bool    `json:"enabled"`
	TargetType      string   `json:"target_type"`
	Metric          string   `json:"metric"`
	NodeID          uint     `json:"node_id"`
	ContainerMatch  string   `json:"container_match"`
	Operator        string   `json:"operator"`
	Threshold       float64  `json:"threshold"`
	DurationSeconds int64    `json:"duration_seconds"`
	Severity        string   `json:"severity"`
	Channels        []string `json:"channels"`
	// WebhookURL 规则级 Webhook 地址，可选；空白落库为空串，通知时回退全局环境变量。
	WebhookURL      string `json:"webhook_url"`
	CooldownSeconds int64  `json:"cooldown_seconds"`
}

// ToModel 将请求 DTO 映射为持久化模型；enabled 缺省（nil）时默认启用。
func (in AlertRuleInput) ToModel(createdBy uint) AlertRule {
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	channels := in.Channels
	if channels == nil {
		channels = []string{}
	}
	raw, _ := json.Marshal(channels)
	return AlertRule{
		Name:           strings.TrimSpace(in.Name),
		Enabled:        enabled,
		TargetType:     in.TargetType,
		Metric:         in.Metric,
		NodeID:         in.NodeID,
		ContainerMatch: strings.TrimSpace(in.ContainerMatch),
		Operator:       in.Operator,
		Threshold:      in.Threshold,
		Duration:       time.Duration(in.DurationSeconds) * time.Second,
		Severity:       in.Severity,
		Channels:       string(raw),
		WebhookURL:     strings.TrimSpace(in.WebhookURL),
		Cooldown:       time.Duration(in.CooldownSeconds) * time.Second,
		CreatedBy:      createdBy,
	}
}

// AlertEvent 一次告警 fire/resolve 的持久化记录；规则名做快照，
// 规则后续删除/改名不影响历史事件追溯。Task 5 起由告警引擎写入。
type AlertEvent struct {
	ID uint `gorm:"primarykey" json:"id"`

	RuleID        uint   `gorm:"not null;index" json:"rule_id"`
	RuleName      string `gorm:"size:128;not null;index" json:"rule_name"`
	NodeID        uint   `gorm:"not null;index" json:"node_id"`
	NodeName      string `gorm:"size:64" json:"node_name"`
	ContainerName string `gorm:"size:128" json:"container_name"`

	Metric   string `gorm:"size:32;not null;index" json:"metric"`
	Operator string `gorm:"size:8" json:"operator"`
	// ObservedValue 触发时观测值；状态类指标为 0，前端按指标类型决定是否展示。
	ObservedValue float64 `json:"observed_value"`
	Threshold     float64 `json:"threshold"`
	Severity      string  `gorm:"size:16;not null;index" json:"severity"`
	Status        string  `gorm:"size:16;not null;index" json:"status"`
	Message       string  `gorm:"type:text" json:"message"`

	// ChannelsSent/ChannelsFailed 通知通道执行结果 JSON 文本数组，失败隔离、分别记录。
	ChannelsSent   string `gorm:"type:text" json:"-"`
	ChannelsFailed string `gorm:"type:text" json:"-"`

	// Channels 本次事件应执行的通知通道（来自规则快照），仅进程内传递不落库；
	// 由告警引擎填充、通知 Sink 消费。
	Channels []string `gorm:"-" json:"-"`

	// WebhookURL 规则级 Webhook 地址快照（来自规则），仅进程内传递不落库；
	// 为空时通知 Sink 回退全局环境变量配置。
	WebhookURL string `gorm:"-" json:"-"`

	FiredAt    time.Time  `gorm:"not null;index" json:"fired_at"`
	ResolvedAt *time.Time `json:"resolved_at"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TableName 显式指定表名。
func (AlertEvent) TableName() string { return "alert_events" }

// EventNodeID 实现 event.NodeScoped，供 SSE 按订阅者节点范围过滤告警事件。
// 事件的 NodeID 始终是具体被评估节点（全局规则也按实际触发节点落事件），不含 0。
func (e AlertEvent) EventNodeID() uint { return e.NodeID }

// AlertEventView 告警事件对外视图：通道执行结果解码为切片，避免前端消费 JSON 文本。
type AlertEventView struct {
	ID             uint       `json:"id"`
	RuleID         uint       `json:"rule_id"`
	RuleName       string     `json:"rule_name"`
	NodeID         uint       `json:"node_id"`
	NodeName       string     `json:"node_name"`
	ContainerName  string     `json:"container_name"`
	Metric         string     `json:"metric"`
	Operator       string     `json:"operator"`
	ObservedValue  float64    `json:"observed_value"`
	Threshold      float64    `json:"threshold"`
	Severity       string     `json:"severity"`
	Status         string     `json:"status"`
	Message        string     `json:"message"`
	ChannelsSent   []string   `json:"channels_sent"`
	ChannelsFailed []string   `json:"channels_failed"`
	FiredAt        time.Time  `json:"fired_at"`
	ResolvedAt     *time.Time `json:"resolved_at"`
	CreatedAt      time.Time  `json:"created_at"`
}

// ToView 把持久化事件转为视图；通道 JSON 损坏时降级为空数组而非 500。
func (e AlertEvent) ToView() AlertEventView {
	return AlertEventView{
		ID:             e.ID,
		RuleID:         e.RuleID,
		RuleName:       e.RuleName,
		NodeID:         e.NodeID,
		NodeName:       e.NodeName,
		ContainerName:  e.ContainerName,
		Metric:         e.Metric,
		Operator:       e.Operator,
		ObservedValue:  e.ObservedValue,
		Threshold:      e.Threshold,
		Severity:       e.Severity,
		Status:         e.Status,
		Message:        e.Message,
		ChannelsSent:   decodeStringArray(e.ChannelsSent),
		ChannelsFailed: decodeStringArray(e.ChannelsFailed),
		FiredAt:        e.FiredAt,
		ResolvedAt:     e.ResolvedAt,
		CreatedAt:      e.CreatedAt,
	}
}

// decodeStringArray 解码 JSON 文本数组；空串/损坏输入统一回退空切片（非 null）。
func decodeStringArray(raw string) []string {
	out := []string{}
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	if out == nil {
		out = []string{}
	}
	return out
}
