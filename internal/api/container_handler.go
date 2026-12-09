package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/service"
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

// createContainer 创建（并按需启动）容器，容器管理/克隆/镜像生成三个入口共用。
func (h *Handler) createContainer(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	var in service.CreateContainerInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	resp, err := h.svc.CreateContainer(c.Request.Context(), n, in)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, resp)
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

	// 必须先 inspect 判定 TTY：非 TTY 容器日志是带 8 字节复用头的 stdout/stderr 多路流，
	// 用 stdcopy 解复用；TTY 容器（compose tty:true / docker run -t）日志是无任何头的原始字节流，
	// 误用 stdcopy 会把日志首字节当成 header，立刻报 "Unrecognized input header" 且零输出，
	// 前端表现为日志框全黑。两类流的拷贝方式必须区分。
	detail, err := h.svc.InspectContainer(c.Request.Context(), n, cid)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	isTTY := detail.Config != nil && detail.Config.Tty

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
	// until 用于前端「向上加载更早日志」：传入当前最旧一行的时间戳，返回该时刻之前的日志。
	if until := c.Query("until"); until != "" {
		opts.Until = until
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
		if isTTY {
			// 原始流直接透传，无需解复用。
			_, _ = io.Copy(c.Writer, reader)
		} else {
			_, _ = stdcopy.StdCopy(c.Writer, c.Writer, reader)
		}
		return
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)
	c.Writer.Flush()

	if isTTY {
		// TTY 流不区分 stdout/stderr，统一标记 stdout，单个 writer 按行编码 SSE。
		rawWriter := &logLineWriter{stream: "stdout", ctx: c.Request.Context(), w: c.Writer}
		_, _ = io.Copy(rawWriter, reader)
		rawWriter.FlushRemainder()
		return
	}

	stdoutWriter := &logLineWriter{stream: "stdout", ctx: c.Request.Context(), w: c.Writer}
	stderrWriter := &logLineWriter{stream: "stderr", ctx: c.Request.Context(), w: c.Writer}
	if _, err := stdcopy.StdCopy(stdoutWriter, stderrWriter, reader); err != nil &&
		c.Request.Context().Err() == nil {
		// 客户端主动断开时错误忽略，其余场景连接也即将关闭。
		_ = err
	}
	stdoutWriter.FlushRemainder()
	stderrWriter.FlushRemainder()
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

// FlushRemainder 在流结束时把 buf 中最后一段没有换行符结尾的内容作为一行发出，
// 避免 TTY 原始流或末尾不带 \n 的最后一条日志被缓冲吞掉、前端少一行。
func (lw *logLineWriter) FlushRemainder() {
	if len(lw.buf) == 0 {
		return
	}
	if lw.ctx.Err() == nil {
		_ = lw.emit(lw.buf)
	}
	lw.buf = nil
}
