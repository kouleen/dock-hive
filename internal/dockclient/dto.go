package dockclient

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
)

// PortMapping 容器端口映射。
type PortMapping struct {
	Type      string `json:"type"`
	Host      string `json:"host"`
	HostPort  uint16 `json:"host_port"`
	Container uint16 `json:"container_port"`
}

// ContainerDTO 容器列表/详情统一视图。
type ContainerDTO struct {
	ID        string                     `json:"id"`
	Name      string                     `json:"name"`
	Image     string                     `json:"image"`
	ImageID   string                     `json:"image_id"`
	State     string                     `json:"state"`
	Status    string                     `json:"status"`
	Running   bool                       `json:"running"`
	Ports     []PortMapping              `json:"ports"`
	Labels    map[string]string          `json:"labels"`
	CreatedAt time.Time                  `json:"created_at"`
	Stats     *ContainerStats            `json:"stats,omitempty"`
	Detail    *container.InspectResponse `json:"detail,omitempty"`
}

// ContainerStats 单次采样的资源占用。
type ContainerStats struct {
	// Name 容器名称（不带前导 /），由 StatsBatch 从 ContainerList 结果填充，
	// 让监控卡片直接展示可读名称而非 64 位 ID；采样失败或名称缺失时为空串。
	Name string `json:"name"`
	// ShortID 12 位短 ID，名称不可得时前端回退展示用。
	ShortID    string    `json:"short_id"`
	CPUPercent float64   `json:"cpu_percent"`
	MemUsage   int64     `json:"mem_usage"`
	MemLimit   int64     `json:"mem_limit"`
	MemPercent float64   `json:"mem_percent"`
	NetworkRx  int64     `json:"network_rx"`
	NetworkTx  int64     `json:"network_tx"`
	BlockRead  int64     `json:"block_read"`
	BlockWrite int64     `json:"block_write"`
	SampledAt  time.Time `json:"sampled_at"`
}

// ImageDTO 镜像视图。
type ImageDTO struct {
	ID          string    `json:"id"`
	ShortID     string    `json:"short_id"`
	RepoTags    []string  `json:"repo_tags"`
	RepoDigests []string  `json:"repo_digests"`
	Size        int64     `json:"size"`
	CreatedAt   time.Time `json:"created_at"`
	// Containers 引用该镜像的容器数量（含已停止）。
	Containers int64 `json:"containers"`
	// Dangling 悬空镜像（无 tag，即 <none>）。
	Dangling bool `json:"dangling"`
}

// NetworkDTO 节点网络视图，供创建容器时选择接入网络与网络管理页列表展示。
type NetworkDTO struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Driver   string `json:"driver"`
	Scope    string `json:"scope"`
	Internal bool   `json:"internal"`
	// BuiltIn 标记 Docker 预置网络（bridge/host/none），其余为用户自定义网络。
	BuiltIn bool `json:"built_in"`
	// Containers 接入该网络的容器数量，由 service 层对每个网络做 inspect 聚合得到；
	// inspect 探测失败时降级为 0，不拖垮整个列表。
	Containers int `json:"containers"`
	// CreatedAt 网络创建时间，同样来自 inspect；列表摘要不可得时为零值。
	CreatedAt time.Time `json:"created_at"`
}

// NetworkContainerDTO 网络详情中的接入容器条目。
type NetworkContainerDTO struct {
	ID          string `json:"id"`
	ShortID     string `json:"short_id"`
	Name        string `json:"name"`
	IPv4Address string `json:"ipv4_address"`
	IPv6Address string `json:"ipv6_address"`
	MacAddress  string `json:"mac_address"`
}

// NetworkDetailDTO 网络详情：在列表视图基础上补充子网、接入容器清单与网络级配置。
type NetworkDetailDTO struct {
	NetworkDTO
	// Subnets IPAM 中声明的子网列表，空网络为空数组而非 null。
	Subnets []string `json:"subnets"`
	// AttachedContainers 接入容器清单，按容器 ID 排序保证渲染稳定；
	// 命名避开嵌入字段 NetworkDTO.Containers（计数），防止 JSON 键冲突。
	AttachedContainers []NetworkContainerDTO `json:"attached_containers"`
	Labels             map[string]string     `json:"labels"`
	Options            map[string]string     `json:"options"`
	EnableIPv6         bool                  `json:"enable_ipv6"`
	Attachable         bool                  `json:"attachable"`
}

// VolumeDTO 数据卷视图。
type VolumeDTO struct {
	Name       string `json:"name"`
	Driver     string `json:"driver"`
	Scope      string `json:"scope"`
	Mountpoint string `json:"mountpoint"`
	// RefCount 引用该卷的容器数；daemon 不可得时为 -1（与 SDK 哨兵一致），前端按未知显示「-」而非伪造 0。
	RefCount int64 `json:"ref_count"`
	// Size 卷占用字节数。daemon 对非 local 驱动返回 -1 表示不可得，此时映射为 nil，
	// 前端显示「-」；绝不能把不可得伪造成 0（TR-10.2）。
	Size      *int64            `json:"size"`
	CreatedAt time.Time         `json:"created_at"`
	Labels    map[string]string `json:"labels"`
}

// NodeStats 节点级资源汇总。
type NodeStats struct {
	CPUPercent float64 `json:"cpu_percent"`
	MemUsage   int64   `json:"mem_usage"`
	MemTotal   int64   `json:"mem_total"`
	MemPercent float64 `json:"mem_percent"`
	// DockerDataUsage Docker 数据目录占用（镜像层+卷+构建缓存），Docker API 拿不到主机磁盘总量。
	DockerDataUsage int64 `json:"docker_data_usage"`
	// Host 宿主机真实资源指标，仅 SSH 节点经主机命令通道采集可得；
	// 非 SSH 节点或采集失败时为 nil，前端回退上面的 Docker 容器聚合口径，绝不伪造零值。
	Host           *HostStats `json:"host"`
	ContainerCount int        `json:"container_count"`
	RunningCount   int        `json:"running_count"`
	SampledAt      time.Time  `json:"sampled_at"`
}

// HostStats 宿主机维度真实资源指标（/proc、df 口径），与容器聚合口径并列存在。
type HostStats struct {
	CPUPercent  float64 `json:"cpu_percent"`
	MemUsage    int64   `json:"mem_usage"`
	MemTotal    int64   `json:"mem_total"`
	MemPercent  float64 `json:"mem_percent"`
	DiskTotal   int64   `json:"disk_total"`
	DiskUsage   int64   `json:"disk_usage"`
	DiskPercent float64 `json:"disk_percent"`
}

// MetricsHistory 节点历史指标查询结果：节点级点序列 + 当前各运行容器的点序列。
// 仅承载进程内环形缓冲的拷贝，进程重启后为空切片/空 map 而非 null（内存态是预期行为）；
// 不可得字段沿用各 DTO 的哨兵口径，不在这里补零或伪造。
type MetricsHistory struct {
	NodeStats      []*NodeStats                 `json:"node_stats"`
	ContainerStats map[string][]*ContainerStats `json:"container_stats"`
}

// ToContainerDTO 将 SDK 返回值转为前端视图。
func ToContainerDTO(c types.Container) ContainerDTO {
	dto := ContainerDTO{
		ID:        c.ID,
		Name:      firstNonEmpty(c.Names, c.ID),
		Image:     c.Image,
		ImageID:   c.ImageID,
		State:     c.State,
		Status:    c.Status,
		Running:   c.State == "running",
		Labels:    c.Labels,
		CreatedAt: time.Unix(c.Created, 0),
		Ports:     make([]PortMapping, 0, len(c.Ports)),
	}
	for _, p := range c.Ports {
		dto.Ports = append(dto.Ports, PortMapping{
			Type:      p.Type,
			Host:      p.IP,
			HostPort:  p.PublicPort,
			Container: p.PrivatePort,
		})
	}
	return dto
}

// ToImageDTO 将 SDK 镜像摘要转为前端视图。
func ToImageDTO(img image.Summary) ImageDTO {
	dto := ImageDTO{
		ID:          img.ID,
		ShortID:     truncateID(img.ID),
		RepoTags:    safeSlice(img.RepoTags),
		RepoDigests: safeSlice(img.RepoDigests),
		Size:        img.Size,
		CreatedAt:   time.Unix(img.Created, 0),
		Containers:  img.Containers,
	}
	if len(dto.RepoTags) == 0 {
		dto.Dangling = true
		dto.RepoTags = []string{"<none>:<none>"}
	}
	return dto
}

// ToNetworkDTO 将 SDK 网络摘要转为前端视图。
func ToNetworkDTO(n network.Summary) NetworkDTO {
	return NetworkDTO{
		ID:         n.ID,
		Name:       n.Name,
		Driver:     n.Driver,
		Scope:      n.Scope,
		Internal:   n.Internal,
		BuiltIn:    isBuiltInNetwork(n.Name),
		Containers: len(n.Containers),
		CreatedAt:  n.Created,
	}
}

// ToNetworkDetailDTO 将 SDK 网络详情转为前端视图：
// 接入容器按容器 ID 排序输出，保证同一网络多次查看顺序稳定；子网只保留非空条目。
func ToNetworkDetailDTO(n network.Inspect) NetworkDetailDTO {
	dto := NetworkDetailDTO{
		NetworkDTO:         ToNetworkDTO(n),
		Subnets:            make([]string, 0, len(n.IPAM.Config)),
		AttachedContainers: make([]NetworkContainerDTO, 0, len(n.Containers)),
		Labels:             n.Labels,
		Options:            n.Options,
		EnableIPv6:         n.EnableIPv6,
		Attachable:         n.Attachable,
	}
	for _, cfg := range n.IPAM.Config {
		if cfg.Subnet != "" {
			dto.Subnets = append(dto.Subnets, cfg.Subnet)
		}
	}
	ids := make([]string, 0, len(n.Containers))
	for id := range n.Containers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		ep := n.Containers[id]
		dto.AttachedContainers = append(dto.AttachedContainers, NetworkContainerDTO{
			ID:          id,
			ShortID:     truncateID(id),
			Name:        ep.Name,
			IPv4Address: ep.IPv4Address,
			IPv6Address: ep.IPv6Address,
			MacAddress:  ep.MacAddress,
		})
	}
	return dto
}

// isBuiltInNetwork 判定是否为 Docker 预置网络；其余名称一律视为用户自定义网络。
func isBuiltInNetwork(name string) bool {
	return name == "bridge" || name == "host" || name == "none"
}

// ToVolumeDTO 将 SDK 数据卷转为前端视图：
// Size 为 -1（非 local 驱动或 daemon 未提供）时输出 nil，绝不伪造成 0；
// CreatedAt 是 SDK 的 RFC3339 字符串，解析失败保留零值，不阻断列表渲染。
func ToVolumeDTO(v volume.Volume) VolumeDTO {
	dto := VolumeDTO{
		Name:       v.Name,
		Driver:     v.Driver,
		Scope:      v.Scope,
		Mountpoint: v.Mountpoint,
		Labels:     v.Labels,
	}
	if v.UsageData != nil {
		dto.RefCount = v.UsageData.RefCount
		if v.UsageData.Size >= 0 {
			size := v.UsageData.Size
			dto.Size = &size
		}
	}
	if v.CreatedAt != "" {
		if t, err := time.Parse(time.RFC3339, v.CreatedAt); err == nil {
			dto.CreatedAt = t
		}
	}
	return dto
}

// ParseStats 解析一次 StatsResponse 采样并计算 CPU/内存百分比，算法与 docker CLI 一致。
func ParseStats(s container.StatsResponse) *ContainerStats {
	stats := &ContainerStats{
		MemUsage:  int64(s.MemoryStats.Usage) - int64(s.MemoryStats.Stats["cache"]),
		MemLimit:  int64(s.MemoryStats.Limit),
		SampledAt: s.Read,
	}
	if stats.MemUsage < 0 {
		stats.MemUsage = int64(s.MemoryStats.Usage)
	}
	if stats.MemLimit > 0 {
		stats.MemPercent = float64(stats.MemUsage) / float64(stats.MemLimit) * 100
	}

	cpuDelta := s.CPUStats.CPUUsage.TotalUsage - s.PreCPUStats.CPUUsage.TotalUsage
	sysDelta := s.CPUStats.SystemUsage - s.PreCPUStats.SystemUsage
	onlineCPUs := s.CPUStats.OnlineCPUs
	if onlineCPUs == 0 {
		onlineCPUs = uint32(len(s.CPUStats.CPUUsage.PercpuUsage))
	}
	if cpuDelta > 0 && sysDelta > 0 {
		stats.CPUPercent = float64(cpuDelta) / float64(sysDelta) * float64(onlineCPUs) * 100
	}

	for _, n := range s.Networks {
		stats.NetworkRx += int64(n.RxBytes)
		stats.NetworkTx += int64(n.TxBytes)
	}
	for _, io := range s.BlkioStats.IoServiceBytesRecursive {
		switch strings.ToLower(io.Op) {
		case "read":
			stats.BlockRead += int64(io.Value)
		case "write":
			stats.BlockWrite += int64(io.Value)
		}
	}
	return stats
}

// AttachContainerMeta 用 ContainerList 摘要把容器名称与短 ID 回填到采样结果，
// 使监控卡片展示可读名称而非裸 64 位 ID。纯函数无 IO，列表里缺失的容器保持原样，
// 采样结果中存在但列表已消失的容器也不动（由上层 prune 负责）。
func AttachContainerMeta(result map[string]*ContainerStats, list []container.Summary) {
	for _, c := range list {
		st, ok := result[c.ID]
		if !ok {
			continue
		}
		st.Name = firstNonEmpty(c.Names, c.ID)
		st.ShortID = shortContainerID(c.ID)
	}
}

// shortContainerID 取容器 ID 前 12 位，与 docker ps 及前端容器列表的短 ID 口径一致。
func shortContainerID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// PortString 生成人类可读的端口映射文本，供表格紧凑展示。
func PortString(ports []PortMapping) string {
	if len(ports) == 0 {
		return "-"
	}
	out := make([]string, 0, len(ports))
	for _, p := range ports {
		host := p.Host
		if host == "" {
			host = "0.0.0.0"
		}
		out = append(out, host+":"+strconv.Itoa(int(p.HostPort))+
			"->"+strconv.Itoa(int(p.Container))+"/"+p.Type)
	}
	return strings.Join(out, ", ")
}

func firstNonEmpty(items []string, def string) string {
	for _, it := range items {
		if it != "" {
			return strings.TrimPrefix(it, "/")
		}
	}
	return def
}

func safeSlice(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return in
}

func truncateID(id string) string {
	// sha256:xxxx 取前 19 位，与 docker images 的短 ID 风格一致。
	short := strings.TrimPrefix(id, "sha256:")
	if len(short) > 19 {
		return short[:19]
	}
	return short
}
