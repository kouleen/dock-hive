package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/auth"
	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/service"
	"github.com/kouleen/dock-hive/internal/store"
)

type authTestEnv struct {
	router     http.Handler
	svc        *service.Service
	adminToken string
	viewerID   uint
}

func setupAuthTest(t *testing.T) *authTestEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "mw.db"))
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	svc := service.New(&config.Config{SessionTTL: time.Hour}, st, nil, event.New())

	hash, _ := auth.HashPassword("password123")
	var adminRole, viewerRole model.Role
	st.DB.Where("code = ?", model.RoleAdmin).First(&adminRole)
	st.DB.Where("code = ?", model.RoleViewer).First(&viewerRole)
	admin := model.User{Email: "admin@example.com", PasswordHash: hash, DisplayName: "admin", RoleID: adminRole.ID, Status: model.UserStatusEnabled}
	viewer := model.User{Email: "viewer@example.com", PasswordHash: hash, DisplayName: "viewer", RoleID: viewerRole.ID, Status: model.UserStatusEnabled}
	if err := st.DB.Create(&admin).Error; err != nil {
		t.Fatalf("创建 admin 失败: %v", err)
	}
	if err := st.DB.Create(&viewer).Error; err != nil {
		t.Fatalf("创建 viewer 失败: %v", err)
	}

	adminRes, err := svc.Login(t.Context(), service.LoginInput{Email: "admin@example.com", Password: "password123"})
	if err != nil {
		t.Fatalf("admin 登录失败: %v", err)
	}
	if _, err := svc.Login(t.Context(), service.LoginInput{Email: "viewer@example.com", Password: "password123"}); err != nil {
		t.Fatalf("viewer 登录失败: %v", err)
	}

	gin.SetMode(gin.TestMode)
	h := NewHandler(svc)
	router, err := h.NewRouter()
	if err != nil {
		t.Fatalf("构建路由失败: %v", err)
	}
	return &authTestEnv{router: router, svc: svc, adminToken: adminRes.Token, viewerID: viewer.ID}
}

func doRequest(t *testing.T, router http.Handler, method, path, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// TR-3.1 无 token 与伪造 token 访问受保护接口一律 401，公开 health 放行。
func TestRequireAuthRejectsAnonymous(t *testing.T) {
	env := setupAuthTest(t)

	if rec := doRequest(t, env.router, http.MethodGet, "/api/health", ""); rec.Code != http.StatusOK {
		t.Fatalf("health 应公开访问，实际 %d", rec.Code)
	}
	if rec := doRequest(t, env.router, http.MethodGet, "/api/nodes", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("无 token 应 401，实际 %d", rec.Code)
	}
	if rec := doRequest(t, env.router, http.MethodGet, "/api/nodes", "not-a-real-token"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("伪造 token 应 401，实际 %d", rec.Code)
	}
}

// TR-3.2 权限点守卫：viewer 有 node:view 可列节点，但无 node:manage 被 403。
func TestRequirePermissionEnforcesPoints(t *testing.T) {
	env := setupAuthTest(t)
	_, viewerToken := env.loginViewer(t)

	rec := doRequest(t, env.router, http.MethodGet, "/api/nodes", viewerToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer 有 node:view 应 200，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, env.router, http.MethodPost, "/api/nodes", viewerToken)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer 无 node:manage 应 403，实际 %d", rec.Code)
	}
}

// TR-3.3 EventSource 无法自定义请求头，必须支持 ?access_token= 通道，
// 且非法 query token 同样 401。
func TestAuthViaQueryTokenForSSE(t *testing.T) {
	env := setupAuthTest(t)
	_, viewerToken := env.loginViewer(t)

	req := httptest.NewRequest(http.MethodGet, "/api/events?access_token="+viewerToken, nil)
	rec := httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("query token 建立 SSE 应 200，实际 %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "event: ready") {
		t.Fatalf("SSE 首帧应为 ready，实际 %q", rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/events?access_token=forged", nil)
	rec = httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("非法 query token 应 401，实际 %d", rec.Code)
	}
}

// TR-3.4 节点隔离：admin 创建的节点对无授权 viewer 不可见，直接访问详情返回 403。
func TestNodeScopeForbiddenOutsideScope(t *testing.T) {
	env := setupAuthTest(t)

	node := model.Node{Name: "admin-node", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	// admin 创建，owner=admin；viewer 三层授权均为空。
	if err := env.svc.CreateNode(t.Context(), &node); err != nil {
		t.Fatalf("建节点失败: %v", err)
	}

	_, viewerToken := env.loginViewer(t)
	rec := doRequest(t, env.router, http.MethodGet, "/api/nodes/"+itoa(node.ID)+"/detail", viewerToken)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("范围外节点应 403，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// admin 同接口正常 200。
	rec = doRequest(t, env.router, http.MethodGet, "/api/nodes/"+itoa(node.ID)+"/detail", env.adminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin 应可访问，实际 %d", rec.Code)
	}
}

// loginViewer 通过登录接口换取 viewer token，同时校验响应体不含密码哈希。
func (e *authTestEnv) loginViewer(t *testing.T) (uint, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login",
		strings.NewReader(`{"email":"viewer@example.com","password":"password123"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer 登录应 200，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "password_hash") || strings.Contains(rec.Body.String(), "passwordHash") {
		t.Fatal("登录响应不得包含密码哈希字段")
	}
	var wrap struct {
		Data service.AuthResult `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &wrap); err != nil {
		t.Fatalf("解析登录响应失败: %v", err)
	}
	return e.viewerID, wrap.Data.Token
}

// itoa 节点 ID 转路径字符串。
func itoa(id uint) string {
	return strconv.FormatUint(uint64(id), 10)
}
