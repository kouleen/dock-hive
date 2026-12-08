package service

import (
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/dockclient"
)

// fakeSnapshotProvider 仅用于验证 Service 对 SnapshotProvider 的委托，
// 不触碰任何 Docker/数据库外部实体。
type fakeSnapshotProvider struct {
	node *dockclient.NodeStats
	cs   map[string]*dockclient.ContainerStats
	at   time.Time
}

func (f fakeSnapshotProvider) Snapshot(uint) (*dockclient.NodeStats, map[string]*dockclient.ContainerStats, time.Time) {
	return f.node, f.cs, f.at
}

func TestSnapshotWithoutProviderReturnsZero(t *testing.T) {
	s := &Service{}
	ns, cs, at := s.Snapshot(1)
	if ns != nil || cs != nil || !at.IsZero() {
		t.Fatalf("未注入采样器时应返回零值, got node=%v containers=%v at=%v", ns, cs, at)
	}
}

func TestSnapshotDelegatesToProvider(t *testing.T) {
	wantNode := &dockclient.NodeStats{CPUPercent: 12.5, MemTotal: 8}
	wantCS := map[string]*dockclient.ContainerStats{"c1": {CPUPercent: 3}}
	wantAt := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

	s := &Service{}
	s.SetSnapshotProvider(fakeSnapshotProvider{node: wantNode, cs: wantCS, at: wantAt})

	ns, cs, at := s.Snapshot(7)
	if ns != wantNode {
		t.Fatalf("节点指标未透传: got %+v want %+v", ns, wantNode)
	}
	if len(cs) != 1 || cs["c1"] == nil {
		t.Fatalf("容器指标未透传: %+v", cs)
	}
	if !at.Equal(wantAt) {
		t.Fatalf("采样时间未透传: got %v want %v", at, wantAt)
	}
}
