package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TR-4.1 非 user:manage 权限调用用户管理接口返回 403；admin 正常 200。
func TestUserManagementRequiresPermission(t *testing.T) {
	env := setupAuthTest(t)
	_, viewerToken := env.loginViewer(t)

	if rec := doRequest(t, env.router, http.MethodGet, "/api/users", viewerToken); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer 访问用户列表应 403，实际 %d", rec.Code)
	}
	rec := doRequest(t, env.router, http.MethodGet, "/api/users", env.adminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin 访问用户列表应 200，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, env.router, http.MethodGet, "/api/roles", viewerToken); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer 访问角色列表应 403，实际 %d", rec.Code)
	}
}

// TR-4.2 管理员自停用被拒，接口返回 400 且文案明确。
func TestSelfDisableRejectedAtAPI(t *testing.T) {
	env := setupAuthTest(t)

	// 先取 admin 自己的 ID。
	rec := doRequest(t, env.router, http.MethodGet, "/api/auth/me", env.adminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("me 应 200，实际 %d", rec.Code)
	}
	adminID := extractMeUserID(t, rec.Body.String())

	body := `{"display_name":"admin","role_id":1,"status":"disabled"}`
	req := httptest.NewRequest(http.MethodPut, "/api/users/"+itoa(adminID), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+env.adminToken)
	w := httptest.NewRecorder()
	env.router.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("自停用应 400，实际 %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "不能对自己") {
		t.Fatalf("应返回自操作拒绝文案，实际 %s", w.Body.String())
	}
}

// TR-4.4 授权端到端：admin 给 viewer 追加节点授权后，viewer 下次请求即可见该节点。
func TestUserNodeGrantEndToEnd(t *testing.T) {
	env := setupAuthTest(t)
	_, viewerToken := env.loginViewer(t)

	// admin 建节点。
	node := createNodeViaAPI(t, env)

	// 授权前 viewer 列表为空。
	rec := doRequest(t, env.router, http.MethodGet, "/api/nodes", viewerToken)
	if !strings.Contains(rec.Body.String(), `"data":[]`) {
		t.Fatalf("授权前 viewer 节点列表应为空，实际 %s", rec.Body.String())
	}

	// 写用户追加授权。
	grant := `{"node_ids":[` + itoa(node) + `]}`
	req := httptest.NewRequest(http.MethodPut, "/api/users/"+itoa(env.viewerID)+"/nodes", strings.NewReader(grant))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+env.adminToken)
	w := httptest.NewRecorder()
	env.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("写入授权应 200，实际 %d body=%s", w.Code, w.Body.String())
	}

	// 授权后 viewer 列表包含该节点，且可访问详情。
	rec = doRequest(t, env.router, http.MethodGet, "/api/nodes", viewerToken)
	if !strings.Contains(rec.Body.String(), "admin-node") {
		t.Fatalf("授权后 viewer 应看到节点，实际 %s", rec.Body.String())
	}
	rec = doRequest(t, env.router, http.MethodGet, "/api/nodes/"+itoa(node)+"/detail", viewerToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("授权后详情应 200，实际 %d", rec.Code)
	}

	// 不存在节点的授权应被拒。
	bad := `{"node_ids":[9999]}`
	req = httptest.NewRequest(http.MethodPut, "/api/users/"+itoa(env.viewerID)+"/nodes", strings.NewReader(bad))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+env.adminToken)
	w = httptest.NewRecorder()
	env.router.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("含不存在节点应 404，实际 %d body=%s", w.Code, w.Body.String())
	}
}

func extractMeUserID(t *testing.T, body string) uint {
	t.Helper()
	marker := `"id":`
	idx := strings.Index(body, marker)
	if idx < 0 {
		t.Fatalf("me 响应缺少 id: %s", body)
	}
	rest := body[idx+len(marker):]
	end := strings.IndexAny(rest, ",}")
	if end < 0 {
		t.Fatalf("me 响应 id 解析失败: %s", body)
	}
	id, err := parseUintSimple(rest[:end])
	if err != nil {
		t.Fatalf("me 响应 id 非数字: %v", err)
	}
	return id
}

func parseUintSimple(s string) (uint, error) {
	var n uint
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return 0, errInvalidID
		}
		n = n*10 + uint(ch-'0')
	}
	return n, nil
}

func createNodeViaAPI(t *testing.T, env *authTestEnv) uint {
	t.Helper()
	body := `{"name":"admin-node","mode":"local"}`
	req := httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+env.adminToken)
	w := httptest.NewRecorder()
	env.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("建节点应 200，实际 %d body=%s", w.Code, w.Body.String())
	}
	marker := `"id":`
	idx := strings.Index(w.Body.String(), marker)
	if idx < 0 {
		t.Fatalf("建节点响应缺少 id: %s", w.Body.String())
	}
	rest := w.Body.String()[idx+len(marker):]
	end := strings.IndexAny(rest, ",}")
	id, err := parseUintSimple(rest[:end])
	if err != nil {
		t.Fatalf("节点 id 解析失败: %v", err)
	}
	return id
}
