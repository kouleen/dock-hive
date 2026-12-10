package metricstore

import (
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/model"
)

func TestToMetricPointWithoutHost(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	stats := &dockclient.NodeStats{
		CPUPercent:      12.5,
		MemUsage:        1024,
		MemTotal:        2048,
		MemPercent:      50,
		DockerDataUsage: 4096,
		ContainerCount:  3,
		RunningCount:    2,
		SampledAt:       at,
	}
	p := toMetricPoint(7, stats)
	if p.NodeID != 7 || p.SampledAt != at {
		t.Fatalf("节点标识/采样时间映射错误: %+v", p)
	}
	if p.HasHost {
		t.Fatal("Host 为 nil 时 HasHost 必须为 false，否则重放会伪造零值主机指标")
	}
	if p.CPUPercent != 12.5 || p.MemUsage != 1024 || p.DockerDataUsage != 4096 ||
		p.ContainerCount != 3 || p.RunningCount != 2 {
		t.Fatalf("Docker 聚合口径字段映射错误: %+v", p)
	}
}

func TestToMetricPointWithHost(t *testing.T) {
	stats := &dockclient.NodeStats{
		Host: &dockclient.HostStats{
			CPUPercent:  9,
			MemUsage:    100,
			MemTotal:    200,
			MemPercent:  50,
			DiskTotal:   300,
			DiskUsage:   150,
			DiskPercent: 50,
		},
		SampledAt: time.Now(),
	}
	p := toMetricPoint(1, stats)
	if !p.HasHost || p.HostCPUPercent != 9 || p.HostDiskUsage != 150 || p.HostMemTotal != 200 {
		t.Fatalf("主机口径字段映射错误: %+v", p)
	}
}

func TestToMetricPointNilStats(t *testing.T) {
	p := toMetricPoint(1, nil)
	if p.NodeID != 1 || !p.SampledAt.IsZero() {
		t.Fatalf("nil 帧应得到仅含 NodeID 的零值行, got %+v", p)
	}
}

func TestPointRoundTrip(t *testing.T) {
	at := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	original := &dockclient.NodeStats{
		CPUPercent:      33.3,
		MemUsage:        5,
		MemTotal:        10,
		MemPercent:      50,
		DockerDataUsage: 77,
		Host: &dockclient.HostStats{
			CPUPercent:  8,
			MemUsage:    6,
			MemTotal:    9,
			MemPercent:  66,
			DiskTotal:   100,
			DiskUsage:   40,
			DiskPercent: 40,
		},
		ContainerCount: 4,
		RunningCount:   1,
		SampledAt:      at,
	}
	got := toNodeStats(toMetricPoint(9, original))
	if got.SampledAt != at || got.CPUPercent != 33.3 || got.DockerDataUsage != 77 ||
		got.ContainerCount != 4 || got.RunningCount != 1 {
		t.Fatalf("往返后 Docker 口径字段失真: %+v", got)
	}
	if got.Host == nil {
		t.Fatal("HasHost=true 的行重放后 Host 不应为 nil")
	}
	if got.Host.CPUPercent != 8 || got.Host.DiskPercent != 40 || got.Host.MemTotal != 9 {
		t.Fatalf("往返后主机口径字段失真: %+v", got.Host)
	}
}

func TestToNodeStatsHostNilWhenUnavailable(t *testing.T) {
	row := model.MetricPoint{HasHost: false, HostCPUPercent: 100}
	got := toNodeStats(row)
	if got.Host != nil {
		t.Fatalf("HasHost=false 时 Host 必须为 nil，不能把零值/残留值伪装成采集结果: %+v", got.Host)
	}
}

func TestExpiredBefore(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	got := expiredBefore(now, 24*time.Hour)
	want := time.Date(2026, 5, 31, 12, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("淘汰边界 = %v, want %v", got, want)
	}
}
