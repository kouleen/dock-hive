package model

import "time"

// 镜像构建记录状态。
const (
	BuildStatusBuilding = "building"
	BuildStatusSuccess  = "success"
	BuildStatusFailed   = "failed"
)

// 构建上下文来源模式。
const (
	// BuildContextRemote SSH 节点上的远端目录，面板经 SSH 流式 tar 后送 daemon 构建。
	BuildContextRemote = "remote"
	// BuildContextUpload 浏览器 multipart 上传的文件集合，面板用 stdlib archive/tar 打包。
	BuildContextUpload = "upload"
)

// BuildRecord 一次 Dockerfile 镜像构建的持久化记录，供「镜像构建」页回看历史与日志。
// 推送凭据不落库（仅在请求内存活），记录里只保存推送目标引用与是否成功。
type BuildRecord struct {
	ID uint `gorm:"primarykey" json:"id"`

	NodeID   uint   `gorm:"index" json:"node_id"`
	NodeName string `gorm:"size:64" json:"node_name"`

	// Reference 构建产物的主标签（Tags 的第一个），列表页直接展示。
	Reference string `gorm:"size:255;index" json:"reference"`
	// Tags 完整标签列表的 JSON 文本（去重后），TagList 为查询后回填的非持久化视图字段。
	Tags    string   `gorm:"type:text" json:"-"`
	TagList []string `gorm:"-" json:"tags"`

	// ContextMode remote/upload；ContextPath 远端模式为节点绝对目录，上传模式为文件数摘要。
	ContextMode string `gorm:"size:16" json:"context_mode"`
	ContextPath string `gorm:"size:512" json:"context_path"`
	// Dockerfile 远端模式记录相对上下文的路径，上传模式固定为 Dockerfile。
	Dockerfile string `gorm:"size:512" json:"dockerfile"`
	NoCache    bool   `json:"no_cache"`
	Platform   string `gorm:"size:64" json:"platform"`

	Status       string `gorm:"size:16;index" json:"status"`
	Logs         string `gorm:"type:text" json:"logs"`
	ErrorMessage string `gorm:"type:text" json:"error_message"`

	// 推送结果：PushTarget 为推送引用，Pushed 仅在推送成功后置真。
	Pushed     bool   `json:"pushed"`
	PushTarget string `gorm:"size:255" json:"push_target"`

	StartedAt  time.Time  `gorm:"index" json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	DurationMs int64      `json:"duration_ms"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TableName 显式指定表名。
func (BuildRecord) TableName() string { return "build_records" }
