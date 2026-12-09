package auth

import (
	"testing"
	"time"
)

func TestExpireMapSetGet(t *testing.T) {
	m := NewExpireMap[string, int]()
	m.Set("a", 1, time.Minute)
	if v, ok := m.Get("a"); !ok || v != 1 {
		t.Fatalf("未过期键应命中，got v=%d ok=%v", v, ok)
	}
	if _, ok := m.Get("missing"); ok {
		t.Fatal("不存在的键应返回 false")
	}
}

func TestExpireMapLazyExpiry(t *testing.T) {
	now := time.Now()
	m := NewExpireMap[string, int]()
	m.now = func() time.Time { return now }

	m.Set("code", 42, time.Minute)
	// 推进到过期点之后。
	m.now = func() time.Time { return now.Add(time.Minute + time.Second) }
	if _, ok := m.Get("code"); ok {
		t.Fatal("过期键应惰性删除并返回 false")
	}
	if _, ok := m.TTL("code"); ok {
		t.Fatal("过期键 TTL 应返回 false")
	}
}

func TestExpireMapDelete(t *testing.T) {
	m := NewExpireMap[string, string]()
	m.Set("token", "session", time.Minute)
	m.Delete("token")
	if _, ok := m.Get("token"); ok {
		t.Fatal("Delete 后键不应再命中")
	}
	// 删除不存在的键应为空操作不 panic。
	m.Delete("never-existed")
}

func TestExpireMapTTL(t *testing.T) {
	now := time.Now()
	m := NewExpireMap[string, int]()
	m.now = func() time.Time { return now }
	m.Set("k", 1, 2*time.Minute)

	left, ok := m.TTL("k")
	if !ok || left <= 0 || left > 2*time.Minute {
		t.Fatalf("TTL 应在 (0,2m] 区间，got %v ok=%v", left, ok)
	}
}
