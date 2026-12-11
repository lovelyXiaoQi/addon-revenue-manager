package catalog

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/db"
)

// ShareEntry 是一个成员在一组分成比例里的份额。
type ShareEntry struct {
	MemberID   int64
	MemberName string
	RatioBps   int
}

// ShareSet 是一个组件从 EffectiveFrom 起生效的一组分成比例，直到同组件的下一组开始。
type ShareSet struct {
	ID            int64
	ComponentID   int64
	EffectiveFrom bjtime.Day
	Note          string
	CreatedAt     int64
	CreatedBy     *int64
	// CreatedByDeleted：设置人的账号已删除（CreatedBy 随之为 nil）；CreatedBy 为 nil 而它为假是没记设置人（系统设置、旧数据，或者
	// 0027 之前删掉的账号）。
	CreatedByDeleted bool
	Entries          []ShareEntry
}

// ShareInput 是设置比例时的一行。
type ShareInput struct {
	MemberID int64
	RatioBps int
}

// SetShares 给组件设置一组从 effectiveFrom 起生效的分成比例。
// 同一天已经有一组时直接替换（当天改错了重设，不该留下一条当天作废的历史）。
// 规则：每个成员只能出现一次，合计必须正好 100%。
// 审计动作是 items.ratios_set，target 是组件 ID，详情带生效日期和各成员的比例。
func (s *Store) SetShares(ctx context.Context, componentID int64, effectiveFrom bjtime.Day, entries []ShareInput, note string, by *int64) (*ShareSet, error) {
	if _, err := bjtime.Parse(string(effectiveFrom)); err != nil {
		return nil, apperr.BadRequest("bad_date", "生效日期格式应为 YYYY-MM-DD")
	}
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > 200 {
		return nil, apperr.BadRequest("bad_notes", "说明不能超过 200 个字符")
	}
	if len(entries) == 0 || len(entries) > 50 {
		return nil, apperr.BadRequest("bad_ratios", "至少要有一位成员参与分成")
	}
	seen := make(map[int64]bool, len(entries))
	total := 0
	for _, e := range entries {
		if seen[e.MemberID] {
			return nil, apperr.BadRequest("bad_ratios", "同一个成员只能出现一次")
		}
		seen[e.MemberID] = true
		if e.RatioBps <= 0 || e.RatioBps > 10000 {
			return nil, apperr.BadRequest("bad_ratios", "每位成员的比例应大于 0 且不超过 100%")
		}
		total += e.RatioBps
	}
	if total != 10000 {
		return nil, apperr.BadRequest("bad_ratios", "分成比例合计必须是 100%")
	}

	var setID int64
	var set *ShareSet
	now := s.now()
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		ok, err := exists(ctx, tx, `SELECT 1 FROM components WHERE id = ?`, componentID)
		if err != nil {
			return err
		}
		if !ok {
			return apperr.NotFound("组件")
		}
		for _, e := range entries {
			ok, err := exists(ctx, tx, `SELECT 1 FROM members WHERE id = ?`, e.MemberID)
			if err != nil {
				return err
			}
			if !ok {
				return apperr.BadRequest("bad_ratios", "成员不存在")
			}
		}
		deleted, err := tx.ExecContext(ctx,
			`DELETE FROM share_sets WHERE component_id = ? AND effective_from = ?`, componentID, string(effectiveFrom))
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO share_sets (component_id, effective_from, note, created_at, created_by) VALUES (?, ?, NULLIF(?, ''), ?, ?)`,
			componentID, string(effectiveFrom), note, now, nullInt(by))
		if err != nil {
			return err
		}
		setID, _ = res.LastInsertId()
		ratios := make([]map[string]any, 0, len(entries))
		for _, e := range entries {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO share_entries (set_id, member_id, ratio_bps) VALUES (?, ?, ?)`, setID, e.MemberID, e.RatioBps); err != nil {
				return err
			}
			ratios = append(ratios, ratioDetail(e.MemberID, e.RatioBps))
		}
		detail := map[string]any{"effective_from": string(effectiveFrom), "ratios": ratios}
		if note != "" {
			detail["note"] = note
		}
		if n, _ := deleted.RowsAffected(); n > 0 {
			detail["replaced"] = true // 替换了同一天已有的那一组
		}
		if err := s.audit(ctx, tx, "items.ratios_set", componentTarget(componentID), detail); err != nil {
			return err
		}
		// 在同一个事务里读回：提交以后再读，可能已经被同一天的另一次设置替换掉，写成功了却回答 404。
		set, err = s.getShareSet(ctx, tx, setID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return set, nil
}

const shareSetColumns = `id, component_id, effective_from, COALESCE(note, ''), created_at, created_by, created_by_deleted`

func scanShareSet(row interface{ Scan(...any) error }) (*ShareSet, error) {
	var set ShareSet
	var from string
	var by sql.NullInt64
	if err := row.Scan(&set.ID, &set.ComponentID, &from, &set.Note, &set.CreatedAt, &by, &set.CreatedByDeleted); err != nil {
		return nil, err
	}
	set.EffectiveFrom, set.CreatedBy = bjtime.Day(from), ptrInt(by)
	return &set, nil
}

func loadEntries(ctx context.Context, q db.Querier, setID int64) ([]ShareEntry, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT e.member_id, m.name, e.ratio_bps FROM share_entries e JOIN members m ON m.id = e.member_id
		 WHERE e.set_id = ? ORDER BY e.member_id`, setID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ShareEntry
	for rows.Next() {
		var e ShareEntry
		if err := rows.Scan(&e.MemberID, &e.MemberName, &e.RatioBps); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) getShareSet(ctx context.Context, q db.Querier, setID int64) (*ShareSet, error) {
	set, err := scanShareSet(q.QueryRowContext(ctx, `SELECT `+shareSetColumns+` FROM share_sets WHERE id = ?`, setID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apperr.NotFound("分成比例")
	}
	if err != nil {
		return nil, err
	}
	if set.Entries, err = loadEntries(ctx, q, set.ID); err != nil {
		return nil, err
	}
	return set, nil
}

// ShareHistory 返回组件的全部分成比例，最新生效的在前。
func (s *Store) ShareHistory(ctx context.Context, componentID int64) ([]ShareSet, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+shareSetColumns+` FROM share_sets WHERE component_id = ? ORDER BY effective_from DESC`, componentID)
	if err != nil {
		return nil, err
	}
	var sets []ShareSet
	for rows.Next() {
		set, err := scanShareSet(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		sets = append(sets, *set)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range sets {
		if sets[i].Entries, err = loadEntries(ctx, s.DB, sets[i].ID); err != nil {
			return nil, err
		}
	}
	return sets, nil
}

// SharesOn 返回组件在某一天生效的那组比例；那天之前从没设置过则返回 nil。
func (s *Store) SharesOn(ctx context.Context, q db.Querier, componentID int64, day bjtime.Day) (*ShareSet, error) {
	set, err := scanShareSet(q.QueryRowContext(ctx,
		`SELECT `+shareSetColumns+` FROM share_sets WHERE component_id = ? AND effective_from <= ?
		 ORDER BY effective_from DESC LIMIT 1`, componentID, string(day)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if set.Entries, err = loadEntries(ctx, q, set.ID); err != nil {
		return nil, err
	}
	return set, nil
}

// AllSharesOn 一次取出所有组件在某一天生效的比例，键是组件 ID。没设置过比例的组件不在结果里。
func (s *Store) AllSharesOn(ctx context.Context, q db.Querier, day bjtime.Day) (map[int64]*ShareSet, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT s.id, s.component_id, s.effective_from, COALESCE(s.note, ''), s.created_at, s.created_by, s.created_by_deleted,
		        e.member_id, m.name, e.ratio_bps
		 FROM share_sets s
		 JOIN share_entries e ON e.set_id = s.id
		 JOIN members m ON m.id = e.member_id
		 WHERE s.effective_from = (
		     SELECT MAX(s2.effective_from) FROM share_sets s2
		     WHERE s2.component_id = s.component_id AND s2.effective_from <= ?)
		 ORDER BY s.component_id, e.member_id`, string(day))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]*ShareSet)
	for rows.Next() {
		var set ShareSet
		var from string
		var by sql.NullInt64
		var e ShareEntry
		if err := rows.Scan(&set.ID, &set.ComponentID, &from, &set.Note, &set.CreatedAt, &by, &set.CreatedByDeleted,
			&e.MemberID, &e.MemberName, &e.RatioBps); err != nil {
			return nil, err
		}
		existing, ok := out[set.ComponentID]
		if !ok {
			set.EffectiveFrom, set.CreatedBy = bjtime.Day(from), ptrInt(by)
			existing = &set
			out[set.ComponentID] = existing
		}
		existing.Entries = append(existing.Entries, e)
	}
	return out, rows.Err()
}

// ShareCreatorNames 返回这些分成比例（setIDs）的设置人现在的显示名，键是比例的 ID。只读，一次查询。
// 没记设置人的（系统设置、旧数据）、设置人的账号已经不在了的，不在结果里。setIDs 为空时返回空。
func (s *Store) ShareCreatorNames(ctx context.Context, setIDs []int64) (map[int64]string, error) {
	out := make(map[int64]string)
	if len(setIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(setIDs))
	for i, id := range setIDs {
		args[i] = id
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT s.id, u.display_name FROM share_sets s JOIN users u ON u.id = s.created_by
		 WHERE s.id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(setIDs)), ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

// DeleteShareSet 删除一组比例（例如录错了生效日期）。已经结算过的结算期不受影响，那里存的是当时的快照。
// 审计动作是 items.ratios_deleted，target 是组件 ID；比例本身没了，详情留下被删的内容。
func (s *Store) DeleteShareSet(ctx context.Context, componentID, setID int64) error {
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		set, err := scanShareSet(tx.QueryRowContext(ctx,
			`SELECT `+shareSetColumns+` FROM share_sets WHERE id = ? AND component_id = ?`, setID, componentID))
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.NotFound("分成比例")
		}
		if err != nil {
			return err
		}
		entries, err := loadEntries(ctx, tx, setID)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM share_sets WHERE id = ? AND component_id = ?`, setID, componentID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return apperr.NotFound("分成比例")
		}
		ratios := make([]map[string]any, 0, len(entries))
		for _, e := range entries {
			ratios = append(ratios, ratioDetail(e.MemberID, e.RatioBps))
		}
		detail := map[string]any{"set_id": setID, "effective_from": string(set.EffectiveFrom), "ratios": ratios}
		if set.Note != "" {
			detail["note"] = set.Note
		}
		return s.audit(ctx, tx, "items.ratios_deleted", componentTarget(componentID), detail)
	})
}

// VisibleComponentIDs 返回只有"看自己的"权限（income.view.own）的账号能看到哪些组件的流水：
// 绑定的成员当前有分成的、由该成员负责的，以及单独授权给这个账号的。
func (s *Store) VisibleComponentIDs(ctx context.Context, userID int64, memberID *int64, today bjtime.Day) (map[int64]bool, error) {
	return s.VisibleComponentIDsIn(ctx, s.DB, userID, memberID, today)
}

// VisibleComponentIDsIn 同 VisibleComponentIDs，在 q（例如调用方的只读事务）里查。
func (s *Store) VisibleComponentIDsIn(ctx context.Context, q db.Querier, userID int64, memberID *int64, today bjtime.Day) (map[int64]bool, error) {
	out := make(map[int64]bool)
	collect := func(query string, args ...any) error {
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out[id] = true
		}
		return rows.Err()
	}
	if err := collect(`SELECT component_id FROM user_components WHERE user_id = ?`, userID); err != nil {
		return nil, err
	}
	if memberID != nil {
		if err := collect(`SELECT id FROM components WHERE owner_member_id = ?`, *memberID); err != nil {
			return nil, err
		}
		err := collect(
			`SELECT s.component_id FROM share_sets s JOIN share_entries e ON e.set_id = s.id
			 WHERE e.member_id = ? AND s.effective_from = (
			     SELECT MAX(s2.effective_from) FROM share_sets s2
			     WHERE s2.component_id = s.component_id AND s2.effective_from <= ?)`,
			*memberID, string(today))
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
