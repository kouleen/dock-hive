package store

import (
	"encoding/json"

	"gorm.io/gorm"

	"github.com/kouleen/dock-hive/internal/auth"
	"github.com/kouleen/dock-hive/internal/model"
)

// builtInBackfillGrants 各内置角色在新特性上线后需要并集补齐的权限点。
// admin/operator 拿查看+管理，viewer 仅查看；其余权限不在此处理，保持既有自定义。
// 新增权限点时在此登记，否则老库内置角色（SeedRoles 对已存在角色会跳过）永远拿不到新权限。
func builtInBackfillGrants() map[string][]auth.Permission {
	return map[string][]auth.Permission{
		model.RoleAdmin: {
			auth.PermMonitorView, auth.PermMonitorManage,
			auth.PermComposeView, auth.PermComposeManage,
		},
		model.RoleOperator: {
			auth.PermMonitorView, auth.PermMonitorManage,
			auth.PermComposeView, auth.PermComposeManage,
		},
		model.RoleViewer: {
			auth.PermMonitorView,
			auth.PermComposeView,
		},
	}
}

// BackfillBuiltInRolePermissions 对老库内置角色做权限并集补齐：
// 只增不删，保留管理员对内建角色既有的自定义权限集合；非内置的自定义角色完全不动。
// 必须独立于 SeedRoles（后者对已存在角色直接跳过），否则老库角色永远拿不到新权限点。
func BackfillBuiltInRolePermissions(db *gorm.DB) error {
	for code, extra := range builtInBackfillGrants() {
		var role model.Role
		err := db.Where("code = ? AND built_in = ?", code, true).First(&role).Error
		if err == gorm.ErrRecordNotFound {
			// 角色尚未播种（异常场景），跳过等待下一次启动。
			continue
		}
		if err != nil {
			return err
		}

		var perms []auth.Permission
		if role.Permissions != "" {
			if err := json.Unmarshal([]byte(role.Permissions), &perms); err != nil {
				return err
			}
		}
		merged, changed := unionPermissions(perms, extra)
		if !changed {
			continue
		}
		raw, err := json.Marshal(merged)
		if err != nil {
			return err
		}
		if err := db.Model(&model.Role{}).Where("id = ?", role.ID).
			Update("permissions", string(raw)).Error; err != nil {
			return err
		}
	}
	return nil
}

// unionPermissions 把 want 中缺失的权限按序追加到 base 末尾，返回新集合与是否发生变化。
// 纯函数便于单测；base 不会被原地修改。
func unionPermissions(base, want []auth.Permission) ([]auth.Permission, bool) {
	exist := make(map[auth.Permission]struct{}, len(base))
	for _, p := range base {
		exist[p] = struct{}{}
	}
	merged := append([]auth.Permission(nil), base...)
	changed := false
	for _, p := range want {
		if _, ok := exist[p]; ok {
			continue
		}
		merged = append(merged, p)
		exist[p] = struct{}{}
		changed = true
	}
	return merged, changed
}
