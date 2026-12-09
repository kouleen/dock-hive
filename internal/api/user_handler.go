package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/auth"
	"github.com/kouleen/dock-hive/internal/service"
)

// listUsers 用户列表（user:manage 守卫在路由注册处）。
func (h *Handler) listUsers(c *gin.Context) {
	users, err := h.svc.ListUsers(c.Request.Context())
	if err != nil {
		failErr(c, http.StatusInternalServerError, err)
		return
	}
	ok(c, users)
}

// createUser 管理员免验证码创建用户。
func (h *Handler) createUser(c *gin.Context) {
	var in service.CreateUserInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	user, err := h.svc.CreateUser(c.Request.Context(), in)
	if err != nil {
		h.respondUserError(c, err)
		return
	}
	ok(c, user)
}

// updateUser 修改展示名/角色/启停状态。
func (h *Handler) updateUser(c *gin.Context) {
	id, err := parseIDParam(c, "id")
	if err != nil {
		return
	}
	var in service.UpdateUserInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	user, err := h.svc.UpdateUser(c.Request.Context(), id, in)
	if err != nil {
		h.respondUserError(c, err)
		return
	}
	ok(c, user)
}

// resetUserPassword 管理员重置用户密码。
func (h *Handler) resetUserPassword(c *gin.Context) {
	id, err := parseIDParam(c, "id")
	if err != nil {
		return
	}
	var in service.ResetPasswordInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	if err := h.svc.ResetPassword(c.Request.Context(), id, in); err != nil {
		h.respondUserError(c, err)
		return
	}
	ok(c, gin.H{"id": id, "reset": true})
}

// deleteUser 删除用户；自删在服务层拒绝。
func (h *Handler) deleteUser(c *gin.Context) {
	id, err := parseIDParam(c, "id")
	if err != nil {
		return
	}
	if err := h.svc.DeleteUser(c.Request.Context(), id); err != nil {
		h.respondUserError(c, err)
		return
	}
	ok(c, gin.H{"id": id})
}

// listUserNodes 返回用户追加授权节点，供编辑弹窗回填。
func (h *Handler) listUserNodes(c *gin.Context) {
	id, err := parseIDParam(c, "id")
	if err != nil {
		return
	}
	ids, err := h.svc.UserNodeIDs(c.Request.Context(), id)
	if err != nil {
		failErr(c, http.StatusInternalServerError, err)
		return
	}
	ok(c, gin.H{"node_ids": ids})
}

// setUserNodes 全量覆盖用户追加授权节点。
func (h *Handler) setUserNodes(c *gin.Context) {
	id, err := parseIDParam(c, "id")
	if err != nil {
		return
	}
	var in service.NodeGrantInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	if err := h.svc.SetUserNodes(c.Request.Context(), id, in); err != nil {
		h.respondUserError(c, err)
		return
	}
	ok(c, gin.H{"id": id, "node_ids": dedupeUint(in.NodeIDs)})
}

// listRoles 角色列表，含各角色权限点数组。
func (h *Handler) listRoles(c *gin.Context) {
	roles, err := h.svc.ListRoles(c.Request.Context())
	if err != nil {
		failErr(c, http.StatusInternalServerError, err)
		return
	}
	ok(c, roles)
}

// permissionCatalog 返回权限点分组目录与中文标签，前端渲染角色勾选树的唯一来源。
func (h *Handler) permissionCatalog(c *gin.Context) {
	ok(c, gin.H{
		"groups": auth.PermissionCatalog(),
		"labels": auth.PermissionLabels(),
	})
}

// updateRolePermissions 全量覆盖角色权限集合。
func (h *Handler) updateRolePermissions(c *gin.Context) {
	id, err := parseIDParam(c, "id")
	if err != nil {
		return
	}
	var in service.UpdateRolePermissionsInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	role, err := h.svc.UpdateRolePermissions(c.Request.Context(), id, in)
	if err != nil {
		h.respondUserError(c, err)
		return
	}
	ok(c, role)
}

// listRoleNodes 返回角色授权节点。
func (h *Handler) listRoleNodes(c *gin.Context) {
	id, err := parseIDParam(c, "id")
	if err != nil {
		return
	}
	ids, err := h.svc.RoleNodeIDs(c.Request.Context(), id)
	if err != nil {
		failErr(c, http.StatusInternalServerError, err)
		return
	}
	ok(c, gin.H{"node_ids": ids})
}

// setRoleNodes 全量覆盖角色授权节点。
func (h *Handler) setRoleNodes(c *gin.Context) {
	id, err := parseIDParam(c, "id")
	if err != nil {
		return
	}
	var in service.NodeGrantInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	if err := h.svc.SetRoleNodes(c.Request.Context(), id, in); err != nil {
		h.respondUserError(c, err)
		return
	}
	ok(c, gin.H{"id": id, "node_ids": dedupeUint(in.NodeIDs)})
}

// transferNodeOwner 管理员转移节点 owner；双重保险要求 admin 身份。
func (h *Handler) transferNodeOwner(c *gin.Context) {
	if !h.isAdmin(c) {
		fail(c, http.StatusForbidden, "仅管理员可转移节点归属人")
		return
	}
	nodeID, err := parseIDParam(c, "id")
	if err != nil {
		return
	}
	var in service.TransferOwnerInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return
	}
	if err := h.svc.TransferNodeOwner(c.Request.Context(), nodeID, in.UserID); err != nil {
		h.respondUserError(c, err)
		return
	}
	ok(c, gin.H{"node_id": nodeID, "created_by": in.UserID})
}

// parseIDParam 解析无符号整型路径参数，失败时已写好 400 响应。
func parseIDParam(c *gin.Context, key string) (uint, error) {
	raw := c.Param(key)
	id, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || id == 0 {
		fail(c, http.StatusBadRequest, "非法 ID: "+raw)
		return 0, errInvalidID
	}
	return uint(id), nil
}

// errInvalidID 仅作哨兵返回值，响应已在 parseIDParam 内写完。
var errInvalidID = errors.New("invalid id")

// respondUserError 把用户/角色管理错误映射为合适的 HTTP 状态。
func (h *Handler) respondUserError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrUserNotFound),
		errors.Is(err, service.ErrRoleNotFound),
		errors.Is(err, service.ErrNodeNotFound):
		failErr(c, http.StatusNotFound, err)
	case errors.Is(err, service.ErrSelfMutation):
		failErr(c, http.StatusBadRequest, err)
	default:
		failErr(c, http.StatusBadRequest, err)
	}
}

// dedupeUint 响应前去重，保持与服务层归一化口径一致。
func dedupeUint(ids []uint) []uint {
	seen := make(map[uint]struct{}, len(ids))
	out := make([]uint, 0, len(ids))
	for _, id := range ids {
		if id == 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}
