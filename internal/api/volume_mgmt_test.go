package api

import (
	"net/http"
	"testing"

	"github.com/kouleen/dock-hive/internal/model"
)

// TestVolumeRoutesPermissionAndStaticSegments TR-10.3 路由守卫：
// viewer 仅持 volume:view，管理类动作在权限守卫处即 403，不进入节点加载与 daemon 调用；
// 只读 inspect 静态段通过权限守卫后由 loadNode 统一做 scope 拦截，证明静态段与 :id 无路由冲突。
func TestVolumeRoutesPermissionAndStaticSegments(t *testing.T) {
	env := setupAuthTest(t)

	node := model.Node{Name: "vol-node", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := env.svc.CreateNode(t.Context(), &node); err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	_, viewerToken := env.loginViewer(t)
	volumePath := "/api/nodes/" + itoa(node.ID) + "/volumes"

	// 管理类动作：viewer 无 volume:manage，全部 403。
	manageCases := []struct {
		method string
		path   string
	}{
		{http.MethodPost, volumePath},
		{http.MethodDelete, volumePath + "?name=app-data"},
	}
	for _, tc := range manageCases {
		rec := doRequest(t, env.router, tc.method, tc.path, viewerToken)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s viewer 应 403，实际 %d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 只读 inspect 静态段：通过权限守卫，但节点不在 viewer scope 内，loadNode 拦截为 403。
	rec := doRequest(t, env.router, http.MethodGet, volumePath+"/inspect?name=app-data", viewerToken)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("scope 外节点 inspect 应 403，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// 列表同理：权限通过、scope 拦截 403（而非 404，证明路由命中）。
	rec = doRequest(t, env.router, http.MethodGet, volumePath, viewerToken)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("scope 外节点列表应 403，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// 不存在的节点由 loadNode 返回 404。
	rec = doRequest(t, env.router, http.MethodGet, "/api/nodes/999999/volumes", env.adminToken)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("不存在节点应 404，实际 %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestVolumeRemoveBadRequest 缺少 name 查询参数返回 400，在进入 service 前拦截。
func TestVolumeRemoveBadRequest(t *testing.T) {
	env := setupAuthTest(t)
	node := model.Node{Name: "vol-node2", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := env.svc.CreateNode(t.Context(), &node); err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	rec := doRequest(t, env.router, http.MethodDelete,
		"/api/nodes/"+itoa(node.ID)+"/volumes", env.adminToken)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("缺 name 应 400，实际 %d body=%s", rec.Code, rec.Body.String())
	}
}
