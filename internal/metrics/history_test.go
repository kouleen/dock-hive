package metrics

import (
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/dockclient"
)

func TestCapacityForFallbacks(t *testing.T) {
	cases := []struct {
		name     string
		window   time.Duration
		interval time.Duration
		want     int
	}{
		{"默认 60m/5s 为 720 点", 60 * time.Minute, 5 * time.Second, 720},
		{"窗口非正回退下限", 0, 5 * time.Second, minCapacity},
		{"窗口负值回退下限", -time.Minute, 5 * time.Second, minCapacity},
		{"间隔为零回退下限", 60 * time.Minute, 0, minCapacity},
		{"间隔负值回退下限", 60 * time.Minute, -time.Second, minCapacity},
		{"窗口小于间隔夹到下限", time.Second, time.Minute, minCapacity},
		{"极端大窗口夹到上限", 100000 * time.Hour, time.Second, maxCapacity},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CapacityFor(tc.window, tc.interval); got != tc.want {
				t.Fatalf("CapacityFor(%v, %v) = %d, want %d", tc.window, tc.interval, got, tc.want)
			}
		})
	}
}

func TestNewEngineClampsCapacity(t *testing.T) {
	if New(0).Capacity() != minCapacity {
		t.Fatal("New(0) 应回退到最小容量")
	}
	if New(-5).Capacity() != minCapacity {
		t.Fatal("New(-5) 应回退到最小容量")
	}
	if New(maxCapacity*2).Capacity() != maxCapacity {
		t.Fatal("超大容量应夹到上限")
	}
}

func TestEngineNodeSeriesBoundedAndEvictsOldest(t *testing.T) {
	// 引擎容量受 minCapacity 下限保护，取高于下限的容量验证超容淘汰。
	const capacity = minCapacity + 2
	e := New(capacity)
	const node = uint(1)

	for i := 0; i < capacity+2; i++ {
		e.AppendNode(node, &dockclient.NodeStats{CPUPercent: float64(i), SampledAt: time.Now()})
	}
	hist := e.Snapshot(node)
	if len(hist.NodeStats) != capacity {
		t.Fatalf("节点序列应封顶在容量 %d，实际 %d", capacity, len(hist.NodeStats))
	}
	// 追加了 capacity+2 个点（0..capacity+1），淘汰最旧两个后首点应为 2。
	if hist.NodeStats[0].CPUPercent != 2 || hist.NodeStats[capacity-1].CPUPercent != float64(capacity+1) {
		t.Fatalf("应淘汰最旧点并保持顺序，实际首=%v 末=%v",
			hist.NodeStats[0].CPUPercent, hist.NodeStats[capacity-1].CPUPercent)
	}
}

func TestEngineContainerPruneDisappeared(t *testing.T) {
	e := New(8)
	const node = uint(1)

	e.AppendContainers(node, map[string]*dockclient.ContainerStats{
		"a": {CPUPercent: 1},
		"b": {CPUPercent: 2},
	})
	// 第二轮容器 b 消失：其序列应被 prune，a 的历史继续累积。
	e.AppendContainers(node, map[string]*dockclient.ContainerStats{
		"a": {CPUPercent: 3},
	})

	hist := e.Snapshot(node)
	if _, ok := hist.ContainerStats["b"]; ok {
		t.Fatal("容器 b 消失后其序列应被清理")
	}
	a := hist.ContainerStats["a"]
	if len(a) != 2 || a[0].CPUPercent != 1 || a[1].CPUPercent != 3 {
		t.Fatalf("容器 a 应保留两轮历史且顺序正确，实际 %+v", a)
	}
}

func TestEnginePruneNodes(t *testing.T) {
	e := New(8)
	e.AppendNode(1, &dockclient.NodeStats{CPUPercent: 1})
	e.AppendNode(2, &dockclient.NodeStats{CPUPercent: 2})
	e.AppendContainers(2, map[string]*dockclient.ContainerStats{"c": {CPUPercent: 9}})

	e.PruneNodes(map[uint]struct{}{1: {}})

	if h := e.Snapshot(2); len(h.NodeStats) != 0 || len(h.ContainerStats) != 0 {
		t.Fatalf("离线节点的节点/容器序列都应被清理，实际 %+v", h)
	}
	if h := e.Snapshot(1); len(h.NodeStats) != 1 {
		t.Fatalf("在线节点序列应保留，实际 %+v", h.NodeStats)
	}
}

func TestEngineSnapshotUnknownNodeIsEmpty(t *testing.T) {
	e := New(4)
	hist := e.Snapshot(999)
	if len(hist.NodeStats) != 0 || hist.NodeStats == nil {
		t.Fatalf("未知节点节点序列应为非 nil 空切片，实际 %#v", hist.NodeStats)
	}
	if hist.ContainerStats == nil || len(hist.ContainerStats) != 0 {
		t.Fatalf("未知节点容器序列应为空 map，实际 %#v", hist.ContainerStats)
	}
}

func TestEngineNilStatsIgnored(t *testing.T) {
	e := New(4)
	e.AppendNode(1, nil)
	e.AppendContainers(1, map[string]*dockclient.ContainerStats{"x": nil})
	hist := e.Snapshot(1)
	if len(hist.NodeStats) != 0 {
		t.Fatal("nil 节点帧不应产生序列")
	}
	if len(hist.ContainerStats) != 0 {
		t.Fatal("nil 容器帧不应产生序列")
	}
}

func TestEngineSnapshotIsolation(t *testing.T) {
	e := New(4)
	e.AppendNode(1, &dockclient.NodeStats{CPUPercent: 7})

	first := e.Snapshot(1)
	first.NodeStats = append(first.NodeStats, &dockclient.NodeStats{CPUPercent: 99})

	again := e.Snapshot(1)
	if len(again.NodeStats) != 1 || again.NodeStats[0].CPUPercent != 7 {
		t.Fatalf("修改返回的历史切片不得污染引擎内部，实际 %+v", again.NodeStats)
	}
}
