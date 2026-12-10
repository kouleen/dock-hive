package alert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/mailtmpl"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/store"
)

// webhook 通道可靠性参数：单次请求短超时、有限次重试，重试间隔指数退避。
// 属内部可靠性调优（非主机地址类配置），收敛为包常量避免环境变量膨胀。
const (
	webhookTimeout     = 5 * time.Second
	webhookMaxAttempts = 3
	webhookBaseBackoff = 200 * time.Millisecond
)

// EmailSender 抽象告警发信能力，生产由 *auth.Mailer 满足，测试注入假实现。
type EmailSender interface {
	Configured() bool
	SendMail(to []string, subject, htmlBody string) error
}

// PersistentSink 告警通知 Sink：fire/resolve 落库、按规则通道独立通知、广播 SSE。
// 所有外部通知均为尽力而为：单通道失败只记录不阻断其它通道，
// 整体 panic 兜底恢复，绝不反噬引擎评估 goroutine（FR-18）。
type PersistentSink struct {
	store      *store.Store
	broker     *event.Broker
	mailer     EmailSender
	webhookURL string
	// emailTo 静态配置收件人；为空时回退启用中的 admin 邮箱。
	emailTo []string

	httpClient *http.Client
	now        func() time.Time
	// backoff 返回第 attempt 次重试（attempt 从 1 起）前的等待，测试可替换为零等待。
	backoff func(attempt int) time.Duration
}

// NewPersistentSink 组装生产 Sink；emailToCSV 为逗号分隔收件人，空白项自动丢弃。
func NewPersistentSink(st *store.Store, b *event.Broker, mailer EmailSender, webhookURL, emailToCSV string) *PersistentSink {
	recipients := []string{}
	for _, part := range strings.Split(emailToCSV, ",") {
		if addr := strings.TrimSpace(part); addr != "" {
			recipients = append(recipients, addr)
		}
	}
	return &PersistentSink{
		store:      st,
		broker:     b,
		mailer:     mailer,
		webhookURL: strings.TrimSpace(webhookURL),
		emailTo:    recipients,
		httpClient: &http.Client{Timeout: webhookTimeout},
		now:        time.Now,
		backoff: func(attempt int) time.Duration {
			return webhookBaseBackoff * time.Duration(attempt)
		},
	}
}

// OnFire 执行通道通知后新建一条 firing 事件并广播。
func (s *PersistentSink) OnFire(ctx context.Context, ev *model.AlertEvent) {
	defer s.recoverSink("OnFire")
	if ev == nil {
		return
	}
	sent, failed := s.dispatch(ctx, ev)
	ev.ChannelsSent = encodeChannels(sent)
	ev.ChannelsFailed = encodeChannels(failed)
	if err := s.store.DB.Create(ev).Error; err != nil {
		log.Printf("告警事件落库失败 rule=%s node=%d: %v", ev.RuleName, ev.NodeID, err)
		return
	}
	s.broker.Publish(event.Event{Type: event.TypeAlert, Data: *ev})
}

// OnResolve 定位同目标最近一条未 resolve 的 firing 事件并就地更新（upsert 语义），
// 通道结果与 fire 轮次合并；找不到基准行时补插一条 resolved 事件保证不丢通知。
func (s *PersistentSink) OnResolve(ctx context.Context, ev *model.AlertEvent) {
	defer s.recoverSink("OnResolve")
	if ev == nil {
		return
	}
	sent, failed := s.dispatch(ctx, ev)

	var open model.AlertEvent
	findErr := s.store.DB.
		Where("rule_id = ? AND node_id = ? AND container_name = ? AND status = ?",
			ev.RuleID, ev.NodeID, ev.ContainerName, model.AlertStatusFiring).
		Order("id desc").First(&open).Error
	if findErr != nil {
		// 无未闭合 firing（可能被人工清理）：补插 resolved 行，保留完整时间线。
		ev.ChannelsSent = encodeChannels(sent)
		ev.ChannelsFailed = encodeChannels(failed)
		if err := s.store.DB.Create(ev).Error; err != nil {
			log.Printf("告警 resolve 事件补插失败 rule=%s node=%d: %v", ev.RuleName, ev.NodeID, err)
			return
		}
		s.broker.Publish(event.Event{Type: event.TypeAlert, Data: *ev})
		return
	}

	open.Status = model.AlertStatusResolved
	open.ResolvedAt = ev.ResolvedAt
	if ev.Message != "" {
		open.Message = ev.Message
	}
	mergedSent, mergedFailed := mergeChannelResults(open.ChannelsSent, open.ChannelsFailed, sent, failed)
	open.ChannelsSent = encodeChannels(mergedSent)
	open.ChannelsFailed = encodeChannels(mergedFailed)
	if err := s.store.DB.Save(&open).Error; err != nil {
		log.Printf("告警 resolve 更新失败 id=%d: %v", open.ID, err)
		return
	}
	s.broker.Publish(event.Event{Type: event.TypeAlert, Data: open})
}

// dispatch 按规则通道逐个执行，失败隔离：任一通道异常不影响其余通道，
// 分别返回成功/失败通道名集合，保序去重。
func (s *PersistentSink) dispatch(ctx context.Context, ev *model.AlertEvent) (sent, failed []string) {
	sent = []string{}
	failed = []string{}
	for _, ch := range ev.Channels {
		var err error
		switch ch {
		case model.ChannelInPanel:
			// 面板内通道即落库 + SSE，由外层主流程保证，此处视为可达。
			err = nil
		case model.ChannelEmail:
			err = s.sendAlertMail(ctx, ev)
		case model.ChannelWebhook:
			err = s.postWebhook(ctx, ev)
		default:
			err = fmt.Errorf("未知通知通道: %q", ch)
		}
		if err != nil {
			log.Printf("告警通道 %s 通知失败 rule=%s node=%d: %v", ch, ev.RuleName, ev.NodeID, err)
			failed = append(failed, ch)
			continue
		}
		sent = append(sent, ch)
	}
	return sent, failed
}

// sendAlertMail 发送告警邮件；SMTP 未配置或无收件人时返回错误，由 dispatch 记为通道失败。
func (s *PersistentSink) sendAlertMail(_ context.Context, ev *model.AlertEvent) error {
	if s.mailer == nil || !s.mailer.Configured() {
		return errors.New("SMTP 未配置，邮件通道不可用")
	}
	recipients := s.resolveRecipients()
	if len(recipients) == 0 {
		return errors.New("告警邮件无可用收件人（DOCKHIVE_ALERT_EMAIL_TO 为空且无启用中的 admin）")
	}
	subject := fmt.Sprintf("[DockHive 告警][%s][%s] %s", ev.Status, ev.Severity, ev.RuleName)
	body := buildAlertHTML(ev)
	return s.mailer.SendMail(recipients, subject, body)
}

// resolveRecipients 优先使用环境变量配置的收件人；缺省时回退启用中的 admin 邮箱。
func (s *PersistentSink) resolveRecipients() []string {
	if len(s.emailTo) > 0 {
		return s.emailTo
	}
	var admins []model.User
	err := s.store.DB.
		Joins("JOIN roles ON roles.id = users.role_id").
		Where("roles.code = ? AND users.status = ?", model.RoleAdmin, model.UserStatusEnabled).
		Find(&admins).Error
	if err != nil {
		return nil
	}
	emails := make([]string, 0, len(admins))
	for _, u := range admins {
		if u.Email != "" {
			emails = append(emails, u.Email)
		}
	}
	return emails
}

// postWebhook 以短超时 POST JSON 到配置地址，网络错误/非 2xx 有限重试后返回最后错误；
// 地址优先取规则级 WebhookURL，为空回退全局 DOCKHIVE_ALERT_WEBHOOK_URL；
// 两处都未配置直接失败（规则启用了 webhook 但无可用地址属可观测故障，不能静默成功）。
func (s *PersistentSink) postWebhook(ctx context.Context, ev *model.AlertEvent) error {
	targetURL := strings.TrimSpace(ev.WebhookURL)
	if targetURL == "" {
		targetURL = s.webhookURL
	}
	if targetURL == "" {
		return errors.New("webhook 未配置：规则级地址与全局 DOCKHIVE_ALERT_WEBHOOK_URL 均为空")
	}
	payload, err := json.Marshal(buildWebhookMessage(ev))
	if err != nil {
		return err
	}
	var lastErr error
	for attempt := 0; attempt < webhookMaxAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(s.backoff(attempt)):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := s.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return nil
		}
		lastErr = fmt.Errorf("webhook 返回非 2xx 状态码: %d", resp.StatusCode)
	}
	return lastErr
}

// recoverSink 兜底通知阶段的意外 panic，保证引擎 goroutine 不被外部通道拖垮。
func (s *PersistentSink) recoverSink(stage string) {
	if r := recover(); r != nil {
		log.Printf("告警 Sink %s panic 已恢复: %v", stage, r)
	}
}

// encodeChannels 通道名序列化为 JSON 文本数组；空集合存 "[]" 而非 NULL。
func encodeChannels(channels []string) string {
	if len(channels) == 0 {
		return "[]"
	}
	raw, err := json.Marshal(channels)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

// mergeChannelResults 合并 fire 与 resolve 两轮通道结果：
// 成功集取并集；失败集取并集后剔除本轮/历史已成功的通道，避免同一通道同时出现在两个集合。
func mergeChannelResults(oldSentRaw, oldFailedRaw string, newSent, newFailed []string) (sent, failed []string) {
	sentSet := map[string]struct{}{}
	for _, ch := range decodeJSONChannels(oldSentRaw) {
		sentSet[ch] = struct{}{}
	}
	for _, ch := range newSent {
		sentSet[ch] = struct{}{}
	}
	failedSet := map[string]struct{}{}
	for _, ch := range decodeJSONChannels(oldFailedRaw) {
		failedSet[ch] = struct{}{}
	}
	for _, ch := range newFailed {
		failedSet[ch] = struct{}{}
	}
	for ch := range sentSet {
		delete(failedSet, ch)
		sent = append(sent, ch)
	}
	for ch := range failedSet {
		failed = append(failed, ch)
	}
	if sent == nil {
		sent = []string{}
	}
	if failed == nil {
		failed = []string{}
	}
	return sent, failed
}

// decodeJSONChannels 解码通道 JSON 文本数组，损坏输入回退空切片。
func decodeJSONChannels(raw string) []string {
	out := []string{}
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	return out
}

// webhookMessage 是发往外部 Webhook 的 JSON 载荷，字段稳定、面向第三方消费。
type webhookMessage struct {
	Status        string     `json:"status"`
	RuleID        uint       `json:"rule_id"`
	RuleName      string     `json:"rule_name"`
	NodeID        uint       `json:"node_id"`
	NodeName      string     `json:"node_name"`
	ContainerName string     `json:"container_name"`
	Metric        string     `json:"metric"`
	Severity      string     `json:"severity"`
	ObservedValue float64    `json:"observed_value"`
	Threshold     float64    `json:"threshold"`
	Message       string     `json:"message"`
	FiredAt       time.Time  `json:"fired_at"`
	ResolvedAt    *time.Time `json:"resolved_at,omitempty"`
}

func buildWebhookMessage(ev *model.AlertEvent) webhookMessage {
	return webhookMessage{
		Status:        ev.Status,
		RuleID:        ev.RuleID,
		RuleName:      ev.RuleName,
		NodeID:        ev.NodeID,
		NodeName:      ev.NodeName,
		ContainerName: ev.ContainerName,
		Metric:        ev.Metric,
		Severity:      ev.Severity,
		ObservedValue: ev.ObservedValue,
		Threshold:     ev.Threshold,
		Message:       ev.Message,
		FiredAt:       ev.FiredAt,
		ResolvedAt:    ev.ResolvedAt,
	}
}

// mailTimeLayout 邮件内本地化时间格式（相对 RFC3339 更适合人工阅读）。
const mailTimeLayout = "2006-01-02 15:04:05 MST"

// buildAlertHTML 渲染告警邮件：与验证码邮件共用 mailtmpl 品牌样式，
// 规则名/节点名等动态字段在 html/template 内自动转义。
func buildAlertHTML(ev *model.AlertEvent) string {
	// 状态类指标（离线/异常退出）无比较符与阈值，条件区留空、观测值显示状态触发。
	condition := ""
	observed := "状态触发"
	if ev.Operator != "" {
		condition = fmt.Sprintf("%s %s", ev.Operator, formatMailNumber(ev.Threshold))
		observed = formatMailNumber(ev.ObservedValue)
	}
	node := strings.TrimSpace(ev.NodeName)
	if node == "" {
		node = fmt.Sprintf("节点 #%d", ev.NodeID)
	}
	data := mailtmpl.AlertData{
		Status:        ev.Status,
		StatusText:    alertStatusText(ev.Status),
		Severity:      ev.Severity,
		SeverityText:  alertSeverityText(ev.Severity),
		RuleName:      ev.RuleName,
		NodeName:      node,
		ContainerName: ev.ContainerName,
		Metric:        ev.Metric,
		Condition:     condition,
		ObservedValue: observed,
		Message:       ev.Message,
		FiredAt:       ev.FiredAt.Format(mailTimeLayout),
	}
	if ev.ResolvedAt != nil {
		data.ResolvedAt = ev.ResolvedAt.Format(mailTimeLayout)
	}
	return mailtmpl.Alert(data)
}

func formatMailNumber(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func alertStatusText(status string) string {
	if status == model.AlertStatusResolved {
		return "告警恢复"
	}
	return "告警触发"
}

func alertSeverityText(severity string) string {
	switch severity {
	case model.SeverityCritical:
		return "严重"
	case model.SeverityWarning:
		return "警告"
	default:
		return "信息"
	}
}
