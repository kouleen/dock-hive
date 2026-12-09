package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/kouleen/dock-hive/internal/auth"
	"github.com/kouleen/dock-hive/internal/model"
)

// 用户/角色管理的业务错误，handler 统一映射为 400/404/403。
var (
	ErrSelfMutation = errors.New("不能对自己执行该操作")
	ErrUserNotFound = errors.New("用户不存在")
	ErrRoleNotFound = errors.New("角色不存在")
	ErrNodeNotFound = errors.New("节点不存在")
)

// CreateUserInput 管理员直接建用户，免邮箱验证码；请求 DTO 与持久化模型分离。
type CreateUserInput struct {
	Email       string `json:"email"`
	Password    string `json:"password"`
	DisplayName string `json:"display_name"`
	RoleID      uint   `json:"role_id"`
}

// UpdateUserInput 修改用户资料；只允许调整展示名、角色与启停状态。
type UpdateUserInput struct {
	DisplayName string `json:"display_name"`
	RoleID      uint   `json:"role_id"`
	Status      string `json:"status"`
}

// ResetPasswordInput 管理员重置密码。
type ResetPasswordInput struct {
	Password string `json:"password"`
}

// UpdateRolePermissionsInput 全量覆盖角色权限点集合。
type UpdateRolePermissionsInput struct {
	Permissions []string `json:"permissions"`
}

// NodeGrantInput 节点授权全量覆盖入参，角色/用户两套接口共用。
type NodeGrantInput struct {
	NodeIDs []uint `json:"node_ids"`
}

// TransferOwnerInput 管理员转移节点 owner。
type TransferOwnerInput struct {
	UserID uint `json:"user_id"`
}

// RoleDTO 角色对外视图，权限点以数组下发供前端渲染勾选树。
type RoleDTO struct {
	ID          uint      `json:"id"`
	Code        string    `json:"code"`
	Name        string    `json:"name"`
	BuiltIn     bool      `json:"built_in"`
	Permissions []string  `json:"permissions"`
	CreatedAt   time.Time `json:"created_at"`
}

// ListUsers 返回全部用户（仅 user:manage 可调用，handler 已做权限守卫）。
func (s *Service) ListUsers(_ context.Context) ([]UserDTO, error) {
	var users []model.User
	if err := s.store.DB.Order("id asc").Find(&users).Error; err != nil {
		return nil, err
	}
	out := make([]UserDTO, 0, len(users))
	for _, u := range users {
		dto, err := s.toUserDTO(u)
		if err != nil {
			return nil, err
		}
		out = append(out, dto)
	}
	return out, nil
}

// CreateUser 管理员免验证码建用户；邮箱唯一、密码强度与角色存在性均校验。
func (s *Service) CreateUser(ctx context.Context, in CreateUserInput) (*UserDTO, error) {
	email, err := normalizeEmail(in.Email)
	if err != nil {
		return nil, err
	}
	if len(in.Password) < auth.MinPasswordLength {
		return nil, ErrWeakPassword
	}
	if err := s.assertRoleExists(in.RoleID); err != nil {
		return nil, err
	}
	var count int64
	if err := s.store.DB.Model(&model.User{}).Where("email = ?", email).Count(&count).Error; err != nil {
		return nil, err
	}
	if count > 0 {
		return nil, ErrEmailExists
	}
	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		return nil, err
	}
	displayName := strings.TrimSpace(in.DisplayName)
	if displayName == "" {
		displayName = email[:strings.Index(email, "@")]
	}
	user := model.User{
		Email:        email,
		PasswordHash: hash,
		DisplayName:  displayName,
		RoleID:       in.RoleID,
		Status:       model.UserStatusEnabled,
	}
	if err := s.store.DB.Create(&user).Error; err != nil {
		return nil, err
	}
	dto, err := s.toUserDTO(user)
	if err != nil {
		return nil, err
	}
	s.recordAudit(ctx, 0, "", model.ResourceUser, email, "user.create",
		fmt.Sprintf("role_id=%d", in.RoleID), nil)
	return &dto, nil
}

// UpdateUser 修改展示名/角色/状态；停用自己被拒绝，防止管理员自锁无人可管。
func (s *Service) UpdateUser(ctx context.Context, id uint, in UpdateUserInput) (*UserDTO, error) {
	var user model.User
	if err := s.store.DB.First(&user, id).Error; err != nil {
		return nil, ErrUserNotFound
	}
	if err := s.assertRoleExists(in.RoleID); err != nil {
		return nil, err
	}
	if in.Status != model.UserStatusEnabled && in.Status != model.UserStatusDisabled {
		return nil, fmt.Errorf("非法用户状态: %q", in.Status)
	}
	if sess, ok := SessionFromContext(ctx); ok && sess.UserID == id && in.Status == model.UserStatusDisabled {
		return nil, ErrSelfMutation
	}

	user.DisplayName = strings.TrimSpace(in.DisplayName)
	user.RoleID = in.RoleID
	user.Status = in.Status
	if err := s.store.DB.Save(&user).Error; err != nil {
		return nil, err
	}
	dto, err := s.toUserDTO(user)
	if err != nil {
		return nil, err
	}
	s.recordAudit(ctx, 0, "", model.ResourceUser, user.Email, "user.update",
		fmt.Sprintf("role_id=%d status=%s", in.RoleID, in.Status), nil)
	return &dto, nil
}

// ResetPassword 管理员重置指定用户密码，强度规则与注册一致。
func (s *Service) ResetPassword(ctx context.Context, id uint, in ResetPasswordInput) error {
	var user model.User
	if err := s.store.DB.First(&user, id).Error; err != nil {
		return ErrUserNotFound
	}
	if len(in.Password) < auth.MinPasswordLength {
		return ErrWeakPassword
	}
	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		return err
	}
	if err := s.store.DB.Model(&user).Update("password_hash", hash).Error; err != nil {
		return err
	}
	s.recordAudit(ctx, 0, "", model.ResourceUser, user.Email, "user.reset_password", "", nil)
	return nil
}

// DeleteUser 删除用户；禁止自删，并清理其追加节点授权残表。
// 其名下节点保留（created_by 不变），成为无主可见性收窄为仅 admin 的节点。
func (s *Service) DeleteUser(ctx context.Context, id uint) error {
	var user model.User
	if err := s.store.DB.First(&user, id).Error; err != nil {
		return ErrUserNotFound
	}
	if sess, ok := SessionFromContext(ctx); ok && sess.UserID == id {
		return ErrSelfMutation
	}
	return s.store.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Delete(&model.User{}, id).Error; err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", id).Delete(&model.UserNode{}).Error; err != nil {
			return err
		}
		s.recordAudit(ctx, 0, "", model.ResourceUser, user.Email, "user.delete", "", nil)
		return nil
	})
}

// ListRoles 返回全部角色及权限点数组。
func (s *Service) ListRoles(_ context.Context) ([]RoleDTO, error) {
	var roles []model.Role
	if err := s.store.DB.Order("id asc").Find(&roles).Error; err != nil {
		return nil, err
	}
	out := make([]RoleDTO, 0, len(roles))
	for _, r := range roles {
		dto, err := s.toRoleDTO(r)
		if err != nil {
			return nil, err
		}
		out = append(out, dto)
	}
	return out, nil
}

// UpdateRolePermissions 全量覆盖角色权限；每个权限点必须在目录内，杜绝脏值。
// 内置角色允许调整权限（完整可配置 RBAC 的既定决策），仅禁止删除角色本身。
func (s *Service) UpdateRolePermissions(ctx context.Context, roleID uint, in UpdateRolePermissionsInput) (*RoleDTO, error) {
	var role model.Role
	if err := s.store.DB.First(&role, roleID).Error; err != nil {
		return nil, ErrRoleNotFound
	}
	seen := make(map[string]struct{}, len(in.Permissions))
	cleaned := make([]string, 0, len(in.Permissions))
	for _, raw := range in.Permissions {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if !auth.IsValidPermission(auth.Permission(p)) {
			return nil, fmt.Errorf("非法权限点: %q", p)
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		cleaned = append(cleaned, p)
	}
	raw, err := json.Marshal(cleaned)
	if err != nil {
		return nil, err
	}
	role.Permissions = string(raw)
	if err := s.store.DB.Save(&role).Error; err != nil {
		return nil, err
	}
	dto, err := s.toRoleDTO(role)
	if err != nil {
		return nil, err
	}
	s.recordAudit(ctx, 0, "", model.ResourceRole, role.Code, "role.update_permissions",
		fmt.Sprintf("permissions=%v", cleaned), nil)
	return &dto, nil
}

// SetRoleNodes 全量覆盖角色的节点授权；先校验全部节点存在，事务内先删后建。
func (s *Service) SetRoleNodes(ctx context.Context, roleID uint, in NodeGrantInput) error {
	var role model.Role
	if err := s.store.DB.First(&role, roleID).Error; err != nil {
		return ErrRoleNotFound
	}
	ids := dedupeIDs(in.NodeIDs)
	if err := s.assertNodesExist(ids); err != nil {
		return err
	}
	err := s.store.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("role_id = ?", roleID).Delete(&model.RoleNode{}).Error; err != nil {
			return err
		}
		for _, id := range ids {
			if err := tx.Create(&model.RoleNode{RoleID: roleID, NodeID: id}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.recordAudit(ctx, 0, "", model.ResourceRole, role.Code, "role.set_nodes",
		fmt.Sprintf("node_ids=%v", ids), nil)
	return nil
}

// SetUserNodes 全量覆盖用户的追加节点授权（角色继承之外的额外放开）。
func (s *Service) SetUserNodes(ctx context.Context, userID uint, in NodeGrantInput) error {
	var user model.User
	if err := s.store.DB.First(&user, userID).Error; err != nil {
		return ErrUserNotFound
	}
	ids := dedupeIDs(in.NodeIDs)
	if err := s.assertNodesExist(ids); err != nil {
		return err
	}
	err := s.store.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("user_id = ?", userID).Delete(&model.UserNode{}).Error; err != nil {
			return err
		}
		for _, id := range ids {
			if err := tx.Create(&model.UserNode{UserID: userID, NodeID: id}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.recordAudit(ctx, 0, "", model.ResourceUser, user.Email, "user.set_nodes",
		fmt.Sprintf("node_ids=%v", ids), nil)
	return nil
}

// RoleNodeIDs 返回角色当前授权节点，供编辑弹窗回填勾选。
func (s *Service) RoleNodeIDs(_ context.Context, roleID uint) ([]uint, error) {
	var ids []uint
	err := s.store.DB.Model(&model.RoleNode{}).Where("role_id = ?", roleID).
		Order("node_id asc").Pluck("node_id", &ids).Error
	return ids, err
}

// UserNodeIDs 返回用户追加授权节点，供编辑弹窗回填勾选。
func (s *Service) UserNodeIDs(_ context.Context, userID uint) ([]uint, error) {
	var ids []uint
	err := s.store.DB.Model(&model.UserNode{}).Where("user_id = ?", userID).
		Order("node_id asc").Pluck("node_id", &ids).Error
	return ids, err
}

// TransferNodeOwner 管理员转移节点 owner（created_by）；普通用户的 owner 校验在 handler 层拦截。
func (s *Service) TransferNodeOwner(ctx context.Context, nodeID, userID uint) error {
	var node model.Node
	if err := s.store.DB.First(&node, nodeID).Error; err != nil {
		return ErrNodeNotFound
	}
	var user model.User
	if err := s.store.DB.First(&user, userID).Error; err != nil {
		return ErrUserNotFound
	}
	if err := s.store.DB.Model(&node).Update("created_by", userID).Error; err != nil {
		return err
	}
	s.recordAudit(ctx, node.ID, node.Name, model.ResourceNode, node.Name, "node.transfer_owner",
		fmt.Sprintf("new_owner=%s", user.Email), nil)
	return nil
}

// assertRoleExists 校验角色存在，避免把用户挂到已删除/不存在的角色上。
func (s *Service) assertRoleExists(roleID uint) error {
	var count int64
	if err := s.store.DB.Model(&model.Role{}).Where("id = ?", roleID).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return ErrRoleNotFound
	}
	return nil
}

// assertNodesExist 校验授权节点全部存在；返回缺失 ID 便于前端定位。
func (s *Service) assertNodesExist(ids []uint) error {
	if len(ids) == 0 {
		return nil
	}
	var existing []uint
	if err := s.store.DB.Model(&model.Node{}).Where("id IN ?", ids).Pluck("id", &existing).Error; err != nil {
		return err
	}
	found := make(map[uint]struct{}, len(existing))
	for _, id := range existing {
		found[id] = struct{}{}
	}
	missing := make([]uint, 0)
	for _, id := range ids {
		if _, ok := found[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: 节点 ID %v 不存在", ErrNodeNotFound, missing)
	}
	return nil
}

// dedupeIDs 去空白、去重并保持顺序，授权入参统一归一化。
func dedupeIDs(ids []uint) []uint {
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

// toRoleDTO 解析角色权限 JSON 为数组；历史脏数据返回错误而不是静默吞掉。
func (s *Service) toRoleDTO(role model.Role) (RoleDTO, error) {
	var perms []string
	if strings.TrimSpace(role.Permissions) != "" {
		if err := json.Unmarshal([]byte(role.Permissions), &perms); err != nil {
			return RoleDTO{}, fmt.Errorf("角色 %s 权限数据非法: %w", role.Code, err)
		}
	}
	if perms == nil {
		perms = []string{}
	}
	return RoleDTO{
		ID:          role.ID,
		Code:        role.Code,
		Name:        role.Name,
		BuiltIn:     role.BuiltIn,
		Permissions: perms,
		CreatedAt:   role.CreatedAt,
	}, nil
}
