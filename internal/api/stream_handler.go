package api

import (
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/service"
)

// events 全局 SSE 入口，推送节点状态、审计、通知等事件。
// 前端通过单个 EventSource 连接订阅全部事件，按 event 类型分发。
// 节点隔离在此收口：非 admin 订阅者只收到其 NodeScope 内节点的事件，
// 不带节点归属的全局事件对非 admin 直接丢弃。
func (h *Handler) events(c *gin.Context) {
	scope, valid := h.currentScope(c)
	if !valid {
		return
	}
	isAdmin := h.isAdmin(c)

	ch, cancel := h.svc.Broker().Subscribe()
	defer cancel()

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)
	c.Writer.Flush()

	// 连接建立先推一条就绪事件，前端据此判定 SSE 可用。
	_, _ = c.Writer.Write([]byte("event: ready\ndata: {}\n\n"))
	c.Writer.Flush()

	// 保活心跳：周期性下发 SSE 注释帧（冒号开头，浏览器 EventSource 自动忽略、不产生事件），
	// 防止反向代理/CDN 因连接空闲超时掐断长连接。间隔为 0 时 tickC 为 nil，该 select 分支永久阻塞即禁用。
	var tickC <-chan time.Time
	if interval := h.svc.SSEKeepAlive(); interval > 0 {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		tickC = ticker.C
	}

	c.Stream(func(_ io.Writer) bool {
		select {
		case e, alive := <-ch:
			if !alive {
				return false
			}
			if !h.eventVisible(e, isAdmin, scope) {
				return true
			}
			frame, err := e.Marshal()
			if err != nil {
				return true
			}
			if _, err := c.Writer.Write(frame); err != nil {
				return false
			}
			c.Writer.Flush()
			return true
		case <-tickC:
			// 纯保活注释帧，对前端透明；写失败说明连接已断，结束流。
			if _, err := c.Writer.Write([]byte(": keepalive\n\n")); err != nil {
				return false
			}
			c.Writer.Flush()
			return true
		case <-c.Request.Context().Done():
			return false
		}
	})
}

// eventVisible 按订阅者范围判定事件是否可下发：admin 全量；
// 节点归属事件按 NodeID 判定；无节点归属的全局事件非 admin 不可见。
func (h *Handler) eventVisible(e event.Event, isAdmin bool, scope *service.NodeScope) bool {
	if isAdmin {
		return true
	}
	scoped, ok := e.Data.(event.NodeScoped)
	if !ok {
		return false
	}
	return scope.CanAccess(scoped.EventNodeID())
}
