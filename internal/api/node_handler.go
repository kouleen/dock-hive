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

// loadNode 加载节点并做节点级隔离校验，失败时已写好响应。
// 全部节点级路由的统一入口：范围外节点一律 403，不漏到任何资源处理器。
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
	scope, ok := h.currentScope(c)
	if !ok {
		return nil, false
	}
	if !scope.CanAccess(n.ID) {
		fail(c, http.StatusForbidden, "无权访问该节点")
		return nil, false
	}
	return n, true
}

// requireNodeOwner 节点注册的编辑/删除仅 admin 或 owner（created_by）可执行。
func (h *Handler) requireNodeOwner(c *gin.Context, n *model.Node) bool {
	if h.isAdmin(c) {
		return true
	}
	sess, ok := h.currentSession(c)
	if !ok || n.CreatedBy != sess.UserID {
		fail(c, http.StatusForbidden, "仅管理员或节点归属人可修改/删除该节点")
		return false
	}
	return true
}

func (h *Handler) listNodes(c *gin.Context) {
	scope, valid := h.currentScope(c)
	if !valid {
		return
	}
	nodes, err := h.svc.ListNodes(scope)
	if err != nil {
		failErr(c, http.StatusInternalServerError, err)
		return
	}
	ok(c, nodes)
}

func (h *Handler) listGroups(c *gin.Context) {
	scope, valid := h.currentScope(c)
	if !valid {
		return
	}
	groups, err := h.svc.ListGroups(scope)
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
	// 节点归属当前创建人，保证其立即可见；admin 创建的节点 owner 同样落 admin。
	if sess, ok := h.currentSession(c); ok {
		n.CreatedBy = sess.UserID
	}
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
	existing, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	if !h.requireNodeOwner(c, existing) {
		return
	}
	var in model.NodeInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	patch := in.ToModel()
	// 归属人不允许通过编辑接口转移 owner，owner 变更走管理员专用授权接口。
	patch.CreatedBy = existing.CreatedBy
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
	existing, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	if !h.requireNodeOwner(c, existing) {
		return
	}
	if err := h.svc.DeleteNode(c.Request.Context(), id); err != nil {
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
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	detail, err := h.svc.HostDetail(c.Request.Context(), n.ID)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, detail)
}

func (h *Handler) nodeStats(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	stats, err := h.svc.NodeStats(c.Request.Context(), n.ID)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, stats)
}

// samplingSnapshot 返回后台采样器内存中该节点最近一次采样（节点汇总 + 容器明细）。
// 页面初次打开先读快照即时渲染，后续由 SSE 推送增量更新，无需轮询等待。
// 尚未采到数据时各字段为 null/零时间，前端据此显示「采集中」占位。
func (h *Handler) samplingSnapshot(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	nodeStats, containerStats, sampledAt := h.svc.Snapshot(n.ID)
	ok(c, gin.H{
		"node_stats":      nodeStats,
		"container_stats": containerStats,
		"sampled_at":      sampledAt,
	})
}
