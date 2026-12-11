package iam

import (
	"context"

	"arris/internal/db"
	"arris/internal/perm"
)

// Viewer 是按账号编号读出来的只读主体：账号此刻的状态和生效权限，没有会话、没有 CSRF 令牌。给不经过浏览器会话的只读查询
// 用（QQ 群里 @机器人 的查询：按绑定找到账号，每次都按它此刻的状态和权限回答）。不能拿它做任何写操作——本包写操作的入口
// 都要 *Principal 和一个还在的会话。
type Viewer struct {
	UserID             int64
	Username           string
	DisplayName        string
	MemberID           *int64 // 绑定的成员；nil = 没绑定（.own 节点看不到任何数据）
	Perms              perm.Set
	IsActive           bool
	MustChangePassword bool
	TOTPEnabled        bool
}

// Usable 判断账号此刻能不能用：启用中、改过初始密码、持有特权节点的已经设置了双因素身份认证——和"完整会话"的条件
// 一样（见 Principal.RequireFullSession），只是多了启用中（会话那边停用即删会话，这里没有会话可删）。
func (v *Viewer) Usable() bool {
	return v.IsActive && !v.MustChangePassword && !(perm.Requires2FA(v.Perms) && !v.TOTPEnabled)
}

// Has 判断是否持有节点。
func (v *Viewer) Has(node string) bool { return v.Perms.Has(node) }

// Scope 返回在某个节点族（如 "income.view"）上的数据范围：perm.ScopeAll、perm.ScopeOwn 或 perm.ScopeNone。
func (v *Viewer) Scope(base string) string { return v.Perms.Scope(base) }

// LoadViewer 按账号编号读出只读主体；账号不存在时返回 nil, nil。停用的、受限的照样返回，由调用方看 Usable。q 可以是调用方
// 的事务（要在同一个事务里确认"账号此刻仍可用"时）。
func LoadViewer(ctx context.Context, q db.Querier, userID int64) (*Viewer, error) {
	u, err := loadUser(ctx, q, userID)
	if err != nil || u == nil {
		return nil, err
	}
	perms, err := loadPerms(ctx, q, u.ID)
	if err != nil {
		return nil, err
	}
	return &Viewer{
		UserID: u.ID, Username: u.Username, DisplayName: u.DisplayName, MemberID: u.MemberID, Perms: perms,
		IsActive: u.IsActive, MustChangePassword: u.MustChangePassword, TOTPEnabled: u.totpEnabled(),
	}, nil
}
