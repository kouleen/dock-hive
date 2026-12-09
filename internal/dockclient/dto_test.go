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
