// Package mailtmpl 集中管理对外邮件的 HTML 模板。
// 全部采用 table 布局 + 内联样式（邮件客户端兼容性最好），不引用外部图片/样式，
// 动态字段一律经 html/template 自动转义，杜绝规则名/节点名等用户数据注入。
package mailtmpl

import (
	"bytes"
	"html/template"
)

// 品牌色板，与面板浅色主题保持一致。
const (
	colorPrimary     = "#2563eb"
	colorPrimarySoft = "#eff6ff"
	colorText        = "#111827"
	colorMuted       = "#6b7280"
	colorBorder      = "#e5e7eb"
	colorSurface     = "#f3f4f6"
	colorDanger      = "#dc2626"
	colorDangerSoft  = "#fef2f2"
	colorOK          = "#16a34a"
	colorOKSoft      = "#f0fdf4"
	colorWarn        = "#d97706"
	colorWarnSoft    = "#fffbeb"
)

// 字体名用单引号：模板里 style 属性以双引号包裹，内部再出现双引号会截断属性解析。
const fontFamily = `-apple-system,BlinkMacSystemFont,'Segoe UI','PingFang SC','Hiragino Sans GB','Microsoft YaHei',sans-serif`

// VerifyCodeData 验证码邮件数据；Minutes 为有效期分钟数。
type VerifyCodeData struct {
	Code    string
	Minutes int
}

// AlertData 告警邮件数据，全部为已格式化好的展示字符串（时间/数值由调用方本地化）。
type AlertData struct {
	Status        string // firing / resolved
	StatusText    string
	Severity      string // info / warning / critical
	SeverityText  string
	RuleName      string
	NodeName      string
	ContainerName string
	Metric        string
	Condition     string // 例如 ">= 80"，状态类指标为空
	ObservedValue string
	Message       string
	FiredAt       string
	ResolvedAt    string

	// Accent 由 Alert() 按状态/级别派生，调用方无需填写。
	Accent accent
}

var verifyTpl = template.Must(template.New("verify").Parse(verifyHTML))
var alertTpl = template.Must(template.New("alert").Parse(alertHTML))

// VerifyCode 渲染注册验证码邮件完整 HTML 文档。
func VerifyCode(d VerifyCodeData) string {
	var buf bytes.Buffer
	if err := verifyTpl.Execute(&buf, d); err != nil {
		// 模板为包内静态资产、入参均为字符串，理论上不会失败；失败时退回最小安全文档。
		return "<!doctype html><html><body><p>DockHive 验证码：" + template.HTMLEscapeString(d.Code) + "</p></body></html>"
	}
	return buf.String()
}

// Alert 渲染告警触发/恢复邮件完整 HTML 文档。
func Alert(d AlertData) string {
	d.Accent = alertAccent(d.Status, d.Severity)
	var buf bytes.Buffer
	if err := alertTpl.Execute(&buf, d); err != nil {
		return "<!doctype html><html><body><p>DockHive 告警：" + template.HTMLEscapeString(d.RuleName) + "</p></body></html>"
	}
	return buf.String()
}

// accent 模板内使用的一组配色，按告警状态/级别派生。
type accent struct {
	Main string
	Soft string
}

func alertAccent(status, severity string) accent {
	if status == "resolved" {
		return accent{Main: colorOK, Soft: colorOKSoft}
	}
	switch severity {
	case "critical":
		return accent{Main: colorDanger, Soft: colorDangerSoft}
	case "warning":
		return accent{Main: colorWarn, Soft: colorWarnSoft}
	default:
		return accent{Main: colorPrimary, Soft: colorPrimarySoft}
	}
}

const verifyHTML = `<!doctype html>
<html lang="zh-CN" xmlns="http://www.w3.org/1999/xhtml">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<meta http-equiv="X-UA-Compatible" content="IE=edge">
<title>DockHive 注册验证码</title>
</head>
<body style="margin:0;padding:0;background-color:` + colorSurface + `;font-family:` + fontFamily + `;color:` + colorText + `;">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="background-color:` + colorSurface + `;padding:32px 12px;">
<tr><td align="center">
<table role="presentation" width="600" cellpadding="0" cellspacing="0" style="max-width:600px;width:100%;background-color:#ffffff;border-radius:14px;overflow:hidden;box-shadow:0 2px 10px rgba(17,24,39,.06);">
  <tr>
    <td style="background-color:` + colorPrimary + `;padding:26px 32px;">
      <div style="font-size:22px;font-weight:700;color:#ffffff;letter-spacing:.5px;">DockHive</div>
      <div style="margin-top:4px;font-size:13px;color:rgba(255,255,255,.82);">多节点 Docker 管理面板</div>
    </td>
  </tr>
  <tr>
    <td style="padding:34px 32px 8px;">
      <div style="font-size:19px;font-weight:600;color:` + colorText + `;">注册验证码</div>
      <p style="margin:12px 0 0;font-size:14px;line-height:1.7;color:` + colorMuted + `;">你正在注册 DockHive 账号，请使用下面的验证码完成邮箱校验：</p>
    </td>
  </tr>
  <tr>
    <td style="padding:20px 32px 8px;">
      <table role="presentation" width="100%" cellpadding="0" cellspacing="0">
        <tr><td align="center" style="background-color:` + colorPrimarySoft + `;border:1px solid #dbeafe;border-radius:12px;padding:24px 16px;">
          <div style="font-size:34px;font-weight:700;letter-spacing:10px;color:` + colorPrimary + `;font-family:Menlo,Consolas,monospace;">{{.Code}}</div>
        </td></tr>
      </table>
    </td>
  </tr>
  <tr>
    <td style="padding:8px 32px 28px;">
      <p style="margin:0;font-size:13px;line-height:1.7;color:` + colorMuted + `;">验证码 {{.Minutes}} 分钟内有效，仅限本次注册使用，请勿泄露给他人。如果这不是你本人的操作，请忽略本邮件。</p>
    </td>
  </tr>
  <tr>
    <td style="padding:18px 32px;background-color:#f9fafb;border-top:1px solid ` + colorBorder + `;">
      <div style="font-size:12px;line-height:1.6;color:` + colorMuted + `;">本邮件由 DockHive 系统自动发送，请勿直接回复。</div>
    </td>
  </tr>
</table>
<div style="max-width:600px;margin:14px auto 0;font-size:12px;color:#9ca3af;text-align:center;">© DockHive · 安全可靠的容器管理</div>
</td></tr>
</table>
</body>
</html>`

const alertHTML = `<!doctype html>
<html lang="zh-CN" xmlns="http://www.w3.org/1999/xhtml">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<meta http-equiv="X-UA-Compatible" content="IE=edge">
<title>DockHive 告警通知</title>
</head>
<body style="margin:0;padding:0;background-color:` + colorSurface + `;font-family:` + fontFamily + `;color:` + colorText + `;">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="background-color:` + colorSurface + `;padding:32px 12px;">
<tr><td align="center">
<table role="presentation" width="600" cellpadding="0" cellspacing="0" style="max-width:600px;width:100%;background-color:#ffffff;border-radius:14px;overflow:hidden;box-shadow:0 2px 10px rgba(17,24,39,.06);">
  <tr>
    <td style="background-color:{{.Accent.Main}};padding:26px 32px;">
      <div style="font-size:22px;font-weight:700;color:#ffffff;letter-spacing:.5px;">DockHive 告警通知</div>
      <div style="margin-top:4px;font-size:13px;color:rgba(255,255,255,.85);">{{.StatusText}} · {{.SeverityText}}</div>
    </td>
  </tr>
  <tr>
    <td style="padding:28px 32px 6px;">
      <table role="presentation" cellpadding="0" cellspacing="0">
        <tr><td style="border-radius:999px;background-color:{{.Accent.Soft}};color:{{.Accent.Main}};font-size:13px;font-weight:600;padding:6px 14px;">{{.StatusText}} · {{.SeverityText}}</td></tr>
      </table>
      <div style="margin-top:16px;font-size:17px;font-weight:600;color:` + colorText + `;">{{.RuleName}}</div>
      <p style="margin:10px 0 0;font-size:14px;line-height:1.7;color:` + colorMuted + `;">{{.Message}}</p>
    </td>
  </tr>
  <tr>
    <td style="padding:18px 32px 4px;">
      <table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="border:1px solid ` + colorBorder + `;border-radius:10px;overflow:hidden;font-size:13px;">
        <tr>
          <td style="padding:11px 14px;background-color:#f9fafb;color:` + colorMuted + `;width:110px;">节点</td>
          <td style="padding:11px 14px;color:` + colorText + `;">{{.NodeName}}</td>
        </tr>
        {{if .ContainerName}}
        <tr>
          <td style="padding:11px 14px;background-color:#f9fafb;color:` + colorMuted + `;border-top:1px solid ` + colorBorder + `;">容器</td>
          <td style="padding:11px 14px;color:` + colorText + `;border-top:1px solid ` + colorBorder + `;font-family:Menlo,Consolas,monospace;">{{.ContainerName}}</td>
        </tr>
        {{end}}
        <tr>
          <td style="padding:11px 14px;background-color:#f9fafb;color:` + colorMuted + `;border-top:1px solid ` + colorBorder + `;">指标</td>
          <td style="padding:11px 14px;color:` + colorText + `;border-top:1px solid ` + colorBorder + `;font-family:Menlo,Consolas,monospace;">{{.Metric}}</td>
        </tr>
        {{if .Condition}}
        <tr>
          <td style="padding:11px 14px;background-color:#f9fafb;color:` + colorMuted + `;border-top:1px solid ` + colorBorder + `;">触发条件</td>
          <td style="padding:11px 14px;color:` + colorText + `;border-top:1px solid ` + colorBorder + `;font-family:Menlo,Consolas,monospace;">{{.Condition}}</td>
        </tr>
        {{end}}
        <tr>
          <td style="padding:11px 14px;background-color:#f9fafb;color:` + colorMuted + `;border-top:1px solid ` + colorBorder + `;">观测值</td>
          <td style="padding:11px 14px;color:` + colorText + `;border-top:1px solid ` + colorBorder + `;font-family:Menlo,Consolas,monospace;">{{.ObservedValue}}</td>
        </tr>
        <tr>
          <td style="padding:11px 14px;background-color:#f9fafb;color:` + colorMuted + `;border-top:1px solid ` + colorBorder + `;">触发时间</td>
          <td style="padding:11px 14px;color:` + colorText + `;border-top:1px solid ` + colorBorder + `;">{{.FiredAt}}</td>
        </tr>
        {{if .ResolvedAt}}
        <tr>
          <td style="padding:11px 14px;background-color:#f9fafb;color:` + colorMuted + `;border-top:1px solid ` + colorBorder + `;">恢复时间</td>
          <td style="padding:11px 14px;color:` + colorText + `;border-top:1px solid ` + colorBorder + `;">{{.ResolvedAt}}</td>
        </tr>
        {{end}}
      </table>
    </td>
  </tr>
  <tr>
    <td style="padding:16px 32px 28px;">
      <p style="margin:0;font-size:13px;line-height:1.7;color:` + colorMuted + `;">请登录 DockHive 面板「监控告警 · 告警中心」查看完整事件链路与通知通道执行结果。</p>
    </td>
  </tr>
  <tr>
    <td style="padding:18px 32px;background-color:#f9fafb;border-top:1px solid ` + colorBorder + `;">
      <div style="font-size:12px;line-height:1.6;color:` + colorMuted + `;">本邮件由 DockHive 系统自动发送，请勿直接回复。</div>
    </td>
  </tr>
</table>
<div style="max-width:600px;margin:14px auto 0;font-size:12px;color:#9ca3af;text-align:center;">© DockHive · 安全可靠的容器管理</div>
</td></tr>
</table>
</body>
</html>`
