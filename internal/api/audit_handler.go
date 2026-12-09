package api

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/model"
)

// listAudit 分页查询审计日志，支持按操作人、资源类型、操作结果、节点过滤。
// 非 admin 强制叠加节点范围过滤：仅返回其 NodeScope 内节点的审计，
// NodeID=0 的用户/角色类管理审计对普通用户不可见。
func (h *Handler) listAudit(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	if page < 1 {
		page = 1
	}
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	if pageSize < 1 || pageSize > 200 {
		pageSize = 20
	}

	query := h.svc.Store().DB.Model(&model.AuditLog{})

	// 节点隔离收口：普通用户的查询被约束在 scope 节点集合内；空集合直接返回空页。
	if !h.isAdmin(c) {
		scope, valid := h.currentScope(c)
		if !valid {
			return
		}
		if len(scope.IDs) == 0 {
			ok(c, gin.H{"total": 0, "page": page, "page_size": pageSize, "items": []model.AuditLog{}})
			return
		}
		idList := make([]uint, 0, len(scope.IDs))
		for id := range scope.IDs {
			idList = append(idList, id)
		}
		query = query.Where("node_id IN ?", idList)
	}

	if actor := c.Query("actor"); actor != "" {
		query = query.Where("actor = ?", actor)
	}
	if resource := c.Query("resource_type"); resource != "" {
		query = query.Where("resource_type = ?", resource)
	}
	if status := c.Query("status"); status != "" {
		query = query.Where("status = ?", status)
	}
	if nodeID := c.Query("node_id"); nodeID != "" {
		query = query.Where("node_id = ?", nodeID)
	}
	if action := c.Query("action"); action != "" {
		query = query.Where("action = ?", action)
	}

	var total int64
	if err := query.Count(&total).Error; err != nil {
		failErr(c, http.StatusInternalServerError, err)
		return
	}

	var logs []model.AuditLog
	if err := query.Order("id desc").
		Offset((page - 1) * pageSize).
		Limit(pageSize).
		Find(&logs).Error; err != nil {
		failErr(c, http.StatusInternalServerError, err)
		return
	}
	ok(c, gin.H{
		"total":     total,
		"page":      page,
		"page_size": pageSize,
		"items":     logs,
	})
}
