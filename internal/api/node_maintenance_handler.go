package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/service"
)

// preflightNode 对表单中尚未保存的 SSH 配置做预检诊断（node:manage）：
// 与「连通测试」互补，Docker 未安装时也能拿到发行版、root/sudo、systemd 等结论。
func (h *Handler) preflightNode(c *gin.Context) {
	var in model.NodeInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	n := in.ToModel()
	report, err := h.svc.Preflight(c.Request.Context(), &n)
	if err != nil {
		failErr(c, http.StatusBadRequest, err)
		return
	}
	ok(c, report)
}

// preflightSavedNode 对已保存节点重新预检。
func (h *Handler) preflightSavedNode(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	report, err := h.svc.Preflight(c.Request.Context(), n)
	if err != nil {
		failErr(c, http.StatusBadRequest, err)
		return
	}
	ok(c, report)
}

// requireAdminForHost 主机级操作（daemon 配置）只允许管理员：
// 权限点之外再加一道 admin 判定，避免被委派的 node:manage 账号改动整机 Docker。
func (h *Handler) requireAdminForHost(c *gin.Context) bool {
	if h.isAdmin(c) {
		return true
	}
	fail(c, http.StatusForbidden, "仅管理员可修改节点 Docker daemon 配置")
	return false
}

// getDaemonConfig 读取节点 Docker daemon 配置现状（仅 admin）。
func (h *Handler) getDaemonConfig(c *gin.Context) {
	if !h.requireAdminForHost(c) {
		return
	}
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	view, err := h.svc.DaemonConfig(c.Request.Context(), n)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, view)
}

// applyDaemonConfig 合并写入 daemon.json / 代理 drop-in 并重启探活，
// 以 SSE 逐行推送执行过程（progress），结束时给 done 或 error。
func (h *Handler) applyDaemonConfig(c *gin.Context) {
	if !h.requireAdminForHost(c) {
		return
	}
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	var in service.DaemonConfigInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	emit := newSSEEmitter(c)
	result, err := h.svc.ApplyDaemonConfig(c.Request.Context(), n, in, func(line string) {
		// 客户端断开时写失败，忽略即可：请求 ctx 取消会终止远端命令。
		_ = emit("progress", gin.H{"line": line})
	})
	if err != nil {
		_ = emit("error", gin.H{"message": err.Error()})
		return
	}
	_ = emit("done", result)
}
