package store

import (
	"encoding/json"
	"testing"

	"github.com/kouleen/dock-hive/internal/auth"
	"github.com/kouleen/dock-hive/internal/model"
)

// mustMarshalPerms 序列化权限集合，测试辅助。
func mustMarshalPerms(t *testing.T, perms []auth.Permission) string {
	t.Helper()
	raw, err := json.Marshal(perms)
	if err != nil {
		t.Fatalf("序列化权限失败: %v", err)
	}
	return string(raw)
}

// loadRolePerms 读取指定角色码的权限集合。
func loadRolePerms(t *testing.T, s *Store, code string) []auth.Permission {
	t.Helper()
	var role model.Role
	if err := s.DB.Where("code = ?", code).First(&role).Error; err != nil {
		t.Fatalf("读取角色 %s 失败: %v", code, err)
	}
	var perms []auth.Permission
	if err := json.Unmarshal([]byte(role.Permissions), &perms); err != nil {
		t.Fatalf("角色 %s 权限 JSON 非法: %v", code, err)
	}
	return perms
}

func containsPerm(perms []auth.Permission, want auth.Permission) bool {
	for _, p := range perms {
		if p == want {
			return true
		}
	}
	return false
}

// TestBackfillBuiltInRolePermissionsUnion 模拟「老库已存在且被自定义过、缺监控权限」的内置角色，
// 执行补齐后断言：只增不删、admin/operator 拿 view+manage、viewer 仅 view、自定义角色不动。
func TestBackfillBuiltInRolePermissionsUnion(t *testing.T) {
	s := openTestStore(t)

	// 1. 把三个内置角色改写成「升级前」的旧权限集合（无任何 monitor 权限），
	//    并刻意保留各自的自定义权限，验证补齐不会覆盖它们。
	oldAdmin := []auth.Permission{auth.PermNodeView, auth.PermNodeManage, auth.PermUserManage}
	oldOperator := []auth.Permission{auth.PermNodeView, auth.PermContainerManage}
	oldViewer := []auth.Permission{auth.PermNodeView, auth.PermAuditView}
	oldSets := map[string][]auth.Permission{
		model.RoleAdmin:    oldAdmin,
		model.RoleOperator: oldOperator,
		model.RoleViewer:   oldViewer,
	}
	for code, perms := range oldSets {
		if err := s.DB.Model(&model.Role{}).Where("code = ?", code).
			Update("permissions", mustMarshalPerms(t, perms)).Error; err != nil {
			t.Fatalf("预置旧权限失败 %s: %v", code, err)
		}
	}

	// 2. 新建一个自定义角色，补齐流程绝不能触碰。
	custom := model.Role{
		Code:        "custom-team",
		Name:        "自定义角色",
		BuiltIn:     false,
		Permissions: mustMarshalPerms(t, []auth.Permission{auth.PermImageView}),
	}
	if err := s.DB.Create(&custom).Error; err != nil {
		t.Fatalf("创建自定义角色失败: %v", err)
	}

	// 3. 执行补齐。
	if err := BackfillBuiltInRolePermissions(s.DB); err != nil {
		t.Fatalf("补齐报错: %v", err)
	}

	// 4. admin：旧权限全保留 + 监控与 compose 的查看/管理权限。
	adminPerms := loadRolePerms(t, s, model.RoleAdmin)
	for _, want := range append(oldAdmin,
		auth.PermMonitorView, auth.PermMonitorManage,
		auth.PermComposeView, auth.PermComposeManage) {
		if !containsPerm(adminPerms, want) {
			t.Fatalf("admin 缺少权限 %s，实际 %v", want, adminPerms)
		}
	}

	// 5. operator：旧权限全保留 + 监控与 compose 的查看/管理权限。
	operatorPerms := loadRolePerms(t, s, model.RoleOperator)
	for _, want := range append(oldOperator,
		auth.PermMonitorView, auth.PermMonitorManage,
		auth.PermComposeView, auth.PermComposeManage) {
		if !containsPerm(operatorPerms, want) {
			t.Fatalf("operator 缺少权限 %s，实际 %v", want, operatorPerms)
		}
	}

	// 6. viewer：只补 view（监控 + compose），绝不授予任何 manage。
	viewerPerms := loadRolePerms(t, s, model.RoleViewer)
	for _, want := range append(oldViewer, auth.PermMonitorView, auth.PermComposeView) {
		if !containsPerm(viewerPerms, want) {
			t.Fatalf("viewer 缺少权限 %s，实际 %v", want, viewerPerms)
		}
	}
	if containsPerm(viewerPerms, auth.PermMonitorManage) {
		t.Fatal("viewer 不应被授予 monitor:manage")
	}
	if containsPerm(viewerPerms, auth.PermComposeManage) {
		t.Fatal("viewer 不应被授予 compose:manage")
	}

	// 7. 自定义角色权限保持原样。
	var gotCustom model.Role
	if err := s.DB.Where("code = ?", "custom-team").First(&gotCustom).Error; err != nil {
		t.Fatalf("读取自定义角色失败: %v", err)
	}
	if gotCustom.Permissions != custom.Permissions {
		t.Fatalf("自定义角色被改动: got %s, want %s", gotCustom.Permissions, custom.Permissions)
	}
}

// TestBackfillIdempotent 补齐重复执行不应产生变化，也不报错。
func TestBackfillIdempotent(t *testing.T) {
	s := openTestStore(t)

	before := map[string]string{}
	for _, code := range []string{model.RoleAdmin, model.RoleOperator, model.RoleViewer} {
		var role model.Role
		if err := s.DB.Where("code = ?", code).First(&role).Error; err != nil {
			t.Fatalf("读取角色失败: %v", err)
		}
		before[code] = role.Permissions
	}

	if err := BackfillBuiltInRolePermissions(s.DB); err != nil {
		t.Fatalf("二次补齐报错: %v", err)
	}

	for code, want := range before {
		var role model.Role
		if err := s.DB.Where("code = ?", code).First(&role).Error; err != nil {
			t.Fatalf("读取角色失败: %v", err)
		}
		if role.Permissions != want {
			t.Fatalf("角色 %s 二次补齐后发生变化: got %s, want %s", code, role.Permissions, want)
		}
	}
}

// TestOpenAppliesMonitorBackfill 全新库经 Open 后，viewer 也应直接具备 monitor:view。
func TestOpenAppliesMonitorBackfill(t *testing.T) {
	s := openTestStore(t)
	viewerPerms := loadRolePerms(t, s, model.RoleViewer)
	if !containsPerm(viewerPerms, auth.PermMonitorView) {
		t.Fatalf("全新库 viewer 应在 Open 补齐后具备 monitor:view，实际 %v", viewerPerms)
	}
	if !containsPerm(viewerPerms, auth.PermComposeView) {
		t.Fatalf("全新库 viewer 应具备 compose:view，实际 %v", viewerPerms)
	}
	adminPerms := loadRolePerms(t, s, model.RoleAdmin)
	if !containsPerm(adminPerms, auth.PermMonitorManage) {
		t.Fatalf("全新库 admin 应具备 monitor:manage，实际 %v", adminPerms)
	}
	if !containsPerm(adminPerms, auth.PermComposeManage) {
		t.Fatalf("全新库 admin 应具备 compose:manage，实际 %v", adminPerms)
	}
}

func TestUnionPermissions(t *testing.T) {
	base := []auth.Permission{auth.PermNodeView, auth.PermContainerView}
	merged, changed := unionPermissions(base, []auth.Permission{auth.PermNodeView, auth.PermMonitorView})
	if !changed {
		t.Fatal("存在缺失权限时 changed 应为 true")
	}
	if len(merged) != 3 || !containsPerm(merged, auth.PermMonitorView) {
		t.Fatalf("并集结果错误: %v", merged)
	}
	// base 底层数组不应被修改。
	if len(base) != 2 {
		t.Fatalf("unionPermissions 原地修改了 base: %v", base)
	}

	// 全部已存在时 changed=false。
	_, changed = unionPermissions(merged, []auth.Permission{auth.PermNodeView})
	if changed {
		t.Fatal("无缺失权限时 changed 应为 false")
	}
}
