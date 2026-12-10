package model

import "time"

// 审计操作结果。
const (
	AuditSuccess = "success"
	AuditFailed  = "failed"
)

// 审计资源类型。
const (
	ResourceNode      = "node"
	ResourceContainer = "container"
	ResourceImage     = "image"
	ResourceNetwork   = "network"
	ResourceVolume    = "volume"
	ResourceCompose   = "compose"
	ResourceUser      = "user"
	ResourceRole      = "role"
	ResourceAlert     = "alert"
)

// AuditLog 记录所有变更类操作（节点/容器/镜像/网络/卷/用户/角色），只读查询不记录。
// Actor 记录操作人邮箱；无会话上下文的后台动作记为 system。
type AuditLog struct {
	ID uint `gorm:"primarykey" json:"id"`

	Actor        string `gorm:"size:64" json:"actor"`
	NodeID       uint   `gorm:"index" json:"node_id"`
	NodeName     string `gorm:"size:64" json:"node_name"`
	ResourceType string `gorm:"size:32;index" json:"resource_type"`
	ResourceName string `gorm:"size:255" json:"resource_name"`
	Action       string `gorm:"size:64;index" json:"action"`
	Detail       string `gorm:"type:text" json:"detail"`
	Status       string `gorm:"size:16;index" json:"status"`
	ErrorMessage string `gorm:"type:text" json:"error_message"`

	CreatedAt time.Time `gorm:"index" json:"created_at"`
}

// TableName 显式指定表名。
func (AuditLog) TableName() string { return "audit_logs" }

// EventNodeID 实现 event.NodeScoped，供 SSE 按节点范围过滤审计事件。
func (a AuditLog) EventNodeID() uint { return a.NodeID }
