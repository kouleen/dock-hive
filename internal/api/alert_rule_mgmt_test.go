package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// doJSON 构造带 JSON body 的请求，复用测试路由。
func doJSON(t *testing.T, router http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// TestAlertRuleRoutesPermission TR-3.2：viewer 无 monitor:manage 写操作一律 403，
// 持 monitor:view 可列表；非法入参 400；不存在规则 404。
func TestAlertRuleRoutesPermission(t *testing.T) {
	env := setupAuthTest(t)
	_, viewerToken := env.loginViewer(t)

	// viewer 写操作在权限守卫处即 403，进不到 service。
	if rec := doJSON(t, env.router, http.MethodPost, "/api/alerts/rules", viewerToken, "{}"); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer 创建规则应 403，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, env.router, http.MethodDelete, "/api/alerts/rules/1", viewerToken, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer 删除规则应 403，实际 %d", rec.Code)
	}

	// viewer 持 monitor:view（backfill 补齐）可拉取规则列表。
	if rec := doRequest(t, env.router, http.MethodGet, "/api/alerts/rules", viewerToken); rec.Code != http.StatusOK {
		t.Fatalf("viewer 列表应 200，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// 匿名 401。
	if rec := doRequest(t, env.router, http.MethodGet, "/api/alerts/rules", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("匿名应 401，实际 %d", rec.Code)
	}

	// admin 非法入参（阈值规则缺比较符）→ 400 且不写库。
	bad := `{"name":"坏规则","target_type":"node","metric":"node.cpu","threshold":80,
		"duration_seconds":60,"severity":"warning","channels":["in_panel"],"cooldown_seconds":60}`
	if rec := doJSON(t, env.router, http.MethodPost, "/api/alerts/rules", env.adminToken, bad); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法入参应 400，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// admin 合法全局规则 → 200，通道以数组而非 JSON 文本下发，规则级 webhook_url 原样回显。
	good := `{"name":"CPU 高水位","enabled":true,"target_type":"node","metric":"node.cpu","node_id":0,
		"operator":">=","threshold":80,"duration_seconds":60,"severity":"warning",
		"channels":["in_panel","email","webhook"],"webhook_url":"https://hooks.example.com/api",
		"cooldown_seconds":300}`
	rec := doJSON(t, env.router, http.MethodPost, "/api/alerts/rules", env.adminToken, good)
	if rec.Code != http.StatusOK {
		t.Fatalf("合法规则应 200，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"channels":["in_panel","email","webhook"]`) {
		t.Fatalf("通道应解码为数组下发，实际 %s", body)
	}
	if !strings.Contains(body, `"webhook_url":"https://hooks.example.com/api"`) {
		t.Fatalf("规则级 webhook_url 应回显，实际 %s", body)
	}
	if strings.Contains(body, `"[`) {
		t.Fatalf("不得下发 JSON 文本形式的通道字段，实际 %s", body)
	}

	// 勾选 webhook 但地址非法 → 400。
	badURL := `{"name":"坏钩子","enabled":true,"target_type":"node","metric":"node.cpu","node_id":0,
		"operator":">=","threshold":80,"duration_seconds":60,"severity":"warning",
		"channels":["webhook"],"webhook_url":"ftp://hooks.example.com","cooldown_seconds":300}`
	if rec := doJSON(t, env.router, http.MethodPost, "/api/alerts/rules", env.adminToken, badURL); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 webhook 地址应 400，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// 不存在的规则 → 404。
	if rec := doJSON(t, env.router, http.MethodPost, "/api/alerts/rules/999999/toggle", env.adminToken, `{"enabled":false}`); rec.Code != http.StatusNotFound {
		t.Fatalf("不存在规则启停应 404，实际 %d body=%s", rec.Code, rec.Body.String())
	}
}
