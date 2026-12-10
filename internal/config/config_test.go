package config

import (
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	t.Setenv("DOCKHIVE_HTTP_ADDR", "")
	t.Setenv("DOCKHIVE_DB_PATH", "")
	t.Setenv("DOCKHIVE_HEARTBEAT_INTERVAL", "")
	cfg := Load()
	if cfg.HTTPAddr != ":8080" {
		t.Errorf("HTTPAddr = %q, want :8080", cfg.HTTPAddr)
	}
	if cfg.DBPath != "./dockhive.db" {
		t.Errorf("DBPath = %q, want dockhive.db", cfg.DBPath)
	}
	if cfg.HeartbeatInterval != 15*time.Second {
		t.Errorf("HeartbeatInterval = %v, want 15s", cfg.HeartbeatInterval)
	}
}

func TestLoadEnvOverride(t *testing.T) {
	t.Setenv("DOCKHIVE_HTTP_ADDR", ":9999")
	t.Setenv("DOCKHIVE_DB_PATH", "/tmp/x.db")
	t.Setenv("DOCKHIVE_HEARTBEAT_INTERVAL", "7s")
	t.Setenv("DOCKHIVE_STATS_TIMEOUT", "3s")
	cfg := Load()
	if cfg.HTTPAddr != ":9999" || cfg.DBPath != "/tmp/x.db" || cfg.HeartbeatInterval != 7*time.Second {
		t.Fatalf("环境变量覆盖未生效: %+v", cfg)
	}
	if cfg.StatsTimeout != 3*time.Second {
		t.Fatalf("StatsTimeout 覆盖未生效: %v", cfg.StatsTimeout)
	}
}

func TestStatsTimeoutDefault(t *testing.T) {
	t.Setenv("DOCKHIVE_STATS_TIMEOUT", "")
	cfg := Load()
	if cfg.StatsTimeout != 10*time.Second {
		t.Fatalf("StatsTimeout 默认值 = %v, want 10s", cfg.StatsTimeout)
	}
}

func TestLoadBadDurationFallsBack(t *testing.T) {
	t.Setenv("DOCKHIVE_HEARTBEAT_INTERVAL", "not-a-duration")
	cfg := Load()
	if cfg.HeartbeatInterval != 15*time.Second {
		t.Fatalf("非法时长应回退默认值, got %v", cfg.HeartbeatInterval)
	}
}

func TestHeartbeatFailThreshold(t *testing.T) {
	t.Setenv("DOCKHIVE_HEARTBEAT_FAIL_THRESHOLD", "")
	if got := Load().HeartbeatFailThreshold; got != 2 {
		t.Fatalf("默认失败阈值 = %d, want 2", got)
	}

	t.Setenv("DOCKHIVE_HEARTBEAT_FAIL_THRESHOLD", "3")
	if got := Load().HeartbeatFailThreshold; got != 3 {
		t.Fatalf("环境变量覆盖失败阈值 = %d, want 3", got)
	}

	// 0 或负数会让节点永远无法判离线或一次失败即判，必须回退到默认值。
	for _, bad := range []string{"0", "-1", "abc"} {
		t.Setenv("DOCKHIVE_HEARTBEAT_FAIL_THRESHOLD", bad)
		if got := Load().HeartbeatFailThreshold; got != 2 {
			t.Fatalf("非法阈值 %q 应回退默认 2, got %d", bad, got)
		}
	}
}

func TestSampleInterval(t *testing.T) {
	t.Setenv("DOCKHIVE_SAMPLE_INTERVAL", "")
	if got := Load().SampleInterval; got != 5*time.Second {
		t.Fatalf("默认采样间隔 = %v, want 5s", got)
	}

	t.Setenv("DOCKHIVE_SAMPLE_INTERVAL", "2s")
	if got := Load().SampleInterval; got != 2*time.Second {
		t.Fatalf("环境变量覆盖采样间隔 = %v, want 2s", got)
	}

	// 0/负数/非法时长会让采样器忙等或无法解析，必须回退默认 5s。
	for _, bad := range []string{"0s", "-3s", "nope"} {
		t.Setenv("DOCKHIVE_SAMPLE_INTERVAL", bad)
		if got := Load().SampleInterval; got != 5*time.Second {
			t.Fatalf("非法采样间隔 %q 应回退 5s, got %v", bad, got)
		}
	}
}

func TestSSEKeepAlive(t *testing.T) {
	// 默认 30s。
	t.Setenv("DOCKHIVE_SSE_KEEPALIVE", "")
	if got := Load().SSEKeepAlive; got != 30*time.Second {
		t.Fatalf("默认 SSE 保活间隔 = %v, want 30s", got)
	}

	// 自定义间隔生效。
	t.Setenv("DOCKHIVE_SSE_KEEPALIVE", "15s")
	if got := Load().SSEKeepAlive; got != 15*time.Second {
		t.Fatalf("环境变量覆盖保活间隔 = %v, want 15s", got)
	}

	// 显式 0 是合法值，表示禁用心跳，不应回退。
	t.Setenv("DOCKHIVE_SSE_KEEPALIVE", "0s")
	if got := Load().SSEKeepAlive; got != 0 {
		t.Fatalf("保活间隔 0 应表示禁用, got %v", got)
	}

	// 负值或非法时长会让 Ticker panic 或无法解析，必须回退默认 30s。
	for _, bad := range []string{"-3s", "nope"} {
		t.Setenv("DOCKHIVE_SSE_KEEPALIVE", bad)
		if got := Load().SSEKeepAlive; got != 30*time.Second {
			t.Fatalf("非法保活间隔 %q 应回退 30s, got %v", bad, got)
		}
	}
}

func TestMetricsHistoryWindow(t *testing.T) {
	// 默认 60m。
	t.Setenv("DOCKHIVE_METRICS_HISTORY_WINDOW", "")
	if got := Load().MetricsHistoryWindow; got != 60*time.Minute {
		t.Fatalf("默认指标历史窗口 = %v, want 60m", got)
	}

	// 自定义窗口生效。
	t.Setenv("DOCKHIVE_METRICS_HISTORY_WINDOW", "30m")
	if got := Load().MetricsHistoryWindow; got != 30*time.Minute {
		t.Fatalf("环境变量覆盖历史窗口 = %v, want 30m", got)
	}

	// 0/负值/非法时长会换算出零或负容量，必须回退默认 60m。
	for _, bad := range []string{"0s", "-10m", "nope"} {
		t.Setenv("DOCKHIVE_METRICS_HISTORY_WINDOW", bad)
		if got := Load().MetricsHistoryWindow; got != 60*time.Minute {
			t.Fatalf("非法历史窗口 %q 应回退 60m, got %v", bad, got)
		}
	}
}

func TestMetricsRetention(t *testing.T) {
	// 默认 24h。
	t.Setenv("DOCKHIVE_METRICS_RETENTION", "")
	if got := Load().MetricsRetention; got != 24*time.Hour {
		t.Fatalf("默认指标保留期 = %v, want 24h", got)
	}

	// 自定义保留期生效。
	t.Setenv("DOCKHIVE_METRICS_RETENTION", "12h")
	if got := Load().MetricsRetention; got != 12*time.Hour {
		t.Fatalf("环境变量覆盖保留期 = %v, want 12h", got)
	}

	// 0/负值/非法时长会把新点立即淘汰或无法解析，必须回退默认 24h。
	for _, bad := range []string{"0s", "-1h", "nope"} {
		t.Setenv("DOCKHIVE_METRICS_RETENTION", bad)
		if got := Load().MetricsRetention; got != 24*time.Hour {
			t.Fatalf("非法保留期 %q 应回退 24h, got %v", bad, got)
		}
	}
}

func TestMetricsFlushInterval(t *testing.T) {
	// 默认 30s。
	t.Setenv("DOCKHIVE_METRICS_FLUSH_INTERVAL", "")
	if got := Load().MetricsFlushInterval; got != 30*time.Second {
		t.Fatalf("默认刷盘间隔 = %v, want 30s", got)
	}

	// 自定义间隔生效。
	t.Setenv("DOCKHIVE_METRICS_FLUSH_INTERVAL", "10s")
	if got := Load().MetricsFlushInterval; got != 10*time.Second {
		t.Fatalf("环境变量覆盖刷盘间隔 = %v, want 10s", got)
	}

	// 0/负值/非法时长会让 Ticker panic 或忙等，必须回退默认 30s。
	for _, bad := range []string{"0s", "-5s", "nope"} {
		t.Setenv("DOCKHIVE_METRICS_FLUSH_INTERVAL", bad)
		if got := Load().MetricsFlushInterval; got != 30*time.Second {
			t.Fatalf("非法刷盘间隔 %q 应回退 30s, got %v", bad, got)
		}
	}
}

func TestAlertChannelConfig(t *testing.T) {
	// 默认两个告警通道配置均为空，表示未配置时安全跳过。
	t.Setenv("DOCKHIVE_ALERT_WEBHOOK_URL", "")
	t.Setenv("DOCKHIVE_ALERT_EMAIL_TO", "")
	cfg := Load()
	if cfg.AlertWebhookURL != "" || cfg.AlertEmailTo != "" {
		t.Fatalf("告警通道默认应为空, got webhook=%q email=%q", cfg.AlertWebhookURL, cfg.AlertEmailTo)
	}

	t.Setenv("DOCKHIVE_ALERT_WEBHOOK_URL", "https://example.com/hook")
	t.Setenv("DOCKHIVE_ALERT_EMAIL_TO", "a@x.com,b@x.com")
	cfg = Load()
	if cfg.AlertWebhookURL != "https://example.com/hook" {
		t.Fatalf("Webhook 地址覆盖未生效: %q", cfg.AlertWebhookURL)
	}
	if cfg.AlertEmailTo != "a@x.com,b@x.com" {
		t.Fatalf("告警收件人覆盖未生效: %q", cfg.AlertEmailTo)
	}
}

func TestComposeTimeout(t *testing.T) {
	// 默认 120s，给 up/pull 等长命令留足执行窗口。
	t.Setenv("DOCKHIVE_COMPOSE_TIMEOUT", "")
	if got := Load().ComposeTimeout; got != 120*time.Second {
		t.Fatalf("默认 compose 超时 = %v, want 120s", got)
	}

	// 自定义时长生效。
	t.Setenv("DOCKHIVE_COMPOSE_TIMEOUT", "60s")
	if got := Load().ComposeTimeout; got != 60*time.Second {
		t.Fatalf("环境变量覆盖 compose 超时 = %v, want 60s", got)
	}

	// 0/负值/非法时长会让长命令被立即取消，必须回退默认 120s。
	for _, bad := range []string{"0s", "-10s", "nope"} {
		t.Setenv("DOCKHIVE_COMPOSE_TIMEOUT", bad)
		if got := Load().ComposeTimeout; got != 120*time.Second {
			t.Fatalf("非法 compose 超时 %q 应回退 120s, got %v", bad, got)
		}
	}
}
