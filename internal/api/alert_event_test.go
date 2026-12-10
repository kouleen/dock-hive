package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/kouleen/dock-hive/internal/model"
)

// TestAlertEventsRoute TR-5.2：匿名 401；viewer 持 monitor:view 可访问但空 scope 空页；
// admin 可见落库事件；status 过滤透传。
func TestAlertEventsRoute(t *testing.T) {
	env := setupAuthTest(t)
	_, viewerToken := env.loginViewer(t)

	event := model.AlertEvent{
		RuleID: 1, RuleName: "cpu", NodeID: 1, Metric: model.MetricNodeCPU,
		Severity: model.SeverityCritical, Status: model.AlertStatusFiring,
		Message: "cpu 越限",
	}
	if err := env.svc.Store().DB.Create(&event).Error; err != nil {
		t.Fatal(err)
	}

	// 匿名 401。
	if rec := doRequest(t, env.router, http.MethodGet, "/api/alerts", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("匿名应 401，实际 %d", rec.Code)
	}

	// viewer 无节点授权：通过权限守卫但 service 强制空页。
	rec := doRequest(t, env.router, http.MethodGet, "/api/alerts", viewerToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer 应 200，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"total":0`) || !strings.Contains(body, `"items":[]`) {
		t.Fatalf("空 scope 应返回空页，实际 %s", body)
	}

	// admin 可见事件，通道字段为数组形态。
	rec = doRequest(t, env.router, http.MethodGet, "/api/alerts", env.adminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin 应 200，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	body = rec.Body.String()
	if !strings.Contains(body, `"total":1`) || !strings.Contains(body, `"rule_name":"cpu"`) {
		t.Fatalf("admin 应查到 1 条事件，实际 %s", body)
	}
	if !strings.Contains(body, `"channels_sent":[]`) {
		t.Fatalf("通道结果应以下发空数组兜底，实际 %s", body)
	}

	// status 过滤透传：只查 resolved 时为空。
	rec = doRequest(t, env.router, http.MethodGet, "/api/alerts?status=resolved", env.adminToken)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"total":0`) {
		t.Fatalf("resolved 过滤应空页，实际 %d %s", rec.Code, rec.Body.String())
	}
}
