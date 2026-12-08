package api

import (
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
)

// events 全局 SSE 入口，推送节点状态、审计、通知等事件。
// 前端通过单个 EventSource 连接订阅全部事件，按 event 类型分发。
func (h *Handler) events(c *gin.Context) {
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

	c.Stream(func(_ io.Writer) bool {
		select {
		case e, alive := <-ch:
			if !alive {
				return false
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
		case <-c.Request.Context().Done():
			return false
		}
	})
}
