package metricstore

import (
	"context"
	"log"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/model"
)

const (
	// insertBatchSize 单事务批量插入的分片大小：SQLite 单条 INSERT 变量上限约 999，
	// 宽表列数多，500 行一批既避开变量上限，又把一天数万点的写入压缩到少量事务。
	insertBatchSize = 500
	// maxBufferedPoints 内存队列的兜底上限：数据库持续不可用时保护进程内存，
	// 超出后丢弃最旧帧（实时链路与环形缓冲不受影响），4 节点 5s 节奏下约可缓冲 7 小时。
	maxBufferedPoints = 20000
)

// Store 指标点温数据层：采样帧先进内存队列，定时以单事务批量刷盘，
// 并按保留期淘汰过期行。所有方法并发安全，写入路径的错误只记录日志、不向采样链路传播。
type Store struct {
	db            *gorm.DB
	retention     time.Duration
	flushInterval time.Duration

	mu     sync.Mutex
	buffer []model.MetricPoint
}

// New 创建持久化组件；retention/flushInterval 已在 config 层保证为正值。
func New(db *gorm.DB, retention, flushInterval time.Duration) *Store {
	return &Store{
		db:            db,
		retention:     retention,
		flushInterval: flushInterval,
		buffer:        make([]model.MetricPoint, 0, insertBatchSize),
	}
}

// RecordNode 把一帧节点级采样放入内存队列；nil 帧直接忽略。
// 队列触达兜底上限时丢弃最旧帧，保证数据库故障不会反噬进程内存。
func (s *Store) RecordNode(nodeID uint, stats *dockclient.NodeStats) {
	if stats == nil {
		return
	}
	point := toMetricPoint(nodeID, stats)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.buffer) >= maxBufferedPoints {
		// 原地左移一位并追加，复用同一底层数组，长度恒定在上限。
		s.buffer = append(s.buffer[1:], point)
		return
	}
	s.buffer = append(s.buffer, point)
}

// Flush 把队列中的待写点整批换成新切片后，在单事务内分片插入。
// 写入失败时把原批次重新放回队列队首，等待下一轮重试，不丢点（队列超上限的兜底丢弃除外）。
func (s *Store) Flush() error {
	s.mu.Lock()
	if len(s.buffer) == 0 {
		s.mu.Unlock()
		return nil
	}
	pending := s.buffer
	s.buffer = make([]model.MetricPoint, 0, insertBatchSize)
	s.mu.Unlock()

	err := s.db.Transaction(func(tx *gorm.DB) error {
		return tx.CreateInBatches(&pending, insertBatchSize).Error
	})
	if err != nil {
		s.mu.Lock()
		s.buffer = append(pending, s.buffer...)
		s.mu.Unlock()
		return err
	}
	return nil
}

// Prune 删除 sampled_at 早于 now-retention 的全部点；
// 依赖 sampled_at 单列索引，过期窗口外的删除范围随时间稳定推进，不会全表扫描。
func (s *Store) Prune(now time.Time) error {
	cutoff := expiredBefore(now, s.retention)
	return s.db.Where("sampled_at < ?", cutoff).Delete(&model.MetricPoint{}).Error
}

// Run 阻塞运行刷盘/淘汰循环直到 ctx 取消；退出前做最后一次刷盘，
// 尽量把不足一个刷盘间隔的尾部点落库。调用方应保证 ctx 取消后、数据库关闭前等待本方法返回。
func (s *Store) Run(ctx context.Context) {
	ticker := time.NewTicker(s.flushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			if err := s.Flush(); err != nil {
				log.Printf("指标点退出前最后刷盘失败: %v", err)
			}
			return
		case <-ticker.C:
			if err := s.Flush(); err != nil {
				log.Printf("指标点批量刷盘失败，批次已回队等待重试: %v", err)
			}
			if err := s.Prune(time.Now()); err != nil {
				log.Printf("指标点过期淘汰失败: %v", err)
			}
		}
	}
}

// QueryNodePoints 查询某节点 [from, to) 时间范围内的节点级点，按采样时间升序返回 DTO。
// to 为零值时不加上界；limit > 0 时只返回窗口内最新的 limit 个点（内部先 DESC 取数再翻转），
// 用于重启后回填最近一段曲线，避免把 24h 全量点灌给只消费最近 720 点的前端。
func (s *Store) QueryNodePoints(nodeID uint, from, to time.Time, limit int) ([]*dockclient.NodeStats, error) {
	query := s.db.Where("node_id = ? AND sampled_at >= ?", nodeID, from)
	if !to.IsZero() {
		query = query.Where("sampled_at < ?", to)
	}
	if limit > 0 {
		query = query.Order("sampled_at DESC").Limit(limit)
	} else {
		query = query.Order("sampled_at ASC")
	}

	var rows []model.MetricPoint
	if err := query.Find(&rows).Error; err != nil {
		return nil, err
	}

	out := make([]*dockclient.NodeStats, 0, len(rows))
	if limit > 0 {
		// DESC 取到的是最新 N 个，翻转回升序后才能与环形缓冲无缝拼接。
		for i := len(rows) - 1; i >= 0; i-- {
			out = append(out, toNodeStats(rows[i]))
		}
	} else {
		for i := range rows {
			out = append(out, toNodeStats(rows[i]))
		}
	}
	return out, nil
}
