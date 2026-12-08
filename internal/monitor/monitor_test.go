package monitor

import (
	"sync"
	"testing"
)

// newBareMonitor 构造仅初始化失败计数表的监控器；计数状态机不依赖 store/manager/broker，
// 因此这些外部依赖保持 nil，保证单测无需任何外部实体。
func newBareMonitor() *Monitor {
	return &Monitor{failCounts: make(map[uint]int)}
}

func TestFailCountAccumulatesAndResets(t *testing.T) {
	m := newBareMonitor()
	if got := m.bumpFailCount(1); got != 1 {
		t.Fatalf("第一次失败计数 = %d, want 1", got)
	}
	if got := m.bumpFailCount(1); got != 2 {
		t.Fatalf("第二次失败计数 = %d, want 2", got)
	}
	// 不同节点的计数相互独立。
	if got := m.bumpFailCount(2); got != 1 {
		t.Fatalf("节点 2 的计数应独立, got %d, want 1", got)
	}

	m.resetFailCount(1)
	if got := m.bumpFailCount(1); got != 1 {
		t.Fatalf("reset 后计数应从 1 重新开始, got %d", got)
	}
}

func TestPruneFailCounts(t *testing.T) {
	m := newBareMonitor()
	m.bumpFailCount(1)
	m.bumpFailCount(2)
	m.bumpFailCount(2)

	// 模拟节点 2 已被删除，仅保留节点 1。
	m.pruneFailCounts(map[uint]struct{}{1: {}})

	m.failMu.Lock()
	_, keep1 := m.failCounts[1]
	_, keep2 := m.failCounts[2]
	m.failMu.Unlock()
	if !keep1 {
		t.Fatal("存活节点 1 的计数不应被清理")
	}
	if keep2 {
		t.Fatal("已删除节点 2 的计数应被 prune 清理，避免 map 泄漏")
	}
}

// TestFailCountConcurrent 配合 `go test -race` 验证计数表的并发安全。
func TestFailCountConcurrent(t *testing.T) {
	m := newBareMonitor()
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.bumpFailCount(7)
			m.resetFailCount(7)
		}()
	}
	wg.Wait()
}
