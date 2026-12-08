// Package config 加载面板自身的运行参数，全部来自环境变量并提供默认值，禁止硬编码。
package config

import (
	"os"
	"strconv"
	"time"
)

// Config 面板运行配置。
type Config struct {
	// HTTPAddr 面板监听地址，例如 ":8080"。
	HTTPAddr string
	// DBPath SQLite 数据库文件路径。
	DBPath string
	// HeartbeatInterval 节点心跳轮询间隔。
	HeartbeatInterval time.Duration
	// NodeDialTimeout 连接节点（SSH/TLS 握手、Docker ping）超时。
	NodeDialTimeout time.Duration
	// StatsSampleInterval 容器 CPU 采样窗口。
	StatsSampleInterval time.Duration
	// StatsTimeout 单节点整批容器资源采样的总超时，防止 SSH 慢节点上请求长期挂起堆积。
	StatsTimeout time.Duration
}

// Load 从环境变量读取配置，缺省时使用内置默认值。
func Load() *Config {
	return &Config{
		HTTPAddr:            getenv("DOCKHIVE_HTTP_ADDR", ":8080"),
		DBPath:              getenv("DOCKHIVE_DB_PATH", "./dockhive.db"),
		HeartbeatInterval:   getdur("DOCKHIVE_HEARTBEAT_INTERVAL", 15*time.Second),
		NodeDialTimeout:     getdur("DOCKHIVE_NODE_DIAL_TIMEOUT", 8*time.Second),
		StatsSampleInterval: getdur("DOCKHIVE_STATS_SAMPLE_INTERVAL", time.Second),
		StatsTimeout:        getdur("DOCKHIVE_STATS_TIMEOUT", 10*time.Second),
	}
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func getdur(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

// getint 保留给后续可调参数使用。
func getint(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
