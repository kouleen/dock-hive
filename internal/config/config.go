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
	// SampleInterval 后台采样器节奏：每隔多久对全部在线节点采样一次资源指标，
	// 结果写入内存缓存并经 SSE 广播，取代前端每 5s 的 HTTP 轮询。
	SampleInterval time.Duration
	// StatsTimeout 单节点整批容器资源采样的总超时，防止 SSH 慢节点上请求长期挂起堆积。
	StatsTimeout time.Duration
	// HeartbeatFailThreshold 节点连续心跳失败多少次后才判定离线并销毁底层连接。
	// 设为 >1 可吸收单次网络抖动，避免一次 Ping 超时就触发昂贵的 SSH 重新握手。
	HeartbeatFailThreshold int
	// SSEKeepAlive 全局 SSE 长连接的保活心跳间隔：周期性下发 SSE 注释帧，
	// 防止反向代理/CDN 因连接空闲超时掐断事件流。设为 0 表示禁用心跳。
	SSEKeepAlive time.Duration
	// SessionTTL 登录会话（内存 token）有效期，默认 24h；进程重启后会话全部失效需重新登录。
	SessionTTL time.Duration
	// SMTP 注册验证码发信配置；Host 为空表示未配置，发送验证码接口将返回配置缺失错误。
	SMTPHost     string
	SMTPPort     string
	SMTPUser     string
	SMTPPassword string
	SMTPFrom     string
	// MetricsHistoryWindow 节点/容器指标在进程内环形缓冲中保留的时间窗口，默认 60m；
	// 仅内存态，进程重启后曲线历史清空，告警事件不受影响（落 SQLite）。
	MetricsHistoryWindow time.Duration
	// MetricsRetention 节点级原始指标点在 SQLite（metric_points 表）中的保留期，默认 24h；
	// 后台持久化组件定时删除超时记录。仅节点级点落库，容器级点仍只留内存环形缓冲。
	MetricsRetention time.Duration
	// MetricsFlushInterval 指标点攒批刷盘间隔，默认 30s；采样帧先进内存队列，
	// 到点用单事务批量写入，避免每 5s 采样都触发一次磁盘 IO。
	MetricsFlushInterval time.Duration
	// AlertWebhookURL 告警 Webhook 通道的全局接收地址；为空表示该通道未配置，启用时安全跳过。
	AlertWebhookURL string
	// AlertEmailTo 告警邮件收件人，逗号分隔；为空时回退发给启用中的 admin 邮箱。
	AlertEmailTo string
	// ComposeTimeout SSH 节点上单条 docker compose 编排命令的执行超时，默认 120s。
	// up/pull 可能触发镜像拉取或构建，耗时显著高于普通 Docker API 调用，独立配置避免被采样类短超时误杀。
	ComposeTimeout time.Duration
}

// Load 从环境变量读取配置，缺省时使用内置默认值。
func Load() *Config {
	return &Config{
		HTTPAddr:               getenv("DOCKHIVE_HTTP_ADDR", ":8080"),
		DBPath:                 getenv("DOCKHIVE_DB_PATH", "./dockhive.db"),
		HeartbeatInterval:      getdur("DOCKHIVE_HEARTBEAT_INTERVAL", 15*time.Second),
		NodeDialTimeout:        getdur("DOCKHIVE_NODE_DIAL_TIMEOUT", 8*time.Second),
		StatsSampleInterval:    getdur("DOCKHIVE_STATS_SAMPLE_INTERVAL", time.Second),
		SampleInterval:         loadSampleInterval(),
		StatsTimeout:           getdur("DOCKHIVE_STATS_TIMEOUT", 10*time.Second),
		HeartbeatFailThreshold: loadFailThreshold(),
		SSEKeepAlive:           loadKeepAlive(),
		SessionTTL:             loadSessionTTL(),
		SMTPHost:               getenv("DOCKHIVE_SMTP_HOST", ""),
		SMTPPort:               getenv("DOCKHIVE_SMTP_PORT", "587"),
		SMTPUser:               getenv("DOCKHIVE_SMTP_USER", ""),
		SMTPPassword:           getenv("DOCKHIVE_SMTP_PASSWORD", ""),
		SMTPFrom:               getenv("DOCKHIVE_SMTP_FROM", ""),
		MetricsHistoryWindow:   loadMetricsHistoryWindow(),
		MetricsRetention:       loadMetricsRetention(),
		MetricsFlushInterval:   loadMetricsFlushInterval(),
		AlertWebhookURL:        getenv("DOCKHIVE_ALERT_WEBHOOK_URL", ""),
		AlertEmailTo:           getenv("DOCKHIVE_ALERT_EMAIL_TO", ""),
		ComposeTimeout:         loadComposeTimeout(),
	}
}

// loadKeepAlive 读取 SSE 保活心跳间隔，默认 30s；显式配 0 禁用；
// 非法格式或负值回退默认，避免负时长导致 Ticker panic。
func loadKeepAlive() time.Duration {
	const defaultKeepAlive = 30 * time.Second
	v := os.Getenv("DOCKHIVE_SSE_KEEPALIVE")
	if v == "" {
		return defaultKeepAlive
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return defaultKeepAlive
	}
	return d
}

// loadSessionTTL 读取登录会话有效期，默认 24h；非法格式或非正值回退默认，
// 避免 0/负值让会话创建即过期。会话仅存进程内存，重启后一律失效。
func loadSessionTTL() time.Duration {
	const defaultTTL = 24 * time.Hour
	v := os.Getenv("DOCKHIVE_SESSION_TTL")
	if v == "" {
		return defaultTTL
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return defaultTTL
	}
	return d
}

// loadFailThreshold 读取心跳失败阈值，非法值（<1）回退到默认 2。
func loadFailThreshold() int {
	const defaultThreshold = 2
	if n := getint("DOCKHIVE_HEARTBEAT_FAIL_THRESHOLD", defaultThreshold); n >= 1 {
		return n
	}
	return defaultThreshold
}

// loadSampleInterval 读取后台采样节奏，缺失或非正时长回退到默认 5s，
// 避免配置成 0/负数导致采样器忙等空转。
func loadSampleInterval() time.Duration {
	const defaultInterval = 5 * time.Second
	if d := getdur("DOCKHIVE_SAMPLE_INTERVAL", defaultInterval); d > 0 {
		return d
	}
	return defaultInterval
}

// loadMetricsHistoryWindow 读取指标环形缓冲的历史保留窗口，默认 60m；
// 非法格式或非正值回退默认，避免换算出零/负容量导致缓冲不可用。
func loadMetricsHistoryWindow() time.Duration {
	const defaultWindow = 60 * time.Minute
	if d := getdur("DOCKHIVE_METRICS_HISTORY_WINDOW", defaultWindow); d > 0 {
		return d
	}
	return defaultWindow
}

// loadMetricsRetention 读取原始指标点的 SQLite 保留期，默认 24h；
// 非正值或非法格式回退默认，避免淘汰条件把新写入的数据立即删除。
func loadMetricsRetention() time.Duration {
	const defaultRetention = 24 * time.Hour
	if d := getdur("DOCKHIVE_METRICS_RETENTION", defaultRetention); d > 0 {
		return d
	}
	return defaultRetention
}

// loadMetricsFlushInterval 读取指标攒批刷盘间隔，默认 30s；
// 非正值或非法格式回退默认，避免零间隔让 Ticker panic 或忙等空转。
func loadMetricsFlushInterval() time.Duration {
	const defaultInterval = 30 * time.Second
	if d := getdur("DOCKHIVE_METRICS_FLUSH_INTERVAL", defaultInterval); d > 0 {
		return d
	}
	return defaultInterval
}

// loadComposeTimeout 读取单条 compose 编排命令的执行超时，默认 120s；
// 非正值或非法格式回退默认，避免 up/pull 等长命令被零/负时长立即取消。
func loadComposeTimeout() time.Duration {
	const defaultTimeout = 120 * time.Second
	if d := getdur("DOCKHIVE_COMPOSE_TIMEOUT", defaultTimeout); d > 0 {
		return d
	}
	return defaultTimeout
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
