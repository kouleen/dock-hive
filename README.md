# DockHive

自用的多机 Docker 管理面板。单二进制部署：后端 Go + Gin + Docker SDK，前端原生 HTML/JS（零构建），经 `go:embed` 一起打包进同一个可执行文件；存储用纯 Go SQLite 驱动（免 CGO），不依赖任何外部数据库。

- module：`github.com/kouleen/dock-hive`，Go 1.26
- 关键依赖：`github.com/docker/docker v28`（Docker SDK）、`gin`、`gorm.io/gorm` + `glebarez/sqlite`（纯 Go SQLite）、`golang.org/x/crypto`（bcrypt/SSH）
- 实时能力统一走 SSE，前端无周期性轮询

---

## 一、核心特性

- **多节点纳管**：一台面板统一管理多台 Docker 主机，支持 4 种接入方式（unix socket / 明文 TCP / TLS / SSH 隧道），复用同一套 Docker SDK。
- **资源管理**：容器（生命周期、创建/克隆/从镜像生成、日志流）、镜像（拉取/更新、打标签/删标签、详情/清理/删除、Dockerfile 构建与仓库推送）、网络（创建/删除/连接/断开/详情，支持 IPv6 双栈与自定义 ULA 子网）、数据卷（创建/删除/详情）。
- **Compose 编排**：按容器 `com.docker.compose.project` 标签自动聚合项目与服务（四种接入模式通用）；SSH 节点经主机 shell 执行 `docker compose` V2（回退 V1）完成 `up -d`/`down`/`pull`/`config`，支持可选 `--env-file` 加载 `.env` 做变量插值，非 SSH 节点支持项目级启动/停止/重启与聚合日志，编排按钮按节点能力置灰。SSH 节点另支持面板内 YAML 编辑：远端文件加载、在线编辑后经 SSH 安全写回（自动备份 + 临时文件原子替换 + 回读校验），无需 SFTP 服务端；并提供「新建编排项目」向导——指定节点目录、加载该目录下文件、选择/新建 compose 文件与可选 `.env` 后直接进入编排。
- **账号与权限（RBAC）**：邮箱注册（SMTP 验证码）、登录会话、16 个权限点、3 个内置角色、自定义角色、用户/角色两级节点授权、节点级资源隔离。
- **操作审计**：所有变更类操作落库并经 SSE 实时推送，记录操作人（Actor）、节点、资源、结果与错误信息；只读查询不记录。
- **实时监控**：后台采样器定时采集在线节点与容器指标，写入进程内有界环形缓冲（默认保留 60 分钟）并通过 SSE 广播，前端零依赖内联 SVG 曲线实时刷新，无定时轮询；节点级原始点同时攒批落 SQLite（`metric_points` 宽表，默认保留 24h，定时淘汰），重启后监控页先查库回填再由 SSE 续接。
- **告警引擎**：7 类指标（节点离线、节点 CPU/内存/Docker 占用、容器 CPU/内存、容器异常退出）的静态阈值规则，支持持续时长判定、firing/resolved 状态机、冷却抑制与重启基准重建；三通道通知（面板内 SSE、邮件、Webhook），告警事件落 SQLite 并分页查询。
- **响应式前端**：浅色简约主题、移动端汉堡菜单、表格窄屏转卡片；自定义 toast/弹窗，无原生 `alert`。

---

## 二、目录结构（逐包说明）

| 路径 | 职责 |
| --- | --- |
| `main.go` | 装配配置、存储、客户端管理器、事件总线、心跳监控、采样器与 HTTP 服务；信号驱动的优雅退出。 |
| `internal/config` | 全部运行参数从环境变量读取并给默认值，禁止硬编码（见下文环境变量表）。 |
| `internal/store` | GORM + 纯 Go SQLite 连接（开启 WAL、`busy_timeout=5000`）、`AutoMigrate` 建表、内置角色幂等播种。 |
| `internal/model` | 持久化模型：`Node`、`AuditLog`、`Role`、`User`、`RoleNode`、`UserNode`、`AlertRule`、`AlertEvent`、`MetricPoint`，以及节点脱敏视图 `SafeNode`、请求 DTO `NodeInput`/`AlertRuleInput` 与对外视图 `AlertRuleView`/`AlertEventView`。 |
| `internal/auth` | `passwords.go`（bcrypt 哈希/校验）、`email.go`（基于 `net/smtp` 的验证码与通用邮件发送）、`expiremap.go`（泛型 TTL 内存缓存）、`permissions.go`（16 个权限点与分组目录）。 |
| `internal/dockclient` | `factory.go` 按 4 种模式构建 Docker 客户端；`manager.go` 客户端缓存与失效；`dto.go` SDK 类型到前端 DTO 的映射。 |
| `internal/event` | 进程内发布订阅 `Broker`，定义 SSE 事件类型（含 `alert`）与 `NodeScoped` 节点归属接口。 |
| `internal/monitor` | 节点心跳循环：定时 Ping，连续失败达到阈值才判定离线并销毁底层连接。 |
| `internal/sampler` | 后台采样循环：定时采样在线节点/容器指标 → 内存缓存与历史引擎 → SSE 广播。 |
| `internal/metrics` | 泛型有界环形缓冲与按节点/容器组织的历史引擎；容量由「历史窗口/采样间隔」换算并夹在 `[10,10000]`，纯内存态、重启清空。 |
| `internal/metricstore` | 节点级原始指标点的 SQLite 温数据层：采样帧入内存队列 → 定时单事务批量刷盘（默认 30s）→ 按保留期（默认 24h）定时淘汰；查库失败/写库失败均内部消化降级，不阻断采样与 SSE；DTO 与宽表行互转全部为纯函数。 |
| `internal/hoststats` | SSH 主机命令通道采集宿主机真实指标：一次会话读取 `/proc/stat`（300ms 双采样算 CPU 增量）、`/proc/meminfo`（MemAvailable，老内核回退 Free+Buffers+Cached）、`df -Pk /`（根分区容量），解析全为纯函数并带单测。 |
| `internal/alert` | 告警评估引擎：订阅事件总线消费采样/离线事件，阈值状态机（normal/pending/firing）、持续时长、冷却抑制、退出宽限、重启 firing 基准重建；`notify.go` 三通道 `PersistentSink`（面板内/邮件/Webhook，失败隔离、Webhook 有限重试）。 |
| `internal/mailtmpl` | 外发邮件 HTML 模板（验证码、告警）：table 布局 + 内联样式兼容主流邮件客户端，`html/template` 自动转义，零外部图片/样式依赖。 |
| `internal/service` | 业务编排层：认证（`auth.go`）、节点作用域（`scope.go`）、节点/容器/镜像/网络/卷/用户管理、Compose 项目聚合与编排（`compose.go`）、SSH 文件读写与 YAML 编辑写回（`compose_file.go`）、告警规则 CRUD 与事件查询、审计落库。 |
| `internal/api` | Gin 路由、鉴权中间件、各资源 handler、SSE 流处理器与统一响应封装。 |
| `web` | `embed.go` 用 `//go:embed all:static` 把前端打进二进制；`static/` 下为 html/css/js 与站点图标（`favicon.svg` 矢量版 + `favicon.ico` 含 16/32/48 三尺寸 PNG 条目，品牌图形为蓝色圆角底上的白色集装箱船）。 |

数据库表（`AutoMigrate` 自动创建）：`nodes`、`audit_logs`、`roles`、`users`、`role_nodes`、`user_nodes`、`alert_rules`、`alert_events`、`metric_points`、`build_records`。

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
| `DOCKHIVE_METRICS_HISTORY_WINDOW` | `60m` | 节点/容器指标环形缓冲保留窗口；非正或非法格式回退默认。仅内存态，重启清空（告警事件落库不受影响）。 |
| `DOCKHIVE_METRICS_RETENTION` | `24h` | 节点级原始点在 `metric_points` 表的保留期；超时行由后台定时删除。非正或非法格式回退默认，避免新点被立即淘汰。 |
| `DOCKHIVE_METRICS_FLUSH_INTERVAL` | `30s` | 指标点攒批刷盘间隔：采样帧先进内存队列，到点单事务批量写 SQLite；非正或非法格式回退默认，避免 Ticker panic。 |
| `DOCKHIVE_ALERT_WEBHOOK_URL` | 空 | 告警 Webhook 通道全局接收地址（兜底）；规则可在表单内单独配置规则级地址并优先于本变量，两者都为空时该通道在事件上记录失败而非静默成功。 |
| `DOCKHIVE_ALERT_EMAIL_TO` | 空 | 告警邮件收件人，逗号分隔；为空时回退发给启用中的 admin 角色邮箱（无可用收件人则记失败）。 |
| `DOCKHIVE_COMPOSE_TIMEOUT` | `120s` | SSH 节点单条 `docker compose` 编排命令（up/pull 等）与 YAML 文件读写整段流程的执行超时；`<=0`/非法格式回退默认，避免长命令被零时长立即取消。 |

此外，`local` 模式在节点未配置 socket 路径时会读取标准 `DOCKER_HOST` 环境变量作为兜底（`dockclient/factory.go`）。

---

## 五、认证与权限模型

### 注册与登录（`internal/service/auth.go`）

- 注册需要邮箱验证码：`POST /api/auth/send-code` 发送 6 位数字验证码（`crypto/rand` 生成），验证码 10 分钟有效，同一邮箱 60 秒内只能重发一次。
- **外发邮件 MIME 规范**（`internal/auth/email.go` + `internal/mailtmpl`）：头部严格 CRLF、头体单个空行分隔；中文主题走 RFC 2047 编码；正文 `quoted-printable` 编码（纯 ASCII 传输，中文不经中间链路损坏）；模板为 table 布局 + 全内联样式的响应式 HTML（品牌色头部、卡片、验证码大字块、告警级别配色），动态字段经 `html/template` 自动转义防注入。
- 密码至少 8 位，使用 bcrypt（`DefaultCost`）哈希落库，数据库只存哈希。
- **首位注册用户自动获得 `admin` 角色，其后注册用户默认 `operator`**。注册成功即创建会话并返回 token。
- 登录对「账号不存在」与「密码错误」返回同一文案，避免账号枚举；被停用账号返回专用提示。
- 会话是 32 字节随机 token，**仅存进程内存**（`ExpireMap`），TTL 由 `DOCKHIVE_SESSION_TTL` 控制；进程重启后所有会话失效，需重新登录。
- 会话只存身份不存权限：权限在每个请求时按角色实时解析，调整角色权限对下一次请求立即生效。

### 权限点（`internal/auth/permissions.go`，共 16 个）

| 资源 | 查看 | 管理 |
| --- | --- | --- |
| 节点 | `node:view` | `node:manage` |
| 容器 | `container:view` | `container:manage` |
| 镜像 | `image:view` | `image:manage` |
| 网络 | `network:view` | `network:manage` |
| 数据卷 | `volume:view` | `volume:manage` |
| Compose 编排 | `compose:view` | `compose:manage` |
| 审计 | `audit:view` | — |
| 监控告警 | `monitor:view` | `monitor:manage` |
| 用户与权限 | — | `user:manage` |

### 内置角色（`internal/store/seed.go`，幂等播种、不可删除）

- `admin`（管理员）：持有全部 16 个权限点，绕过节点隔离可见全部节点，且只有 admin 能新建/修改 `node_id=0` 的全局告警规则。
- `operator`（操作员）：除 `user:manage` 外的全部权限点（含监控查看与告警规则管理）。
- `viewer`（只读用户）：8 个查看权限（node/container/image/network/volume/compose/audit/monitor 的 `:view`），监控页只能看曲线与告警，规则开关与编辑入口不渲染，直接调写接口由后端返回 403。

老库升级时 `BackfillBuiltInRolePermissions` 对内置角色做权限**并集补齐**（只增不删），自定义角色不动。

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

### 节点预检诊断与 daemon 配置管理（`internal/service/node_preflight.go`、`internal/service/node_daemon.go`、`internal/api/node_maintenance_handler.go`）

只支持 SSH 节点（本机/TCP/TLS 没有主机命令通道，入口在卡片上直接隐藏）。新增两条能力，解决「新节点没装 Docker 时连通测试只报一句笼统错误」：

- **预检诊断**：`POST /nodes/preflight`（表单里未保存的配置，挂 `node:manage`）与 `GET /nodes/:id/preflight`（已保存节点，挂 `node:view`）。先用一次独立 TCP 拨号判定网络可达性，再用 `Manager.DialSSH` 建一次性 SSH 连接（不写客户端缓存，避免污染按节点 ID 缓存的连接池），失败按错误文本归类为 `network`/`auth`/`host_key`/`ssh_failed`；连通后单会话执行批量采集脚本，一次性拿到 `/etc/os-release`、内核/架构、`id -u`、`sudo -n true`、systemd、`command -v docker/dockerd`、`systemctl is-active docker`、socket 存在/可读写、daemon.json 与代理 drop-in（base64 单行传输）、snap docker、podman-docker、SELinux、firewalld。结论收敛为 `ready`/`docker_missing`/`docker_stopped`/`socket_missing`/`permission` 等枚举 + 中文 `summary`，前端渲染成诊断卡片。
- **安装指引（不代跑）**：`docker_missing` 时按包管理器（apk / apt / dnf-yum）生成带 `sudo` 前缀的安装命令（官方脚本 + `--mirror Aliyun`），前端提供代理输入框（生成 `export http_proxy/https_proxy` 前缀）、复制按钮与「重新检测」；面板不自动安装 Docker。
- **daemon 配置管理**：`GET /nodes/:id/daemon-config` 返回 daemon.json 原文与解析结果、`registry-mirrors`、其余保留键、代理 drop-in 原文与三项代理值、Docker 版本、运行中容器数（重启影响提示）、`can_manage` 与不可写原因。`POST /nodes/:id/daemon-config` 以 SSE 逐行回显（`progress`/`done`/`error`，与镜像拉取、compose 流同协议），**仅 admin**（`node:manage` 之外再加 `isAdmin` 双重校验）。
- **写入语义**：只替换 `registry-mirrors`（`nil` 不改、空数组删除）并写代理 systemd drop-in（三项全空则移除），daemon.json 的其它键原样保留（解析用 `json.Decoder.UseNumber`，未改动的数值键不会变成科学计数法）；现有文件不是合法 JSON 时直接拒绝覆盖并在弹窗回显解析错误。
- **安全与回滚**：写入前备份为 `daemon.json.bak.<ts>`（drop-in 同样备份），文件内容用 base64 经 `tee` 落盘以规避远端 shell 转义；随后 `daemon-reload`，勾选重启时执行 `restart docker` 并轮询 `is-active` + `docker info` 探活，任一环节失败自动恢复备份/删除新建文件并重启回原状；成功后 `Manager.Invalidate` 丢弃旧 socket 连接。写 `/etc` 要求 root 或**免密** sudo，面板不接收、不存储 sudo 密码。操作写 `node.daemon_config` 审计（只记是否配置代理与是否重启，不记代理值）。

---

## 七、资源管理要点

### 容器

- 创建/克隆/从镜像生成共用同一套前端表单与 `POST /nodes/:id/containers/create`；支持多网络（首个走 `NetworkMode`，其余创建后逐个 `NetworkConnect`，`host`/`none` 独占）、端口映射、卷挂载、重启策略、环境变量、TTY 等。
- 自定义网络不存在时由 `ensureNetwork` 自动创建（仅在 `NetworkInspect` 返回 NotFound 时触发，其它错误上抛）。
- 日志按 `Config.Tty` 分流：TTY 容器 `io.Copy` 透传原始字节流，非 TTY 才用 `stdcopy.StdCopy` 解复用；历史与 follow 实时流职责分离（follow 用 `tail=0` 不重放历史），支持时间范围、向上翻页、关键词过滤与下载。时间过滤的关键在 Docker 的 `tail/since/until` 作用顺序——daemon **先按 `tail` 只取整份日志的最后 N 行，再在这 N 行内用 `since/until` 二次过滤**，历史时间窗下小 tail 取到的文件末 N 行不属于该窗口，必然查出 0 行。因此**所有带时间窗的查询（预设「最近 N 分钟」与「自定义范围」，后者下拉展开两个 `datetime-local` 起止控件、任一侧可留空）统一走后端定长分页**：前端固定发 `tail=all` + `limit=50`，daemon 扫描整份日志后由 `since/until` 做真正的时间裁剪，handler 侧 `ringLineBuffer` 以恒定内存（仅保留最后 50 行、环形覆盖最旧行）截尾返回窗口内最新 50 行，单次响应/DOM 节点都受控，跨天大窗口不再一次性灌全量；向上滚动以当前最旧行时间戳为 `until` 游标前移（`since` 不变，翻页不越窗口起点），每页恒定 50 行，返回不足 50 行即到顶。`limit` 经 `parseLogLimit` 只接受正整数并截断到 `maxLogPageLimit=1000` 兜底。「全部」模式（since/until 皆空）不受该语义限制：首屏 `tail=50` 直接取文件末 50 行，翻页递增 `tailWindow`（50→100→150，Docker 无 offset 能力下的唯一可行方式），观感同为每次 +50 行、以去重零新增判到顶。下载请求不带 `limit`，时间窗仍 `tail=all` 导出窗口全量、全部模式维持 5000 行上限，分页截尾不影响导出。前端 `datetime-local` 取的是浏览器本地墙钟时间，`readRange` 经 `toLocalRFC3339` 输出**带本地时区偏移的 RFC3339（如 `2026-12-10T00:08:13+08:00`）**，入参字符串与用户所选时间逐字一致、不做 UTC 回退；偏移量取自浏览器时区，因此它与 `...Z` 形式表示同一时刻（Go/dockerd 按 RFC3339 解析偏移，负偏移同样合法），查询语义不变，只是入参不再出现「退 8 小时」的观感。首屏、翻页、下载三个入口共用同一构造器，参数口径一致。应用自定义历史窗口时自动关闭「跟随」并断开 SSE，避免窗口外实时行混入历史视图。工具栏分两行布局：首行是关键词框、跟随/时间戳/自动换行开关与清屏/下载按钮；第二行 `.log-filter-row` 独占时间范围下拉、自定义起止控件与「上下文行」单选组（匹配前/匹配后/上下各三选一、radio 互斥，配单个行数框，语义同 grep 的 `-B`/`-A`/`-C`，0~500 硬上限、空值/负数归零；无关键词时整组 `disabled` 变灰不可选，由 `syncContextState` 随关键词有无切换，避免在无过滤态误配置；radio/checkbox 统一由全局 `input[type="checkbox"], input[type="radio"]` 复位表单控件的 `width:100%/padding/border/background` 并固定 15px，否则 iOS WebKit 会把原生圆点/勾画在被撑大的输入框里、放大并压住文案（桌面 Chrome 因 intrinsic 尺寸处理不同而侥幸正常；`.switch` 的视觉隐藏 checkbox 写在规则之后，仍保持 0×0 不回归））。上下文匹配是纯前端行为，只作用于已加载的 DOM 行、不发任何请求（故「匹配前」方向更旧的行若尚未向上翻页加载、DOM 中不存在则无从带出，翻页加载后 `applyFilter` 经 `updateCount` 自动重算即补齐，属数据边界而非方向逻辑失效）：有关键词时先标记全部命中行，再以每个命中行为中心按半径扩张可见区间（相邻命中的区间自动合并去重，首尾边界自动截断），命中行加 `.match` 蓝底+左侧色条、仅因上下文带出的相邻行加 `.ctx` 弱化为 68%、其余 `.hide`，计数在有上下文时显示「匹配 X / 显示 Y / 共 N 行」、无上下文维持「匹配 X / 共 N 行」，清空关键词即移除两类标记恢复全量展示。日志弹窗头部 ✕ 之前提供铺满/恢复图标按钮（`openModal` 的 `fullscreen` 选项渲染，向外/向内四角箭头随状态切换）：点击只切换 `.modal.fullscreen` 类，尺寸由 CSS flex 高度链路决定（无 JS 写死宽高、无 setTimeout），铺满时日志框 `flex:1` 撑满视口，跟随态切换后同步重排并重新贴底，恢复后回到原 860px 弹窗尺寸。

### 镜像（`internal/service/image.go`、`internal/api/image_handler.go`）

- 列表、详情（`inspect`）、拉取、更新、打标签、删除、悬空清理；镜像 ID 一律走查询参数 `?imageId=`，规避镜像名中的斜杠与路由通配冲突。
- **更新镜像（`UpdateImage`）**：按镜像原有 tag 引用重新拉取，更新前后各做一次 `ImageInspect` 并对比镜像 ID——ID 不变即远端无新版本（`already_latest=true`，对应 Docker 的 *Image is up to date*），ID 变化则标签已指向新镜像（`changed=true`），结果与短 ID 一并经 SSE done 帧回前端区分展示。拉取内核 `streamImagePull` 与普通拉取共用、不重复记审计，更新单独写 `image.update` 审计（含 `changed/old/new`）。引用校验为纯函数 `validateUpdateReference`：空引用、悬空占位标签 `<none>:<none>`、digest 锚定引用（`repo@sha256:...`，内容不可变无更新语义）一律拒绝。
- **更新的语义边界（如实告知，不代用户做危险动作）**：重新拉取只会把 tag 移到新镜像，旧镜像变为悬空 `<none>` 但**不会自动删除**；正在运行的容器仍持有旧镜像，**必须重建容器才会切换新版本**，面板确认弹窗与结果弹窗均明示该约束，不提供「更新并强制重建容器」的一键动作。
- **拉取/更新可选仓库凭据**：两个端点的请求体均接受可选的 `username/password`，**仓库地址无需填写**——service 用 Docker 官方 `distribution/reference` 库从镜像标签前缀单点解析 registry（纯函数 `registryServerFromReference`：显式前缀含端口原样返回，无前缀短名归一为 Docker Hub 的 `https://index.docker.io/v1/`，与 `docker login` 口径一致），再经 `encodeRegistryAuth` 编码为 Docker API 契约的 base64 鉴权头透传给 `ImagePullOptions.RegistryAuth`；用户名为空即匿名拉取（鉴权头为空串，走节点已有的 docker login 状态）。**凭据仅在本次请求内存活，不入库、不入审计日志**，与推送/构建弹窗的安全口径完全一致。
- **打标签（`TagImage`，`POST /images/tag`，挂 `image:manage`，零新增权限点）**：`docker tag` 语义的本地操作——SDK `ImageTag` 只在节点元数据上给镜像追加/重指一个引用名，**不复制镜像层、无网络传输、不推送仓库**；目标标签已存在时按 Docker 原生覆盖语义重新指向源镜像。目标引用经纯函数 `validateTagTarget` 校验：复用通用 `validateImageReference`（拒空/悬空占位/空白/超长），再用 `distribution/reference` 解析，拒绝 digest 锚定（tag 目标必须是 `name:tag`），缺省 tag 经 `TagNameOnly` 补 `:latest`、短名归一为 `docker.io/library/...` 全名后再下发。行内「打标签」按钮对**悬空镜像同样开放**，是给 `<none>` 镜像补名后接续推送的入口；操作写 `image.tag` 审计（含 `target=` 归一引用），成功后前端刷新列表展示新标签。

### 镜像构建与推送（`internal/service/image_build.go`、`internal/dockclient/manager.go`、`internal/api/image_build_handler.go`）

- **双构建上下文来源**：
  - **远端目录（仅 SSH 节点）**：面板经 SSH 在节点上执行 `tar -C <目录> -cf - .`，由新增的 `RunCommandStream` 原语拿到 `io.ReadCloser` 流式管道，**不落临时文件**直喂 Docker SDK `ImageBuild`；路径复用 Compose 同一套 `validateComposePath` 安全校验（拒绝越界与相对路径），命令参数经 `shellQuote` 转义。非 SSH 节点走该模式会在 service 层被明确拒绝。
  - **本地上传（四种接入模式通用）**：浏览器 multipart 上传上下文文件，handler 用 `http.MaxBytesReader` 限制 50 MiB（`service.MaxUploadContextBytes`），service 用标准库 `archive/tar` 在内存打包（文件数上限 2000），纯函数 `safeContextPath` 归一化路径并拒绝绝对路径与 `..` 穿越；支持内联 Dockerfile 文本覆盖上下文中的同名条目。**目录结构靠 `paths` 清单而非 multipart filename 传输**：Go 1.26 起 `mime/multipart` 的 `Part.FileName()` 按 RFC 7578 强制 `filepath.Base` 消毒，`internal/config/service.go` 这类多层相对路径在服务端只剩基名（曾导致上传上下文目录层级被拍平、Docker 构建找不到 internal 包）；因此前端把 filename 置为序号基名 `upload_<i>`、相对路径按同序写入普通表单字段 `paths`（表单值不经过文件名消毒），handler 的 `buildFilesFromForm` 按下标配对还原，数量不一致直接 400，无 `paths` 时回退 filename 兼容旧前端，路径穿越仍由 `safeContextPath` 兜底。**前端在发请求前按同一 50 MiB 阈值预检**（文件列表实时显示总字节数，超限直接 toast 拦截）——因为服务端在上传中途触发 `MaxBytesReader` 会切断 TCP 连接，浏览器只能得到不透明的 `Failed to fetch`，预检可把这类失败变为明确的中文提示；`streamBuildSSE` 还会把传输层 `TypeError` 统一改写为带排查方向（面板容器重启/网络中断/上下文超限）的错误。
- **构建参数与标签**：标签经纯函数 `normalizeBuildTags` 去空白/去重/校验（上限 16 个），`validateImageReference` 拒绝空引用与 `<none>:<none>`；`--build-arg` 转换为 SDK 要求的 `map[string]*string`（保留 nil 指针语义），另支持 `--no-cache`、强制拉取基础镜像、`--platform`。
- **SSE 实时流**：构建/推送均为 POST + SSE，帧协议与镜像拉取一致（`event: progress/done/error`）；`parseBuildStream` 逐行解析经典 builder 的 `stream/aux/errorDetail` 与 BuildKit 的 `status/id` 两类帧，非 JSON 行原样入日志；日志在 service 侧用 `logAccumulator` 有界累积（默认 256 KiB，超限置截断标记），前端日志区限 2000 行防止 DOM 膨胀。`RunCommandStream` 的 `cmdStream` 用 `sync.Once` 保证 `Close` 幂等，并由 context 看门狗在请求取消时关闭 SSH session，防 goroutine 泄漏。
- **仓库推送与凭据安全**：`PushImage` 先经 `registryServerFromReference` 从推送引用解析 registry（前端不提供仓库地址字段，杜绝手填与标签前缀不一致），再按 Docker API 契约把 `{username,password,serveraddress}` 编码为 base64 注册中心鉴权头；**凭据每次弹窗手输、仅在请求内存活，不入库不入日志**。构建成功可在同一弹窗接续推送（携带 `build_id` 回写记录），镜像页也提供独立推送入口。
- **构建历史（`build_records` 表）**：构建开始即落 `building` 记录，成功/失败都回写状态、日志、错误信息与耗时，失败同样保留历史；支持分页查询（信封 `{total,page,page_size,items}`）、状态过滤、节点作用域隔离、详情查看与日志下载、删除（仅删面板记录，不删节点镜像）。审计复用 `image` 资源类型，action 为 `image.build`/`image.push`，**零新增权限点**：构建/推送/文件读写/删记录挂 `image:manage`，历史查看挂 `image:view`。

### 网络（`internal/service/network.go`）

- 列表聚合每个网络的接入容器数；详情返回子网与接入容器清单。
- 删除前置校验（纯函数）：内置网络 `bridge/host/none` 禁止删除（`ErrNetworkBuiltIn`）；仍被容器占用禁止删除并提示占用数（`ErrNetworkInUse`）。
- 支持容器连接（可带网络别名）与断开（支持 force）。网络名经查询参数传递。
- **IPv6 双栈创建**：创建表单提供 IPv6 开关（`enable_ipv6`），开启后向 daemon 传 `CreateOptions.EnableIPv6=true`；`ipv6_subnet` 可选——留空由 Docker 从默认 ULA 池自动分配，显式填写则进入 `IPAM.Config`（IPv4 仍走 daemon 默认池，两者不冲突），适合多节点 ULA 子网规划。子网经纯函数 `validateIPv6Subnet` 校验：`net.ParseCIDR` 判合法性、`To4()==nil` 排除误填的 IPv4 段，非法时返回 `ErrNetworkInvalidIPv6Subnet` 并映射 400；未开 IPv6 开关时入参里的子网会被 `normalizeCreateNetworkInput` 强制清空，审计 detail 记录 `ipv6` 开关与子网。前提：Docker 26+ 默认内置 IPv6 支持并自动管理 ip6tables，老版本（<26）需先在 `daemon.json` 显式启用 `"ip6tables": true` 且 daemon 本身具备 IPv6 出口，否则创建会被 daemon 拒绝。

### 数据卷（`internal/service/volume.go`）

- 列表、详情、创建（名称可留空由 daemon 生成，驱动默认 local，支持 labels）、删除。
- 删除前置校验（纯函数 `validateVolumeRemoval`）：`RefCount>0` 且未强制时拒绝（`ErrVolumeInUse`）；`RefCount=-1`（daemon 不可得）不在服务层拦截，交 daemon 终裁。
- **容量不可得不伪造**：daemon 对非 local 驱动返回 `Size=-1`，DTO 映射为 `null`，前端显示「-」而非 0；引用计数 `-1` 显示「未知」。前端对被引用卷的强制删除采用二次确认弹窗。

### Docker Compose 编排（`internal/service/compose.go`、`internal/service/compose_file.go`、`internal/api/compose_handler.go`）

- **双轨能力模型**：项目发现与服务聚合走 Docker SDK，读取容器的 `com.docker.compose.project`/`...service`/`...config_files`/`...working_dir` 标签反向归并，**四种接入模式通用**；真正的 YAML 编排（up/down/pull/config）需要主机 shell，仅 SSH 节点可用。前端经 `GET /compose/capabilities` 拿到 `orchestration` 标记，非 SSH 节点把「编排」按钮置灰并说明原因。
- **SSH CLI 路径**：`detectComposeBinary` 优先探测 `docker compose`（V2 子命令）、回退 `docker-compose`（V1 独立二进制），结果按节点 ID 缓存（`sync.Map`，仅缓存成功结果，失败不缓存，节点装好后免重启生效）。命令由纯函数 `buildComposeCommand` 构造：动作走固定白名单（`up/down/pull/config`，`up` 固定追加 `-d` 后台化，`down` 刻意不带 `-v` 以保护数据卷），文件路径/项目名/服务名等一切外部输入经 `shellQuote` 单引号转义，`validateComposePath` 再强制绝对路径、拒绝换行/空字节，封死 shell 注入。可选 `env_file` 入参映射 compose 顶层 `--env-file`（放在 action 之前，留空则该选项完全不出现），同样强制绝对路径并转义，用于 `.env` 变量插值；是否加载完全由用户决定，不做隐式默认。
- **pull 可选私有仓库凭据（无仓库地址输入框）**：`ComposeActionInput` 接受可选 `username/password`，仅 `pull` 动作且用户名非空时生效，匿名拉取请求体与旧版完全一致。仓库地址不让用户手填——后端先经既有 SSH 读文件通道拉取全部 compose 文件，纯函数 `extractRegistryHosts` 用正则提取 `image:` 字段并经 `distribution/reference` 解析 registry（`${...}`/`$VAR` 插值条目静态不可解析则跳过，Docker Hub 短名归一为空串，多文件结果去重保序，全部无法识别时回退 Hub 登录）。`buildComposePullAuthCommand` 据此生成一次性 shell 脚本：`mktemp -d` 建独立 HOME 目录，`docker login` 与 `docker compose pull` 全部经 `HOME=$AUTH_DIR` 重定向，**绝不污染节点真实 `~/.docker/config.json`**，`trap EXIT` 保证任何退出路径都清理；密码经单引号 here-doc 走 `--password-stdin`，不进进程 argv（`ps` 不可见），密码含换行/空字节/定界符串直接拒绝，用户名与 registry 一律 `shellQuote` 转义；V1/V2 CLI 通吃（V1 docker-compose 同样读 `$HOME/.docker/config.json`）。函数同时产出执行版与脱敏版两条命令，**回显的 `Command` 与审计日志只写脱敏版（密码行替换为 `***`）**，凭据仅在请求内存活、不入库。
- **pull 实时流式（SSE，区别于 up/down/config 的阻塞回显）**：`RunComposeCLIStream` 复用构建同款 `RunCommandStream` SSH 原语拿输出管道，`bufio.Scanner` 逐行读出，handler 经 `POST /compose/action/stream` 按 `event:progress` 帧实时推送（帧协议与镜像拉取/构建完全一致），命令结束推 `done`（携带脱敏命令与 1 MiB 有界累积输出，超限截断但实时行不受影响），非 SSH/未装 compose/参数非法等前置失败推 `error` 帧；退出码非零仍走 `done` 并带 `success=false`，不转 HTTP 错误。**执行前经 `withMergedStderr` 把子命令包成 `( ... ) 2>&1`**：`docker compose pull` 的进度行（`Pulling/Downloading/Extract/Pull complete`）全部写在 stderr，而 `RunCommandStream` 只转发 stdout，不合并则成功路径下实时日志窗全程空白；子 shell 对单行匿名命令与多行凭据登录脚本同样生效且退出码透传。该重定向仅限流式展示通道——构建上下文 tar 流若合并 stderr，错误字节会污染 tar 归档，那条链路保持原样。扫描时 `normalizeStreamLine` 剥离非 TTY 输出残留的 `\r`、跳过纯空白行。**失败分支不回显 SSH 层内部错误**：其文本内嵌完整执行命令，凭据模式会带上密码 here-doc，`result.Error` 与审计 `ErrorMessage` 统一写脱敏结论（「退出码非零，详细错误见上方输出」），compose 自身的错误细节随合并流有界累积在 `result.Output` 中回传。前端 pull 弹窗**不渲染终端式黑色日志框**（pull 进度行对操作无决策价值），只保留状态条与浅色命令回显；失败时 done 帧携带的合并输出在浅红错误块（`.log-pre.light.err`）中展示，诊断信息不丢。SSE 连接仍全程保持以支持「取消拉取」——AbortController 断开 SSE 后 request ctx 看门狗关闭 SSH session，远端 pull 进程随之终止；up/down/config 的结果弹窗同样把输出块从黑框改为浅色表面（`.log-pre.light`），输出为空时整块省略。专用「项目日志」查看器不受影响，仍是带过滤/跟随的深色终端视图。命令构造、凭据脚本与脱敏审计与阻塞路径同源（抽取共享 `prepareComposeCommand`，`up/down/config` 仍走 `RunComposeCLI` 一次性 JSON 回显）。注意非交互 SSH 没有 PTY，compose 在管道下只产出纯文本进度行，终端里靠回车刷新的动态百分比进度条依赖 TTY，此通道天然不产生，逐行文本已可看清每个镜像/层执行到哪一步。
- **SDK 项目级路径**：`start/stop/restart` 遍历项目下全部容器调 Docker API，不解析 YAML、不创建/销毁编排资源，仅驱动已存在的容器；部分失败时汇总每个服务的错误并在结果里给出「成功 N/总数」。
- **项目日志（与单容器日志同构）**：不再返回分节大字符串，改为结构化的 `ComposeLogLine{service,stream,line}`。历史走 `ProjectLogLines`：逐容器 `ContainerInspect` 判 TTY，TTY 原始流 `io.Copy`、非 TTY 用 `stdcopy` 解复用，`composeLineSplitter` 按行切分并打上服务/流标签，`tail/timestamps/since/until` 原样下推到每个服务容器；follow 走 `ProjectLogStream`，对项目下各服务容器并发 `Follow` 订阅、goroutine fan-in 到带缓冲通道，由单一 pump 线程回调 handler 编码 SSE（帧 `event:log` + `{service,stream,line}`，避免并发写 `ResponseWriter`），客户端断开即 `cancel` 全部读取并经 `select` 放弃残留发送，无 goroutine 泄漏。单服务读取失败降级为一行 stderr 诊断，不影响其余服务。`follow=0` 返回 JSON `{project,lines}`，带 `download=1` 时由 `RenderComposeLogSections` 还原为按服务分节的 `.log` 文本（文件名经 `SafeLogName` 消毒防路径穿越）。前端查看器复用容器日志的 ANSI 清理与时间戳解析，工具栏同样分两行并共用 `.log-filter-row`：支持关键词过滤与上下文行（匹配前/匹配后/上下各三选一 radio 互斥 + 单个行数框，grep `-B`/`-A`/`-C` 同构，无关键词时整组 `disabled` 禁用，命中行 `.match` 高亮、上下文行 `.ctx` 弱化，纯前端作用于已加载行，与单容器日志控件完全一致）、时间窗（预设窗口与「自定义范围」起止时间查询，`since/until` 经同一 `readRange` 构造器下推；统一发 `tail=all` + `limit=50`，各服务容器先全量时间过滤、handler 对聚合数组截尾最新 50 行，`until` 游标翻页每页恒定 50 行、不足 50 行即到顶，规避 Docker「先 tail 取文件末 N 行再按时间二次过滤」导致的 0 行问题；「全部」模式首屏 `tail=50`、翻页递增 tailWindow，行为与单容器日志完全一致；下载不带 limit 仍导出窗口全量）、SSE 跟随、时间戳/自动换行开关、清屏、下载、向上翻页与回到底部，每行额外带按服务名哈希取色的服务标签。工具栏与单容器日志共用「大窗口/恢复小窗」按钮（`bindFullscreenToggle` + `.modal.fullscreen`），铺满后日志框随视口撑高，恢复即回到原弹窗尺寸，两处行为完全一致。
- **执行结果回显**：命令只要真正下发，退出码非零不转成 HTTP 错误，而写入 `ComposeCommandResult.success=false/error`，把 stdout 与 stderr 诊断一并返回前端弹窗展示；仅非 SSH、未装 compose、非法入参、上下文超时等基础设施故障才返回错误码。
- **超时与审计**：单条命令受 `DOCKHIVE_COMPOSE_TIMEOUT`（默认 120s）独立约束，不复用采样类短超时；`up/down/pull` 与项目级启停写 `compose` 资源审计（`config`/日志/列表只读不记录）。
- **面板内 YAML 编辑（无 SFTP 依赖）**：不引入 `pkg/sftp`，复用既有 SSH 命令通道 + 标准库 base64 完成文件传输。读：远端 `base64 <path>` 输出后 Go 侧解码；写：内容 base64 编码后按 20KB/块拆成多条 `printf|base64 -d` 写入同目录临时文件（块大小远低于 Linux 单参数 128KB 上限，大文件自动追加），再 `cp -p` 备份原文件（`<path>.bak.时间戳`，备份失败即中止、原文件不动）、`mv -f` 原子替换，最后回读与本地内容逐字节比对，不一致自动用备份回滚；任何中途失败都清理临时文件。单文件上限 1 MiB（`maxComposeFileSize` 常量），前端同值预校验；路径复用 `validateComposePath` 强制绝对路径并转义。写入记 `compose.file_write` 审计（含备份路径），读取不记；两端均限 SSH 节点，非 SSH 直接拒绝。
- **新建编排项目向导（仅 SSH）**：列表「刷新」旁的「＋ 新建」按钮（非 SSH 节点按能力置灰）打开向导。先填节点上的编排目录绝对路径，`ListNodeDirectory` 经 `ls -1Ap <dir> | base64` 列举该目录**一层**条目（`-a` 保证隐藏的 `.env` 可见、`-p` 给目录追加 `/` 后缀），纯函数 `parseDirectoryListing` 解码并过滤 `.`/`..`、按尾斜杠区分文件/目录、拼成绝对路径，超过 `maxDirEntries`（500）截断防止巨型目录撑爆响应；支持点目录逐级进入/返回上级。在条目里点选或手工填写 compose 文件（必填）与可选 `.env`（可点选 `.env*` 或填待新建路径、可一键清除），项目名默认取目录名；两者都能直接唤起上文的安全写入编辑器新建/修改，最后「进入编排」把 compose 文件与 `.env` 透传进既有编排弹窗（`orchestrateModal` 第四参 `isNew=true`）。**入口决定动作可用性**：新建入口的项目尚未部署、节点上没有可停止的容器，弹窗内「停止 down」按钮置灰并在 title 说明需先 `up -d`，up/pull/config 不受影响；从项目列表「编排」入口进入时 `isNew=false`，四个动作全部可用。向导不落库、不产生新表，路径仍由后端 `validateComposePath` 权威校验；目录列举为只读不记审计。

### 操作审计（`internal/model/audit.go`、`internal/api/audit_handler.go`）

- 资源类型：`node/container/image/network/volume/compose/user/role/alert`；记录 Actor（操作人邮箱，无会话的后台动作记 `system`）。
- 支持按操作人（`?actor=`）、资源类型、节点、结果等过滤；所有变更动作的成功与失败路径都写审计，只读操作不记录。告警规则的创建/更新/删除/启停写 `alert` 资源审计；告警事件本身由引擎产生，不记审计。

### 监控指标与历史（`internal/metrics`、`internal/metricstore`、`internal/sampler`）

- 采样器按 `DOCKHIVE_SAMPLE_INTERVAL`（默认 5s）采集在线节点指标，经 SSE `node_stats`/`container_stats` 广播。单轮采样的时间盒为各支路预算之和（`sampleBudget`：拨号超时 + 批次超时，SSH 节点再加主机命令超时 6s），而非让所有支路共享同一个 `DOCKHIVE_STATS_TIMEOUT` 截止时间；SSH 主机指标在支路零最先单独采集（保证 CPU 测量窗口落在静默期），随后容器批次 stats 与 Docker `DiskUsage` 两支路并发、失败互不阻断。
- **容器批次的完整性保障**：`StatsBatch` 限并发 6 采样运行容器（16 容器 3 波完成），每个容器另有 5s 独立时间盒（夹到不超过批次超时）——单个慢容器超时只牺牲自己，不再占住并发槽把同批尾部容器拖过总截止时间。此前所有支路共享 10s 预算时，主机采集先吃掉一块、16 容器/并发 4 需 4 波，尾部容器每轮批量撞线被静默跳过，表现为部分容器曲线点状残缺且每轮缺失集合随机变化。
- **两套资源口径并存**：① Docker 口径——CPU/内存是「全部运行容器占用之和」（Docker v28 的 Info 已无主机空闲内存字段），磁盘是镜像层+卷+构建缓存的 Docker 数据占用；② 主机口径（`NodeStats.host`，仅 SSH 节点）——经主机命令通道采集的整机 CPU（`/proc/stat` 双采样增量）、真实内存（MemTotal-MemAvailable）、根分区已用/总量（`df`）。前端卡片与曲线在 `host` 存在时优先主机口径并标注「宿主机整机」，Docker 数据占用降为副文本；`host=null`（local/tcp/tls 节点或命令失败）时完全回退 Docker 口径，不伪造零值。
- 历史引擎按节点持有节点序列与每容器序列的有界环形缓冲，容量 = `历史窗口 / 采样间隔`（夹在 `[10,10000]`），容器/节点消失时 prune 对应序列；`GET /nodes/:id/metrics/history` 返回快照（空数组/空 map 而非 null），挂 `monitor:view` 并经节点 scope 校验。
- **两层存储与重启回填**：热数据 = 环形缓冲近 60min 原始点（SSE 实时链路不变）；温数据 = 节点级原始点落 SQLite `metric_points` 宽表（一行一帧，含 Docker 聚合口径与 SSH 主机口径，`has_host` 区分「不可得」与零值），保留期 `DOCKHIVE_METRICS_RETENTION`（默认 24h）。采样器每轮把节点帧投入 `metricstore` 内存队列，刷盘循环按 `DOCKHIVE_METRICS_FLUSH_INTERVAL`（默认 30s）单事务批量插入并删除过期行；写库失败批次回队重试、队列触顶（20000 点）丢最旧帧保护内存，任何持久层故障都不阻断采样与 SSE。
- **历史查询合并口径**：环形缓冲已满（默认 720 点）时零查库直接返回；缓冲较短（典型为进程重启后）时，以环形最旧点时间为严格上界查库回填，SQL 用 `sampled_at <` 保证两段无重叠、升序拼接，总数不超过前端消费上限；查库报错降级为纯内存结果。容器级点当前仅存环形缓冲，不参与落库回填。
- 容器迷你曲线卡片展示**容器名称而非裸 ID**：`StatsBatch` 复用同一次 `ContainerList` 结果（零额外请求），由纯函数 `dockclient.AttachContainerMeta` 把名称与 12 位短 ID 回填进每帧 `ContainerStats`；前端按名称排序、名称省略号截断并以 `title` 悬浮全名，名称缺失时回退短 ID。卡片头部为名称/指标两行纵向布局，避免长名称把 CPU/内存 指标挤折行。
- 不可得口径：主机内存总量取不到时 `mem_total=0`、内存百分比按 0 处理并在前端显示「主机内存总量不可得」；前端不伪造零值，无采样显示「-」。
- **告警评估与监控卡片同口径（所见即所告警）**：引擎 `nodeMetricValue` 在 `Host` 存在时取主机口径（`node.cpu`/`node.mem` 为整机百分比、`node.disk` 为根分区已用字节），`Host=nil` 时回退 Docker 容器聚合/Docker 数据占用口径；两套口径的选择与前端卡片完全一致，避免「卡片显示主机 CPU 90% 但引擎按容器聚合值评估、永不告警」的断层。`node.disk` 规则选项统一命名为「节点磁盘占用（字节）」，非 SSH 节点实际仍为唯一可得的 Docker 数据占用口径。

### 告警引擎与通知（`internal/alert`、`internal/service/alert_rule.go`）

- **规则模型**：7 类指标分节点级（`node.offline`/`node.cpu`/`node.mem`/`node.disk`）与容器级（`container.cpu`/`container.mem`/`container.exited`）；阈值类指标配比较符（`>`/`>=`/`<`/`<=`）与阈值，状态类（离线/异常退出）不需要比较符；规则含持续时长、冷却时间、严重级别（info/warning/critical）、通道集合、可选规则级 `webhook_url`（勾选 webhook 通道时表单展开，留空回退全局环境变量；非空时后端校验必须是带主机名的 http/https 绝对地址、长度 ≤512）与启用开关，`node_id=0` 为全局规则（仅 admin）。
- **评估状态机**：引擎单 goroutine 订阅事件总线，启用规则集 10s TTL 缓存避免高频查库；指标连续越限达到持续时长才由 pending 转 firing，firing 期重复越限去重，恢复正常即 resolved，冷却窗口内边界抖动被抑制；容器退出有 2 轮缺失宽限，防止采样抖动误报。
- **容器规则的目标匹配**：`StatsBatch` 产出的 map 以容器完整 ID 为键、可读名称挂在 value 上，规则表单里的 `container_match` 填的是容器名；引擎通过纯函数 `findContainerStats` 按「完整 ID → 容器名 → 12 位短 ID」顺序定位目标，阈值规则与 exited 规则共用同一匹配。若直接用名字索引 ID-keyed map 会恒为 nil：阈值规则静默永不 fire、exited 规则反向误报持续缺失，两类故障都被该匹配层一并消除。
- **重启基准重建**：进程启动时从库内未 resolve 的 firing 事件还原状态，重启后只补发后续 resolve，不重复 fire 通知。
- **三通道通知**：`in_panel`（落库 + SSE `alert` 事件，默认始终可达）、`email`（复用 SMTP 邮件器，收件人取 `DOCKHIVE_ALERT_EMAIL_TO`，为空回退启用中 admin）、`webhook`（POST JSON，5s 超时、最多 3 次指数退避重试；目标地址优先取规则级 `webhook_url`，空白回退全局 `DOCKHIVE_ALERT_WEBHOOK_URL`，两者皆空记通道失败）；通道之间失败隔离，成功/失败通道分别写入事件，通知 panic 有 recover 兜底，不会击穿引擎 goroutine。规则级地址只在进程内随事件瞬态传递（`gorm:"-"`），不写入 `alert_events`。
- **事件查询**：`GET /alerts` 分页（默认 20、上限 200）支持 `status`/`severity` 过滤，非 admin 强制 `node_id IN scope`，空 scope 返回空页。事件同时返回 `fired_at` 与 `resolved_at`，告警中心表格分列「触发时间」与「恢复时间」（触发中记录的恢复时间显示 `-`），移动端卡片同步展示两列。
- **非目标**：当前不做人工 ack/认领、告警静默期计划与通知模板定制；告警规则删除后历史事件保留（规则名是快照），只是不再评估。

---

## 八、实时机制（SSE）

- 统一事件总线端点 `GET /api/events`，前端 EventSource 经 `?access_token=` 携带会话订阅。
- 事件类型（`internal/event/broker.go`）：`node_status`、`notify`、`audit`、`node_stats`、`container_stats`、`alert`（告警 fire/resolve，载荷实现 `NodeScoped`，非 admin 同样按节点 scope 过滤）。
- 每 30s（`DOCKHIVE_SSE_KEEPALIVE` 可调，`0s` 禁用）下发一帧 SSE 注释 `: keepalive`，浏览器自动忽略，仅用于防止代理掐断空闲连接。
- 后台采样器（`sampler`）按 `DOCKHIVE_SAMPLE_INTERVAL` 定时采样并广播指标，前端正常连接时零周期请求；断线重连成功后做一次全量拉取补齐，**不降级为定时轮询**。
- 优雅退出：`http.Server` 通过 `BaseContext` 绑定根 context，收到退出信号后 SSE、日志 follow 等长连接的 request ctx 立即取消，`Shutdown` 不必干等超时；再用 WaitGroup 等心跳/采样循环退出，最后关闭存储与客户端。
- 访问日志（`requestLogger`）：每个请求结束后向标准日志输出一行 `HTTP <方法> <路径> -> <状态码> (<耗时>, <字节>)`，只记 URL 路径、不记 query/body/Authorization，避免令牌与仓库凭据落盘；`docker logs dock-hive` 可直接据此判定请求是否到达面板及结束状态，是区分浏览器 `Failed to fetch`（请求未到达：容器重启/网络中断/上传超限被切连接）与业务失败（请求到达、SSE error 帧）的第一证据。

---

## 九、前端结构（`web/static/js`）

| 模块 | 职责 |
| --- | --- |
| `api.js` | 统一 fetch 封装，自动注入 Bearer token；401 时经 `handleUnauthorized()` 清 token 并触发登录守卫；`eventSourceURL` 自动拼接 `access_token`。镜像拉取/更新这类 POST 流式接口无法走统一封装，由视图层裸 fetch 手动注入同一 Bearer 头并在 401 时复用 `handleUnauthorized()`，保证「token 失效自动登出」对所有请求口径一致。 |
| `auth.js` | 会话状态、`currentUser`/`permissions`，`hasPermission()` 是前端权限判断的唯一入口。 |
| `sse.js` | EventSource 订阅与断线重连（仅重连成功触发一次性全量补偿）。 |
| `store.js` | 前端状态、节点列表、SSE 数据接线（含告警事件分发与铃铛未读计数）。 |
| `chart.js` | 零依赖内联 SVG 折线/面积图：自适应 viewBox、阈值虚线、null 点断线不伪造零值。 |
| `ui.js` | `openModal`/`confirmDialog`/`toast`、`escapeHTML`、时间与字节格式化；`openModal` 的 `fullscreen` 选项在弹窗头部 ✕ 前渲染铺满/恢复图标，以 `.modal.fullscreen` 类驱动大窗口切换。 |
| `app.js` | hash 路由表，每条路由带 `perm` 字段，`visibleRoutes` 按权限过滤导航与手敲 URL；顶栏铃铛按 `monitor:view` gating。 |
| `views/` | `login`、`nodes`、`containers`、`container-form`、`images`、`builds`（Dockerfile 构建：双上下文来源、构建参数、推送凭据、实时日志与历史回看）、`networks`、`volumes`、`compose`、`audit`、`users` 各页面；`monitor`（实时监控/告警中心/告警规则三 Tab）、`alerts`（告警事件列表与规则管理表单）。 |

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
- Compose（查看挂 `compose:view`，动作挂 `compose:manage`）：`GET /nodes/:id/compose/capabilities|projects|services|file|dir`（`dir` 经 SSH 列举目录一层条目，供新建向导选文件）、`GET /nodes/:id/compose/logs`（`follow=1` 返回 SSE 帧 `{service,stream,line}`；`follow=0` 返回结构化 `lines`，支持 `tail/timestamps/since/until`，`download=1` 导出按服务分节文本）；`POST /nodes/:id/compose/file`（SSH YAML 读写：加载/安全写回）、`POST /nodes/:id/compose/action`（SSH CLI：up/down/pull/config，body 可选 `env_file` 映射 `--env-file`）、`POST /nodes/:id/compose/project/action`（SDK 项目级：start/stop/restart）。
- 镜像：`/nodes/:id/images` GET/DELETE + `inspect`/`pull`/`update`（SSE 进度流，body 可选 `username/password` 私有仓库凭据，仓库地址从镜像标签自动解析，匿名拉取时留空；update 的 done 帧携带 changed 与前后短 ID）/`prune`/`push`（SSE 推送流，body 含 reference 与仅请求内存活的 username/password 凭据）/`build`（SSE 构建流：JSON 远端目录形态或 multipart 上传形态）+ `build/dir`/`build/file`（SSH 目录浏览与 Dockerfile 读写，`image:manage`）。
- 构建历史：`GET /builds`（`image:view`，分页信封 `{total,page,page_size,items}`，支持 `status` 过滤与节点作用域强制过滤）、`GET /builds/:id`（详情，含完整日志）、`DELETE /builds/:id`（`image:manage`，仅删记录不删镜像）。
- 监控（`monitor:view`）：`GET /nodes/:id/metrics/history`（SQLite 温数据回填 + 环形缓冲快照合并，响应结构不变）。
- 告警：`GET /alerts`（事件分页，`?page&page_size&status&severity`，`monitor:view`）；`/alerts/rules` GET（`monitor:view`）/POST（`monitor:manage`），`/alerts/rules/:id` PUT/DELETE 与 POST `/alerts/rules/:id/toggle`（均 `monitor:manage`）。
- 审计：`GET /audit`。

静态段（如 `networks/inspect`、`volumes/inspect`、`containers/create`）与 `:id`/`:cid` 参数段平级共存，Gin 静态优先，不会产生路由冲突。

---

## 十一、已知限制、架构债与待办

1. **节点凭证明文存储**：SSH 密码/私钥、TLS 私钥等以明文 PEM 存入 SQLite，仅适用自用信任环境；待接入主密钥加密落盘（见 `model/node.go` TODO）。
2. **SSH 主机密钥**：目前仅支持「跳过校验」，未支持 known_hosts 指纹录入；未显式放开时默认拒绝连接而非静默降级。
3. **内存态重启失效（部分缓解）**：登录会话、注册验证码与指标环形缓冲仍只存进程内存，进程重启后会话需重新登录、容器级曲线历史清空；节点级曲线已由 `metric_points` 表承载 24h 温数据，重启后自动查库回填（告警规则与告警事件本来就落 SQLite，不受影响；引擎靠库内未 resolve 的 firing 事件重建评估基准）。待办：容器级点落库与 1min 聚合冷数据层（7–30 天）尚未实现。
4. **磁盘指标口径**：Docker API 无法获取主机磁盘总量，local/tcp/tls 节点的磁盘卡片仍是 Docker 数据占用口径（镜像层+卷+缓存），并非整盘容量；SSH 节点已通过 `df` 额外提供宿主机根分区真实已用/总量，展示在主卡片，Docker 数据占用保留为副文本。
5. **compose 环境变量滞后**：`docker-compose.yml` 未转发 SMTP、SSE、Session、心跳阈值、监控历史窗口、指标保留期/刷盘间隔与告警通道等新增变量，容器内使用注册/调参/告警外发/指标调优需自行补齐。
6. **明文 TCP（2375）风险**：无加密无认证，仅限可信内网；跨不可信网络优先用 SSH 隧道或 TLS 2376。
7. **隔离粒度**：当前为节点级隔离，无容器/镜像等对象级 ACL；多用户并发操作同一节点内资源不做进一步权限切分（自用面板的有意取舍）。
8. **告警能力边界**：邮件/Webhook 是尽力而为的通知（失败只记录在事件上、不重试引擎评估），无人工 ack/认领、静默期计划与通知模板定制；单进程内存评估态不支持多实例水平扩展，告警引擎多副本部署会重复通知（当前单二进制部署的有意约束）。
9. **验证边界**：开发机无 Docker 运行时，针对真实 daemon 的操作（TTY 日志、网络/卷创建删除、容器生命周期、真实采样曲线与告警触发链路等）无法本地端到端验证，仅能保证编译、单元测试（纯函数/假实现/httptest）、前端语法与字段契约。
10. **Compose 编排的通道边界**：`up/down/pull/config` 与 YAML 文件读写都依赖主机 shell，仅 SSH 接入节点可用；local/tcp/tls 节点没有命令通道，只能做基于 label 的项目查看、项目级 start/stop/restart 与聚合日志，编排与文件编辑入口在前端置灰/隐藏、后端也独立拒绝。YAML 编辑走 SSH 命令通道 + base64 传输而非 SFTP 协议（无需节点开启 SFTP 子系统，但要求节点存在 `base64`/`cp`/`mv` 等 coreutils 命令，常规 Linux 默认具备），单文件上限 1 MiB，仅支持单文件在线编辑（多文件 override 仍靠路径列表分别执行），不提供目录浏览与二进制文件上传。项目发现依赖容器已携带 compose label，未部署过的项目不会出现在列表里（属预期，非故障）。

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

测试覆盖重点：鉴权中间件（匿名/伪造 token 401、缺权限 403、SSE query token、越权 403）、节点作用域三层并集、用户/角色管理与自操作保护、审计 Actor 与 scope 过滤、网络/卷删除前置校验纯函数、卷容量 `-1 → null` 映射、路由静态段与权限守卫、指标环形缓冲淘汰/容量兜底/快照隔离、告警规则十五分支校验与 scope 越权、告警状态机（持续达标/去重/冷却/退出宽限/重启基准重建）、三通道通知失败隔离与 Webhook 重试（fakeMailer + httptest）、告警事件 scope 过滤分页。
