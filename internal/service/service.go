// Package service 编排 Docker SDK 调用、审计落库与事件推送，是 API 层与底层客户端之间的业务层。
package service

import (
	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/store"
)

// Service 聚合全部业务依赖。
type Service struct {
	cfg     *config.Config
	store   *store.Store
	manager *dockclient.Manager
	broker  *event.Broker
}

// New 创建业务服务。
func New(cfg *config.Config, st *store.Store, mgr *dockclient.Manager, b *event.Broker) *Service {
	return &Service{cfg: cfg, store: st, manager: mgr, broker: b}
}

// Manager 暴露客户端管理器给需要直连的处理器（如日志流）。
func (s *Service) Manager() *dockclient.Manager { return s.manager }

// Store 暴露存储给处理器（如审计查询）。
func (s *Service) Store() *store.Store { return s.store }

// Broker 暴露事件总线。
func (s *Service) Broker() *event.Broker { return s.broker }

// recordAudit 写入一条审计日志并广播审计事件；审计自身失败不阻断主流程。
func (s *Service) recordAudit(nodeID uint, nodeName, resourceType, resourceName, action, detail string, err error) {
	rec := model.AuditLog{
		NodeID:       nodeID,
		NodeName:     nodeName,
		ResourceType: resourceType,
		ResourceName: resourceName,
		Action:       action,
		Detail:       detail,
		Status:       model.AuditSuccess,
	}
	if err != nil {
		rec.Status = model.AuditFailed
		rec.ErrorMessage = truncate(err.Error(), 1000)
	}
	if dbErr := s.store.DB.Create(&rec).Error; dbErr == nil {
		s.broker.Publish(event.Event{Type: event.TypeAudit, Data: rec})
	}
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}
