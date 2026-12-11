package iam

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"arris/internal/audit"
	"arris/internal/auth"
	"arris/internal/db"
	"arris/internal/perm"
)

// userRow 是账号表里的一行（不含时间戳以外的派生信息）。只在包内流转，不直接给前端。
type userRow struct {
	ID                 int64
	Username           string
	DisplayName        string
	PasswordHash       string
	MemberID           *int64
	IsActive           bool
	MustChangePassword bool
	TOTPSecretEnc      sql.NullString // 已启用的两步验证密钥（密文）
	TOTPLastStep       *int64
	LastLoginAt        *int64
	LastLoginIP        *string
	CreatedAt          int64
}

func (u *userRow) totpEnabled() bool { return u.TOTPSecretEnc.Valid }

const userColumns = `id, username, display_name, password_hash, member_id, is_active, must_change_password,
	totp_secret_enc, totp_last_step, last_login_at, last_login_ip, created_at`

type scanner interface{ Scan(dest ...any) error }

func scanUser(row scanner) (*userRow, error) {
	var u userRow
	var member, lastStep, lastLogin sql.NullInt64
	var lastIP sql.NullString
	err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.PasswordHash, &member, &u.IsActive,
		&u.MustChangePassword, &u.TOTPSecretEnc, &lastStep, &lastLogin, &lastIP, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	u.MemberID, u.TOTPLastStep, u.LastLoginAt = ptrInt(member), ptrInt(lastStep), ptrInt(lastLogin)
	u.LastLoginIP = ptrString(lastIP)
	return &u, nil
}

// loadUser 按 id 读账号；不存在时返回 nil, nil。
func loadUser(ctx context.Context, q db.Querier, id int64) (*userRow, error) {
	return scanUser(q.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE id = ?`, id))
}

// loadUserByName 按用户名读账号（不区分大小写，列的排序规则是 NOCASE）；不存在时返回 nil, nil。
func loadUserByName(ctx context.Context, q db.Querier, username string) (*userRow, error) {
	return scanUser(q.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE username = ?`, username))
}

// loadPatterns 返回账号所有角色的写法和单独加给账号的写法。
func loadPatterns(ctx context.Context, q db.Querier, userID int64) ([]string, error) {
	return queryStrings(ctx, q,
		`SELECT rp.node FROM user_roles ur JOIN role_permissions rp ON rp.role_id = ur.role_id WHERE ur.user_id = ?
		 UNION
		 SELECT node FROM user_permissions WHERE user_id = ?`, userID, userID)
}

// loadPerms 返回账号的生效权限。
func loadPerms(ctx context.Context, q db.Querier, userID int64) (perm.Set, error) {
	patterns, err := loadPatterns(ctx, q, userID)
	if err != nil {
		return perm.Set{}, err
	}
	return perm.Resolve(patterns), nil
}

// hasComponentGrants 判断账号是否有额外授权的组件。授权组件能看到任意组件的流水，
// 只有本身能看全部流水的人才算"覆盖"它，所以防提权判断要单独看这一项。
func hasComponentGrants(ctx context.Context, q db.Querier, userID int64) (bool, error) {
	return exists(ctx, q, `SELECT 1 FROM user_components WHERE user_id = ? LIMIT 1`, userID)
}

// countFullAdmins 数"拥有全部权限的启用账号"。改账号、改角色、删角色前后各数一次，
// 从有变成没有就拒绝，免得把系统锁死（之后只能上服务器用命令行救）。
func countFullAdmins(ctx context.Context, q db.Querier) (int, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT u.id, rp.node FROM users u
		   JOIN user_roles ur ON ur.user_id = u.id
		   JOIN role_permissions rp ON rp.role_id = ur.role_id
		  WHERE u.is_active = 1
		 UNION ALL
		 SELECT u.id, up.node FROM users u
		   JOIN user_permissions up ON up.user_id = u.id
		  WHERE u.is_active = 1`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	patterns := map[int64][]string{}
	for rows.Next() {
		var id int64
		var node string
		if err := rows.Scan(&id, &node); err != nil {
			return 0, err
		}
		patterns[id] = append(patterns[id], node)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	for _, p := range patterns {
		if perm.Resolve(p) == perm.All() {
			n++
		}
	}
	return n, nil
}

// ensureFullAdminRemains 在修改之后调用：之前有完整管理员、现在一个都没有了，就拒绝（调用方回滚）。
func ensureFullAdminRemains(ctx context.Context, q db.Querier, before int) error {
	if before == 0 {
		return nil
	}
	after, err := countFullAdmins(ctx, q)
	if err != nil {
		return err
	}
	if after == 0 {
		return errLastAdmin()
	}
	return nil
}

func queryStrings(ctx context.Context, q db.Querier, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func queryIDs(ctx context.Context, q db.Querier, query string, args ...any) ([]int64, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func exists(ctx context.Context, q db.Querier, query string, args ...any) (bool, error) {
	var one int
	err := q.QueryRowContext(ctx, query, args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// countExisting 返回 ids 里有多少个在表 table 里存在。ids 应已去重；table 只由本包传入常量。
func countExisting(ctx context.Context, q db.Querier, table string, ids []int64) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE id IN (`+marks+`)`, args...).Scan(&n)
	return n, err
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func ptrInt(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

func nullInt(v *int64) sql.NullInt64 {
	if v == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *v, Valid: true}
}

func ptrString(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	s := v.String
	return &s
}

// txKeep 在一个写事务里运行 fn。fn 返回的 fail 是业务上的失败：已做的写入照常提交，然后把 fail 交给调用方——
// 登录失败、重新验证失败的记录必须留下，否则就没法限次。fn 返回 err 时整个事务回滚。
func (s *Service) txKeep(ctx context.Context, fn func(tx *sql.Tx) (fail, err error)) error {
	_, err := s.txCommitted(ctx, fn)
	return err
}

// txCommitted 同 txKeep，另外说出事务有没有提交：提交了，fn 里对限次名额的结算才算数；没提交（回滚、出错）时
// 调用方要自己把名额收掉（见 settleGuard）。
func (s *Service) txCommitted(ctx context.Context, fn func(tx *sql.Tx) (fail, err error)) (bool, error) {
	var fail error
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		fail, err = fn(tx)
		return err
	})
	if err != nil {
		return false, err
	}
	return true, fail
}

// cleanupTimeout 是收掉没结算的限次名额最多等多久。请求可能已经被取消，收尾用不随请求取消的上下文。
const cleanupTimeout = 5 * time.Second

// settleGuard 管着一个占下的限次名额：事务提交了就算结算完了（done），没结算就退出（请求取消、panic、事务回滚、
// 中途出错）时，release 用不随请求取消、有期限的上下文把它撤销，不让它在窗口里白占一个失败的名额。
type settleGuard struct {
	s    *Service
	ctx  context.Context
	tk   *auth.Ticket
	done bool
}

func (s *Service) guard(ctx context.Context, tk *auth.Ticket) *settleGuard {
	return &settleGuard{s: s, ctx: ctx, tk: tk}
}

// release 在 defer 里调用：还没结算就撤销名额。
func (g *settleGuard) release() {
	if g == nil || g.done || g.tk == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(g.ctx), cleanupTimeout)
	defer cancel()
	_ = g.s.Throttle.Release(ctx, g.s.DB, g.tk)
}

// record 写一行审计，时间取服务的时钟。
func (s *Service) record(ctx context.Context, q db.Querier, e audit.Entry) error {
	e.At = s.Now()
	return audit.Record(ctx, q, e)
}

// recordBy 写一行由 p 发起的操作的审计（凭访问令牌来的另记 token_id）。
func (s *Service) recordBy(ctx context.Context, q db.Querier, p *Principal, action, target string, detail any) error {
	uid := p.UserID
	e := audit.Entry{UserID: &uid, Username: p.Username, Action: action, Target: target, Detail: detail, IP: p.Client.IP}
	if p.TokenID != 0 {
		tid := p.TokenID
		e.TokenID, e.TokenName, e.TokenShown = &tid, p.TokenName, p.TokenShown
	}
	return s.record(ctx, q, e)
}

// recordCLI 写一行命令行操作的审计（不记详情）。
func (s *Service) recordCLI(ctx context.Context, q db.Querier, action, target string) error {
	return s.record(ctx, q, audit.Entry{Username: audit.CLIUsername, Action: action, Target: target, IP: audit.CLIIP})
}

// fields 是按加入顺序输出的 JSON 对象。审计详情里的键按改动顺序排列，读起来更顺；
// 值里的中文和 <>& 不转义（与 audit 包的约定一致）。
type fields []field

type field struct {
	key   string
	value any
}

func (f *fields) add(key string, value any) { *f = append(*f, field{key, value}) }

// has 判断加过键 key。
func (f fields) has(key string) bool {
	for _, kv := range f {
		if kv.key == key {
			return true
		}
	}
	return false
}

func (f fields) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	out := []byte{'{'}
	for i, kv := range f {
		if i > 0 {
			out = append(out, ',')
		}
		buf.Reset()
		if err := enc.Encode(kv.key); err != nil {
			return nil, err
		}
		out = append(out, bytes.TrimSuffix(buf.Bytes(), []byte{'\n'})...)
		out = append(out, ':')
		buf.Reset()
		if err := enc.Encode(kv.value); err != nil {
			return nil, err
		}
		out = append(out, bytes.TrimSuffix(buf.Bytes(), []byte{'\n'})...)
	}
	return append(out, '}'), nil
}
