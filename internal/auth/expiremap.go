// Package auth 提供认证鉴权基础设施：内存会话、验证码缓存、密码哈希与权限点定义。
package auth

import (
	"sync"
	"time"
)

// expireEntry 缓存条目，value 与过期时间点成对存储。
type expireEntry[V any] struct {
	value   V
	expires time.Time
}

// ExpireMap 是带 TTL 的并发安全内存 Map，采用惰性过期：读取时发现已过期立即删除。
// 同时用于登录会话（token -> 身份）与注册验证码（邮箱 -> 验证码），
// 不做后台清扫 goroutine，避免新增需要优雅退出的资源。
type ExpireMap[K comparable, V any] struct {
	mu   sync.RWMutex
	data map[K]expireEntry[V]
	// now 可在测试中替换为可控时钟，生产场景始终为 time.Now。
	now func() time.Time
}

// NewExpireMap 构造空的 TTL Map。
func NewExpireMap[K comparable, V any]() *ExpireMap[K, V] {
	return &ExpireMap[K, V]{
		data: make(map[K]expireEntry[V]),
		now:  time.Now,
	}
}

// Set 写入键值并按 ttl 设定过期时间；ttl <= 0 时调用方应视为配置错误，这里仍按立即过期处理。
func (m *ExpireMap[K, V]) Set(key K, value V, ttl time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = expireEntry[V]{value: value, expires: m.now().Add(ttl)}
}

// Get 读取未过期的值；键不存在或已过期时返回零值与 false，过期条目顺带清理。
func (m *ExpireMap[K, V]) Get(key K) (V, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.data[key]
	if !ok {
		var zero V
		return zero, false
	}
	if !m.now().Before(entry.expires) {
		delete(m.data, key)
		var zero V
		return zero, false
	}
	return entry.value, true
}

// Delete 显式移除一个键（登出场景），键不存在时为空操作。
func (m *ExpireMap[K, V]) Delete(key K) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, key)
}

// TTL 返回剩余有效期；键不存在或已过期返回 0 与 false。
func (m *ExpireMap[K, V]) TTL(key K) (time.Duration, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.data[key]
	if !ok {
		return 0, false
	}
	left := entry.expires.Sub(m.now())
	if left <= 0 {
		delete(m.data, key)
		return 0, false
	}
	return left, true
}
