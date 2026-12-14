// Package api 装配 HTTP 路由与处理器，提供 REST 接口、SSE 实时推送与静态前端。
package api

import (
	"io/fs"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/kouleen/dock-hive/internal/auth"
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

// NewRouter 构建 Gin 路由引擎：公开接口仅限健康检查与认证三件套，
// 其余 /api 路由全部经过 requireAuth，并按权限点二次守卫。
func (h *Handler) NewRouter() (*gin.Engine, error) {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(requestLogger())

	api := r.Group("/api")
	{
		// 公开接口：无需登录。
		api.GET("/health", func(c *gin.Context) { ok(c, gin.H{"status": "up"}) })
		api.POST("/auth/send-code", h.sendCode)
		api.POST("/auth/register", h.register)
		api.POST("/auth/login", h.login)

		// 受保护接口：先过会话鉴权。
		secured := api.Group("/", h.requireAuth)
		secured.POST("/auth/logout", h.logout)
		secured.GET("/auth/me", h.me)

		// 实时事件（SSE）：EventSource 靠 ?access_token= 携带会话。
		secured.GET("/events", h.events)

		// 节点管理。
		secured.GET("/nodes", h.requirePermission(auth.PermNodeView), h.listNodes)
		secured.GET("/nodes/groups", h.requirePermission(auth.PermNodeView), h.listGroups)
		secured.POST("/nodes", h.requirePermission(auth.PermNodeManage), h.createNode)
		secured.PUT("/nodes/:id", h.requirePermission(auth.PermNodeManage), h.updateNode)
		secured.DELETE("/nodes/:id", h.requirePermission(auth.PermNodeManage), h.deleteNode)
		secured.POST("/nodes/test", h.requirePermission(auth.PermNodeManage), h.testNode)
		secured.POST("/nodes/:id/test", h.requirePermission(auth.PermNodeView), h.testSavedNode)
		// 节点预检诊断：支持未保存表单配置与已保存节点，区分「网络不通/认证失败/Docker 未安装」。
		secured.POST("/nodes/preflight", h.requirePermission(auth.PermNodeManage), h.preflightNode)
		secured.GET("/nodes/:id/preflight", h.requirePermission(auth.PermNodeView), h.preflightSavedNode)
		// Docker daemon 配置管理：仅 SSH 节点，处理器内再要求 admin（daemon.json/代理/重启）。
		secured.GET("/nodes/:id/daemon-config", h.requirePermission(auth.PermNodeManage), h.getDaemonConfig)
		secured.POST("/nodes/:id/daemon-config", h.requirePermission(auth.PermNodeManage), h.applyDaemonConfig)
		secured.GET("/nodes/:id/detail", h.requirePermission(auth.PermNodeView), h.nodeDetail)
		secured.GET("/nodes/:id/stats", h.requirePermission(auth.PermNodeView), h.nodeStats)
		secured.GET("/nodes/:id/sampling", h.requirePermission(auth.PermNodeView), h.samplingSnapshot)
		// 监控告警：节点历史指标曲线，挂监控查看权限，静态段 metrics 与 containers/networks 平级。
		secured.GET("/nodes/:id/metrics/history", h.requirePermission(auth.PermMonitorView), h.metricsHistory)
		// 节点 owner 转移：管理员专用（handler 内再做 admin 双重校验）。
		secured.PUT("/nodes/:id/owner", h.requirePermission(auth.PermUserManage), h.transferNodeOwner)

		// 用户、角色与节点授权管理（仅持有 user:manage 的管理员）。
		secured.GET("/users", h.requirePermission(auth.PermUserManage), h.listUsers)
		secured.POST("/users", h.requirePermission(auth.PermUserManage), h.createUser)
		secured.PUT("/users/:id", h.requirePermission(auth.PermUserManage), h.updateUser)
		secured.DELETE("/users/:id", h.requirePermission(auth.PermUserManage), h.deleteUser)
		secured.POST("/users/:id/password", h.requirePermission(auth.PermUserManage), h.resetUserPassword)
		secured.GET("/users/:id/nodes", h.requirePermission(auth.PermUserManage), h.listUserNodes)
		secured.PUT("/users/:id/nodes", h.requirePermission(auth.PermUserManage), h.setUserNodes)
		secured.GET("/roles", h.requirePermission(auth.PermUserManage), h.listRoles)
		secured.GET("/roles/catalog", h.requirePermission(auth.PermUserManage), h.permissionCatalog)
		secured.PUT("/roles/:id/permissions", h.requirePermission(auth.PermUserManage), h.updateRolePermissions)
		secured.GET("/roles/:id/nodes", h.requirePermission(auth.PermUserManage), h.listRoleNodes)
		secured.PUT("/roles/:id/nodes", h.requirePermission(auth.PermUserManage), h.setRoleNodes)

		// 容器管理。
		secured.GET("/nodes/:id/containers", h.requirePermission(auth.PermContainerView), h.listContainers)
		secured.POST("/nodes/:id/containers/create", h.requirePermission(auth.PermContainerManage), h.createContainer)
		secured.GET("/nodes/:id/containers/stats", h.requirePermission(auth.PermContainerView), h.containerStatsBatch)
		secured.GET("/nodes/:id/containers/:cid", h.requirePermission(auth.PermContainerView), h.inspectContainer)
		secured.GET("/nodes/:id/containers/:cid/stats", h.requirePermission(auth.PermContainerView), h.containerStatsOne)
		secured.GET("/nodes/:id/containers/:cid/logs", h.requirePermission(auth.PermContainerView), h.containerLogs)
		secured.POST("/nodes/:id/containers/:cid/start", h.requirePermission(auth.PermContainerManage), h.startContainer)
		secured.POST("/nodes/:id/containers/:cid/stop", h.requirePermission(auth.PermContainerManage), h.stopContainer)
		secured.POST("/nodes/:id/containers/:cid/restart", h.requirePermission(auth.PermContainerManage), h.restartContainer)
		secured.POST("/nodes/:id/containers/:cid/pause", h.requirePermission(auth.PermContainerManage), h.pauseContainer)
		secured.POST("/nodes/:id/containers/:cid/unpause", h.requirePermission(auth.PermContainerManage), h.unpauseContainer)
		secured.POST("/nodes/:id/containers/:cid/rename", h.requirePermission(auth.PermContainerManage), h.renameContainer)
		secured.POST("/nodes/:id/containers/:cid/remove", h.requirePermission(auth.PermContainerManage), h.removeContainer)

		// 网络管理。静态段（inspect/connect/disconnect）与 nodes/:id 平级，不与参数段混用。
		secured.GET("/nodes/:id/networks", h.requirePermission(auth.PermNetworkView), h.listNetworks)
		secured.GET("/nodes/:id/networks/inspect", h.requirePermission(auth.PermNetworkView), h.inspectNetwork)
		secured.POST("/nodes/:id/networks", h.requirePermission(auth.PermNetworkManage), h.createNetwork)
		secured.DELETE("/nodes/:id/networks", h.requirePermission(auth.PermNetworkManage), h.removeNetwork)
		secured.POST("/nodes/:id/networks/connect", h.requirePermission(auth.PermNetworkManage), h.connectNetwork)
		secured.POST("/nodes/:id/networks/disconnect", h.requirePermission(auth.PermNetworkManage), h.disconnectNetwork)

		// 数据卷管理。与 networks 平级静态段，卷名经查询参数传递。
		secured.GET("/nodes/:id/volumes", h.requirePermission(auth.PermVolumeView), h.listVolumes)
		secured.GET("/nodes/:id/volumes/inspect", h.requirePermission(auth.PermVolumeView), h.inspectVolume)
		secured.POST("/nodes/:id/volumes", h.requirePermission(auth.PermVolumeManage), h.createVolume)
		secured.DELETE("/nodes/:id/volumes", h.requirePermission(auth.PermVolumeManage), h.removeVolume)

		// Docker Compose 编排。项目发现/服务/日志走 Docker API（四种模式通用，compose:view）；
		// up/down/pull/config 走 SSH CLI（compose:manage，仅 SSH 节点）；项目级启停走 SDK（compose:manage）。
		secured.GET("/nodes/:id/compose/capabilities", h.requirePermission(auth.PermComposeView), h.composeCapabilities)
		secured.GET("/nodes/:id/compose/projects", h.requirePermission(auth.PermComposeView), h.listComposeProjects)
		secured.GET("/nodes/:id/compose/services", h.requirePermission(auth.PermComposeView), h.listComposeServices)
		secured.GET("/nodes/:id/compose/logs", h.requirePermission(auth.PermComposeView), h.composeLogs)
		secured.GET("/nodes/:id/compose/file", h.requirePermission(auth.PermComposeView), h.getComposeFile)
		secured.GET("/nodes/:id/compose/dir", h.requirePermission(auth.PermComposeView), h.listComposeDir)
		secured.POST("/nodes/:id/compose/file", h.requirePermission(auth.PermComposeManage), h.saveComposeFile)
		secured.POST("/nodes/:id/compose/action", h.requirePermission(auth.PermComposeManage), h.runComposeAction)
		secured.POST("/nodes/:id/compose/action/stream", h.requirePermission(auth.PermComposeManage), h.runComposeActionStream)
		secured.POST("/nodes/:id/compose/project/action", h.requirePermission(auth.PermComposeManage), h.runProjectAction)

		// 镜像管理（镜像名可能含斜杠，删除/详情用查询参数传 imageId 以规避路由通配冲突）。
		secured.GET("/nodes/:id/images", h.requirePermission(auth.PermImageView), h.listImages)
		secured.GET("/nodes/:id/images/inspect", h.requirePermission(auth.PermImageView), h.inspectImage)
		secured.POST("/nodes/:id/images/pull", h.requirePermission(auth.PermImageManage), h.pullImage)
		secured.POST("/nodes/:id/images/update", h.requirePermission(auth.PermImageManage), h.updateImage)
		secured.POST("/nodes/:id/images/tag", h.requirePermission(auth.PermImageManage), h.tagImage)
		secured.DELETE("/nodes/:id/images/tag", h.requirePermission(auth.PermImageManage), h.removeImageTag)
		secured.DELETE("/nodes/:id/images", h.requirePermission(auth.PermImageManage), h.removeImage)
		secured.POST("/nodes/:id/images/prune", h.requirePermission(auth.PermImageManage), h.pruneImages)

		// 镜像构建：构建/推送/远端 Dockerfile 读写挂 image:manage，历史查看挂 image:view；
		// build 同时支持 JSON（SSH 远端目录）与 multipart（本地上传）两种上下文形态。
		secured.POST("/nodes/:id/images/build", h.requirePermission(auth.PermImageManage), h.buildImage)
		secured.POST("/nodes/:id/images/push", h.requirePermission(auth.PermImageManage), h.pushImage)
		secured.GET("/nodes/:id/images/build/dir", h.requirePermission(auth.PermImageManage), h.listBuildDir)
		secured.GET("/nodes/:id/images/build/file", h.requirePermission(auth.PermImageManage), h.getBuildFile)
		secured.POST("/nodes/:id/images/build/file", h.requirePermission(auth.PermImageManage), h.saveBuildFile)
		secured.GET("/builds", h.requirePermission(auth.PermImageView), h.listBuilds)
		secured.GET("/builds/:id", h.requirePermission(auth.PermImageView), h.getBuild)
		secured.DELETE("/builds/:id", h.requirePermission(auth.PermImageManage), h.deleteBuild)

		// 审计日志。
		secured.GET("/audit", h.requirePermission(auth.PermAuditView), h.listAudit)

		// 告警事件：分页查询挂 monitor:view，非 admin 强制节点 scope 过滤（service 层）。
		secured.GET("/alerts", h.requirePermission(auth.PermMonitorView), h.listAlertEvents)

		// 告警规则：查看挂 monitor:view，增删改/启停挂 monitor:manage；
		// 节点 scope 与全局规则 admin 限制在 service 层二次校验。
		secured.GET("/alerts/rules", h.requirePermission(auth.PermMonitorView), h.listAlertRules)
		secured.POST("/alerts/rules", h.requirePermission(auth.PermMonitorManage), h.createAlertRule)
		secured.PUT("/alerts/rules/:id", h.requirePermission(auth.PermMonitorManage), h.updateAlertRule)
		secured.DELETE("/alerts/rules/:id", h.requirePermission(auth.PermMonitorManage), h.deleteAlertRule)
		secured.POST("/alerts/rules/:id/toggle", h.requirePermission(auth.PermMonitorManage), h.toggleAlertRule)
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

// requestLogger 最小访问日志：每个请求结束后输出方法、路径、状态码、耗时与响应字节数，
// 只记 URL 路径不记 query/body/Authorization，避免把令牌或仓库密码写入 docker logs。
// 长连接（SSE/follow）在连接结束时落一条日志，可据此判断请求是否真正到达面板、
// 被哪个中间件/处理器以什么状态结束——是排查浏览器 "Failed to fetch" 一类
// 传输层故障（请求未到达 vs 到达后失败）的关键证据来源。
func requestLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		log.Printf("HTTP %s %s -> %d (%s, %d bytes)",
			c.Request.Method,
			c.Request.URL.Path,
			c.Writer.Status(),
			time.Since(start).Round(time.Millisecond),
			c.Writer.Size(),
		)
	}
}
