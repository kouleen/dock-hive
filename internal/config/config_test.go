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
