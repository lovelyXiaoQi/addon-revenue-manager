package flow

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"arris/internal/netease"
)

// 有结果要等的账号，作品列表加快刷新（负责人 2026-12-10 定："加快到 5 分钟"）。网易出审核、自测的结果只体现在作品列表的状态上
// （没有单独的审核记录接口，见 netease.ItemStatusPreparing 一带），平台要靠刷新作品列表才知道；按拉取计划的间隔（真机 60 分钟）
// 刷，机审一分钟就驳回的结果要等上近一个小时，「审核未通过」的通知跟着晚。
//
// 一个账号满足下面任一条时按 ListingsFastEvery 刷新（不看拉取计划里的间隔，也不受它最少 10 分钟的限制）；都不满足时照拉取计划：
//
//   - 它名下还在作品列表里的上架项有在等网易出结果的：审核准备中（preparing）、审核中（reviewing）、自测准备中（self_test_prepare）。
//     自测中（self_test）不算：它能长期停在那里，没有结果要等（真机上两个账号各有几件常年自测中的）；
//   - ListingsFastWindow 之内刚提审 / 申请自测过：平台自己发出、网易接受了（或结果不明）的提审、自测操作（work_operations），或者
//     镜像到的 apply_review_time 在这之内（在网易网页上提审的也算——刷新看到之后，到那个时刻满一小时之前保持加快）。
//
// 失败的退避、账号正忙就跳过、人工刷新让定时那一路重新计时，这些照旧（见 listingsDue）：加快只缩短成功之后的间隔。
const (
	// ListingsFastEvery 是加快时的刷新间隔。
	ListingsFastEvery = 5 * time.Minute
	// ListingsFastWindow：提审、申请自测之后这么久之内都算"刚提审过"。
	ListingsFastWindow = time.Hour
	// listingsFastSlack：加快时提前这么多就算到时候。上次刷新的时刻记的是刷新结束的时候，比定时任务那一轮开始晚几秒；定时任务
	// 一分钟一轮，按整 5 分钟比，实际就成了 6 分钟一次。
	listingsFastSlack = 30 * time.Second
)

// awaitingStatuses 是"在等网易出结果"的作品状态（见文件开头）。
var awaitingStatuses = []string{netease.ItemStatusPreparing, netease.ItemStatusReviewing, netease.ItemStatusSelfTestPrepare}

// 平台自己发的作品操作里算"提审、申请自测"的种类（同 works.KindApplyReview、works.KindSelfTest；works 引用本包，这里只能写字面）。
var applyKinds = []string{netease.WorkApplyReview, "self_test"}

// ListingsFast 是一个此刻作品列表加快刷新的账号和原因（见文件开头）。
type ListingsFast struct {
	AccountID int64
	// Awaiting 是它名下在等网易出结果的上架项件数。
	Awaiting int
	// RecentOperation：ListingsFastWindow 之内平台自己发过提审、申请自测（网易接受了或结果不明）。
	RecentOperation bool
	// RecentApplyReview：镜像到的 apply_review_time 在 ListingsFastWindow 之内（在网易网页上提审的也算）。
	RecentApplyReview bool
	// Until：只因刚提审、申请自测而加快时，加快到什么时候（Unix 秒）；有在等结果的上架项时为 0（等到结果出来）。
	Until int64
}

// ListingsFastAt 是 now 时刻作品列表要加快刷新的账号（见文件开头），键是账号。只看启用中的账号；停用的不刷新，也就不列。
func (s *Store) ListingsFastAt(ctx context.Context, now time.Time) (map[int64]ListingsFast, error) {
	out := map[int64]ListingsFast{}
	get := func(id int64) ListingsFast {
		f := out[id]
		f.AccountID = id
		return f
	}
	// 在等结果的。
	statusArgs, statusMarks := inArgs(awaitingStatuses)
	rows, err := s.DB.QueryContext(ctx, `SELECT l.account_id, COUNT(*) FROM listings l JOIN netease_accounts a ON a.id = l.account_id
		WHERE a.is_active = 1 AND l.missing_since IS NULL AND l.status IN (`+statusMarks+`) GROUP BY l.account_id`, statusArgs...)
	if err != nil {
		return nil, err
	}
	if err := scanEach(rows, func(r *sql.Rows) error {
		var id int64
		var n int
		if err := r.Scan(&id, &n); err != nil {
			return err
		}
		f := get(id)
		f.Awaiting = n
		out[id] = f
		return nil
	}); err != nil {
		return nil, err
	}
	since := now.Add(-ListingsFastWindow).Unix()
	until := func(f *ListingsFast, at int64) {
		if end := at + int64(ListingsFastWindow/time.Second); end > f.Until {
			f.Until = end
		}
	}
	// 平台自己发的提审、申请自测：网易接受了（done）或者结果不明（unknown：多半也生效了，等列表告诉我们）。按发出的时刻算。
	kindArgs, kindMarks := inArgs(applyKinds)
	rows, err = s.DB.QueryContext(ctx, `SELECT w.account_id, MAX(w.written_at) FROM work_operations w JOIN netease_accounts a ON a.id = w.account_id
		WHERE a.is_active = 1 AND w.kind IN (`+kindMarks+`) AND w.state IN ('done', 'unknown') AND w.written_at >= ?
		GROUP BY w.account_id`, append(kindArgs, since)...)
	if err != nil {
		return nil, err
	}
	if err := scanEach(rows, func(r *sql.Rows) error {
		var id, at int64
		if err := r.Scan(&id, &at); err != nil {
			return err
		}
		f := get(id)
		f.RecentOperation = true
		until(&f, at)
		out[id] = f
		return nil
	}); err != nil {
		return nil, err
	}
	// 镜像到的 apply_review_time（网易给的原文，形如 2026-12-08T18:12:47.203000+00:00；认不出的不算）。
	rows, err = s.DB.QueryContext(ctx, `SELECT l.account_id, l.apply_review_time FROM listings l JOIN netease_accounts a ON a.id = l.account_id
		WHERE a.is_active = 1 AND l.missing_since IS NULL AND COALESCE(l.apply_review_time, '') <> ''`)
	if err != nil {
		return nil, err
	}
	if err := scanEach(rows, func(r *sql.Rows) error {
		var id int64
		var raw string
		if err := r.Scan(&id, &raw); err != nil {
			return err
		}
		t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw))
		if err != nil || t.Unix() < since {
			return nil
		}
		f := get(id)
		f.RecentApplyReview = true
		until(&f, min(t.Unix(), now.Unix())) // 网易的钟比我们快时按现在算，不让它把加快拖得更久
		out[id] = f
		return nil
	}); err != nil {
		return nil, err
	}
	for id, f := range out {
		if f.Awaiting > 0 {
			f.Until = 0
			out[id] = f
		}
	}
	return out, nil
}

func inArgs(values []string) ([]any, string) {
	args := make([]any, len(values))
	for i, v := range values {
		args[i] = v
	}
	return args, strings.TrimSuffix(strings.Repeat("?, ", len(values)), ", ")
}

func scanEach(rows *sql.Rows, fn func(*sql.Rows) error) error {
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
