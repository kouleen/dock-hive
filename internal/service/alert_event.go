package service

import (
	"github.com/kouleen/dock-hive/internal/model"
)

// 告警事件分页参数安全边界，与审计接口口径一致。
const (
	defaultAlertEventPageSize = 20
	maxAlertEventPageSize     = 200
)

// AlertEventFilter 告警事件查询条件：状态/级别过滤 + 分页；空字符串表示不过滤。
type AlertEventFilter struct {
	Status   string
	Severity string
	Page     int
	PageSize int
}

// Normalize 把分页参数夹到合法区间，供 handler 与 service 复用同一口径。
func (f *AlertEventFilter) Normalize() {
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PageSize < 1 || f.PageSize > maxAlertEventPageSize {
		f.PageSize = defaultAlertEventPageSize
	}
}

// ListAlertEvents 分页查询告警事件。非 admin 强制约束在 NodeScope 内：
// 空 scope 直接返回空页（事件 NodeID 始终为具体节点，不存在 0 号全局事件）。
func (s *Service) ListAlertEvents(scope *NodeScope, filter AlertEventFilter) ([]model.AlertEventView, int64, error) {
	filter.Normalize()
	query := s.store.DB.Model(&model.AlertEvent{})

	if scope != nil && !scope.All {
		if len(scope.IDs) == 0 {
			return []model.AlertEventView{}, 0, nil
		}
		ids := make([]uint, 0, len(scope.IDs))
		for id := range scope.IDs {
			ids = append(ids, id)
		}
		query = query.Where("node_id IN ?", ids)
	}

	if filter.Status != "" {
		query = query.Where("status = ?", filter.Status)
	}
	if filter.Severity != "" {
		query = query.Where("severity = ?", filter.Severity)
	}

	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	var events []model.AlertEvent
	if err := query.Order("id desc").
		Offset((filter.Page - 1) * filter.PageSize).
		Limit(filter.PageSize).
		Find(&events).Error; err != nil {
		return nil, 0, err
	}
	views := make([]model.AlertEventView, 0, len(events))
	for _, ev := range events {
		views = append(views, ev.ToView())
	}
	return views, total, nil
}
