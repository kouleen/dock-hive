package auth

import (
	"io"
	"mime/quotedprintable"
	"strings"
	"testing"
)

func testMailer() *Mailer {
	return NewMailer("smtp.example.com", "587", "user", "pass", "noreply@example.com")
}

// TestBuildMessageMIMEStructure 回归邮件被收件端降级为纯文本的事故：
// 历史上 Replacer 把已有的 CRLF 二次替换成非法 CRCRLF，导致头部边界无法识别、
// 主题丢失、HTML 标签外露。本用例锁死 MIME 结构、主题编码与 QP 正文可还原。
func TestBuildMessageMIMEStructure(t *testing.T) {
	m := testMailer()
	htmlBody := "<html>\r\n<body>验证码 217320</body></html>"
	msg := string(m.buildMessage([]string{"a@example.com", "b@example.com"}, "DockHive 注册验证码", htmlBody))

	if strings.Contains(msg, "\r\r\n") {
		t.Fatal("消息中不得出现非法行结束 \\r\\r\\n（会导致收件端无法识别邮件头）")
	}
	idx := strings.Index(msg, "\r\n\r\n")
	if idx < 0 {
		t.Fatal("头体之间必须有 CRLFCRLF 分隔")
	}
	headers := msg[:idx]
	for _, want := range []string{
		"From: \"DockHive\" <noreply@example.com>",
		"To: a@example.com, b@example.com",
		"Subject: =?utf-8?",
		"MIME-Version: 1.0",
		"Content-Type: text/html; charset=UTF-8",
		"Content-Transfer-Encoding: quoted-printable",
	} {
		if !strings.Contains(headers, want) {
			t.Fatalf("头部缺少 %q，实际头部:\n%s", want, headers)
		}
	}
	if strings.Contains(headers, "\r\n\r\n") {
		t.Fatal("头部区域内不能出现空行")
	}

	// QP 正文解码后必须原样还原中文与 HTML。
	reader := quotedprintable.NewReader(strings.NewReader(msg[idx+4:]))
	decoded, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("QP 解码失败: %v", err)
	}
	body := string(decoded)
	if !strings.Contains(body, "验证码 217320") || !strings.Contains(body, "<html>") {
		t.Fatalf("QP 解码正文不符: %q", body)
	}
}

func TestFormatFrom(t *testing.T) {
	if got := formatFrom("a@example.com"); got != `"DockHive" <a@example.com>` {
		t.Fatalf("纯邮箱应补品牌显示名，实际 %q", got)
	}
	keep := `Ops <a@example.com>`
	if got := formatFrom(keep); got != keep {
		t.Fatalf("已含显示名时应原样保留，实际 %q", got)
	}
}

func TestSendMailGuard(t *testing.T) {
	var nilMailer *Mailer
	if err := nilMailer.SendMail([]string{"a@example.com"}, "s", "b"); err != ErrSMTPNotConfigured {
		t.Fatalf("未配置应返回 ErrSMTPNotConfigured，实际 %v", err)
	}
	m := testMailer()
	if err := m.SendMail(nil, "s", "b"); err == nil {
		t.Fatal("空收件人应报错")
	}
	if !m.Configured() {
		t.Fatal("完整配置的 Mailer 应判定为可用")
	}
}
