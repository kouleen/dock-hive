package service

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/auth"
	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/store"
)

func newScopeTestService(t *testing.T) *Service {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "scope.db"))
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return New(&config.Config{SessionTTL: time.Hour}, st, nil, nil)
}

func mustRole(t *testing.T, s *Service, code string) model.Role {
	t.Helper()
	var role model.Role
	if err := s.store.DB.Where("code = ?", code).First(&role).Error; err != nil {
		t.Fatalf("角色 %s 不存在: %v", code, err)
	}
	return role
}

func createUserWithRole(t *testing.T, s *Service, email string, role model.Role) model.User {
	t.Helper()
	hash, _ := auth.HashPassword("password123")
	u := model.User{Email: email, PasswordHash: hash, DisplayName: email, RoleID: role.ID, Status: model.UserStatusEnabled}
	if err := s.store.DB.Create(&u).Error; err != nil {
		t.Fatalf("创建用户失败: %v", err)
	}
	return u
}

func createNode(t *testing.T, s *Service, name string, owner uint) model.Node {
	t.Helper()
	n := model.Node{Name: name, Mode: model.NodeModeLocal, CreatedBy: owner, Status: model.StatusUnknown}
	if err := s.store.DB.Create(&n).Error; err != nil {
		t.Fatalf("创建节点失败: %v", err)
	}
	return n
}

func TestResolveNodeScopeAdminBypass(t *testing.T) {
	s := newScopeTestService(t)
	adminRole := mustRole(t, s, model.RoleAdmin)
	admin := createUserWithRole(t, s, "admin@example.com", adminRole)
	createNode(t, s, "orphan", 0) // 无主节点

	scope, err := s.ResolveNodeScope(Session{UserID: admin.ID})
	if err != nil {
		t.Fatalf("解析 admin scope 失败: %v", err)
	}
	if !scope.All {
		t.Fatal("admin scope 应为全量")
	}
	if !scope.CanAccess(9999) {
		t.Fatal("admin 应可访问任意节点（含不存在的 ID 判定）")
	}
}

func TestResolveNodeScopeThreeLayerUnion(t *testing.T) {
	s := newScopeTestService(t)
	opRole := mustRole(t, s, model.RoleOperator)
	userA := createUserWithRole(t, s, "a@example.com", opRole)
	userB := createUserWithRole(t, s, "b@example.com", opRole)

	n1 := createNode(t, s, "owned", userA.ID)   // owner 层
	n2 := createNode(t, s, "role-granted", 0)   // 角色授权层
	n3 := createNode(t, s, "user-granted", 0)   // 用户追加授权层
	n4 := createNode(t, s, "foreign", userB.ID) // 别人的节点
	n5 := createNode(t, s, "orphan-node", 0)    // 无主节点

	if err := s.store.DB.Create(&model.RoleNode{RoleID: opRole.ID, NodeID: n2.ID}).Error; err != nil {
		t.Fatalf("写角色授权失败: %v", err)
	}
	if err := s.store.DB.Create(&model.UserNode{UserID: userA.ID, NodeID: n3.ID}).Error; err != nil {
		t.Fatalf("写用户授权失败: %v", err)
	}

	scope, err := s.ResolveNodeScope(Session{UserID: userA.ID})
	if err != nil {
		t.Fatalf("解析 scope 失败: %v", err)
	}
	if scope.All {
		t.Fatal("普通用户不应是全量范围")
	}
	for _, want := range []uint{n1.ID, n2.ID, n3.ID} {
		if !scope.CanAccess(want) {
			t.Fatalf("用户 A 应可访问节点 %d", want)
		}
	}
	for _, denied := range []uint{n4.ID, n5.ID} {
		if scope.CanAccess(denied) {
			t.Fatalf("用户 A 不应访问节点 %d", denied)
		}
	}

	// 用户 B 同为 operator：继承角色授权 n2，加上自有 n4；无主节点 n5 不可见。
	scopeB, err := s.ResolveNodeScope(Session{UserID: userB.ID})
	if err != nil {
		t.Fatalf("解析 B scope 失败: %v", err)
	}
	for _, want := range []uint{n2.ID, n4.ID} {
		if !scopeB.CanAccess(want) {
			t.Fatalf("用户 B 应可见节点 %d（角色授权/自有）", want)
		}
	}
	if scopeB.CanAccess(n5.ID) {
		t.Fatal("无主节点对普通用户不可见，仅 admin 可见")
	}
	if scopeB.All || len(scopeB.IDs) != 2 {
		t.Fatalf("用户 B 的范围应恰为 2 个节点，实际 %+v", scopeB.IDs)
	}
}

func TestResolveNodeScopeReflectsGrantChangesImmediately(t *testing.T) {
	s := newScopeTestService(t)
	opRole := mustRole(t, s, model.RoleOperator)
	user := createUserWithRole(t, s, "live@example.com", opRole)
	node := createNode(t, s, "later", 0)

	scope, _ := s.ResolveNodeScope(Session{UserID: user.ID})
	if scope.CanAccess(node.ID) {
		t.Fatal("授权前不应可见")
	}
	if err := s.store.DB.Create(&model.UserNode{UserID: user.ID, NodeID: node.ID}).Error; err != nil {
		t.Fatalf("写入授权失败: %v", err)
	}
	scope, _ = s.ResolveNodeScope(Session{UserID: user.ID})
	if !scope.CanAccess(node.ID) {
		t.Fatal("授权后下一次解析应立即可见")
	}
}
