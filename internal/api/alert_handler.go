package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/service"
)

// alertRuleError 统一映射规则业务错误的 HTTP 语义：
// 不存在 404、越权 403、校验类 400。
func alertRuleError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrAlertRuleNotFound), errors.Is(err, service.ErrAlertNodeNotFound):
		failErr(c, http.StatusNotFound, err)
	case errors.Is(err, service.ErrAlertRuleForbidden):
		failErr(c, http.StatusForbidden, err)
	default:
		failErr(c, http.StatusBadRequest, err)
	}
}

// listAlertRules 规则列表挂 monitor:view；非 admin 的节点过滤在 service 层完成。
func (h *Handler) listAlertRules(c *gin.Context) {
	scope, valid := h.currentScope(c)
	if !valid {
		return
	}
	rules, err := h.svc.ListAlertRules(scope)
	if err != nil {
		failErr(c, http.StatusInternalServerError, err)
		return
	}
	ok(c, rules)
}

func (h *Handler) createAlertRule(c *gin.Context) {
	sess, valid := h.currentSession(c)
	if !valid {
		return
	}
	var in model.AlertRuleInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	view, err := h.svc.CreateAlertRule(c.Request.Context(), &in, sess)
	if err != nil {
		alertRuleError(c, err)
		return
	}
	ok(c, view)
}

func (h *Handler) updateAlertRule(c *gin.Context) {
	sess, valid := h.currentSession(c)
	if !valid {
		return
	}
	id, okID := parseNodeID(c)
	if !okID {
		return
	}
	var in model.AlertRuleInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	view, err := h.svc.UpdateAlertRule(c.Request.Context(), id, &in, sess)
	if err != nil {
		alertRuleError(c, err)
		return
	}
	ok(c, view)
}

func (h *Handler) deleteAlertRule(c *gin.Context) {
	sess, valid := h.currentSession(c)
	if !valid {
		return
	}
	id, okID := parseNodeID(c)
	if !okID {
		return
	}
	if err := h.svc.DeleteAlertRule(c.Request.Context(), id, sess); err != nil {
		alertRuleError(c, err)
		return
	}
	ok(c, gin.H{"id": id})
}

// toggleAlertRule 启停开关请求体：{"enabled": true}。
func (h *Handler) toggleAlertRule(c *gin.Context) {
	sess, valid := h.currentSession(c)
	if !valid {
		return
	}
	id, okID := parseNodeID(c)
	if !okID {
		return
	}
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	view, err := h.svc.SetAlertRuleEnabled(c.Request.Context(), id, body.Enabled, sess)
	if err != nil {
		alertRuleError(c, err)
		return
	}
	ok(c, view)
}

// listAlertEvents 分页查询告警事件，支持 status/severity 过滤；
// 非 admin 的节点 scope 强制过滤在 service 层完成，空 scope 返回空页。
func (h *Handler) listAlertEvents(c *gin.Context) {
	scope, valid := h.currentScope(c)
	if !valid {
		return
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	filter := service.AlertEventFilter{
		Status:   c.Query("status"),
		Severity: c.Query("severity"),
		Page:     page,
		PageSize: pageSize,
	}
	items, total, err := h.svc.ListAlertEvents(scope, filter)
	if err != nil {
		failErr(c, http.StatusInternalServerError, err)
		return
	}
	ok(c, gin.H{
		"total":     total,
		"page":      filter.Page,
		"page_size": filter.PageSize,
		"items":     items,
	})
}
