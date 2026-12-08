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

	"github.com/kouleen/dock-hive/internal/api"
	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/event"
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

	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	mon := monitor.New(cfg, st, mgr, broker)
	go mon.Run(rootCtx)

	// 后台资源采样器：定时采样在线节点 → 内存缓存 → SSE 广播，替代前端 stats 轮询。
	smp := sampler.New(cfg, st, svc, broker)
	svc.SetSnapshotProvider(smp)
	go smp.Run(rootCtx)

	handler := api.NewHandler(svc)
	router, err := handler.NewRouter()
	if err != nil {
		log.Fatalf("初始化路由失败: %v", err)
	}
	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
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
	log.Println("DockHive 已退出")
}
