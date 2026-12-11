package iam

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"arris/internal/apperr"
	"arris/internal/auth"
	"arris/internal/db"
	"arris/internal/perm"
)

// 防提权规则（每次修改都检查）：
//   - 只能管理权限被自己覆盖的账号（perm.Covers，含 .own 只能指向同一个成员的规则）；
//     目标有授权组件而自己没有 income.view.all 也算"权限比你多"；
//   - 修改的结果（账号或角色的权限）也必须被自己覆盖，不能授予自己没有的权限；
//   - 不能改自己的角色、写法、绑定成员、授权组件、启用状态，也不能重置自己的密码、两步验证或会话、解除自己的登录锁定
//     （改显示名除外）；
//   - 授权组件需要 income.view.all（授权组件能看到任意组件的流水，只有本来就能看全部的人才能给）；
//   - 修改前有"拥有全部权限的启用账号"、修改后一个都没有，就拒绝。

// RoleRef 是账号所属的一个角色。
type RoleRef struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
}

// UserView 是账号管理里的一个账号（字段名是对前端的约定，见 web/src/types/admin.ts）。
type UserView struct {
	ID                 int64   `json:"id"`
	Username           string  `json:"username"`
	DisplayName        string  `json:"display_name"`
	MemberID           *int64  `json:"member_id"`
	MemberName         *string `json:"member_name"`
	IsActive           bool    `json:"is_active"`
	MustChangePassword bool    `json:"must_change_password"`
	TOTPEnabled        bool    `json:"totp_enabled"`
	TOTPRequired       bool    `json:"totp_required"`
	Locked             bool    `json:"locked"`       // 陌生设备登录这个账号失败次数达到上限、正在锁定中
	LockedUntil        *int64  `json:"locked_until"` // 锁到什么时候（Unix 秒）；没锁为 null
	// FailedLogins24h 是最近 24 小时里陌生设备登录这个账号失败的次数：一直在涨说明有人在撞这个账号。
	// 被锁期间的尝试直接拒绝、不记，所以撞的人要一直锁着它，这个数大约每 15 分钟涨 5。
	FailedLogins24h int `json:"failed_logins_24h"`
	// ReauthLockedUntil：重新验证（改密码、双因素身份认证相关的操作、身份确认）被锁到什么时候；没锁为 null。
	ReauthLockedUntil *int64 `json:"reauth_locked_until"`
	// ThrottledUntil：成功的登录太频繁、暂停登录到什么时候；没有为 null。解除锁定不清它（只能等窗口过去）。
	ThrottledUntil *int64 `json:"throttled_until"`
	// DeviceLockedUntil：这个账号的已识别设备里失败次数到了上限、被锁着的，最晚锁到什么时候；没有为 null。只锁了已识别设备时
	// locked 是 false、这一项不是 null；解除锁定清这一路。
	DeviceLockedUntil *int64    `json:"device_locked_until"`
	KnownDevices      int       `json:"known_devices"` // 还有效的"已识别设备"个数（带着它们登录不受按用户名锁定的影响）
	LastLoginAt       *int64    `json:"last_login_at"`
	LastLoginIP       *string   `json:"last_login_ip"`
	CreatedAt         int64     `json:"created_at"`
	Roles             []RoleRef `json:"roles"`
	Nodes             []string  `json:"nodes"`         // 单独加给账号的写法
	ComponentIDs      []int64   `json:"component_ids"` // 额外授权的组件
	Permissions       []string  `json:"permissions"`   // 生效权限
	ActiveSessions    int       `json:"active_sessions"`
	// CanDelete、DeleteBlocker：看的人（有 admin.users）能不能永久删除这个账号；不能时原因是 self（自己）、last_admin（删了就
	// 没有拥有全部权限的启用账号）、not_manageable（权限比看的人多），能删时为 null。删除另要身份确认，不在这里算。
	CanDelete     bool    `json:"can_delete"`
	DeleteBlocker *string `json:"delete_blocker" enum:"self,last_admin,not_manageable"`
	// SelfMember：只在看的人自己这一行有（别人的行为 null）：看的人能怎么改自己绑定的成员。any 是能绑定、换绑到任何成员
	// （自己的每个按成员的 .own 节点都有对应的 .all，或者带 *，或者没有这种节点；并且有 works.operate，或者现在绑定的那位以外
	// 没有成员负责着组件：绑到谁都不会多看到东西）；unbind_only 是页面只给解绑（绑到某些成员会多看到东西，PATCH 回 403）。
	// 和 UpdateUser 用的是同一套判断（perm.Uncovered、ownerGap），见 selfMemberFlag。
	SelfMember *string `json:"self_member" enum:"any,unbind_only"`
}

func (s *Service) userView(ctx context.Context, q db.Querier, id int64) (*UserView, error) {
	u, err := loadUser(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, apperr.NotFound("账号")
	}
	v := &UserView{
		ID: u.ID, Username: u.Username, DisplayName: u.DisplayName, MemberID: u.MemberID,
		IsActive: u.IsActive, MustChangePassword: u.MustChangePassword, TOTPEnabled: u.totpEnabled(),
		LastLoginAt: u.LastLoginAt, LastLoginIP: u.LastLoginIP, CreatedAt: u.CreatedAt,
	}
	if u.MemberID != nil {
		var name string
		err := q.QueryRowContext(ctx, `SELECT name FROM members WHERE id = ?`, *u.MemberID).Scan(&name)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err == nil {
			v.MemberName = &name
		}
	}
	if v.Roles, err = userRoles(ctx, q, id); err != nil {
		return nil, err
	}
	if v.Nodes, err = queryStrings(ctx, q, `SELECT node FROM user_permissions WHERE user_id = ? ORDER BY node`, id); err != nil {
		return nil, err
	}
	if v.ComponentIDs, err = queryIDs(ctx, q,
		`SELECT component_id FROM user_components WHERE user_id = ? ORDER BY component_id`, id); err != nil {
		return nil, err
	}
	if v.ActiveSessions, err = s.Sessions.CountActive(ctx, q, id); err != nil {
		return nil, err
	}
	perms, err := loadPerms(ctx, q, id)
	if err != nil {
		return nil, err
	}
	v.Permissions, v.TOTPRequired = perms.Keys(), perm.Requires2FA(perms)
	st, err := s.Throttle.Status(ctx, q, id)
	if err != nil {
		return nil, err
	}
	v.Locked, v.LockedUntil, v.FailedLogins24h, v.ReauthLockedUntil = st.LockedUntil != nil, st.LockedUntil,
		st.FailuresLastDay, st.ReauthLockedUntil
	v.ThrottledUntil, v.DeviceLockedUntil = st.ThrottledUntil, st.DeviceLockedUntil
	if v.KnownDevices, err = s.Devices.Count(ctx, q, id); err != nil {
		return nil, err
	}
	return v, nil
}

func userRoles(ctx context.Context, q db.Querier, userID int64) ([]RoleRef, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT r.id, r.name, r.display_name FROM user_roles ur JOIN roles r ON r.id = ur.role_id
		  WHERE ur.user_id = ? ORDER BY r.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RoleRef{}
	for rows.Next() {
		var r RoleRef
		if err := rows.Scan(&r.ID, &r.Name, &r.DisplayName); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// denyUnlessCovers 是防提权的核心判断：actor 必须覆盖 target 的权限（含 .own 指向的成员）；
// target 有授权组件时，actor 还必须能看全部流水。不通过时文案里列出差在哪些节点上。
func denyUnlessCovers(actor *Principal, target perm.Set, targetMember *int64, hasGrants bool, message string) error {
	return denyCoverGaps(actor, target, targetMember, hasGrants, false, message)
}

// gapOwner 是"组件负责人"这一项差的写法（见 ownerGap）。
const gapOwner = "组件负责人（看审核意见，需要 works.operate）"

// denyUnlessCoversBinding 同 denyUnlessCovers（没有授权组件这一项），用在给账号绑定成员的时候——新建时带了成员、改了绑定的成员
// （对自己、对别人）：另把"组件负责人"算进去（见 ownerGap）。
func denyUnlessCoversBinding(ctx context.Context, q db.Querier, actor *Principal, target perm.Set, targetMember *int64,
	message string) error {
	owner, err := ownerGap(ctx, q, actor, target, targetMember)
	if err != nil {
		return err
	}
	return denyCoverGaps(actor, target, targetMember, false, owner, message)
}

// ownerGap：给账号绑定 targetMember 会让它多出操作人没有的"组件负责人"的权限时为真。组件的负责人（components.owner_member_id）
// 不走权限节点，只看账号绑的成员：能看审核意见原文（internal/api 的 getReview），总览里有自己负责的"审核驳回未处理"（另要
// items.view）。意见原文此外只有 works.operate 能看，所以 targetMember 名下有负责的组件，而操作人没有 works.operate（带 * 的有）、
// 也不是绑着同一位成员（那样他自己就是这些组件的负责人）时算差；目标账号有 works.operate 时不另算（差的已经是这个节点）。
func ownerGap(ctx context.Context, q db.Querier, actor *Principal, target perm.Set, targetMember *int64) (bool, error) {
	if targetMember == nil || actor.Has("works.operate") || target.Has("works.operate") ||
		(actor.MemberID != nil && *actor.MemberID == *targetMember) {
		return false, nil
	}
	return exists(ctx, q, `SELECT 1 FROM components WHERE owner_member_id = ? LIMIT 1`, *targetMember)
}

// denyCoverGaps 列出 actor 覆盖不了的地方（节点、授权组件、组件负责人），有就 403 forbidden「message：差的、差的」。
func denyCoverGaps(actor *Principal, target perm.Set, targetMember *int64, hasGrants, owner bool, message string) error {
	var missing []string
	for _, u := range perm.Uncovered(actor.Perms, actor.MemberID, target, targetMember) {
		if u.OtherMember {
			missing = append(missing, u.Node+"（指向的不是你绑定的成员）")
		} else {
			missing = append(missing, u.Node)
		}
	}
	if hasGrants && !actor.Has("income.view.all") {
		missing = append(missing, "授权组件（需要 income.view.all）")
	}
	if owner {
		missing = append(missing, gapOwner)
	}
	if len(missing) > 0 {
		return errForbidden(message + "：" + strings.Join(missing, "、"))
	}
	return nil
}

// checkAccountCovered 按账号现在的权限和授权组件判断 actor 是否覆盖它。
func checkAccountCovered(ctx context.Context, q db.Querier, actor *Principal, userID int64, member *int64, message string) error {
	perms, err := loadPerms(ctx, q, userID)
	if err != nil {
		return err
	}
	grants, err := hasComponentGrants(ctx, q, userID)
	if err != nil {
		return err
	}
	return denyUnlessCovers(actor, perms, member, grants, message)
}

// manageableUser 读出 actor 可以管理的账号，连同在事务里重读的操作人（liveActor：会话已被吊销、已过期或账号已被停用时
// 401，已经没有 admin.users 时 403）；账号不存在 404「账号不存在」；是自己且不允许（selfWhat 不为空）时
// 400 self_change，文案说出是哪个操作或字段；权限比操作人多 403「不能管理权限比你多的账号」。
// 必须在事务里调用；之后的检查都用返回的操作人（请求开始时加载的那个可能已经过时）。
func (s *Service) manageableUser(ctx context.Context, q db.Querier, actor *Principal, userID int64, allowSelf bool,
	selfWhat string) (*userRow, *Principal, error) {
	actor, err := s.liveActor(ctx, q, actor, "admin.users")
	if err != nil {
		return nil, nil, err
	}
	u, err := loadUser(ctx, q, userID)
	if err != nil {
		return nil, nil, err
	}
	if u == nil {
		return nil, nil, apperr.NotFound("账号")
	}
	if !allowSelf && u.ID == actor.UserID {
		return nil, nil, errSelfChange(selfWhat)
	}
	if err := checkAccountCovered(ctx, q, actor, u.ID, u.MemberID, msgCannotManage); err != nil {
		return nil, nil, err
	}
	return u, actor, nil
}

// missingIDs 返回 ids 里在表 table 里不存在的那些（按原来的顺序）。table 只由本包传入常量。
func missingIDs(ctx context.Context, q db.Querier, table string, ids []int64) ([]int64, error) {
	var out []int64
	for _, id := range ids {
		ok, err := exists(ctx, q, `SELECT 1 FROM `+table+` WHERE id = ?`, id)
		if err != nil {
			return nil, err
		}
		if !ok {
			out = append(out, id)
		}
	}
	return out, nil
}

func checkRoleIDs(ctx context.Context, q db.Querier, raw []int64) ([]int64, error) {
	ids := uniqueIDs(raw)
	missing, err := missingIDs(ctx, q, "roles", ids)
	if err != nil {
		return nil, err
	}
	if len(missing) > 0 {
		return nil, errBadRole(missing)
	}
	return ids, nil
}

func checkComponentIDs(ctx context.Context, q db.Querier, raw []int64) ([]int64, error) {
	ids := uniqueIDs(raw)
	missing, err := missingIDs(ctx, q, "components", ids)
	if err != nil {
		return nil, err
	}
	if len(missing) > 0 {
		return nil, errBadComponent(missing)
	}
	return ids, nil
}

func checkMemberID(ctx context.Context, q db.Querier, id *int64) error {
	if id == nil {
		return nil
	}
	ok, err := exists(ctx, q, `SELECT 1 FROM members WHERE id = ?`, *id)
	if err != nil {
		return err
	}
	if !ok {
		return errBadMember(*id)
	}
	return nil
}

func denyComponentGrants(actor *Principal) error {
	if !actor.Has("income.view.all") {
		return errForbidden(msgComponentGrants)
	}
	return nil
}

func setRoles(ctx context.Context, q db.Querier, userID int64, roleIDs []int64) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM user_roles WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, id := range roleIDs {
		if _, err := q.ExecContext(ctx, `INSERT INTO user_roles (user_id, role_id) VALUES (?, ?)`, userID, id); err != nil {
			return err
		}
	}
	return nil
}

func setNodes(ctx context.Context, q db.Querier, userID int64, nodes []string) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM user_permissions WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, n := range nodes {
		if _, err := q.ExecContext(ctx, `INSERT INTO user_permissions (user_id, node) VALUES (?, ?)`, userID, n); err != nil {
			return err
		}
	}
	return nil
}

func setComponents(ctx context.Context, q db.Querier, userID int64, ids []int64) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM user_components WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := q.ExecContext(ctx, `INSERT INTO user_components (user_id, component_id) VALUES (?, ?)`, userID, id); err != nil {
			return err
		}
	}
	return nil
}

// insertUser 新建账号行并设置角色和写法，返回 id。用户名重复（不区分大小写）时返回 400 username_taken。
func insertUser(ctx context.Context, q db.Querier, username, displayName, hash string, member *int64,
	roleIDs []int64, nodes []string, mustChange bool, now int64) (int64, error) {
	taken, err := exists(ctx, q, `SELECT 1 FROM users WHERE username = ?`, username)
	if err != nil {
		return 0, err
	}
	if taken {
		return 0, errUsernameTaken()
	}
	res, err := q.ExecContext(ctx,
		`INSERT INTO users (username, display_name, password_hash, member_id, must_change_password,
		                    password_changed_at, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		username, displayName, hash, nullInt(member), mustChange, now, now, now)
	if isUniqueViolation(err) {
		return 0, errUsernameTaken()
	}
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := setRoles(ctx, q, id, roleIDs); err != nil {
		return 0, err
	}
	return id, setNodes(ctx, q, id, nodes)
}

// MemberAccount 是绑定到一位成员的平台账号（成员详情里给管理账号的人看）。
type MemberAccount struct {
	ID          int64
	Username    string
	DisplayName string
	IsActive    bool
}

// MemberAccounts 返回绑定到成员 memberID 的平台账号，按 id；没有时是空切片。要 admin.users（403 forbidden）。一次查询。
func (s *Service) MemberAccounts(ctx context.Context, actor *Principal, memberID int64) ([]MemberAccount, error) {
	if err := actor.Require("admin.users"); err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, username, display_name, is_active FROM users WHERE member_id = ? ORDER BY id`, memberID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MemberAccount{}
	for rows.Next() {
		var a MemberAccount
		if err := rows.Scan(&a.ID, &a.Username, &a.DisplayName, &a.IsActive); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListUsers 列出全部账号（按 id）。需要 admin.users。
func (s *Service) ListUsers(ctx context.Context, actor *Principal) ([]UserView, error) {
	if err := actor.Require("admin.users"); err != nil {
		return nil, err
	}
	ids, err := queryIDs(ctx, s.DB, `SELECT id FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	admins, err := countFullAdmins(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	out := make([]UserView, 0, len(ids))
	for _, id := range ids {
		v, err := s.userView(ctx, s.DB, id)
		if err != nil {
			return nil, err
		}
		if err := s.withDeleteFlags(ctx, s.DB, actor, v, admins); err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, nil
}

// CreateUserInput 是新建账号的请求。
type CreateUserInput struct {
	Username     string
	DisplayName  string
	MemberID     *int64 // nil = 不绑定成员
	RoleIDs      []int64
	Nodes        []string // 单独加给账号的写法
	ComponentIDs []int64  // 额外授权的组件；非空时操作人需要 income.view.all
}

// CreatedUser 是新建账号的结果。临时密码只出现这一次，首次登录后必须修改。
type CreatedUser struct {
	User         UserView `json:"user"`
	TempPassword string   `json:"temp_password"`
}

// CreateUser 新建账号，使用临时密码（首次登录必须修改）。需要 admin.users。审计 admin.user_created。
// 带了成员时组件负责人也算进覆盖判断（见 ownerGap）：成员名下有负责的组件、操作人没有 works.operate 又不是绑着同一位的，
// 403「不能授予你自己没有的权限：组件负责人（看审核意见，需要 works.operate）」。
//
// 错误：403 password_change_required / totp_setup_required / forbidden；400 invalid_input；
// 400 bad_username；400 bad_node；400 bad_role；400 bad_member；400 bad_component；
// 403 forbidden「授权组件需要「查看全部流水」权限」；400 username_taken；403 forbidden「不能授予你自己没有的权限」。
func (s *Service) CreateUser(ctx context.Context, actor *Principal, in CreateUserInput) (*CreatedUser, error) {
	if err := actor.Require("admin.users"); err != nil {
		return nil, err
	}
	displayName, err := cleanDisplayName(in.DisplayName)
	if err != nil {
		return nil, err
	}
	if err := checkNodeLimits(in.Nodes); err != nil {
		return nil, err
	}
	if err := checkIDCount(len(in.RoleIDs), maxRoleIDs, "角色"); err != nil {
		return nil, err
	}
	if err := checkIDCount(len(in.ComponentIDs), maxComponentIDs, "授权组件"); err != nil {
		return nil, err
	}
	username, err := checkUsername(in.Username)
	if err != nil {
		return nil, err
	}
	nodes, err := normalizeNodes(in.Nodes)
	if err != nil {
		return nil, err
	}
	var view *UserView
	create := func(hash string) error {
		return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
			var err error
			view, err = s.createUserTx(ctx, tx, actor, in, username, displayName, nodes, hash)
			return err
		})
	}
	// 请求开始时没确认过身份的，先用一个不提交的事务把检查走一遍：角色不存在、权限比你多这类错误先说，要身份确认的
	// 回答 reauth_required；都不是（新账号没有任何权限）才去算临时密码的哈希。
	pending, err := s.stepUpPending(actor)
	if err != nil {
		return nil, err
	}
	if pending {
		if err := create(""); !errors.Is(err, errDryRun) {
			return nil, err
		}
	}
	// 临时密码的哈希在事务外算好（占操作人自己的哈希闸门）。
	temp := auth.TempPassword()
	hash, err := s.hashNewFor(ctx, actor, temp)
	if err != nil {
		return nil, err
	}
	if err := create(hash); err != nil {
		return nil, err
	}
	return &CreatedUser{User: *view, TempPassword: temp}, nil
}

// errDryRun 是"试走一遍"走到了头：检查都过了，事务回滚。
var errDryRun = errors.New("iam: 试走一遍，不提交")

// createUserTx 是 CreateUser 的事务部分。hash 为空是试走一遍：检查照做，走到头返回 errDryRun（调用方据此回滚）。
// 新账号带权限（角色、单独写法、授权组件给出了任何权限）时要求操作人刚确认过身份：不只是带特权节点的——建一个空账号
// 再配角色本来就要确认，带着角色直接建不能绕过它。
func (s *Service) createUserTx(ctx context.Context, tx *sql.Tx, actor *Principal, in CreateUserInput,
	username, displayName string, nodes []string, hash string) (*UserView, error) {
	actor, err := s.liveActor(ctx, tx, actor, "admin.users")
	if err != nil {
		return nil, err
	}
	roleIDs, err := checkRoleIDs(ctx, tx, in.RoleIDs)
	if err != nil {
		return nil, err
	}
	if err := checkMemberID(ctx, tx, in.MemberID); err != nil {
		return nil, err
	}
	componentIDs, err := checkComponentIDs(ctx, tx, in.ComponentIDs)
	if err != nil {
		return nil, err
	}
	if len(componentIDs) > 0 {
		if err := denyComponentGrants(actor); err != nil {
			return nil, err
		}
	}
	stored := hash
	if stored == "" {
		stored = "-" // 试走一遍：随后回滚
	}
	id, err := insertUser(ctx, tx, username, displayName, stored, in.MemberID, roleIDs, nodes, true, s.Now().Unix())
	if err != nil {
		return nil, err
	}
	if err := setComponents(ctx, tx, id, componentIDs); err != nil {
		return nil, err
	}
	// 用写进去的结果算权限再判断；不通过就整个回滚。带了成员就是在给账号绑定成员：组件负责人也算（ownerGap）。
	perms, err := loadPerms(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if err := denyUnlessCoversBinding(ctx, tx, actor, perms, in.MemberID, msgCannotGrant); err != nil {
		return nil, err
	}
	if len(perms.Keys()) > 0 || len(componentIDs) > 0 {
		if err := s.requireStepUp(ctx, tx, actor); err != nil {
			return nil, err
		}
	}
	if hash == "" {
		return nil, errDryRun
	}
	var detail fields
	detail.add("role_ids", roleIDs)
	detail.add("nodes", nodes)
	detail.add("member_id", in.MemberID)
	detail.add("component_ids", componentIDs)
	if err := s.recordBy(ctx, tx, actor, "admin.user_created", username, detail); err != nil {
		return nil, err
	}
	v, err := s.userView(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	return v, s.withDeleteFlags(ctx, tx, actor, v, -1)
}

// UpdateUserInput 是修改账号的请求，只改带了的字段。
type UpdateUserInput struct {
	DisplayName *string // nil = 不改
	// MemberIDSet 为 true 表示请求里带了 member_id：MemberID 为 nil 即解绑，否则改绑。
	// 为 false 时不改绑定（HTTP 层要区分"没传"和"传了 null"）。
	MemberIDSet  bool
	MemberID     *int64
	RoleIDs      *[]int64  // nil = 不改；指向空切片 = 去掉全部角色
	Nodes        *[]string // nil = 不改
	ComponentIDs *[]int64  // nil = 不改；改它（含清空）需要 income.view.all
	IsActive     *bool     // nil = 不改；停用时吊销该账号的全部会话和访问令牌，作废它的"已识别设备"标记
}

// selfBlocked 判断请求里有没有不能对自己改的字段："能看到什么、能做什么"里的角色、单独的权限节点、授权组件、启用状态。
// 绑定的成员（member_id）不在里面：对自己放开，条件是不因此多出权限（.own 节点通向的就是它，见 UpdateUser）。
func (in UpdateUserInput) selfBlocked() bool {
	return in.RoleIDs != nil || in.Nodes != nil || in.ComponentIDs != nil || in.IsActive != nil
}

// accessFields 说出请求里带了哪些不能对自己改的字段（self_change 的文案用）。
func (in UpdateUserInput) accessFields() string {
	var names []string
	if in.RoleIDs != nil {
		names = append(names, "角色（role_ids）")
	}
	if in.Nodes != nil {
		names = append(names, "单独的权限节点（nodes）")
	}
	if in.ComponentIDs != nil {
		names = append(names, "授权组件（component_ids）")
	}
	if in.IsActive != nil {
		names = append(names, "启用状态（is_active）")
	}
	return "修改" + strings.Join(names, "、")
}

func sameMember(a, b *int64) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// UpdateUser 修改账号。需要 admin.users。对自己只能改显示名和绑定的成员：
//   - 解绑（member_id 置空）总是可以（只会少看、不会多看）；
//   - 绑定、换绑要不因此多出权限：拿"自己此刻的权限 + 新的成员"当目标、自己当操作人判覆盖（perm.Uncovered），自己的每个
//     按成员的 .own 节点都有对应的 .all、或者带 * 才过；新的成员名下有负责的组件时还要有 works.operate（ownerGap）；
//     不过 403 forbidden「不能把自己绑定到这位成员（……）：差的」；
//   - 别的字段（角色、单独的权限节点、授权组件、启用状态）照旧不能对自己改：400 self_change，同一个请求里什么都不改。
//
// 给别人绑定、换绑成员时，最后的覆盖判断同样把组件负责人算进去（403「不能授予你自己没有的权限：……」）；解绑、不动成员的
// 修改不算这一项。
//
// 审计 admin.user_updated，详情是真的变了的字段（按 display_name、member_id、role_ids、nodes、component_ids、is_active 的顺序），
// 对自己做的另带 self: true。
//
// 错误：403 password_change_required / totp_setup_required / forbidden；400 invalid_input；404 not_found「账号不存在」；
// 400 self_change；403 forbidden「不能管理权限比你多的账号」；400 bad_member；403 forbidden「不能把自己绑定到这位成员……」；
// 400 bad_role；400 bad_node；403 forbidden「授权组件需要「查看全部流水」权限」；400 bad_component；
// 403 forbidden「不能授予你自己没有的权限」；400 last_admin；403 reauth_required。
func (s *Service) UpdateUser(ctx context.Context, actor *Principal, userID int64, in UpdateUserInput) (*UserView, error) {
	if err := actor.Require("admin.users"); err != nil {
		return nil, err
	}
	var displayName string
	if in.DisplayName != nil {
		var err error
		if displayName, err = cleanDisplayName(*in.DisplayName); err != nil {
			return nil, err
		}
	}
	if in.Nodes != nil {
		if err := checkNodeLimits(*in.Nodes); err != nil {
			return nil, err
		}
	}
	if in.RoleIDs != nil {
		if err := checkIDCount(len(*in.RoleIDs), maxRoleIDs, "角色"); err != nil {
			return nil, err
		}
	}
	if in.ComponentIDs != nil {
		if err := checkIDCount(len(*in.ComponentIDs), maxComponentIDs, "授权组件"); err != nil {
			return nil, err
		}
	}
	var view *UserView
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		target, actor, err := s.manageableUser(ctx, tx, actor, userID, !in.selfBlocked(), in.accessFields())
		if err != nil {
			return err
		}
		self := target.ID == actor.UserID
		before, err := countFullAdmins(ctx, tx)
		if err != nil {
			return err
		}
		// 只改真的变了的字段，审计里也只记它们；什么都没变就不写审计。
		var changes fields
		rebound := false // 给账号绑定了（另一位）成员：最后的覆盖判断把组件负责人也算进去
		if in.DisplayName != nil && displayName != target.DisplayName {
			if _, err := tx.ExecContext(ctx, `UPDATE users SET display_name = ? WHERE id = ?`, displayName, userID); err != nil {
				return err
			}
			changes.add("display_name", displayName)
		}
		if in.MemberIDSet {
			if err := checkMemberID(ctx, tx, in.MemberID); err != nil {
				return err
			}
			if !sameMember(in.MemberID, target.MemberID) {
				rebound = in.MemberID != nil
				if self && rebound {
					// 对自己绑定、换绑：自己此刻的权限指向新的成员之后，不能多出看得到的东西，成为组件负责人也算（见函数说明）。
					// 解绑不用查。
					perms, err := loadPerms(ctx, tx, userID)
					if err != nil {
						return err
					}
					if err := denyUnlessCoversBinding(ctx, tx, actor, perms, in.MemberID, msgCannotBindSelf); err != nil {
						return err
					}
				}
				if _, err := tx.ExecContext(ctx, `UPDATE users SET member_id = ? WHERE id = ?`, nullInt(in.MemberID), userID); err != nil {
					return err
				}
				changes.add("member_id", in.MemberID)
			}
		}
		if in.RoleIDs != nil {
			ids, err := checkRoleIDs(ctx, tx, *in.RoleIDs)
			if err != nil {
				return err
			}
			current, err := queryIDs(ctx, tx, `SELECT role_id FROM user_roles WHERE user_id = ? ORDER BY role_id`, userID)
			if err != nil {
				return err
			}
			if !slices.Equal(ids, current) {
				if err := setRoles(ctx, tx, userID, ids); err != nil {
					return err
				}
				changes.add("role_ids", ids)
			}
		}
		if in.Nodes != nil {
			nodes, err := normalizeNodes(*in.Nodes)
			if err != nil {
				return err
			}
			current, err := queryStrings(ctx, tx, `SELECT node FROM user_permissions WHERE user_id = ? ORDER BY node`, userID)
			if err != nil {
				return err
			}
			if !slices.Equal(nodes, current) {
				if err := setNodes(ctx, tx, userID, nodes); err != nil {
					return err
				}
				changes.add("nodes", nodes)
			}
		}
		if in.ComponentIDs != nil {
			if err := denyComponentGrants(actor); err != nil {
				return err
			}
			ids, err := checkComponentIDs(ctx, tx, *in.ComponentIDs)
			if err != nil {
				return err
			}
			current, err := queryIDs(ctx, tx,
				`SELECT component_id FROM user_components WHERE user_id = ? ORDER BY component_id`, userID)
			if err != nil {
				return err
			}
			if !slices.Equal(ids, current) {
				if err := setComponents(ctx, tx, userID, ids); err != nil {
					return err
				}
				changes.add("component_ids", ids)
			}
		}
		if in.IsActive != nil && *in.IsActive != target.IsActive {
			if _, err := tx.ExecContext(ctx, `UPDATE users SET is_active = ? WHERE id = ?`, *in.IsActive, userID); err != nil {
				return err
			}
			changes.add("is_active", *in.IsActive)
			if !*in.IsActive {
				// 停用：吊销全部会话，"已识别设备"标记也一并作废（重新启用后要像陌生设备一样登录）。
				if _, err := s.Sessions.RevokeAll(ctx, tx, userID); err != nil {
					return err
				}
				if _, err := s.Devices.RevokeAll(ctx, tx, userID); err != nil {
					return err
				}
				// 访问令牌也一并吊销：重新启用之后不会复活。
				if err := s.revokeAllTokens(ctx, tx, actor, userID, target.Username, RevokeUserDisabled); err != nil {
					return err
				}
			}
		}

		updated, err := loadUser(ctx, tx, userID)
		if err != nil {
			return err
		}
		perms, err := loadPerms(ctx, tx, userID)
		if err != nil {
			return err
		}
		if rebound {
			err = denyUnlessCoversBinding(ctx, tx, actor, perms, updated.MemberID, msgCannotGrant)
		} else {
			err = denyUnlessCovers(actor, perms, updated.MemberID, false, msgCannotGrant)
		}
		if err != nil {
			return err
		}
		if err := ensureFullAdminRemains(ctx, tx, before); err != nil {
			return err
		}
		// 真的改到了"能看到什么、能做什么"（显示名以外的任何一项）才要身份确认；没确认就整个回滚。
		for _, c := range changes {
			if c.key != "display_name" {
				if err := s.requireStepUp(ctx, tx, actor); err != nil {
					return err
				}
				break
			}
		}
		if len(changes) > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE users SET updated_at = ? WHERE id = ?`, s.Now().Unix(), userID); err != nil {
				return err
			}
			if self {
				changes.add("self", true)
			}
			if err := s.recordBy(ctx, tx, actor, "admin.user_updated", target.Username, changes); err != nil {
				return err
			}
		}
		if view, err = s.userView(ctx, tx, userID); err != nil {
			return err
		}
		return s.withDeleteFlags(ctx, tx, actor, view, -1)
	})
	if err != nil {
		return nil, err
	}
	return view, nil
}

// TempPassword 是重置密码的结果，只显示这一次。
type TempPassword struct {
	TempPassword string `json:"temp_password"`
}

// ResetPassword 给账号换一个临时密码（下次登录必须修改），吊销它的全部会话、访问令牌，作废它的全部"已识别设备"标记，
// 并清掉它已经结算了的失败（同 UnlockUser：陌生设备按用户名的、已识别设备的、重新验证的；进行中的、成功登录的限速、
// 按来访地址的计数不动）。需要 admin.users，不能对自己，要身份确认。审计 admin.password_reset。
//
// 错误：403（会话/权限）；404 not_found；400 self_change；403 forbidden「不能管理权限比你多的账号」；
// 403 reauth_required；503 busy（操作人自己同时在算的哈希太多）。
func (s *Service) ResetPassword(ctx context.Context, actor *Principal, userID int64) (*TempPassword, error) {
	if err := actor.Require("admin.users"); err != nil {
		return nil, err
	}
	pending, err := s.stepUpPending(actor)
	if err != nil {
		return nil, err
	}
	if pending {
		// 请求开始时没确认过身份：先看能不能管这个账号（那些错误先说），再回答 reauth_required；不白算临时密码的哈希。
		err := db.ReadTx(ctx, s.DB, func(tx *sql.Tx) error {
			if _, _, err := s.manageableUser(ctx, tx, actor, userID, false, "重置密码"); err != nil {
				return err
			}
			return s.requireStepUp(ctx, tx, actor)
		})
		if err != nil {
			return nil, err
		}
	}
	temp := auth.TempPassword()
	hash, err := s.hashNewFor(ctx, actor, temp)
	if err != nil {
		return nil, err
	}
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		target, _, err := s.manageableUser(ctx, tx, actor, userID, false, "重置密码")
		if err != nil {
			return err
		}
		if err := s.requireStepUp(ctx, tx, actor); err != nil {
			return err
		}
		if err := setPassword(ctx, tx, userID, hash, true, s.Now().Unix()); err != nil {
			return err
		}
		if _, err := s.Sessions.RevokeAll(ctx, tx, userID); err != nil {
			return err
		}
		if _, err := s.Devices.RevokeAll(ctx, tx, userID); err != nil {
			return err
		}
		if err := s.revokeAllTokens(ctx, tx, actor, userID, target.Username, RevokePasswordReset); err != nil {
			return err
		}
		if _, err := s.Throttle.ClearFailures(ctx, tx, target.ID); err != nil {
			return err
		}
		return s.recordBy(ctx, tx, actor, "admin.password_reset", target.Username, nil)
	})
	if err != nil {
		return nil, err
	}
	return &TempPassword{TempPassword: temp}, nil
}

// ResetTOTP 清除账号的双因素身份认证（丢了手机时用），吊销它的全部会话、访问令牌，作废它的全部"已识别设备"标记（拿着被偷的
// 浏览器的人不能再凭标记绕开按用户名的锁定，在第二因素清掉之后只凭密码登录）；持有特权节点的账号下次登录后必须
// 重新设置。需要 admin.users，不能对自己。审计 admin.totp_reset（作废了标记时详情 devices 是几个），不论账号本来有没有
// 双因素身份认证、会话和标记都写；吊销了令牌的另有一行 auth.tokens_revoked_all（在它之前）。错误同 ResetPassword。
func (s *Service) ResetTOTP(ctx context.Context, actor *Principal, userID int64) error {
	if err := actor.Require("admin.users"); err != nil {
		return err
	}
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		target, _, err := s.manageableUser(ctx, tx, actor, userID, false, "重置双因素身份认证")
		if err != nil {
			return err
		}
		if err := s.requireStepUp(ctx, tx, actor); err != nil {
			return err
		}
		if err := clearTOTP(ctx, tx, userID, s.Now().Unix()); err != nil {
			return err
		}
		if _, err := s.Sessions.RevokeAll(ctx, tx, userID); err != nil {
			return err
		}
		devices, err := s.Devices.RevokeAll(ctx, tx, userID)
		if err != nil {
			return err
		}
		if err := s.revokeAllTokens(ctx, tx, actor, userID, target.Username, RevokeTOTPReset); err != nil {
			return err
		}
		// 一律记（评审 r7 L3）：吊销了令牌却看不到是哪个动作引起的不行；顺序同重置密码（先 auth.tokens_revoked_all 再这一条）。
		var detail any
		if devices > 0 {
			detail = map[string]int64{"devices": devices}
		}
		return s.recordBy(ctx, tx, actor, "admin.totp_reset", target.Username, detail)
	})
}

// UnlockUser 解除账号的登录锁定：清掉它已经结算了的失败——陌生设备按用户名的、它的已识别设备的、重新验证的密码和
// 第二因素的（auth.Throttle.ClearFailures）。进行中的尝试照常结算，成功登录的限速、"等动态验证码"的上限、按来访地址的
// 计数都不动。需要 admin.users，不能对自己（不然一枚管理员会话就能一直清自己身份确认的失败、无限次地试），
// 要身份确认（同另外三个管理操作）。审计 admin.user_unlocked（详情是清掉了几条记录）；本来就没有失败记录时
// 什么都不变，不写。
// 错误：403（会话/权限）；404 not_found；400 self_change；403 forbidden「不能管理权限比你多的账号」；403 reauth_required。
func (s *Service) UnlockUser(ctx context.Context, actor *Principal, userID int64) error {
	if err := actor.Require("admin.users"); err != nil {
		return err
	}
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		target, _, err := s.manageableUser(ctx, tx, actor, userID, false, "解除登录锁定")
		if err != nil {
			return err
		}
		if err := s.requireStepUp(ctx, tx, actor); err != nil {
			return err
		}
		n, err := s.Throttle.ClearFailures(ctx, tx, target.ID)
		if err != nil || n == 0 {
			return err
		}
		return s.recordBy(ctx, tx, actor, "admin.user_unlocked", target.Username, map[string]int64{"cleared": n})
	})
}

// RevokeUserSessions 让账号在所有地方退出登录：吊销全部会话和访问令牌（吊销原因 forced_logout），它的"已识别设备"标记也
// 一并作废（被偷的浏览器不能再凭标记绕开按用户名的锁定）。这是出事时按的键（设备丢了、人走了、怀疑被盗），令牌留着就等于
// 没挡住（评审 r7 M2）。需要 admin.users，不能对自己（自己用 RevokeOtherSessions，它不动令牌）。
// 审计 admin.sessions_revoked（详情 count 是退掉了几个会话；作废了标记时多一项 devices，吊销了令牌时多一项 tokens，都是个数）；
// 账号本来就既没有会话、标记也没有令牌时什么都不变，不写。错误同 ResetPassword。
func (s *Service) RevokeUserSessions(ctx context.Context, actor *Principal, userID int64) error {
	if err := actor.Require("admin.users"); err != nil {
		return err
	}
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		target, _, err := s.manageableUser(ctx, tx, actor, userID, false, "强制退出")
		if err != nil {
			return err
		}
		if err := s.requireStepUp(ctx, tx, actor); err != nil {
			return err
		}
		n, err := s.Sessions.RevokeAll(ctx, tx, userID)
		if err != nil {
			return err
		}
		devices, err := s.Devices.RevokeAll(ctx, tx, userID)
		if err != nil {
			return err
		}
		tokens, err := s.revokeTokens(ctx, tx, actor, userID, RevokeForcedLogout)
		if err != nil || n == 0 && devices == 0 && tokens == 0 {
			return err
		}
		var detail fields
		detail.add("count", n)
		if devices > 0 {
			detail.add("devices", devices)
		}
		if tokens > 0 {
			detail.add("tokens", tokens)
		}
		return s.recordBy(ctx, tx, actor, "admin.sessions_revoked", target.Username, detail)
	})
}
