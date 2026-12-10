package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/kouleen/dock-hive/internal/model"
)

// TestComposeRoutesPermissionAndScope 验证 compose 路由的权限守卫与节点 scope 隔离：
//   - 只读端点挂 compose:view，viewer 过守卫后仍被 loadNode 以 scope 外拦截 403；
//   - 编排/项目动作挂 compose:manage，viewer 在守卫处即 403；
//   - capabilities 对 local 节点不触达 nil manager，admin 可拿到 orchestration=false；
//   - 匿名 401、不存在节点 404。
func TestComposeRoutesPermissionAndScope(t *testing.T) {
	env := setupAuthTest(t)

	node := model.Node{Name: "compose-node", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := env.svc.CreateNode(t.Context(), &node); err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	_, viewerToken := env.loginViewer(t)
	base := "/api/nodes/" + itoa(node.ID) + "/compose"

	// 匿名访问受保护 compose 端点 → 401。
	if rec := doRequest(t, env.router, http.MethodGet, base+"/projects", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("匿名应 401，实际 %d", rec.Code)
	}

	// viewer 持 compose:view 通过守卫，但节点不在其 scope，loadNode 统一 403。
	readCases := []string{
		base + "/capabilities",
		base + "/projects",
		base + "/services?project=p",
		base + "/logs?project=p",
		base + "/dir?path=/opt",
	}
	for _, path := range readCases {
		if rec := doRequest(t, env.router, http.MethodGet, path, viewerToken); rec.Code != http.StatusForbidden {
			t.Fatalf("viewer  scope 外访问 %s 应 403，实际 %d body=%s", path, rec.Code, rec.Body.String())
		}
	}

	// viewer 无 compose:manage，编排动作在守卫处即被 403，不会进入 loadNode/SSH 调用。
	manageCases := []struct {
		method string
		path   string
	}{
		{http.MethodPost, base + "/action"},
		{http.MethodPost, base + "/project/action"},
	}
	for _, tc := range manageCases {
		if rec := doJSON(t, env.router, tc.method, tc.path, viewerToken, `{"action":"up"}`); rec.Code != http.StatusForbidden {
			t.Fatalf("viewer 调 %s 应 403，实际 %d body=%s", tc.path, rec.Code, rec.Body.String())
		}
	}

	// admin 对 local 节点查能力：非 SSH 节点编排能力关闭，且该路径不触达 nil docker manager。
	rec := doRequest(t, env.router, http.MethodGet, base+"/capabilities", env.adminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin 查 capabilities 应 200，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"orchestration":false`) || !strings.Contains(body, `"mode":"local"`) {
		t.Fatalf("local 节点能力应 orchestration=false/mode=local，body=%s", body)
	}

	// 不存在的节点由 loadNode 返回 404，证明 compose 参数段路由无冲突。
	rec = doRequest(t, env.router, http.MethodGet, "/api/nodes/999999/compose/projects", env.adminToken)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("不存在节点应 404，实际 %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestComposeActionRejectsBadBody 管理动作请求体非法时返回 400 而非 500，
// 且因节点为 local 模式，即便 body 合法也会被 service 以「非 SSH 不支持编排」拒绝（502）。
func TestComposeActionRejectsBadBody(t *testing.T) {
	env := setupAuthTest(t)
	node := model.Node{Name: "compose-local", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := env.svc.CreateNode(t.Context(), &node); err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	path := "/api/nodes/" + itoa(node.ID) + "/compose/action"

	// 非法 JSON → 400。
	if rec := doJSON(t, env.router, http.MethodPost, path, env.adminToken, "{bad-json"); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法请求体应 400，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// 合法 body 但 local 节点无 SSH 通道 → service 返回错误，handler 包装为 502。
	good := `{"action":"up","files":["/opt/app/compose.yml"]}`
	if rec := doJSON(t, env.router, http.MethodPost, path, env.adminToken, good); rec.Code != http.StatusBadGateway {
		t.Fatalf("local 节点执行 CLI 编排应 502，实际 %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestComposeFileRoutesPermissionAndChannel 面板内 YAML 编辑的读写端点：
// 读挂 compose:view、写挂 compose:manage；非 SSH 节点在 service 层被拒（502），不触达 nil manager。
func TestComposeFileRoutesPermissionAndChannel(t *testing.T) {
	env := setupAuthTest(t)
	node := model.Node{Name: "compose-file-node", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := env.svc.CreateNode(t.Context(), &node); err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	_, viewerToken := env.loginViewer(t)
	filePath := "/api/nodes/" + itoa(node.ID) + "/compose/file"

	// 匿名 → 401。
	if rec := doRequest(t, env.router, http.MethodGet, filePath+"?path=/a.yml", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("匿名读文件应 401，实际 %d", rec.Code)
	}

	// viewer 持 compose:view 过守卫，但节点不在 scope → 403。
	if rec := doRequest(t, env.router, http.MethodGet, filePath+"?path=/a.yml", viewerToken); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer scope 外读文件应 403，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// viewer 无 compose:manage，写在守卫处即 403。
	if rec := doJSON(t, env.router, http.MethodPost, filePath, viewerToken, `{"path":"/a.yml","content":"x:1"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer 写文件应 403，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// admin 写：非法 JSON → 400。
	if rec := doJSON(t, env.router, http.MethodPost, filePath, env.adminToken, "{bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法请求体应 400，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// admin 读写 local 节点：非 SSH 通道，service 拒绝 → 502（证明路由命中且未 panic）。
	if rec := doRequest(t, env.router, http.MethodGet, filePath+"?path=/a.yml", env.adminToken); rec.Code != http.StatusBadGateway {
		t.Fatalf("local 节点读文件应 502，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, env.router, http.MethodPost, filePath, env.adminToken, `{"path":"/a.yml","content":"x:1"}`); rec.Code != http.StatusBadGateway {
		t.Fatalf("local 节点写文件应 502，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// 不存在节点 → 404，证明 file 静态段与参数段路由无冲突。
	if rec := doRequest(t, env.router, http.MethodGet, "/api/nodes/999999/compose/file?path=/a.yml", env.adminToken); rec.Code != http.StatusNotFound {
		t.Fatalf("不存在节点应 404，实际 %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestComposeDirRouteChannel 新建向导的目录列举端点：匿名 401；
// local 节点无 SSH 通道被 service 拒绝 → 502；不存在节点 → 404；非法（相对）路径 → 502。
func TestComposeDirRouteChannel(t *testing.T) {
	env := setupAuthTest(t)
	node := model.Node{Name: "compose-dir-node", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := env.svc.CreateNode(t.Context(), &node); err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	dirPath := "/api/nodes/" + itoa(node.ID) + "/compose/dir"

	// 匿名 → 401。
	if rec := doRequest(t, env.router, http.MethodGet, dirPath+"?path=/opt", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("匿名列举目录应 401，实际 %d", rec.Code)
	}

	// admin 对 local 节点列举：非 SSH 通道，service 拒绝 → 502（证明路由命中且未 panic）。
	if rec := doRequest(t, env.router, http.MethodGet, dirPath+"?path=/opt", env.adminToken); rec.Code != http.StatusBadGateway {
		t.Fatalf("local 节点列举目录应 502，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// 相对路径同样在 service 校验处失败 → 502。
	if rec := doRequest(t, env.router, http.MethodGet, dirPath+"?path=opt/app", env.adminToken); rec.Code != http.StatusBadGateway {
		t.Fatalf("相对路径应 502，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// 不存在节点 → 404。
	if rec := doRequest(t, env.router, http.MethodGet, "/api/nodes/999999/compose/dir?path=/opt", env.adminToken); rec.Code != http.StatusNotFound {
		t.Fatalf("不存在节点应 404，实际 %d body=%s", rec.Code, rec.Body.String())
	}
}
