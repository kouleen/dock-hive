package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/model"
)

// containerOp 容器生命周期操作的统一签名。
type containerOp func(ctx context.Context, n *model.Node, cid string) error

func (h *Handler) listContainers(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	all := c.Query("all") != "false" // 默认包含停止的容器
	list, err := h.svc.ListContainers(c.Request.Context(), n, all)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, list)
}

func (h *Handler) inspectContainer(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	detail, err := h.svc.InspectContainer(c.Request.Context(), n, c.Param("cid"))
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, detail)
}

func (h *Handler) containerStatsBatch(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	stats, err := h.svc.StatsBatch(c.Request.Context(), n)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, stats)
}

func (h *Handler) containerStatsOne(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	stats, err := h.svc.StatsOne(c.Request.Context(), n, c.Param("cid"))
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, stats)
}

func (h *Handler) startContainer(c *gin.Context)   { h.lifecycleHandler(c, h.svc.StartContainer) }
func (h *Handler) stopContainer(c *gin.Context)    { h.lifecycleHandler(c, h.svc.StopContainer) }
func (h *Handler) restartContainer(c *gin.Context) { h.lifecycleHandler(c, h.svc.RestartContainer) }
func (h *Handler) pauseContainer(c *gin.Context)   { h.lifecycleHandler(c, h.svc.PauseContainer) }
func (h *Handler) unpauseContainer(c *gin.Context) { h.lifecycleHandler(c, h.svc.UnpauseContainer) }

// lifecycleHandler 加载节点后执行容器操作，统一错误响应。
func (h *Handler) lifecycleHandler(c *gin.Context, op containerOp) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	if err := op(c.Request.Context(), n, c.Param("cid")); err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, gin.H{"id": c.Param("cid")})
}

func (h *Handler) renameContainer(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	if err := h.svc.RenameContainer(c.Request.Context(), n, c.Param("cid"), body.Name); err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, gin.H{"id": c.Param("cid"), "name": body.Name})
}

func (h *Handler) removeContainer(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	force := c.Query("force") == "true"
	if err := h.svc.RemoveContainer(c.Request.Context(), n, c.Param("cid"), force); err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, gin.H{"id": c.Param("cid")})
}

// containerLogs 容器日志：
//   - follow=1: SSE 长连接，逐行推送 {stream, line}
//   - follow=0: 纯文本返回，配合 download=1 支持日志下载
func (h *Handler) containerLogs(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	cid := c.Param("cid")
	follow := c.Query("follow") == "1"
	tail := c.DefaultQuery("tail", "200")
	timestamps := c.Query("timestamps") == "1"

	opts := container.LogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Follow:     follow,
		Tail:       tail,
		Timestamps: timestamps,
	}
	if since := c.Query("since"); since != "" {
		opts.Since = since
	}
	reader, err := h.svc.ContainerLogs(c.Request.Context(), n, cid, opts)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	defer reader.Close()

	if !follow {
		c.Header("Content-Type", "text/plain; charset=utf-8")
		if c.Query("download") == "1" {
			c.Header("Content-Disposition",
				fmt.Sprintf("attachment; filename=%s.log", cid[:min(12, len(cid))]))
		}
		_, _ = stdcopy.StdCopy(c.Writer, c.Writer, reader)
		return
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)
	c.Writer.Flush()

	stdoutWriter := &logLineWriter{stream: "stdout", ctx: c.Request.Context(), w: c.Writer}
	stderrWriter := &logLineWriter{stream: "stderr", ctx: c.Request.Context(), w: c.Writer}
	if _, err := stdcopy.StdCopy(stdoutWriter, stderrWriter, reader); err != nil &&
		c.Request.Context().Err() == nil {
		// 客户端主动断开时错误忽略，其余场景连接也即将关闭。
		_ = err
	}
}

// logLineWriter 按行缓冲日志并编码为 SSE 帧，stdout/stderr 各自一个实例。
type logLineWriter struct {
	stream string
	ctx    context.Context
	w      http.ResponseWriter
	buf    []byte
}

func (lw *logLineWriter) Write(p []byte) (int, error) {
	if err := lw.ctx.Err(); err != nil {
		return 0, err
	}
	lw.buf = append(lw.buf, p...)
	for {
		idx := bytes.IndexByte(lw.buf, '\n')
		if idx < 0 {
			break
		}
		line := lw.buf[:idx]
		lw.buf = lw.buf[idx+1:]
		if err := lw.emit(line); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func (lw *logLineWriter) emit(line []byte) error {
	payload, err := json.Marshal(map[string]string{"stream": lw.stream, "line": string(line)})
	if err != nil {
		return err
	}
	frame := "event: log\ndata: " + string(payload) + "\n\n"
	if _, err := lw.w.Write([]byte(frame)); err != nil {
		return err
	}
	if flusher, ok := lw.w.(http.Flusher); ok {
		flusher.Flush()
	}
	return nil
}
