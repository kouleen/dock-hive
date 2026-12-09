package model

import "time"

// 内置角色码，播种后固定存在；自定义角色使用其他 code。
const (
	RoleAdmin    = "admin"
	RoleOperator = "operator"
	RoleViewer   = "viewer"
)

// 用户启停状态。
const (
	UserStatusEnabled  = "enabled"
	UserStatusDisabled = "disabled"
)

// Role 角色：权限点集合以 JSON 文本数组存储（SQLite 单文件、低 QPS 自用场景），
// 不引入独立角色-权限关联表。内置角色不可删除。
type Role struct {
	ID          uint      `gorm:"primarykey" json:"id"`
	Code        string    `gorm:"uniqueIndex;size:32;not null" json:"code"`
	Name        string    `gorm:"size:64;not null" json:"name"`
	BuiltIn     bool      `json:"built_in"`
	Permissions string    `gorm:"type:text;not null;default:'[]'" json:"-"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// TableName 显式指定表名。
func (Role) TableName() string { return "roles" }

// User 面板登录用户，邮箱即登录账号；PasswordHash 永不下发。
type User struct {
	ID           uint      `gorm:"primarykey" json:"id"`
	Email        string    `gorm:"uniqueIndex;size:255;not null" json:"email"`
	PasswordHash string    `gorm:"size:255;not null" json:"-"`
	DisplayName  string    `gorm:"size:64" json:"display_name"`
	RoleID       uint      `gorm:"not null;index" json:"role_id"`
	Status       string    `gorm:"size:16;not null;default:enabled" json:"status"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// TableName 显式指定表名。
func (User) TableName() string { return "users" }

// RoleNode 角色级节点授权：角色内用户经继承获得这些节点的访问权。
type RoleNode struct {
	ID        uint      `gorm:"primarykey" json:"id"`
	RoleID    uint      `gorm:"not null;uniqueIndex:idx_role_node" json:"role_id"`
	NodeID    uint      `gorm:"not null;uniqueIndex:idx_role_node" json:"node_id"`
	CreatedAt time.Time `json:"created_at"`
}

// TableName 显式指定表名。
func (RoleNode) TableName() string { return "role_nodes" }

// UserNode 用户级追加节点授权：在角色继承之外，对单个用户额外放开的节点。
type UserNode struct {
	ID        uint      `gorm:"primarykey" json:"id"`
	UserID    uint      `gorm:"not null;uniqueIndex:idx_user_node" json:"user_id"`
	NodeID    uint      `gorm:"not null;uniqueIndex:idx_user_node" json:"node_id"`
	CreatedAt time.Time `json:"created_at"`
}

// TableName 显式指定表名。
func (UserNode) TableName() string { return "user_nodes" }
