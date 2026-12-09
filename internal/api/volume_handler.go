package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/service"
)

// listVolumes 返回节点数据卷清单（含引用计数与占用容量，不可得字段为 null）。
func (h *Handler) listVolumes(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	list, err := h.svc.ListVolumes(c.Request.Context(), n)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, list)
}

// inspectVolume 返回单个数据卷详情。卷名经查询参数传递，规避名称中的特殊字符。
func (h *Handler) inspectVolume(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	name := c.Query("name")
	if name == "" {
		fail(c, http.StatusBadRequest, "数据卷名称不能为空")
		return
	}
	dto, err := h.svc.InspectVolume(c.Request.Context(), n, name)
	if err != nil {
		h.respondVolumeError(c, err)
		return
	}
	ok(c, dto)
}

// createVolume 创建数据卷；名称可留空由 daemon 自动生成。
func (h *Handler) createVolume(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	var in service.CreateVolumeInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体格式非法")
		return
	}
	dto, err := h.svc.CreateVolume(c.Request.Context(), n, in)
	if err != nil {
		h.respondVolumeError(c, err)
		return
	}
	ok(c, dto)
}

// removeVolume 删除数据卷；name 与 force 均经查询参数传递。
func (h *Handler) removeVolume(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	name := c.Query("name")
	if name == "" {
		fail(c, http.StatusBadRequest, "数据卷名称不能为空")
		return
	}
	// force 缺省 false；显式传 "true"/"1" 才视为强制删除，其余值按 false 处理。
	force, _ := strconv.ParseBool(c.DefaultQuery("force", "false"))
	if err := h.svc.RemoveVolume(c.Request.Context(), n, name, force); err != nil {
		h.respondVolumeError(c, err)
		return
	}
	ok(c, gin.H{"name": name, "removed": true})
}

// respondVolumeError 把数据卷错误映射为合适的 HTTP 状态：
// 入参缺失 400；引用冲突 409；daemon 交互类错误统一 502。
func (h *Handler) respondVolumeError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrVolumeNameRequired):
		failErr(c, http.StatusBadRequest, err)
	case errors.Is(err, service.ErrVolumeInUse):
		failErr(c, http.StatusConflict, err)
	default:
		failErr(c, http.StatusBadGateway, err)
	}
}
