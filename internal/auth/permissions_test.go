package auth

import "testing"

func TestMonitorPermissionsRegistered(t *testing.T) {
	// 两个新权限点必须能被全集校验识别，防止角色写入脏值。
	for _, p := range []Permission{PermMonitorView, PermMonitorManage} {
		if !IsValidPermission(p) {
			t.Fatalf("权限点 %s 未注册进 AllPermissions", p)
		}
	}

	// catalog 必须包含「监控告警」分组且含两个权限点。
	var found bool
	for _, g := range PermissionCatalog() {
		if g.Resource != "monitor" {
			continue
		}
		found = true
		if g.Label != "监控告警" {
			t.Fatalf("监控分组标签 = %q, want 监控告警", g.Label)
		}
		if len(g.Permissions) != 2 || g.Permissions[0] != PermMonitorView || g.Permissions[1] != PermMonitorManage {
			t.Fatalf("监控分组权限点错误: %v", g.Permissions)
		}
	}
	if !found {
		t.Fatal("PermissionCatalog 缺少 monitor 分组")
	}

	// 中文标签齐全。
	labels := PermissionLabels()
	for _, p := range []Permission{PermMonitorView, PermMonitorManage} {
		if labels[p] == "" {
			t.Fatalf("权限点 %s 缺少中文标签", p)
		}
	}
}
