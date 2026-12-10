// Package store 负责 SQLite 连接、自动建表与数据访问。
package store

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/kouleen/dock-hive/internal/model"
)

// Store 包装 GORM 句柄。
type Store struct {
	DB *gorm.DB
}

// Open 打开（必要时创建）SQLite 数据库并执行迁移。
func Open(dbPath string) (*Store, error) {
	if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("创建数据库目录失败: %w", err)
		}
	}
	db, err := gorm.Open(sqlite.Open(dbPath+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Warn),
	})
	if err != nil {
		return nil, fmt.Errorf("打开 SQLite 失败: %w", err)
	}
	if err := db.AutoMigrate(
		&model.Node{}, &model.AuditLog{},
		&model.Role{}, &model.User{}, &model.RoleNode{}, &model.UserNode{},
		&model.AlertRule{}, &model.AlertEvent{},
		&model.MetricPoint{},
		&model.BuildRecord{},
	); err != nil {
		return nil, fmt.Errorf("数据库迁移失败: %w", err)
	}
	if err := SeedRoles(db); err != nil {
		return nil, fmt.Errorf("内置角色播种失败: %w", err)
	}
	// SeedRoles 对已存在角色跳过，新增权限点靠独立的并集补齐对老库生效。
	if err := BackfillBuiltInRolePermissions(db); err != nil {
		return nil, fmt.Errorf("内置角色权限补齐失败: %w", err)
	}
	return &Store{DB: db}, nil
}

// Close 关闭底层连接。
func (s *Store) Close() error {
	sqlDB, err := s.DB.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}
