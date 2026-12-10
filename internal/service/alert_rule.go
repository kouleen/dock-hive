package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/kouleen/dock-hive/internal/model"
)

// 告警规则业务错误：handler 据此映射 403/404，其余错误按 400 处理。
var (
	// ErrAlertRuleForbidden 非 admin 越权操作全局规则或 scope 外节点规则。
	ErrAlertRuleForbidden = errors.New("无权操作该节点范围的告警规则")
	// ErrAlertRuleNotFound 规则不存在。
	ErrAlertRuleNotFound = errors.New("告警规则不存在")
	// ErrAlertNodeNotFound 规则关联的节点不存在。
	ErrAlertNodeNotFound = errors.New("告警规则关联的节点不存在")
)

// alertMetricCatalog 指标 → 目标类型的合法归属，校验指标合法性与类型一致性。
var alertMetricCatalog = map[string]string{
	model.MetricNodeOffline:     model.AlertTargetNode,
	model.MetricNodeCPU:         model.AlertTargetNode,
	model.MetricNodeMem:         model.AlertTargetNode,
	model.MetricNodeDockerUsage: model.AlertTargetNode,
	model.MetricContainerCPU:    model.AlertTargetContainer,
	model.MetricContainerMem:    model.AlertTargetContainer,
	model.MetricContainerExited: model.AlertTargetContainer,
}

// stateMetrics 状态类指标：无比较符/阈值，靠事件或运行集合比对触发。
var stateMetrics = map[string]struct{}{
	model.MetricNodeOffline:     {},
	model.MetricContainerExited: {},
}

var validOperators = map[string]struct{}{
	model.OperatorGT: {}, model.OperatorGTE: {},
	model.OperatorLT: {}, model.OperatorLTE: {},
}

var validSeverities = map[string]struct{}{
	model.SeverityInfo: {}, model.SeverityWarning: {}, model.SeverityCritical: {},
}

var validChannels = map[string]struct{}{
	model.ChannelInPanel: {}, model.ChannelEmail: {}, model.ChannelWebhook: {},
}

// validateAlertRule 纯函数校验规则入参（FR-8），不触碰数据库，便于表驱动单测。
func validateAlertRule(in *model.AlertRuleInput) error {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return errors.New("规则名称不能为空")
	}
	if len([]rune(name)) > 128 {
		return errors.New("规则名称不能超过 128 个字符")
	}

	target, ok := alertMetricCatalog[in.Metric]
	if !ok {
		return fmt.Errorf("未知告警指标: %q", in.Metric)
	}
	if in.TargetType != target {
		return fmt.Errorf("目标类型 %q 与指标 %q 不匹配", in.TargetType, in.Metric)
	}

	if _, isState := stateMetrics[in.Metric]; isState {
		if in.Operator != "" {
			return errors.New("状态类指标（离线/退出）不支持比较符")
		}
	} else if _, valid := validOperators[in.Operator]; !valid {
		return errors.New("阈值类指标必须指定合法比较符（>、>=、<、<=）")
	}

	if in.TargetType == model.AlertTargetContainer && strings.TrimSpace(in.ContainerMatch) == "" {
		return errors.New("容器规则必须填写容器名匹配")
	}
	if in.DurationSeconds < 0 {
		return errors.New("持续时长不能为负数")
	}
	if in.CooldownSeconds < 0 {
		return errors.New("冷却时间不能为负数")
	}
	if _, ok := validSeverities[in.Severity]; !ok {
		return fmt.Errorf("非法严重级别: %q", in.Severity)
	}
	if len(in.Channels) == 0 {
		return errors.New("至少选择一个通知通道")
	}
	seen := make(map[string]struct{}, len(in.Channels))
	webhookSelected := false
	for _, ch := range in.Channels {
		if _, ok := validChannels[ch]; !ok {
			return fmt.Errorf("非法通知通道: %q", ch)
		}
		if _, dup := seen[ch]; dup {
			return fmt.Errorf("通知通道重复: %q", ch)
		}
		seen[ch] = struct{}{}
		if ch == model.ChannelWebhook {
			webhookSelected = true
		}
	}
	// 规则级 Webhook 地址可选（留空回退全局环境变量）；填写时必须是合法 http(s) URL。
	if webhookSelected {
		if err := validateWebhookURL(in.WebhookURL); err != nil {
			return err
		}
	}
	return nil
}

// validateWebhookURL 校验规则级 Webhook 地址：空白合法（表示回退全局配置），
// 非空时必须是带主机名的 http/https 绝对地址，长度受库列 512 限制。
func validateWebhookURL(raw string) error {
	addr := strings.TrimSpace(raw)
	if addr == "" {
		return nil
	}
	if len([]rune(addr)) > 512 {
		return errors.New("Webhook 地址不能超过 512 个字符")
	}
	u, err := url.Parse(addr)
	if err != nil {
		return fmt.Errorf("Webhook 地址非法: %v", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("Webhook 地址仅支持 http/https 协议")
	}
	if u.Host == "" {
		return errors.New("Webhook 地址缺少主机名")
	}
	return nil
}

// checkAlertRuleScope 校验会话对规则目标节点的操作权：
// 全局规则（node_id=0）仅 admin；节点规则要求节点在会话 scope 内且真实存在。
func (s *Service) checkAlertRuleScope(sess Session, nodeID uint) error {
	isAdmin, err := s.IsAdmin(sess)
	if err != nil {
		return err
	}
	if nodeID == 0 {
		if !isAdmin {
			return ErrAlertRuleForbidden
		}
		return nil
	}
	if !isAdmin {
		scope, err := s.ResolveNodeScope(sess)
		if err != nil {
			return err
		}
		if !scope.CanAccess(nodeID) {
			return ErrAlertRuleForbidden
		}
	}
	if _, err := s.GetNode(nodeID); err != nil {
		return ErrAlertNodeNotFound
	}
	return nil
}

// nodeNameForAudit 取节点名供审计展示；全局规则或节点已删除时返回空串。
func (s *Service) nodeNameForAudit(nodeID uint) string {
	if nodeID == 0 {
		return ""
	}
	if n, err := s.GetNode(nodeID); err == nil {
		return n.Name
	}
	return ""
}

// ListAlertRules 返回规则视图；非 admin 只能看到全局规则与自身 scope 内节点规则，
// 空 scope 仍可见全局规则（全局规则同样作用于其节点）。
func (s *Service) ListAlertRules(scope *NodeScope) ([]model.AlertRuleView, error) {
	query := s.store.DB.Order("id asc")
	if scope != nil && !scope.All {
		if len(scope.IDs) == 0 {
			query = query.Where("node_id = 0")
		} else {
			ids := make([]uint, 0, len(scope.IDs))
			for id := range scope.IDs {
				ids = append(ids, id)
			}
			query = query.Where("node_id = 0 OR node_id IN ?", ids)
		}
	}

	var rules []model.AlertRule
	if err := query.Find(&rules).Error; err != nil {
		return nil, err
	}
	views := make([]model.AlertRuleView, 0, len(rules))
	for _, r := range rules {
		views = append(views, r.ToView())
	}
	return views, nil
}

// GetAlertRule 按 ID 加载规则，不存在返回 ErrAlertRuleNotFound。
func (s *Service) GetAlertRule(id uint) (*model.AlertRule, error) {
	var r model.AlertRule
	if err := s.store.DB.First(&r, id).Error; err != nil {
		return nil, ErrAlertRuleNotFound
	}
	return &r, nil
}

// CreateAlertRule 校验入参与节点 scope 后落库并写 ResourceAlert 审计。
func (s *Service) CreateAlertRule(ctx context.Context, in *model.AlertRuleInput, sess Session) (*model.AlertRuleView, error) {
	if err := validateAlertRule(in); err != nil {
		return nil, err
	}
	if err := s.checkAlertRuleScope(sess, in.NodeID); err != nil {
		return nil, err
	}

	rule := in.ToModel(sess.UserID)
	if err := s.store.DB.Create(&rule).Error; err != nil {
		return nil, err
	}
	s.recordAudit(ctx, rule.NodeID, s.nodeNameForAudit(rule.NodeID),
		model.ResourceAlert, rule.Name, "alert.rule.create", rule.Metric, nil)
	view := rule.ToView()
	return &view, nil
}

// UpdateAlertRule 全量更新规则；新旧节点目标都须在操作权范围内，
// 防止借编辑把规则挪到 scope 外节点。CreatedBy 不允许通过编辑篡改。
func (s *Service) UpdateAlertRule(ctx context.Context, id uint, in *model.AlertRuleInput, sess Session) (*model.AlertRuleView, error) {
	old, err := s.GetAlertRule(id)
	if err != nil {
		return nil, err
	}
	if err := validateAlertRule(in); err != nil {
		return nil, err
	}
	if err := s.checkAlertRuleScope(sess, old.NodeID); err != nil {
		return nil, err
	}
	if err := s.checkAlertRuleScope(sess, in.NodeID); err != nil {
		return nil, err
	}

	updated := in.ToModel(old.CreatedBy)
	updated.ID = id
	updated.CreatedAt = old.CreatedAt
	if err := s.store.DB.Save(&updated).Error; err != nil {
		return nil, err
	}
	s.recordAudit(ctx, updated.NodeID, s.nodeNameForAudit(updated.NodeID),
		model.ResourceAlert, updated.Name, "alert.rule.update", updated.Metric, nil)
	view := updated.ToView()
	return &view, nil
}

// DeleteAlertRule 删除规则，删除前校验节点 scope。
func (s *Service) DeleteAlertRule(ctx context.Context, id uint, sess Session) error {
	rule, err := s.GetAlertRule(id)
	if err != nil {
		return err
	}
	if err := s.checkAlertRuleScope(sess, rule.NodeID); err != nil {
		return err
	}
	if err := s.store.DB.Delete(&model.AlertRule{}, id).Error; err != nil {
		return err
	}
	s.recordAudit(ctx, rule.NodeID, s.nodeNameForAudit(rule.NodeID),
		model.ResourceAlert, rule.Name, "alert.rule.delete", rule.Metric, nil)
	return nil
}

// SetAlertRuleEnabled 单独启停规则，供开关组件复用，避免整表单提交。
func (s *Service) SetAlertRuleEnabled(ctx context.Context, id uint, enabled bool, sess Session) (*model.AlertRuleView, error) {
	rule, err := s.GetAlertRule(id)
	if err != nil {
		return nil, err
	}
	if err := s.checkAlertRuleScope(sess, rule.NodeID); err != nil {
		return nil, err
	}
	if err := s.store.DB.Model(&model.AlertRule{}).Where("id = ?", id).
		Update("enabled", enabled).Error; err != nil {
		return nil, err
	}
	rule.Enabled = enabled
	action := "alert.rule.enable"
	if !enabled {
		action = "alert.rule.disable"
	}
	s.recordAudit(ctx, rule.NodeID, s.nodeNameForAudit(rule.NodeID),
		model.ResourceAlert, rule.Name, action, rule.Metric, nil)
	view := rule.ToView()
	return &view, nil
}
