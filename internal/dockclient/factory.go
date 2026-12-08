// Package dockclient 封装对多台 Docker 主机的客户端构建与缓存。
//
// 支持三种接入方式：
//   - local: 本机 unix socket
//   - tcp:   Docker Remote API 明文 TCP（2375，无认证，仅限可信内网）
//   - tls:   Docker Remote API over TLS（2376）
//   - ssh:   SSH 隧道转发远端 unix socket，隧道之上复用同一套 Docker SDK，
//     因此流式日志、exec、stats、build 等能力与 TLS 方式完全对等。
package dockclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/docker/docker/client"
	"golang.org/x/crypto/ssh"

	"github.com/kouleen/dock-hive/internal/model"
)

const defaultSocketPath = "/var/run/docker.sock"

const (
	// sshIdleConnsPerHost 调大 SSH 隧道内到远端 unix socket 的 idle 连接池。
	// Docker SDK 默认 MaxIdleConnsPerHost 取 Go 零值（每主机仅保留 2 条 idle 连接），
	// 并发采样时超出的连接每次都要在 SSH 上重新 open channel，公网 RTT 下批量请求被明显拖慢。
	sshIdleConnsPerHost = 16
	sshMaxIdleConns     = 32
	sshIdleConnTimeout  = 90 * time.Second
)

// built 保存一次构建产物：Docker SDK 客户端与可选的 SSH 底层连接。
type built struct {
	cli *client.Client
	ssh *ssh.Client
}

// build 根据节点配置构建 Docker 客户端；SSH 模式同时返回底层 ssh.Client 供命令执行复用。
func build(ctx context.Context, n *model.Node, dialTimeout time.Duration) (*built, error) {
	switch n.Mode {
	case model.NodeModeLocal:
		return buildLocal(n)
	case model.NodeModeTCP:
		return buildTCP(n)
	case model.NodeModeTLS:
		return buildTLS(n)
	case model.NodeModeSSH:
		return buildSSH(ctx, n, dialTimeout)
	default:
		return nil, fmt.Errorf("未知节点接入方式: %q", n.Mode)
	}
}

// buildTCP 构建明文 Remote API 客户端（tcp://host:port，默认 2375）。
// 不携带任何凭证，调用方（表单/校验层）有责任确保只在可信网络内使用。
func buildTCP(n *model.Node) (*built, error) {
	if n.Address == "" {
		return nil, errors.New("明文 Remote API 节点缺少主机地址")
	}
	cli, err := client.NewClientWithOpts(
		client.WithHost("tcp://"+n.Address),
		client.WithAPIVersionNegotiation(),
	)
	if err != nil {
		return nil, fmt.Errorf("构建明文 TCP Docker 客户端失败: %w", err)
	}
	return &built{cli: cli}, nil
}

func buildLocal(n *model.Node) (*built, error) {
	socket := n.SocketPath
	if socket == "" {
		// 兼容容器内挂载路径，也允许通过 DOCKER_HOST 覆盖。
		if env := os.Getenv("DOCKER_HOST"); env != "" {
			cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
			if err != nil {
				return nil, err
			}
			return &built{cli: cli}, nil
		}
		socket = defaultSocketPath
	}
	cli, err := client.NewClientWithOpts(
		client.WithHost("unix://"+socket),
		client.WithAPIVersionNegotiation(),
	)
	if err != nil {
		return nil, fmt.Errorf("构建本机 Docker 客户端失败: %w", err)
	}
	return &built{cli: cli}, nil
}

func buildTLS(n *model.Node) (*built, error) {
	if n.Address == "" {
		return nil, errors.New("TLS 节点缺少主机地址")
	}
	if n.TLSCA == "" || n.TLSCert == "" || n.TLSKey == "" {
		return nil, errors.New("TLS 节点缺少 CA/客户端证书/私钥")
	}
	cert, err := tls.X509KeyPair([]byte(n.TLSCert), []byte(n.TLSKey))
	if err != nil {
		return nil, fmt.Errorf("解析客户端证书失败: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(n.TLSCA)) {
		return nil, errors.New("解析 CA 证书失败")
	}
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{
			RootCAs:            pool,
			Certificates:       []tls.Certificate{cert},
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: false,
		},
	}
	cli, err := client.NewClientWithOpts(
		client.WithHost("tcp://"+n.Address),
		client.WithAPIVersionNegotiation(),
		client.WithHTTPClient(&http.Client{Transport: transport}),
	)
	if err != nil {
		return nil, fmt.Errorf("构建 TLS Docker 客户端失败: %w", err)
	}
	return &built{cli: cli}, nil
}

func buildSSH(ctx context.Context, n *model.Node, dialTimeout time.Duration) (*built, error) {
	if n.Address == "" || n.SSHUser == "" {
		return nil, errors.New("SSH 节点缺少地址或用户名")
	}
	auth, err := sshAuth(n)
	if err != nil {
		return nil, err
	}
	sshCfg := &ssh.ClientConfig{
		User:            n.SSHUser,
		Auth:            []ssh.AuthMethod{auth},
		Timeout:         dialTimeout,
		HostKeyCallback: hostKeyCallback(n),
	}
	dialer := &net.Dialer{Timeout: dialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", n.Address)
	if err != nil {
		return nil, fmt.Errorf("SSH TCP 连接失败: %w", err)
	}
	sshConn, chans, reqs, err := ssh.NewClientConn(conn, n.Address, sshCfg)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("SSH 握手失败: %w", err)
	}
	sshClient := ssh.NewClient(sshConn, chans, reqs)

	socket := n.SocketPath
	if socket == "" {
		socket = defaultSocketPath
	}
	// 每个 Docker HTTP 请求都会经拨号器在 SSH 通道内新建一条到远端 unix socket 的连接，
	// 与官方 docker CLI 的 ssh:// 支持原理一致，断线后由 SDK 重新拨号即可恢复。
	// ssh.Client.Dial 不接受 context 也没有超时，这里用 goroutine+select 包装，
	// 使拨号同时受请求 ctx 取消和 dialTimeout 兜底约束，避免远端 socket 卡住时请求无限挂起。
	sshDial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
		defer cancel()
		type dialResult struct {
			conn net.Conn
			err  error
		}
		ch := make(chan dialResult, 1)
		go func() {
			c, e := sshClient.Dial("unix", socket)
			ch <- dialResult{conn: c, err: e}
		}()
		select {
		case <-dialCtx.Done():
			return nil, dialCtx.Err()
		case r := <-ch:
			return r.conn, r.err
		}
	}
	// 显式调大单 host 连接池并关闭压缩（与 SDK 的 unix transport 行为对齐），
	// 让隧道内连接复用，减少批量 stats 时反复 open SSH channel 的开销。
	transport := &http.Transport{
		DialContext:         sshDial,
		DisableCompression:  true,
		MaxIdleConns:        sshMaxIdleConns,
		MaxIdleConnsPerHost: sshIdleConnsPerHost,
		IdleConnTimeout:     sshIdleConnTimeout,
	}
	cli, err := client.NewClientWithOpts(
		client.WithHost("unix://"+socket),
		client.WithAPIVersionNegotiation(),
		client.WithHTTPClient(&http.Client{Transport: transport}),
		// WithHost 的 ConfigureTransport 会把 DialContext 重置为普通 unix 拨号，
		// 必须在其后用 WithDialContext 覆盖回 SSH 隧道拨号。
		client.WithDialContext(sshDial),
	)
	if err != nil {
		_ = sshClient.Close()
		return nil, fmt.Errorf("构建 SSH 隧道 Docker 客户端失败: %w", err)
	}
	return &built{cli: cli, ssh: sshClient}, nil
}

func sshAuth(n *model.Node) (ssh.AuthMethod, error) {
	switch n.SSHAuthType {
	case model.SSHAuthKey, "":
		if n.SSHKey == "" {
			return nil, errors.New("SSH 节点缺少私钥")
		}
		signer, err := ssh.ParsePrivateKey([]byte(n.SSHKey))
		if err != nil {
			return nil, fmt.Errorf("解析 SSH 私钥失败: %w", err)
		}
		return ssh.PublicKeys(signer), nil
	case model.SSHAuthPassword:
		if n.SSHPassword == "" {
			return nil, errors.New("SSH 节点缺少密码")
		}
		return ssh.Password(n.SSHPassword), nil
	default:
		return nil, fmt.Errorf("未知 SSH 认证方式: %q", n.SSHAuthType)
	}
}

func hostKeyCallback(n *model.Node) ssh.HostKeyCallback {
	if n.HostKeyInsecure {
		return ssh.InsecureIgnoreHostKey() //nolint:gosec // 自用内网节点的临时方案，模型注释已标注 TODO
	}
	// 未显式放开时默认拒绝，避免静默降级；后续支持录入指纹后替换为 FixedHostKey。
	return func(_ string, _ net.Addr, _ ssh.PublicKey) error {
		return errors.New("未配置主机密钥信任，请在节点设置中勾选跳过主机密钥校验或录入指纹")
	}
}
