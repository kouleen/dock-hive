package service

import (
	"context"
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/auth"
	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/store"
)

func newUserTestService(t *testing.T) (*Service, model.User, model.Role, model.Role) {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/users.db")
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := New(&config.Config{SessionTTL: time.Hour}, st, dockclient.NewManager(nil), event.New())

	var adminRole, viewerRole model.Role
	st.DB.Where("code = ?", model.RoleAdmin).First(&adminRole)
	st.DB.Where("code = ?", model.RoleViewer).First(&viewerRole)
	hash, _ := auth.HashPassword("password123")
	admin := model.User{Email: "admin@example.com", PasswordHash: hash, DisplayName: "admin", RoleID: adminRole.ID, Status: model.UserStatusEnabled}
	if err := st.DB.Create(&admin).Error; err != nil {
		t.Fatalf("创建 admin 失败: %v", err)
	}
	return svc, admin, adminRole, viewerRole
}

func adminCtx(admin model.User) context.Context {
	return ContextWithSession(context.Background(), Session{UserID: admin.ID, Email: admin.Email})
}

func TestCreateUserValidationAndSuccess(t *testing.T) {
	svc, admin, _, viewerRole := newUserTestService(t)
	ctx := adminCtx(admin)

	// 弱密码。
	if _, err := svc.CreateUser(ctx, CreateUserInput{Email: "weak@example.com", Password: "short", RoleID: viewerRole.ID}); err != ErrWeakPassword {
		t.Fatalf("弱密码应返回 ErrWeakPassword，实际 %v", err)
	}
	// 角色不存在。
	if _, err := svc.CreateUser(ctx, CreateUserInput{Email: "norole@example.com", Password: "password123", RoleID: 9999}); err != ErrRoleNotFound {
		t.Fatalf("不存在角色应返回 ErrRoleNotFound，实际 %v", err)
	}
	// 成功。
	dto, err := svc.CreateUser(ctx, CreateUserInput{Email: "New@Example.com", Password: "password123", RoleID: viewerRole.ID})
	if err != nil {
		t.Fatalf("建用户失败: %v", err)
	}
	if dto.Email != "new@example.com" {
		t.Fatalf("邮箱应规范化为小写，实际 %q", dto.Email)
	}
	// 重复邮箱。
	if _, err := svc.CreateUser(ctx, CreateUserInput{Email: "new@example.com", Password: "password123", RoleID: viewerRole.ID}); err != ErrEmailExists {
		t.Fatalf("重复邮箱应返回 ErrEmailExists，实际 %v", err)
	}
}

func TestUpdateUserSelfDisableRejected(t *testing.T) {
	svc, admin, adminRole, viewerRole := newUserTestService(t)
	ctx := adminCtx(admin)

	other, err := svc.CreateUser(ctx, CreateUserInput{Email: "other@example.com", Password: "password123", RoleID: viewerRole.ID})
	if err != nil {
		t.Fatalf("建用户失败: %v", err)
	}
	// 停用自己被拒。
	if _, err := svc.UpdateUser(ctx, admin.ID, UpdateUserInput{DisplayName: "admin", RoleID: adminRole.ID, Status: model.UserStatusDisabled}); err != ErrSelfMutation {
		t.Fatalf("自停用应返回 ErrSelfMutation，实际 %v", err)
	}
	// 停用别人允许。
	updated, err := svc.UpdateUser(ctx, other.ID, UpdateUserInput{DisplayName: "other2", RoleID: viewerRole.ID, Status: model.UserStatusDisabled})
	if err != nil {
		t.Fatalf("停用他人失败: %v", err)
	}
	if updated.Status != model.UserStatusDisabled {
		t.Fatal("状态应为 disabled")
	}
}

func TestDeleteUserSelfRejectedAndGrantCleanup(t *testing.T) {
	svc, admin, _, viewerRole := newUserTestService(t)
	ctx := adminCtx(admin)

	other, err := svc.CreateUser(ctx, CreateUserInput{Email: "del@example.com", Password: "password123", RoleID: viewerRole.ID})
	if err != nil {
		t.Fatalf("建用户失败: %v", err)
	}
	node := model.Node{Name: "n1", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := svc.store.DB.Create(&node).Error; err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	if err := svc.SetUserNodes(ctx, other.ID, NodeGrantInput{NodeIDs: []uint{node.ID}}); err != nil {
		t.Fatalf("写用户授权失败: %v", err)
	}
	// 自删被拒。
	if err := svc.DeleteUser(ctx, admin.ID); err != ErrSelfMutation {
		t.Fatalf("自删应返回 ErrSelfMutation，实际 %v", err)
	}
	// 删除他人成功且授权残表清理。
	if err := svc.DeleteUser(ctx, other.ID); err != nil {
		t.Fatalf("删除用户失败: %v", err)
	}
	var count int64
	svc.store.DB.Model(&model.UserNode{}).Where("user_id = ?", other.ID).Count(&count)
	if count != 0 {
		t.Fatal("删除用户后 user_nodes 残表应被清理")
	}
}

func TestResetPasswordTakesEffect(t *testing.T) {
	svc, admin, _, viewerRole := newUserTestService(t)
	ctx := adminCtx(admin)
	other, err := svc.CreateUser(ctx, CreateUserInput{Email: "pw@example.com", Password: "password123", RoleID: viewerRole.ID})
	if err != nil {
		t.Fatalf("建用户失败: %v", err)
	}
	if err := svc.ResetPassword(ctx, other.ID, ResetPasswordInput{Password: "newpassword"}); err != nil {
		t.Fatalf("重置密码失败: %v", err)
	}
	if _, err := svc.Login(ctx, LoginInput{Email: "pw@example.com", Password: "newpassword"}); err != nil {
		t.Fatalf("新密码应可登录: %v", err)
	}
	if err := svc.ResetPassword(ctx, other.ID, ResetPasswordInput{Password: "short"}); err != ErrWeakPassword {
		t.Fatalf("弱密码应被拒，实际 %v", err)
	}
}

func TestRolePermissionUpdateAppliesImmediately(t *testing.T) {
	svc, admin, _, viewerRole := newUserTestService(t)
	ctx := adminCtx(admin)

	// 非法权限点拒绝。
	if _, err := svc.UpdateRolePermissions(ctx, viewerRole.ID, UpdateRolePermissionsInput{Permissions: []string{"fake:perm"}}); err == nil {
		t.Fatal("非法权限点应被拒绝")
	}
	// 收敛为仅 node:view。
	updated, err := svc.UpdateRolePermissions(ctx, viewerRole.ID, UpdateRolePermissionsInput{
		Permissions: []string{string(auth.PermNodeView), string(auth.PermNodeView)},
	})
	if err != nil {
		t.Fatalf("更新角色权限失败: %v", err)
	}
	if len(updated.Permissions) != 1 || updated.Permissions[0] != string(auth.PermNodeView) {
		t.Fatalf("权限应去重后仅含 node:view，实际 %v", updated.Permissions)
	}
	// 下次请求实时解析即为新集合（会话不缓存权限）。
	perms, err := svc.PermissionsForRole(viewerRole.ID)
	if err != nil {
		t.Fatalf("读取权限失败: %v", err)
	}
	if len(perms) != 1 || perms[0] != string(auth.PermNodeView) {
		t.Fatalf("权限变更应立即生效，实际 %v", perms)
	}
}

func TestNodeGrantsReflectInScopeAndCascade(t *testing.T) {
	svc, admin, _, viewerRole := newUserTestService(t)
	ctx := adminCtx(admin)
	other, err := svc.CreateUser(ctx, CreateUserInput{Email: "grant@example.com", Password: "password123", RoleID: viewerRole.ID})
	if err != nil {
		t.Fatalf("建用户失败: %v", err)
	}
	node := model.Node{Name: "grant-node", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := svc.store.DB.Create(&node).Error; err != nil {
		t.Fatalf("建节点失败: %v", err)
	}

	// 授权前 scope 为空。
	scope, _ := svc.ResolveNodeScope(Session{UserID: other.ID})
	if scope.CanAccess(node.ID) {
		t.Fatal("授权前不应可见")
	}
	// 不存在的节点拒绝写入。
	if err := svc.SetUserNodes(ctx, other.ID, NodeGrantInput{NodeIDs: []uint{node.ID, 9999}}); err == nil {
		t.Fatal("含不存在节点的授权应被拒绝")
	}
	// 用户级授权写入后立即进入 scope。
	if err := svc.SetUserNodes(ctx, other.ID, NodeGrantInput{NodeIDs: []uint{node.ID}}); err != nil {
		t.Fatalf("写用户授权失败: %v", err)
	}
	scope, _ = svc.ResolveNodeScope(Session{UserID: other.ID})
	if !scope.CanAccess(node.ID) {
		t.Fatal("用户授权后 scope 应立即包含该节点")
	}
	// 角色级授权同样生效。
	node2 := model.Node{Name: "role-node", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := svc.store.DB.Create(&node2).Error; err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	if err := svc.SetRoleNodes(ctx, viewerRole.ID, NodeGrantInput{NodeIDs: []uint{node2.ID}}); err != nil {
		t.Fatalf("写角色授权失败: %v", err)
	}
	scope, _ = svc.ResolveNodeScope(Session{UserID: other.ID})
	if !scope.CanAccess(node2.ID) {
		t.Fatal("角色授权后 scope 应包含该节点")
	}
	// 全量覆盖：清空用户授权。
	if err := svc.SetUserNodes(ctx, other.ID, NodeGrantInput{NodeIDs: nil}); err != nil {
		t.Fatalf("清空授权失败: %v", err)
	}
	scope, _ = svc.ResolveNodeScope(Session{UserID: other.ID})
	if scope.CanAccess(node.ID) {
		t.Fatal("覆盖为空后用户授权应移除")
	}
	// 删节点级联清理角色授权残表。
	if err := svc.DeleteNode(ctx, node2.ID); err != nil {
		t.Fatalf("删节点失败: %v", err)
	}
	var count int64
	svc.store.DB.Model(&model.RoleNode{}).Where("node_id = ?", node2.ID).Count(&count)
	if count != 0 {
		t.Fatal("删节点后 role_nodes 残表应被清理")
	}
}

func TestTransferNodeOwner(t *testing.T) {
	svc, admin, _, viewerRole := newUserTestService(t)
	ctx := adminCtx(admin)
	other, err := svc.CreateUser(ctx, CreateUserInput{Email: "owner@example.com", Password: "password123", RoleID: viewerRole.ID})
	if err != nil {
		t.Fatalf("建用户失败: %v", err)
	}
	node := model.Node{Name: "owned-node", Mode: model.NodeModeLocal, CreatedBy: admin.ID, Status: model.StatusUnknown}
	if err := svc.store.DB.Create(&node).Error; err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	if err := svc.TransferNodeOwner(ctx, node.ID, other.ID); err != nil {
		t.Fatalf("转移 owner 失败: %v", err)
	}
	var refreshed model.Node
	svc.store.DB.First(&refreshed, node.ID)
	if refreshed.CreatedBy != other.ID {
		t.Fatalf("owner 应转移为用户 %d，实际 %d", other.ID, refreshed.CreatedBy)
	}
	// 转移给不存在用户被拒。
	if err := svc.TransferNodeOwner(ctx, node.ID, 9999); err != ErrUserNotFound {
		t.Fatalf("不存在用户应返回 ErrUserNotFound，实际 %v", err)
	}
}

func TestUserManagementWritesAuditWithActor(t *testing.T) {
	svc, admin, _, viewerRole := newUserTestService(t)
	ctx := adminCtx(admin)

	other, err := svc.CreateUser(ctx, CreateUserInput{Email: "audit@example.com", Password: "password123", RoleID: viewerRole.ID})
	if err != nil {
		t.Fatalf("建用户失败: %v", err)
	}
	if err := svc.ResetPassword(ctx, other.ID, ResetPasswordInput{Password: "newpassword1"}); err != nil {
		t.Fatalf("重置密码失败: %v", err)
	}
	if _, err := svc.UpdateRolePermissions(ctx, viewerRole.ID, UpdateRolePermissionsInput{Permissions: []string{string(auth.PermNodeView)}}); err != nil {
		t.Fatalf("改角色权限失败: %v", err)
	}

	var logs []model.AuditLog
	if err := svc.store.DB.Order("id asc").Find(&logs).Error; err != nil {
		t.Fatalf("查审计失败: %v", err)
	}
	if len(logs) < 3 {
		t.Fatalf("至少应有 3 条审计（建用户/重置密码/改角色），实际 %d", len(logs))
	}
	for _, l := range logs {
		if l.Actor != admin.Email {
			t.Fatalf("审计 Actor 应为操作人邮箱 %s，实际 %q", admin.Email, l.Actor)
		}
	}
	if logs[0].ResourceType != model.ResourceUser || logs[0].Action != "user.create" {
		t.Fatalf("首条审计类型不符: %+v", logs[0])
	}
	foundRoleAudit := false
	for _, l := range logs {
		if l.ResourceType == model.ResourceRole && l.Action == "role.update_permissions" {
			foundRoleAudit = true
		}
	}
	if !foundRoleAudit {
		t.Fatal("缺少角色权限变更审计")
	}
}
