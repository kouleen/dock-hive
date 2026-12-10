package alert

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/store"
)

// 编译期断言：告警事件满足 NodeScoped，SSE 层可按节点 scope 过滤（TR-5.2）。
var _ event.NodeScoped = model.AlertEvent{}

type fakeMail struct {
	to      []string
	subject string
	body    string
}

type fakeMailer struct {
	configured bool
	err        error
	panicNow   bool
	mu         sync.Mutex
	calls      []fakeMail
}

func (f *fakeMailer) Configured() bool { return f.configured }

func (f *fakeMailer) SendMail(to []string, subject, body string) error {
	if f.panicNow {
		panic("smtp boom")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeMail{to: append([]string{}, to...), subject: subject, body: body})
	return f.err
}

func (f *fakeMailer) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func newNotifyStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/alert-notify.db")
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func sampleFireEvent(channels []string) *model.AlertEvent {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	return &model.AlertEvent{
		RuleID: 1, RuleName: "cpu", NodeID: 7, NodeName: "node7",
		Metric: model.MetricNodeCPU, Operator: model.OperatorGTE,
		ObservedValue: 92, Threshold: 80, Severity: model.SeverityCritical,
		Status: model.AlertStatusFiring, Message: "cpu 越限",
		Channels: channels, FiredAt: now,
	}
}

func newTestSink(st *store.Store, b *event.Broker, mailer EmailSender, webhookURL, emailTo string) *PersistentSink {
	s := NewPersistentSink(st, b, mailer, webhookURL, emailTo)
	// 测试不等待真实退避，重试节奏即时化。
	s.backoff = func(int) time.Duration { return 0 }
	return s
}

// TestSinkFireAllChannelsSucceed TR-5.1：三通道全部成功，落库记录 sent 并广播 SSE。
func TestSinkFireAllChannelsSucceed(t *testing.T) {
	st := newNotifyStore(t)
	broker := event.New()
	ch, cancel := broker.Subscribe()
	defer cancel()

	var hits int
	var gotContentType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		gotContentType = r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	mailer := &fakeMailer{configured: true}
	sink := newTestSink(st, broker, mailer, srv.URL, "ops@example.com")

	sink.OnFire(context.Background(), sampleFireEvent([]string{
		model.ChannelInPanel, model.ChannelEmail, model.ChannelWebhook,
	}))

	var rows []model.AlertEvent
	if err := st.DB.Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("应落库 1 条 firing 事件，实际 %d", len(rows))
	}
	row := rows[0]
	if got := decodeJSONChannels(row.ChannelsSent); len(got) != 3 {
		t.Fatalf("三通道应全部成功，sent=%v", got)
	}
	if failed := decodeJSONChannels(row.ChannelsFailed); len(failed) != 0 {
		t.Fatalf("不应有失败通道，failed=%v", failed)
	}
	if mailer.callCount() != 1 || mailer.calls[0].to[0] != "ops@example.com" {
		t.Fatalf("邮件应发送给配置收件人，calls=%+v", mailer.calls)
	}
	if hits != 1 || gotContentType != "application/json" {
		t.Fatalf("webhook 应 POST 1 次 JSON，hits=%d ct=%q", hits, gotContentType)
	}

	select {
	case ev := <-ch:
		if ev.Type != event.TypeAlert {
			t.Fatalf("应广播 TypeAlert，实际 %s", ev.Type)
		}
		payload, ok := ev.Data.(model.AlertEvent)
		if !ok || payload.ID == 0 || payload.Status != model.AlertStatusFiring {
			t.Fatalf("SSE 载荷应为已落库事件，实际 %+v", ev.Data)
		}
	default:
		t.Fatal("OnFire 后应收到 SSE 告警事件")
	}
}

// TestSinkUnconfiguredChannelsRecordFailure TR-5.1：SMTP/Webhook 未配置时记失败，
// in_panel 仍成功，事件照常落库与广播，不 panic。
func TestSinkUnconfiguredChannelsRecordFailure(t *testing.T) {
	st := newNotifyStore(t)
	broker := event.New()
	sink := newTestSink(st, broker, &fakeMailer{configured: false}, "", "")

	sink.OnFire(context.Background(), sampleFireEvent([]string{
		model.ChannelInPanel, model.ChannelEmail, model.ChannelWebhook,
	}))

	var row model.AlertEvent
	if err := st.DB.First(&row).Error; err != nil {
		t.Fatalf("事件应落库: %v", err)
	}
	sent := decodeJSONChannels(row.ChannelsSent)
	failed := decodeJSONChannels(row.ChannelsFailed)
	if len(sent) != 1 || sent[0] != model.ChannelInPanel {
		t.Fatalf("仅 in_panel 应成功，sent=%v", sent)
	}
	if len(failed) != 2 {
		t.Fatalf("email/webhook 未配置应记失败，failed=%v", failed)
	}
}

// TestWebhookRetryOn5xx TR-5.3：5xx 有限重试 3 次后落失败，不阻塞主流程。
func TestWebhookRetryOn5xx(t *testing.T) {
	st := newNotifyStore(t)
	broker := event.New()
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	sink := newTestSink(st, broker, &fakeMailer{configured: true}, srv.URL, "")
	sink.OnFire(context.Background(), sampleFireEvent([]string{model.ChannelWebhook}))

	if hits != webhookMaxAttempts {
		t.Fatalf("5xx 应重试到上限 %d 次，实际 %d", webhookMaxAttempts, hits)
	}
	var row model.AlertEvent
	_ = st.DB.First(&row).Error
	if failed := decodeJSONChannels(row.ChannelsFailed); len(failed) != 1 || failed[0] != model.ChannelWebhook {
		t.Fatalf("webhook 重试耗尽应记失败，failed=%v", failed)
	}
}

// TestWebhookTimeoutRetry TR-5.3：对端慢响应触发客户端超时，重试后落失败且快速返回。
func TestWebhookTimeoutRetry(t *testing.T) {
	st := newNotifyStore(t)
	broker := event.New()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	sink := newTestSink(st, broker, &fakeMailer{configured: true}, srv.URL, "")
	sink.httpClient = &http.Client{Timeout: 80 * time.Millisecond}

	done := make(chan struct{})
	go func() {
		sink.OnFire(context.Background(), sampleFireEvent([]string{model.ChannelWebhook}))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("webhook 超时重试不应长时间阻塞评估循环")
	}
	var row model.AlertEvent
	_ = st.DB.First(&row).Error
	if failed := decodeJSONChannels(row.ChannelsFailed); len(failed) != 1 {
		t.Fatalf("超时应记 webhook 失败，failed=%v", failed)
	}
}

// TestChannelFailureIsolation TR-5.1：邮件异常不影响 webhook 与面板通道。
func TestChannelFailureIsolation(t *testing.T) {
	st := newNotifyStore(t)
	broker := event.New()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	mailer := &fakeMailer{configured: true, err: http.ErrHandlerTimeout}
	sink := newTestSink(st, broker, mailer, srv.URL, "ops@example.com")
	sink.OnFire(context.Background(), sampleFireEvent([]string{
		model.ChannelInPanel, model.ChannelEmail, model.ChannelWebhook,
	}))

	var row model.AlertEvent
	_ = st.DB.First(&row).Error
	sent := decodeJSONChannels(row.ChannelsSent)
	failed := decodeJSONChannels(row.ChannelsFailed)
	if len(sent) != 2 || len(failed) != 1 || failed[0] != model.ChannelEmail {
		t.Fatalf("应仅 email 失败、其余通道成功，sent=%v failed=%v", sent, failed)
	}
}

// TestResolveUpdatesOpenFiring resolve 就地闭合 firing 行并合并两轮通道结果，不新增行。
func TestResolveUpdatesOpenFiring(t *testing.T) {
	st := newNotifyStore(t)
	broker := event.New()
	ch, cancel := broker.Subscribe()
	defer cancel()

	firing := sampleFireEvent([]string{model.ChannelInPanel, model.ChannelEmail})
	firing.ChannelsSent = encodeChannels([]string{model.ChannelInPanel})
	firing.ChannelsFailed = encodeChannels([]string{model.ChannelEmail})
	if err := st.DB.Create(firing).Error; err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	sink := newTestSink(st, broker, &fakeMailer{configured: true}, srv.URL, "ops@example.com")

	resolvedAt := time.Now()
	resolveEv := sampleFireEvent([]string{model.ChannelInPanel, model.ChannelEmail, model.ChannelWebhook})
	resolveEv.Status = model.AlertStatusResolved
	resolveEv.ResolvedAt = &resolvedAt
	sink.OnResolve(context.Background(), resolveEv)

	var rows []model.AlertEvent
	if err := st.DB.Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("resolve 应更新原 firing 行而非新增，实际行数 %d", len(rows))
	}
	row := rows[0]
	if row.Status != model.AlertStatusResolved || row.ResolvedAt == nil {
		t.Fatalf("firing 行应被闭合，status=%s resolved=%v", row.Status, row.ResolvedAt)
	}
	sent := decodeJSONChannels(row.ChannelsSent)
	failed := decodeJSONChannels(row.ChannelsFailed)
	if len(sent) != 3 || len(failed) != 0 {
		t.Fatalf("fire 失败的 email 本轮成功后应移入 sent，sent=%v failed=%v", sent, failed)
	}

	select {
	case ev := <-ch:
		if ev.Type != event.TypeAlert || ev.Data.(model.AlertEvent).Status != model.AlertStatusResolved {
			t.Fatalf("应广播 resolved 告警事件，实际 %+v", ev)
		}
	default:
		t.Fatal("OnResolve 后应收到 SSE 事件")
	}
}

// TestResolveWithoutOpenRowInserts 无未闭合 firing 基准时补插 resolved 行，不丢通知。
func TestResolveWithoutOpenRowInserts(t *testing.T) {
	st := newNotifyStore(t)
	broker := event.New()
	sink := newTestSink(st, broker, &fakeMailer{configured: false}, "", "")

	resolvedAt := time.Now()
	ev := sampleFireEvent([]string{model.ChannelInPanel})
	ev.Status = model.AlertStatusResolved
	ev.ResolvedAt = &resolvedAt
	sink.OnResolve(context.Background(), ev)

	var count int64
	st.DB.Model(&model.AlertEvent{}).Count(&count)
	if count != 1 {
		t.Fatalf("无基准行时应补插 1 条 resolved，实际 %d", count)
	}
}

// TestSinkPanicDoesNotPropagate 通知器 panic 被兜底恢复，不击穿引擎 goroutine。
func TestSinkPanicDoesNotPropagate(t *testing.T) {
	st := newNotifyStore(t)
	broker := event.New()
	sink := newTestSink(st, broker, &fakeMailer{configured: true, panicNow: true}, "", "")

	// 若 recover 失效，panic 会直接让测试进程失败。
	sink.OnFire(context.Background(), sampleFireEvent([]string{model.ChannelEmail}))
}

// TestAdminEmailFallback 未配置静态收件人时回退启用中的 admin 邮箱，停用用户排除。
func TestAdminEmailFallback(t *testing.T) {
	st := newNotifyStore(t)
	var adminRole, viewerRole model.Role
	st.DB.Where("code = ?", model.RoleAdmin).First(&adminRole)
	st.DB.Where("code = ?", model.RoleViewer).First(&viewerRole)
	users := []model.User{
		{Email: "admin-on@example.com", RoleID: adminRole.ID, Status: model.UserStatusEnabled},
		{Email: "admin-off@example.com", RoleID: adminRole.ID, Status: model.UserStatusDisabled},
		{Email: "viewer@example.com", RoleID: viewerRole.ID, Status: model.UserStatusEnabled},
	}
	for i := range users {
		if err := st.DB.Create(&users[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	sink := newTestSink(st, event.New(), &fakeMailer{configured: true}, "", "")
	got := sink.resolveRecipients()
	if len(got) != 1 || got[0] != "admin-on@example.com" {
		t.Fatalf("应只回退启用中的 admin，实际 %v", got)
	}
}

// TestWebhookPayload 断言外发载荷字段稳定可被第三方消费。
func TestWebhookPayload(t *testing.T) {
	st := newNotifyStore(t)
	broker := event.New()
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	sink := newTestSink(st, broker, &fakeMailer{configured: true}, srv.URL, "")
	sink.OnFire(context.Background(), sampleFireEvent([]string{model.ChannelWebhook}))

	if body["status"] != model.AlertStatusFiring || body["rule_name"] != "cpu" ||
		body["node_id"] != float64(7) || body["metric"] != model.MetricNodeCPU {
		t.Fatalf("webhook 载荷字段错误: %+v", body)
	}
}

// TestWebhookRuleURLOverridesGlobal 规则级 WebhookURL 非空时必须覆盖全局配置，
// 请求只发往规则级地址，全局地址一次都不应被命中。
func TestWebhookRuleURLOverridesGlobal(t *testing.T) {
	st := newNotifyStore(t)
	broker := event.New()
	var globalHits, ruleHits int
	globalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		globalHits++
		w.WriteHeader(http.StatusOK)
	}))
	defer globalSrv.Close()
	ruleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ruleHits++
		w.WriteHeader(http.StatusOK)
	}))
	defer ruleSrv.Close()

	// Sink 装配全局地址；事件携带规则级地址。
	sink := newTestSink(st, broker, &fakeMailer{configured: true}, globalSrv.URL, "")
	ev := sampleFireEvent([]string{model.ChannelWebhook})
	ev.WebhookURL = ruleSrv.URL
	sink.OnFire(context.Background(), ev)

	if ruleHits != 1 || globalHits != 0 {
		t.Fatalf("应只命中规则级地址，ruleHits=%d globalHits=%d", ruleHits, globalHits)
	}
	var row model.AlertEvent
	if err := st.DB.First(&row).Error; err != nil {
		t.Fatalf("事件应落库: %v", err)
	}
	if got := decodeJSONChannels(row.ChannelsSent); len(got) != 1 || got[0] != model.ChannelWebhook {
		t.Fatalf("webhook 应记成功，sent=%v", got)
	}
}

// TestWebhookBlankRuleURLFallsBackGlobal 规则级地址留空（含纯空白）时回退全局配置。
func TestWebhookBlankRuleURLFallsBackGlobal(t *testing.T) {
	st := newNotifyStore(t)
	broker := event.New()
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	sink := newTestSink(st, broker, &fakeMailer{configured: true}, srv.URL, "")
	ev := sampleFireEvent([]string{model.ChannelWebhook})
	ev.WebhookURL = "   "
	sink.OnFire(context.Background(), ev)

	if hits != 1 {
		t.Fatalf("规则级空白时应回退全局地址并命中 1 次，实际 %d", hits)
	}
}

// TestBuildAlertHTML 阈值类渲染条件/观测值，状态类隐藏条件行，恢复事件带恢复时间与节点兜底名。
func TestBuildAlertHTML(t *testing.T) {
	now := time.Date(2026, 12, 10, 19, 30, 0, 0, time.UTC)
	resolvedAt := now.Add(5 * time.Minute)

	firing := &model.AlertEvent{
		RuleID: 1, RuleName: "cpu", NodeID: 7, NodeName: "node7",
		Metric: model.MetricNodeCPU, Operator: model.OperatorGTE,
		ObservedValue: 92, Threshold: 80, Severity: model.SeverityCritical,
		Status: model.AlertStatusFiring, Message: "越限", FiredAt: now,
	}
	html := buildAlertHTML(firing)
	// html/template 会把文本上下文里的 > 转义为 &gt;，浏览器渲染后仍显示 >= 80。
	for _, want := range []string{"&gt;= 80", "92", "告警触发", "严重", "node7"} {
		if !strings.Contains(html, want) {
			t.Fatalf("阈值类告警邮件缺少 %q，片段: %.300s", want, html)
		}
	}

	stateEv := &model.AlertEvent{
		RuleName: "离线", NodeID: 3, Metric: model.MetricNodeOffline,
		Severity: model.SeverityWarning, Status: model.AlertStatusResolved,
		Message: "恢复", FiredAt: now, ResolvedAt: &resolvedAt,
	}
	html2 := buildAlertHTML(stateEv)
	if strings.Contains(html2, "触发条件") {
		t.Fatal("状态类指标不应渲染触发条件行")
	}
	if !strings.Contains(html2, "告警恢复") || !strings.Contains(html2, "节点 #3") {
		t.Fatalf("恢复邮件应含状态文本与节点兜底名，片段: %.300s", html2)
	}
	if !strings.Contains(html2, "2026-12-10 19:35:00") {
		t.Fatalf("恢复邮件应含本地化恢复时间，片段: %.300s", html2)
	}
}
