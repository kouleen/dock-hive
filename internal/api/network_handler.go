package api

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/service"
)

// listNetworks 返回节点网络清单（含 inspect 聚合的占用容器数），供网络管理页与创建容器表单使用。
func (h *Handler) listNetworks(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	list, err := h.svc.ListNetworks(c.Request.Context(), n)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, list)
}

// inspectNetwork 返回单个网络详情（接入容器清单、子网、标签）。网络名经查询参数传递。
func (h *Handler) inspectNetwork(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	name := c.Query("name")
	if name == "" {
		fail(c, http.StatusBadRequest, "网络名称不能为空")
		return
	}
	detail, err := h.svc.InspectNetwork(c.Request.Context(), n, name)
	if err != nil {
		h.respondNetworkError(c, err)
		return
	}
	ok(c, detail)
}

// createNetwork 创建自定义网络。
func (h *Handler) createNetwork(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	var in service.CreateNetworkInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体格式非法")
		return
	}
	dto, err := h.svc.CreateNetwork(c.Request.Context(), n, in)
	if err != nil {
		h.respondNetworkError(c, err)
		return
	}
	ok(c, dto)
}

// removeNetwork 删除网络；网络名经查询参数传递，内置/占用网络由服务层拒绝。
func (h *Handler) removeNetwork(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	name := c.Query("name")
	if name == "" {
		fail(c, http.StatusBadRequest, "网络名称不能为空")
		return
	}
	if err := h.svc.RemoveNetwork(c.Request.Context(), n, name); err != nil {
		h.respondNetworkError(c, err)
		return
	}
	ok(c, gin.H{"name": name, "removed": true})
}

// connectNetwork 把容器接入指定网络。
func (h *Handler) connectNetwork(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	var body struct {
		Network string `json:"network"`
		service.NetworkConnectInput
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		fail(c, http.StatusBadRequest, "请求体格式非法")
		return
	}
	if err := h.svc.ConnectNetwork(c.Request.Context(), n, body.Network, body.NetworkConnectInput); err != nil {
		h.respondNetworkError(c, err)
		return
	}
	ok(c, gin.H{"network": body.Network, "container": body.Container, "connected": true})
}

// disconnectNetwork 把容器从指定网络断开，force 经查询参数传递。
func (h *Handler) disconnectNetwork(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	var body struct {
		Network   string `json:"network"`
		Container string `json:"container"`
		Force     bool   `json:"force"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		fail(c, http.StatusBadRequest, "请求体格式非法")
		return
	}
	if err := h.svc.DisconnectNetwork(c.Request.Context(), n, body.Network, body.Container, body.Force); err != nil {
		h.respondNetworkError(c, err)
		return
	}
	ok(c, gin.H{"network": body.Network, "container": body.Container, "disconnected": true})
}

// respondNetworkError 把网络管理错误映射为合适的 HTTP 状态：
// 入参缺失 400；内置禁删/占用冲突 409；daemon 交互类错误统一 502。
func (h *Handler) respondNetworkError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrNetworkNameRequired),
		errors.Is(err, service.ErrNetworkContainerRequired),
		errors.Is(err, service.ErrNetworkInvalidIPv6Subnet):
		failErr(c, http.StatusBadRequest, err)
	case errors.Is(err, service.ErrNetworkBuiltIn),
		errors.Is(err, service.ErrNetworkInUse):
		failErr(c, http.StatusConflict, err)
	default:
		failErr(c, http.StatusBadGateway, err)
	}
}
