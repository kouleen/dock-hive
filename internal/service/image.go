package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/model"
)

// PullMessage 镜像拉取过程中的一行进度。
type PullMessage struct {
	Status   string `json:"status"`
	ID       string `json:"id,omitempty"`
	Progress string `json:"progress,omitempty"`
	Error    string `json:"error,omitempty"`
}

// PruneResult 悬空镜像清理结果。
type PruneResult struct {
	Deleted        []image.DeleteResponse `json:"deleted"`
	SpaceReclaimed uint64                 `json:"space_reclaimed"`
}

// ListImages 返回节点镜像列表。
func (s *Service) ListImages(ctx context.Context, n *model.Node) ([]dockclient.ImageDTO, error) {
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	list, err := cli.ImageList(ctx, image.ListOptions{All: true})
	if err != nil {
		return nil, err
	}
	out := make([]dockclient.ImageDTO, 0, len(list))
	for _, img := range list {
		out = append(out, dockclient.ToImageDTO(img))
	}
	return out, nil
}

// InspectImage 返回单个镜像的完整详情（平台、配置、入口、环境、暴露端口、卷、标签、层信息等）。
// imageID 可传完整 sha256 ID 或镜像引用，与 docker image inspect 同源。
func (s *Service) InspectImage(ctx context.Context, n *model.Node, imageID string) (image.InspectResponse, error) {
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return image.InspectResponse{}, err
	}
	return cli.ImageInspect(ctx, imageID)
}

// PullImage 拉取镜像，逐行解析 Docker 返回的 JSON 流并回调进度；
// onProgress 为 nil 时静默消费。出现 error 行时返回错误。
func (s *Service) PullImage(ctx context.Context, n *model.Node, ref string, onProgress func(PullMessage)) error {
	if ref == "" {
		return errors.New("镜像名不能为空")
	}
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return err
	}
	rc, err := cli.ImagePull(ctx, ref, image.PullOptions{})
	if err != nil {
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, ref, "image.pull", "", err)
		return err
	}
	defer rc.Close()

	var pullErr error
	scanner := bufio.NewScanner(rc)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var msg PullMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		if msg.Error != "" {
			pullErr = errors.New(msg.Error)
		}
		if onProgress != nil {
			onProgress(msg)
		}
	}
	if scanErr := scanner.Err(); scanErr != nil && pullErr == nil {
		pullErr = scanErr
	}
	if pullErr == nil {
		pullErr = ctx.Err()
	}
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, ref, "image.pull", "", pullErr)
	return pullErr
}

// RemoveImage 删除镜像；force=true 时强制删除（含运行中容器引用）。
func (s *Service) RemoveImage(ctx context.Context, n *model.Node, imageID string, force bool) ([]image.DeleteResponse, error) {
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	resp, err := cli.ImageRemove(ctx, imageID, image.RemoveOptions{Force: force, PruneChildren: true})
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, imageID, "image.remove",
		fmt.Sprintf("force=%v", force), err)
	return resp, err
}

// PruneDanglingImages 清理无 tag 的悬空镜像（<none>）。
func (s *Service) PruneDanglingImages(ctx context.Context, n *model.Node) (*PruneResult, error) {
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	args := filters.NewArgs(filters.Arg("dangling", "true"))
	report, err := cli.ImagesPrune(ctx, args)
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, "<dangling>", "image.prune",
		fmt.Sprintf("deleted=%d space=%d", len(report.ImagesDeleted), report.SpaceReclaimed), err)
	if err != nil {
		return nil, err
	}
	// 没有悬空镜像时 Docker 返回 nil 切片，JSON 会序列化为 null，前端取 .length 会报错；统一为空数组。
	deleted := report.ImagesDeleted
	if deleted == nil {
		deleted = []image.DeleteResponse{}
	}
	return &PruneResult{
		Deleted:        deleted,
		SpaceReclaimed: report.SpaceReclaimed,
	}, nil
}
