package iam

import (
	"context"
	"database/sql"
	"net/http"
	"sort"

	"arris/internal/apperr"
	"arris/internal/db"
	"arris/internal/perm"
)

// 永久删除平台账号。
//
//   - 要 admin.users、能管理这个账号（权限不比自己多，同停用、重置密码）、身份确认（同停用账号、重置密码）。先回答不用确认身份
//     就能判定的：账号不存在 404、删自己 409 delete_self、删了就没有拥有全部权限的启用账号 409 last_admin、管不了 403 forbidden；
//     都没有才要身份确认（403 reauth_required，什么都没改）。没有系统保留的账号（命令行、系统任务不是账号）。
//   - 删的时候（同一个事务）：调用方给的收尾（UserDeleteHook：他建的没结束的提交自动撤销）先做，再删账号这一行，库里的外键带走
//     其余的——CASCADE 的跟着没了：会话、已识别设备、访问令牌、角色和单独的权限节点、授权组件、恢复码、登录记录、QQ 绑定和
//     绑定码、QQ 目标确认码、上传会话；SET NULL 的置空（读它们的地方都按"账号已删除"处理）：审计的 user_id（用户名留着）、
//     提交的提交人和审批人、文件的上传人、打款 / 结算期 / 分成比例 / 流水争议 / 拉取 / 设置的操作人、别人令牌的吊销人。其中
//     空也可能是"本来就没有人"的四处（分成比例的设置人、拉取的发起人、流水争议的裁决人、审计的操作人）在删那一行之前自己置空、
//     同时打上"账号已删除"的标记（markDeletedRefs），对外给出 created_by_deleted 这样的标志。
//     绑定的成员不动（成员是账目上的人，账号只是登录身份）。用户名之后可以给新账号用；编号不复用。
//   - 审计 admin.user_deleted（对象是用户名，详情 user_id、username、display_name、roles、member_id，以及连带没了的 sessions、
//     devices、tokens、qq_bindings 和收尾给的计数，如 submissions_cancelled），审计日志本身不删；他凭令牌做过的事，审计里存着
//     令牌的名字和前缀（token_id 跟着令牌行置空）。

// 账号不能删的原因（UserView.DeleteBlocker），取值是对外约定。
const (
	DeleteBlockerSelf          = "self"           // 是自己
	DeleteBlockerLastAdmin     = "last_admin"     // 删了就没有拥有全部权限的启用账号了
	DeleteBlockerNotManageable = "not_manageable" // 权限比看的人多（同停用、重置密码的那条规则）
)

// UserDeleteHook 在删账号的事务 tx 里、删账号那一行之前调用，收拾别的包里属于这个账号、又不能交给外键的东西（他建的没结束的
// 提交要按撤销的规矩收尾）。返回的计数写进审计详情和回答。ctx 是请求的，审计记在删账号的人名下。
type UserDeleteHook func(ctx context.Context, tx *sql.Tx, userID int64) (map[string]int64, error)

// DeletedUser 是删掉的账号和连带没了的东西（个数）。
type DeletedUser struct {
	ID          int64
	Username    string
	DisplayName string
	Sessions    int64            // 还有效的会话
	Devices     int64            // 还有效的已识别设备
	Tokens      int64            // 还能用的访问令牌
	QQBindings  int64            // QQ 绑定
	Extra       map[string]int64 // UserDeleteHook 给的计数
}

func errDeleteSelf() error {
	return apperr.New(http.StatusConflict, "delete_self", "不能删除自己的账号")
}

func errDeleteLastAdmin() error {
	return apperr.New(http.StatusConflict, "last_admin", "至少要保留一个拥有全部权限的启用账号")
}

// isFullAdmin 判断账号 userID 是不是"拥有全部权限的启用账号"（countFullAdmins 数的那种）。
func isFullAdmin(ctx context.Context, q db.Querier, userID int64) (bool, error) {
	active, err := exists(ctx, q, `SELECT 1 FROM users WHERE id = ? AND is_active = 1`, userID)
	if err != nil || !active {
		return false, err
	}
	perms, err := loadPerms(ctx, q, userID)
	return perms == perm.All(), err
}

// DeleteUser 永久删除账号 userID（规则见文件开头）。hook 可以为 nil。
//
// 错误：403（会话/权限）；404 not_found；409 delete_self；409 last_admin；403 forbidden「不能管理权限比你多的账号」；
// 403 reauth_required；凭访问令牌来的 403 token_not_allowed。
func (s *Service) DeleteUser(ctx context.Context, actor *Principal, userID int64, hook UserDeleteHook) (*DeletedUser, error) {
	if err := actor.Require("admin.users"); err != nil {
		return nil, err
	}
	if actor.TokenID != 0 {
		return nil, ErrTokenNotAllowed()
	}
	var out *DeletedUser
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		// 先后同账号列表里的 delete_blocker：自己、最后一个拥有全部权限的、管不了。
		if _, err := s.liveActor(ctx, tx, actor, "admin.users"); err != nil {
			return err
		}
		if userID == actor.UserID {
			return errDeleteSelf()
		}
		if u, err := loadUser(ctx, tx, userID); err != nil || u == nil {
			if err == nil {
				err = apperr.NotFound("账号")
			}
			return err
		}
		admins, err := countFullAdmins(ctx, tx)
		if err != nil {
			return err
		}
		full, err := isFullAdmin(ctx, tx, userID)
		if err != nil {
			return err
		}
		if full && admins <= 1 {
			return errDeleteLastAdmin()
		}
		target, fresh, err := s.manageableUser(ctx, tx, actor, userID, false, "")
		if err != nil {
			return err
		}
		if err := s.requireStepUp(ctx, tx, fresh); err != nil {
			return err
		}

		d := &DeletedUser{ID: target.ID, Username: target.Username, DisplayName: target.DisplayName, Extra: map[string]int64{}}
		roles, err := queryStrings(ctx, tx, `SELECT r.name FROM user_roles ur JOIN roles r ON r.id = ur.role_id
			WHERE ur.user_id = ? ORDER BY r.id`, userID)
		if err != nil {
			return err
		}
		sessions, err := s.Sessions.CountActive(ctx, tx, userID)
		if err != nil {
			return err
		}
		devices, err := s.Devices.Count(ctx, tx, userID)
		if err != nil {
			return err
		}
		d.Sessions, d.Devices = int64(sessions), int64(devices)
		now := s.Now().Unix()
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM access_tokens WHERE user_id = ? AND revoked_at IS NULL AND expires_at > ?`,
			userID, now).Scan(&d.Tokens); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM qq_bindings WHERE user_id = ?`, userID).Scan(&d.QQBindings); err != nil {
			return err
		}
		if hook != nil {
			extra, err := hook(ctx, tx, userID)
			if err != nil {
				return err
			}
			for k, v := range extra {
				d.Extra[k] = v
			}
		}
		if err := markDeletedRefs(ctx, tx, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, userID); err != nil {
			return err
		}
		if err := ensureDeletedAdminRemains(ctx, tx, admins); err != nil {
			return err
		}

		var detail fields
		// 编号也记下：用户名之后可以给新账号用，按用户名筛审计会把新旧两个人混在一起（评审 r9 L1）。
		detail.add("user_id", target.ID)
		detail.add("username", target.Username)
		detail.add("display_name", target.DisplayName)
		detail.add("roles", roles)
		detail.add("member_id", target.MemberID)
		detail.add("sessions", d.Sessions)
		detail.add("devices", d.Devices)
		detail.add("tokens", d.Tokens)
		detail.add("qq_bindings", d.QQBindings)
		keys := make([]string, 0, len(d.Extra))
		for k := range d.Extra {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			detail.add(k, d.Extra[k])
		}
		if err := s.recordBy(ctx, tx, actor, "admin.user_deleted", target.Username, detail); err != nil {
			return err
		}
		out = d
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// deletedRefs 是对外给出操作人、而操作人为空也可能是"本来就没有人"（系统做的、旧数据、没登录成功的人）的那几列，和各自的
// "账号已删除"标记（迁移 0027）。删账号时这几列自己置空、同时把标记写成 1，读的地方据此给出 *_deleted；别的 SET NULL 的列交给
// 外键（它们要么不对外，要么只可能是人做的，空就是账号已删除）。
var deletedRefs = []struct{ table, column, mark string }{
	{"share_sets", "created_by", "created_by_deleted"},
	{"sync_runs", "requested_by", "requested_by_deleted"},
	{"flow_disputes", "resolved_by", "resolved_by_deleted"},
	{"audit_log", "user_id", "user_deleted"},
}

// markDeletedRefs 在删账号的事务里、删那一行之前，把 deletedRefs 里指向他的置空并打上"账号已删除"的标记。
func markDeletedRefs(ctx context.Context, tx *sql.Tx, userID int64) error {
	for _, r := range deletedRefs {
		if _, err := tx.ExecContext(ctx, `UPDATE `+r.table+` SET `+r.column+` = NULL, `+r.mark+` = 1 WHERE `+r.column+` = ?`,
			userID); err != nil {
			return err
		}
	}
	return nil
}

// ensureDeletedAdminRemains 是删完之后的兜底：之前有拥有全部权限的启用账号、现在一个都没有了，就拒绝（整个回滚）。
func ensureDeletedAdminRemains(ctx context.Context, q db.Querier, before int) error {
	if err := ensureFullAdminRemains(ctx, q, before); err != nil {
		return errDeleteLastAdmin()
	}
	return nil
}

// deleteBlocker 是 actor 删账号 u 会被什么挡住（DeleteUser 的同一套判断，身份确认除外）：DeleteBlockerSelf、
// DeleteBlockerLastAdmin、DeleteBlockerNotManageable；能删时为空串。fullAdmins 是现在拥有全部权限的启用账号的个数。
func (s *Service) deleteBlocker(ctx context.Context, q db.Querier, actor *Principal, u *UserView, fullAdmins int) (string, error) {
	if u.ID == actor.UserID {
		return DeleteBlockerSelf, nil
	}
	full, err := isFullAdmin(ctx, q, u.ID)
	if err != nil {
		return "", err
	}
	if full && fullAdmins <= 1 {
		return DeleteBlockerLastAdmin, nil
	}
	if err := checkAccountCovered(ctx, q, actor, u.ID, u.MemberID, msgCannotManage); err != nil {
		if ae, ok := apperr.As(err); ok && ae.Status == http.StatusForbidden {
			return DeleteBlockerNotManageable, nil
		}
		return "", err
	}
	return "", nil
}

// withDeleteFlags 给账号管理里的一行填上 can_delete、delete_blocker，是看的人自己那一行时再填 self_member（看的人是 actor）。
// fullAdmins < 0 时现数。
func (s *Service) withDeleteFlags(ctx context.Context, q db.Querier, actor *Principal, v *UserView, fullAdmins int) error {
	v.SelfMember = nil
	if v.ID == actor.UserID {
		f, err := selfMemberFlag(ctx, q, actor)
		if err != nil {
			return err
		}
		v.SelfMember = &f
	}
	if fullAdmins < 0 {
		n, err := countFullAdmins(ctx, q)
		if err != nil {
			return err
		}
		fullAdmins = n
	}
	b, err := s.deleteBlocker(ctx, q, actor, v, fullAdmins)
	if err != nil {
		return err
	}
	v.CanDelete = b == ""
	v.DeleteBlocker = nil
	if b != "" {
		v.DeleteBlocker = &b
	}
	return nil
}

// 自己绑定的成员能怎么改（UserView.SelfMember）。
const (
	SelfMemberAny        = "any"
	SelfMemberUnbindOnly = "unbind_only"
)

// selfMemberFlag 判断 actor 能不能把自己绑定、换绑到任何一位成员（UpdateUser 对自己的那套判断，每一位都过才是 any）：
//   - 按成员的 .own：自己此刻的权限指向一位不是现在绑定的成员（编号 -1，不会和任何成员相同）时 perm.Uncovered 没有差的——
//     差不差只看每个 .own 节点有没有对应的 .all（或 *），和选哪位无关；
//   - 组件负责人（ownerGap）：没有 works.operate 时，现在绑定的那位以外只要还有成员负责着组件，绑到那位就会被拒。
//
// 都过是 any，否则 unbind_only：页面只给解绑。绑到别的某些成员 PATCH 其实也能过，标记只说一定能过的。
func selfMemberFlag(ctx context.Context, q db.Querier, actor *Principal) (string, error) {
	perms, err := loadPerms(ctx, q, actor.UserID)
	if err != nil {
		return "", err
	}
	other := int64(-1)
	if len(perm.Uncovered(actor.Perms, actor.MemberID, perms, &other)) > 0 {
		return SelfMemberUnbindOnly, nil
	}
	if !actor.Has("works.operate") && !perms.Has("works.operate") {
		query, args := `SELECT 1 FROM components WHERE owner_member_id IS NOT NULL LIMIT 1`, []any(nil)
		if actor.MemberID != nil {
			query = `SELECT 1 FROM components WHERE owner_member_id IS NOT NULL AND owner_member_id <> ? LIMIT 1`
			args = []any{*actor.MemberID}
		}
		owned, err := exists(ctx, q, query, args...)
		if err != nil {
			return "", err
		}
		if owned {
			return SelfMemberUnbindOnly, nil
		}
	}
	return SelfMemberAny, nil
}
