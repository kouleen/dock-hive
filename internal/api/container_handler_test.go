package api

import (
	"fmt"
	"strings"
	"testing"
)

// TestParseLogLimit 校验分页入参归一：仅正整数生效，非法/缺省归零，超大值截断到硬上限。
func TestParseLogLimit(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want int
	}{
		{"缺省不分页", "", 0},
		{"非数字归零", "abc", 0},
		{"零归零", "0", 0},
		{"负数归零", "-5", 0},
		{"正常值", "50", 50},
		{"上限截断", "99999", maxLogPageLimit},
		{"恰等于上限", "1000", 1000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseLogLimit(tc.raw); got != tc.want {
				t.Fatalf("parseLogLimit(%q) = %d, want %d", tc.raw, got, tc.want)
			}
		})
	}
}

// TestRingLineBufferKeepsOrder 写入少于容量时全部保留且严格旧→新。
func TestRingLineBufferKeepsOrder(t *testing.T) {
	ring := newRingLineBuffer(5)
	n, err := ring.Write([]byte("a\nb\nc\n"))
	if err != nil || n != 6 {
		t.Fatalf("Write 返回 (n=%d, err=%v)", n, err)
	}
	ring.FlushRemainder()
	got := ring.Lines()
	want := []string{"a", "b", "c"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("Lines = %v, want %v", got, want)
	}
}

// TestRingLineBufferEvictsOldest 写入超过容量后只保留最后 capacity 行，顺序仍是旧→新。
func TestRingLineBufferEvictsOldest(t *testing.T) {
	ring := newRingLineBuffer(3)
	_, _ = ring.Write([]byte("l0\nl1\nl2\nl3\nl4\n"))
	ring.FlushRemainder()
	got := ring.Lines()
	want := []string{"l2", "l3", "l4"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("Lines = %v, want %v（最旧行应被环形覆盖）", got, want)
	}
}

// TestRingLineBufferExactlyCapacity 恰好写满容量时不丢行、head 回绕后顺序仍正确。
func TestRingLineBufferExactlyCapacity(t *testing.T) {
	ring := newRingLineBuffer(3)
	_, _ = ring.Write([]byte("x0\nx1\nx2\n"))
	ring.FlushRemainder()
	got := ring.Lines()
	want := []string{"x0", "x1", "x2"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("Lines = %v, want %v", got, want)
	}
}

// TestRingLineBufferPartialAndChunks 跨 chunk 的半行要正确拼接，末尾无换行的残行由 FlushRemainder 收尾。
func TestRingLineBufferPartialAndChunks(t *testing.T) {
	ring := newRingLineBuffer(10)
	// 模拟网络分片把一行从中间切开，且整体不带尾换行。
	for _, chunk := range []string{"2026-12-10T07:20:26Z first", "\n2026-12-10T07:20:27Z sec", "ond-no-newline"} {
		if _, err := ring.Write([]byte(chunk)); err != nil {
			t.Fatalf("Write err: %v", err)
		}
	}
	ring.FlushRemainder()
	got := ring.Lines()
	want := []string{"2026-12-10T07:20:26Z first", "2026-12-10T07:20:27Z second-no-newline"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("Lines = %v, want %v（分片残行拼接/末尾收尾异常）", got, want)
	}
}

// TestRingLineBufferRealisticTail 模拟跨天窗口 120 行日志、页大小 50：
// 结果必须恰好是最后 50 行（下标 70..119）且顺序不乱，这是分页「最新 50 条」语义的核心保证。
func TestRingLineBufferRealisticTail(t *testing.T) {
	const total, page = 120, 50
	ring := newRingLineBuffer(page)
	var sb strings.Builder
	for i := 0; i < total; i++ {
		sb.WriteString(fmt.Sprintf("2026-12-10T07:20:%02dZ line-%d\n", i%60, i))
	}
	if _, err := ring.Write([]byte(sb.String())); err != nil {
		t.Fatalf("Write err: %v", err)
	}
	ring.FlushRemainder()
	got := ring.Lines()
	if len(got) != page {
		t.Fatalf("返回行数 = %d, want %d", len(got), page)
	}
	if !strings.HasSuffix(got[0], "line-70") {
		t.Fatalf("首页应为 line-70，实际 %q", got[0])
	}
	if !strings.HasSuffix(got[page-1], "line-119") {
		t.Fatalf("末行应为 line-119，实际 %q", got[page-1])
	}
}
