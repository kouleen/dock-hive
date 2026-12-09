// Package service 编排 Docker SDK 调用、审计落库与事件推送，是 API 层与底层客户端之间的业务层。
package service

import (
	"time"

	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/store"
)

// Service 聚合全部业务依赖。
type Service struct {
	cfg       *config.Config
	store     *store.Store
	manager   *dockclient.Manager
	broker    *event.Broker
	snapshots SnapshotProvider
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

// SSEKeepAlive 暴露 SSE 保活心跳间隔给 HTTP 层；0 表示禁用心跳。
func (s *Service) SSEKeepAlive() time.Duration { return s.cfg.SSEKeepAlive }

// SetSnapshotProvider 注入后台采样器，使 HTTP 层能读取内存中的最近一次采样。
func (s *Service) SetSnapshotProvider(p SnapshotProvider) { s.snapshots = p }

// Snapshot 返回某节点内存缓存的最近一次采样；未接入采样器或尚无数据时返回零值。
func (s *Service) Snapshot(nodeID uint) (*dockclient.NodeStats, map[string]*dockclient.ContainerStats, time.Time) {
	if s.snapshots == nil {
		return nil, nil, time.Time{}
	}
	return s.snapshots.Snapshot(nodeID)
}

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
