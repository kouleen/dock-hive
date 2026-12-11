package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/kouleen/dock-hive/internal/model"
)

// TestUpdateImageRoutePermission 镜像更新端点挂 image:manage：
// 匿名 401、viewer 守卫 403、空引用/坏 body 400、不存在节点 404。
func TestUpdateImageRoutePermission(t *testing.T) {
	env := setupAuthTest(t)
	node := model.Node{Name: "image-update-node", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := env.svc.CreateNode(t.Context(), &node); err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	_, viewerToken := env.loginViewer(t)
	path := "/api/nodes/" + itoa(node.ID) + "/images/update"

	// 匿名 → 401。
	if rec := doJSON(t, env.router, http.MethodPost, path, "", `{"reference":"nginx:latest"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("匿名更新镜像应 401，实际 %d", rec.Code)
	}

	// viewer 无 image:manage → 守卫处 403。
	if rec := doJSON(t, env.router, http.MethodPost, path, viewerToken, `{"reference":"nginx:latest"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer 更新镜像应 403，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// 空引用 → 400（SSE 头尚未写出，走统一错误响应）。
	if rec := doJSON(t, env.router, http.MethodPost, path, env.adminToken, `{"reference":""}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("空引用应 400，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// 非法 JSON → 400。
	if rec := doJSON(t, env.router, http.MethodPost, path, env.adminToken, "{bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法请求体应 400，实际 %d body=%s", rec.Code, rec.Body.String())
	}

	// 不存在节点 → 404。
	if rec := doJSON(t, env.router, http.MethodPost, "/api/nodes/999999/images/update", env.adminToken, `{"reference":"nginx:latest"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("不存在节点应 404，实际 %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestPullImageOptionalCredentials 拉取端点的可选仓库凭据字段必须被正确解析：
// 匿名 401、viewer 403、空引用（即便带凭据）400、坏 JSON 400、不存在节点 404。
func TestPullImageOptionalCredentials(t *testing.T) {
	env := setupAuthTest(t)
	node := model.Node{Name: "image-pull-node", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := env.svc.CreateNode(t.Context(), &node); err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	_, viewerToken := env.loginViewer(t)
	path := "/api/nodes/" + itoa(node.ID) + "/images/pull"

	// 匿名 → 401。
	if rec := doJSON(t, env.router, http.MethodPost, path, "",
		`{"reference":"nginx:latest","username":"u","password":"p"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("匿名拉取应 401，实际 %d", rec.Code)
	}
	// viewer 无 image:manage → 403。
	if rec := doJSON(t, env.router, http.MethodPost, path, viewerToken,
		`{"reference":"nginx:latest","username":"u","password":"p"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer 拉取应 403，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	// 携带凭据但引用为空 → 仍 400，凭据字段不影响 reference 非空校验。
	if rec := doJSON(t, env.router, http.MethodPost, path, env.adminToken,
		`{"reference":"","username":"u","password":"p"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("空引用应 400，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	// 非法 JSON → 400。
	if rec := doJSON(t, env.router, http.MethodPost, path, env.adminToken, "{bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法请求体应 400，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	// 不存在节点 → 404。
	if rec := doJSON(t, env.router, http.MethodPost, "/api/nodes/999999/images/pull", env.adminToken,
		`{"reference":"nginx:latest"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("不存在节点应 404，实际 %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestUpdateImageWithCredentialsSSEError 更新请求携带仓库凭据时，引用校验仍在 service 层先行失败，
// 错误以 event:error 帧返回，证明凭据字段被正常解析且不改变原有校验链路。
func TestUpdateImageWithCredentialsSSEError(t *testing.T) {
	env := setupAuthTest(t)
	node := model.Node{Name: "image-update-cred-node", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := env.svc.CreateNode(t.Context(), &node); err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	path := "/api/nodes/" + itoa(node.ID) + "/images/update"
	body := `{"reference":"<none>:<none>","username":"kouleen","password":"token"}`
	rec := doJSON(t, env.router, http.MethodPost, path, env.adminToken, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("校验错误应走 SSE 帧（HTTP 200），实际 %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "event: error") {
		t.Fatalf("应返回 event:error 帧，body=%s", rec.Body.String())
	}
}

// TestUpdateImageInvalidReferenceSSEError 悬空/digest 引用在 service 层校验失败，
// 此时 SSE 头已写出，错误必须以 event:error 帧返回（HTTP 200），且不能触达 nil manager。
func TestUpdateImageInvalidReferenceSSEError(t *testing.T) {
	env := setupAuthTest(t)
	node := model.Node{Name: "image-update-invalid-node", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := env.svc.CreateNode(t.Context(), &node); err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	path := "/api/nodes/" + itoa(node.ID) + "/images/update"

	for _, ref := range []string{"<none>:<none>", "nginx@sha256:abcdef"} {
		rec := doJSON(t, env.router, http.MethodPost, path, env.adminToken, `{"reference":"`+ref+`"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("引用 %s 的校验错误应走 SSE 帧（HTTP 200），实际 %d", ref, rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "event: error") {
			t.Fatalf("引用 %s 应返回 event:error 帧，实际 body=%s", ref, body)
		}
		if strings.Contains(body, "event: done") {
			t.Fatalf("引用 %s 校验失败不应出现 done 帧", ref)
		}
	}
}
