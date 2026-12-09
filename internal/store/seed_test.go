package store

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/kouleen/dock-hive/internal/auth"
	"github.com/kouleen/dock-hive/internal/model"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestSeedRolesCreatesBuiltIns(t *testing.T) {
	s := openTestStore(t)

	var roles []model.Role
	if err := s.DB.Order("id").Find(&roles).Error; err != nil {
		t.Fatalf("查询角色失败: %v", err)
	}
	if len(roles) != 3 {
		t.Fatalf("应播种 3 个内置角色，got %d", len(roles))
	}

	byCode := map[string]model.Role{}
	for _, r := range roles {
		if !r.BuiltIn {
			t.Fatalf("角色 %s 应标记 built_in", r.Code)
		}
		byCode[r.Code] = r
	}

	// admin 必须拥有权限点全集。
	var adminPerms []auth.Permission
	if err := json.Unmarshal([]byte(byCode[model.RoleAdmin].Permissions), &adminPerms); err != nil {
		t.Fatalf("admin 权限 JSON 非法: %v", err)
	}
	if len(adminPerms) != len(auth.AllPermissions()) {
		t.Fatalf("admin 权限数=%d，期望 %d", len(adminPerms), len(auth.AllPermissions()))
	}

	// operator 不含 user:manage，viewer 只有只读权限。
	var operatorPerms []auth.Permission
	_ = json.Unmarshal([]byte(byCode[model.RoleOperator].Permissions), &operatorPerms)
	for _, p := range operatorPerms {
		if p == auth.PermUserManage {
			t.Fatal("operator 不应拥有 user:manage")
		}
	}
	var viewerPerms []auth.Permission
	_ = json.Unmarshal([]byte(byCode[model.RoleViewer].Permissions), &viewerPerms)
	for _, p := range viewerPerms {
		if p == auth.PermNodeManage || p == auth.PermUserManage {
			t.Fatalf("viewer 不应含管理权限 %s", p)
		}
	}
}

func TestSeedRolesIdempotent(t *testing.T) {
	s := openTestStore(t)
	// 再次播种不应产生重复角色。
	if err := SeedRoles(s.DB); err != nil {
		t.Fatalf("二次播种报错: %v", err)
	}
	var count int64
	s.DB.Model(&model.Role{}).Count(&count)
	if count != 3 {
		t.Fatalf("二次播种后角色数应仍为 3，got %d", count)
	}
}

func TestMigrateIncludesAuthAndGrantTables(t *testing.T) {
	s := openTestStore(t)
	for _, table := range []string{"users", "roles", "role_nodes", "user_nodes"} {
		if !s.DB.Migrator().HasTable(table) {
			t.Fatalf("迁移后应存在表 %s", table)
		}
	}
	if !s.DB.Migrator().HasColumn(&model.Node{}, "created_by") {
		t.Fatal("nodes 表应包含 created_by 列")
	}
}
