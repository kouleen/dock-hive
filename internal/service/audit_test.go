package service

import (
	"context"
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/store"
)

// TR-5.2 带会话的 ctx 落库 Actor 为操作人邮箱；无会话回退 system。
func TestRecordAuditActorFromContext(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/audit.db")
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := New(&config.Config{SessionTTL: time.Hour}, st, dockclient.NewManager(nil), event.New())

	// 无会话上下文。
	svc.recordAudit(context.Background(), 1, "n1", model.ResourceNode, "n1", "node.create", "", nil)
	// 带会话上下文。
	sessCtx := ContextWithSession(context.Background(), Session{UserID: 7, Email: "operator@example.com"})
	svc.recordAudit(sessCtx, 1, "n1", model.ResourceNode, "n1", "node.update", "", nil)

	var logs []model.AuditLog
	if err := st.DB.Order("id asc").Find(&logs).Error; err != nil {
		t.Fatalf("查审计失败: %v", err)
	}
	if len(logs) != 2 {
		t.Fatalf("应有 2 条审计，实际 %d", len(logs))
	}
	if logs[0].Actor != actorSystem {
		t.Fatalf("无会话 Actor 应为 system，实际 %q", logs[0].Actor)
	}
	if logs[1].Actor != "operator@example.com" {
		t.Fatalf("带会话 Actor 应为操作人邮箱，实际 %q", logs[1].Actor)
	}
}
