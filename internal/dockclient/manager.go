package dockclient

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/docker/docker/client"
	"golang.org/x/crypto/ssh"

	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/model"
)

// Manager 按节点 ID 缓存已建立的 Docker 客户端，负责并发安全、失效重建，
// 以及在 SSH 节点上执行主机命令（磁盘/网卡等 Docker API 不提供的信息）。
type Manager struct {
	cfg *config.Config

	mu      sync.RWMutex
	clients map[uint]*built
}

// NewManager 创建客户端管理器。
func NewManager(cfg *config.Config) *Manager {
	return &Manager{
		cfg:     cfg,
		clients: make(map[uint]*built),
	}
}

// Get 返回节点对应的 Docker SDK 客户端；缓存未命中或被失效时实时构建。
func (m *Manager) Get(ctx context.Context, n *model.Node) (*client.Client, error) {
	m.mu.RLock()
	entry, ok := m.clients[n.ID]
	m.mu.RUnlock()
	if ok {
		return entry.cli, nil
	}

	b, err := m.buildAndStore(ctx, n)
	if err != nil {
		return nil, err
	}
	return b.cli, nil
}

// SSHClient 返回节点的 SSH 底层连接，非 SSH 节点返回错误。
func (m *Manager) SSHClient(ctx context.Context, n *model.Node) (*ssh.Client, error) {
	if n.Mode != model.NodeModeSSH {
		return nil, fmt.Errorf("仅 SSH 接入的节点支持主机命令，当前模式: %s", n.Mode)
	}
	m.mu.RLock()
	entry, ok := m.clients[n.ID]
	m.mu.RUnlock()
	if ok && entry.ssh != nil {
		return entry.ssh, nil
	}
	b, err := m.buildAndStore(ctx, n)
	if err != nil {
		return nil, err
	}
	if b.ssh == nil {
		return nil, fmt.Errorf("节点 %s 没有可用的 SSH 连接", n.Name)
	}
	return b.ssh, nil
}

// RunCommand 在 SSH 节点上执行命令并返回标准输出；用于采集 df/ip 等主机信息。
func (m *Manager) RunCommand(ctx context.Context, n *model.Node, cmd string) (string, error) {
	return m.RunCommandContext(ctx, n, cmd)
}

// RunCommandContext 执行主机命令并尊重 ctx：ctx 取消/超时后主动关闭 SSH session，
// 让阻塞中的 Run 立即返回，避免高频采样在慢节点上每轮泄漏一个 goroutine。
func (m *Manager) RunCommandContext(ctx context.Context, n *model.Node, cmd string) (string, error) {
	sshClient, err := m.SSHClient(ctx, n)
	if err != nil {
		return "", err
	}
	return RunCommandOn(ctx, sshClient, cmd)
}

// DialSSH 用节点配置建立一次性 SSH 连接且不写入客户端缓存，供节点预检、daemon 配置等
// 临时流程使用（这些流程可能针对尚未落库的表单配置）；调用方负责 Close。
func (m *Manager) DialSSH(ctx context.Context, n *model.Node) (*ssh.Client, error) {
	if n.Mode != model.NodeModeSSH {
		return nil, fmt.Errorf("仅 SSH 接入的节点支持主机命令，当前模式: %s", n.Mode)
	}
	b, err := build(ctx, n, m.cfg.NodeDialTimeout)
	if err != nil {
		return nil, err
	}
	// 该流程只需要 SSH 通道，Docker 客户端立即释放避免泄漏连接池。
	_ = b.cli.Close()
	return b.ssh, nil
}

// RunCommandOn 在给定 SSH 连接上执行一条命令并返回标准输出：
// 与 RunCommandContext 共用会话/cancel 看门狗逻辑，但不经过节点缓存。
func RunCommandOn(ctx context.Context, sshClient *ssh.Client, cmd string) (string, error) {
	session, err := sshClient.NewSession()
	if err != nil {
		return "", fmt.Errorf("创建 SSH 会话失败: %w", err)
	}
	defer session.Close()

	// session.Run 本身不接受 ctx，另起看门狗在 ctx 结束时关闭 session；
	// done 关闭后看门狗立即退出，正常路径不留驻留 goroutine。
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = session.Close()
		case <-done:
		}
	}()

	var stdout, stderr bytes.Buffer
	session.Stdout = &stdout
	session.Stderr = &stderr
	runErr := session.Run(cmd)
	if runErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return stdout.String(), fmt.Errorf("命令 %q 被上下文终止: %w", cmd, ctxErr)
		}
		return stdout.String(), fmt.Errorf("命令 %q 执行失败: %v %s", cmd, runErr, stderr.String())
	}
	return stdout.String(), nil
}

// cmdStream 包装一条流式 SSH 会话：Read 直接读远端 stdout，Close 关闭 session 并等待 Wait 收尾，
// 回收 SSH channel；waitErr 保留命令退出错误（如 tar 目录不存在），供调用方在流结束后判断。
type cmdStream struct {
	pipe    io.Reader
	session *ssh.Session
	done    chan struct{}
	once    sync.Once
	waitErr error
}

func (s *cmdStream) Read(p []byte) (int, error) { return s.pipe.Read(p) }

// Close 幂等关闭底层 session 并阻塞到 Wait goroutine 退出，返回命令本身的退出错误（可能为 nil）。
func (s *cmdStream) Close() error {
	s.once.Do(func() {
		_ = s.session.Close()
		<-s.done
	})
	return s.waitErr
}

// RunCommandStream 在 SSH 节点执行命令并把 stdout 作为流返回，适用于 tar 等大输出场景：
// 输出不经过面板内存全量缓冲，可直接管道喂给 Docker API（如 ImageBuild 的构建上下文）。
// 调用方必须 Close 返回的读端以释放 SSH channel；ctx 取消时看门狗主动关闭 session，
// 阻塞中的 Read 立即返回错误，不会泄漏 goroutine。
func (m *Manager) RunCommandStream(ctx context.Context, n *model.Node, cmd string) (io.ReadCloser, error) {
	sshClient, err := m.SSHClient(ctx, n)
	if err != nil {
		return nil, err
	}
	session, err := sshClient.NewSession()
	if err != nil {
		return nil, fmt.Errorf("创建 SSH 会话失败: %w", err)
	}

	stderr := &bytes.Buffer{}
	session.Stderr = stderr
	pipe, err := session.StdoutPipe()
	if err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("创建 stdout 管道失败: %w", err)
	}
	if err := session.Start(cmd); err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("启动命令 %q 失败: %w", cmd, err)
	}

	stream := &cmdStream{pipe: pipe, session: session, done: make(chan struct{})}
	go func() {
		stream.waitErr = session.Wait()
		if stream.waitErr != nil && stderr.Len() > 0 {
			stream.waitErr = fmt.Errorf("命令 %q 执行失败: %v %s", cmd, stream.waitErr, stderr.String())
		}
		close(stream.done)
	}()
	// ctx 看门狗：与 RunCommandContext 同构，正常关闭后经 done 自行退出。
	go func() {
		select {
		case <-ctx.Done():
			_ = session.Close()
		case <-stream.done:
		}
	}()
	return stream, nil
}

// Invalidate 丢弃缓存客户端并关闭底层连接，节点配置变更或连续心跳失败后调用。
func (m *Manager) Invalidate(nodeID uint) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if entry, ok := m.clients[nodeID]; ok {
		if entry.ssh != nil {
			_ = entry.ssh.Close()
		}
		_ = entry.cli.Close()
		delete(m.clients, nodeID)
	}
}

// TestConnect 用给定配置临时构建客户端并探测连通性，结果不写入缓存，
// 用于「新增节点」表单上的连通性测试；返回 Docker Info 摘要。
func (m *Manager) TestConnect(ctx context.Context, n *model.Node) (*ProbeResult, error) {
	buildCtx, cancel := context.WithTimeout(ctx, m.cfg.NodeDialTimeout)
	defer cancel()
	b, err := build(buildCtx, n, m.cfg.NodeDialTimeout)
	if err != nil {
		return nil, err
	}
	defer func() {
		if b.ssh != nil {
			_ = b.ssh.Close()
		}
		_ = b.cli.Close()
	}()
	pingCtx, pingCancel := context.WithTimeout(ctx, m.cfg.NodeDialTimeout)
	defer pingCancel()
	if _, err = b.cli.Ping(pingCtx); err != nil {
		return nil, fmt.Errorf("Docker ping 失败: %w", err)
	}
	info, err := b.cli.Info(ctx)
	if err != nil {
		return nil, fmt.Errorf("读取 Docker 信息失败: %w", err)
	}
	return &ProbeResult{
		APIVersion:    info.ServerVersion,
		Hostname:      info.Name,
		HostOS:        info.OperatingSystem,
		KernelVersion: info.KernelVersion,
		Architecture:  info.Architecture,
		CPUCount:      info.NCPU,
		MemTotal:      info.MemTotal,
	}, nil
}

// ProbeResult 连通性测试成功后回传的主机摘要。
type ProbeResult struct {
	APIVersion    string `json:"api_version"`
	Hostname      string `json:"hostname"`
	HostOS        string `json:"host_os"`
	KernelVersion string `json:"kernel_version"`
	Architecture  string `json:"architecture"`
	CPUCount      int    `json:"cpu_count"`
	MemTotal      int64  `json:"mem_total"`
}

// Ping 探测节点连通性，返回 Docker API 版本；失败时由调用方决定是否失效缓存。
func (m *Manager) Ping(ctx context.Context, n *model.Node) (string, error) {
	cli, err := m.Get(ctx, n)
	if err != nil {
		return "", err
	}
	pingCtx, cancel := context.WithTimeout(ctx, m.cfg.NodeDialTimeout)
	defer cancel()
	ping, err := cli.Ping(pingCtx)
	if err != nil {
		return "", err
	}
	return ping.APIVersion, nil
}

func (m *Manager) buildAndStore(ctx context.Context, n *model.Node) (*built, error) {
	buildCtx, cancel := context.WithTimeout(ctx, m.cfg.NodeDialTimeout)
	defer cancel()
	b, err := build(buildCtx, n, m.cfg.NodeDialTimeout)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	// 并发场景下可能已有其他协程完成构建，保留先到的实例。
	if old, ok := m.clients[n.ID]; ok {
		if old.ssh != nil {
			_ = old.ssh.Close()
		}
		_ = old.cli.Close()
	}
	m.clients[n.ID] = b
	m.mu.Unlock()
	return b, nil
}

// Close 释放全部缓存连接，用于进程优雅退出。
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, entry := range m.clients {
		if entry.ssh != nil {
			_ = entry.ssh.Close()
		}
		_ = entry.cli.Close()
	}
	m.clients = make(map[uint]*built)
}

// DialTimeout 暴露拨号超时给上层临时上下文使用。
func (m *Manager) DialTimeout() time.Duration { return m.cfg.NodeDialTimeout }
