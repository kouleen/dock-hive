package event

import (
	"strings"
	"testing"
)

func TestBrokerPublishReceive(t *testing.T) {
	b := New()
	ch, cancel := b.Subscribe()
	defer cancel()

	b.Publish(Event{Type: TypeNodeStatus, Data: map[string]string{"name": "n1"}})
	e := <-ch
	if e.Type != TypeNodeStatus {
		t.Fatalf("事件类型 = %q, want %q", e.Type, TypeNodeStatus)
	}
}

func TestBrokerSlowConsumerNotBlocked(t *testing.T) {
	b := New()
	ch, cancel := b.Subscribe()
	defer cancel()

	// 通道缓冲 32，写入 64 条也不应阻塞发布方，超出部分丢弃。
	for i := 0; i < 64; i++ {
		b.Publish(Event{Type: TypeNotify, Data: i})
	}
	if len(ch) != 32 {
		t.Fatalf("通道积压 = %d, want 32（慢消费者丢弃溢出消息）", len(ch))
	}
}

func TestBrokerUnsubscribe(t *testing.T) {
	b := New()
	_, cancel := b.Subscribe()
	cancel()
	// 取消后再发布不应 panic，也没有订阅者。
	b.Publish(Event{Type: TypeNotify, Data: "x"})
}

func TestEventMarshal(t *testing.T) {
	frame, err := (Event{Type: TypeAudit, Data: map[string]int{"id": 7}}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	s := string(frame)
	if !strings.HasPrefix(s, "event: audit\n") || !strings.Contains(s, `"id":7`) || !strings.HasSuffix(s, "\n\n") {
		t.Fatalf("SSE 帧格式错误: %q", s)
	}
}
