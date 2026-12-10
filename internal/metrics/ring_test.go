package metrics

import "testing"

func TestRingBufferAppendEvictAndOrder(t *testing.T) {
	r := newRingBuffer[int](3)
	if got := r.len(); got != 0 {
		t.Fatalf("新缓冲长度应为 0，实际 %d", got)
	}

	for i := 1; i <= 5; i++ {
		r.append(i)
	}
	if r.len() != 3 {
		t.Fatalf("超容量后长度应封顶在 3，实际 %d", r.len())
	}
	got := r.snapshot()
	want := []int{3, 4, 5}
	if len(got) != len(want) {
		t.Fatalf("snapshot 长度错误: got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("淘汰最旧点后顺序错误: got %v want %v", got, want)
		}
	}
}

func TestRingBufferSnapshotIsCopy(t *testing.T) {
	r := newRingBuffer[string](2)
	r.append("a")
	r.append("b")

	out := r.snapshot()
	out[0] = "mutated"
	again := r.snapshot()
	if again[0] != "a" {
		t.Fatalf("修改 snapshot 返回切片不得污染缓冲内部, got %v", again)
	}
}

func TestRingBufferEmptySnapshot(t *testing.T) {
	r := newRingBuffer[int](4)
	if got := r.snapshot(); len(got) != 0 || got == nil {
		t.Fatalf("空缓冲 snapshot 应为非 nil 空切片，实际 %#v", got)
	}
}

func TestRingBufferNormalizesBadCapacity(t *testing.T) {
	// ring 层只保证结构上至少可写 1 个点；业务级 minCapacity 策略由 Engine 收口测试。
	for _, bad := range []int{0, -1} {
		r := newRingBuffer[int](bad)
		for i := 0; i < 3; i++ {
			r.append(i)
		}
		if r.len() != 1 {
			t.Fatalf("容量 %d 应回退到结构性下限 1，实际长度 %d", bad, r.len())
		}
		if got := r.snapshot(); got[0] != 2 {
			t.Fatalf("容量 1 缓冲应只保留最新点，实际 %v", got)
		}
	}
}
