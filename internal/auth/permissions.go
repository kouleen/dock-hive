// 权限点是前后端共享的鉴权契约：后端路由守卫与前端 hasPermission 都使用同一组字符串，
// 禁止前端自行硬编码角色名或另造权限名。
package auth

// Permission 权限点标识，格式为「资源:动作」。
type Permission string

// 权限点全集，按资源分组。
const (
	// 节点注册与节点可见性。
	PermNodeView   Permission = "node:view"
	PermNodeManage Permission = "node:manage"

	// 容器生命周期与日志。
	PermContainerView   Permission = "container:view"
	PermContainerManage Permission = "container:manage"

	// 镜像。
	PermImageView   Permission = "image:view"
	PermImageManage Permission = "image:manage"

	// 网络。
	PermNetworkView   Permission = "network:view"
	PermNetworkManage Permission = "network:manage"

	// 数据卷。
	PermVolumeView   Permission = "volume:view"
	PermVolumeManage Permission = "volume:manage"

	// Docker Compose 项目编排。
	PermComposeView   Permission = "compose:view"
	PermComposeManage Permission = "compose:manage"

	// 操作审计只读。
	PermAuditView Permission = "audit:view"

	// 监控图表与告警。
	PermMonitorView   Permission = "monitor:view"
	PermMonitorManage Permission = "monitor:manage"

	// 用户、角色与节点授权管理（仅管理员）。
	PermUserManage Permission = "user:manage"
)

// PermissionGroup 供前端渲染角色权限勾选树，分组顺序即展示顺序。
type PermissionGroup struct {
	Resource    string       `json:"resource"`
	Label       string       `json:"label"`
	Permissions []Permission `json:"permissions"`
}

// AllPermissions 权限点全集（扁平），播种 admin 角色与校验入参时使用。
func AllPermissions() []Permission {
	return []Permission{
		PermNodeView, PermNodeManage,
		PermContainerView, PermContainerManage,
		PermImageView, PermImageManage,
		PermNetworkView, PermNetworkManage,
		PermVolumeView, PermVolumeManage,
		PermComposeView, PermComposeManage,
		PermAuditView,
		PermMonitorView, PermMonitorManage,
		PermUserManage,
	}
}

// PermissionCatalog 分组目录，/roles 接口下发给前端渲染勾选面板。
func PermissionCatalog() []PermissionGroup {
	return []PermissionGroup{
		{Resource: "node", Label: "节点", Permissions: []Permission{PermNodeView, PermNodeManage}},
		{Resource: "container", Label: "容器", Permissions: []Permission{PermContainerView, PermContainerManage}},
		{Resource: "image", Label: "镜像", Permissions: []Permission{PermImageView, PermImageManage}},
		{Resource: "network", Label: "网络", Permissions: []Permission{PermNetworkView, PermNetworkManage}},
		{Resource: "volume", Label: "数据卷", Permissions: []Permission{PermVolumeView, PermVolumeManage}},
		{Resource: "compose", Label: "Compose 编排", Permissions: []Permission{PermComposeView, PermComposeManage}},
		{Resource: "audit", Label: "审计", Permissions: []Permission{PermAuditView}},
		{Resource: "monitor", Label: "监控告警", Permissions: []Permission{PermMonitorView, PermMonitorManage}},
		{Resource: "user", Label: "用户与权限", Permissions: []Permission{PermUserManage}},
	}
}

// PermissionLabels 权限点中文说明，前端可直接展示也可自行映射。
func PermissionLabels() map[Permission]string {
	return map[Permission]string{
		PermNodeView:        "查看节点",
		PermNodeManage:      "管理节点",
		PermContainerView:   "查看容器",
		PermContainerManage: "管理容器",
		PermImageView:       "查看镜像",
		PermImageManage:     "管理镜像",
		PermNetworkView:     "查看网络",
		PermNetworkManage:   "管理网络",
		PermVolumeView:      "查看数据卷",
		PermVolumeManage:    "管理数据卷",
		PermComposeView:     "查看 Compose 项目",
		PermComposeManage:   "执行 Compose 编排",
		PermAuditView:       "查看审计",
		PermMonitorView:     "查看监控告警",
		PermMonitorManage:   "管理告警规则",
		PermUserManage:      "用户与权限管理",
	}
}

// IsValidPermission 校验入参权限点是否在全集内，防止角色表写入脏值。
func IsValidPermission(p Permission) bool {
	for _, allowed := range AllPermissions() {
		if allowed == p {
			return true
		}
	}
	return false
}
