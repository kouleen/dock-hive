package service

import "github.com/kouleen/dock-hive/internal/model"

// NodeScope 是单个用户可见的节点范围。
// All=true 仅 admin 持有，表示绕过隔离可见全部节点；
// 否则以 ID 集合判定，空集合意味着看不到任何节点。
type NodeScope struct {
	All bool
	IDs map[uint]struct{}
}

// CanAccess 判断节点是否落在可见范围内；loadNode 统一调用，覆盖全部节点级路由。
func (sc *NodeScope) CanAccess(nodeID uint) bool {
	if sc == nil {
		return false
	}
	if sc.All {
		return true
	}
	_, ok := sc.IDs[nodeID]
	return ok
}

// ResolveNodeScope 计算三层并集：本人拥有（created_by）∪ 角色授权（role_nodes）∪
// 用户追加授权（user_nodes）。每次请求实时查询，授权变更下一次请求即生效。
func (s *Service) ResolveNodeScope(sess Session) (*NodeScope, error) {
	var user model.User
	if err := s.store.DB.Select("id", "role_id").First(&user, sess.UserID).Error; err != nil {
		return nil, err
	}
	var role model.Role
	if err := s.store.DB.Select("code").First(&role, user.RoleID).Error; err != nil {
		return nil, err
	}
	if role.Code == model.RoleAdmin {
		return &NodeScope{All: true}, nil
	}

	ids := make(map[uint]struct{})
	collect := func(nodeIDs []uint) {
		for _, id := range nodeIDs {
			ids[id] = struct{}{}
		}
	}

	var owned []uint
	if err := s.store.DB.Model(&model.Node{}).Where("created_by = ?", user.ID).Pluck("id", &owned).Error; err != nil {
		return nil, err
	}
	collect(owned)

	var roleNodes []uint
	if err := s.store.DB.Model(&model.RoleNode{}).Where("role_id = ?", user.RoleID).Pluck("node_id", &roleNodes).Error; err != nil {
		return nil, err
	}
	collect(roleNodes)

	var userNodes []uint
	if err := s.store.DB.Model(&model.UserNode{}).Where("user_id = ?", user.ID).Pluck("node_id", &userNodes).Error; err != nil {
		return nil, err
	}
	collect(userNodes)

	return &NodeScope{All: false, IDs: ids}, nil
}

// IsAdmin 判断会话用户是否为内置 admin（节点隔离绕过、全局审计可见等场景使用）。
func (s *Service) IsAdmin(sess Session) (bool, error) {
	code, err := s.roleCodeByUserID(sess.UserID)
	if err != nil {
		return false, err
	}
	return code == model.RoleAdmin, nil
}

// roleCodeByUserID 按用户 ID 查角色码（供 IsAdmin 复用）。
func (s *Service) roleCodeByUserID(userID uint) (string, error) {
	var user model.User
	if err := s.store.DB.Select("role_id").First(&user, userID).Error; err != nil {
		return "", err
	}
	return s.RoleCodeByID(user.RoleID)
}
