package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/auth"
	"github.com/kouleen/dock-hive/internal/service"
)

// gin.Context 键名集中定义，避免各 handler 手写字符串拼写漂移。
const (
	ctxSessionKey = "dh.session"
	ctxPermsKey   = "dh.permissions"
	ctxRoleKey    = "dh.role_code"
	ctxScopeKey   = "dh.node_scope"
)

// extractToken 同时支持 Authorization Bearer 头与 access_token 查询参数：
// EventSource 无法自定义请求头，SSE/日志流依赖 query 通道携带 token。
func extractToken(c *gin.Context) string {
	header := c.GetHeader("Authorization")
	if strings.HasPrefix(header, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	}
	return strings.TrimSpace(c.Query("access_token"))
}

// requireAuth 校验会话并把身份/权限注入请求上下文；失败统一 401。
func (h *Handler) requireAuth(c *gin.Context) {
	token := extractToken(c)
	if token == "" {
		fail(c, http.StatusUnauthorized, "未登录或登录已失效")
		c.Abort()
		return
	}
	sess, ok := h.svc.Authenticate(token)
	if !ok {
		fail(c, http.StatusUnauthorized, "登录已失效，请重新登录")
		c.Abort()
		return
	}
	roleCode, perms, err := h.svc.AuthContext(sess)
	if err != nil {
		fail(c, http.StatusUnauthorized, "账号不可用，请重新登录")
		c.Abort()
		return
	}
	c.Set(ctxSessionKey, sess)
	c.Set(ctxPermsKey, perms)
	c.Set(ctxRoleKey, roleCode)
	// 同步写入标准 context，供 service 层提取 Actor 落审计。
	c.Request = c.Request.WithContext(service.ContextWithSession(c.Request.Context(), sess))
	c.Next()
}

// requirePermission 路由级权限点守卫；前端隐藏按钮只是体验，缺权限直接调接口一律 403。
func (h *Handler) requirePermission(p auth.Permission) gin.HandlerFunc {
	need := string(p)
	return func(c *gin.Context) {
		for _, owned := range c.GetStringSlice(ctxPermsKey) {
			if owned == need {
				c.Next()
				return
			}
		}
		fail(c, http.StatusForbidden, "无权限执行该操作：缺少 "+need)
		c.Abort()
	}
}

// currentSession 取出鉴权中间件注入的会话。
func (h *Handler) currentSession(c *gin.Context) (service.Session, bool) {
	v, ok := c.Get(ctxSessionKey)
	if !ok {
		return service.Session{}, false
	}
	sess, ok := v.(service.Session)
	return sess, ok
}

// isAdmin 判断当前请求用户是否内置 admin。
func (h *Handler) isAdmin(c *gin.Context) bool {
	return c.GetString(ctxRoleKey) == "admin"
}

// currentScope 懒加载并缓存当前用户的节点可见范围，供 loadNode/列表/SSE 复用。
func (h *Handler) currentScope(c *gin.Context) (*service.NodeScope, bool) {
	if cached, ok := c.Get(ctxScopeKey); ok {
		if scope, ok := cached.(*service.NodeScope); ok {
			return scope, true
		}
	}
	sess, ok := h.currentSession(c)
	if !ok {
		fail(c, http.StatusUnauthorized, "登录已失效，请重新登录")
		return nil, false
	}
	scope, err := h.svc.ResolveNodeScope(sess)
	if err != nil {
		failErr(c, http.StatusInternalServerError, err)
		return nil, false
	}
	c.Set(ctxScopeKey, scope)
	return scope, true
}
