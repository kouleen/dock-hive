package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/store"
)

func validAlertRuleInput() *model.AlertRuleInput {
	enabled := true
	return &model.AlertRuleInput{
		Name:            "节点 CPU 高水位",
		Enabled:         &enabled,
		TargetType:      model.AlertTargetNode,
		Metric:          model.MetricNodeCPU,
		NodeID:          0,
		Operator:        model.OperatorGTE,
		Threshold:       80,
		DurationSeconds: 60,
		Severity:        model.SeverityWarning,
		Channels:        []string{model.ChannelInPanel},
		CooldownSeconds: 300,
	}
}

// TestValidateAlertRule TR-3.1：纯函数校验覆盖合法/非法各分支，非法入参不得落库
// （落库由 CreateAlertRule 在 validate 通过后才执行，本用例只断言校验拦截）。
func TestValidateAlertRule(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(in *model.AlertRuleInput)
		wantErr bool
	}{
		{"合法节点阈值规则", func(in *model.AlertRuleInput) {}, false},
		{"合法节点离线状态规则", func(in *model.AlertRuleInput) {
			in.Metric = model.MetricNodeOffline
			in.Operator = ""
			in.Threshold = 0
		}, false},
		{"合法容器退出规则", func(in *model.AlertRuleInput) {
			in.TargetType = model.AlertTargetContainer
			in.Metric = model.MetricContainerExited
			in.Operator = ""
			in.Threshold = 0
			in.ContainerMatch = "web"
		}, false},
		{"名称为空", func(in *model.AlertRuleInput) { in.Name = "  " }, true},
		{"未知指标", func(in *model.AlertRuleInput) { in.Metric = "node.gpu" }, true},
		{"目标类型与指标不匹配", func(in *model.AlertRuleInput) {
			in.TargetType = model.AlertTargetContainer
			in.ContainerMatch = "web"
		}, true},
		{"阈值规则缺比较符", func(in *model.AlertRuleInput) { in.Operator = "" }, true},
		{"状态规则带比较符", func(in *model.AlertRuleInput) {
			in.Metric = model.MetricNodeOffline
			in.Operator = model.OperatorGT
		}, true},
		{"容器规则缺容器名匹配", func(in *model.AlertRuleInput) {
			in.TargetType = model.AlertTargetContainer
			in.Metric = model.MetricContainerCPU
			in.ContainerMatch = ""
		}, true},
		{"负持续时长", func(in *model.AlertRuleInput) { in.DurationSeconds = -1 }, true},
		{"负冷却时间", func(in *model.AlertRuleInput) { in.CooldownSeconds = -1 }, true},
		{"非法级别", func(in *model.AlertRuleInput) { in.Severity = "p0" }, true},
		{"通道为空", func(in *model.AlertRuleInput) { in.Channels = nil }, true},
		{"非法通道", func(in *model.AlertRuleInput) { in.Channels = []string{"sms"} }, true},
		{"通道重复", func(in *model.AlertRuleInput) {
			in.Channels = []string{model.ChannelInPanel, model.ChannelInPanel}
		}, true},
		{"webhook 留空合法（回退全局）", func(in *model.AlertRuleInput) {
			in.Channels = []string{model.ChannelWebhook}
		}, false},
		{"webhook 合法 https 规则级地址", func(in *model.AlertRuleInput) {
			in.Channels = []string{model.ChannelWebhook}
			in.WebhookURL = "  https://hooks.example.com/alert/1  "
		}, false},
		{"webhook 非法协议", func(in *model.AlertRuleInput) {
			in.Channels = []string{model.ChannelWebhook}
			in.WebhookURL = "ftp://hooks.example.com/1"
		}, true},
		{"webhook 缺主机名", func(in *model.AlertRuleInput) {
			in.Channels = []string{model.ChannelWebhook}
			in.WebhookURL = "https://"
		}, true},
		{"未选 webhook 时地址不校验", func(in *model.AlertRuleInput) {
			in.WebhookURL = "not-a-url"
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := validAlertRuleInput()
			tc.mutate(in)
			err := validateAlertRule(in)
			if (err != nil) != tc.wantErr {
				t.Fatalf("validateAlertRule() err = %v, wantErr = %v", err, tc.wantErr)
			}
		})
	}
}

type alertRuleFixture struct {
	svc      *Service
	st       *store.Store
	admin    Session
	operator Session
	node     model.Node
}

func newAlertRuleFixture(t *testing.T) *alertRuleFixture {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/alert-rule.db")
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := New(&config.Config{SessionTTL: time.Hour}, st, dockclient.NewManager(nil), event.New())

	var adminRole, operatorRole model.Role
	st.DB.Where("code = ?", model.RoleAdmin).First(&adminRole)
	st.DB.Where("code = ?", model.RoleOperator).First(&operatorRole)

	adminUser := model.User{Email: "admin@example.com", DisplayName: "admin", RoleID: adminRole.ID, Status: model.UserStatusEnabled}
	opUser := model.User{Email: "op@example.com", DisplayName: "op", RoleID: operatorRole.ID, Status: model.UserStatusEnabled}
	if err := st.DB.Create(&adminUser).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB.Create(&opUser).Error; err != nil {
		t.Fatal(err)
	}
	node := model.Node{Name: "admin-owned", Mode: model.NodeModeLocal, Status: model.StatusOnline, CreatedBy: adminUser.ID}
	if err := st.DB.Create(&node).Error; err != nil {
		t.Fatal(err)
	}
	return &alertRuleFixture{
		svc:      svc,
		st:       st,
		admin:    Session{UserID: adminUser.ID, Email: adminUser.Email},
		operator: Session{UserID: opUser.ID, Email: opUser.Email},
		node:     node,
	}
}

// TestAlertRuleCRUDAndScope TR-3.2：全局规则仅 admin；scope 外节点规则被拒；授权后可写。
func TestAlertRuleCRUDAndScope(t *testing.T) {
	f := newAlertRuleFixture(t)
	ctx := context.Background()

	// admin 建全局规则与节点规则均成功。
	global := validAlertRuleInput()
	global.Channels = []string{model.ChannelInPanel, model.ChannelWebhook}
	global.WebhookURL = "  https://hooks.example.com/global  "
	view, err := f.svc.CreateAlertRule(ctx, global, f.admin)
	if err != nil {
		t.Fatalf("admin 建全局规则失败: %v", err)
	}
	if len(view.Channels) != 2 || view.DurationSeconds != 60 {
		t.Fatalf("规则视图映射错误: %+v", view)
	}
	// ToModel trim 后经 ToView 原样回传，证明规则级地址全链路透传。
	if view.WebhookURL != "https://hooks.example.com/global" {
		t.Fatalf("WebhookURL 透传/trim 错误: %q", view.WebhookURL)
	}

	nodeRule := validAlertRuleInput()
	nodeRule.Name = "节点内存规则"
	nodeRule.Metric = model.MetricNodeMem
	nodeRule.NodeID = f.node.ID
	if _, err := f.svc.CreateAlertRule(ctx, nodeRule, f.admin); err != nil {
		t.Fatalf("admin 建节点规则失败: %v", err)
	}

	// operator 空 scope：全局规则与 admin 节点规则都被拒。
	if _, err := f.svc.CreateAlertRule(ctx, validAlertRuleInput(), f.operator); !errors.Is(err, ErrAlertRuleForbidden) {
		t.Fatalf("operator 建全局规则应 forbidden，实际 %v", err)
	}
	opNodeRule := validAlertRuleInput()
	opNodeRule.NodeID = f.node.ID
	if _, err := f.svc.CreateAlertRule(ctx, opNodeRule, f.operator); !errors.Is(err, ErrAlertRuleForbidden) {
		t.Fatalf("operator 建 scope 外节点规则应 forbidden，实际 %v", err)
	}

	// admin 关联不存在节点 → 404 语义错误。
	missing := validAlertRuleInput()
	missing.NodeID = 999999
	if _, err := f.svc.CreateAlertRule(ctx, missing, f.admin); !errors.Is(err, ErrAlertNodeNotFound) {
		t.Fatalf("关联节点不存在应 ErrAlertNodeNotFound，实际 %v", err)
	}

	// 给 operator 追加节点授权后可建该节点规则，但仍不能碰全局规则。
	if err := f.st.DB.Create(&model.UserNode{UserID: f.operator.UserID, NodeID: f.node.ID}).Error; err != nil {
		t.Fatal(err)
	}
	granted := validAlertRuleInput()
	granted.Name = "operator 节点规则"
	granted.NodeID = f.node.ID
	if _, err := f.svc.CreateAlertRule(ctx, granted, f.operator); err != nil {
		t.Fatalf("授权后 operator 应可建节点规则，实际 %v", err)
	}

	// operator 不能编辑/删除 admin 的全局规则。
	if _, err := f.svc.UpdateAlertRule(ctx, view.ID, validAlertRuleInput(), f.operator); !errors.Is(err, ErrAlertRuleForbidden) {
		t.Fatalf("operator 改全局规则应 forbidden，实际 %v", err)
	}
	if err := f.svc.DeleteAlertRule(ctx, view.ID, f.operator); !errors.Is(err, ErrAlertRuleForbidden) {
		t.Fatalf("operator 删全局规则应 forbidden，实际 %v", err)
	}

	// 不存在的规则返回 not found。
	if _, err := f.svc.SetAlertRuleEnabled(ctx, 999999, false, f.admin); !errors.Is(err, ErrAlertRuleNotFound) {
		t.Fatalf("不存在规则应 ErrAlertRuleNotFound，实际 %v", err)
	}

	// 启停与删除走通。
	toggled, err := f.svc.SetAlertRuleEnabled(ctx, view.ID, false, f.admin)
	if err != nil {
		t.Fatalf("停用规则失败: %v", err)
	}
	if toggled.Enabled {
		t.Fatal("停用后 Enabled 应为 false")
	}
	if err := f.svc.DeleteAlertRule(ctx, view.ID, f.admin); err != nil {
		t.Fatalf("admin 删除规则失败: %v", err)
	}
}

// TestAlertRuleListRespectsScope 非 admin 只见全局规则与 scope 内节点规则。
func TestAlertRuleListRespectsScope(t *testing.T) {
	f := newAlertRuleFixture(t)
	ctx := context.Background()

	global := validAlertRuleInput()
	if _, err := f.svc.CreateAlertRule(ctx, global, f.admin); err != nil {
		t.Fatal(err)
	}
	nodeRule := validAlertRuleInput()
	nodeRule.Name = "admin 节点规则"
	nodeRule.NodeID = f.node.ID
	if _, err := f.svc.CreateAlertRule(ctx, nodeRule, f.admin); err != nil {
		t.Fatal(err)
	}

	opScope, err := f.svc.ResolveNodeScope(f.operator)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := f.svc.ListAlertRules(opScope)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 1 || rules[0].NodeID != 0 {
		t.Fatalf("空 scope operator 应只见全局规则，实际 %+v", rules)
	}

	adminScope, err := f.svc.ResolveNodeScope(f.admin)
	if err != nil {
		t.Fatal(err)
	}
	all, err := f.svc.ListAlertRules(adminScope)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("admin 应见全部 2 条规则，实际 %d", len(all))
	}
}

// TestAlertRuleWritesAudit TR-3.3：创建/更新/启停/删除均写 ResourceAlert 审计且 Actor 正确。
func TestAlertRuleWritesAudit(t *testing.T) {
	f := newAlertRuleFixture(t)
	sessCtx := ContextWithSession(context.Background(), f.admin)

	view, err := f.svc.CreateAlertRule(sessCtx, validAlertRuleInput(), f.admin)
	if err != nil {
		t.Fatal(err)
	}
	updated := validAlertRuleInput()
	updated.Name = "改名后的规则"
	if _, err := f.svc.UpdateAlertRule(sessCtx, view.ID, updated, f.admin); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SetAlertRuleEnabled(sessCtx, view.ID, false, f.admin); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.DeleteAlertRule(sessCtx, view.ID, f.admin); err != nil {
		t.Fatal(err)
	}

	var logs []model.AuditLog
	if err := f.st.DB.Where("resource_type = ?", model.ResourceAlert).Order("id asc").Find(&logs).Error; err != nil {
		t.Fatal(err)
	}
	wantActions := []string{
		"alert.rule.create", "alert.rule.update", "alert.rule.disable", "alert.rule.delete",
	}
	if len(logs) != len(wantActions) {
		t.Fatalf("应写 %d 条告警审计，实际 %d", len(wantActions), len(logs))
	}
	for i, action := range wantActions {
		if logs[i].Action != action {
			t.Fatalf("第 %d 条审计 action 应为 %s，实际 %s", i, action, logs[i].Action)
		}
		if logs[i].Actor != f.admin.Email {
			t.Fatalf("审计 Actor 应为 %s，实际 %s", f.admin.Email, logs[i].Actor)
		}
	}
}
