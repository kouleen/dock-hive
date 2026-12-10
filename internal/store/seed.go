package store

import (
	"encoding/json"

	"gorm.io/gorm"

	"github.com/kouleen/dock-hive/internal/auth"
	"github.com/kouleen/dock-hive/internal/model"
)

// builtInRoleSpec 定义内置角色的初始权限集合。
type builtInRoleSpec struct {
	code        string
	name        string
	permissions []auth.Permission
}

// builtInRoleSpecs admin 全权；operator 去掉用户/权限管理；viewer 仅只读与审计查看。
func builtInRoleSpecs() []builtInRoleSpec {
	viewerPerms := []auth.Permission{
		auth.PermNodeView,
		auth.PermContainerView,
		auth.PermImageView,
		auth.PermNetworkView,
		auth.PermVolumeView,
		auth.PermComposeView,
		auth.PermAuditView,
	}
	// operator 拥有除 user:manage 外的全部权限点。
	operatorPerms := make([]auth.Permission, 0, len(auth.AllPermissions()))
	for _, p := range auth.AllPermissions() {
		if p != auth.PermUserManage {
			operatorPerms = append(operatorPerms, p)
		}
	}
	return []builtInRoleSpec{
		{code: model.RoleAdmin, name: "管理员", permissions: auth.AllPermissions()},
		{code: model.RoleOperator, name: "操作员", permissions: operatorPerms},
		{code: model.RoleViewer, name: "只读用户", permissions: viewerPerms},
	}
}

// SeedRoles 幂等播种内置角色：已存在则跳过，保留管理员对权限集合的自定义修改。
func SeedRoles(db *gorm.DB) error {
	for _, spec := range builtInRoleSpecs() {
		var count int64
		if err := db.Model(&model.Role{}).Where("code = ?", spec.code).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			continue
		}
		raw, err := json.Marshal(spec.permissions)
		if err != nil {
			return err
		}
		role := model.Role{
			Code:        spec.code,
			Name:        spec.name,
			BuiltIn:     true,
			Permissions: string(raw),
		}
		if err := db.Create(&role).Error; err != nil {
			return err
		}
	}
	return nil
}
