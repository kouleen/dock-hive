# DockHive

自用的多机 Docker 管理面板。单二进制部署：后端 Go + Gin + Docker SDK，前端原生 HTML/JS（零构建），经 `go:embed` 一起打包进同一个可执行文件；存储用纯 Go SQLite 驱动（免 CGO），不依赖任何外部数据库。

- module：`github.com/kouleen/dock-hive`，Go 1.26
- 关键依赖：`github.com/docker/docker v28`（Docker SDK）、`gin`、`gorm.io/gorm` + `glebarez/sqlite`（纯 Go SQLite）、`golang.org/x/crypto`（bcrypt/SSH）
- 实时能力统一走 SSE，前端无周期性轮询

---

## 一、核心特性

- **多节点纳管**：一台面板统一管理多台 Docker 主机，支持 4 种接入方式（unix socket / 明文 TCP / TLS / SSH 隧道），复用同一套 Docker SDK。
- **资源管理**：容器（生命周期、创建/克隆/从镜像生成、日志流）、镜像（拉取/详情/清理/删除）、网络（创建/删除/连接/断开/详情）、数据卷（创建/删除/详情）。
- **账号与权限（RBAC）**：邮箱注册（SMTP 验证码）、登录会话、12 个权限点、3 个内置角色、自定义角色、用户/角色两级节点授权、节点级资源隔离。
- **操作审计**：所有变更类操作落库并经 SSE 实时推送，记录操作人（Actor）、节点、资源、结果与错误信息；只读查询不记录。
- **实时监控**：后台采样器定时采集在线节点与容器指标，写入内存缓存并通过 SSE 广播，取代前端定时轮询。
- **响应式前端**：浅色简约主题、移动端汉堡菜单、表格窄屏转卡片；自定义 toast/弹窗，无原生 `alert`。

---

## 二、目录结构（逐包说明）

| 路径 | 职责 |
| --- | --- |
| `main.go` | 装配配置、存储、客户端管理器、事件总线、心跳监控、采样器与 HTTP 服务；信号驱动的优雅退出。 |
| `internal/config` | 全部运行参数从环境变量读取并给默认值，禁止硬编码（见下文环境变量表）。 |
| `internal/store` | GORM + 纯 Go SQLite 连接（开启 WAL、`busy_timeout=5000`）、`AutoMigrate` 建表、内置角色幂等播种。 |
| `internal/model` | 持久化模型：`Node`、`AuditLog`、`Role`、`User`、`RoleNode`、`UserNode`，以及节点脱敏视图 `SafeNode` 与请求 DTO `NodeInput`。 |
| `internal/auth` | `passwords.go`（bcrypt 哈希/校验）、`email.go`（基于 `net/smtp` 的验证码发信）、`expiremap.go`（泛型 TTL 内存缓存）、`permissions.go`（12 个权限点与分组目录）。 |
| `internal/dockclient` | `factory.go` 按 4 种模式构建 Docker 客户端；`manager.go` 客户端缓存与失效；`dto.go` SDK 类型到前端 DTO 的映射。 |
| `internal/event` | 进程内发布订阅 `Broker`，定义 SSE 事件类型与 `NodeScoped` 节点归属接口。 |
| `internal/monitor` | 节点心跳循环：定时 Ping，连续失败达到阈值才判定离线并销毁底层连接。 |
| `internal/sampler` | 后台采样循环：定时采样在线节点/容器指标 → 内存缓存 → SSE 广播。 |
| `internal/service` | 业务编排层：认证（`auth.go`）、节点作用域（`scope.go`）、节点/容器/镜像/网络/卷/用户管理、审计落库。 |
| `internal/api` | Gin 路由、鉴权中间件、各资源 handler、SSE 流处理器与统一响应封装。 |
| `web` | `embed.go` 用 `//go:embed all:static` 把前端打进二进制；`static/` 下为 html/css/js。 |

数据库表（`AutoMigrate` 自动创建）：`nodes`、`audit_logs`、`roles`、`users`、`role_nodes`、`user_nodes`。

---

## 三、快速开始

### 本地构建运行

```bash
go build -o dock-hive ./main.go
./dock-hive
# 默认监听 :8080，数据库文件 ./dockhive.db
```

前端资源已通过 `go:embed` 打进二进制，无需单独部署；修改前端 JS 后必须重新 `go build`/`go run`，并在浏览器强制刷新（Cmd+Shift+R）。

### 容器部署

仓库提供 `Dockerfile`（多阶段构建，`CGO_ENABLED=0`）与 `docker-compose.yml`。compose 以只读方式挂载 `/var/run/docker.sock` 与 docker CLI，把容器内 8080 映射到宿主 8585。

> 注意：当前 `docker-compose.yml` 的 `environment` 只转发了早期的 6 个变量（HTTP/DB/心跳/采样），**未包含** SMTP、SSE 保活、会话 TTL、心跳失败阈值等新增变量。若要在容器内使用邮箱注册，需要自行把 `DOCKHIVE_SMTP_*` 等变量补进 compose。

---

## 四、环境变量

全部参数来自环境变量，缺省使用内置默认值（事实来源：`internal/config/config.go`）。

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `DOCKHIVE_HTTP_ADDR` | `:8080` | 面板监听地址。 |
| `DOCKHIVE_DB_PATH` | `./dockhive.db` | SQLite 文件路径；`store.Open` 会自动创建所在目录。 |
| `DOCKHIVE_HEARTBEAT_INTERVAL` | `15s` | 节点心跳轮询间隔。 |
| `DOCKHIVE_NODE_DIAL_TIMEOUT` | `8s` | 连接节点（SSH/TLS 握手、Docker ping）超时。 |
| `DOCKHIVE_STATS_SAMPLE_INTERVAL` | `1s` | 容器 CPU 采样窗口。 |
| `DOCKHIVE_SAMPLE_INTERVAL` | `5s` | 后台采样器节奏；非正时长回退默认，避免忙等。 |
| `DOCKHIVE_STATS_TIMEOUT` | `10s` | 单节点整批容器采样总超时，防止慢节点请求堆积。 |
| `DOCKHIVE_HEARTBEAT_FAIL_THRESHOLD` | `2` | 连续心跳失败多少次判定离线；`<1` 回退默认，吸收单次抖动。 |
| `DOCKHIVE_SSE_KEEPALIVE` | `30s` | SSE 保活注释帧间隔；`0s` 禁用；负值/非法格式回退默认。 |
| `DOCKHIVE_SESSION_TTL` | `24h` | 登录会话（内存 token）有效期；`<=0`/非法回退默认。 |
| `DOCKHIVE_SMTP_HOST` | 空 | SMTP 主机；**为空表示未配置**，发送验证码接口返回配置缺失错误（HTTP 503）。 |
| `DOCKHIVE_SMTP_PORT` | `587` | SMTP 端口。 |
| `DOCKHIVE_SMTP_USER` | 空 | SMTP 登录用户名。 |
| `DOCKHIVE_SMTP_PASSWORD` | 空 | SMTP 登录密码。 |
| `DOCKHIVE_SMTP_FROM` | 空 | 发件地址；与 Host 任一为空都视为未配置。 |

此外，`local` 模式在节点未配置 socket 路径时会读取标准 `DOCKER_HOST` 环境变量作为兜底（`dockclient/factory.go`）。

---

## 五、认证与权限模型

### 注册与登录（`internal/service/auth.go`）

- 注册需要邮箱验证码：`POST /api/auth/send-code` 发送 6 位数字验证码（`crypto/rand` 生成），验证码 10 分钟有效，同一邮箱 60 秒内只能重发一次。
- 密码至少 8 位，使用 bcrypt（`DefaultCost`）哈希落库，数据库只存哈希。
- **首位注册用户自动获得 `admin` 角色，其后注册用户默认 `operator`**。注册成功即创建会话并返回 token。
- 登录对「账号不存在」与「密码错误」返回同一文案，避免账号枚举；被停用账号返回专用提示。
- 会话是 32 字节随机 token，**仅存进程内存**（`ExpireMap`），TTL 由 `DOCKHIVE_SESSION_TTL` 控制；进程重启后所有会话失效，需重新登录。
- 会话只存身份不存权限：权限在每个请求时按角色实时解析，调整角色权限对下一次请求立即生效。

### 权限点（`internal/auth/permissions.go`，共 12 个）

| 资源 | 查看 | 管理 |
| --- | --- | --- |
| 节点 | `node:view` | `node:manage` |
| 容器 | `container:view` | `container:manage` |
| 镜像 | `image:view` | `image:manage` |
| 网络 | `network:view` | `network:manage` |
| 数据卷 | `volume:view` | `volume:manage` |
| 审计 | `audit:view` | — |
| 用户与权限 | — | `user:manage` |

### 内置角色（`internal/store/seed.go`，幂等播种、不可删除）

- `admin`（管理员）：持有全部 12 个权限点，绕过节点隔离可见全部节点。
- `operator`（操作员）：除 `user:manage` 外的全部权限点。
- `viewer`（只读用户）：仅 6 个查看权限（node/container/image/network/volume/audit 的 `:view`）。

内置角色的权限集合允许被管理员修改（仅禁止删除角色）；也可新建自定义角色。`IsValidPermission` 会在写入前校验权限点，防止脏值。

### 节点级资源隔离（`internal/service/scope.go`）

非 admin 用户的可见节点范围是三层并集，每次请求实时计算：

1. 本人拥有（节点 `created_by = 当前用户`）；
2. 角色授权（`role_nodes`，角色内用户继承）；
3. 用户追加授权（`user_nodes`）。

- `NodeScope.CanAccess` 统一在 `loadNode` 中判定，覆盖所有 `:id` 节点级路由，越权返回 403；空范围意味着看不到任何节点。
- 节点创建时写入 `created_by`；编辑接口强制保留原归属，防止越权转移；admin 可通过 `PUT /nodes/:id/owner` 转移 owner。
- 升级前遗留的无主节点（`created_by=0`）默认仅 admin 可见。
- **隔离粒度是节点级**：容器/镜像/网络/卷等资源通过「能否访问所属节点」间接隔离，没有更细的对象级 ACL。
- SSE 事件同样按 scope 过滤（`stream_handler.go` 的 `eventVisible`）：非 admin 只能收到实现了 `event.NodeScoped` 且落在其范围内的事件，全局通知类事件对普通用户丢弃。
- 审计列表对非 admin 强制追加 `node_id IN (scope)` 过滤，空范围直接返回空页；`node_id=0` 的用户/角色管理类审计对普通用户不可见。

### 鉴权链路（`internal/api/auth_middleware.go`）

- token 同时支持 `Authorization: Bearer <token>` 头与 `?access_token=` 查询参数（EventSource 无法自定义请求头，SSE/日志流走 query 通道）。
- `requireAuth` 校验会话并注入身份/权限/角色/作用域；`requirePermission(权限点)` 做路由级二次守卫，缺权限直接 403——前端隐藏按钮只是体验，后端独立拦截。
- 前端 401 时清除 token 并回到登录页，不需要手动刷新。

---

## 六、节点接入方式（`internal/dockclient/factory.go`）

| 模式 | 常量 | 说明 |
| --- | --- | --- |
| 本机 socket | `local` | 直连 unix socket（默认 `/var/run/docker.sock`），可用 `DOCKER_HOST` 兜底。 |
| 明文 TCP | `tcp` | Docker Remote API 明文（约定 2375），**无加密无认证，连通即等同宿主 root，仅限可信内网**；UI 保留红色风险横幅。 |
| TLS | `tls` | Remote API over TLS（默认 2376），需 CA、客户端证书与私钥，强制 TLS1.2、不跳过证书校验。 |
| SSH 隧道 | `ssh` | SSH 转发远端 unix socket，支持私钥/密码两种认证；隧道之上复用同一套 SDK，能力与 TLS 对等。 |

- 敏感凭证（SSH 密码/私钥、TLS 私钥等）以 PEM 明文存入本地 SQLite，接口只回传 `*_set` 布尔标记，不回传密钥。
- 请求 DTO（`NodeInput`）与持久化模型（`Node`）分离：`Node` 的敏感字段是 `json:"-"`（双向忽略），不能直接用于绑定请求，否则前端传入的凭证会被静默丢弃。
- SSH 模式调大了隧道内连接池（每主机 16 条 idle、上限 32），减少批量采样时反复 open channel 的开销。

---

## 七、资源管理要点

### 容器

- 创建/克隆/从镜像生成共用同一套前端表单与 `POST /nodes/:id/containers/create`；支持多网络（首个走 `NetworkMode`，其余创建后逐个 `NetworkConnect`，`host`/`none` 独占）、端口映射、卷挂载、重启策略、环境变量、TTY 等。
- 自定义网络不存在时由 `ensureNetwork` 自动创建（仅在 `NetworkInspect` 返回 NotFound 时触发，其它错误上抛）。
- 日志按 `Config.Tty` 分流：TTY 容器 `io.Copy` 透传原始字节流，非 TTY 才用 `stdcopy.StdCopy` 解复用；历史与 follow 实时流职责分离（follow 用 `tail=0` 不重放历史），支持时间范围（daemon 侧 `since` 硬过滤）、向上翻页（递增 tail + `until` 游标）、关键词过滤与下载。

### 镜像

- 列表、详情（`inspect`）、拉取、删除、悬空清理；镜像 ID 一律走查询参数 `?imageId=`，规避镜像名中的斜杠与路由通配冲突。

### 网络（`internal/service/network.go`）

- 列表聚合每个网络的接入容器数；详情返回子网与接入容器清单。
- 删除前置校验（纯函数）：内置网络 `bridge/host/none` 禁止删除（`ErrNetworkBuiltIn`）；仍被容器占用禁止删除并提示占用数（`ErrNetworkInUse`）。
- 支持容器连接（可带网络别名）与断开（支持 force）。网络名经查询参数传递。

### 数据卷（`internal/service/volume.go`）

- 列表、详情、创建（名称可留空由 daemon 生成，驱动默认 local，支持 labels）、删除。
- 删除前置校验（纯函数 `validateVolumeRemoval`）：`RefCount>0` 且未强制时拒绝（`ErrVolumeInUse`）；`RefCount=-1`（daemon 不可得）不在服务层拦截，交 daemon 终裁。
- **容量不可得不伪造**：daemon 对非 local 驱动返回 `Size=-1`，DTO 映射为 `null`，前端显示「-」而非 0；引用计数 `-1` 显示「未知」。前端对被引用卷的强制删除采用二次确认弹窗。

### 操作审计（`internal/model/audit.go`、`internal/api/audit_handler.go`）

- 资源类型：`node/container/image/network/volume/user/role`；记录 Actor（操作人邮箱，无会话的后台动作记 `system`）。
- 支持按操作人（`?actor=`）、资源类型、节点、结果等过滤；所有变更动作的成功与失败路径都写审计，只读操作不记录。

---

## 八、实时机制（SSE）

- 统一事件总线端点 `GET /api/events`，前端 EventSource 经 `?access_token=` 携带会话订阅。
- 事件类型（`internal/event/broker.go`）：`node_status`、`notify`、`audit`、`node_stats`、`container_stats`。
- 每 30s（`DOCKHIVE_SSE_KEEPALIVE` 可调，`0s` 禁用）下发一帧 SSE 注释 `: keepalive`，浏览器自动忽略，仅用于防止代理掐断空闲连接。
- 后台采样器（`sampler`）按 `DOCKHIVE_SAMPLE_INTERVAL` 定时采样并广播指标，前端正常连接时零周期请求；断线重连成功后做一次全量拉取补齐，**不降级为定时轮询**。
- 优雅退出：`http.Server` 通过 `BaseContext` 绑定根 context，收到退出信号后 SSE、日志 follow 等长连接的 request ctx 立即取消，`Shutdown` 不必干等超时；再用 WaitGroup 等心跳/采样循环退出，最后关闭存储与客户端。

---

## 九、前端结构（`web/static/js`）

| 模块 | 职责 |
| --- | --- |
| `api.js` | 统一 fetch 封装，自动注入 Bearer token；401 时清 token 并触发登录守卫；`eventSourceURL` 自动拼接 `access_token`。 |
| `auth.js` | 会话状态、`currentUser`/`permissions`，`hasPermission()` 是前端权限判断的唯一入口。 |
| `sse.js` | EventSource 订阅与断线重连（仅重连成功触发一次性全量补偿）。 |
| `store.js` | 前端状态、节点列表、SSE 数据接线。 |
| `ui.js` | `openModal`/`confirmDialog`/`toast`、`escapeHTML`、时间与字节格式化。 |
| `app.js` | hash 路由表，每条路由带 `perm` 字段，`visibleRoutes` 按权限过滤导航与手敲 URL。 |
| `views/` | `login`、`nodes`、`containers`、`container-form`、`images`、`networks`、`volumes`、`audit`、`users` 各页面。 |

约定：视图模块导出 `{ async render(el){ ...; return cleanupFn } }`；所有用户数据经 `textContent`/`escapeHTML` 渲染，不用未转义的 `innerHTML` 拼接，杜绝 XSS；禁用原生 `alert`。

---

## 十、API 概览（均挂在 `/api` 下）

- 公开（免登录）：`GET /health`、`POST /auth/send-code`、`POST /auth/register`、`POST /auth/login`。
- 认证：`POST /auth/logout`、`GET /auth/me`、`GET /events`（SSE）。
- 节点：`/nodes` CRUD、`/nodes/groups`、`/nodes/test`、`/nodes/:id/test|detail|stats|sampling`、`PUT /nodes/:id/owner`。
- 用户/角色（均需 `user:manage`）：`/users` CRUD、`/users/:id/password`、`/users/:id/nodes` GET/PUT、`/roles`、`/roles/catalog`、`/roles/:id/permissions`、`/roles/:id/nodes` GET/PUT。
- 容器：`/nodes/:id/containers` 列表/创建/详情/统计/日志与 start/stop/restart/pause/unpause/rename/remove。
- 网络：`/nodes/:id/networks` GET/POST/DELETE + `inspect`/`connect`/`disconnect`。
- 数据卷：`/nodes/:id/volumes` GET/POST/DELETE + `inspect`。
- 镜像：`/nodes/:id/images` GET/DELETE + `inspect`/`pull`/`prune`。
- 审计：`GET /audit`。

静态段（如 `networks/inspect`、`volumes/inspect`、`containers/create`）与 `:id`/`:cid` 参数段平级共存，Gin 静态优先，不会产生路由冲突。

---

## 十一、已知限制、架构债与待办

1. **节点凭证明文存储**：SSH 密码/私钥、TLS 私钥等以明文 PEM 存入 SQLite，仅适用自用信任环境；待接入主密钥加密落盘（见 `model/node.go` TODO）。
2. **SSH 主机密钥**：目前仅支持「跳过校验」，未支持 known_hosts 指纹录入；未显式放开时默认拒绝连接而非静默降级。
3. **内存态重启失效**：登录会话与注册验证码只存进程内存，进程重启后全部失效需重新登录/重发验证码。
4. **磁盘指标口径**：Docker API 无法获取主机磁盘总量，磁盘卡片是 Docker 数据占用口径，并非整盘容量。
5. **compose 环境变量滞后**：`docker-compose.yml` 未转发 SMTP、SSE、Session、心跳阈值等新增变量，容器内使用注册/调参需自行补齐。
6. **明文 TCP（2375）风险**：无加密无认证，仅限可信内网；跨不可信网络优先用 SSH 隧道或 TLS 2376。
7. **隔离粒度**：当前为节点级隔离，无容器/镜像等对象级 ACL；多用户并发操作同一节点内资源不做进一步权限切分（自用面板的有意取舍）。
8. **访问日志**：`requestLogger` 目前是空实现，结构化 logger 待替换。
9. **验证边界**：开发机无 Docker 运行时，针对真实 daemon 的操作（TTY 日志、网络/卷创建删除、容器生命周期等）无法本地端到端验证，仅能保证编译、单元测试、前端语法与字段契约。

---

## 十二、测试与本地验证

```bash
# 格式化与编译
gofmt -w <改动文件>
go build ./...

# 静态检查（全量 go vet ./... 在部分沙箱会挂死，按改动包执行）
go vet ./internal/api/... ./internal/service/... ./internal/dockclient/...

# 全量单元测试（不依赖外部 Docker/数据库实体）
go test -count=1 ./...

# 前端语法检查
for f in web/static/js/*.js web/static/js/views/*.js; do node --check "$f"; done
```

测试覆盖重点：鉴权中间件（匿名/伪造 token 401、缺权限 403、SSE query token、越权 403）、节点作用域三层并集、用户/角色管理与自操作保护、审计 Actor 与 scope 过滤、网络/卷删除前置校验纯函数、卷容量 `-1 → null` 映射、路由静态段与权限守卫。
