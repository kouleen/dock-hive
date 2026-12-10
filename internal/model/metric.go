package model

import "time"

// MetricPoint 节点级原始指标点：每次成功采样落一行宽表记录，
// 区别于 (node_id, metric, value) 窄表——一行即可重建完整 NodeStats，
// 行数与采样次数一致，避免单帧拆成十数行造成的写入与查询放大。
//
// 温数据保留期由 DOCKHIVE_METRICS_RETENTION 控制（默认 24h），
// 超时记录由 metricstore 后台定时删除；进程内环形缓冲（近 60min）仍是 SSE 与首屏的热路径。
type MetricPoint struct {
	ID uint `gorm:"primarykey" json:"id"`

	// NodeID/SampledAt 联合索引服务节点维度的时间范围查询；
	// SampledAt 另建单列索引，服务不带节点条件的全局过期淘汰。
	NodeID    uint      `gorm:"not null;index:idx_metric_point_node_time,priority:1" json:"node_id"`
	SampledAt time.Time `gorm:"not null;index:idx_metric_point_node_time,priority:2;index:idx_metric_point_time" json:"sampled_at"`

	// Docker 容器聚合口径字段：非 SSH 节点或主机通道不可得时前端使用这一组。
	CPUPercent      float64 `json:"cpu_percent"`
	MemUsage        int64   `json:"mem_usage"`
	MemTotal        int64   `json:"mem_total"`
	MemPercent      float64 `json:"mem_percent"`
	DockerDataUsage int64   `json:"docker_data_usage"`

	// 宿主机真实口径（/proc、df），仅 SSH 节点可得；HasHost=false 时下列字段无意义，
	// 重建 DTO 时 Host 必须为 nil 而非零值结构体，杜绝把「不可得」伪装成「占用为 0」。
	HasHost         bool    `json:"has_host"`
	HostCPUPercent  float64 `json:"host_cpu_percent"`
	HostMemUsage    int64   `json:"host_mem_usage"`
	HostMemTotal    int64   `json:"host_mem_total"`
	HostMemPercent  float64 `json:"host_mem_percent"`
	HostDiskTotal   int64   `json:"host_disk_total"`
	HostDiskUsage   int64   `json:"host_disk_usage"`
	HostDiskPercent float64 `json:"host_disk_percent"`

	ContainerCount int `json:"container_count"`
	RunningCount   int `json:"running_count"`

	CreatedAt time.Time `json:"created_at"`
}

// TableName 显式指定表名。
func (MetricPoint) TableName() string { return "metric_points" }
