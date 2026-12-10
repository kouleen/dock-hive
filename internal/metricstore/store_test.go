package metricstore

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/store"
)

func newTestMetricStore(t *testing.T, retention, flush time.Duration) (*Store, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "metricstore.db"))
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return New(st.DB, retention, flush), st
}

func nodeStats(cpu float64, at time.Time) *dockclient.NodeStats {
	return &dockclient.NodeStats{
		CPUPercent:      cpu,
		MemPercent:      cpu + 1,
		ContainerCount:  2,
		RunningCount:    1,
		DockerDataUsage: 99,
		SampledAt:       at,
	}
}

func TestRecordFlushAndQuery(t *testing.T) {
	ms, _ := newTestMetricStore(t, 24*time.Hour, time.Hour)
	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	ms.RecordNode(1, nodeStats(10, base))
	ms.RecordNode(1, nodeStats(20, base.Add(5*time.Second)))
	ms.RecordNode(1, nodeStats(30, base.Add(10*time.Second)))
	// nil 帧必须安全忽略。
	ms.RecordNode(1, nil)

	if err := ms.Flush(); err != nil {
		t.Fatalf("首次刷盘失败: %v", err)
	}

	got, err := ms.QueryNodePoints(1, base.Add(-time.Hour), time.Time{}, 0)
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("落库点数 = %d, want 3（nil 帧不计）", len(got))
	}
	// 必须按采样时间升序返回，且字段保真。
	wantCPU := []float64{10, 20, 30}
	for i, s := range got {
		if s.CPUPercent != wantCPU[i] {
			t.Fatalf("第 %d 点 CPU = %v, want %v（顺序或值错误）", i, s.CPUPercent, wantCPU[i])
		}
		if s.SampledAt != base.Add(time.Duration(i)*5*time.Second) {
			t.Fatalf("第 %d 点采样时间失真: %v", i, s.SampledAt)
		}
	}

	// 队列已清空，再次刷盘不应产生重复行。
	if err := ms.Flush(); err != nil {
		t.Fatalf("二次刷盘失败: %v", err)
	}
	got, _ = ms.QueryNodePoints(1, base.Add(-time.Hour), time.Time{}, 0)
	if len(got) != 3 {
		t.Fatalf("空队列刷盘后点数 = %d, want 3（出现重复写入）", len(got))
	}
}

func TestQueryLimitReturnsMostRecentInAscOrder(t *testing.T) {
	ms, _ := newTestMetricStore(t, 24*time.Hour, time.Hour)
	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		ms.RecordNode(1, nodeStats(float64(i), base.Add(time.Duration(i)*5*time.Second)))
	}
	if err := ms.Flush(); err != nil {
		t.Fatal(err)
	}

	got, err := ms.QueryNodePoints(1, base.Add(-time.Hour), time.Time{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("limit 截断后点数 = %d, want 2", len(got))
	}
	// 窗口内最新 2 个点，但仍需升序，才能与环形缓冲无缝拼接。
	if got[0].CPUPercent != 3 || got[1].CPUPercent != 4 {
		t.Fatalf("limit 结果应为最新两点且升序 [3 4], got [%v %v]", got[0].CPUPercent, got[1].CPUPercent)
	}
}

func TestQueryRespectsNodeAndTimeBounds(t *testing.T) {
	ms, _ := newTestMetricStore(t, 24*time.Hour, time.Hour)
	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	ms.RecordNode(1, nodeStats(1, base))
	ms.RecordNode(1, nodeStats(2, base.Add(5*time.Second)))
	ms.RecordNode(2, nodeStats(9, base))
	if err := ms.Flush(); err != nil {
		t.Fatal(err)
	}

	// 节点隔离：node 2 的点不应混入 node 1 的结果。
	got, err := ms.QueryNodePoints(1, base.Add(-time.Hour), time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("节点隔离失效，点数 = %d, want 2", len(got))
	}

	// to 为严格上界：base+5s 的点必须被排除。
	got, err = ms.QueryNodePoints(1, base.Add(-time.Hour), base.Add(5*time.Second), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].CPUPercent != 1 {
		t.Fatalf("to 上界过滤失效, got %+v", got)
	}

	// from 下界（含边界）：base 的点应被排除，base+5s 的点保留。
	got, err = ms.QueryNodePoints(1, base.Add(5*time.Second), time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].CPUPercent != 2 {
		t.Fatalf("from 下界过滤失效, got %+v", got)
	}
}

func TestPruneDeletesExpiredKeepsFresh(t *testing.T) {
	ms, st := newTestMetricStore(t, 24*time.Hour, time.Hour)
	now := time.Now()
	old := model.MetricPoint{NodeID: 1, SampledAt: now.Add(-25 * time.Hour), CPUPercent: 1}
	fresh := model.MetricPoint{NodeID: 1, SampledAt: now.Add(-time.Hour), CPUPercent: 2}
	if err := st.DB.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&fresh).Error; err != nil {
		t.Fatal(err)
	}

	if err := ms.Prune(now); err != nil {
		t.Fatalf("淘汰执行失败: %v", err)
	}
	var count int64
	if err := st.DB.Model(&model.MetricPoint{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("淘汰后剩余行数 = %d, want 1（25h 前的点应删除，1h 前的保留）", count)
	}
	var left model.MetricPoint
	if err := st.DB.First(&left).Error; err != nil {
		t.Fatal(err)
	}
	if left.CPUPercent != 2 {
		t.Fatalf("保留了错误的行: %+v", left)
	}
}

func TestRunFlushesOnContextCancel(t *testing.T) {
	ms, st := newTestMetricStore(t, 24*time.Hour, time.Hour)
	at := time.Now().Add(-time.Minute)
	ms.RecordNode(3, nodeStats(42, at))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		ms.Run(ctx)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ctx 取消后 Run 未在预期时间内退出")
	}

	// 退出前的最后一次刷盘必须把尾部点落库，模拟重启不丢最近一个刷盘间隔内的数据。
	var count int64
	if err := st.DB.Model(&model.MetricPoint{}).Where("node_id = ?", 3).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("退出刷盘后点数 = %d, want 1", count)
	}
}

func TestFlushFailureRequeuesBatch(t *testing.T) {
	ms, st := newTestMetricStore(t, 24*time.Hour, time.Hour)
	ms.RecordNode(1, nodeStats(1, time.Now()))
	// 数据库被关闭后刷盘必然失败，批次应原样回到队列队首而非静默丢点。
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ms.Flush(); err == nil {
		t.Fatal("数据库关闭后刷盘应返回错误")
	}
	ms.mu.Lock()
	queued := len(ms.buffer)
	ms.mu.Unlock()
	if queued != 1 {
		t.Fatalf("刷盘失败后队列长度 = %d, want 1（批次应回队重试）", queued)
	}
}

func TestBufferCapDropsOldest(t *testing.T) {
	ms, _ := newTestMetricStore(t, 24*time.Hour, time.Hour)
	base := time.Now()
	for i := 0; i < maxBufferedPoints+2; i++ {
		ms.RecordNode(1, nodeStats(float64(i), base.Add(time.Duration(i)*time.Second)))
	}
	ms.mu.Lock()
	queued := len(ms.buffer)
	first := ms.buffer[0].CPUPercent
	last := ms.buffer[len(ms.buffer)-1].CPUPercent
	ms.mu.Unlock()
	if queued != maxBufferedPoints {
		t.Fatalf("队列触顶后长度 = %d, want %d", queued, maxBufferedPoints)
	}
	// 最旧两帧被丢弃，保留区间应为 [2, max+1]。
	if first != 2 || last != maxBufferedPoints+1 {
		t.Fatalf("触顶丢弃策略错误: first=%v last=%v", first, last)
	}
}
