package api

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/model"
)

// parseNodeID 解析路径中的节点 ID。
func parseNodeID(c *gin.Context) (uint, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		fail(c, http.StatusBadRequest, "节点 ID 非法")
		return 0, false
	}
	return uint(id), true
}

// loadNode 加载节点，失败时已写好响应。
func (h *Handler) loadNode(c *gin.Context) (*model.Node, bool) {
	id, ok := parseNodeID(c)
	if !ok {
		return nil, false
	}
	n, err := h.svc.GetNode(id)
	if err != nil {
		fail(c, http.StatusNotFound, "节点不存在")
		return nil, false
	}
	return n, true
}

func (h *Handler) listNodes(c *gin.Context) {
	nodes, err := h.svc.ListNodes()
	if err != nil {
		failErr(c, http.StatusInternalServerError, err)
		return
	}
	ok(c, nodes)
}

func (h *Handler) listGroups(c *gin.Context) {
	groups, err := h.svc.ListGroups()
	if err != nil {
		failErr(c, http.StatusInternalServerError, err)
		return
	}
	ok(c, groups)
}

func (h *Handler) createNode(c *gin.Context) {
	var in model.NodeInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	n := in.ToModel()
	if err := h.svc.CreateNode(c.Request.Context(), &n); err != nil {
		failErr(c, http.StatusBadRequest, err)
		return
	}
	ok(c, n.ToView())
}

func (h *Handler) updateNode(c *gin.Context) {
	id, okID := parseNodeID(c)
	if !okID {
		return
	}
	var in model.NodeInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	patch := in.ToModel()
	if err := h.svc.UpdateNode(c.Request.Context(), id, &patch); err != nil {
		failErr(c, http.StatusBadRequest, err)
		return
	}
	updated, err := h.svc.GetNode(id)
	if err != nil {
		failErr(c, http.StatusInternalServerError, err)
		return
	}
	ok(c, updated.ToView())
}

func (h *Handler) deleteNode(c *gin.Context) {
	id, okID := parseNodeID(c)
	if !okID {
		return
	}
	if err := h.svc.DeleteNode(id); err != nil {
		failErr(c, http.StatusBadRequest, err)
		return
	}
	ok(c, gin.H{"id": id})
}

// testNode 测试表单中的未保存配置。
func (h *Handler) testNode(c *gin.Context) {
	var in model.NodeInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	n := in.ToModel()
	result, err := h.svc.TestNode(c.Request.Context(), &n)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, result)
}

// testSavedNode 对已保存节点重新测试。
func (h *Handler) testSavedNode(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	result, err := h.svc.TestNode(c.Request.Context(), n)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, result)
}

func (h *Handler) nodeDetail(c *gin.Context) {
	id, okID := parseNodeID(c)
	if !okID {
		return
	}
	detail, err := h.svc.HostDetail(c.Request.Context(), id)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, detail)
}

func (h *Handler) nodeStats(c *gin.Context) {
	id, okID := parseNodeID(c)
	if !okID {
		return
	}
	stats, err := h.svc.NodeStats(c.Request.Context(), id)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, stats)
}
