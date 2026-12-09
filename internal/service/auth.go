package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/mail"
	"strings"
	"time"

	"github.com/kouleen/dock-hive/internal/auth"
	"github.com/kouleen/dock-hive/internal/model"
	"gorm.io/gorm"
)

// 验证码与会话节奏常量；注册链路统一口径，避免魔法数字散落。
const (
	verifyCodeTTL     = 10 * time.Minute
	resendInterval    = 60 * time.Second
	verifyCodeDigits  = 6
	sessionTokenBytes = 32
	actorSystem       = "system"
)

// 认证链路的业务错误，handler 据此映射 400/401，文案可直接面向用户。
var (
	ErrInvalidEmail       = errors.New("邮箱格式不正确")
	ErrWeakPassword       = errors.New("密码长度至少 8 位")
	ErrEmailExists        = errors.New("该邮箱已注册")
	ErrInvalidCredentials = errors.New("邮箱或密码错误")
	ErrUserDisabled       = errors.New("账号已被停用，请联系管理员")
	ErrVerifyCodeWrong    = errors.New("验证码错误或已过期")
	ErrResendTooFrequent  = errors.New("验证码发送过于频繁，请 60 秒后重试")
)

// codeSender 抽象发信能力，生产用 auth.Mailer，测试可替换为内存假实现。
type codeSender interface {
	SendVerifyCode(to, code string) error
	Configured() bool
}

// Session 内存会话载荷，只存身份不存权限：权限每次请求按角色实时解析，
// 使角色权限调整对下一次请求立即生效。
type Session struct {
	Token       string `json:"token"`
	UserID      uint   `json:"user_id"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
}

// sessionCtxKey 会话在 context 中的私有键类型，避免与其他包键冲突。
type sessionCtxKey struct{}

// ContextWithSession 返回携带会话的上下文。
func ContextWithSession(ctx context.Context, sess Session) context.Context {
	return context.WithValue(ctx, sessionCtxKey{}, sess)
}

// SessionFromContext 取出鉴权中间件注入的会话；不存在时 ok=false。
func SessionFromContext(ctx context.Context) (Session, bool) {
	sess, ok := ctx.Value(sessionCtxKey{}).(Session)
	return sess, ok
}

// ActorFromContext 返回当前操作人邮箱；无会话（系统动作）时回退 system。
func ActorFromContext(ctx context.Context) string {
	if sess, ok := SessionFromContext(ctx); ok && sess.Email != "" {
		return sess.Email
	}
	return actorSystem
}

// SendCodeInput 发送验证码请求体。
type SendCodeInput struct {
	Email string `json:"email"`
}

// RegisterInput 注册请求体；请求 DTO 与持久化模型分离。
type RegisterInput struct {
	Email       string `json:"email"`
	Password    string `json:"password"`
	DisplayName string `json:"display_name"`
	Code        string `json:"code"`
}

// LoginInput 登录请求体。
type LoginInput struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// UserDTO 用户对外视图，绝不包含密码哈希。
type UserDTO struct {
	ID          uint      `json:"id"`
	Email       string    `json:"email"`
	DisplayName string    `json:"display_name"`
	RoleID      uint      `json:"role_id"`
	RoleCode    string    `json:"role_code"`
	RoleName    string    `json:"role_name"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
}

// AuthResult 登录/注册成功响应：token + 用户信息 + 权限点数组（前端权限唯一可信来源）。
type AuthResult struct {
	Token       string   `json:"token"`
	User        UserDTO  `json:"user"`
	Permissions []string `json:"permissions"`
}

// SendVerifyCode 校验邮箱与节流后生成 6 位数字验证码，写入内存缓存并发信。
func (s *Service) SendVerifyCode(_ context.Context, email string) error {
	normalized, err := normalizeEmail(email)
	if err != nil {
		return err
	}
	if !s.mailer.Configured() {
		return auth.ErrSMTPNotConfigured
	}
	if _, ok := s.resendGuard.Get(normalized); ok {
		return ErrResendTooFrequent
	}
	code, err := generateVerifyCode()
	if err != nil {
		return err
	}
	if err := s.mailer.SendVerifyCode(normalized, code); err != nil {
		return fmt.Errorf("验证码邮件发送失败: %w", err)
	}
	s.verifyCodes.Set(normalized, code, verifyCodeTTL)
	s.resendGuard.Set(normalized, struct{}{}, resendInterval)
	return nil
}

// Register 核验验证码后创建用户；首位注册用户获 admin 角色，其后默认 operator。
func (s *Service) Register(ctx context.Context, in RegisterInput) (*AuthResult, error) {
	email, err := normalizeEmail(in.Email)
	if err != nil {
		return nil, err
	}
	if len(in.Password) < auth.MinPasswordLength {
		return nil, ErrWeakPassword
	}
	stored, ok := s.verifyCodes.Get(email)
	if !ok || stored != strings.TrimSpace(in.Code) {
		return nil, ErrVerifyCodeWrong
	}

	var existing int64
	if err := s.store.DB.Model(&model.User{}).Where("email = ?", email).Count(&existing).Error; err != nil {
		return nil, err
	}
	if existing > 0 {
		return nil, ErrEmailExists
	}

	roleCode := model.RoleOperator
	var userCount int64
	if err := s.store.DB.Model(&model.User{}).Count(&userCount).Error; err != nil {
		return nil, err
	}
	if userCount == 0 {
		roleCode = model.RoleAdmin
	}
	var role model.Role
	if err := s.store.DB.Where("code = ?", roleCode).First(&role).Error; err != nil {
		return nil, fmt.Errorf("默认角色缺失: %w", err)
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
		RoleID:       role.ID,
		Status:       model.UserStatusEnabled,
	}
	if err := s.store.DB.Create(&user).Error; err != nil {
		return nil, err
	}
	// 验证码一次性消费，防止同码重复注册。
	s.verifyCodes.Delete(email)
	s.resendGuard.Delete(email)

	sess := s.createSession(user)
	return s.buildAuthResult(ctx, user, sess)
}

// Login 校验密码并创建内存会话；账号不存在与密码错误返回同一文案，避免枚举账号。
func (s *Service) Login(ctx context.Context, in LoginInput) (*AuthResult, error) {
	email, err := normalizeEmail(in.Email)
	if err != nil {
		// 邮箱格式非法时同样给出统一凭证错误，不暴露校验细节。
		return nil, ErrInvalidCredentials
	}
	var user model.User
	if err := s.store.DB.Where("email = ?", email).First(&user).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrInvalidCredentials
		}
		return nil, err
	}
	if !auth.CheckPassword(user.PasswordHash, in.Password) {
		return nil, ErrInvalidCredentials
	}
	if user.Status != model.UserStatusEnabled {
		return nil, ErrUserDisabled
	}
	sess := s.createSession(user)
	return s.buildAuthResult(ctx, user, sess)
}

// Logout 删除会话；幂等，token 不存在时为空操作。
func (s *Service) Logout(token string) {
	s.sessions.Delete(token)
}

// Authenticate 供鉴权中间件调用：命中且未过期返回会话。
func (s *Service) Authenticate(token string) (Session, bool) {
	return s.sessions.Get(token)
}

// CurrentUser 返回会话对应用户的最新信息与实时权限点。
func (s *Service) CurrentUser(ctx context.Context, sess Session) (*AuthResult, error) {
	var user model.User
	if err := s.store.DB.First(&user, sess.UserID).Error; err != nil {
		return nil, err
	}
	if user.Status != model.UserStatusEnabled {
		s.sessions.Delete(sess.Token)
		return nil, ErrUserDisabled
	}
	return s.buildAuthResult(ctx, user, sess)
}

// createSession 生成随机 token 并按配置 TTL 写入内存会话。
func (s *Service) createSession(user model.User) Session {
	token := randomToken()
	sess := Session{
		Token:       token,
		UserID:      user.ID,
		Email:       user.Email,
		DisplayName: user.DisplayName,
	}
	s.sessions.Set(token, sess, s.cfg.SessionTTL)
	return sess
}

// buildAuthResult 组装用户 DTO 与角色权限点。
func (s *Service) buildAuthResult(_ context.Context, user model.User, sess Session) (*AuthResult, error) {
	dto, err := s.toUserDTO(user)
	if err != nil {
		return nil, err
	}
	perms, err := s.PermissionsForRole(user.RoleID)
	if err != nil {
		return nil, err
	}
	return &AuthResult{Token: sess.Token, User: dto, Permissions: perms}, nil
}

// PermissionsForRole 读取角色并解析权限点 JSON；每次请求实时调用，权限改完即生效。
func (s *Service) PermissionsForRole(roleID uint) ([]string, error) {
	var role model.Role
	if err := s.store.DB.First(&role, roleID).Error; err != nil {
		return nil, err
	}
	var perms []string
	if err := json.Unmarshal([]byte(role.Permissions), &perms); err != nil {
		return nil, fmt.Errorf("角色 %s 权限数据非法: %w", role.Code, err)
	}
	return perms, nil
}

// RoleCodeByID 返回角色码，鉴权中间件用它识别 admin 绕过节点隔离。
func (s *Service) RoleCodeByID(roleID uint) (string, error) {
	var role model.Role
	if err := s.store.DB.Select("code").First(&role, roleID).Error; err != nil {
		return "", err
	}
	return role.Code, nil
}

// AuthContext 返回会话用户的角色码与实时权限点，鉴权中间件每个请求调用一次；
// 用户被删除/停用后会话不再可用，由调用方按 401 处理。
func (s *Service) AuthContext(sess Session) (roleCode string, permissions []string, err error) {
	var user model.User
	if err := s.store.DB.First(&user, sess.UserID).Error; err != nil {
		return "", nil, err
	}
	if user.Status != model.UserStatusEnabled {
		s.sessions.Delete(sess.Token)
		return "", nil, ErrUserDisabled
	}
	perms, err := s.PermissionsForRole(user.RoleID)
	if err != nil {
		return "", nil, err
	}
	code, err := s.RoleCodeByID(user.RoleID)
	if err != nil {
		return "", nil, err
	}
	return code, perms, nil
}

// toUserDTO 拼装带角色信息的用户视图。
func (s *Service) toUserDTO(user model.User) (UserDTO, error) {
	var role model.Role
	if err := s.store.DB.First(&role, user.RoleID).Error; err != nil {
		return UserDTO{}, err
	}
	return UserDTO{
		ID:          user.ID,
		Email:       user.Email,
		DisplayName: user.DisplayName,
		RoleID:      user.RoleID,
		RoleCode:    role.Code,
		RoleName:    role.Name,
		Status:      user.Status,
		CreatedAt:   user.CreatedAt,
	}, nil
}

// normalizeEmail 统一小写并校验格式，作为登录账号的唯一规范形式。
func normalizeEmail(raw string) (string, error) {
	email := strings.ToLower(strings.TrimSpace(raw))
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || !strings.Contains(email, "@") {
		return "", ErrInvalidEmail
	}
	return email, nil
}

// generateVerifyCode 用 crypto/rand 生成 6 位数字验证码，杜绝 math/rand 可预测性。
func generateVerifyCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%0*d", verifyCodeDigits, n.Int64()), nil
}

// randomToken 生成 32 字节随机十六进制 token。
func randomToken() string {
	b := make([]byte, sessionTokenBytes)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand 失败意味着系统熵源异常，此时无法安全发 token，直接 panic 暴露故障。
		panic(fmt.Errorf("生成会话 token 失败: %w", err))
	}
	return hex.EncodeToString(b)
}
