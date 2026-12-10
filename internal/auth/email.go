package auth

import (
	"bytes"
	"errors"
	"mime"
	"mime/quotedprintable"
	"net/smtp"
	"strings"

	"github.com/kouleen/dock-hive/internal/mailtmpl"
)

// ErrSMTPNotConfigured SMTP 未配置时返回，调用方向用户暴露可读的配置指引而非静默成功。
var ErrSMTPNotConfigured = errors.New("SMTP 未配置：请设置 DOCKHIVE_SMTP_HOST/USER/PASSWORD/FROM 后再发送验证码")

// verifyCodeTTLMinutes 验证码有效期展示值，须与 service.verifyCodeTTL（10 分钟）保持一致。
const verifyCodeTTLMinutes = 10

// Mailer 基于 net/smtp 的发信器，零第三方依赖。
type Mailer struct {
	host     string
	port     string
	user     string
	password string
	from     string
}

// NewMailer 从面板配置构造发信器。
func NewMailer(host, port, user, password, from string) *Mailer {
	return &Mailer{host: host, port: port, user: user, password: password, from: from}
}

// Configured 判断 SMTP 是否可用：host 与发件地址缺一不可。
func (m *Mailer) Configured() bool {
	return m != nil && m.host != "" && m.from != ""
}

// SendVerifyCode 发送注册验证码邮件；模板集中在 internal/mailtmpl，无需外部模板文件。
func (m *Mailer) SendVerifyCode(to, code string) error {
	htmlBody := mailtmpl.VerifyCode(mailtmpl.VerifyCodeData{
		Code:    code,
		Minutes: verifyCodeTTLMinutes,
	})
	return m.SendMail([]string{to}, "DockHive 注册验证码", htmlBody)
}

// SendMail 通用 HTML 发信，供注册验证码与告警邮件等场景复用；
// SMTP 未配置时返回 ErrSMTPNotConfigured，由调用方决定降级策略。
func (m *Mailer) SendMail(to []string, subject, htmlBody string) error {
	if !m.Configured() {
		return ErrSMTPNotConfigured
	}
	if len(to) == 0 {
		return errors.New("收件人列表为空")
	}
	addr := m.host + ":" + m.port
	auth := smtp.PlainAuth("", m.user, m.password, m.host)
	return smtp.SendMail(addr, auth, m.from, to, m.buildMessage(to, subject, htmlBody))
}

// buildMessage 构造 RFC 5322 消息并抽成纯函数（不触网），便于单测断言 MIME 结构。
// 关键正确性：
//   - 头部严格 CRLF 结尾、头体之间一个空行，禁止出现 \r\r\n 这类非法行结束；
//   - 中文主题走 RFC 2047 编码，避免收件箱主题乱码；
//   - 正文 quoted-printable 编码（纯 ASCII 传输），中文不会被中间 SMTP 链路破坏。
func (m *Mailer) buildMessage(to []string, subject, htmlBody string) []byte {
	var body bytes.Buffer
	qp := quotedprintable.NewWriter(&body)
	// 先把任意风格换行归一为 LF 再统一转 CRLF，杜绝原始 HTML 若含 \r\n 时被二次加工。
	normalized := strings.ReplaceAll(htmlBody, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\n", "\r\n")
	_, _ = qp.Write([]byte(normalized))
	_ = qp.Close()

	headers := []string{
		"From: " + formatFrom(m.from),
		"To: " + strings.Join(to, ", "),
		"Subject: " + mime.QEncoding.Encode("utf-8", subject),
		"MIME-Version: 1.0",
		"Content-Type: text/html; charset=UTF-8",
		"Content-Transfer-Encoding: quoted-printable",
	}
	return []byte(strings.Join(headers, "\r\n") + "\r\n\r\n" + body.String())
}

// formatFrom 给纯邮箱发件地址补品牌显示名；已是 "Name <addr>" 形式时原样返回。
func formatFrom(from string) string {
	if strings.Contains(from, "<") {
		return from
	}
	return `"DockHive" <` + from + `>`
}
