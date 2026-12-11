// Package flow 保存按天汇总的流水，并按拉取计划定时从网易同步。
//
// 只存"组件 × 平台 × 北京日期"的汇总数字（组件在某个平台上的那一行是 listing，按 listing_id 记），
// 不保存玩家 ID 和订单号。每次拉取都是把一段日期整段重算后替换，所以重复拉取、回补都是幂等的。
package flow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/db"
)

// Totals 是一段时间内付费钻石订单的汇总。Gross 含已退款的，Net = Gross − Refund。
type Totals struct {
	OrderCount     int64
	RefundCount    int64
	GrossDiamonds  int64
	RefundDiamonds int64
	NetDiamonds    int64
}

func (t Totals) Add(o Totals) Totals {
	return Totals{
		OrderCount:     t.OrderCount + o.OrderCount,
		RefundCount:    t.RefundCount + o.RefundCount,
		GrossDiamonds:  t.GrossDiamonds + o.GrossDiamonds,
		RefundDiamonds: t.RefundDiamonds + o.RefundDiamonds,
		NetDiamonds:    t.NetDiamonds + o.NetDiamonds,
	}
}

type Store struct {
	DB  *sql.DB
	Now func() time.Time
	// Audit 是审计回调（见 AuditFunc），可选：nil 时不记审计。正式运行时由 cmd/arris 接上 HTTP 层的实现。
	Audit AuditFunc
}

func NewStore(conn *sql.DB) *Store {
	return &Store{DB: conn, Now: time.Now}
}

// SaveRange 用新拉到的数据替换某个组件在某个平台（listingID）[from, to] 这段日期的流水。
// 这段日期里没有订单的日子也写一行 0，这样"拉过、确实是 0"和"没拉过"能区分开。fetched_at 记现在（当作这一刻取的数）。
// 它不做订单数变少的检查、不记争议，调度器保存从网易拉回来的数据用 saveFetched。有订单的，给上架项记上"曾经上架过"。
func (s *Store) SaveRange(ctx context.Context, listingID int64, from, to bjtime.Day, days map[bjtime.Day]Totals) error {
	if from > to {
		return errors.New("flow: 日期区间颠倒")
	}
	now := s.Now().Unix()
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		if err := saveRangeTx(ctx, tx, listingID, from, to, days, now); err != nil {
			return err
		}
		return markSold(ctx, tx, listingID, days)
	})
}

// markSold：这批流水里有订单的，给上架项记上"曾经上架过"（listings.ever_listed，见 catalog.NeverListedWith）——卖过的
// 作品，网易以后把上架时间清空也不能再算从未上架。
func markSold(ctx context.Context, tx *sql.Tx, listingID int64, days map[bjtime.Day]Totals) error {
	for _, t := range days {
		if t.OrderCount > 0 {
			_, err := tx.ExecContext(ctx, `UPDATE listings SET ever_listed = 1 WHERE id = ? AND ever_listed = 0`, listingID)
			return err
		}
	}
	return nil
}

// saveRangeTx 整段替换 [from, to] 的流水，fetched_at、seen_since 记 fetchedAt（取数开始的时刻，见 CompleteDay）。
func saveRangeTx(ctx context.Context, tx *sql.Tx, listingID int64, from, to bjtime.Day, days map[bjtime.Day]Totals, fetchedAt int64) error {
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM flow_daily WHERE listing_id = ? AND day >= ? AND day <= ?`,
		listingID, string(from), string(to)); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO flow_daily (listing_id, day, order_count, refund_count, gross_diamonds, refund_diamonds, net_diamonds, fetched_at,
		                         seen_since)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, day := range bjtime.Range(from, to) {
		t := days[day]
		if _, err := stmt.ExecContext(ctx, listingID, string(day),
			t.OrderCount, t.RefundCount, t.GrossDiamonds, t.RefundDiamonds, t.NetDiamonds, fetchedAt, fetchedAt); err != nil {
			return err
		}
	}
	return nil
}

// SumByListing 返回 [from, to] 内每个"组件 × 平台"（键是 listing ID）的合计。没有任何流水行的不在结果里。
func (s *Store) SumByListing(ctx context.Context, q db.Querier, from, to bjtime.Day) (map[int64]Totals, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT listing_id, SUM(order_count), SUM(refund_count), SUM(gross_diamonds), SUM(refund_diamonds), SUM(net_diamonds)
		 FROM flow_daily WHERE day >= ? AND day <= ? GROUP BY listing_id`, string(from), string(to))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]Totals)
	for rows.Next() {
		var id int64
		var t Totals
		if err := rows.Scan(&id, &t.OrderCount, &t.RefundCount, &t.GrossDiamonds, &t.RefundDiamonds, &t.NetDiamonds); err != nil {
			return nil, err
		}
		out[id] = t
	}
	return out, rows.Err()
}

// DayPoint 是每日序列里的一个点。
type DayPoint struct {
	Day bjtime.Day
	Totals
}

// Daily 返回 [from, to] 内每一天的合计（按给定的 listing 求和），没有数据的日子补 0。
// 一个组件两个平台合计就传它两个平台的 listing ID，只看一个平台就只传那一个。
// listingIDs 为空时返回全 0 的序列；想要全部组件请显式传入它们的 listing ID。
func (s *Store) Daily(ctx context.Context, listingIDs []int64, from, to bjtime.Day) ([]DayPoint, error) {
	byDay := make(map[bjtime.Day]Totals)
	if len(listingIDs) > 0 {
		args := make([]any, 0, len(listingIDs)+2)
		args = append(args, string(from), string(to))
		for _, id := range listingIDs {
			args = append(args, id)
		}
		rows, err := s.DB.QueryContext(ctx,
			`SELECT day, SUM(order_count), SUM(refund_count), SUM(gross_diamonds), SUM(refund_diamonds), SUM(net_diamonds)
			 FROM flow_daily WHERE day >= ? AND day <= ? AND listing_id IN (`+placeholders(len(listingIDs))+`)
			 GROUP BY day`, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var day string
			var t Totals
			if err := rows.Scan(&day, &t.OrderCount, &t.RefundCount, &t.GrossDiamonds, &t.RefundDiamonds, &t.NetDiamonds); err != nil {
				return nil, err
			}
			byDay[bjtime.Day(day)] = t
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	days := bjtime.Range(from, to)
	out := make([]DayPoint, len(days))
	for i, d := range days {
		out[i] = DayPoint{Day: d, Totals: byDay[d]}
	}
	return out, nil
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// ───────────────────────── 拉取状态 ─────────────────────────

// State 是一个组件在一个平台上（listing）的拉取状态。
type State struct {
	ListingID     int64
	LastAttemptAt int64 // 0 = 从未
	LastSuccessAt int64
	LastError     string
	// LastErrorCode 是 LastError 的代号（拉取出错时业务错误的 code，如 netease_orders_incomplete、netease_error）；
	// 没有错误、这个错误没有代号（程序错误、流水争议、拉取成功时写着的"几天待核对"）时为空串。
	LastErrorCode string
	Failures      int // 连续失败次数
	NextDueAt     int64
	SyncedFrom    bjtime.Day // 已拉取过的最早日期；空 = 从未拉取
	SyncedTo      bjtime.Day
}

func (s *Store) States(ctx context.Context) (map[int64]State, error) {
	return StatesIn(ctx, s.DB)
}

// StatesIn 同 Store.States，在 q（例如调用方的只读事务）里查。
func StatesIn(ctx context.Context, q db.Querier) (map[int64]State, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT listing_id, COALESCE(last_attempt_at, 0), COALESCE(last_success_at, 0), COALESCE(last_error, ''),
		        COALESCE(last_error_code, ''), failures, COALESCE(next_due_at, 0), COALESCE(synced_from_day, ''),
		        COALESCE(synced_to_day, '')
		 FROM sync_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]State)
	for rows.Next() {
		var st State
		var from, to string
		if err := rows.Scan(&st.ListingID, &st.LastAttemptAt, &st.LastSuccessAt, &st.LastError, &st.LastErrorCode,
			&st.Failures, &st.NextDueAt, &from, &to); err != nil {
			return nil, err
		}
		st.SyncedFrom, st.SyncedTo = bjtime.Day(from), bjtime.Day(to)
		out[st.ListingID] = st
	}
	return out, rows.Err()
}

// markSuccess 记下一次成功的拉取。note 不为空时（还有没裁决的流水争议，见 openDisputeNote）写进"最近的错误"，免得
// 短窗口成功以后看不出还有争议；它不是错误，没有代号（last_error_code 清空）。
func (s *Store) markSuccess(ctx context.Context, listingID int64, from, to bjtime.Day, nextDue int64, note string) error {
	now := s.Now().Unix()
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO sync_state (listing_id, last_attempt_at, last_success_at, last_error, failures, next_due_at, synced_from_day, synced_to_day)
		 VALUES (?, ?, ?, NULLIF(?, ''), 0, ?, ?, ?)
		 ON CONFLICT (listing_id) DO UPDATE SET
		     last_attempt_at = excluded.last_attempt_at,
		     last_success_at = excluded.last_success_at,
		     last_error = excluded.last_error,
		     last_error_code = NULL,
		     failures = 0,
		     next_due_at = excluded.next_due_at,
		     synced_from_day = CASE WHEN synced_from_day IS NULL OR synced_from_day > excluded.synced_from_day
		                            THEN excluded.synced_from_day ELSE synced_from_day END,
		     synced_to_day = CASE WHEN synced_to_day IS NULL OR synced_to_day < excluded.synced_to_day
		                          THEN excluded.synced_to_day ELSE synced_to_day END`,
		listingID, now, now, note, nextDue, string(from), string(to))
	return err
}

// markFailure 记下一次失败的拉取：message 写进"最近的错误"，code 是它的代号（业务错误的 code；没有时为空串，存成 NULL）。
func (s *Store) markFailure(ctx context.Context, listingID int64, message, code string, nextDue func(failures int) int64) error {
	now := s.Now().Unix()
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var failures int
		err := tx.QueryRowContext(ctx, `SELECT failures FROM sync_state WHERE listing_id = ?`, listingID).Scan(&failures)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		failures++
		_, err = tx.ExecContext(ctx,
			`INSERT INTO sync_state (listing_id, last_attempt_at, last_error, last_error_code, failures, next_due_at)
			 VALUES (?, ?, ?, NULLIF(?, ''), ?, ?)
			 ON CONFLICT (listing_id) DO UPDATE SET
			     last_attempt_at = excluded.last_attempt_at,
			     last_error = excluded.last_error,
			     last_error_code = excluded.last_error_code,
			     failures = excluded.failures,
			     next_due_at = excluded.next_due_at`,
			listingID, now, message, code, failures, nextDue(failures))
		return err
	})
}

// clearUnlisted 清掉按从未上架处理的"组件 × 平台"（NeverListedUnsoldSQL）攒下的拉取状态：连续失败次数、最近的错误、
// 下次到期。它们不再拉取（见 Syncer.loadTargets）——以前也拉，攒下的失败只会让人以为拉取出了问题。库里有过订单的照拉，
// 失败照记，不清。最近一次尝试、成功的时间和拉过的
// 范围是历史，不动。下次到期清成 0：一上架，下一轮就拉。已经是干净的不写。
func (s *Store) clearUnlisted(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE sync_state SET failures = 0, last_error = NULL, last_error_code = NULL, next_due_at = 0
		 WHERE (failures != 0 OR last_error IS NOT NULL OR COALESCE(next_due_at, 0) != 0)
		   AND listing_id IN (SELECT l.id FROM listings l WHERE `+NeverListedUnsoldSQL("l")+`)`)
	return err
}

// MakeDue 让一批 listing 在下一轮调度里立刻被拉取（例如账号重新登录之后）。
func (s *Store) MakeDue(ctx context.Context, listingIDs []int64) error {
	for _, id := range listingIDs {
		if _, err := s.DB.ExecContext(ctx,
			`INSERT INTO sync_state (listing_id, next_due_at) VALUES (?, 0)
			 ON CONFLICT (listing_id) DO UPDATE SET next_due_at = 0`, id); err != nil {
			return err
		}
	}
	return nil
}

// ───────────────────────── 拉取计划（全局设置）─────────────────────────

// Settings 是管理员在「拉取计划」里设置的全局参数。单个组件可以另设间隔，见 components.sync_interval_minutes。
type Settings struct {
	Enabled                bool `json:"enabled"`                  // 关掉后只响应手动拉取
	DefaultIntervalMinutes int  `json:"default_interval_minutes"` // 没有单独设置的组件多久拉一次
	BackfillDays           int  `json:"backfill_days"`            // 每日回补重拉最近多少天（修正退款）
	BackfillHour           int  `json:"backfill_hour"`            // 每天几点（北京时间）之后回补
	ListingsRefreshMinutes int  `json:"listings_refresh_minutes"` // 多久刷新一次各账号的作品列表（审核结果、状态变化靠它发现）
	// ListingsRefreshMinutes 对有结果要等的账号不起作用：它们按 ListingsFastEvery 刷新（见 listings_fast.go）。
}

func DefaultSettings() Settings {
	return Settings{
		Enabled:                true,
		DefaultIntervalMinutes: 30,
		BackfillDays:           35, // 覆盖一个完整结算期再多几天
		BackfillHour:           4,
		ListingsRefreshMinutes: 15, // 审核结果靠刷新作品列表发现，一小时一次太慢（负责人 2026-12 定）
	}
}

// Validate 检查各项的范围，按字段的顺序报第一个不对的。错误代号是 "bad_" 加上字段的 JSON 名，界面据此把错误落到
// 对应的框上：bad_default_interval_minutes、bad_backfill_days、bad_backfill_hour、bad_listings_refresh_minutes。
func (st Settings) Validate() error {
	switch {
	case st.DefaultIntervalMinutes < 5 || st.DefaultIntervalMinutes > 24*60:
		return apperr.BadRequest("bad_default_interval_minutes", "默认拉取间隔应在 5 分钟到 24 小时之间")
	case st.BackfillDays < 1 || st.BackfillDays > 120:
		return apperr.BadRequest("bad_backfill_days", "回补天数应在 1 到 120 天之间")
	case st.BackfillHour < 0 || st.BackfillHour > 23:
		return apperr.BadRequest("bad_backfill_hour", "回补时间应为 0 到 23 点")
	case st.ListingsRefreshMinutes < 10 || st.ListingsRefreshMinutes > 24*60:
		return apperr.BadRequest("bad_listings_refresh_minutes", "作品列表刷新间隔应在 10 分钟到 24 小时之间")
	}
	return nil
}

// settingsKey 是拉取计划在 settings 表里的键。每日回补按账号记在 backfilledKey（coverage.go）。
const settingsKey = "sync"

// getSettingIn 在 q（库或调用方的事务）里读一项设置；没有这一项时 ok 为假。
func getSettingIn(ctx context.Context, q db.Querier, key string) (string, bool, error) {
	var value string
	err := q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return value, err == nil, err
}

// putSettingIn 在 q（库或调用方的事务）里写一项设置。
func (s *Store) putSettingIn(ctx context.Context, q db.Querier, key, value string, by *int64) error {
	var user sql.NullInt64
	if by != nil {
		user = sql.NullInt64{Int64: *by, Valid: true}
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO settings (key, value, updated_at, updated_by) VALUES (?, ?, ?, ?)
		 ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
		key, value, s.Now().Unix(), user)
	return err
}

func (s *Store) LoadSettings(ctx context.Context) (Settings, error) {
	return loadSettingsIn(ctx, s.DB)
}

// loadSettingsIn 与 LoadSettings 相同，只是在 q（例如调用方的事务）里读。
func loadSettingsIn(ctx context.Context, q db.Querier) (Settings, error) {
	st := DefaultSettings()
	raw, ok, err := getSettingIn(ctx, q, settingsKey)
	if err != nil || !ok {
		return st, err
	}
	// 以默认值为底解码：以后新增的字段在旧数据里缺失时取默认值。
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return DefaultSettings(), nil
	}
	if st.Validate() != nil {
		return DefaultSettings(), nil
	}
	return st, nil
}

// SaveSettings 保存拉取计划。审计动作是 sync.settings_updated，详情是改了的字段和它们的新值。
// 和现在的完全一样时什么都不写（不改"谁、什么时候改的"），不记审计。
func (s *Store) SaveSettings(ctx context.Context, st Settings, by *int64) error {
	if err := st.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		prev, err := loadSettingsIn(ctx, tx)
		if err != nil {
			return err
		}
		changes := settingsChanges(prev, st)
		if len(changes) == 0 {
			return nil // 和现在的一样：不写，不记审计
		}
		if err := s.putSettingIn(ctx, tx, settingsKey, string(raw), by); err != nil {
			return err
		}
		return s.audit(ctx, tx, "sync.settings_updated", "", changes)
	})
}

// ───────────────────────── 拉取记录 ─────────────────────────

// Run 是一次拉取的记录，给「拉取计划」页看历史用。
type Run struct {
	ID          int64
	Kind        string // schedule / manual / backfill / listings
	AccountID   int64  // 0 = 不限账号
	RequestedBy int64  // 0 = 系统
	// RequestedByName 是发起人现在的显示名；系统发起的、账号已删除的为空串。
	RequestedByName string
	// RequestedByDeleted：发起人的账号已删除（RequestedBy 随之为 0）；RequestedBy 为 0 而它为假是系统发起的（或 0027 之前删掉的账号）。
	RequestedByDeleted bool
	// JobID 是由人发起的拉取所属的后台任务编号（见 WithJob）；定时的、每日回补的为空串。
	JobID      string
	StartedAt  int64
	FinishedAt int64 // 0 = 还在跑
	Total      int
	Succeeded  int
	Failed     int
	Error      string
}

// jobKey 是 ctx 里任务编号的键。
type jobKey struct{}

// WithJob 返回带着后台任务编号 jobID 的 ctx：用它调 Syncer.SyncNow、Syncer.RefreshListings 时，这次写下的拉取记录都记着
// 这个编号（Run.JobID），事后能按任务找到它们（RunsOfJob）。编号由调用方（api 层的后台任务）生成，1–64 个字符。
func WithJob(ctx context.Context, jobID string) context.Context {
	return context.WithValue(ctx, jobKey{}, jobID)
}

// JobOf 返回 ctx 里的任务编号；没有时为空串。
func JobOf(ctx context.Context) string {
	id, _ := ctx.Value(jobKey{}).(string)
	return id
}

func (s *Store) startRun(ctx context.Context, kind string, accountID int64, by *int64) (int64, error) {
	var account, user sql.NullInt64
	if accountID != 0 {
		account = sql.NullInt64{Int64: accountID, Valid: true}
	}
	if by != nil {
		user = sql.NullInt64{Int64: *by, Valid: true}
	}
	var job sql.NullString
	if id := JobOf(ctx); id != "" {
		job = sql.NullString{String: id, Valid: true}
	}
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO sync_runs (kind, account_id, requested_by, started_at, job_id) VALUES (?, ?, ?, ?, ?)`,
		kind, account, user, s.Now().Unix(), job)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// runColumns、scanRun 是读拉取记录的列（表别名 r，发起人的显示名取自 users，别名 u）。
const runColumns = `r.id, r.kind, COALESCE(r.account_id, 0), COALESCE(r.requested_by, 0), COALESCE(u.display_name, ''),
	COALESCE(r.job_id, ''), r.started_at, COALESCE(r.finished_at, 0), r.total, r.succeeded, r.failed, COALESCE(r.error, ''),
	r.requested_by_deleted`

const runFrom = ` FROM sync_runs r LEFT JOIN users u ON u.id = r.requested_by`

func scanRuns(rows *sql.Rows) ([]Run, error) {
	defer rows.Close()
	var out []Run
	for rows.Next() {
		var r Run
		if err := rows.Scan(&r.ID, &r.Kind, &r.AccountID, &r.RequestedBy, &r.RequestedByName, &r.JobID, &r.StartedAt,
			&r.FinishedAt, &r.Total, &r.Succeeded, &r.Failed, &r.Error, &r.RequestedByDeleted); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RunsOfJob 返回后台任务 jobID 写下的拉取记录（见 WithJob），按 id；没有时为空切片。
func (s *Store) RunsOfJob(ctx context.Context, jobID string) ([]Run, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+runColumns+runFrom+` WHERE r.job_id = ? ORDER BY r.id`, jobID)
	if err != nil {
		return nil, err
	}
	out, err := scanRuns(rows)
	if out == nil && err == nil {
		out = []Run{}
	}
	return out, err
}

func (s *Store) finishRun(ctx context.Context, id int64, total, succeeded, failed int, message string) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE sync_runs SET finished_at = ?, total = ?, succeeded = ?, failed = ?, error = NULLIF(?, '') WHERE id = ?`,
		s.Now().Unix(), total, succeeded, failed, message, id)
	return err
}

// AbortUnfinishedRuns 把还没有结束时间的拉取记录收尾：结束时间记成现在，说明写"已中止：服务重启"，数字不动；已经结束的
// 不碰。返回收掉了几条。
//
// 正常退出时拉取记录都会收尾（见 Syncer.runAccount）；进程被强杀、断电时才会留下没有结束时间的记录，
// 它们会在拉取记录里永远显示"进行中"。只在服务启动、还没开始任何拉取（定时的、手动的）之前调用：那时没有结束
// 时间的都是上次进程留下的。别的命令（user、backup）不要调用——服务可能正在跑。
func (s *Store) AbortUnfinishedRuns(ctx context.Context) (int64, error) {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE sync_runs SET finished_at = ?, error = ? WHERE finished_at IS NULL`, s.Now().Unix(), restartAbortMessage)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RecentRuns 返回最近的拉取记录，新的在前。
func (s *Store) RecentRuns(ctx context.Context, limit int) ([]Run, error) {
	if limit < 1 || limit > 200 {
		limit = 50
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+runColumns+runFrom+` ORDER BY r.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	return scanRuns(rows)
}

// RefreshStreak 是一个网易账号最近一串连续失败的作品列表刷新（定时的和人工的都算，被中止的不算）。
type RefreshStreak struct {
	AccountID int64
	Failures  int    // 从最近一次往前数，连续失败了几次（最多数到 RefreshStreaks 的 limit）
	LastError string // 最近一次失败的原因
	Since     int64  // 这一串里最早那次的开始时间（Unix 秒）
}

// RefreshStreaks 返回 accountIDs 里各账号作品列表刷新的近况：只看每个账号最近 limit 次已经结束的刷新（被中止的——服务
// 退出、重启时没做完的——不算，那不是刷新本身的问题），从最近一次往前数连续失败的次数。最近一次成功了（或者从没刷新过）
// 的账号不在结果里。每个账号一次查询。
func (s *Store) RefreshStreaks(ctx context.Context, accountIDs []int64, limit int) (map[int64]RefreshStreak, error) {
	out := make(map[int64]RefreshStreak)
	for _, id := range accountIDs {
		st, err := s.refreshStreak(ctx, id, limit)
		if err != nil {
			return nil, err
		}
		if st.Failures > 0 {
			out[id] = st
		}
	}
	return out, nil
}

func (s *Store) refreshStreak(ctx context.Context, accountID int64, limit int) (RefreshStreak, error) {
	st := RefreshStreak{AccountID: accountID}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT started_at, COALESCE(error, '') FROM sync_runs
		 WHERE kind = 'listings' AND account_id = ? AND finished_at IS NOT NULL AND COALESCE(error, '') NOT IN (?, ?, ?)
		 ORDER BY id DESC LIMIT ?`, accountID, abortedMessage, restartAbortMessage, legacyRestartAbortMessage, limit)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var started int64
		var message string
		if err := rows.Scan(&started, &message); err != nil {
			return st, err
		}
		if message == "" {
			break // 成功了一次：这一串到此为止
		}
		if st.Failures == 0 {
			st.LastError = message
		}
		st.Failures++
		st.Since = started
	}
	return st, rows.Err()
}

// PruneRuns 删掉开始时间早于 olderThan 之前、已经结束的拉取记录，免得这张表无限增长；返回删了几条。还没结束的
// 不删（服务启动时 AbortUnfinishedRuns 会先把上次留下的收尾）。由 serve 的定期清理调用，保留多久见那里。
//
// 顺带清掉超过 GrowthRetention 的变多的记录（flow_growth），和所属批次已经没有没裁决的争议、记下超过 GrowthRetention 的
// 关联日（它们不再算数）。
func (s *Store) PruneRuns(ctx context.Context, olderThan time.Duration) (int64, error) {
	cutoff := s.Now().Add(-GrowthRetention).Unix()
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM flow_growth WHERE at < ?`, cutoff); err != nil {
		return 0, err
	}
	if _, err := s.DB.ExecContext(ctx,
		`DELETE FROM flow_dispute_links WHERE created_at < ?
		   AND NOT EXISTS (SELECT 1 FROM flow_disputes d WHERE d.batch = flow_dispute_links.batch AND d.resolution IS NULL)`, cutoff); err != nil {
		return 0, err
	}
	res, err := s.DB.ExecContext(ctx, `DELETE FROM sync_runs WHERE started_at < ? AND finished_at IS NOT NULL`,
		s.Now().Add(-olderThan).Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
