// DockHive 多机 Docker 管理面板入口：装配配置、存储、客户端管理、
// 心跳监控、事件总线与 HTTP 服务，并处理信号驱动的优雅退出。
package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/kouleen/dock-hive/internal/alert"
	"github.com/kouleen/dock-hive/internal/api"
	"github.com/kouleen/dock-hive/internal/auth"
	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/metrics"
	"github.com/kouleen/dock-hive/internal/metricstore"
	"github.com/kouleen/dock-hive/internal/monitor"
	"github.com/kouleen/dock-hive/internal/sampler"
	"github.com/kouleen/dock-hive/internal/service"
	"github.com/kouleen/dock-hive/internal/store"
)

func main() {
	cfg := config.Load()

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		log.Fatalf("初始化存储失败: %v", err)
	}
	defer st.Close()

	broker := event.New()
	mgr := dockclient.NewManager(cfg)
	defer mgr.Close()
	svc := service.New(cfg, st, mgr, broker)

	// 同一 Mailer 实例同时服务注册验证码与告警邮件通道，SMTP 未配置时各调用方自行降级。
	mailer := auth.NewMailer(cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPUser, cfg.SMTPPassword, cfg.SMTPFrom)
	svc.SetMailer(mailer)

	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// 后台循环随 rootCtx 退出，用 WaitGroup 收敛：保证存储/客户端被 defer 关闭前，
	// 心跳与采样 goroutine 已停止使用它们，避免关闭与读写竞争。
	var bg sync.WaitGroup

	mon := monitor.New(cfg, st, mgr, broker)
	bg.Add(1)
	go func() { defer bg.Done(); mon.Run(rootCtx) }()

	// 指标历史引擎：进程内环形缓冲，容量由历史窗口/采样间隔换算并夹在安全区间，
	// 仅内存态（重启清空）；告警规则与事件另落 SQLite，二者构成混合存储。
	historyEngine := metrics.New(metrics.CapacityFor(cfg.MetricsHistoryWindow, cfg.SampleInterval))

	// 指标温数据层：节点级原始点攒批落 SQLite（默认保留 24h），定时淘汰过期行；
	// 与内存环形缓冲并列，采样器同时写两者，历史查询先查库回填再由环形缓冲续接。
	metricStore := metricstore.New(st.DB, cfg.MetricsRetention, cfg.MetricsFlushInterval)

	// 后台资源采样器：定时采样在线节点 → 内存缓存 → SSE 广播，替代前端 stats 轮询。
	smp := sampler.New(cfg, st, svc, broker)
	smp.SetHistoryEngine(historyEngine)
	smp.SetMetricStore(metricStore, metricStore)
	svc.SetSnapshotProvider(smp)
	svc.SetHistoryProvider(smp)
	bg.Add(1)
	go func() { defer bg.Done(); smp.Run(rootCtx) }()

	// 刷盘/淘汰循环独立于采样循环；退出时 Run 内部做最后一次刷盘，
	// bg.Wait 保证其返回后才关闭 SQLite，杜绝关闭后写库的竞争。
	bg.Add(1)
	go func() { defer bg.Done(); metricStore.Run(rootCtx) }()

	// 告警评估引擎：单 goroutine 顺序消费事件总线，状态机内存态随进程存活，
	// 启动时以库内未 resolve 的 firing 事件重建基准；Sink 负责落库、SSE 与三通道通知。
	alertSink := alert.NewPersistentSink(st, broker, mailer, cfg.AlertWebhookURL, cfg.AlertEmailTo)
	alertEngine := alert.New(st, broker, alertSink, 0)
	bg.Add(1)
	go func() { defer bg.Done(); alertEngine.Run(rootCtx) }()

	handler := api.NewHandler(svc)
	router, err := handler.NewRouter()
	if err != nil {
		log.Fatalf("初始化路由失败: %v", err)
	}
	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		// 让所有请求（含 /api/events SSE、容器日志 follow 长连接）的 context 派生自 rootCtx。
		// 收到退出信号 rootCtx 取消时，这些长连接的 request ctx 立即 Done：
		// SSE 的 c.Stream 命中 ctx.Done() 返回、日志流随连接关闭而退出，
		// Shutdown 因而无需干等到 10s 超时，解决「每次退出必 context deadline exceeded」。
		BaseContext: func(net.Listener) context.Context { return rootCtx },
	}

	go func() {
		log.Printf("DockHive 面板启动，监听 %s（数据库: %s，心跳间隔: %s）",
			cfg.HTTPAddr, cfg.DBPath, cfg.HeartbeatInterval)
		if serveErr := srv.ListenAndServe(); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			log.Fatalf("HTTP 服务异常: %v", serveErr)
		}
	}()

	<-rootCtx.Done()
	log.Println("收到退出信号，开始优雅关闭...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("HTTP 关闭超时: %v", err)
	}
	// 等心跳/采样后台循环随 rootCtx 结束，之后 defer 才安全关闭存储与客户端连接。
	bg.Wait()
	log.Println("DockHive 已退出")
}
