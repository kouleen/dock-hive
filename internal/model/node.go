// Package model 定义面板持久化到 SQLite 的数据模型。
package model

import "time"

// 节点接入方式。
const (
	// NodeModeLocal 本机 Docker，通过 unix socket 直连。
	NodeModeLocal = "local"
	// NodeModeTCP Docker Remote API 明文 TCP（约定 2375 端口），无 TLS 无认证，仅限可信内网。
	NodeModeTCP = "tcp"
	// NodeModeTLS Docker Remote API + TLS 认证（默认 2376 端口）。
	NodeModeTLS = "tls"
	// NodeModeSSH SSH 隧道转发远端 docker.sock，复用 Docker SDK。
	NodeModeSSH = "ssh"
)

// 节点在线状态。
const (
	StatusUnknown = "unknown"
	StatusOnline  = "online"
	StatusOffline = "offline"
)

// SSH 认证方式。
const (
	SSHAuthPassword = "password"
	SSHAuthKey      = "key"
)

// Node 一台被纳管的 Docker 主机。
//
// 敏感字段（SSHPassword/SSHKey/TLS 私钥）以明文 PEM 存入本地 SQLite，
// 仅适用于自用面板的信任环境；TODO: 后续接入主密钥加密落盘。
type Node struct {
	ID   uint   `gorm:"primarykey" json:"id"`
	Name string `gorm:"uniqueIndex;size:64;not null" json:"name"`
	// Group 是 SQL 保留字，数据库列显式命名为 group_name 规避转义问题。
	Group  string `gorm:"column:group_name;size:32;index" json:"group"`
	Mode   string `gorm:"size:16;not null" json:"mode"`
	Status string `gorm:"size:16;not null;default:unknown" json:"status"`

	// CreatedBy 节点归属用户 ID：谁创建谁拥有，始终在其节点可见范围内。
	// 0 表示升级前遗留的无主节点，默认仅 admin 可见，需 admin 指派 owner 或授权。
	CreatedBy uint `gorm:"not null;default:0;index" json:"created_by"`

	// Address 远端主机地址 host:port（tls/ssh 模式使用）。
	Address string `gorm:"size:255" json:"address"`
	// SocketPath Docker unix socket 路径，local/ssh 模式使用。
	SocketPath string `gorm:"size:255" json:"socket_path"`

	// SSH 相关。
	SSHUser     string `gorm:"size:64" json:"ssh_user,omitempty"`
	SSHAuthType string `gorm:"size:16" json:"ssh_auth_type,omitempty"`
	SSHPassword string `gorm:"size:255" json:"-"`
	SSHKey      string `gorm:"type:text" json:"-"`
	// HostKeyInsecure 为 true 时跳过 SSH 主机密钥校验（自用内网场景）。
	// TODO: 支持 known_hosts 指纹录入后强制校验。
	HostKeyInsecure bool `json:"host_key_insecure"`

	// TLS 相关，均为 PEM 文本。
	TLSCA   string `gorm:"type:text" json:"-"`
	TLSCert string `gorm:"type:text" json:"-"`
	TLSKey  string `gorm:"type:text" json:"-"`

	// 最近一次心跳探测到的主机信息（缓存落库，离线时仍可展示）。
	DockerVersion string `gorm:"size:32" json:"docker_version"`
	HostOS        string `gorm:"size:64" json:"host_os"`
	KernelVersion string `gorm:"size:64" json:"kernel_version"`
	Architecture  string `gorm:"size:16" json:"architecture"`
	Hostname      string `gorm:"size:128" json:"hostname"`
	CPUCount      int    `json:"cpu_count"`
	MemTotal      int64  `json:"mem_total"`

	LastHeartbeat *time.Time `json:"last_heartbeat"`
	LastError     string     `gorm:"size:512" json:"last_error"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TableName 显式指定表名。
func (Node) TableName() string { return "nodes" }

// EventNodeID 实现 event.NodeScoped，供 SSE 按节点范围过滤节点状态事件。
func (n SafeNode) EventNodeID() uint { return n.ID }

// SafeView 节点脱敏视图：列表/详情接口返回时抹掉密钥材料，仅保留是否已配置的标记。
type SafeNode struct {
	Node
	SSHPasswordSet bool `json:"ssh_password_set"`
	SSHKeySet      bool `json:"ssh_key_set"`
	TLSCAset       bool `json:"tls_ca_set"`
	TLSCertSet     bool `json:"tls_cert_set"`
	TLSKeySet      bool `json:"tls_key_set"`
}

// ToView 生成脱敏视图。
func (n Node) ToView() SafeNode {
	return SafeNode{
		Node:           n,
		SSHPasswordSet: n.SSHPassword != "",
		SSHKeySet:      n.SSHKey != "",
		TLSCAset:       n.TLSCA != "",
		TLSCertSet:     n.TLSCert != "",
		TLSKeySet:      n.TLSKey != "",
	}
}

// NodeInput 是节点新增/编辑/连通测试的请求体。
//
// 必须与持久化模型 Node 分开：Node 的敏感字段标签是 json:"-"（响应脱敏），
// 而 json:"-" 在反序列化时同样会被忽略，若直接绑定 Node 会导致前端传入的
// TLS 证书/SSH 私钥等被静默丢弃、校验恒失败。NodeInput 用正常标签接收明文，
// 再由 ToModel 写入 Node；对外响应仍走 Node/SafeNode，密钥不会外泄。
type NodeInput struct {
	Name       string `json:"name"`
	Group      string `json:"group"`
	Mode       string `json:"mode"`
	SocketPath string `json:"socket_path"`
	Address    string `json:"address"`

	SSHUser         string `json:"ssh_user"`
	SSHAuthType     string `json:"ssh_auth_type"`
	SSHPassword     string `json:"ssh_password"`
	SSHKey          string `json:"ssh_key"`
	HostKeyInsecure bool   `json:"host_key_insecure"`

	TLSCA   string `json:"tls_ca"`
	TLSCert string `json:"tls_cert"`
	TLSKey  string `json:"tls_key"`
}

// ToModel 将请求 DTO 映射为持久化模型；不含运行时探测字段，由心跳链路单独维护。
func (in NodeInput) ToModel() Node {
	return Node{
		Name:            in.Name,
		Group:           in.Group,
		Mode:            in.Mode,
		SocketPath:      in.SocketPath,
		Address:         in.Address,
		SSHUser:         in.SSHUser,
		SSHAuthType:     in.SSHAuthType,
		SSHPassword:     in.SSHPassword,
		SSHKey:          in.SSHKey,
		HostKeyInsecure: in.HostKeyInsecure,
		TLSCA:           in.TLSCA,
		TLSCert:         in.TLSCert,
		TLSKey:          in.TLSKey,
	}
}
