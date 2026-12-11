// Package audit 是审计日志：登录、账号、权限、钱、网易账号等敏感操作各记一行，
// 写在它所记录的那次修改的同一个事务里——要么一起生效，要么都不生效。
//
// 详情（detail）存 JSON 文本，原样交给前端显示。密码、会话令牌、CSRF 令牌、两步验证密钥、
// 恢复码、Cookie 一律不得写进任何一列，调用方负责只放可以公开给审计员看的字段。
package audit

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"arris/internal/apperr"
	"arris/internal/auth"
	"arris/internal/db"
)

// 不是由某个登录账号发起的操作，操作人和来源记成固定值。
const (
	// SystemUsername / SystemIP：服务器自己发起的操作，如定时拉取、定期清理。
	SystemUsername = "system"
	SystemIP       = "server"
	// CLIUsername / CLIIP：在服务器上用命令行做的操作，如创建第一个管理员。
	CLIUsername = "cli"
	CLIIP       = "cli"
)

// Entry 是要写入的一行审计记录。
type Entry struct {
	UserID   *int64 // 操作人的账号 id；系统任务、命令行、用户名不存在的登录失败时为 nil
	Username string // 操作人；系统任务记 SystemUsername，命令行记 CLIUsername。空串存 NULL
	Action   string // 形如 auth.login、admin.user_created，必填
	Target   string // 操作对象（用户名、角色标识、会话 id……）；空串存 NULL
	Detail   any    // 任意能转成 JSON 的值；nil、JSON null 或空对象 {} 存 NULL
	IP       string // 来访 IP；空串存 NULL
	// TokenID 是经哪个个人访问令牌做的（操作人仍是令牌的主人）；nil = 网页的会话、系统、命令行。
	TokenID *int64
	// TokenName、TokenShown 是那个令牌此刻的名字和随机部分的前 8 位：同 Username，写入时存下来，令牌行随账号删掉之后审计里
	// 照样认得出是哪个令牌（TokenID 那时被外键置空）。TokenID 为 nil 时不写。
	TokenName  string
	TokenShown string
	At         time.Time
}

// System 返回服务器自己发起的操作的审计条目。
func System(action, target string, detail any, at time.Time) Entry {
	return Entry{Username: SystemUsername, Action: action, Target: target, Detail: detail, IP: SystemIP, At: at}
}

// Record 写入一行审计记录。q 通常是修改所在的事务，让审计和修改一起提交或一起回滚。
func Record(ctx context.Context, q db.Querier, e Entry) error {
	if e.Action == "" {
		return errors.New("audit: 缺少 action")
	}
	if e.At.IsZero() {
		// 时间由调用方的可注入时钟给出；这里不偷偷取系统时间，免得测试里的时钟被绕过。
		return errors.New("audit: 缺少时间")
	}
	detail, err := encodeDetail(e.Detail)
	if err != nil {
		return err
	}
	var tokenName, tokenShown sql.NullString
	if e.TokenID != nil {
		if e.TokenName == "" || e.TokenShown == "" {
			return errors.New("audit: 经令牌做的事缺少令牌的名字或前缀")
		}
		tokenName, tokenShown = nullString(e.TokenName), nullString(e.TokenShown)
	}
	_, err = q.ExecContext(ctx,
		`INSERT INTO audit_log (user_id, username, action, target, detail, ip, token_id, token_name, token_prefix, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		nullInt(e.UserID), nullString(e.Username), e.Action, nullString(e.Target), detail, nullString(e.IP), nullInt(e.TokenID),
		tokenName, tokenShown, e.At.Unix())
	return err
}

func nullInt(v *int64) sql.NullInt64 {
	if v == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *v, Valid: true}
}

// encodeDetail 把详情转成 JSON 文本。中文和 <>& 原样保留（不转义），
// 审计员在后台直接读这段文本。
func encodeDetail(detail any) (sql.NullString, error) {
	if detail == nil {
		return sql.NullString{}, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(detail); err != nil {
		return sql.NullString{}, err
	}
	text := strings.TrimSuffix(buf.String(), "\n")
	if text == "null" || text == "{}" {
		return sql.NullString{}, nil
	}
	return sql.NullString{String: text, Valid: true}, nil
}

func nullString(s string) sql.NullString {
	return sql.NullString{String: s, Valid: s != ""}
}

// 列表的分页参数。
const (
	DefaultLimit = 50
	MaxLimit     = 200
	// maxFilterRunes：筛选参数最多几个字。
	maxFilterRunes = 64
	// maxTargetRunes：对象可能是组件名这类较长的文字。
	maxTargetRunes = 200
)

// Filter 是审计日志列表的筛选和翻页条件。各条件同时满足（AND）。
type Filter struct {
	Limit       int    // 每页条数，1–200；0 表示默认的 50
	BeforeID    int64  // 翻页游标：只取 id 比它小的；0 表示从最新的开始
	Action      string // 动作前缀，如 "admin.role_" 只看角色相关；空串不筛
	ExactAction string // 动作，精确匹配，如 "auth.user_locked"；空串不筛
	Username    string // 操作人，精确匹配、不区分大小写；空串不筛
	Target      string // 操作对象（用户名、角色标识、来访地址……），精确匹配、不区分大小写；空串不筛
	From        int64  // 时间段的开始（Unix 秒，含）；0 表示不限
	To          int64  // 时间段的结束（Unix 秒，不含）；0 表示不限
}

// Item 是列表里的一行。detail 是存进去的 JSON 文本，没有详情时为 null。
type Item struct {
	ID        int64   `json:"id"`
	UserID    *int64  `json:"user_id"`
	Username  *string `json:"username"`
	Action    string  `json:"action"`
	Target    *string `json:"target"`
	Detail    *string `json:"detail"`
	IP        *string `json:"ip"`
	CreatedAt int64   `json:"created_at"`
	// 经个人访问令牌做的事：令牌的编号、名字和前缀（arris_pat_ 加随机部分的前 8 位），名字和前缀是写入时存下的（0023 之前的
	// 行升级时回填）；令牌已随账号删掉的 token_id 为 null、名字和前缀照样有；不是经令牌的三项都是 null。只有 List 填它们。
	TokenID     *int64  `json:"token_id"`
	TokenName   *string `json:"token_name"`
	TokenPrefix *string `json:"token_prefix"`
	// UserDeleted：操作人的账号已删除（user_id 随之为 null，username 是他当时的用户名）。user_id 为 null 而它为假的是系统操作、
	// 没登录成功的人、对不上账号的历史记录，或者 0027 之前删掉的账号。
	UserDeleted bool `json:"user_deleted"`
}

// Page 是一页结果。NextBeforeID 非空时还有更早的记录，把它作为下一页的 BeforeID。
// Total 是符合筛选条件的总条数（不管翻到了哪一页，即不看 BeforeID）。
type Page struct {
	Items        []Item `json:"items"`
	NextBeforeID *int64 `json:"next_before_id"`
	Total        int64  `json:"total"`
}

func invalidInput(message string) error {
	return apperr.BadRequest("invalid_input", message)
}

// likePrefix 把用户输入变成 LIKE 的前缀模式；用 ! 作转义符，输入里的 ! % _ 都按字面匹配。
func likePrefix(s string) string {
	return strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(s) + "%"
}

// List 按 id 从新到旧返回一页审计记录。参数超出范围时返回 400 invalid_input。
func List(ctx context.Context, q db.Querier, f Filter) (*Page, error) {
	limit := f.Limit
	if limit == 0 {
		limit = DefaultLimit
	}
	if limit < 1 || limit > MaxLimit {
		return nil, invalidInput("每页条数应在 1–200 之间")
	}
	if utf8.RuneCountInString(f.Action) > maxFilterRunes || utf8.RuneCountInString(f.Username) > maxFilterRunes ||
		utf8.RuneCountInString(f.ExactAction) > maxFilterRunes {
		return nil, invalidInput("筛选条件不能超过 64 个字符")
	}
	if utf8.RuneCountInString(f.Target) > maxTargetRunes {
		return nil, invalidInput("对象不能超过 200 个字符")
	}
	if f.From < 0 || f.To < 0 || f.BeforeID < 0 {
		return nil, invalidInput("时间和翻页游标不能是负数")
	}
	if f.From != 0 && f.To != 0 && f.From >= f.To {
		return nil, invalidInput("时间段的开始应早于结束")
	}
	// 列名都带表名 a.：下面要连令牌表（它也有 id、user_id、created_at）。
	var where []string
	var args []any
	if f.Action != "" {
		where = append(where, "a.action LIKE ? ESCAPE '!'")
		args = append(args, likePrefix(f.Action))
	}
	if f.ExactAction != "" {
		where = append(where, "a.action = ?")
		args = append(args, f.ExactAction)
	}
	if f.Username != "" {
		where = append(where, "a.username = ? COLLATE NOCASE")
		args = append(args, f.Username)
	}
	if f.Target != "" {
		where = append(where, "a.target = ? COLLATE NOCASE")
		args = append(args, f.Target)
	}
	if f.From != 0 {
		where = append(where, "a.created_at >= ?")
		args = append(args, f.From)
	}
	if f.To != 0 {
		where = append(where, "a.created_at < ?")
		args = append(args, f.To)
	}
	// 总数不看翻页游标。
	countQuery := `SELECT COUNT(*) FROM audit_log a`
	if len(where) > 0 {
		countQuery += " WHERE " + strings.Join(where, " AND ")
	}
	var total int64
	if err := q.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, err
	}
	if f.BeforeID != 0 {
		where = append(where, "a.id < ?")
		args = append(args, f.BeforeID)
	}
	// 令牌的名字和前缀用写入时存下的（令牌行随账号删掉之后 token_id 为空，名字和前缀照样有）。
	query := `SELECT a.id, a.user_id, a.username, a.action, a.target, a.detail, a.ip, a.created_at, a.token_id, a.token_name,
		a.token_prefix, a.user_deleted FROM audit_log a`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	// 多取一条，用来判断后面还有没有。
	query += " ORDER BY a.id DESC LIMIT ?"
	args = append(args, limit+1)

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Item{}
	for rows.Next() {
		var it Item
		var userID, tokenID sql.NullInt64
		var username, target, detail, ip, tokenName, tokenPrefix sql.NullString
		if err := rows.Scan(&it.ID, &userID, &username, &it.Action, &target, &detail, &ip, &it.CreatedAt,
			&tokenID, &tokenName, &tokenPrefix, &it.UserDeleted); err != nil {
			return nil, err
		}
		if userID.Valid {
			v := userID.Int64
			it.UserID = &v
		}
		it.Username, it.Target, it.Detail, it.IP = ptrString(username), ptrString(target), ptrString(detail), ptrString(ip)
		if tokenID.Valid {
			v := tokenID.Int64
			it.TokenID = &v
		}
		if tokenName.Valid && tokenPrefix.Valid {
			shown := auth.AccessTokenPrefix + tokenPrefix.String
			it.TokenName, it.TokenPrefix = ptrString(tokenName), &shown
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	page := &Page{Items: items, Total: total}
	if len(items) > limit {
		page.Items = items[:limit]
		next := page.Items[limit-1].ID
		page.NextBeforeID = &next
	}
	return page, nil
}

func ptrString(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	s := v.String
	return &s
}

// Match 是"动作是 Actions 里的一种、对象正好是 Target"这样一种组合。动作、对象都精确匹配（对象区分大小写）。
type Match struct {
	Actions []string
	Target  string
}

// RelatedItem 是 RelatedTo 返回的一行：审计记录，加上操作人现在的显示名（系统操作、账号已删除时为空串）。
type RelatedItem struct {
	Item
	DisplayName string
}

// RelatedTo 返回符合 matches 里任一组合的审计记录，新的在前（按记录时间，同一时间按 id），最多 limit 条（1–200）。
// 用来读"关于某一个东西"的记录：例如一个结算期的本期记录，它的对象有的是结算期 ID、有的是 "2026-11" 这样的名字，
// 动作也不同前缀，用 List 的单个条件筛不出来。一次查询；matches 为空时返回空切片。
func RelatedTo(ctx context.Context, q db.Querier, matches []Match, limit int) ([]RelatedItem, error) {
	if limit < 1 || limit > MaxLimit {
		return nil, invalidInput("每页条数应在 1–200 之间")
	}
	var where []string
	var args []any
	for _, m := range matches {
		if len(m.Actions) == 0 {
			return nil, errors.New("audit: RelatedTo 的每种组合至少要有一个动作")
		}
		where = append(where, "(a.action IN (?"+strings.Repeat(", ?", len(m.Actions)-1)+") AND a.target = ?)")
		for _, action := range m.Actions {
			args = append(args, action)
		}
		args = append(args, m.Target)
	}
	out := []RelatedItem{}
	if len(where) == 0 {
		return out, nil
	}
	rows, err := q.QueryContext(ctx,
		`SELECT a.id, a.user_id, a.username, a.action, a.target, a.detail, a.ip, a.created_at, COALESCE(u.display_name, ''),
		        a.user_deleted
		 FROM audit_log a LEFT JOIN users u ON u.id = a.user_id
		 WHERE `+strings.Join(where, " OR ")+`
		 ORDER BY a.created_at DESC, a.id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var it RelatedItem
		var userID sql.NullInt64
		var username, target, detail, ip sql.NullString
		if err := rows.Scan(&it.ID, &userID, &username, &it.Action, &target, &detail, &ip, &it.CreatedAt, &it.DisplayName,
			&it.UserDeleted); err != nil {
			return nil, err
		}
		if userID.Valid {
			v := userID.Int64
			it.UserID = &v
		}
		it.Username, it.Target, it.Detail, it.IP = ptrString(username), ptrString(target), ptrString(detail), ptrString(ip)
		out = append(out, it)
	}
	return out, rows.Err()
}

// Prune 删除 before 之前的某一种动作的记录，返回删除的条数。
// 目前只用来清理过期的 auth.login_failed（这类记录量大、价值随时间下降）；其余审计长期保留。
func Prune(ctx context.Context, q db.Querier, action string, before time.Time) (int64, error) {
	if action == "" {
		return 0, errors.New("audit: Prune 必须指定动作")
	}
	res, err := q.ExecContext(ctx, `DELETE FROM audit_log WHERE action = ? AND created_at < ?`, action, before.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
