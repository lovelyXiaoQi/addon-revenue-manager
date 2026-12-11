package accounts

import (
	"context"
	"database/sql"
	"strings"
	"unicode/utf8"

	"arris/internal/db"
)

// 输入上限：账号名称、邮箱、密码、验证码答案。
const (
	maxLabelLen    = 32
	minEmailLen    = 3
	maxEmailLen    = 100
	maxPasswordLen = 128
	maxValidateLen = 4096
)

// Account 是给界面看的账号，不含密码和 Cookie，邮箱是脱敏的。HTTP 层可以直接返回它。
type Account struct {
	ID           int64  `json:"id"`
	Label        string `json:"label"`         // 平台里显示的名字，如"账号 1"
	EmailMasked  string `json:"email_masked"`  // 例如 mo***@example.net；没填邮箱时为空
	HasPassword  bool   `json:"has_password"`  // 保存了密码才能自动重新登录
	SessionState string `json:"session_state"` // none / ok / expired / error，见 StateNone 等
	Nickname     string `json:"nickname"`      // 开发者平台上的昵称（最近一次取到的）
	LastLoginAt  *int64 `json:"last_login_at"` // 上次登录或导入 Cookie 的时间（Unix 秒）
	LastOKAt     *int64 `json:"last_ok_at"`    // 上次确认会话有效的时间
	// LastError 是账号层面最近一次失败的原因：会话失效、自动重新登录失败、Check / KeepAlive 检查失败、
	// 会话解不开。拉取时单件作品的失败不记在这里（见包说明）。之后成功了会清空。
	LastError string `json:"last_error"`
	// LastErrorCode 是 LastError 的代号（与接口出错时的 code 相同，见 markError）；没有错误、或者这个错误没有代号时为空串。
	LastErrorCode string `json:"last_error_code"`
	LastErrorAt   *int64 `json:"last_error_at"`
	IsActive      bool   `json:"is_active"` // 停用的账号不拉流水、不保活
	SortOrder     int64  `json:"sort_order"`
	// IdentityBlocked：发现过另一个网易身份，还没有用记下的身份核对成功；这期间刷新作品列表、拉流水一律拒绝
	// （netease_identity_mismatch）。
	IdentityBlocked bool `json:"identity_blocked"`
	// PayType 是开发者平台的结算类型（users/me 的 pay_type）原文，如 company_owned（公司自备税票）、individual_withhold
	// （个人代扣代缴）、individual_owned（个人自备税票）；每次检查、登录成功时更新，还没读到时为空串。
	PayType string `json:"pay_type"`
}

func (r *accountRow) view() *Account {
	return &Account{
		ID:              r.id,
		Label:           r.label,
		EmailMasked:     maskEmail(r.email),
		HasPassword:     r.passwordEnc.Valid,
		SessionState:    r.state,
		Nickname:        r.nickname,
		LastLoginAt:     ptrInt(r.lastLoginAt),
		LastOKAt:        ptrInt(r.lastOKAt),
		LastError:       r.lastError,
		LastErrorCode:   r.lastErrorCode,
		LastErrorAt:     ptrInt(r.lastErrorAt),
		IsActive:        r.isActive,
		SortOrder:       r.sortOrder,
		IdentityBlocked: r.identityBlocked,
		PayType:         r.payType,
	}
}

func ptrInt(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

// maskEmail 给邮箱打码：@ 前面超过 3 个字符留前 2 个，否则留第 1 个，后面一律 ***。
func maskEmail(email string) string {
	if email == "" {
		return ""
	}
	name, domain, hasAt := strings.Cut(email, "@")
	shown := []rune(name)
	if len(shown) > 3 {
		shown = shown[:2]
	} else if len(shown) > 0 {
		shown = shown[:1]
	}
	out := string(shown) + "***"
	if hasAt {
		out += "@" + domain
	}
	return out
}

// hasControl：这些输入会进 HTTP 请求或显示在界面上，控制字符（包括换行）没有正当用途。
func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func cleanLabel(raw string) (string, error) {
	label := strings.TrimSpace(raw)
	if n := utf8.RuneCountInString(label); n < 1 || n > maxLabelLen || hasControl(label) {
		return "", errBadLabel()
	}
	return label, nil
}

func cleanEmail(raw string) (string, error) {
	email := strings.TrimSpace(raw)
	if n := utf8.RuneCountInString(email); n < minEmailLen || n > maxEmailLen {
		return "", invalidInput("邮箱应为 3–100 个字符")
	}
	if hasControl(email) {
		return "", invalidInput("邮箱只能是一行文本")
	}
	return email, nil
}

// checkPassword 不去掉空白：密码里的空格也是密码。
func checkPassword(password string) error {
	if password == "" {
		return invalidInput("密码为空")
	}
	if utf8.RuneCountInString(password) > maxPasswordLen {
		return invalidInput("密码不能超过 128 个字符")
	}
	return nil
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// List 按排序号、id 返回全部账号（含停用的）。没有账号时返回空切片。
func (m *Manager) List(ctx context.Context) ([]Account, error) {
	return m.ListIn(ctx, m.DB)
}

// ListIn 同 List，在 q（例如调用方的只读事务）里查：一个回答里的几样读自同一个时刻。
func (m *Manager) ListIn(ctx context.Context, q db.Querier) ([]Account, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+rowColumns+` FROM netease_accounts ORDER BY sort_order, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Account{}
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r.view())
	}
	return out, rows.Err()
}

// Get 返回一个账号。不存在时返回 404 not_found。
func (m *Manager) Get(ctx context.Context, id int64) (*Account, error) {
	r, err := m.loadRow(ctx, id)
	if err != nil {
		return nil, err
	}
	return r.view(), nil
}

// Create 新建一个还没有凭据的账号（状态 none、启用）。
// 错误：400 bad_label（名称为空、超过 32 个字符或含控制字符）、400 label_exists（名称重复）。
func (m *Manager) Create(ctx context.Context, label string, sortOrder int64) (*Account, error) {
	label, err := cleanLabel(label)
	if err != nil {
		return nil, err
	}
	now := m.now().Unix()
	res, err := m.DB.ExecContext(ctx,
		`INSERT INTO netease_accounts (label, sort_order, created_at, updated_at) VALUES (?, ?, ?, ?)`,
		label, sortOrder, now, now)
	if isUniqueViolation(err) {
		return nil, errLabelExists()
	}
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return m.Get(ctx, id)
}

// AccountPatch 里为 nil 的字段不改。
type AccountPatch struct {
	Label     *string
	SortOrder *int64
	IsActive  *bool
}

// Update 改名称、排序号、启用停用。停用的账号不再被拉取和保活，凭据保留；没有删除账号的操作
// （账号下挂着组件和历史流水）。错误：404 not_found、400 bad_label、400 label_exists。
func (m *Manager) Update(ctx context.Context, id int64, p AccountPatch) (*Account, error) {
	var label sql.NullString
	if p.Label != nil {
		l, err := cleanLabel(*p.Label)
		if err != nil {
			return nil, err
		}
		label = sql.NullString{String: l, Valid: true}
	}
	var sortOrder sql.NullInt64
	if p.SortOrder != nil {
		sortOrder = sql.NullInt64{Int64: *p.SortOrder, Valid: true}
	}
	var active sql.NullInt64
	if p.IsActive != nil {
		active = sql.NullInt64{Valid: true}
		if *p.IsActive {
			active.Int64 = 1
		}
	}
	res, err := m.DB.ExecContext(ctx,
		`UPDATE netease_accounts
		 SET label = COALESCE(?, label), sort_order = COALESCE(?, sort_order), is_active = COALESCE(?, is_active), updated_at = ?
		 WHERE id = ?`, label, sortOrder, active, m.now().Unix(), id)
	if isUniqueViolation(err) {
		return nil, errLabelExists()
	}
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if n == 0 {
		return nil, errNotFound()
	}
	return m.Get(ctx, id)
}
