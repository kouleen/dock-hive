package api

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/model"
)

// doMultipart 构造 multipart/form-data 请求：fields 为普通字段，files 为 files 字段下的文件（键=相对路径）。
func doMultipart(t *testing.T, router http.Handler, method, path, token string,
	fields map[string]string, files map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("写表单字段失败: %v", err)
		}
	}
	for name, content := range files {
		w, err := mw.CreateFormFile("files", name)
		if err != nil {
			t.Fatalf("创建表单文件失败: %v", err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("写表单文件内容失败: %v", err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("关闭 multipart writer 失败: %v", err)
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// TestBuildRoutePermission 构建/推送/删除挂 image:manage：匿名 401、viewer 403；
// 构建历史是只读能力，viewer 凭 image:view 可访问。
func TestBuildRoutePermission(t *testing.T) {
	env := setupAuthTest(t)
	node := model.Node{Name: "build-perm-node", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := env.svc.CreateNode(t.Context(), &node); err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	_, viewerToken := env.loginViewer(t)
	buildPath := "/api/nodes/" + itoa(node.ID) + "/images/build"
	pushPath := "/api/nodes/" + itoa(node.ID) + "/images/push"

	// 匿名 → 401。
	if rec := doJSON(t, env.router, http.MethodPost, buildPath, "", `{"tags":["app:v1"]}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("匿名构建应 401，实际 %d", rec.Code)
	}
	// viewer 无 image:manage → 403（守卫在 SSE 头写出前拦截）。
	if rec := doJSON(t, env.router, http.MethodPost, buildPath, viewerToken, `{"tags":["app:v1"]}`); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer 构建应 403，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, env.router, http.MethodPost, pushPath, viewerToken, `{"reference":"app:v1"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer 推送应 403，实际 %d", rec.Code)
	}
	if rec := doRequest(t, env.router, http.MethodDelete, "/api/builds/1", viewerToken); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer 删除构建记录应 403，实际 %d", rec.Code)
	}
	// viewer 有 image:view → 历史列表放行。
	if rec := doRequest(t, env.router, http.MethodGet, "/api/builds", viewerToken); rec.Code != http.StatusOK {
		t.Fatalf("viewer 查看构建历史应 200，实际 %d body=%s", rec.Code, rec.Body.String())
	}
}

// TestBuildBadRequests SSE 头写出前的参数错误必须走统一 400，而非 SSE 错误帧。
func TestBuildBadRequests(t *testing.T) {
	env := setupAuthTest(t)
	node := model.Node{Name: "build-bad-node", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := env.svc.CreateNode(t.Context(), &node); err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	buildPath := "/api/nodes/" + itoa(node.ID) + "/images/build"
	pushPath := "/api/nodes/" + itoa(node.ID) + "/images/push"

	// 非法 JSON → 400。
	if rec := doJSON(t, env.router, http.MethodPost, buildPath, env.adminToken, "{bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 JSON 应 400，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	// 不支持的 Content-Type → 400。
	req := httptest.NewRequest(http.MethodPost, buildPath, strings.NewReader("plain"))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Authorization", "Bearer "+env.adminToken)
	rec := httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("text/plain 请求应 400，实际 %d", rec.Code)
	}
	// 推送空引用 → 400。
	if rec := doJSON(t, env.router, http.MethodPost, pushPath, env.adminToken, `{"reference":""}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("空推送引用应 400，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	// multipart 中 build_args 坏 JSON → 400。
	bad := doMultipart(t, env.router, http.MethodPost, buildPath, env.adminToken,
		map[string]string{"build_args": "{bad", "tags": `["app:v1"]`},
		map[string]string{"Dockerfile": "FROM scratch"})
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("坏 build_args 应 400，实际 %d body=%s", bad.Code, bad.Body.String())
	}
}

// TestBuildValidationSSEError 空标签/空上下文在 service 层校验失败，
// SSE 头已写出，错误以 event:error 帧返回（HTTP 200），且不触达 nil docker manager。
func TestBuildValidationSSEError(t *testing.T) {
	env := setupAuthTest(t)
	node := model.Node{Name: "build-sse-node", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := env.svc.CreateNode(t.Context(), &node); err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	buildPath := "/api/nodes/" + itoa(node.ID) + "/images/build"

	// JSON 模式空标签。
	rec := doJSON(t, env.router, http.MethodPost, buildPath, env.adminToken, `{"context_mode":"remote","tags":[]}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "event: error") {
		t.Fatalf("空标签应返回 SSE error 帧，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	// multipart 空上下文（无文件且无内联 Dockerfile）。
	empty := doMultipart(t, env.router, http.MethodPost, buildPath, env.adminToken,
		map[string]string{"tags": `["app:v1"]`}, nil)
	if empty.Code != http.StatusOK || !strings.Contains(empty.Body.String(), "event: error") {
		t.Fatalf("空上下文应返回 SSE error 帧，实际 %d body=%s", empty.Code, empty.Body.String())
	}
}

// TestBuildHistoryFlow 构建记录的列表信封、详情与删除闭环。
func TestBuildHistoryFlow(t *testing.T) {
	env := setupAuthTest(t)
	rec0 := model.BuildRecord{
		NodeID:      1,
		NodeName:    "n1",
		Reference:   "app:v1",
		Tags:        `["app:v1"]`,
		ContextMode: model.BuildContextRemote,
		ContextPath: "/opt/app",
		Status:      model.BuildStatusSuccess,
		StartedAt:   time.Now(),
	}
	if err := env.svc.Store().DB.Create(&rec0).Error; err != nil {
		t.Fatalf("写入构建记录失败: %v", err)
	}

	// 列表信封字段与审计口径一致。
	list := doRequest(t, env.router, http.MethodGet, "/api/builds?page=1&page_size=10", env.adminToken)
	if list.Code != http.StatusOK {
		t.Fatalf("历史列表应 200，实际 %d body=%s", list.Code, list.Body.String())
	}
	body := list.Body.String()
	for _, key := range []string{`"total":1`, `"items"`, `"app:v1"`, `"tags":["app:v1"]`} {
		if !strings.Contains(body, key) {
			t.Fatalf("列表响应缺少 %s，body=%s", key, body)
		}
	}

	// 详情。
	detail := doRequest(t, env.router, http.MethodGet, "/api/builds/"+itoa(rec0.ID), env.adminToken)
	if detail.Code != http.StatusOK || !strings.Contains(detail.Body.String(), "/opt/app") {
		t.Fatalf("详情查询失败: %d body=%s", detail.Code, detail.Body.String())
	}
	// 不存在的记录 → 404。
	if miss := doRequest(t, env.router, http.MethodGet, "/api/builds/999999", env.adminToken); miss.Code != http.StatusNotFound {
		t.Fatalf("不存在记录应 404，实际 %d", miss.Code)
	}
	// 删除后再查 → 404。
	if del := doRequest(t, env.router, http.MethodDelete, "/api/builds/"+itoa(rec0.ID), env.adminToken); del.Code != http.StatusOK {
		t.Fatalf("删除应 200，实际 %d body=%s", del.Code, del.Body.String())
	}
	if after := doRequest(t, env.router, http.MethodGet, "/api/builds/"+itoa(rec0.ID), env.adminToken); after.Code != http.StatusNotFound {
		t.Fatalf("删除后详情应 404，实际 %d", after.Code)
	}
}

// TestBuildMultipartAcceptedShape 合法 multipart 形态应通过处理器解析进入 service：
// 用含空格的非法标签让流程在 service 校验阶段确定性失败（不触达 nil docker manager），
// 响应必须是 SSE error 帧（200）而非 400，以此锁定 multipart 字段解析与文件收集的正确性。
func TestBuildMultipartAcceptedShape(t *testing.T) {
	env := setupAuthTest(t)
	node := model.Node{Name: "build-multipart-node", Mode: model.NodeModeLocal, Status: model.StatusUnknown}
	if err := env.svc.CreateNode(t.Context(), &node); err != nil {
		t.Fatalf("建节点失败: %v", err)
	}
	buildPath := "/api/nodes/" + itoa(node.ID) + "/images/build"
	rec := doMultipart(t, env.router, http.MethodPost, buildPath, env.adminToken,
		map[string]string{
			"tags":       `["bad image:v1"]`,
			"build_args": `{"VERSION":"1.0"}`,
			"no_cache":   "1",
		},
		map[string]string{
			"Dockerfile":  "FROM scratch\nCOPY . /\n",
			"sub/main.go": "package main",
		})
	if rec.Code != http.StatusOK {
		t.Fatalf("表单解析通过后应进入 SSE 阶段（200），实际 %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "event: error") {
		t.Fatalf("非法标签应产出 SSE error 帧，body=%s", rec.Body.String())
	}
}
