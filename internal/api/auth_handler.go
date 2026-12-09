package api

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/auth"
	"github.com/kouleen/dock-hive/internal/service"
)

// sendCode 发送注册邮箱验证码（公开接口）。
func (h *Handler) sendCode(c *gin.Context) {
	var in service.SendCodeInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	if err := h.svc.SendVerifyCode(c.Request.Context(), in.Email); err != nil {
		h.respondAuthError(c, err)
		return
	}
	ok(c, gin.H{"sent": true})
}

// register 邮箱验证码注册（公开接口），成功即建立会话返回 token。
func (h *Handler) register(c *gin.Context) {
	var in service.RegisterInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	res, err := h.svc.Register(c.Request.Context(), in)
	if err != nil {
		h.respondAuthError(c, err)
		return
	}
	ok(c, res)
}

// login 邮箱密码登录（公开接口）。
func (h *Handler) login(c *gin.Context) {
	var in service.LoginInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	res, err := h.svc.Login(c.Request.Context(), in)
	if err != nil {
		h.respondAuthError(c, err)
		return
	}
	ok(c, res)
}

// logout 销毁当前 token 会话。
func (h *Handler) logout(c *gin.Context) {
	if token := extractToken(c); token != "" {
		h.svc.Logout(token)
	}
	ok(c, gin.H{"logged_out": true})
}

// me 返回当前用户与权限点，前端启动时调用并作为权限唯一可信来源。
func (h *Handler) me(c *gin.Context) {
	sess, exists := h.currentSession(c)
	if !exists {
		fail(c, http.StatusUnauthorized, "登录已失效")
		return
	}
	res, err := h.svc.CurrentUser(c.Request.Context(), sess)
	if err != nil {
		h.respondAuthError(c, err)
		return
	}
	ok(c, res)
}

// respondAuthError 把认证业务错误映射为合适的 HTTP 状态：
// 凭证类问题统一 401，输入校验/节流类 400，SMTP 未配置 503。
func (h *Handler) respondAuthError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, auth.ErrSMTPNotConfigured):
		failErr(c, http.StatusServiceUnavailable, err)
	case errors.Is(err, service.ErrInvalidCredentials),
		errors.Is(err, service.ErrUserDisabled),
		errors.Is(err, service.ErrVerifyCodeWrong):
		failErr(c, http.StatusUnauthorized, err)
	default:
		failErr(c, http.StatusBadRequest, err)
	}
}
