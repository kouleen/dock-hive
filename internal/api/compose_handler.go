package api

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/service"
)

// composeCapabilities 返回节点 compose 能力：非 SSH 节点编排能力关闭，前端据此置灰 up/down 等按钮。
func (h *Handler) composeCapabilities(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	ok(c, h.svc.ComposeCapability(c.Request.Context(), n))
}

// listComposeProjects 经 Docker API label 聚合列出节点上的全部 compose 项目。
func (h *Handler) listComposeProjects(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	projects, err := h.svc.ListComposeProjects(c.Request.Context(), n)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, projects)
}

// listComposeServices 列出某 compose 项目下的服务容器，项目名经 query 传递。
func (h *Handler) listComposeServices(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	services, err := h.svc.ListComposeServices(c.Request.Context(), n, c.Query("project"))
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, services)
}

// composeLogs 项目聚合日志（只读，compose:view），与单容器日志端点同构：
//   - follow=1：SSE 长连接，逐行推送 {service, stream, line}，后端 fan-in 项目下各服务容器；
//   - follow=0：返回结构化 JSON {project, lines}，配合 download=1 导出按服务分节的 .log 文本。
//
// timestamps/since/until/tail 原样下推到每个服务容器，语义与单容器日志一致。
func (h *Handler) composeLogs(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	project := c.Query("project")
	// 分页仅用于非下载、非 follow 的历史查询：下载导出全量、follow 走 SSE，均不受 limit 影响。
	limit := 0
	if c.Query("follow") != "1" && c.Query("download") != "1" {
		limit = parseLogLimit(c.Query("limit"))
	}
	tail := c.DefaultQuery("tail", "200")
	if limit > 0 {
		// 与单容器日志同构：tail=all 让各服务容器先做 since/until 全量时间过滤，截尾在聚合后统一完成。
		tail = "all"
	}
	opts := service.ComposeLogOptions{
		Follow:     c.Query("follow") == "1",
		Tail:       tail,
		Timestamps: c.Query("timestamps") == "1",
		Since:      c.Query("since"),
		Until:      c.Query("until"),
	}

	if !opts.Follow {
		lines, err := h.svc.ProjectLogLines(c.Request.Context(), n, project, opts)
		if err != nil {
			failErr(c, http.StatusBadGateway, err)
			return
		}
		if c.Query("download") == "1" {
			c.Header("Content-Type", "text/plain; charset=utf-8")
			c.Header("Content-Disposition",
				fmt.Sprintf("attachment; filename=%s.log", service.SafeLogName(project)))
			c.String(http.StatusOK, service.RenderComposeLogSections(lines))
			return
		}
		// 聚合数组保留最后 limit 行（旧→新顺序不变），前端按返回行数是否小于 limit 判定到顶。
		if limit > 0 && len(lines) > limit {
			lines = lines[len(lines)-limit:]
		}
		ok(c, gin.H{"project": project, "lines": lines})
		return
	}

	// follow 流：SSE 头与单容器日志一致，禁用代理缓冲并立即刷出响应行。
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)
	c.Writer.Flush()

	// emit 在 service 的单一 pump 线程内被回调，不存在并发写 ResponseWriter。
	_ = h.svc.ProjectLogStream(c.Request.Context(), n, project, opts, func(line service.ComposeLogLine) error {
		payload, err := json.Marshal(line)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(c.Writer, "event: log\ndata: %s\n\n", payload); err != nil {
			return err
		}
		if flusher, ok := c.Writer.(http.Flusher); ok {
			flusher.Flush()
		}
		return nil
	})
}

// runComposeAction 执行 SSH compose CLI 编排动作（up/down/pull/config）。
// 命令退出码非零不抛 HTTP 错误，结果连同 stderr 诊断经 data 返回，由前端展示 success 标记。
func (h *Handler) runComposeAction(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	var in service.ComposeActionInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	result, err := h.svc.RunComposeCLI(c.Request.Context(), n, in)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, result)
}

// runComposeActionStream 以 SSE 流式执行 compose pull：每行 stdout 实时推一帧 progress，
// 命令结束推 done（携带完整结果，退出码非零同样走 done 由前端展示 fail 标记）；
// 仅节点/参数/命令构造等前置失败推 error 帧。帧协议与镜像拉取、构建推送一致。
func (h *Handler) runComposeActionStream(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	var in service.ComposeActionInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	emit := newSSEEmitter(c)
	result, err := h.svc.RunComposeCLIStream(c.Request.Context(), n, in, func(line string) {
		// 客户端断开会导致写失败；忽略写错误，连接关闭由 request ctx 看门狗终止远端命令。
		_ = emit("progress", gin.H{"line": line})
	})
	if err != nil {
		_ = emit("error", gin.H{"message": err.Error()})
		return
	}
	_ = emit("done", result)
}

// runProjectAction 执行 SDK 项目级生命周期动作（start/stop/restart），四种接入模式通用。
func (h *Handler) runProjectAction(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	var body struct {
		Project string `json:"project"`
		Action  string `json:"action"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	result, err := h.svc.ProjectLifecycle(c.Request.Context(), n, body.Project, body.Action)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, result)
}

// getComposeFile 经 SSH 读取节点上的 compose 文件内容（只读，compose:view）。
func (h *Handler) getComposeFile(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	file, err := h.svc.ReadComposeFile(c.Request.Context(), n, c.Query("path"))
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, file)
}

// listComposeDir 经 SSH 列举节点某目录的一层条目（只读，compose:view），
// 供「新建编排项目」向导选择 compose 文件与可选 .env。
func (h *Handler) listComposeDir(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	entries, err := h.svc.ListNodeDirectory(c.Request.Context(), n, c.Query("path"))
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, entries)
}

// saveComposeFile 把面板内编辑的 YAML 内容安全写入节点（自动备份 + 原子替换 + 回读校验，compose:manage）。
func (h *Handler) saveComposeFile(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	var in service.ComposeFileInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	result, err := h.svc.WriteComposeFile(c.Request.Context(), n, in)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, result)
}
