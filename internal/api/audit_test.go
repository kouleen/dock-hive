package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TR-5.3 / TR-5.4 审计的 actor 过滤与非 admin 节点范围强制过滤。
func TestAuditActorFilterAndScopeIsolation(t *testing.T) {
	env := setupAuthTest(t)
	_, viewerToken := env.loginViewer(t)

	// admin 建节点（产生 node_id=新节点、actor=admin 邮箱的审计）。
	nodeID := createNodeViaAPI(t, env)
	// admin 再建一个用户（产生 node_id=0 的 user.create 管理类审计）。
	createUserViaAPI(t, env, "second@example.com")

	// admin 可见全部审计，且 actor 过滤生效。
	rec := doRequest(t, env.router, http.MethodGet, "/api/audit?actor=admin@example.com", env.adminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin 查审计应 200，实际 %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"total":2`) {
		t.Fatalf("actor 过滤应命中 2 条 admin 审计，实际 %s", rec.Body.String())
	}
	rec = doRequest(t, env.router, http.MethodGet, "/api/audit?actor=nobody@example.com", env.adminToken)
	if !strings.Contains(rec.Body.String(), `"total":0`) {
		t.Fatalf("不存在的 actor 应返回 0 条，实际 %s", rec.Body.String())
	}

	// viewer 无任何节点授权：审计为空页，且看不到 node_id=0 的管理类审计。
	rec = doRequest(t, env.router, http.MethodGet, "/api/audit", viewerToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer 查审计应 200，实际 %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"total":0`) {
		t.Fatalf("空 scope 用户审计应返回空页，实际 %s", rec.Body.String())
	}

	// 授权节点后：viewer 只见该节点审计，管理类审计仍不可见。
	grant := `{"node_ids":[` + itoa(nodeID) + `]}`
	req := httptest.NewRequest(http.MethodPut, "/api/users/"+itoa(env.viewerID)+"/nodes", strings.NewReader(grant))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+env.adminToken)
	w := httptest.NewRecorder()
	env.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("授权失败: %d %s", w.Code, w.Body.String())
	}

	rec = doRequest(t, env.router, http.MethodGet, "/api/audit", viewerToken)
	if !strings.Contains(rec.Body.String(), `"total":1`) {
		t.Fatalf("viewer 应只见 1 条节点审计，实际 %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "user.create") {
		t.Fatal("node_id=0 的用户管理审计对普通用户不可见")
	}
}

func createUserViaAPI(t *testing.T, env *authTestEnv, email string) {
	t.Helper()
	body := `{"email":"` + email + `","password":"password123","role_id":3}`
	req := httptest.NewRequest(http.MethodPost, "/api/users", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+env.adminToken)
	w := httptest.NewRecorder()
	env.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("建用户应 200，实际 %d body=%s", w.Code, w.Body.String())
	}
}
