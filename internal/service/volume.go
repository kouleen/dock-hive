package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/docker/docker/api/types/volume"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/model"
)

// 数据卷管理的哨兵错误：handler 据此映射 HTTP 状态。
var (
	// ErrVolumeNameRequired 数据卷名称缺失（inspect/remove 必填）。
	ErrVolumeNameRequired = errors.New("数据卷名称不能为空")
	// ErrVolumeInUse 数据卷仍被容器引用且未指定 force，拒绝删除。
	ErrVolumeInUse = errors.New("数据卷仍被容器引用")
)

// CreateVolumeInput 创建数据卷入参；Name 留空时由 daemon 自动生成随机名，Driver 缺省 local。
type CreateVolumeInput struct {
	Name   string            `json:"name"`
	Driver string            `json:"driver"`
	Labels map[string]string `json:"labels"`
}

// ListVolumes 返回节点上的全部数据卷，按名称排序保证前端渲染顺序稳定。
func (s *Service) ListVolumes(ctx context.Context, n *model.Node) ([]dockclient.VolumeDTO, error) {
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	resp, err := cli.VolumeList(ctx, volume.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]dockclient.VolumeDTO, 0, len(resp.Volumes))
	for _, item := range resp.Volumes {
		if item == nil {
			continue // 防御 daemon 返回的空条目
		}
		out = append(out, dockclient.ToVolumeDTO(*item))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// InspectVolume 返回单个数据卷详情，只读操作不写审计。
func (s *Service) InspectVolume(ctx context.Context, n *model.Node, name string) (dockclient.VolumeDTO, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return dockclient.VolumeDTO{}, ErrVolumeNameRequired
	}
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return dockclient.VolumeDTO{}, err
	}
	v, err := cli.VolumeInspect(ctx, name)
	if err != nil {
		return dockclient.VolumeDTO{}, fmt.Errorf("查询数据卷 %s 失败: %w", name, err)
	}
	return dockclient.ToVolumeDTO(v), nil
}

// CreateVolume 创建数据卷；名称留空交由 daemon 生成，审计记录以 daemon 实际返回名为准。
func (s *Service) CreateVolume(ctx context.Context, n *model.Node, in CreateVolumeInput) (dockclient.VolumeDTO, error) {
	in = normalizeCreateVolumeInput(in)
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return dockclient.VolumeDTO{}, err
	}
	created, createErr := cli.VolumeCreate(ctx, volume.CreateOptions{
		Name:   in.Name,
		Driver: in.Driver,
		Labels: in.Labels,
	})
	if createErr != nil {
		// 名称留空时由 daemon 自动生成，失败审计用占位名避免 resource_name 为空。
		auditName := in.Name
		if auditName == "" {
			auditName = "(自动命名)"
		}
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceVolume, auditName, "volume.create",
			fmt.Sprintf("driver=%s", in.Driver), createErr)
		return dockclient.VolumeDTO{}, fmt.Errorf("创建数据卷失败: %w", createErr)
	}
	dto := dockclient.ToVolumeDTO(created)
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceVolume, dto.Name, "volume.create",
		fmt.Sprintf("driver=%s mountpoint=%s", dto.Driver, dto.Mountpoint), nil)
	return dto, nil
}

// RemoveVolume 删除数据卷：
// 先 inspect 拿引用计数，RefCount>0 且 force=false 时在服务层直接拒绝（纯函数校验）；
// RefCount=-1（daemon 不可得）不做前置拦截，交由 daemon 最终裁决。force=true 时跳过前置校验。
func (s *Service) RemoveVolume(ctx context.Context, n *model.Node, name string, force bool) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return ErrVolumeNameRequired
	}
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return err
	}
	detail, err := cli.VolumeInspect(ctx, name)
	if err != nil {
		wrapped := fmt.Errorf("查询数据卷 %s 失败: %w", name, err)
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceVolume, name, "volume.remove",
			fmt.Sprintf("force=%v", force), wrapped)
		return wrapped
	}
	dto := dockclient.ToVolumeDTO(detail)
	if rejectErr := validateVolumeRemoval(dto.RefCount, force); rejectErr != nil {
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceVolume, name, "volume.remove",
			fmt.Sprintf("force=%v ref_count=%d", force, dto.RefCount), rejectErr)
		return rejectErr
	}
	if removeErr := cli.VolumeRemove(ctx, name, force); removeErr != nil {
		wrapped := fmt.Errorf("删除数据卷 %s 失败: %w", name, removeErr)
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceVolume, name, "volume.remove",
			fmt.Sprintf("force=%v", force), wrapped)
		return wrapped
	}
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceVolume, name, "volume.remove",
		fmt.Sprintf("force=%v driver=%s", force, dto.Driver), nil)
	return nil
}

// normalizeCreateVolumeInput 归一化创建入参：驱动缺省 local，名称与驱动去空白。
// 名称允许留空（daemon 自动生成），因此这里不做非空校验。
func normalizeCreateVolumeInput(in CreateVolumeInput) CreateVolumeInput {
	in.Name = strings.TrimSpace(in.Name)
	in.Driver = strings.TrimSpace(in.Driver)
	if in.Driver == "" {
		in.Driver = "local"
	}
	return in
}

// validateVolumeRemoval 删除前置校验（纯函数，TR-10.1）：
// 仅当 daemon 明确给出引用计数且 >0、同时未要求强制删除时拒绝；
// refCount=-1 表示计数不可得，不在此拦截，交给 daemon 裁决。
func validateVolumeRemoval(refCount int64, force bool) error {
	if refCount > 0 && !force {
		return fmt.Errorf("%w: 数据卷仍被 %d 个容器引用，请先解除容器挂载，或勾选强制删除", ErrVolumeInUse, refCount)
	}
	return nil
}
