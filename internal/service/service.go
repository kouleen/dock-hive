// Package service 编排 Docker SDK 调用、审计落库与事件推送，是 API 层与底层客户端之间的业务层。
package service

import (
	"context"
	"sync"
	"time"

	"github.com/kouleen/dock-hive/internal/auth"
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
	history   HistoryProvider

	// 认证相关：内存会话与验证码缓存，进程重启即失效（用户确认的设计）。
	sessions    *auth.ExpireMap[string, Session]
	verifyCodes *auth.ExpireMap[string, string]
	resendGuard *auth.ExpireMap[string, struct{}]
	mailer      codeSender

	// composeBinaryCache 按节点 ID 缓存探测到的 compose CLI 形态（docker compose / docker-compose），
	// sync.Map 零值可用，无需在 New 中初始化；仅缓存成功结果，失败不缓存以便节点装好后免重启生效。
	composeBinaryCache sync.Map
}

// New 创建业务服务。
func New(cfg *config.Config, st *store.Store, mgr *dockclient.Manager, b *event.Broker) *Service {
	return &Service{
		cfg:         cfg,
		store:       st,
		manager:     mgr,
		broker:      b,
		sessions:    auth.NewExpireMap[string, Session](),
		verifyCodes: auth.NewExpireMap[string, string](),
		resendGuard: auth.NewExpireMap[string, struct{}](),
		mailer:      auth.NewMailer(cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPUser, cfg.SMTPPassword, cfg.SMTPFrom),
	}
}

// SetMailer 替换发信实现，仅供测试注入内存假发信器。
func (s *Service) SetMailer(m codeSender) { s.mailer = m }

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

// SetHistoryProvider 注入持有环形缓冲的采样器，使 HTTP 层能查询节点历史序列。
func (s *Service) SetHistoryProvider(p HistoryProvider) { s.history = p }

// MetricsHistory 返回某节点的历史指标序列；未接入采样器时返回空切片/空 map（非 null），
// 前端据此显示「采集中」空态而非伪造零值点。
func (s *Service) MetricsHistory(nodeID uint) dockclient.MetricsHistory {
	empty := dockclient.MetricsHistory{
		NodeStats:      []*dockclient.NodeStats{},
		ContainerStats: map[string][]*dockclient.ContainerStats{},
	}
	if s.history == nil {
		return empty
	}
	return s.history.MetricsHistory(nodeID)
}

// recordAudit 写入一条审计日志并广播审计事件；审计自身失败不阻断主流程。
// Actor 从 ctx 中的会话提取（操作人邮箱），无会话时记 system。
func (s *Service) recordAudit(ctx context.Context, nodeID uint, nodeName, resourceType, resourceName, action, detail string, err error) {
	rec := model.AuditLog{
		Actor:        ActorFromContext(ctx),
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
