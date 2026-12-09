package dockclient

import (
	"testing"

	"github.com/docker/docker/api/types/volume"
)

// TestToVolumeDTOSizeUnavailable TR-10.2：daemon 用 -1 表示容量不可得时，必须映射为 nil，
// 绝不能伪造成 0；引用计数 -1 同样原样保留为未知，前端据此显示「-」。
func TestToVolumeDTOSizeUnavailable(t *testing.T) {
	in := volume.Volume{
		Name:       "nfs-vol",
		Driver:     "nfs",
		Scope:      "global",
		Mountpoint: "/mnt/nfs",
		UsageData:  &volume.UsageData{RefCount: -1, Size: -1},
	}
	got := ToVolumeDTO(in)
	if got.Size != nil {
		t.Fatalf("Size=-1 应映射为 nil，got %v", *got.Size)
	}
	if got.RefCount != -1 {
		t.Fatalf("RefCount=-1 应原样保留表示未知，got %d", got.RefCount)
	}
}

// TestToVolumeDTOSizeAvailable 容量可得时映射为字节指针，且零值是真实 0 而非 nil。
func TestToVolumeDTOSizeAvailable(t *testing.T) {
	in := volume.Volume{
		Name:      "app-data",
		Driver:    "local",
		Scope:     "local",
		UsageData: &volume.UsageData{RefCount: 2, Size: 0},
	}
	got := ToVolumeDTO(in)
	if got.Size == nil {
		t.Fatalf("Size=0 是真实零值，应返回非 nil 指针")
	}
	if *got.Size != 0 {
		t.Fatalf("Size 应为 0，got %d", *got.Size)
	}
	if got.RefCount != 2 {
		t.Fatalf("RefCount 应为 2，got %d", got.RefCount)
	}

	// 非零容量同样透传。
	in.UsageData.Size = 4096
	got = ToVolumeDTO(in)
	if got.Size == nil || *got.Size != 4096 {
		t.Fatalf("Size 应为 4096，got %v", got.Size)
	}
}

// TestToVolumeDTONilUsageData UsageData 缺失（如 inspect 端点不返回）时 Size 为 nil、RefCount 保持零值。
func TestToVolumeDTONilUsageData(t *testing.T) {
	got := ToVolumeDTO(volume.Volume{Name: "plain", Driver: "local"})
	if got.Size != nil {
		t.Fatalf("无 UsageData 时 Size 应为 nil，got %v", *got.Size)
	}
	if got.RefCount != 0 {
		t.Fatalf("无 UsageData 时 RefCount 应为零值，got %d", got.RefCount)
	}
}

// TestToVolumeDTOCreatedAt CreatedAt 是 RFC3339 字符串，正常解析为时间；非法字符串保留零值不报错。
func TestToVolumeDTOCreatedAt(t *testing.T) {
	got := ToVolumeDTO(volume.Volume{Name: "v", CreatedAt: "2026-12-09T08:30:00Z"})
	if got.CreatedAt.IsZero() || got.CreatedAt.Year() != 2026 {
		t.Fatalf("CreatedAt 解析错误: %v", got.CreatedAt)
	}

	bad := ToVolumeDTO(volume.Volume{Name: "v", CreatedAt: "not-a-time"})
	if !bad.CreatedAt.IsZero() {
		t.Fatalf("非法时间字符串应保留零值，got %v", bad.CreatedAt)
	}
}

// TestToVolumeDTOFields 基础字段与 labels 完整透传。
func TestToVolumeDTOFields(t *testing.T) {
	in := volume.Volume{
		Name:       "cfg",
		Driver:     "local",
		Scope:      "local",
		Mountpoint: "/var/lib/docker/volumes/cfg/_data",
		Labels:     map[string]string{"env": "prod"},
	}
	got := ToVolumeDTO(in)
	if got.Name != "cfg" || got.Driver != "local" || got.Scope != "local" ||
		got.Mountpoint != in.Mountpoint || got.Labels["env"] != "prod" {
		t.Fatalf("字段映射错误: %+v", got)
	}
}
