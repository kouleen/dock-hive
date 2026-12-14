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
		// 可选私有仓库凭据：username 留空即匿名拉取，仅请求内存活、不落库。
		// 仓库地址无需填写，service 从镜像引用前缀自动解析。
		Username string `json:"username"`
		Password string `json:"password"`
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

	err := h.svc.PullImage(c.Request.Context(), n, body.Reference, service.RegistryCredential{
		Username: body.Username,
		Password: body.Password,
	}, func(msg service.PullMessage) {
		_ = emit("progress", msg)
	})
	if err != nil {
		_ = emit("error", gin.H{"message": err.Error()})
		return
	}
	_ = emit("done", gin.H{"reference": body.Reference})
}

// updateImage 按镜像原引用重新拉取更新，SSE 帧协议与 pullImage 一致；
// done 帧额外携带更新前后镜像 ID 与 changed 标记，前端据此区分「已更新」与「已是最新」。
func (h *Handler) updateImage(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	var body struct {
		Reference string `json:"reference"`
		// 可选私有仓库凭据：username 留空即匿名拉取，仅请求内存活、不落库。
		// 仓库地址无需填写，service 从镜像引用前缀自动解析。
		Username string `json:"username"`
		Password string `json:"password"`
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

	result, err := h.svc.UpdateImage(c.Request.Context(), n, body.Reference, service.RegistryCredential{
		Username: body.Username,
		Password: body.Password,
	}, func(msg service.PullMessage) {
		_ = emit("progress", msg)
	})
	if err != nil {
		_ = emit("error", gin.H{"message": err.Error()})
		return
	}
	_ = emit("done", result)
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

// removeImageTag 删除镜像的单个标签（仅解绑本地引用名）；最后一个标签会连同镜像一起删除。
func (h *Handler) removeImageTag(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	reference := c.Query("reference")
	if reference == "" {
		fail(c, http.StatusBadRequest, "标签引用不能为空")
		return
	}
	result, err := h.svc.RemoveImageTag(c.Request.Context(), n, reference)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, result)
}

// tagImage 给节点上已有镜像追加本地引用名（docker tag 语义），挂 image:manage。
// 请求体 {image_id, target}：image_id 为列表行的镜像 ID，target 为目标 name:tag。
func (h *Handler) tagImage(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	var body struct {
		ImageID string `json:"image_id"`
		Target  string `json:"target"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	result, err := h.svc.TagImage(c.Request.Context(), n, body.ImageID, body.Target)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, result)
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
