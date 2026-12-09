package service

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/store"
)

// fakeSender 记录发送的验证码，跳过真实 SMTP。
type fakeSender struct {
	codes map[string]string
}

func newFakeSender() *fakeSender { return &fakeSender{codes: make(map[string]string)} }

func (f *fakeSender) SendVerifyCode(to, code string) error {
	f.codes[to] = code
	return nil
}

func (f *fakeSender) Configured() bool { return true }

func newAuthTestService(t *testing.T) (*Service, *fakeSender) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := &config.Config{SessionTTL: time.Hour}
	svc := New(cfg, st, nil, nil)
	sender := newFakeSender()
	svc.SetMailer(sender)
	return svc, sender
}

func TestSendVerifyCodeThrottleAndWrongCode(t *testing.T) {
	svc, sender := newAuthTestService(t)
	ctx := context.Background()
	const email = "user@example.com"

	if err := svc.SendVerifyCode(ctx, email); err != nil {
		t.Fatalf("首次发送应成功: %v", err)
	}
	if err := svc.SendVerifyCode(ctx, email); err != ErrResendTooFrequent {
		t.Fatalf("60s 内重发应被节流，got %v", err)
	}
	code := sender.codes[email]
	if len(code) != 6 {
		t.Fatalf("验证码应为 6 位，got %q", code)
	}

	// 错误验证码注册被拒。
	if _, err := svc.Register(ctx, RegisterInput{Email: email, Password: "password123", Code: "000000"}); err != ErrVerifyCodeWrong {
		t.Fatalf("错误验证码应拒绝，got %v", err)
	}
}

func TestVerifyCodeExpiry(t *testing.T) {
	svc, _ := newAuthTestService(t)
	const email = "expired@example.com"
	if err := svc.SendVerifyCode(context.Background(), email); err != nil {
		t.Fatalf("发送验证码失败: %v", err)
	}
	// 直接清空缓存模拟过期。
	svc.verifyCodes.Delete(email)
	if _, err := svc.Register(context.Background(), RegisterInput{
		Email: email, Password: "password123", Code: "123456",
	}); err != ErrVerifyCodeWrong {
		t.Fatalf("过期验证码应拒绝，got %v", err)
	}
}

func TestRegisterFirstAdminThenOperator(t *testing.T) {
	svc, sender := newAuthTestService(t)
	ctx := context.Background()

	first := registerUser(t, svc, sender, "admin@example.com")
	if first.User.RoleCode != model.RoleAdmin {
		t.Fatalf("首位用户应为 admin，got %s", first.User.RoleCode)
	}
	second := registerUser(t, svc, sender, "ops@example.com")
	if second.User.RoleCode != model.RoleOperator {
		t.Fatalf("第二位用户应为 operator，got %s", second.User.RoleCode)
	}

	// 重复邮箱被拒。
	if err := svc.SendVerifyCode(ctx, "admin@example.com"); err != nil {
		t.Fatalf("重发验证码失败: %v", err)
	}
	_, err := svc.Register(ctx, RegisterInput{
		Email: "admin@example.com", Password: "password123", Code: sender.codes["admin@example.com"],
	})
	if err != ErrEmailExists {
		t.Fatalf("重复邮箱应拒绝，got %v", err)
	}
}

func TestRegisterWeakPasswordAndInvalidEmail(t *testing.T) {
	svc, sender := newAuthTestService(t)
	ctx := context.Background()
	const email = "weak@example.com"
	if err := svc.SendVerifyCode(ctx, email); err != nil {
		t.Fatalf("发送验证码失败: %v", err)
	}
	if _, err := svc.Register(ctx, RegisterInput{
		Email: email, Password: "short", Code: sender.codes[email],
	}); err != ErrWeakPassword {
		t.Fatalf("弱密码应拒绝，got %v", err)
	}
	if _, err := svc.Register(ctx, RegisterInput{
		Email: "not-an-email", Password: "password123", Code: "x",
	}); err != ErrInvalidEmail {
		t.Fatalf("非法邮箱应拒绝，got %v", err)
	}
}

func TestLoginLogoutSessionLifecycle(t *testing.T) {
	svc, sender := newAuthTestService(t)
	ctx := context.Background()
	registerUser(t, svc, sender, "login@example.com")

	// 错误密码返回统一文案。
	if _, err := svc.Login(ctx, LoginInput{Email: "login@example.com", Password: "wrong-password"}); err != ErrInvalidCredentials {
		t.Fatalf("错误密码应返回统一凭证错误，got %v", err)
	}
	// 不存在的账号返回同一文案，防止枚举。
	if _, err := svc.Login(ctx, LoginInput{Email: "nobody@example.com", Password: "password123"}); err != ErrInvalidCredentials {
		t.Fatalf("未知账号应返回统一凭证错误，got %v", err)
	}

	res, err := svc.Login(ctx, LoginInput{Email: "login@example.com", Password: "password123"})
	if err != nil {
		t.Fatalf("正确密码登录失败: %v", err)
	}
	if res.Token == "" || len(res.Permissions) == 0 {
		t.Fatal("登录响应应包含 token 与权限点")
	}
	sess, ok := svc.Authenticate(res.Token)
	if !ok || sess.Email != "login@example.com" {
		t.Fatal("会话应可被 Authenticate 命中")
	}

	svc.Logout(res.Token)
	if _, ok := svc.Authenticate(res.Token); ok {
		t.Fatal("登出后 token 应立即失效")
	}
}

func TestAuthResultNeverExposesPasswordHash(t *testing.T) {
	svc, sender := newAuthTestService(t)
	res := registerUser(t, svc, sender, "safe@example.com")
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	lower := strings.ToLower(string(raw))
	if strings.Contains(lower, "password") || strings.Contains(lower, "hash") {
		t.Fatalf("认证响应不得包含密码相关字段: %s", raw)
	}
}

func TestDisabledUserLoginRejected(t *testing.T) {
	svc, sender := newAuthTestService(t)
	ctx := context.Background()
	res := registerUser(t, svc, sender, "disabled@example.com")
	// 直接改库模拟管理员停用。
	if err := svc.store.DB.Model(&model.User{}).Where("id = ?", res.User.ID).
		Update("status", model.UserStatusDisabled).Error; err != nil {
		t.Fatalf("停用用户失败: %v", err)
	}
	if _, err := svc.Login(ctx, LoginInput{Email: "disabled@example.com", Password: "password123"}); err != ErrUserDisabled {
		t.Fatalf("停用用户登录应被拒，got %v", err)
	}
}

// registerUser 走完整「发码 → 注册」链路并返回结果。
func registerUser(t *testing.T, svc *Service, sender *fakeSender, email string) *AuthResult {
	t.Helper()
	if err := svc.SendVerifyCode(context.Background(), email); err != nil {
		t.Fatalf("发送验证码失败: %v", err)
	}
	res, err := svc.Register(context.Background(), RegisterInput{
		Email: email, Password: "password123", Code: sender.codes[email],
	})
	if err != nil {
		t.Fatalf("注册 %s 失败: %v", email, err)
	}
	return res
}
