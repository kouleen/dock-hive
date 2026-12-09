package auth

import (
	"errors"
	"net/smtp"
	"strings"
)

// ErrSMTPNotConfigured SMTP 未配置时返回，调用方向用户暴露可读的配置指引而非静默成功。
var ErrSMTPNotConfigured = errors.New("SMTP 未配置：请设置 DOCKHIVE_SMTP_HOST/USER/PASSWORD/FROM 后再发送验证码")

// Mailer 基于 net/smtp 的验证码发信器，零第三方依赖。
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

// SendVerifyCode 发送注册验证码邮件；内容为极简 HTML，无需外部模板文件。
func (m *Mailer) SendVerifyCode(to, code string) error {
	if !m.Configured() {
		return ErrSMTPNotConfigured
	}
	addr := m.host + ":" + m.port
	auth := smtp.PlainAuth("", m.user, m.password, m.host)
	subject := "DockHive 注册验证码"
	body := strings.NewReplacer("\n", "\r\n").Replace(
		"From: " + m.from + "\r\n" +
			"To: " + to + "\r\n" +
			"Subject: " + subject + "\r\n" +
			"MIME-Version: 1.0\r\n" +
			"Content-Type: text/html; charset=UTF-8\r\n" +
			"\r\n" +
			"<div style=\"font-family:sans-serif;color:#1f2937\">" +
			"<h2>DockHive 注册验证码</h2>" +
			"<p>你的验证码是：<strong style=\"font-size:20px\">" + code + "</strong></p>" +
			"<p>验证码 10 分钟内有效，请勿泄露给他人。</p>" +
			"</div>",
	)
	return smtp.SendMail(addr, auth, m.from, []string{to}, []byte(body))
}
