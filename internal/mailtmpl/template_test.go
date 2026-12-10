package mailtmpl

import (
	"strings"
	"testing"
)

func TestVerifyCodeRendersCodeAndTTL(t *testing.T) {
	html := VerifyCode(VerifyCodeData{Code: "217320", Minutes: 10})
	for _, want := range []string{
		"217320",
		"10 分钟内有效",
		"DockHive",
		`charset="UTF-8"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("验证码邮件缺少 %q，正文片段: %.200s", want, html)
		}
	}
}

func TestAlertFiringCriticalUsesDangerAccent(t *testing.T) {
	html := Alert(AlertData{
		Status: "firing", StatusText: "告警触发",
		Severity: "critical", SeverityText: "严重",
		RuleName: "CPU 高水位", NodeName: "腾讯云", Metric: "node.cpu",
		Condition: ">= 80", ObservedValue: "92",
		Message: "节点 指标 node.cpu 越限", FiredAt: "2026-12-10 19:30:00 UTC",
	})
	// 比较符 > 在 HTML 文本上下文被转义为 &gt;，属正确的安全行为。
	for _, want := range []string{"告警触发", "严重", "CPU 高水位", "腾讯云", "&gt;= 80", "92", colorDanger} {
		if !strings.Contains(html, want) {
			t.Fatalf("firing 告警邮件缺少 %q", want)
		}
	}
	if strings.Contains(html, "恢复时间") {
		t.Fatal("未恢复事件不应出现恢复时间行")
	}
}

func TestAlertResolvedShowsResolveTimeAndOKAccent(t *testing.T) {
	html := Alert(AlertData{
		Status: "resolved", StatusText: "告警恢复",
		Severity: "warning", SeverityText: "警告",
		RuleName: "内存规则", NodeName: "node1", Metric: "node.mem",
		Condition: "> 85", ObservedValue: "60",
		FiredAt: "2026-12-10 19:30:00 UTC", ResolvedAt: "2026-12-10 19:35:00 UTC",
	})
	if !strings.Contains(html, "告警恢复") || !strings.Contains(html, "2026-12-10 19:35:00 UTC") {
		t.Fatalf("恢复邮件应含状态与恢复时间，正文片段: %.300s", html)
	}
	if !strings.Contains(html, colorOK) {
		t.Fatal("恢复事件应使用绿色主色")
	}
}

func TestAlertStateMetricHidesConditionRow(t *testing.T) {
	html := Alert(AlertData{
		Status: "firing", StatusText: "告警触发",
		Severity: "critical", SeverityText: "严重",
		RuleName: "节点离线", NodeName: "node1", Metric: "node.offline",
		ObservedValue: "状态触发", FiredAt: "2026-12-10 19:30:00 UTC",
	})
	if strings.Contains(html, "触发条件") {
		t.Fatal("状态类指标 Condition 为空时不应渲染触发条件行")
	}
}

// TestTemplateEscapesUserContent 规则名/节点名/消息均为用户可控数据，
// html/template 必须把脚本标签转义，杜绝邮件 HTML 注入。
func TestTemplateEscapesUserContent(t *testing.T) {
	payload := `<script>alert('xss')</script>`
	html := Alert(AlertData{
		Status: "firing", StatusText: "告警触发",
		Severity: "info", SeverityText: "信息",
		RuleName: payload, NodeName: payload, Message: payload,
		Metric: "node.cpu", ObservedValue: "1", FiredAt: "now",
	})
	if strings.Contains(html, payload) {
		t.Fatal("用户数据中的原始 script 标签必须被转义")
	}
	if !strings.Contains(html, "&lt;script&gt;") {
		t.Fatalf("应看到转义后的标签，正文片段: %.300s", html)
	}

	vhtml := VerifyCode(VerifyCodeData{Code: `<b>`, Minutes: 10})
	if !strings.Contains(vhtml, "&lt;b&gt;") {
		t.Fatal("验证码字段也必须被转义")
	}
}
