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

// fakeMetricSink 记录采样器投递的持久化帧，验证接线与 nil 安全。
type fakeMetricSink struct {
	nodeIDs []uint
	frames  []*dockclient.NodeStats
}

func (f *fakeMetricSink) RecordNode(nodeID uint, stats *dockclient.NodeStats) {
	f.nodeIDs = append(f.nodeIDs, nodeID)
	f.frames = append(f.frames, stats)
}

// fakeMetricReader 返回预置库内点并记录查询参数，验证合并窗口、边界与降级行为。
type fakeMetricReader struct {
	points   []*dockclient.NodeStats
	err      error
	calls    int
	gotFrom  time.Time
	gotTo    time.Time
	gotLimit int
}

func (f *fakeMetricReader) QueryNodePoints(_ uint, from, to time.Time, limit int) ([]*dockclient.NodeStats, error) {
	f.calls++
	f.gotFrom, f.gotTo, f.gotLimit = from, to, limit
	return f.points, f.err
}

// newMergeSampler 构造容量口径固定为 10 点（50s 窗口 / 5s 间隔）的测试采样器。
func newMergeSampler(t *testing.T, st *store.Store) *Sampler {
	t.Helper()
	smp := newTestSampler(t, st, event.New(), &fakeNodeSampler{})
	smp.cfg.SampleInterval = 5 * time.Second
	smp.cfg.MetricsHistoryWindow = 50 * time.Second
	smp.cfg.MetricsRetention = 24 * time.Hour
	return smp
}

func TestSampleAllRecordsToMetricSink(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sampler-sink.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	n := model.Node{Name: "sink-node", Mode: model.NodeModeLocal, Status: model.StatusOnline}
	if err := st.DB.Create(&n).Error; err != nil {
		t.Fatal(err)
	}

	sink := &fakeMetricSink{}
	smp := newTestSampler(t, st, event.New(), &fakeNodeSampler{})
	smp.SetMetricStore(sink, nil)
	smp.sampleAll(context.Background())

	if len(sink.frames) != 1 || sink.nodeIDs[0] != n.ID {
		t.Fatalf("sink 应收到 1 帧且节点 ID 正确，实际 ids=%v frames=%d", sink.nodeIDs, len(sink.frames))
	}
	if sink.frames[0].CPUPercent != 10 {
		t.Fatalf("sink 收到的帧内容失真: %+v", sink.frames[0])
	}
}

func TestMetricsHistoryBackfillsFromDBWhenRingEmpty(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sampler-backfill.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now()
	reader := &fakeMetricReader{points: []*dockclient.NodeStats{
		{CPUPercent: 1, SampledAt: now.Add(-15 * time.Second)},
		{CPUPercent: 2, SampledAt: now.Add(-10 * time.Second)},
		{CPUPercent: 3, SampledAt: now.Add(-5 * time.Second)},
	}}
	smp := newMergeSampler(t, st)
	smp.SetMetricStore(nil, reader)

	hist := smp.MetricsHistory(1)
	if len(hist.NodeStats) != 3 {
		t.Fatalf("环形缓冲为空时应回填库内 3 点，实际 %d", len(hist.NodeStats))
	}
	if reader.calls != 1 || reader.gotLimit != 10 {
		t.Fatalf("应按容量 10 上限查库，calls=%d limit=%d", reader.calls, reader.gotLimit)
	}
	if !reader.gotTo.IsZero() {
		t.Fatal("环形缓冲为空时 to 应为零值（无上界），避免误过滤库内最新点")
	}
	// from 必须落在保留期窗口内（允许测试执行耗时误差）。
	if age := now.Sub(reader.gotFrom); age < 23*time.Hour+59*time.Minute || age > 24*time.Hour+time.Minute {
		t.Fatalf("查询下界 = %v，应约为 now-24h", reader.gotFrom)
	}
}

func TestMetricsHistoryMergesDBAndRingWithoutOverlap(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sampler-merge.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now()
	engine := metrics.New(10)
	ringOldest := now.Add(-5 * time.Second)
	engine.AppendNode(1, &dockclient.NodeStats{CPUPercent: 20, SampledAt: ringOldest})
	engine.AppendNode(1, &dockclient.NodeStats{CPUPercent: 21, SampledAt: now})

	reader := &fakeMetricReader{points: []*dockclient.NodeStats{
		{CPUPercent: 10, SampledAt: now.Add(-15 * time.Second)},
		{CPUPercent: 11, SampledAt: now.Add(-10 * time.Second)},
	}}
	smp := newMergeSampler(t, st)
	smp.SetHistoryEngine(engine)
	smp.SetMetricStore(nil, reader)

	hist := smp.MetricsHistory(1)
	if len(hist.NodeStats) != 4 {
		t.Fatalf("合并后应为 4 点（2 库内 + 2 环形），实际 %d", len(hist.NodeStats))
	}
	wantCPU := []float64{10, 11, 20, 21}
	for i, s := range hist.NodeStats {
		if s.CPUPercent != wantCPU[i] {
			t.Fatalf("第 %d 点 CPU = %v, want %v（拼接顺序错误）", i, s.CPUPercent, wantCPU[i])
		}
	}
	// 严格边界：查库上界必须等于环形最旧点时间，由 SQL 的 sampled_at < 保证不重复。
	if !reader.gotTo.Equal(ringOldest) {
		t.Fatalf("查库上界 = %v, want 环形最旧点 %v", reader.gotTo, ringOldest)
	}
	if reader.gotLimit != 8 {
		t.Fatalf("回填上限 = %d, want 容量10-环形2=8", reader.gotLimit)
	}
}

func TestMetricsHistorySkipsDBWhenRingFull(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sampler-full.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	engine := metrics.New(10)
	now := time.Now()
	for i := 0; i < 10; i++ {
		engine.AppendNode(1, &dockclient.NodeStats{CPUPercent: float64(i), SampledAt: now.Add(time.Duration(i) * time.Second)})
	}
	reader := &fakeMetricReader{}
	smp := newMergeSampler(t, st)
	smp.SetHistoryEngine(engine)
	smp.SetMetricStore(nil, reader)

	hist := smp.MetricsHistory(1)
	if reader.calls != 0 {
		t.Fatal("环形缓冲已满时不应触发数据库查询")
	}
	if len(hist.NodeStats) != 10 {
		t.Fatalf("满缓冲应原样返回 10 点，实际 %d", len(hist.NodeStats))
	}
}

func TestMetricsHistoryDegradesWhenReaderFails(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "sampler-reader-err.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	engine := metrics.New(10)
	engine.AppendNode(1, &dockclient.NodeStats{CPUPercent: 7, SampledAt: time.Now()})
	reader := &fakeMetricReader{err: context.DeadlineExceeded}
	smp := newMergeSampler(t, st)
	smp.SetHistoryEngine(engine)
	smp.SetMetricStore(nil, reader)

	// 查库失败必须降级为纯环形缓冲结果，而不是把错误抛成接口 500。
	hist := smp.MetricsHistory(1)
	if len(hist.NodeStats) != 1 || hist.NodeStats[0].CPUPercent != 7 {
		t.Fatalf("reader 故障时应降级返回环形缓冲 1 点，实际 %+v", hist.NodeStats)
	}
}
