package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/model"
)

// statsConcurrency 限制单节点同时进行的容器采样数，避免慢节点上打开过多隧道请求。
// 取 6 的依据：主机 CPU 测量已在支路零的静默期完成（service.SampleNode），
// 提高 stats 并发不会重新引入采样自扰；16 个运行容器时 3 波即可采完，
// 把整批耗时压在 StatsTimeout 内，显著减少尾部容器撞总超时被跳过的概率。
const statsConcurrency = 6

// singleStatsTimeout 单个容器 stats 请求的独立上界：dockerd 非流式 stats 内含约 1s
// 的 CPU 采样间隔，经 SSH/frpc 隧道还要叠加网络往返。给单个容器独立时间盒，
// 防止某个慢容器长期占住并发槽、把同批其他容器拖到总超时之外；
// 实际取值夹到不超过整批 StatsTimeout，兼容用户把批超时调得更短的配置。
const singleStatsTimeout = 5 * time.Second

// ListContainers 返回节点上的容器视图，all=true 时包含已停止容器。
func (s *Service) ListContainers(ctx context.Context, n *model.Node, all bool) ([]dockclient.ContainerDTO, error) {
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	list, err := cli.ContainerList(ctx, container.ListOptions{All: all})
	if err != nil {
		return nil, err
	}
	out := make([]dockclient.ContainerDTO, 0, len(list))
	for _, c := range list {
		out = append(out, dockclient.ToContainerDTO(c))
	}
	return out, nil
}

// InspectContainer 返回容器详情（配置、挂载、网络、重启策略等）。
func (s *Service) InspectContainer(ctx context.Context, n *model.Node, cid string) (*container.InspectResponse, error) {
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	resp, err := cli.ContainerInspect(ctx, cid)
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

// StatsBatch 并发对运行中容器做一次资源采样，返回以容器 ID 为键的统计结果。
// 整批受 cfg.StatsTimeout 约束：SSH 慢节点上串行采样会把各容器往返时间累加，
// 既拖慢接口又让前端轮询请求堆积，这里改为限并发采样 + 总超时快速失败。
func (s *Service) StatsBatch(ctx context.Context, n *model.Node) (map[string]*dockclient.ContainerStats, error) {
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	list, err := cli.ContainerList(ctx, container.ListOptions{All: false})
	if err != nil {
		return nil, err
	}

	sampleCtx, cancel := context.WithTimeout(ctx, s.cfg.StatsTimeout)
	defer cancel()

	result := make(map[string]*dockclient.ContainerStats, len(list))
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, statsConcurrency)
	for _, c := range list {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-sampleCtx.Done():
				return
			}
			defer func() { <-sem }()
			// 单容器独立时间盒：单个慢容器超时只牺牲自己，不再占住并发槽拖垮同批尾部容器。
			oneTimeout := singleStatsTimeout
			if s.cfg.StatsTimeout < oneTimeout {
				oneTimeout = s.cfg.StatsTimeout
			}
			oneCtx, cancelOne := context.WithTimeout(sampleCtx, oneTimeout)
			stats, err := s.statsOne(oneCtx, n, id)
			cancelOne()
			if err != nil {
				return // 单个容器采样失败/超时不影响整批结果
			}
			mu.Lock()
			result[id] = stats
			mu.Unlock()
		}(c.ID)
	}
	wg.Wait()
	// ContainerList 已包含名称，零额外请求回填可读名与短 ID，供监控卡片直接展示。
	dockclient.AttachContainerMeta(result, list)
	return result, nil
}

// StatsOne 单个容器的一次采样。
func (s *Service) StatsOne(ctx context.Context, n *model.Node, cid string) (*dockclient.ContainerStats, error) {
	return s.statsOne(ctx, n, cid)
}

func (s *Service) statsOne(ctx context.Context, n *model.Node, cid string) (*dockclient.ContainerStats, error) {
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	resp, err := cli.ContainerStats(ctx, cid, false)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var sample container.StatsResponse
	if err := json.NewDecoder(resp.Body).Decode(&sample); err != nil {
		return nil, err
	}
	return dockclient.ParseStats(sample), nil
}

// ContainerLogs 打开容器日志流；follow=true 时保持长连接，由处理器逐帧转发。
func (s *Service) ContainerLogs(ctx context.Context, n *model.Node, cid string, opts container.LogsOptions) (io.ReadCloser, error) {
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	return cli.ContainerLogs(ctx, cid, opts)
}

// StartContainer 启动容器。
func (s *Service) StartContainer(ctx context.Context, n *model.Node, cid string) error {
	return s.lifecycle(ctx, n, cid, "container.start", func() error {
		cli, err := s.manager.Get(ctx, n)
		if err != nil {
			return err
		}
		return cli.ContainerStart(ctx, cid, container.StartOptions{})
	})
}

// StopContainer 停止容器。
func (s *Service) StopContainer(ctx context.Context, n *model.Node, cid string) error {
	return s.lifecycle(ctx, n, cid, "container.stop", func() error {
		cli, err := s.manager.Get(ctx, n)
		if err != nil {
			return err
		}
		timeout := 15
		return cli.ContainerStop(ctx, cid, container.StopOptions{Timeout: &timeout})
	})
}

// RestartContainer 重启容器。
func (s *Service) RestartContainer(ctx context.Context, n *model.Node, cid string) error {
	return s.lifecycle(ctx, n, cid, "container.restart", func() error {
		cli, err := s.manager.Get(ctx, n)
		if err != nil {
			return err
		}
		timeout := 15
		return cli.ContainerRestart(ctx, cid, container.StopOptions{Timeout: &timeout})
	})
}

// PauseContainer 暂停容器。
func (s *Service) PauseContainer(ctx context.Context, n *model.Node, cid string) error {
	return s.lifecycle(ctx, n, cid, "container.pause", func() error {
		cli, err := s.manager.Get(ctx, n)
		if err != nil {
			return err
		}
		return cli.ContainerPause(ctx, cid)
	})
}

// UnpauseContainer 恢复容器。
func (s *Service) UnpauseContainer(ctx context.Context, n *model.Node, cid string) error {
	return s.lifecycle(ctx, n, cid, "container.unpause", func() error {
		cli, err := s.manager.Get(ctx, n)
		if err != nil {
			return err
		}
		return cli.ContainerUnpause(ctx, cid)
	})
}

// RenameContainer 重命名容器。
func (s *Service) RenameContainer(ctx context.Context, n *model.Node, cid, newName string) error {
	if newName == "" {
		return fmt.Errorf("新名称不能为空")
	}
	return s.lifecycle(ctx, n, cid, "container.rename", func() error {
		cli, err := s.manager.Get(ctx, n)
		if err != nil {
			return err
		}
		return cli.ContainerRename(ctx, cid, newName)
	})
}

// RemoveContainer 删除容器，force=true 时先停止再删除。
func (s *Service) RemoveContainer(ctx context.Context, n *model.Node, cid string, force bool) error {
	return s.lifecycle(ctx, n, cid, "container.remove", func() error {
		cli, err := s.manager.Get(ctx, n)
		if err != nil {
			return err
		}
		return cli.ContainerRemove(ctx, cid, container.RemoveOptions{Force: force})
	})
}

// lifecycle 统一包装容器变更操作：执行 + 审计。
func (s *Service) lifecycle(ctx context.Context, n *model.Node, cid, action string, fn func() error) error {
	err := fn()
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceContainer, cid, action, cid, err)
	return err
}
