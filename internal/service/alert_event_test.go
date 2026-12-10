package service

import (
	"testing"

	"github.com/kouleen/dock-hive/internal/model"
)

func seedAlertEvents(t *testing.T, fx *alertRuleFixture) {
	t.Helper()
	other1 := model.Node{Name: "node-b", Mode: model.NodeModeLocal, Status: model.StatusOnline}
	other2 := model.Node{Name: "node-c", Mode: model.NodeModeLocal, Status: model.StatusOnline}
	if err := fx.st.DB.Create(&other1).Error; err != nil {
		t.Fatal(err)
	}
	if err := fx.st.DB.Create(&other2).Error; err != nil {
		t.Fatal(err)
	}
	events := []model.AlertEvent{
		{RuleID: 1, RuleName: "r1", NodeID: fx.node.ID, Metric: model.MetricNodeCPU,
			Severity: model.SeverityCritical, Status: model.AlertStatusFiring, Message: "a"},
		{RuleID: 1, RuleName: "r1", NodeID: other1.ID, Metric: model.MetricNodeMem,
			Severity: model.SeverityWarning, Status: model.AlertStatusResolved, Message: "b"},
		{RuleID: 1, RuleName: "r1", NodeID: other2.ID, Metric: model.MetricNodeCPU,
			Severity: model.SeverityInfo, Status: model.AlertStatusFiring, Message: "c"},
	}
	for i := range events {
		if err := fx.st.DB.Create(&events[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
}

// TestListAlertEventsScope TR-5.2：admin 全量；普通用户强制 scope；空 scope 空页。
func TestListAlertEventsScope(t *testing.T) {
	fx := newAlertRuleFixture(t)
	seedAlertEvents(t, fx)

	// admin 全量。
	items, total, err := fx.svc.ListAlertEvents(&NodeScope{All: true}, AlertEventFilter{Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(items) != 3 {
		t.Fatalf("admin 应见全部 3 条，total=%d len=%d", total, len(items))
	}

	// 普通用户限定单节点。
	items, total, err = fx.svc.ListAlertEvents(
		&NodeScope{IDs: map[uint]struct{}{fx.node.ID: {}}},
		AlertEventFilter{Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(items) != 1 || items[0].NodeID != fx.node.ID {
		t.Fatalf("scope 内应只见节点 %d 的 1 条，total=%d items=%+v", fx.node.ID, total, items)
	}

	// 空 scope 直接空页，不查全表。
	items, total, err = fx.svc.ListAlertEvents(
		&NodeScope{IDs: map[uint]struct{}{}},
		AlertEventFilter{Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 || len(items) != 0 {
		t.Fatalf("空 scope 应返回空页，total=%d len=%d", total, len(items))
	}
}

// TestListAlertEventsFilterAndPagination 状态/级别过滤与分页口径。
func TestListAlertEventsFilterAndPagination(t *testing.T) {
	fx := newAlertRuleFixture(t)
	seedAlertEvents(t, fx)

	items, total, err := fx.svc.ListAlertEvents(&NodeScope{All: true}, AlertEventFilter{
		Status: model.AlertStatusFiring, Page: 1, PageSize: 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(items) != 2 {
		t.Fatalf("firing 过滤应剩 2 条，total=%d len=%d", total, len(items))
	}

	items, total, err = fx.svc.ListAlertEvents(&NodeScope{All: true}, AlertEventFilter{
		Severity: model.SeverityCritical, Page: 1, PageSize: 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || items[0].Severity != model.SeverityCritical {
		t.Fatalf("critical 过滤应剩 1 条，total=%d", total)
	}

	// 分页：page_size=2 时首屏 2 条、总数仍为 3。
	items, total, err = fx.svc.ListAlertEvents(&NodeScope{All: true}, AlertEventFilter{
		Page: 1, PageSize: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(items) != 2 {
		t.Fatalf("分页首屏应 2 条且 total=3，total=%d len=%d", total, len(items))
	}

	// 非法分页参数回退默认值，不报错。
	items, _, err = fx.svc.ListAlertEvents(&NodeScope{All: true}, AlertEventFilter{
		Page: 0, PageSize: 9999,
	})
	if err != nil || len(items) != 3 {
		t.Fatalf("非法分页应夹到合法区间返回全量，err=%v len=%d", err, len(items))
	}
}

// TestAlertEventViewDecodesChannels 视图把通道 JSON 文本解码为数组（非 null）。
func TestAlertEventViewDecodesChannels(t *testing.T) {
	fx := newAlertRuleFixture(t)
	ev := model.AlertEvent{
		RuleID: 1, RuleName: "r1", NodeID: fx.node.ID, Metric: model.MetricNodeCPU,
		Severity: model.SeverityWarning, Status: model.AlertStatusFiring,
		ChannelsSent:   `["in_panel"]`,
		ChannelsFailed: `[]`,
	}
	if err := fx.st.DB.Create(&ev).Error; err != nil {
		t.Fatal(err)
	}
	items, _, err := fx.svc.ListAlertEvents(&NodeScope{All: true}, AlertEventFilter{Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("应返回 1 条，实际 %d", len(items))
	}
	if len(items[0].ChannelsSent) != 1 || items[0].ChannelsSent[0] != model.ChannelInPanel {
		t.Fatalf("成功通道应解码为数组，实际 %+v", items[0].ChannelsSent)
	}
	if items[0].ChannelsFailed == nil {
		t.Fatal("空通道也应下发空数组而非 null")
	}
}
