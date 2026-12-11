package api

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/audit"
	"arris/internal/iam"
)

// 接口组「管理」：账号、角色、权限节点登记表、审计日志。账号的授权组件字段叫 component_ids；权限节点登记表在
// /api/auth/permission-nodes。
// 防提权规则、长度上限都在 iam 里，这一层只把请求原样传过去。
const groupAdmin = "管理"

func (s *Server) routesAdmin(api huma.API) {
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/auth/permission-nodes", Summary: "权限节点登记表", Tags: []string{groupAdmin},
	}, needAny("admin.users", "admin.roles")), s.permissionNodes)

	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/admin/users", Summary: "账号列表", Tags: []string{groupAdmin},
	}, need("admin.users")), s.listUsers)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/admin/users", Summary: "新建账号", Tags: []string{groupAdmin},
		Description: "返回临时密码（只出现这一次）。新账号带权限时要身份确认，没确认：403 reauth_required。" +
			"绑定的成员名下有负责的组件（组件负责人看得到审核意见原文）而操作人没有 works.operate、也没绑着同一位成员：" +
			"403 forbidden「不能授予你自己没有的权限：组件负责人（看审核意见，需要 works.operate）」。",
	}, need("admin.users")), s.createUser)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPatch, Path: "/api/admin/users/{user_id}", Summary: "修改账号", Tags: []string{groupAdmin},
		Description: "只改带了的字段。member_id 传 null 是解绑；role_ids、nodes、component_ids 传空数组是清空，不传是不改。" +
			"改到显示名以外的字段要身份确认，没确认：403 reauth_required。" +
			"绑定、换绑成员（对谁都一样）时组件负责人也算权限：新的成员名下有负责的组件，操作人没有 works.operate、也没绑着同一位：" +
			"403 forbidden，差的一项是「组件负责人（看审核意见，需要 works.operate）」。" +
			"对自己只能改 display_name、member_id：解绑总可以；绑定、换绑要不因此多看到数据（自己的每个按成员的 .own 节点都有对应的 " +
			".all，或者带 *；uploads.view.own 按账号，不算；再加上面组件负责人那一条），否则 403 forbidden「不能把自己绑定到这位成员" +
			"（会多看到这位成员的数据）：差的」，什么都没改；账号列表里自己那一行的 self_member 给出结论" +
			"（any 绑到哪位都能过，unbind_only 页面只给解绑）。同一请求里带了 role_ids、nodes、component_ids、is_active：400 self_change，" +
			"什么都没改。改自己的审计详情带 self: true。",
	}, need("admin.users")), s.updateUser)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/admin/users/{user_id}/reset-password", Summary: "重置密码", Tags: []string{groupAdmin},
		Description: "返回临时密码（只出现这一次）；该账号的全部会话、已识别设备失效，已经结算的失败清掉（同解除登录锁定）。要身份确认。",
	}, need("admin.users")), s.resetPassword)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/admin/users/{user_id}/reset-totp", Summary: "重置双因素身份认证", Tags: []string{groupAdmin},
		Description: "该账号的全部会话、已识别设备失效。要身份确认。",
	}, need("admin.users")), s.resetTOTP)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/admin/users/{user_id}/unlock", Summary: "解除登录锁定", Tags: []string{groupAdmin},
		Description: "清掉已经结算的失败：陌生设备按用户名的、已识别设备的、身份确认等重新验证的密码和第二因素的。" +
			"进行中的登录、成功登录的限速、按来访地址的计数不动。不能对自己（400 self_change）。要身份确认。",
	}, need("admin.users")), s.unlockUser)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/admin/users/{user_id}/revoke-sessions", Summary: "强制退出", Tags: []string{groupAdmin},
		Description: "该账号的全部会话、已识别设备失效，访问令牌全部吊销（原因 forced_logout）。要身份确认。",
	}, need("admin.users")), s.revokeUserSessions)

	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodDelete, Path: "/api/admin/users/{user_id}", Summary: "删除账号", Tags: []string{groupAdmin},
		Description: "永久删除账号。先回答不用确认身份就能判定的：不存在 404、删自己 409 delete_self、删了就没有拥有全部权限的启用账号 " +
			"409 last_admin、权限比你多 403 forbidden；都没有才要身份确认（403 reauth_required，什么都没改）。他建的没结束的提交" +
			"（草稿、待审批、已退回）自动撤销、文件清掉（原因记「账号已删除」），已撤销、已批准的留着（提交人显示为已删除的账号，" +
			"creator_deleted）；会话、已识别设备、访问令牌、QQ 绑定跟着没了；绑定的成员不动；审计日志不删（操作人的名字还在）。" +
			"用户名之后可以给新账号用。审计 admin.user_deleted。只接网页的会话。",
	}, need("admin.users")), s.deleteUser)

	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/admin/roles", Summary: "角色列表", Tags: []string{groupAdmin},
	}, needAny("admin.roles", "admin.users")), s.listRoles)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/admin/roles", Summary: "新建角色", Tags: []string{groupAdmin},
	}, need("admin.roles")), s.createRole)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPatch, Path: "/api/admin/roles/{role_id}", Summary: "修改角色", Tags: []string{groupAdmin},
		Description: "只改带了的字段；nodes 传空数组是清空。改了 nodes 要身份确认。",
	}, need("admin.roles")), s.updateRole)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodDelete, Path: "/api/admin/roles/{role_id}", Summary: "删除角色", Tags: []string{groupAdmin},
		Description: "有人持有的角色要身份确认。",
	}, need("admin.roles")), s.deleteRole)

	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/admin/audit", Summary: "审计日志", Tags: []string{groupAdmin},
		Description: "新的在前。next_before_id 不为 null 时还有更早的记录，把它作为下一页的 before_id。" +
			"total 是符合筛选条件的总条数（不看 before_id）。各筛选条件同时满足。",
	}, need("admin.audit")), s.listAudit)
}

func (s *Server) permissionNodes(ctx context.Context, _ *struct{}) (*body[[]iam.NodeView], error) {
	nodes, err := iam.PermissionNodes(principalOf(ctx))
	if err != nil {
		return nil, err
	}
	return respond(nodes), nil
}

func (s *Server) listUsers(ctx context.Context, _ *struct{}) (*body[[]iam.UserView], error) {
	users, err := s.deps.IAM.ListUsers(ctx, principalOf(ctx))
	if err != nil {
		return nil, err
	}
	return respond(users), nil
}

type createUserInput struct {
	Body struct {
		Username     string   `json:"username"`
		DisplayName  string   `json:"display_name"`
		MemberID     *int64   `json:"member_id,omitempty" nullable:"true" doc:"绑定的成员；不传或 null 是不绑定"`
		RoleIDs      []int64  `json:"role_ids,omitempty" nullable:"true"`
		Nodes        []string `json:"nodes,omitempty" nullable:"true" doc:"单独加给账号的权限写法"`
		ComponentIDs []int64  `json:"component_ids,omitempty" nullable:"true" doc:"额外授权的组件；非空时操作人需要 income.view.all"`
	}
}

func (s *Server) createUser(ctx context.Context, in *createUserInput) (*body[*iam.CreatedUser], error) {
	created, err := s.deps.IAM.CreateUser(ctx, principalOf(ctx), iam.CreateUserInput{
		Username:     in.Body.Username,
		DisplayName:  in.Body.DisplayName,
		MemberID:     in.Body.MemberID,
		RoleIDs:      in.Body.RoleIDs,
		Nodes:        in.Body.Nodes,
		ComponentIDs: in.Body.ComponentIDs,
	})
	if err != nil {
		return nil, err
	}
	return respond(created), nil
}

type userIDInput struct {
	UserID int64 `path:"user_id"`
}

// updateUserInput：不传的字段不改。member_id 要区分"没传 / null（解绑）/ 值"，所以用 Nullable；
// 数组用指针区分"没传"（nil）和"空数组"（清空）；显示名、启用状态传 null 也当没传。
type updateUserInput struct {
	UserID int64 `path:"user_id"`
	Body   struct {
		DisplayName  *string         `json:"display_name,omitempty" nullable:"true"`
		MemberID     Nullable[int64] `json:"member_id,omitempty" doc:"传 null 是解绑，不传是不改；对自己的条件见接口说明"`
		RoleIDs      *[]int64        `json:"role_ids,omitempty" nullable:"true" doc:"传空数组是去掉全部角色，不传是不改"`
		Nodes        *[]string       `json:"nodes,omitempty" nullable:"true"`
		IsActive     *bool           `json:"is_active,omitempty" nullable:"true" doc:"停用时吊销该账号的全部会话"`
		ComponentIDs *[]int64        `json:"component_ids,omitempty" nullable:"true" doc:"改它（含清空）需要 income.view.all"`
	}
}

func (s *Server) updateUser(ctx context.Context, in *updateUserInput) (*body[*iam.UserView], error) {
	view, err := s.deps.IAM.UpdateUser(ctx, principalOf(ctx), in.UserID, iam.UpdateUserInput{
		DisplayName:  in.Body.DisplayName,
		MemberIDSet:  in.Body.MemberID.Set,
		MemberID:     in.Body.MemberID.Value,
		RoleIDs:      in.Body.RoleIDs,
		Nodes:        in.Body.Nodes,
		ComponentIDs: in.Body.ComponentIDs,
		IsActive:     in.Body.IsActive,
	})
	if err != nil {
		return nil, err
	}
	return respond(view), nil
}

func (s *Server) resetPassword(ctx context.Context, in *userIDInput) (*body[*iam.TempPassword], error) {
	temp, err := s.deps.IAM.ResetPassword(ctx, principalOf(ctx), in.UserID)
	if err != nil {
		return nil, err
	}
	return respond(temp), nil
}

func (s *Server) resetTOTP(ctx context.Context, in *userIDInput) (*body[okBody], error) {
	if err := s.deps.IAM.ResetTOTP(ctx, principalOf(ctx), in.UserID); err != nil {
		return nil, err
	}
	return okResponse(), nil
}

func (s *Server) unlockUser(ctx context.Context, in *userIDInput) (*body[okBody], error) {
	if err := s.deps.IAM.UnlockUser(ctx, principalOf(ctx), in.UserID); err != nil {
		return nil, err
	}
	return okResponse(), nil
}

func (s *Server) revokeUserSessions(ctx context.Context, in *userIDInput) (*body[okBody], error) {
	if err := s.deps.IAM.RevokeUserSessions(ctx, principalOf(ctx), in.UserID); err != nil {
		return nil, err
	}
	return okResponse(), nil
}

// deletedUserView 是删除账号的回答：删掉的是谁，连带没了的东西各几个。
type deletedUserView struct {
	ID                   int64  `json:"id"`
	Username             string `json:"username"`
	DisplayName          string `json:"display_name"`
	Sessions             int64  `json:"sessions" doc:"还有效的会话"`
	Devices              int64  `json:"devices" doc:"还有效的已识别设备"`
	Tokens               int64  `json:"tokens" doc:"还能用的访问令牌"`
	QQBindings           int64  `json:"qq_bindings" doc:"QQ 绑定"`
	SubmissionsCancelled int64  `json:"submissions_cancelled" doc:"自动撤销的提交（草稿、待审批、已退回）"`
}

func (s *Server) deleteUser(ctx context.Context, in *userIDInput) (*body[deletedUserView], error) {
	// 他建的没结束的提交在删账号的同一个事务里撤销；清掉的文件在事务提交之后才从磁盘上删。
	var cleanup func()
	d, err := s.deps.IAM.DeleteUser(ctx, principalOf(ctx), in.UserID, func(ctx context.Context, tx *sql.Tx, userID int64) (map[string]int64, error) {
		n, after, err := s.deps.Submissions.CloseForDeletedUserTx(ctx, tx, userID)
		cleanup = after
		return map[string]int64{"submissions_cancelled": n}, err
	})
	if err != nil {
		return nil, err
	}
	if cleanup != nil {
		cleanup()
	}
	return respond(deletedUserView{ID: d.ID, Username: d.Username, DisplayName: d.DisplayName, Sessions: d.Sessions,
		Devices: d.Devices, Tokens: d.Tokens, QQBindings: d.QQBindings, SubmissionsCancelled: d.Extra["submissions_cancelled"]}), nil
}

func (s *Server) listRoles(ctx context.Context, _ *struct{}) (*body[[]iam.RoleView], error) {
	roles, err := s.deps.IAM.ListRoles(ctx, principalOf(ctx))
	if err != nil {
		return nil, err
	}
	return respond(roles), nil
}

type createRoleInput struct {
	Body struct {
		Name        string   `json:"name" doc:"角色标识，小写字母开头"`
		DisplayName string   `json:"display_name"`
		Description string   `json:"description,omitempty"`
		Nodes       []string `json:"nodes,omitempty" nullable:"true" doc:"权限写法"`
	}
}

func (s *Server) createRole(ctx context.Context, in *createRoleInput) (*body[*iam.RoleView], error) {
	role, err := s.deps.IAM.CreateRole(ctx, principalOf(ctx), iam.CreateRoleInput{
		Name:        in.Body.Name,
		DisplayName: in.Body.DisplayName,
		Description: in.Body.Description,
		Nodes:       in.Body.Nodes,
	})
	if err != nil {
		return nil, err
	}
	return respond(role), nil
}

type roleIDInput struct {
	RoleID int64 `path:"role_id"`
}

type updateRoleInput struct {
	RoleID int64 `path:"role_id"`
	Body   struct {
		DisplayName *string   `json:"display_name,omitempty" nullable:"true"`
		Description *string   `json:"description,omitempty" nullable:"true"`
		Nodes       *[]string `json:"nodes,omitempty" nullable:"true" doc:"传空数组是清空，不传是不改"`
	}
}

func (s *Server) updateRole(ctx context.Context, in *updateRoleInput) (*body[*iam.RoleView], error) {
	role, err := s.deps.IAM.UpdateRole(ctx, principalOf(ctx), in.RoleID, iam.UpdateRoleInput{
		DisplayName: in.Body.DisplayName,
		Description: in.Body.Description,
		Nodes:       in.Body.Nodes,
	})
	if err != nil {
		return nil, err
	}
	return respond(role), nil
}

func (s *Server) deleteRole(ctx context.Context, in *roleIDInput) (*body[okBody], error) {
	if err := s.deps.IAM.DeleteRole(ctx, principalOf(ctx), in.RoleID); err != nil {
		return nil, err
	}
	return okResponse(), nil
}

type auditInput struct {
	Limit       int    `query:"limit" doc:"每页条数，1–200，默认 50"`
	BeforeID    int64  `query:"before_id" doc:"只看 id 比它小的（翻页游标）"`
	Action      string `query:"action" doc:"动作前缀，如 admin.role_"`
	ExactAction string `query:"exact_action" doc:"动作，精确匹配，如 auth.user_locked（锁定事件：auth.user_locked、auth.ip_blocked、auth.device_locked、auth.reauth_locked、auth.factor_locked、auth.user_throttled）"`
	Username    string `query:"username" doc:"操作人，精确匹配、不区分大小写"`
	Target      string `query:"target" doc:"操作对象（用户名、角色标识、来访地址……），精确匹配、不区分大小写"`
	From        int64  `query:"from" doc:"时间段的开始（Unix 秒，含）"`
	To          int64  `query:"to" doc:"时间段的结束（Unix 秒，不含）"`
}

func (s *Server) listAudit(ctx context.Context, in *auditInput) (*body[*audit.Page], error) {
	page, err := s.deps.IAM.ListAudit(ctx, principalOf(ctx), audit.Filter{
		Limit: in.Limit, BeforeID: in.BeforeID, Action: in.Action, ExactAction: in.ExactAction, Username: in.Username,
		Target: in.Target, From: in.From, To: in.To,
	})
	if err != nil {
		return nil, err
	}
	return respond(page), nil
}
