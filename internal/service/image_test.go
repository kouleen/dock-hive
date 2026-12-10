package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/image"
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
