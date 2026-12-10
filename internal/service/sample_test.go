package service

import (
	"testing"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/hoststats"
)

func TestToHostStats(t *testing.T) {
	hs := &hoststats.Stats{
		CPUPercent:   37.5,
		MemTotal:     1000,
		MemAvailable: 250, // 已用 750 → 75%
		DiskTotal:    4000,
		DiskUsage:    1000, // 25%
	}
	got := toHostStats(hs)
	want := dockclient.HostStats{
		CPUPercent:  37.5,
		MemTotal:    1000,
		MemUsage:    750,
		MemPercent:  75,
		DiskTotal:   4000,
		DiskUsage:   1000,
		DiskPercent: 25,
	}
	if *got != want {
		t.Fatalf("映射结果 = %+v, want %+v", *got, want)
	}
}

func TestToHostStatsClampAndGuard(t *testing.T) {
	// 采集抖动产生的超界/负值必须被夹回，零总量时百分比保持 0 而非 NaN。
	got := toHostStats(&hoststats.Stats{
		CPUPercent:   180,
		MemTotal:     0,
		MemAvailable: -10,
		DiskTotal:    0,
		DiskUsage:    -5,
	})
	if got.CPUPercent != 100 {
		t.Fatalf("CPU 应夹到 100, got %v", got.CPUPercent)
	}
	if got.MemPercent != 0 || got.DiskPercent != 0 {
		t.Fatalf("零总量时百分比应为 0, mem=%v disk=%v", got.MemPercent, got.DiskPercent)
	}
	if got.MemUsage != 10 {
		t.Fatalf("内存已用量 = total-available = %d, want 10", got.MemUsage)
	}
}

func TestClampPercent(t *testing.T) {
	cases := []struct {
		in, want float64
	}{
		{-1, 0}, {0, 0}, {55.5, 55.5}, {100, 100}, {240, 100},
	}
	for _, c := range cases {
		if got := clampPercent(c.in); got != c.want {
			t.Fatalf("clampPercent(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}
