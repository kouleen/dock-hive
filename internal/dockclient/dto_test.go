package dockclient

import (
	"testing"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
)

func TestParseStats(t *testing.T) {
	now := time.Now()
	sample := container.StatsResponse{
		Read: now,
		PreCPUStats: container.CPUStats{
			CPUUsage:    container.CPUUsage{TotalUsage: 100},
			SystemUsage: 1000,
		},
		CPUStats: container.CPUStats{
			CPUUsage:    container.CPUUsage{TotalUsage: 200, PercpuUsage: []uint64{1, 2}},
			SystemUsage: 2000,
			OnlineCPUs:  2,
		},
		MemoryStats: container.MemoryStats{
			Usage: 1000,
			Limit: 4000,
			Stats: map[string]uint64{"cache": 200},
		},
	}
	got := ParseStats(sample)
	// CPU: (200-100)/(2000-1000)*2*100 = 20%
	if got.CPUPercent != 20 {
		t.Fatalf("CPUPercent = %v, want 20", got.CPUPercent)
	}
	// 内存占用扣除 cache：1000-200=800，占比 800/4000=20%
	if got.MemUsage != 800 {
		t.Fatalf("MemUsage = %d, want 800", got.MemUsage)
	}
	if got.MemPercent != 20 {
		t.Fatalf("MemPercent = %v, want 20", got.MemPercent)
	}
}

func TestParseStatsNegativeCacheGuard(t *testing.T) {
	// cache 大于 usage 时回退为原始 usage，避免出现负内存。
	got := ParseStats(container.StatsResponse{
		MemoryStats: container.MemoryStats{Usage: 100, Limit: 200, Stats: map[string]uint64{"cache": 150}},
	})
	if got.MemUsage != 100 {
		t.Fatalf("MemUsage = %d, want 100", got.MemUsage)
	}
}

func TestToImageDTODangling(t *testing.T) {
	dto := ToImageDTO(image.Summary{ID: "sha256:abcdef1234567890", Size: 1024})
	if !dto.Dangling {
		t.Fatal("无 RepoTags 的镜像应标记为悬空")
	}
	if dto.RepoTags[0] != "<none>:<none>" {
		t.Fatalf("RepoTags = %v, want <none> 占位", dto.RepoTags)
	}
	if dto.ShortID != "abcdef1234567890" {
		t.Fatalf("ShortID = %q, 不足 19 位时应原样返回", dto.ShortID)
	}
}

func TestTruncateID(t *testing.T) {
	cases := map[string]string{
		"sha256:abcdef":          "abcdef",
		"abcdef1234567890abcdef": "abcdef1234567890abc",
	}
	for in, want := range cases {
		if got := truncateID(in); got != want {
			t.Errorf("truncateID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPortString(t *testing.T) {
	if got := PortString(nil); got != "-" {
		t.Fatalf("空端口 = %q, want -", got)
	}
	got := PortString([]PortMapping{{Type: "tcp", Host: "", HostPort: 8080, Container: 80}})
	want := "0.0.0.0:8080->80/tcp"
	if got != want {
		t.Fatalf("PortString = %q, want %q", got, want)
	}
}

func TestToContainerDTO(t *testing.T) {
	dto := ToContainerDTO(types.Container{
		ID:    "cid123",
		Names: []string{"/web"},
		State: "running",
		Ports: []types.Port{{Type: "tcp", PublicPort: 443, PrivatePort: 8443}},
	})
	if dto.Name != "web" {
		t.Fatalf("Name = %q, want web", dto.Name)
	}
	if !dto.Running {
		t.Fatal("running 状态容器 Running 应为 true")
	}
	if len(dto.Ports) != 1 || dto.Ports[0].HostPort != 443 {
		t.Fatalf("端口映射解析错误: %+v", dto.Ports)
	}
}

func TestAttachContainerMeta(t *testing.T) {
	id1 := "035f9fcc9536667261c046b60f1a2b3c4d5e6f70a8b9c0d1e2f3a4b5c6d7e8f9"
	id2 := "15de74936225a85098b5b3e43f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c0d1e2f3a"
	result := map[string]*ContainerStats{
		id1: {CPUPercent: 1},
		id2: {CPUPercent: 2},
	}
	list := []container.Summary{
		{ID: id1, Names: []string{"/nginx-proxy"}},
		{ID: id2, Names: nil}, // 无名容器回退 ID
	}

	AttachContainerMeta(result, list)

	if got := result[id1].Name; got != "nginx-proxy" {
		t.Fatalf("名称应去掉前导斜杠, got %q", got)
	}
	if got := result[id1].ShortID; got != id1[:12] {
		t.Fatalf("短 ID 应为前 12 位, got %q", got)
	}
	if got := result[id2].Name; got != id2 {
		t.Fatalf("Names 为空时名称应回退完整 ID, got %q", got)
	}
	if got := result[id2].ShortID; got != id2[:12] {
		t.Fatalf("短 ID = %q, want %q", got, id2[:12])
	}
}

func TestAttachContainerMetaPartialAndGuard(t *testing.T) {
	id := "abcdef1234567890abcdef1234567890abcdef1234567890abcdef1234567890"
	orphanID := "ffffffff1234567890abcdef1234567890abcdef1234567890abcdef1234"
	result := map[string]*ContainerStats{
		id:       {},
		orphanID: {Name: "keep"}, // 已从列表消失的容器，元数据必须保持原样
	}
	// 列表只含 id；含列表中存在但 result 没有的容器时也不得新建条目。
	list := []container.Summary{
		{ID: id, Names: []string{"/web"}},
		{ID: "9999999999999999999999999999999999999999999999999999999999999999", Names: []string{"/ghost"}},
	}

	AttachContainerMeta(result, list)

	if result[id].Name != "web" {
		t.Fatalf("正常容器名称回填错误: %q", result[id].Name)
	}
	if result[orphanID].Name != "keep" {
		t.Fatal("列表中已消失的容器不应被改写")
	}
	if len(result) != 2 {
		t.Fatalf("不得为列表独有容器新建采样条目, len=%d", len(result))
	}

	// 空列表/空结果均不得 panic。
	AttachContainerMeta(result, nil)
	AttachContainerMeta(map[string]*ContainerStats{}, list)
}
