package dockclient

import (
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/network"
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

// NetworkDTO 节点网络视图，供创建容器时选择接入网络。
type NetworkDTO struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Driver   string `json:"driver"`
	Scope    string `json:"scope"`
	Internal bool   `json:"internal"`
	// BuiltIn 标记 Docker 预置网络（bridge/host/none），其余为用户自定义网络。
	BuiltIn bool `json:"built_in"`
}

// NodeStats 节点级资源汇总。
type NodeStats struct {
	CPUPercent float64 `json:"cpu_percent"`
	MemUsage   int64   `json:"mem_usage"`
	MemTotal   int64   `json:"mem_total"`
	MemPercent float64 `json:"mem_percent"`
	// DockerDataUsage Docker 数据目录占用（镜像层+卷+构建缓存），Docker API 拿不到主机磁盘总量。
	DockerDataUsage int64     `json:"docker_data_usage"`
	ContainerCount  int       `json:"container_count"`
	RunningCount    int       `json:"running_count"`
	SampledAt       time.Time `json:"sampled_at"`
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
		ID:       n.ID,
		Name:     n.Name,
		Driver:   n.Driver,
		Scope:    n.Scope,
		Internal: n.Internal,
		BuiltIn:  isBuiltInNetwork(n.Name),
	}
}

// isBuiltInNetwork 判定是否为 Docker 预置网络；其余名称一律视为用户自定义网络。
func isBuiltInNetwork(name string) bool {
	return name == "bridge" || name == "host" || name == "none"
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
