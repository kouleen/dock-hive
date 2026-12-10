package service

import (
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/config"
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

// TestSampleBudget 验证整轮采样时间盒为各支路预算之和：
// 非 SSH 节点只有拨号+批次；SSH 节点额外叠加主机命令预算，
// 保证主机采集不再挤占 StatsBatch 的截止时间（容器批量撞线缺数的根因）。
func TestSampleBudget(t *testing.T) {
	cfg := &config.Config{
		NodeDialTimeout: 8 * time.Second,
		StatsTimeout:    10 * time.Second,
	}
	base := 18 * time.Second
	if got := sampleBudget(cfg, false); got != base {
		t.Fatalf("非 SSH 预算 = %v, want %v", got, base)
	}
	sshWant := base + hoststats.CmdTimeout
	if got := sampleBudget(cfg, true); got != sshWant {
		t.Fatalf("SSH 预算 = %v, want %v（应含主机命令超时 %v）", got, sshWant, hoststats.CmdTimeout)
	}
}
