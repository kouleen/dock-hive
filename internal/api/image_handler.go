package api

import (
	"encoding/json"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/service"
)

func (h *Handler) listImages(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	list, err := h.svc.ListImages(c.Request.Context(), n)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, list)
}

// inspectImage 返回单个镜像详情。镜像 ID 经查询参数传递，规避镜像名含斜杠的路由通配冲突。
func (h *Handler) inspectImage(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	imageID := c.Query("imageId")
	if imageID == "" {
		fail(c, http.StatusBadRequest, "镜像 ID 不能为空")
		return
	}
	detail, err := h.svc.InspectImage(c.Request.Context(), n, imageID)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, detail)
}

// pullImage 通过 POST 长连接返回 SSE 风格的进度帧：
// event: progress / event: done / event: error。
// 浏览器端用 fetch + ReadableStream 读取（EventSource 不支持 POST）。
func (h *Handler) pullImage(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	var body struct {
		Reference string `json:"reference"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.Reference == "" {
		fail(c, http.StatusBadRequest, "镜像名 reference 不能为空")
		return
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)
	c.Writer.Flush()

	emit := func(eventName string, data interface{}) error {
		payload, err := json.Marshal(data)
		if err != nil {
			return err
		}
		if _, err := c.Writer.Write([]byte("event: " + eventName + "\ndata: " + string(payload) + "\n\n")); err != nil {
			return err
		}
		c.Writer.Flush()
		return nil
	}

	err := h.svc.PullImage(c.Request.Context(), n, body.Reference, func(msg service.PullMessage) {
		_ = emit("progress", msg)
	})
	if err != nil {
		_ = emit("error", gin.H{"message": err.Error()})
		return
	}
	_ = emit("done", gin.H{"reference": body.Reference})
}

// removeImage 路由使用通配符匹配带斜杠的镜像名（如 library/nginx:1.27）。
func (h *Handler) removeImage(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	imageID := c.Query("imageId")
	if imageID == "" {
		fail(c, http.StatusBadRequest, "镜像 ID 不能为空")
		return
	}
	force := c.Query("force") == "true"
	resp, err := h.svc.RemoveImage(c.Request.Context(), n, imageID, force)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, resp)
}

func (h *Handler) pruneImages(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	result, err := h.svc.PruneDanglingImages(c.Request.Context(), n)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	h.svc.Broker().Publish(event.Event{
		Type: event.TypeNotify,
		Data: map[string]string{"level": "info", "message": "悬空镜像清理完成"},
	})
	ok(c, result)
}
