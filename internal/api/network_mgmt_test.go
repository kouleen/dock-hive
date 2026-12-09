package api

import (
	"net/http"
	"testing"

	"github.com/kouleen/dock-hive/internal/model"
)

// TestNetworkRoutesPermissionAndStaticSegments TR-8.2：
// 网络管理路由的静态段（inspect/connect/disconnect）与 nodes/:id 参数段共存不冲突；
// viewer 仅持 network:view，管理类动作在权限守卫处即被 403，不会进入节点加载与 daemon 调用。
func TestNetworkRoutesPermissionAndStaticSegments(t *testing.T) {
	env := setupAuthTest(t)

	node := model.Node{Name: "net-node", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := env.svc.CreateNode(t.Context(), &node); err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	_, viewerToken := env.loginViewer(t)
	nodePath := "/api/nodes/" + itoa(node.ID) + "/networks"

	// 管理类动作：viewer 无 network:manage，全部 403（守卫先于 loadNode 执行）。
	manageCases := []struct {
		method string
		path   string
	}{
		{http.MethodPost, nodePath},
		{http.MethodDelete, nodePath + "?name=app-net"},
		{http.MethodPost, nodePath + "/connect"},
		{http.MethodPost, nodePath + "/disconnect"},
	}
	for _, tc := range manageCases {
		rec := doRequest(t, env.router, tc.method, tc.path, viewerToken)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s viewer 应 403，实际 %d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 只读 inspect 静态段：viewer 持有 network:view 通过权限守卫，
	// 但节点不在其 scope 内，由 loadNode 统一拦截为 403——证明静态段路由正确命中而非 404/冲突。
	rec := doRequest(t, env.router, http.MethodGet, nodePath+"/inspect?name=bridge", viewerToken)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("scope 外节点 inspect 应 403，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// 不存在的节点 ID 走到 loadNode 的 not found 分支，返回 404，同样证明路由树无参数段冲突。
	rec = doRequest(t, env.router, http.MethodGet, "/api/nodes/999999/networks", env.adminToken)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("不存在节点应 404，实际 %d body=%s", rec.Code, rec.Body.String())
	}
}
