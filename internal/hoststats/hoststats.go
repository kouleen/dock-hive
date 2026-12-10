// Package hoststats 通过 SSH 主机命令通道采集宿主机真实资源指标。
//
// Docker API 只能提供容器维度的聚合值（容器 CPU/内存之和、Docker 数据目录占用），
// 拿不到宿主机整体 CPU、可用内存与根分区容量。SSH 接入的节点天然具备命令执行能力，
// 本包用一次会话读取 /proc/stat、/proc/meminfo 与 df，解析逻辑全部为纯函数，
// 不依赖真实主机即可单测。
package hoststats

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/kouleen/dock-hive/internal/model"
)

const (
	// cpuSampleWindow 两次读取 /proc/stat 的间隔：间隔越短采样越轻，
	// 过短则 jiffies 增量粗糙。300ms 在公网 SSH 上开销可接受。
	cpuSampleWindow = 300 * time.Millisecond
	// CmdTimeout 单节点主机指标命令的独立超时；远端卡死时由 RunCommandContext
	// 主动关闭 session，避免每轮采样泄漏 goroutine。导出供 service 层计算整轮采样预算，
	// 使主机采集与 StatsBatch 各自享有独立时间盒而非共享同一个 StatsTimeout 截止时间。
	CmdTimeout = 6 * time.Second

	markerProcStat = "===DOCKHIVE_PROCSTAT==="
	markerMemInfo  = "===DOCKHIVE_MEMINFO==="
	markerDF       = "===DOCKHIVE_DF==="
)

// Runner 抽象 SSH 命令执行能力，由 *dockclient.Manager 实现；
// 单测替换为假实现，无需真实 SSH 连接。
type Runner interface {
	RunCommandContext(ctx context.Context, n *model.Node, cmd string) (string, error)
}

// Stats 宿主机真实资源指标，字节数均以 byte 为单位。
type Stats struct {
	CPUPercent   float64
	MemTotal     int64
	MemAvailable int64
	DiskTotal    int64
	DiskUsage    int64
}

// Collect 在节点上执行一次主机指标采集脚本并解析输出。
func Collect(ctx context.Context, runner Runner, n *model.Node) (*Stats, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, CmdTimeout)
	defer cancel()
	out, err := runner.RunCommandContext(cmdCtx, n, buildScript())
	if err != nil {
		return nil, err
	}
	return parse(out)
}

// buildScript 生成采集脚本：两段 /proc/stat 之间留一个采样窗口，
// 内存与根分区信息各取一次，marker 行供 Go 侧分段解析。
// df 使用 POSIX 兼容的 -Pk（1K 块、单行格式），BusyBox 环境也能运行。
func buildScript() string {
	return fmt.Sprintf(
		`echo %s; head -n 1 /proc/stat; sleep %.1f; head -n 1 /proc/stat; `+
			`echo %s; grep -E '^(MemTotal|MemFree|MemAvailable|Buffers|Cached):' /proc/meminfo; `+
			`echo %s; df -Pk /`,
		markerProcStat, cpuSampleWindow.Seconds(), markerMemInfo, markerDF,
	)
}

// parse 把脚本输出解析为 Stats，任何关键区段缺失或数值非法都显式报错，
// 绝不返回半零值误导上层（上层据此回退 Docker 口径）。
func parse(out string) (*Stats, error) {
	sections := splitSections(out)

	cpuLines := collectCPULines(sections[markerProcStat])
	if len(cpuLines) < 2 {
		return nil, errors.New("主机指标输出缺少两段 /proc/stat 采样")
	}
	cpuLine1, cpuLine2 := cpuLines[0], cpuLines[1]
	cpu, err := cpuPercentFromProcStat(cpuLine1, cpuLine2)
	if err != nil {
		return nil, err
	}

	memTotal, memAvailable, err := parseMemInfo(sections[markerMemInfo])
	if err != nil {
		return nil, err
	}

	diskTotal, diskUsage, err := parseDF(sections[markerDF])
	if err != nil {
		return nil, err
	}

	return &Stats{
		CPUPercent:   cpu,
		MemTotal:     memTotal,
		MemAvailable: memAvailable,
		DiskTotal:    diskTotal,
		DiskUsage:    diskUsage,
	}, nil
}

// splitSections 按 marker 把输出切成「marker -> 后续行」的映射。
func splitSections(out string) map[string][]string {
	sections := make(map[string][]string)
	var current string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		switch strings.TrimSpace(line) {
		case markerProcStat, markerMemInfo, markerDF:
			current = strings.TrimSpace(line)
			continue
		}
		if current == "" {
			continue
		}
		sections[current] = append(sections[current], line)
	}
	return sections
}

// collectCPULines 收集区段内所有聚合核 "cpu " 行（排除 cpu0、cpu1 等单核行）。
func collectCPULines(lines []string) []string {
	var result []string
	for _, line := range lines {
		if strings.HasPrefix(line, "cpu ") {
			result = append(result, line)
		}
	}
	return result
}

// cpuPercentFromProcStat 按两段 /proc/stat 的 jiffies 增量计算整机 CPU 使用率。
// 空闲时间含 idle 与 iowait（与 top 口径一致）。
func cpuPercentFromProcStat(first, second string) (float64, error) {
	t1, idle1, err := procStatTotals(first)
	if err != nil {
		return 0, err
	}
	t2, idle2, err := procStatTotals(second)
	if err != nil {
		return 0, err
	}
	dTotal := t2 - t1
	dIdle := idle2 - idle1
	if dTotal <= 0 {
		return 0, errors.New("/proc/stat 采样窗口内无 jiffies 增量，无法计算 CPU")
	}
	pct := (1 - float64(dIdle)/float64(dTotal)) * 100
	switch {
	case pct < 0:
		pct = 0
	case pct > 100:
		pct = 100
	}
	return pct, nil
}

// procStatTotals 解析单行 /proc/stat，返回总 jiffies 与空闲 jiffies。
func procStatTotals(line string) (total, idle uint64, err error) {
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0, fmt.Errorf("非法 /proc/stat 行: %q", line)
	}
	var values []uint64
	for _, f := range fields[1:] {
		v, parseErr := strconv.ParseUint(f, 10, 64)
		if parseErr != nil {
			return 0, 0, fmt.Errorf("非法 /proc/stat 数值 %q: %w", f, parseErr)
		}
		values = append(values, v)
		total += v
	}
	// 字段顺序：user nice system idle iowait ...
	idle = values[3]
	if len(values) >= 5 {
		idle += values[4] // iowait
	}
	return total, idle, nil
}

// parseMemInfo 解析 /proc/meminfo 片段，返回字节单位的总量与可用量。
// 老旧内核没有 MemAvailable 时回退 MemFree+Buffers+Cached。
func parseMemInfo(lines []string) (total, available int64, err error) {
	values := make(map[string]int64)
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimSuffix(fields[0], ":")
		kb, parseErr := strconv.ParseInt(fields[1], 10, 64)
		if parseErr != nil {
			continue
		}
		values[name] = kb * 1024
	}
	total, ok := values["MemTotal"]
	if !ok || total <= 0 {
		return 0, 0, errors.New("/proc/meminfo 缺少有效的 MemTotal")
	}
	if avail, ok := values["MemAvailable"]; ok && avail >= 0 {
		return total, avail, nil
	}
	available = values["MemFree"] + values["Buffers"] + values["Cached"]
	if available <= 0 {
		return 0, 0, errors.New("/proc/meminfo 缺少 MemAvailable 且回退字段无效")
	}
	return total, available, nil
}

// parseDF 解析 `df -Pk /` 片段，返回根文件系统字节单位的总量与已用量。
func parseDF(lines []string) (total, used int64, err error) {
	for _, line := range lines {
		fields := strings.Fields(line)
		// 数据行：文件系统 1K块 已用 可用 容量 挂载点，至少 6 列；跳过表头。
		if len(fields) < 6 || fields[0] == "Filesystem" {
			continue
		}
		blocks, err1 := strconv.ParseInt(fields[1], 10, 64)
		usedBlocks, err2 := strconv.ParseInt(fields[2], 10, 64)
		if err1 != nil || err2 != nil || blocks <= 0 {
			continue
		}
		return blocks * 1024, usedBlocks * 1024, nil
	}
	return 0, 0, errors.New("df 输出中找不到根文件系统数据行")
}
