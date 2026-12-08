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
