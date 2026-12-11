package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/pkg/stdcopy"
	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/service"
)

// maxLogPageLimit 是日志分页单页行数的服务端硬上限：前端固定请求 50 行/页，
// 这里兜底防止伪造大 limit 把环形缓冲撑成事实上的全量驻留。
const maxLogPageLimit = 1000

// parseLogLimit 解析分页行数：仅接受正整数，非法/缺省/0 返回 0（表示不分页，走原透传链路），
// 并截断到 maxLogPageLimit。download 下载必须全量，由调用方先行排除。
func parseLogLimit(raw string) int {
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0
	}
	return min(n, maxLogPageLimit)
}

// ringLineBuffer 作为 io.Writer 接收日志字节流，只保留最后 capacity 行（按写入先后）。
// 时间窗查询必须 tail=all 让 daemon 先做 since/until 过滤（小 tail 会先定位文件尾部而够不到
// 历史窗口），再由本缓冲在面板侧恒定内存截尾，避免跨天窗口的全量日志驻留内存或一次性下发。
// 非 TTY 容器的 stdout/stderr 复用同一实例，与透传链路同样写入同一 writer，保持帧间时间顺序。
type ringLineBuffer struct {
	capacity int
	ring     []string
	head     int // 最旧元素在 ring 中的下标
	size     int
	partial  []byte // 尚未遇到换行符的残行
}

func newRingLineBuffer(capacity int) *ringLineBuffer {
	return &ringLineBuffer{capacity: capacity, ring: make([]string, 0, capacity)}
}

func (r *ringLineBuffer) Write(p []byte) (int, error) {
	r.partial = append(r.partial, p...)
	for {
		i := bytes.IndexByte(r.partial, '\n')
		if i < 0 {
			break
		}
		r.push(string(r.partial[:i]))
		r.partial = r.partial[i+1:]
	}
	return len(p), nil
}

func (r *ringLineBuffer) push(line string) {
	if r.size < r.capacity {
		r.ring = append(r.ring, line)
		r.size++
		return
	}
	r.ring[r.head] = line
	r.head = (r.head + 1) % r.capacity
}

// FlushRemainder 收尾末尾不带换行符的最后一行（Docker 日志通常无尾换行）。
func (r *ringLineBuffer) FlushRemainder() {
	if len(r.partial) > 0 {
		r.push(string(r.partial))
		r.partial = nil
	}
}

// Lines 按旧→新返回缓冲内全部行（至多 capacity 行），供 handler 按原文本格式逐行回写。
func (r *ringLineBuffer) Lines() []string {
	out := make([]string, 0, r.size)
	for i := 0; i < r.size; i++ {
		out = append(out, r.ring[(r.head+i)%r.capacity])
	}
	return out
}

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
	// 分页仅用于非下载的历史查询：下载必须导出窗口全量，limit 强制忽略。
	limit := 0
	if !follow && c.Query("download") != "1" {
		limit = parseLogLimit(c.Query("limit"))
	}
	// 启用分页时 tail 强制 all：Docker 先 tail 定位文件末 N 行再做 since/until 二次过滤，
	// 小 tail 够不到历史时间窗；改由 daemon 全量时间过滤、ringLineBuffer 在面板侧截尾最后 limit 行。
	if limit > 0 {
		tail = "all"
	}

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
		if limit > 0 {
			// 分页路径：恒定内存保留窗口内最后 limit 行，文本格式（含 Docker 时间戳前缀）不变，
			// 前端仍按纯文本 split('\n') 解析，翻页游标继续取返回首行的时间戳。
			ring := newRingLineBuffer(limit)
			if isTTY {
				_, _ = io.Copy(ring, reader)
			} else {
				_, _ = stdcopy.StdCopy(ring, ring, reader)
			}
			ring.FlushRemainder()
			for _, line := range ring.Lines() {
				_, _ = io.WriteString(c.Writer, line+"\n")
			}
			return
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
