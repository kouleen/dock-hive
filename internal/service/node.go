package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/model"
)

// HostDetail 节点主机详情。Docker API 之外的磁盘分区/网卡信息仅 SSH 节点可采集。
type HostDetail struct {
	Node                 model.SafeNode `json:"node"`
	HostCommandSupported bool           `json:"host_command_supported"`
	Disk                 string         `json:"disk"`
	Network              string         `json:"network"`
}

// ListNodes 返回脱敏后的节点列表；非 admin 仅返回其 NodeScope 内的节点，
// 过滤发生在 SQL 层而非前端隐藏，空范围直接返回空切片。
func (s *Service) ListNodes(scope *NodeScope) ([]model.SafeNode, error) {
	query := s.store.DB.Order("id asc")
	if scope != nil && !scope.All {
		if len(scope.IDs) == 0 {
			return []model.SafeNode{}, nil
		}
		idList := make([]uint, 0, len(scope.IDs))
		for id := range scope.IDs {
			idList = append(idList, id)
		}
		query = query.Where("id IN ?", idList)
	}
	var nodes []model.Node
	if err := query.Find(&nodes).Error; err != nil {
		return nil, err
	}
	views := make([]model.SafeNode, 0, len(nodes))
	for _, n := range nodes {
		views = append(views, n.ToView())
	}
	return views, nil
}

// ListGroups 返回当前节点范围内去重后的分组名。
func (s *Service) ListGroups(scope *NodeScope) ([]string, error) {
	query := s.store.DB.Model(&model.Node{}).Where("group_name <> ''")
	if scope != nil && !scope.All {
		if len(scope.IDs) == 0 {
			return []string{}, nil
		}
		idList := make([]uint, 0, len(scope.IDs))
		for id := range scope.IDs {
			idList = append(idList, id)
		}
		query = query.Where("id IN ?", idList)
	}
	var groups []string
	err := query.Distinct().Pluck("group_name", &groups).Error
	return groups, err
}

// GetNode 按 ID 加载节点。
func (s *Service) GetNode(id uint) (*model.Node, error) {
	var n model.Node
	if err := s.store.DB.First(&n, id).Error; err != nil {
		return nil, err
	}
	return &n, nil
}

// CreateNode 校验并落库新节点，随后立即触发一次探测。
func (s *Service) CreateNode(ctx context.Context, n *model.Node) error {
	if err := validateNode(n); err != nil {
		return err
	}
	n.ID = 0
	n.Status = model.StatusUnknown
	n.LastHeartbeat = nil
	if err := s.store.DB.Create(n).Error; err != nil {
		return fmt.Errorf("保存节点失败（名称可能重复）: %w", err)
	}
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceNode, n.Name, "node.create", n.Mode, nil)
	return nil
}

// UpdateNode 更新节点配置；密钥类字段留空表示沿用原值。
func (s *Service) UpdateNode(ctx context.Context, id uint, patch *model.Node) error {
	var old model.Node
	if err := s.store.DB.First(&old, id).Error; err != nil {
		return err
	}
	if err := validateNode(patch); err != nil {
		return err
	}
	patch.ID = id
	// 前端不回传密钥，空值视为不修改，避免把已存凭证抹掉。
	if patch.SSHPassword == "" {
		patch.SSHPassword = old.SSHPassword
	}
	if patch.SSHKey == "" {
		patch.SSHKey = old.SSHKey
	}
	if patch.TLSCA == "" {
		patch.TLSCA = old.TLSCA
	}
	if patch.TLSCert == "" {
		patch.TLSCert = old.TLSCert
	}
	if patch.TLSKey == "" {
		patch.TLSKey = old.TLSKey
	}
	// 保留运行时探测字段，不允许表单覆盖。
	patch.Status = old.Status
	patch.LastHeartbeat = old.LastHeartbeat
	patch.LastError = old.LastError
	patch.DockerVersion = old.DockerVersion
	patch.HostOS = old.HostOS
	patch.KernelVersion = old.KernelVersion
	patch.Architecture = old.Architecture
	patch.Hostname = old.Hostname
	patch.CPUCount = old.CPUCount
	patch.MemTotal = old.MemTotal

	if err := s.store.DB.Save(patch).Error; err != nil {
		return err
	}
	s.manager.Invalidate(id)
	s.recordAudit(ctx, id, patch.Name, model.ResourceNode, patch.Name, "node.update", patch.Mode, nil)
	return nil
}

// DeleteNode 删除节点并关闭其缓存连接。
func (s *Service) DeleteNode(ctx context.Context, id uint) error {
	var n model.Node
	if err := s.store.DB.First(&n, id).Error; err != nil {
		return err
	}
	s.manager.Invalidate(id)
	if err := s.store.DB.Delete(&model.Node{}, id).Error; err != nil {
		return err
	}
	// 节点消失后清理授权残表，避免悬空授权在重建同 ID 节点时误放行。
	s.store.DB.Where("node_id = ?", id).Delete(&model.RoleNode{})
	s.store.DB.Where("node_id = ?", id).Delete(&model.UserNode{})
	s.recordAudit(ctx, id, n.Name, model.ResourceNode, n.Name, "node.delete", "", nil)
	return nil
}

// TestNode 对给定（可能尚未落库的）节点配置做一次性连通性测试。
func (s *Service) TestNode(ctx context.Context, n *model.Node) (*dockclient.ProbeResult, error) {
	if err := validateNode(n); err != nil {
		return nil, err
	}
	return s.manager.TestConnect(ctx, n)
}

// HostDetail 采集主机详情；SSH 节点额外执行 df/ip 获取分区与网卡。
func (s *Service) HostDetail(ctx context.Context, id uint) (*HostDetail, error) {
	n, err := s.GetNode(id)
	if err != nil {
		return nil, err
	}
	detail := &HostDetail{Node: n.ToView()}
	if n.Mode == model.NodeModeSSH {
		detail.HostCommandSupported = true
		if out, err := s.manager.RunCommand(ctx, n, "df -h"); err == nil {
			detail.Disk = out
		} else {
			detail.Disk = "采集磁盘分区失败: " + err.Error()
		}
		// 优先 ip 命令，缺失时回退 ifconfig。
		if out, err := s.manager.RunCommand(ctx, n, "ip -br addr 2>/dev/null || ifconfig 2>/dev/null"); err == nil {
			detail.Network = out
		} else {
			detail.Network = "采集网卡信息失败: " + err.Error()
		}
	}
	return detail, nil
}

// NodeStats 汇总节点级资源占用。采样逻辑统一收敛到 SampleNode，
// 与后台采样器共用同一份 Info + StatsBatch + DiskUsage 实现，避免行为分叉。
func (s *Service) NodeStats(ctx context.Context, id uint) (*dockclient.NodeStats, error) {
	n, err := s.GetNode(id)
	if err != nil {
		return nil, err
	}
	sample, err := s.SampleNode(ctx, n)
	if err != nil {
		return nil, err
	}
	return sample.NodeStats, nil
}

func validateNode(n *model.Node) error {
	if n.Name == "" {
		return errors.New("节点名称不能为空")
	}
	switch n.Mode {
	case model.NodeModeLocal:
		// 本机模式无需地址。
	case model.NodeModeTCP:
		if n.Address == "" {
			return errors.New("明文 Remote API 节点必须填写主机地址 host:port")
		}
	case model.NodeModeTLS:
		if n.Address == "" {
			return errors.New("TLS 节点必须填写主机地址 host:port")
		}
		if n.TLSCA == "" || n.TLSCert == "" || n.TLSKey == "" {
			return errors.New("TLS 节点必须上传 CA、客户端证书与私钥")
		}
	case model.NodeModeSSH:
		if n.Address == "" || n.SSHUser == "" {
			return errors.New("SSH 节点必须填写主机地址与用户名")
		}
		if n.SSHAuthType == model.SSHAuthPassword && n.SSHPassword == "" {
			return errors.New("密码认证模式必须填写密码")
		}
		if n.SSHAuthType != model.SSHAuthPassword && n.SSHKey == "" {
			return errors.New("密钥认证模式必须填写私钥")
		}
	default:
		return fmt.Errorf("未知接入方式: %q", n.Mode)
	}
	return nil
}
