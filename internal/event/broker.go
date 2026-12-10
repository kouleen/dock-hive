// Package event 提供进程内发布订阅，用于 SSE 实时推送
// （节点上下线、操作通知等），不引入外部消息中间件。
package event

import (
	"encoding/json"
	"sync"
)

// 事件类型。
const (
	// TypeNodeStatus 节点在线状态变更。
	TypeNodeStatus = "node_status"
	// TypeNotify 通用通知（前台 toast 展示）。
	TypeNotify = "notify"
	// TypeAudit 审计事件，驱动审计视图自动刷新。
	TypeAudit = "audit"
	// TypeNodeStats 后台采样器推送的节点级资源指标（CPU/内存/磁盘/容器数）。
	TypeNodeStats = "node_stats"
	// TypeContainerStats 后台采样器推送的单节点全部运行容器资源指标。
	TypeContainerStats = "container_stats"
	// TypeAlert 告警引擎产生的 fire/resolve 事件，载荷为 model.AlertEvent（实现 NodeScoped）。
	TypeAlert = "alert"
)

// Event 推送给浏览器的一条 SSE 消息。
type Event struct {
	Type string      `json:"type"`
	Data interface{} `json:"data"`
}

// NodeScoped 由携带节点归属的事件实现，SSE 层据此按订阅者的节点范围过滤；
// 不实现该接口的事件视为全局事件，仅 admin 可见。
type NodeScoped interface {
	EventNodeID() uint
}

// Broker 进程内事件总线。
type Broker struct {
	mu        sync.RWMutex
	listeners map[chan Event]struct{}
}

// New 创建事件总线。
func New() *Broker {
	return &Broker{listeners: make(map[chan Event]struct{})}
}

// Subscribe 注册一个订阅通道，返回通道与取消函数。
// 通道带缓冲，慢消费者丢弃消息而不阻塞发布方。
func (b *Broker) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 32)
	b.mu.Lock()
	b.listeners[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if _, ok := b.listeners[ch]; ok {
			delete(b.listeners, ch)
			close(ch)
		}
		b.mu.Unlock()
	}
}

// Publish 向所有订阅者广播事件；非阻塞，通道满时跳过该订阅者。
func (b *Broker) Publish(e Event) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for ch := range b.listeners {
		select {
		case ch <- e:
		default:
		}
	}
}

// Marshal 按 SSE 帧格式序列化事件。
func (e Event) Marshal() ([]byte, error) {
	payload, err := json.Marshal(e.Data)
	if err != nil {
		return nil, err
	}
	frame := "event: " + e.Type + "\ndata: " + string(payload) + "\n\n"
	return []byte(frame), nil
}
