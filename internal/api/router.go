// Package api 装配 HTTP 路由与处理器，提供 REST 接口、SSE 实时推送与静态前端。
package api

import (
	"io/fs"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/service"
	"github.com/kouleen/dock-hive/web"
)

// Handler 持有业务服务，聚合全部 HTTP 处理器。
type Handler struct {
	svc *service.Service
}

// NewHandler 创建处理器。
func NewHandler(svc *service.Service) *Handler {
	return &Handler{svc: svc}
}

// NewRouter 构建 Gin 路由引擎。auth 中间件位置预留给后续登录鉴权。
func (h *Handler) NewRouter() (*gin.Engine, error) {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(requestLogger())

	api := r.Group("/api")
	{
		api.GET("/health", func(c *gin.Context) { ok(c, gin.H{"status": "up"}) })

		// 实时事件（SSE）。
		api.GET("/events", h.events)

		// 节点管理。
		api.GET("/nodes", h.listNodes)
		api.GET("/nodes/groups", h.listGroups)
		api.POST("/nodes", h.createNode)
		api.PUT("/nodes/:id", h.updateNode)
		api.DELETE("/nodes/:id", h.deleteNode)
		api.POST("/nodes/test", h.testNode)
		api.POST("/nodes/:id/test", h.testSavedNode)
		api.GET("/nodes/:id/detail", h.nodeDetail)
		api.GET("/nodes/:id/stats", h.nodeStats)
		// 采样器内存快照：页面初次打开即时渲染，后续指标走 SSE 推送。
		api.GET("/nodes/:id/sampling", h.samplingSnapshot)

		// 容器管理。
		api.GET("/nodes/:id/containers", h.listContainers)
		api.POST("/nodes/:id/containers/create", h.createContainer)
		api.GET("/nodes/:id/containers/stats", h.containerStatsBatch)
		api.GET("/nodes/:id/containers/:cid", h.inspectContainer)
		api.GET("/nodes/:id/containers/:cid/stats", h.containerStatsOne)
		api.GET("/nodes/:id/containers/:cid/logs", h.containerLogs)
		api.POST("/nodes/:id/containers/:cid/start", h.startContainer)
		api.POST("/nodes/:id/containers/:cid/stop", h.stopContainer)
		api.POST("/nodes/:id/containers/:cid/restart", h.restartContainer)
		api.POST("/nodes/:id/containers/:cid/pause", h.pauseContainer)
		api.POST("/nodes/:id/containers/:cid/unpause", h.unpauseContainer)
		api.POST("/nodes/:id/containers/:cid/rename", h.renameContainer)
		api.POST("/nodes/:id/containers/:cid/remove", h.removeContainer)

		// 网络（创建容器时选择自定义网络；NetworkMode 填网络名即由 daemon 自动接入）。
		api.GET("/nodes/:id/networks", h.listNetworks)

		// 镜像管理（镜像名可能含斜杠，删除/详情用查询参数传 imageId 以规避路由通配冲突）。
		api.GET("/nodes/:id/images", h.listImages)
		api.GET("/nodes/:id/images/inspect", h.inspectImage)
		api.POST("/nodes/:id/images/pull", h.pullImage)
		api.DELETE("/nodes/:id/images", h.removeImage)
		api.POST("/nodes/:id/images/prune", h.pruneImages)

		// 审计日志。
		api.GET("/audit", h.listAudit)
	}

	// 静态前端（go:embed 打包进单二进制）。
	staticFS, err := fs.Sub(web.Assets, "static")
	if err != nil {
		return nil, err
	}
	r.NoRoute(func(c *gin.Context) {
		path := c.Request.URL.Path
		if len(path) >= 4 && path[:4] == "/api" {
			fail(c, http.StatusNotFound, "接口不存在")
			return
		}
		// 静态资源存在则返回，其余路径全部回退 index.html 供前端 hash 路由处理。
		if f, err := staticFS.Open(path[1:]); err == nil {
			_ = f.Close()
			http.FileServer(http.FS(staticFS)).ServeHTTP(c.Writer, c.Request)
			return
		}
		c.Request.URL.Path = "/"
		http.FileServer(http.FS(staticFS)).ServeHTTP(c.Writer, c.Request)
	})

	return r, nil
}

// requestLogger 最小化访问日志，后续可替换为结构化 logger。
func requestLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
	}
}
