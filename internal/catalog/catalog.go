// Package catalog 管理成员、组件和分成比例。
//
// 组件就是某个网易账号下的一件作品，不是团队自己定义的：镜像账号下的作品列表时自动建出来，名字跟随网易侧。
// 一件作品在手机版（pe）和电脑版（pc）上是两个不同的作品 ID，电脑版那件用 relate_item_id 指向手机版的，
// 镜像时据此合成一个组件（见 EnsureListing）。组件在每个平台上的上架情况是一个 Listing（listings 表，每个组件
// 最多两行，各带这个平台上的作品 ID），流水、拉取状态和结算定格都按 Listing 记。
// 管理员只设负责人、拉取间隔、备注、分成比例（每个组件一套，两个平台共用），以及某个平台是否跳过拉取。
package catalog

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"arris/internal/apperr"
	"arris/internal/db"
)

type Store struct {
	DB  *sql.DB
	Now func() time.Time
	// Audit 是审计回调（见 AuditFunc），可选：nil 时不记审计（测试）。
	// 正式运行时由 cmd/arris 接上 HTTP 层的实现。
	Audit AuditFunc
}

func New(conn *sql.DB) *Store {
	return &Store{DB: conn, Now: time.Now}
}

func (s *Store) now() int64 { return s.Now().Unix() }

// cleanName 去掉首尾空白并限制在 1–64 个字符。
func cleanName(raw, what string) (string, error) {
	name := strings.TrimSpace(raw)
	if n := utf8.RuneCountInString(name); n < 1 || n > 64 {
		return "", apperr.BadRequest("bad_name", what+"名称应为 1–64 个字符")
	}
	return name, nil
}

func cleanNotes(raw string) (sql.NullString, error) {
	notes := strings.TrimSpace(raw)
	if utf8.RuneCountInString(notes) > 500 {
		return sql.NullString{}, apperr.BadRequest("bad_notes", "备注不能超过 500 个字符")
	}
	return sql.NullString{String: notes, Valid: notes != ""}, nil
}

// isUniqueViolation 判断是否撞了唯一约束（名称重复等）。
func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// sameInt 比较两个可空的整数：都为空，或者都不为空且相等。
func sameInt(a, b *int64) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

func nullInt(v *int64) sql.NullInt64 {
	if v == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *v, Valid: true}
}

func ptrInt(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

func exists(ctx context.Context, q db.Querier, query string, args ...any) (bool, error) {
	var one int
	err := q.QueryRowContext(ctx, query, args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// ───────────────────────── 成员 ─────────────────────────

type Member struct {
	ID              int64
	Name            string
	IsActive        bool
	PayoutCycleDays *int64 // 两次打款最多隔几天；nil = 不提醒
}

func scanMember(row interface{ Scan(...any) error }) (*Member, error) {
	var m Member
	var cycle sql.NullInt64
	if err := row.Scan(&m.ID, &m.Name, &m.IsActive, &cycle); err != nil {
		return nil, err
	}
	m.PayoutCycleDays = ptrInt(cycle)
	return &m, nil
}

func checkCycle(days *int64) error {
	if days != nil && (*days < 1 || *days > 365) {
		return apperr.BadRequest("bad_cycle", "打款周期应为 1–365 天，或设为不提醒")
	}
	return nil
}

func (s *Store) ListMembers(ctx context.Context) ([]Member, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, is_active, payout_cycle_days FROM members ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Member
	for rows.Next() {
		m, err := scanMember(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

func (s *Store) GetMember(ctx context.Context, id int64) (*Member, error) {
	return s.GetMemberIn(ctx, s.DB, id)
}

// GetMemberIn 同 GetMember，在 q（例如调用方的只读事务）里查。
func (s *Store) GetMemberIn(ctx context.Context, q db.Querier, id int64) (*Member, error) {
	m, err := scanMember(q.QueryRowContext(ctx,
		`SELECT id, name, is_active, payout_cycle_days FROM members WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apperr.NotFound("成员")
	}
	return m, err
}

// CreateMember 新建成员。审计动作是 members.created，target 是名称。
func (s *Store) CreateMember(ctx context.Context, name string, cycleDays *int64) (*Member, error) {
	name, err := cleanName(name, "成员")
	if err != nil {
		return nil, err
	}
	if err := checkCycle(cycleDays); err != nil {
		return nil, err
	}
	now := s.now()
	var id int64
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO members (name, payout_cycle_days, created_at, updated_at) VALUES (?, ?, ?, ?)`,
			name, nullInt(cycleDays), now, now)
		if isUniqueViolation(err) {
			return apperr.BadRequest("member_exists", "成员名称已存在")
		}
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		return s.audit(ctx, tx, "members.created", name, map[string]any{"name": name, "payout_cycle_days": cycleDays})
	})
	if err != nil {
		return nil, err
	}
	return &Member{ID: id, Name: name, IsActive: true, PayoutCycleDays: cycleDays}, nil
}

// MemberPatch 里为 nil 的字段不改。打款周期可以被改成"不提醒"，所以单独用 SetCycle 标记是否要改。
type MemberPatch struct {
	Name            *string
	IsActive        *bool
	SetCycle        bool
	PayoutCycleDays *int64
}

// UpdateMember 按 p 修改成员。审计详情只列 p 里带了的字段（记的是这次提交了什么），
// target 是改之前的名称。带了的字段和现在的值全都一样（或者什么都没带）时什么都不写：不改 updated_at，不记审计，
// 照样返回成员。
func (s *Store) UpdateMember(ctx context.Context, id int64, p MemberPatch) (*Member, error) {
	var m *Member
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		m, err = scanMember(tx.QueryRowContext(ctx,
			`SELECT id, name, is_active, payout_cycle_days FROM members WHERE id = ?`, id))
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.NotFound("成员")
		}
		if err != nil {
			return err
		}
		before := *m
		changes := map[string]any{}
		if p.Name != nil {
			if m.Name, err = cleanName(*p.Name, "成员"); err != nil {
				return err
			}
			changes["name"] = m.Name
		}
		if p.IsActive != nil {
			m.IsActive = *p.IsActive
			changes["is_active"] = m.IsActive
		}
		if p.SetCycle {
			if err := checkCycle(p.PayoutCycleDays); err != nil {
				return err
			}
			m.PayoutCycleDays = p.PayoutCycleDays
			changes["payout_cycle_days"] = m.PayoutCycleDays
		}
		if m.Name == before.Name && m.IsActive == before.IsActive && sameInt(m.PayoutCycleDays, before.PayoutCycleDays) {
			return nil // 什么都没变
		}
		oldName := before.Name
		_, err = tx.ExecContext(ctx,
			`UPDATE members SET name = ?, is_active = ?, payout_cycle_days = ?, updated_at = ? WHERE id = ?`,
			m.Name, m.IsActive, nullInt(m.PayoutCycleDays), s.now(), id)
		if isUniqueViolation(err) {
			return apperr.BadRequest("member_exists", "成员名称已存在")
		}
		if err != nil {
			return err
		}
		return s.audit(ctx, tx, "members.updated", oldName, changes)
	})
	if err != nil {
		return nil, err
	}
	return m, nil
}

// ───────────────────────── 删除成员 ─────────────────────────

// 成员不能删的原因（MemberDeleteBlockers；DeleteMember 的 409 member_in_use 的 reasons），取值是对外约定。都是账目上的硬引用
// （库里的外键 NO ACTION，本来就删不掉）：删了账目就对不上。
const (
	MemberInShares    = "shares"   // 在某一套分成比例里（share_entries：含历史的、还没生效的）
	MemberHasEarned   = "earned"   // 有应得记录（period_shares：含整期作废前留下的）
	MemberHasPayments = "payments" // 有打款记录
)

var memberBlockerLabels = map[string]string{MemberInShares: "分成比例", MemberHasEarned: "应得", MemberHasPayments: "打款"}

// memberBlockersSQL 按成员算三样引用（各走成员编号上的索引），一次查询。
const memberBlockersSQL = `SELECT m.id,
	EXISTS (SELECT 1 FROM share_entries WHERE member_id = m.id),
	EXISTS (SELECT 1 FROM period_shares WHERE member_id = m.id),
	EXISTS (SELECT 1 FROM payments WHERE member_id = m.id)
	FROM members m`

func scanBlockers(row interface{ Scan(...any) error }) (int64, []string, error) {
	var id int64
	var shares, earned, payments bool
	if err := row.Scan(&id, &shares, &earned, &payments); err != nil {
		return 0, nil, err
	}
	out := []string{}
	for _, b := range []struct {
		on   bool
		code string
	}{{shares, MemberInShares}, {earned, MemberHasEarned}, {payments, MemberHasPayments}} {
		if b.on {
			out = append(out, b.code)
		}
	}
	return id, out, nil
}

// MemberDeleteBlockers 是每位成员不能删的原因（能删的是空切片），一次查询，在 q 里读。
func (s *Store) MemberDeleteBlockers(ctx context.Context, q db.Querier) (map[int64][]string, error) {
	rows, err := q.QueryContext(ctx, memberBlockersSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]string{}
	for rows.Next() {
		id, bs, err := scanBlockers(rows)
		if err != nil {
			return nil, err
		}
		out[id] = bs
	}
	return out, rows.Err()
}

// MemberDeleteBlockersOf 是成员 id 不能删的原因（能删的是空切片）；成员不存在 404。
func (s *Store) MemberDeleteBlockersOf(ctx context.Context, q db.Querier, id int64) ([]string, error) {
	_, bs, err := scanBlockers(q.QueryRowContext(ctx, memberBlockersSQL+` WHERE m.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apperr.NotFound("成员")
	}
	return bs, err
}

// BoundAccount 是删成员时解除了绑定的平台账号。
type BoundAccount struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

// MemberDeleted 是删掉的成员和连带的改动。
type MemberDeleted struct {
	Member            Member
	UnboundAccounts   []BoundAccount // 原来绑定到他的平台账号（已解除绑定），按编号
	ClearedComponents []int64        // 原来他是负责人的组件（已没有负责人），按编号
}

// DeleteMember 永久删除成员 id。只有账目上从没出现过的能删：在任何分成比例里、有应得、有打款的 409 member_in_use（reasons
// 是 shares、earned、payments 里的几样）。删的时候：绑定到他的平台账号解除绑定（只有 .own 的人从此看不到任何成员的数据），
// 他负责的组件不再有负责人。审计 members.deleted（对象是名称，详情 name、unbound_accounts（用户名）、cleared_components）。
// 成员不存在 404。
func (s *Store) DeleteMember(ctx context.Context, id int64) (*MemberDeleted, error) {
	var out *MemberDeleted
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		m, err := s.GetMemberIn(ctx, tx, id)
		if err != nil {
			return err
		}
		blockers, err := s.MemberDeleteBlockersOf(ctx, tx, id)
		if err != nil {
			return err
		}
		if len(blockers) > 0 {
			labels := make([]string, len(blockers))
			for i, b := range blockers {
				labels[i] = memberBlockerLabels[b]
			}
			return apperr.WithReasons(apperr.New(http.StatusConflict, "member_in_use",
				"成员有账目，不能删除："+strings.Join(labels, "、")), blockers...)
		}
		out = &MemberDeleted{Member: *m, UnboundAccounts: []BoundAccount{}, ClearedComponents: []int64{}}
		rows, err := tx.QueryContext(ctx, `SELECT id, username FROM users WHERE member_id = ? ORDER BY id`, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var a BoundAccount
			if err := rows.Scan(&a.ID, &a.Username); err != nil {
				rows.Close()
				return err
			}
			out.UnboundAccounts = append(out.UnboundAccounts, a)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		crows, err := tx.QueryContext(ctx, `SELECT id FROM components WHERE owner_member_id = ? ORDER BY id`, id)
		if err != nil {
			return err
		}
		for crows.Next() {
			var c int64
			if err := crows.Scan(&c); err != nil {
				crows.Close()
				return err
			}
			out.ClearedComponents = append(out.ClearedComponents, c)
		}
		crows.Close()
		if err := crows.Err(); err != nil {
			return err
		}
		now := s.now()
		// 外键也会置空；这里写明，顺带更新 updated_at。
		if _, err := tx.ExecContext(ctx, `UPDATE users SET member_id = NULL, updated_at = ? WHERE member_id = ?`, now, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE components SET owner_member_id = NULL, updated_at = ? WHERE owner_member_id = ?`,
			now, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM members WHERE id = ?`, id); err != nil {
			return err
		}
		usernames := make([]string, len(out.UnboundAccounts))
		for i, a := range out.UnboundAccounts {
			usernames[i] = a.Username
		}
		return s.audit(ctx, tx, "members.deleted", m.Name, map[string]any{"member_id": id, "name": m.Name,
			"unbound_accounts": usernames, "cleared_components": out.ClearedComponents})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ───────────────────────── 组件 ─────────────────────────

// Component 是某个网易账号下的一件作品。
type Component struct {
	ID        int64
	AccountID int64 // 所属网易账号
	// ItemID 是组件的主 ID（19 位数字）：有手机版时是手机版的作品 ID；只在电脑版上架的是电脑版的
	// （电脑版作品带关联字段时是它指向的手机版作品 ID，哪怕那件还没出现在手机版列表里）。
	// 各平台上作品自己的 ID 见 Platforms[i].ItemID，拉订单用那个。
	ItemID              string
	Name                string // 网易侧的作品名，由镜像维护（两个平台名字不同时以手机版为准）
	OwnerMemberID       *int64 // 负责人
	SyncIntervalMinutes *int64 // 流水拉取间隔；nil = 跟随全局默认
	Notes               string
	// Platforms 是组件在各平台上的上架情况，手机版（pe）在前；只上架了一个平台的组件只有一项。
	// 界面上的 PE / PC 标签就来自这里，没有独立的"上架项"。
	Platforms []Listing
}

// 单组件拉取间隔的允许范围：太短容易被网易限流，太长就失去"定时"的意义。
const (
	MinSyncIntervalMinutes = 5
	MaxSyncIntervalMinutes = 24 * 60
)

func checkInterval(minutes *int64) error {
	if minutes != nil && (*minutes < MinSyncIntervalMinutes || *minutes > MaxSyncIntervalMinutes) {
		return apperr.BadRequest("bad_interval", "拉取间隔应在 5 分钟到 24 小时之间")
	}
	return nil
}

const componentColumns = `id, account_id, item_id, name, owner_member_id, sync_interval_minutes, COALESCE(notes, '')`

func scanComponent(row interface{ Scan(...any) error }) (*Component, error) {
	var c Component
	var owner, interval sql.NullInt64
	if err := row.Scan(&c.ID, &c.AccountID, &c.ItemID, &c.Name, &owner, &interval, &c.Notes); err != nil {
		return nil, err
	}
	c.OwnerMemberID, c.SyncIntervalMinutes = ptrInt(owner), ptrInt(interval)
	return &c, nil
}

// ComponentCounts 返回每个网易账号下的组件个数（一次查询），键是账号 ID；没有组件的账号不在里面。
// 组件一旦出现就不删（作品从网易列表里消失了也还在，见 Listing.MissingSince），所以这就是组件列表里属于它的个数。
func (s *Store) ComponentCounts(ctx context.Context) (map[int64]int, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT account_id, COUNT(*) FROM components GROUP BY account_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// ListComponents 返回全部组件，每个都带上它在各平台的上架情况（共两次查询，不按组件逐个查）。
func (s *Store) ListComponents(ctx context.Context) ([]Component, error) {
	return s.ListComponentsIn(ctx, s.DB)
}

// ListComponentsIn 同 ListComponents，在 q（例如调用方的只读事务）里查：一个回答里的几样读自同一个时刻。
func (s *Store) ListComponentsIn(ctx context.Context, q db.Querier) ([]Component, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+componentColumns+` FROM components ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Component
	for rows.Next() {
		c, err := scanComponent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 上面的结果集已经读完（读完即释放连接），再取各平台的上架情况。
	listings, err := s.queryListingsIn(ctx, q, ``)
	if err != nil {
		return nil, err
	}
	index := make(map[int64]int, len(out))
	for i := range out {
		index[out[i].ID] = i
	}
	for _, l := range listings {
		if i, ok := index[l.ComponentID]; ok {
			out[i].Platforms = append(out[i].Platforms, l)
		}
	}
	return out, nil
}

// GetComponent 返回一个组件，带上它在各平台的上架情况。
func (s *Store) GetComponent(ctx context.Context, id int64) (*Component, error) {
	c, err := scanComponent(s.DB.QueryRowContext(ctx,
		`SELECT `+componentColumns+` FROM components WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apperr.NotFound("组件")
	}
	if err != nil {
		return nil, err
	}
	if c.Platforms, err = s.queryListings(ctx, ` AND l.component_id = ?`, id); err != nil {
		return nil, err
	}
	return c, nil
}

func (s *Store) checkMemberExists(ctx context.Context, q db.Querier, id *int64) error {
	if id == nil {
		return nil
	}
	ok, err := exists(ctx, q, `SELECT 1 FROM members WHERE id = ?`, *id)
	if err != nil {
		return err
	}
	if !ok {
		return apperr.BadRequest("bad_member", "成员不存在")
	}
	return nil
}

// ComponentPatch 里为 nil 的字段不改；负责人和拉取间隔可以被清空，所以各带一个 Set 标记。
// 名字跟随网易侧，不能在这里改；组件也没有启用、停用之分。
type ComponentPatch struct {
	Notes       *string
	SetOwner    bool
	Owner       *int64
	SetInterval bool
	Interval    *int64
}

// UpdateComponent 按 p 修改组件的负责人、拉取间隔和备注。读和写在同一个事务里，两个管理员同时改
// 同一组件的不同字段也不会互相覆盖。审计详情只列 p 里带了的字段，target 是组件 ID。带了的字段和现在的值全都
// 一样（或者什么都没带）时什么都不写：不改 updated_at，不记审计，照样返回组件。
func (s *Store) UpdateComponent(ctx context.Context, id int64, p ComponentPatch) (*Component, error) {
	var c *Component
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		c, err = scanComponent(tx.QueryRowContext(ctx, `SELECT `+componentColumns+` FROM components WHERE id = ?`, id))
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.NotFound("组件")
		}
		if err != nil {
			return err
		}
		if c.Platforms, err = s.queryListingsIn(ctx, tx, ` AND l.component_id = ?`, id); err != nil {
			return err
		}
		before := *c
		changes := map[string]any{}
		if p.Notes != nil {
			notes, err := cleanNotes(*p.Notes)
			if err != nil {
				return err
			}
			c.Notes = notes.String
			changes["notes"] = c.Notes
		}
		if p.SetOwner {
			if err := s.checkMemberExists(ctx, tx, p.Owner); err != nil {
				return err
			}
			c.OwnerMemberID = p.Owner
			changes["owner_member_id"] = c.OwnerMemberID
		}
		if p.SetInterval {
			if err := checkInterval(p.Interval); err != nil {
				return err
			}
			c.SyncIntervalMinutes = p.Interval
			changes["sync_interval_minutes"] = c.SyncIntervalMinutes
		}
		if c.Notes == before.Notes && sameInt(c.OwnerMemberID, before.OwnerMemberID) &&
			sameInt(c.SyncIntervalMinutes, before.SyncIntervalMinutes) {
			return nil // 什么都没变
		}
		// 不写 name：名字归镜像管，这里写回读到的旧名字会冲掉同时发生的改名。
		_, err = tx.ExecContext(ctx,
			`UPDATE components SET owner_member_id = ?, sync_interval_minutes = ?, notes = NULLIF(?, ''), updated_at = ?
			 WHERE id = ?`,
			nullInt(c.OwnerMemberID), nullInt(c.SyncIntervalMinutes), c.Notes, s.now(), id)
		if err != nil {
			return err
		}
		return s.audit(ctx, tx, "items.updated", componentTarget(id), changes)
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}
