package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/image"

	"github.com/kouleen/dock-hive/internal/model"
)

// TestPruneResultEmptySliceNotNull 锁定清理结果的 JSON 契约：
// 节点上没有悬空镜像时，前端要读 r.deleted.length，因此 deleted 必须是 []，
// 不能是 Docker 原始 nil 切片序列化出的 null（否则前端抛 TypeError）。
func TestPruneResultEmptySliceNotNull(t *testing.T) {
	r := PruneResult{Deleted: []image.DeleteResponse{}, SpaceReclaimed: 0}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"deleted":[]`) {
		t.Fatalf("空清理结果应序列化为 deleted:[], got %s", raw)
	}
}

// TestValidateUpdateReference 更新引用校验：空/悬空/digest 拒绝，常规可变 tag 放行。
func TestValidateUpdateReference(t *testing.T) {
	reject := []string{"", "<none>:<none>", "nginx@sha256:abcdef0123456789", "registry.example.com/app@sha256:deadbeef"}
	for _, ref := range reject {
		if err := validateUpdateReference(ref); err == nil {
			t.Fatalf("引用 %q 应被拒绝", ref)
		}
	}
	accept := []string{"nginx:latest", "nginx", "registry.example.com:5000/app/api:v1.2", "library/redis:7-alpine"}
	for _, ref := range accept {
		if err := validateUpdateReference(ref); err != nil {
			t.Fatalf("引用 %q 应放行，实际报错: %v", ref, err)
		}
	}
}

// TestShortImageID 去除 sha256 前缀并截 12 位；无前缀或过短原样返回，不越界。
func TestShortImageID(t *testing.T) {
	cases := map[string]string{
		"sha256:abcdef0123456789abcdef": "abcdef012345",
		"abcdef0123456789":              "abcdef012345",
		"sha256:abcd":                   "abcd",
		"":                              "",
	}
	for in, want := range cases {
		if got := shortImageID(in); got != want {
			t.Errorf("shortImageID(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestPullUpdateGuardBeforeManager 拉取/更新的入参校验必须先于 docker manager 调用：
// 本机无 Docker（manager 内无可用 client），携带可选仓库凭据时空引用/非法引用仍要确定性返回校验错误，
// 既锁定新凭据参数不改变校验顺序，也保证 nil manager 环境下不会 panic。
func TestPullUpdateGuardBeforeManager(t *testing.T) {
	_, svc := newBuildTestService(t)
	node := &model.Node{Name: "pull-guard-node", Mode: model.NodeModeLocal}
	cred := RegistryCredential{Server: "ghcr.io", Username: "kouleen", Password: "token-123"}

	if err := svc.PullImage(t.Context(), node, "", cred, nil); err == nil ||
		!strings.Contains(err.Error(), "镜像名") {
		t.Fatalf("空引用拉取应返回镜像名校验错误，实际 %v", err)
	}
	if _, err := svc.UpdateImage(t.Context(), node, "<none>:<none>", cred, nil); err == nil {
		t.Fatal("悬空引用更新应被 validateUpdateReference 拒绝")
	}
}

// TestImageUpdateResultJSON 锁定更新结果的前端契约字段名（snake_case + already_latest 互斥语义）。
func TestImageUpdateResultJSON(t *testing.T) {
	r := ImageUpdateResult{
		Reference:     "nginx:latest",
		Changed:       true,
		AlreadyLatest: false,
		OldID:         "sha256:old",
		NewID:         "sha256:new",
		OldShortID:    "old12",
		NewShortID:    "new34",
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, key := range []string{`"reference"`, `"changed":true`, `"already_latest":false`, `"old_short_id"`, `"new_short_id"`} {
		if !strings.Contains(text, key) {
			t.Fatalf("更新结果 JSON 缺少字段 %s，实际 %s", key, text)
		}
	}
}

// TestValidateTagTarget 打标签目标引用的校验与归一化：
// 拒绝空/悬空/digest/非法引用；合法引用做 trim、缺省 tag 补 latest、短名归一全名。
func TestValidateTagTarget(t *testing.T) {
	reject := []string{
		"",
		"   ",
		"<none>:<none>",
		"nginx@sha256:abcdef0123456789",
		"registry.example.com/app@sha256:deadbeef",
		"bad name:v1",      // 含空格
		"invalid__tag///x", // 非法引用
	}
	for _, ref := range reject {
		if got, err := validateTagTarget(ref); err == nil {
			t.Fatalf("目标引用 %q 应被拒绝，却归一为 %q", ref, got)
		}
	}

	cases := map[string]string{
		"nginx":                             "docker.io/library/nginx:latest",
		"  nginx:1.27  ":                    "docker.io/library/nginx:1.27",
		"library/redis:7":                   "docker.io/library/redis:7",
		"ghcr.io/kouleen/gateway:v1.2":      "ghcr.io/kouleen/gateway:v1.2",
		"registry.example.com:5000/app/api": "registry.example.com:5000/app/api:latest",
	}
	for in, want := range cases {
		got, err := validateTagTarget(in)
		if err != nil {
			t.Fatalf("目标引用 %q 应放行，实际报错: %v", in, err)
		}
		if got != want {
			t.Errorf("validateTagTarget(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestTagImageGuardBeforeManager 打标签的入参校验必须先于 docker manager 调用：
// 本机无 Docker（nil manager），空源 ID/非法目标仍要确定性返回校验错误，不能 panic。
func TestTagImageGuardBeforeManager(t *testing.T) {
	_, svc := newBuildTestService(t)
	node := &model.Node{Name: "tag-guard-node", Mode: model.NodeModeLocal}

	if _, err := svc.TagImage(t.Context(), node, "  ", "nginx:v1"); err == nil ||
		!strings.Contains(err.Error(), "源镜像 ID") {
		t.Fatalf("空源 ID 应返回校验错误，实际 %v", err)
	}
	if _, err := svc.TagImage(t.Context(), node, "sha256:abc", "nginx@sha256:deadbeef"); err == nil ||
		!strings.Contains(err.Error(), "digest") {
		t.Fatalf("digest 目标应被拒绝，实际 %v", err)
	}
	if _, err := svc.TagImage(t.Context(), node, "sha256:abc", ""); err == nil {
		t.Fatal("空目标引用应被校验拒绝")
	}
}

// TestNormalizeUntagReference 锁定「删除标签」的引用校验与归一：
// 必须有明确的 name:tag，悬空占位与 digest 锚定一律拒绝，短名归一为全名。
func TestNormalizeUntagReference(t *testing.T) {
	for _, ref := range []string{"", "   ", "<none>:<none>", "nginx@sha256:deadbeef", "nginx"} {
		if got, err := normalizeUntagReference(ref); err == nil {
			t.Fatalf("引用 %q 应被拒绝，却归一为 %q", ref, got)
		}
	}

	cases := map[string]string{
		"nginx:1.27":                          "docker.io/library/nginx:1.27",
		"  nginx:1.27  ":                      "docker.io/library/nginx:1.27",
		"ghcr.io/kouleen/frpc:0.69.0":         "ghcr.io/kouleen/frpc:0.69.0",
		"registry.kouleen.cn/kouleen/frpc:v1": "registry.kouleen.cn/kouleen/frpc:v1",
	}
	for in, want := range cases {
		got, err := normalizeUntagReference(in)
		if err != nil {
			t.Fatalf("引用 %q 应放行，实际报错: %v", in, err)
		}
		if got != want {
			t.Errorf("normalizeUntagReference(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestRemoveImageTagGuardBeforeManager 删标签的入参校验必须先于 docker manager 调用：
// 本机无 Docker（nil manager），非法引用仍要确定性返回校验错误，不能 panic。
func TestRemoveImageTagGuardBeforeManager(t *testing.T) {
	_, svc := newBuildTestService(t)
	node := &model.Node{Name: "untag-guard-node", Mode: model.NodeModeLocal}

	if _, err := svc.RemoveImageTag(t.Context(), node, " "); err == nil ||
		!strings.Contains(err.Error(), "镜像名") {
		t.Fatalf("空引用应返回校验错误，实际 %v", err)
	}
	if _, err := svc.RemoveImageTag(t.Context(), node, "<none>:<none>"); err == nil {
		t.Fatal("悬空占位不应按标签删除")
	}
	if _, err := svc.RemoveImageTag(t.Context(), node, "nginx@sha256:deadbeef"); err == nil ||
		!strings.Contains(err.Error(), "digest") {
		t.Fatalf("digest 引用应被拒绝，实际 %v", err)
	}
	if _, err := svc.RemoveImageTag(t.Context(), node, "nginx"); err == nil ||
		!strings.Contains(err.Error(), "name:tag") {
		t.Fatalf("无 tag 引用应提示 name:tag，实际 %v", err)
	}
}
