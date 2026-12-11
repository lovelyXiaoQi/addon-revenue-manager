package submissions

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"arris/internal/apperr"
	"arris/internal/db"
)

// View 是一份提交给某个人看的样子：内容、文件、他能做的操作、提交审批还差的。
type View struct {
	Detail
	Can      Can
	Blockers []string
	// BlockerDetails 是 blockers 每个代号的一句话（见 BlockerDetails）。
	BlockerDetails map[string]string
	// Used 是这份提交现有文件的合计字节数（不含进行中的上传）。
	Used int64
	// Send 是发往网易的状态（send.go）；没发过时为 nil。
	Send *SendView
}

func (s *Store) view(sub *Submission, files []File, a Actor, revs []int64) *View {
	v := &View{Detail: Detail{Submission: *sub, Files: files}, Can: can(a, sub, revs), Blockers: []string{}}
	if v.Files == nil {
		v.Files = []File{}
	}
	if editable(sub.State) {
		// 按配置、现状的那几条由 withConfigBlockers 在读完之后补上
		v.Blockers, v.BlockerDetails = blockersOf(problems(sub, files, checkRules{}))
	}
	for _, f := range files {
		if f.Live() {
			v.Used += f.Size
		}
	}
	return v
}

// Get 读一份提交给 a 看；看不到的和不存在的一样 404。
func (s *Store) Get(ctx context.Context, a Actor, id int64) (*View, error) {
	var out *View
	err := db.ReadTx(ctx, s.DB, func(tx *sql.Tx) error {
		sub, err := load(ctx, tx, id)
		if err != nil {
			return err
		}
		if !a.sees(sub.CreatedBy) {
			return errNotFound()
		}
		files, err := filesOf(ctx, tx, id)
		if err != nil {
			return err
		}
		revs, err := reviewers(ctx, tx)
		if err != nil {
			return err
		}
		out = s.view(sub, files[id], a, revs)
		return s.withSends(ctx, tx, []*View{out}, a)
	})
	if err != nil {
		return nil, err
	}
	if err := s.withConfigBlockers(ctx, []*View{out}); err != nil {
		return nil, err
	}
	return out, nil
}

// withConfigBlockers 按此刻的配置和网易现状给草稿、已退回的提交补上 blockers 里要看配置、现状的那几条（见 Blockers）。在读
// 事务之外做：配置走各自来源的连接。同一个账号、平台的配置只读一次，现状一次查完。
func (s *Store) withConfigBlockers(ctx context.Context, views []*View) error {
	b := s.newRuleBuilder()
	subs := make([]*Submission, 0, len(views))
	for _, v := range views {
		subs = append(subs, &v.Submission)
	}
	if err := b.preload(ctx, subs); err != nil {
		return err
	}
	for _, v := range views {
		sub := &v.Submission
		if !editable(sub.State) {
			continue
		}
		rules, err := b.rules(ctx, sub)
		if err != nil {
			return err
		}
		v.Blockers, v.BlockerDetails = blockersOf(problems(sub, v.Files, rules))
	}
	return nil
}

// ListFilter 是列表的筛选和翻页。
type ListFilter struct {
	State    string // 只看这个状态；空串不筛
	Mine     bool   // 只看自己建的（能看全部的人也可以只看自己的）
	BeforeID int64  // 翻页：只取编号比它小的；0 从最新的开始
	Limit    int    // 1–MaxListLimit，0 是 MaxListLimit
}

// Page 是一页提交。NextBeforeID 不为 nil 时还有更早的。
type Page struct {
	Items        []*View
	NextBeforeID *int64
}

// List 按编号从新到旧列出 a 能看的提交：有 uploads.view.all 或 uploads.review 的看全部，只有 uploads.view.own（或
// uploads.submit）的看自己建的。
func (s *Store) List(ctx context.Context, a Actor, f ListFilter) (*Page, error) {
	limit := f.Limit
	if limit == 0 {
		limit = MaxListLimit
	}
	if limit < 1 || limit > MaxListLimit {
		return nil, apperr.BadRequest("invalid_input", fmt.Sprintf("每页条数应在 1–%d 之间", MaxListLimit))
	}
	var where []string
	var args []any
	if f.State != "" {
		where = append(where, "s.state = ?")
		args = append(args, f.State)
	}
	if f.Mine || !a.seesAll() {
		if !a.ViewOwn && !a.Submit && !a.seesAll() {
			return &Page{Items: []*View{}}, nil
		}
		where = append(where, "s.created_by = ?")
		args = append(args, a.UserID)
	}
	if f.BeforeID > 0 {
		where = append(where, "s.id < ?")
		args = append(args, f.BeforeID)
	}
	query := `SELECT ` + submissionColumns + submissionFrom
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY s.id DESC LIMIT ?"
	args = append(args, limit+1)
	page := &Page{Items: []*View{}}
	err := db.ReadTx(ctx, s.DB, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		var subs []*Submission
		for rows.Next() {
			sub, err := scanSubmission(rows)
			if err != nil {
				rows.Close()
				return err
			}
			subs = append(subs, sub)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(subs) > limit {
			subs = subs[:limit]
			next := subs[limit-1].ID
			page.NextBeforeID = &next
		}
		ids := make([]int64, len(subs))
		for i, sub := range subs {
			ids[i] = sub.ID
		}
		files, err := filesOf(ctx, tx, ids...)
		if err != nil {
			return err
		}
		revs, err := reviewers(ctx, tx)
		if err != nil {
			return err
		}
		for _, sub := range subs {
			page.Items = append(page.Items, s.view(sub, files[sub.ID], a, revs))
		}
		return s.withSends(ctx, tx, page.Items, a)
	})
	if err != nil {
		return nil, err
	}
	if err := s.withConfigBlockers(ctx, page.Items); err != nil {
		return nil, err
	}
	return page, nil
}

// Options 是建草稿时能选的：启用中的网易账号，各账号各平台里 a 能更新的上架项。
type Options struct {
	Accounts []OptionAccount
	Listings []OptionListing
}

// OptionAccount 是一个启用中的网易账号。
type OptionAccount struct {
	ID    int64
	Label string
}

// OptionListing 是一个能更新的上架项。HasOpenSubmission：它已经有一份没结束的提交（再建会 409 submission_open）；
// OpenSubmissionID 是那一份的编号，只在这个人看得到那份提交时给，否则为 nil（评审 L5：不给出看不到的提交的编号）。
type OptionListing struct {
	ListingID         int64
	AccountID         int64
	Platform          string
	ComponentID       int64
	ComponentName     string
	ItemID            string
	Status            string
	HasOpenSubmission bool
	OpenSubmissionID  *int64
}

// Options 列出建草稿时能选的账号和上架项（按平台里账号的顺序、组件、手机版在前）。已经从网易作品列表里消失的上架项不列。
func (s *Store) Options(ctx context.Context, a Actor) (*Options, error) {
	out := &Options{Accounts: []OptionAccount{}, Listings: []OptionListing{}}
	err := db.ReadTx(ctx, s.DB, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id, label FROM netease_accounts WHERE is_active = 1 ORDER BY sort_order, id`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var acc OptionAccount
			if err := rows.Scan(&acc.ID, &acc.Label); err != nil {
				rows.Close()
				return err
			}
			out.Accounts = append(out.Accounts, acc)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.QueryContext(ctx, `SELECT l.id, l.account_id, l.platform, l.component_id, c.name, l.item_id, COALESCE(l.status, ''),
				s.id, s.created_by
			FROM listings l LEFT JOIN submissions s ON s.listing_id = l.id AND s.ended_at IS NULL JOIN components c ON c.id = l.component_id JOIN netease_accounts a ON a.id = l.account_id
			WHERE a.is_active = 1 AND l.missing_since IS NULL
			ORDER BY a.sort_order, a.id, c.id, CASE l.platform WHEN 'pe' THEN 0 ELSE 1 END`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var o OptionListing
			var open, openBy sql.NullInt64
			if err := rows.Scan(&o.ListingID, &o.AccountID, &o.Platform, &o.ComponentID, &o.ComponentName, &o.ItemID, &o.Status,
				&open, &openBy); err != nil {
				return err
			}
			o.HasOpenSubmission = open.Valid
			if open.Valid && a.sees(ptr(openBy)) {
				o.OpenSubmissionID = ptr(open)
			}
			if a.mayUpdate(o.ComponentID) {
				out.Listings = append(out.Listings, o)
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CountPending 是待审批的提交有几份（总览的待处理事项：给有 uploads.review 的人）。
func CountPending(ctx context.Context, q db.Querier) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM submissions WHERE state = 'pending'`).Scan(&n)
	return n, err
}

// CountReturned 是 userID 建的、被退回的提交有几份（总览的待处理事项：给提交人）。
func CountReturned(ctx context.Context, q db.Querier, userID int64) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM submissions WHERE state = 'returned' AND created_by = ?`, userID).Scan(&n)
	return n, err
}
