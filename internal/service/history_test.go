package service

import (
	"testing"

	"github.com/kouleen/dock-hive/internal/dockclient"
)

// fakeHistoryProvider 仅验证 Service 对 HistoryProvider 的委托，不依赖任何外部实体。
type fakeHistoryProvider struct {
	hist dockclient.MetricsHistory
}

func (f fakeHistoryProvider) MetricsHistory(uint) dockclient.MetricsHistory {
	return f.hist
}

func TestMetricsHistoryWithoutProviderReturnsEmpty(t *testing.T) {
	s := &Service{}
	h := s.MetricsHistory(3)
	if h.NodeStats == nil || len(h.NodeStats) != 0 {
		t.Fatalf("未注入历史提供者时节点序列应为非 nil 空切片，实际 %#v", h.NodeStats)
	}
	if h.ContainerStats == nil || len(h.ContainerStats) != 0 {
		t.Fatalf("未注入历史提供者时容器序列应为空 map，实际 %#v", h.ContainerStats)
	}
}

func TestMetricsHistoryDelegatesToProvider(t *testing.T) {
	want := dockclient.MetricsHistory{
		NodeStats: []*dockclient.NodeStats{{CPUPercent: 42}},
		ContainerStats: map[string][]*dockclient.ContainerStats{
			"c1": {{CPUPercent: 1.5}},
		},
	}
	s := &Service{}
	s.SetHistoryProvider(fakeHistoryProvider{hist: want})

	got := s.MetricsHistory(9)
	if len(got.NodeStats) != 1 || got.NodeStats[0].CPUPercent != 42 {
		t.Fatalf("节点历史未透传: %+v", got.NodeStats)
	}
	if len(got.ContainerStats["c1"]) != 1 || got.ContainerStats["c1"][0].CPUPercent != 1.5 {
		t.Fatalf("容器历史未透传: %+v", got.ContainerStats)
	}
}
