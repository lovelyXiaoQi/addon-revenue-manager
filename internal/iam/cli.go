package iam

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"arris/internal/apperr"
	"arris/internal/auth"
	"arris/internal/db"
)

// 命令行辅助：在服务器上维护账号。网页没有注册入口，第一个管理员只能这样建。
// 这些操作没有"操作人"，不做防提权检查（能登上服务器的人本来就能动数据库）；
// 审计的操作人和来源都记 "cli"，不记详情。

// CLINewUser 是命令行新建账号的请求。
type CLINewUser struct {
	Username    string
	DisplayName string   // 空 = 与用户名相同
	Roles       []string // 角色标识，如 admin、finance（不区分大小写）
	Member      string   // 要绑定的成员名称；空 = 不绑定
	// Password 为空时生成临时密码（首次登录必须修改）；否则必须通过强度检查，账号不要求改密码。
	Password string
}

// CLICreatedUser 是命令行新建账号的结果。
type CLICreatedUser struct {
	ID           int64
	Username     string
	DisplayName  string
	Roles        []string // 角色标识，按 id
	TempPassword string   // 只有生成临时密码时非空，只显示这一次
}

// cliPlan 是检查通过的新账号。
type cliPlan struct {
	username    string
	displayName string
	roleIDs     []int64
	roleNames   []string
	memberID    *int64
}

func (s *Service) resolveCLINewUser(ctx context.Context, q db.Querier, in CLINewUser) (*cliPlan, error) {
	username, err := checkUsername(in.Username)
	if err != nil {
		return nil, err
	}
	plan := &cliPlan{username: username}
	seen := map[int64]bool{}
	for _, name := range in.Roles {
		var id int64
		var canonical string
		err := q.QueryRowContext(ctx, `SELECT id, name FROM roles WHERE name = ?`, name).Scan(&id, &canonical)
		if errors.Is(err, sql.ErrNoRows) {
			names, err := queryStrings(ctx, q, `SELECT name FROM roles ORDER BY id`)
			if err != nil {
				return nil, err
			}
			return nil, apperr.BadRequest("bad_role", fmt.Sprintf("角色 %s 不存在，可选：%s", name, strings.Join(names, ", ")))
		}
		if err != nil {
			return nil, err
		}
		if !seen[id] {
			seen[id] = true
			plan.roleIDs = append(plan.roleIDs, id)
			plan.roleNames = append(plan.roleNames, canonical)
		}
	}
	if in.Member != "" {
		var id int64
		err := q.QueryRowContext(ctx, `SELECT id FROM members WHERE name = ?`, in.Member).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, apperr.BadRequest("bad_member", fmt.Sprintf("成员 %s 不存在", in.Member))
		}
		if err != nil {
			return nil, err
		}
		plan.memberID = &id
	}
	displayName := in.DisplayName
	if strings.TrimSpace(displayName) == "" {
		displayName = username
	}
	if plan.displayName, err = cleanDisplayName(displayName); err != nil {
		return nil, err
	}
	taken, err := exists(ctx, q, `SELECT 1 FROM users WHERE username = ?`, username)
	if err != nil {
		return nil, err
	}
	if taken {
		return nil, errUsernameTaken()
	}
	return plan, nil
}

// CLICheckNewUser 只做检查（用户名格式和重名、角色、成员、显示名），不建账号。
// 交互式输入密码之前先调用它，免得输完两遍密码才发现角色写错了。错误同 CLICreateUser。
func (s *Service) CLICheckNewUser(ctx context.Context, in CLINewUser) error {
	_, err := s.resolveCLINewUser(ctx, s.DB, in)
	return err
}

// CLICreateUser 新建账号。审计 cli.user_created。
//
// 错误：400 bad_username；400 bad_role「角色 X 不存在，可选：a, b」；400 bad_member「成员 X 不存在」；
// 400 invalid_input（显示名）；400 username_taken；400 weak_password（给定的密码不够强）。
func (s *Service) CLICreateUser(ctx context.Context, in CLINewUser) (*CLICreatedUser, error) {
	plan, err := s.resolveCLINewUser(ctx, s.DB, in)
	if err != nil {
		return nil, err
	}
	password, mustChange, temp := in.Password, false, ""
	if password == "" {
		temp = auth.TempPassword()
		password, mustChange = temp, true
	} else if err := s.Passwords.CheckPolicy(password, plan.username, plan.displayName); err != nil {
		return nil, err
	}
	hash, err := s.Passwords.Hash(ctx, password)
	if err != nil {
		return nil, err
	}
	var id int64
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		// 哈希期间库可能变了（角色被删、用户名被占），在事务里按最新数据再检查一遍。
		var err error
		if plan, err = s.resolveCLINewUser(ctx, tx, in); err != nil {
			return err
		}
		id, err = insertUser(ctx, tx, plan.username, plan.displayName, hash, plan.memberID, plan.roleIDs, nil, mustChange, s.Now().Unix())
		if err != nil {
			return err
		}
		return s.recordCLI(ctx, tx, "cli.user_created", plan.username)
	})
	if err != nil {
		return nil, err
	}
	roles := plan.roleNames
	if roles == nil {
		roles = []string{}
	}
	return &CLICreatedUser{ID: id, Username: plan.username, DisplayName: plan.displayName, Roles: roles, TempPassword: temp}, nil
}

// cliFindUser 按用户名（不区分大小写）找账号；没有时 404「账号 X 不存在」。
func cliFindUser(ctx context.Context, q db.Querier, username string) (*userRow, error) {
	username = strings.TrimSpace(username)
	u, err := loadUserByName(ctx, q, username)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, apperr.New(http.StatusNotFound, "not_found", fmt.Sprintf("账号 %s 不存在", username))
	}
	return u, nil
}

// CLIResetPassword 给账号换一个临时密码（首次登录必须修改），吊销它的全部会话、作废它的"已识别设备"标记，
// 并解除登录锁定（同 CLIUnlock，清掉这个账号的全部计数），返回临时密码。
// 审计 cli.password_reset。错误：404 not_found「账号 X 不存在」。
func (s *Service) CLIResetPassword(ctx context.Context, username string) (string, error) {
	u, err := cliFindUser(ctx, s.DB, username)
	if err != nil {
		return "", err
	}
	temp := auth.TempPassword()
	hash, err := s.hashNew(ctx, temp)
	if err != nil {
		return "", err
	}
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		if err := setPassword(ctx, tx, u.ID, hash, true, s.Now().Unix()); err != nil {
			return err
		}
		if _, err := s.Sessions.RevokeAll(ctx, tx, u.ID); err != nil {
			return err
		}
		if _, err := s.Devices.RevokeAll(ctx, tx, u.ID); err != nil {
			return err
		}
		if err := s.revokeAllTokens(ctx, tx, nil, u.ID, u.Username, RevokePasswordReset); err != nil {
			return err
		}
		if _, err := s.Throttle.Unlock(ctx, tx, s.userKey(u.Username), u.ID); err != nil {
			return err
		}
		return s.recordCLI(ctx, tx, "cli.password_reset", u.Username)
	})
	if err != nil {
		return "", err
	}
	return temp, nil
}

// CLIResetTOTP 清除账号的双因素身份认证（丢了手机时用），吊销它的全部会话、作废它的全部"已识别设备"标记（同后台的
// ResetTOTP）；持有特权节点的账号下次登录后要重新设置。审计 cli.totp_reset。错误：404 not_found「账号 X 不存在」。
func (s *Service) CLIResetTOTP(ctx context.Context, username string) error {
	u, err := cliFindUser(ctx, s.DB, username)
	if err != nil {
		return err
	}
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		if err := clearTOTP(ctx, tx, u.ID, s.Now().Unix()); err != nil {
			return err
		}
		if _, err := s.Sessions.RevokeAll(ctx, tx, u.ID); err != nil {
			return err
		}
		if _, err := s.Devices.RevokeAll(ctx, tx, u.ID); err != nil {
			return err
		}
		if err := s.revokeAllTokens(ctx, tx, nil, u.ID, u.Username, RevokeTOTPReset); err != nil {
			return err
		}
		return s.recordCLI(ctx, tx, "cli.totp_reset", u.Username)
	})
}

// CLIUnlock 解除账号的登录锁定：陌生设备按用户名的、它的已识别设备的、重新验证的计数和成功登录的限速一并清掉，
// 进行中的也作废（auth.Throttle.Unlock）。这是服务器上的恢复手段，比后台的 UnlockUser 清得多（后台只清已经结算的
// 失败）。审计 cli.user_unlocked。错误：404 not_found「账号 X 不存在」。
func (s *Service) CLIUnlock(ctx context.Context, username string) error {
	u, err := cliFindUser(ctx, s.DB, username)
	if err != nil {
		return err
	}
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		if _, err := s.Throttle.Unlock(ctx, tx, s.userKey(u.Username), u.ID); err != nil {
			return err
		}
		return s.recordCLI(ctx, tx, "cli.user_unlocked", u.Username)
	})
}

// CLIUser 是 list-users 的一行。
type CLIUser struct {
	Username    string
	DisplayName string
	IsActive    bool
	TOTPEnabled bool
	Roles       []string // 角色标识，按 id
}

// CLIListUsers 列出全部账号（按 id）。没有账号时返回空切片，命令行据此提示先建第一个管理员。
func (s *Service) CLIListUsers(ctx context.Context) ([]CLIUser, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, username, display_name, is_active, totp_secret_enc IS NOT NULL FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	type idUser struct {
		id int64
		u  CLIUser
	}
	var list []idUser
	for rows.Next() {
		var it idUser
		if err := rows.Scan(&it.id, &it.u.Username, &it.u.DisplayName, &it.u.IsActive, &it.u.TOTPEnabled); err != nil {
			rows.Close()
			return nil, err
		}
		list = append(list, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]CLIUser, 0, len(list))
	for _, it := range list {
		if it.u.Roles, err = queryStrings(ctx, s.DB,
			`SELECT r.name FROM user_roles ur JOIN roles r ON r.id = ur.role_id WHERE ur.user_id = ? ORDER BY r.id`, it.id); err != nil {
			return nil, err
		}
		out = append(out, it.u)
	}
	return out, nil
}
