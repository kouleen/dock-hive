package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/model"
)

// fakeMetricsHistoryProvider 注入一条已知历史，验证 handler 原样透传统一响应包裹。
type fakeMetricsHistoryProvider struct{}

func (fakeMetricsHistoryProvider) MetricsHistory(uint) dockclient.MetricsHistory {
	return dockclient.MetricsHistory{
		NodeStats: []*dockclient.NodeStats{{CPUPercent: 33.5}},
		ContainerStats: map[string][]*dockclient.ContainerStats{
			"web": {{CPUPercent: 8.2, MemUsage: 2048}},
		},
	}
}

// TestMetricsHistoryRouteScope TR-2.2：历史接口的鉴权与节点隔离。
// 匿名 401；viewer 持 monitor:view 过权限守卫后被 loadNode 以 scope 外拦截 403；
// 不存在节点 404；admin scope 内 200 且返回节点/容器历史序列。
func TestMetricsHistoryRouteScope(t *testing.T) {
	env := setupAuthTest(t)

	node := model.Node{Name: "metrics-node", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := env.svc.CreateNode(t.Context(), &node); err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	path := "/api/nodes/" + itoa(node.ID) + "/metrics/history"

	// 匿名访问：鉴权中间件直接 401。
	if rec := doRequest(t, env.router, http.MethodGet, path, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("匿名访问应 401，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// viewer 经 backfill 持有 monitor:view，能通过权限守卫；
	// 节点不在其 scope 内，由 loadNode 返回「无权访问该节点」403（文案证明未被守卫拦下）。
	_, viewerToken := env.loginViewer(t)
	rec := doRequest(t, env.router, http.MethodGet, path, viewerToken)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "无权访问该节点") {
		t.Fatalf("scope 外节点应被 loadNode 拦截 403，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// 不存在的节点：admin 也只能拿到 404。
	rec = doRequest(t, env.router, http.MethodGet, "/api/nodes/999999/metrics/history", env.adminToken)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("不存在节点应 404，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// admin scope 内 200；未注入历史提供者时返回空序列（非 null）。
	rec = doRequest(t, env.router, http.MethodGet, path, env.adminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin 访问应 200，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	var empty struct {
		Code int                       `json:"code"`
		Data dockclient.MetricsHistory `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &empty); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if empty.Code != 0 || len(empty.Data.NodeStats) != 0 || len(empty.Data.ContainerStats) != 0 {
		t.Fatalf("无历史时应返回空序列，实际 %+v", empty.Data)
	}

	// 注入提供者后，handler 透传环形缓冲中的真实历史点。
	env.svc.SetHistoryProvider(fakeMetricsHistoryProvider{})
	rec = doRequest(t, env.router, http.MethodGet, path, env.adminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("注入提供者后应 200，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	var wrap struct {
		Data dockclient.MetricsHistory `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &wrap); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if len(wrap.Data.NodeStats) != 1 || wrap.Data.NodeStats[0].CPUPercent != 33.5 {
		t.Fatalf("节点历史透传错误: %+v", wrap.Data.NodeStats)
	}
	web := wrap.Data.ContainerStats["web"]
	if len(web) != 1 || web[0].MemUsage != 2048 || web[0].CPUPercent != 8.2 {
		t.Fatalf("容器历史透传错误: %+v", wrap.Data.ContainerStats)
	}
}
