package api

import (
	"net/http"
	"strconv"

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

// composeLogs 聚合返回某项目各容器的尾部日志（只读，compose:view）。
func (h *Handler) composeLogs(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	tail, _ := strconv.Atoi(c.DefaultQuery("tail", "200"))
	text, err := h.svc.ProjectLogs(c.Request.Context(), n, c.Query("project"), tail)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, gin.H{"project": c.Query("project"), "logs": text})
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
