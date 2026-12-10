package sampler

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/metrics"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/service"
	"github.com/kouleen/dock-hive/internal/store"
)

// fakeNodeSampler 返回固定采样结果，使采样器单测无需任何真实 Docker 守护进程。
type fakeNodeSampler struct {
	calls []uint
}

func (f *fakeNodeSampler) SampleNode(_ context.Context, n *model.Node) (*service.NodeSample, error) {
	f.calls = append(f.calls, n.ID)
	return &service.NodeSample{
		NodeID:    n.ID,
		NodeStats: &dockclient.NodeStats{CPUPercent: 10, SampledAt: time.Now()},
		ContainerStats: map[string]*dockclient.ContainerStats{
			"abc": {CPUPercent: 5, MemUsage: 1024},
		},
	}, nil
}

func newTestSampler(t *testing.T, st *store.Store, b *event.Broker, svc nodeSampler) *Sampler {
	t.Helper()
	return &Sampler{
		cfg:            &config.Config{SampleInterval: time.Second},
		store:          st,
		svc:            svc,
		broker:         b,
		nodeStats:      map[uint]*dockclient.NodeStats{},
		containerStats: map[uint]map[string]*dockclient.ContainerStats{},
		sampledAt:      map[uint]time.Time{},
	}
}

func TestSampleAllCachesBroadcastsAndSkipsOffline(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sampler.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	online := model.Node{Name: "online-node", Mode: model.NodeModeLocal, Status: model.StatusOnline}
	offline := model.Node{Name: "offline-node", Mode: model.NodeModeLocal, Status: model.StatusOffline}
	if err := st.DB.Create(&online).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&offline).Error; err != nil {
		t.Fatal(err)
	}

	broker := event.New()
	ch, cancel := broker.Subscribe()
	defer cancel()

	fake := &fakeNodeSampler{}
	smp := newTestSampler(t, st, broker, fake)
	smp.sampleAll(context.Background())

	// 只应采样在线节点，离线节点不触发 SampleNode。
	if len(fake.calls) != 1 || fake.calls[0] != online.ID {
		t.Fatalf("应只采样在线节点 %d, 实际调用 %v", online.ID, fake.calls)
	}

	ns, cs, at := smp.Snapshot(online.ID)
	if ns == nil || ns.CPUPercent != 10 {
		t.Fatalf("在线节点节点级缓存错误: %+v", ns)
	}
	if len(cs) != 1 || cs["abc"] == nil || cs["abc"].MemUsage != 1024 {
		t.Fatalf("在线节点容器级缓存错误: %+v", cs)
	}
	if at.IsZero() {
		t.Fatal("采样时间应被记录")
	}
	if ns2, _, _ := smp.Snapshot(offline.ID); ns2 != nil {
		t.Fatal("离线节点不应写入采样缓存")
	}

	// 每个在线节点应广播 node_stats 与 container_stats 两类事件。
	var gotNode, gotContainer bool
drain:
	for {
		select {
		case e := <-ch:
			if e.Type == event.TypeNodeStats {
				gotNode = true
			}
			if e.Type == event.TypeContainerStats {
				gotContainer = true
			}
		default:
			break drain
		}
	}
	if !gotNode || !gotContainer {
		t.Fatalf("应广播两类 stats 事件, got node_stats=%v container_stats=%v", gotNode, gotContainer)
	}
}

func TestPruneCacheWhenNodeGoesOffline(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sampler-prune.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	n := model.Node{Name: "will-offline", Mode: model.NodeModeLocal, Status: model.StatusOnline}
	if err := st.DB.Create(&n).Error; err != nil {
		t.Fatal(err)
	}

	smp := newTestSampler(t, st, event.New(), &fakeNodeSampler{})
	ctx := context.Background()
	smp.sampleAll(ctx)
	if ns, _, _ := smp.Snapshot(n.ID); ns == nil {
		t.Fatal("在线采样后缓存应存在")
	}

	// 节点转为离线后再跑一轮，缓存须被 prune，避免前端长期看到过期指标。
	if err := st.DB.Model(&model.Node{}).Where("id = ?", n.ID).
		Update("status", model.StatusOffline).Error; err != nil {
		t.Fatal(err)
	}
	smp.sampleAll(ctx)
	if ns, cs, at := smp.Snapshot(n.ID); ns != nil || cs != nil || !at.IsZero() {
		t.Fatalf("节点离线后缓存应被清理, got node=%v containers=%v at=%v", ns, cs, at)
	}
}

func TestSamplerRecordsAndPrunesHistory(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sampler-history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	n := model.Node{Name: "hist-node", Mode: model.NodeModeLocal, Status: model.StatusOnline}
	if err := st.DB.Create(&n).Error; err != nil {
		t.Fatal(err)
	}

	smp := newTestSampler(t, st, event.New(), &fakeNodeSampler{})
	smp.SetHistoryEngine(metrics.New(metrics.CapacityFor(time.Minute, time.Second)))
	ctx := context.Background()
	smp.sampleAll(ctx)

	hist := smp.MetricsHistory(n.ID)
	if len(hist.NodeStats) != 1 || hist.NodeStats[0].CPUPercent != 10 {
		t.Fatalf("节点历史应记录 1 个点，实际 %+v", hist.NodeStats)
	}
	cs := hist.ContainerStats["abc"]
	if len(cs) != 1 || cs[0].MemUsage != 1024 {
		t.Fatalf("容器 abc 历史应记录 1 个点，实际 %+v", cs)
	}

	// 节点离线后下一轮 prune：节点序列与容器序列都应被清空，内存不随节点增删泄漏。
	if err := st.DB.Model(&model.Node{}).Where("id = ?", n.ID).
		Update("status", model.StatusOffline).Error; err != nil {
		t.Fatal(err)
	}
	smp.sampleAll(ctx)
	hist = smp.MetricsHistory(n.ID)
	if len(hist.NodeStats) != 0 || len(hist.ContainerStats) != 0 {
		t.Fatalf("节点离线后历史应被 prune，实际 node=%d containers=%d",
			len(hist.NodeStats), len(hist.ContainerStats))
	}
}

func TestSamplerMetricsHistoryWithoutEngine(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sampler-no-engine.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	smp := newTestSampler(t, st, event.New(), &fakeNodeSampler{})
	hist := smp.MetricsHistory(1)
	if hist.NodeStats == nil || len(hist.NodeStats) != 0 {
		t.Fatalf("未注入引擎时节点序列应为非 nil 空切片，实际 %#v", hist.NodeStats)
	}
	if hist.ContainerStats == nil || len(hist.ContainerStats) != 0 {
		t.Fatalf("未注入引擎时容器序列应为空 map，实际 %#v", hist.ContainerStats)
	}
}
