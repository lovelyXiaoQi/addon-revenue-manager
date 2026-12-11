// Package statements 存各网易账号的结算单（网易每月给的税前收益、税、畅玩计划、激励……，见 internal/netease 的 Statements），
// 由定时任务在后台读（实现 flow.Statements）；也存收益预估的设定（结算单的月份对哪段日子、手动的生态费率）。预估本身在
// internal/estimate（纯函数），拼回答在 internal/api。
//
// # 什么时候读
//
// 定时任务每一轮（一分钟）在读完表单配置之后，对每个启用中、会话正常、这时没有别的拉取在跑的账号问 StatementsDue：两个平台里
// 有没读过的、上次读成功已经超过 MaxAge（6 小时）的、失败后退避期满的，读一次（RefreshStatements，只读到期的平台）。一天
// 8 个请求（两个平台各 4 次）。账号还没记下结算类型（pay_type）时，第一个平台的那次调用里顺带读一次 users/me。失败时记下连续
// 失败的次数，过 RetryBase（10 分钟）再试，连续失败时逐次加倍，最长 RetryMax（6 小时）；进度存在库里，重启后照旧退避。每个
// 账号最多等 flow.DefaultStatementsTimeout（30 秒），超时按读失败记。不在用户的请求里等网易。每月 10–15 日上个月的结算单
// 还没出现的"账号 × 平台"每一轮都读（见 monthly.go）。
//
// # 存
//
// netease_statements（迁移 0019）一张结算单一行，按"账号 × 平台 × 网易的编号"更新：状态会变（applying → pay_success），金额
// 理论上也可能变——变了记一行系统发起的审计（income.statement_changed，详情写变了哪几项，不写金额）。网易不再列出的不删，
// 标成"不在了"（last_seen_at 早于这个"账号 × 平台"的 last_ok_at，见 Row.Listed）：反推、结算期详情只看还列着的。
// netease_statement_reads 一个"账号 × 平台"一行：第一次、最近一次读成功的时刻、连续失败的次数。网易说的张数比列出的多（没
// 列全）、存库出错，都按读失败记、照常退避。
//
// # 通知
//
// 一张结算单第一次出现时（在存它的同一个事务里）交给 Notify：通知写"网易已出 2026-11 的结算单（账号 1 · 手机版）"，不带任何
// 金额。每个"账号 × 平台"第一次读成功的那一批算底数，不通知（新部署、新接入的账号不会一下子冒出几十条）。
package statements

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"arris/internal/db"
	"arris/internal/netease"
)

const (
	// MaxAge：读成功之后过这么久再读。
	MaxAge = 6 * time.Hour
	// RetryBase、RetryMax：读失败后隔多久再试；连续失败时逐次加倍，最长 RetryMax。
	RetryBase = 10 * time.Minute
	RetryMax  = 6 * time.Hour
	// maxErrorRunes：记进库的失败说明最多这么多字。
	maxErrorRunes = 300
)

// Platforms 是读结算单的两个平台：手机版、电脑版。
var Platforms = []string{"pe", "pc"}

// FetchFunc 读一个账号一个平台的结算单（accounts.Manager.ReadStatements）；withPayType 为真时顺带读结算类型并写进库。
type FetchFunc func(ctx context.Context, accountID int64, platform string, withPayType bool) (*netease.StatementList, error)

// Event 是一张第一次出现的结算单（交给 Notify）：不带金额。
type Event struct {
	StatementID  int64 // 库里的编号
	AccountID    int64
	AccountLabel string
	Platform     string // pe / pc
	Month        string // YYYY-MM
}

// NotifyFunc 在存结算单的同一个事务 q 里记下一件"新结算单"的事（notify.Service.StatementEvent）。
type NotifyFunc func(ctx context.Context, q db.Querier, e Event) error

// AuditFunc 记一行审计（实现由 HTTP 层提供：api.AuditHook；后台读取时没有当前用户，按系统操作记）。
type AuditFunc func(ctx context.Context, q db.Querier, action, target string, detail any) error

// Store 是结算单和预估设定。用 New 创建，导出的字段在第一次使用之前设好。可以被多个 goroutine 同时使用。
type Store struct {
	DB     *sql.DB
	Now    func() time.Time
	Fetch  FetchFunc  // 没设时 RefreshStatements 报错
	Notify NotifyFunc // 可以为 nil（不通知）
	Audit  AuditFunc  // 可以为 nil（不记审计）
	// AfterSave 在一个平台的结算单存好之后调用（ledger.Service.FillFromStatements：按结算单填结算期的到账），可以为 nil。出错时
	// 单独记一行 ERROR 日志，不算读失败、不动读取的退避（结算单已经存下了，下次读到时再填一次）。
	AfterSave func(ctx context.Context) error
	// Log 记 AfterSave 的失败；nil 时用 slog.Default()。
	Log *slog.Logger
}

// New 返回一个 Store。
func New(conn *sql.DB) *Store { return &Store{DB: conn, Now: time.Now} }

func (s *Store) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s *Store) audit(ctx context.Context, q db.Querier, action, target string, detail any) error {
	if s.Audit == nil {
		return nil
	}
	return s.Audit(ctx, q, action, target, detail)
}

// readState 是一个"账号 × 平台"读结算单的进度（netease_statement_reads 的一行）。
type readState struct {
	firstOK, lastOK sql.NullInt64
	failures        int
	lastErrorAt     sql.NullInt64
	skipped         int // 上一次读成功时解析不了而跳过的张数
}

func loadRead(ctx context.Context, q db.Querier, accountID int64, platform string) (*readState, error) {
	var r readState
	err := q.QueryRowContext(ctx, `SELECT first_ok_at, last_ok_at, failures, last_error_at, skipped FROM netease_statement_reads
		WHERE account_id = ? AND platform = ?`, accountID, platform).Scan(&r.firstOK, &r.lastOK, &r.failures, &r.lastErrorAt, &r.skipped)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// due 报告一个平台这时要不要读：没读过的读；上次失败了的，过了退避的时间才读（在等上个月的结算单也一样）；上次成功了的，过了
// MaxAge 才读，在等上个月的结算单（hunt，见 monthly.go）时过了 huntMinGap 就读。
func (r *readState) due(now time.Time, hunt bool) bool {
	switch {
	case r == nil:
		return true
	case r.failures > 0:
		return now.Unix()-r.lastErrorAt.Int64 >= int64(retryAfter(r.failures)/time.Second)
	case hunt:
		return !r.lastOK.Valid || now.Unix()-r.lastOK.Int64 >= int64(huntMinGap/time.Second)
	}
	return !r.lastOK.Valid || now.Unix()-r.lastOK.Int64 >= int64(MaxAge/time.Second)
}

// retryAfter 是连续失败 failures 次之后隔多久再试。
func retryAfter(failures int) time.Duration {
	d := RetryBase
	for i := 1; i < failures && d < RetryMax; i++ {
		d *= 2
	}
	return min(d, RetryMax)
}

// duePlatforms 是账号 accountID 这时要读的平台。
func (s *Store) duePlatforms(ctx context.Context, accountID int64, now time.Time) ([]string, error) {
	var out []string
	for _, p := range Platforms {
		r, err := loadRead(ctx, s.DB, accountID, p)
		if err != nil {
			return nil, err
		}
		hunt, err := hunting(ctx, s.DB, accountID, p, now)
		if err != nil {
			return nil, err
		}
		if r.due(now, hunt) {
			out = append(out, p)
		}
	}
	return out, nil
}

// StatementsDue 报告账号 accountID 的结算单这时要不要读（实现 flow.Statements）：两个平台里有一个到了时候就读。
func (s *Store) StatementsDue(ctx context.Context, accountID int64, now time.Time) (bool, error) {
	list, err := s.duePlatforms(ctx, accountID, now)
	return len(list) > 0, err
}

// RefreshStatements 读一次账号 accountID 到了时候的平台并存下（实现 flow.Statements）：每个平台各记各的成败。账号还没记下
// 结算类型时，第一个平台的那次调用顺带读它。调用方取消（服务退出）时什么都不记；ctx 到了期限（定时任务给每个账号的超时）按失败
// 记（"读取超时"），照常退避。网易说的张数比列出的多（没列全，见 netease.StatementList.Incomplete）、存库出错，也按失败记、
// 照常退避（没列全的一份什么都不存：拿它当底数，下次列全了会把旧的当新出的通知）。存好之后按结算单填到账（AfterSave）失败的
// 只记日志（见 Store.AfterSave），不算读失败、不返回。返回第一个错误（别的平台照样读）。
func (s *Store) RefreshStatements(ctx context.Context, accountID int64) error {
	if s.Fetch == nil {
		return errors.New("statements: 没有设置 Fetch")
	}
	platforms, err := s.duePlatforms(ctx, accountID, s.now())
	if err != nil {
		return err
	}
	var payType sql.NullString
	if err := s.DB.QueryRowContext(ctx, `SELECT pay_type FROM netease_accounts WHERE id = ?`, accountID).Scan(&payType); err != nil {
		return err
	}
	withPay := !payType.Valid
	var first error
	for _, p := range platforms {
		if ctx.Err() != nil {
			break
		}
		got, err := s.Fetch(ctx, accountID, p, withPay)
		withPay = false
		if err == nil && got == nil {
			err = errors.New("statements: 没读到结算单")
		}
		if err != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				return err
			}
			failure := err
			if ctx.Err() != nil {
				failure = errors.New("读取超时")
			}
			if nerr := s.noteFailure(context.WithoutCancel(ctx), accountID, p, failure); nerr != nil {
				return errors.Join(err, nerr)
			}
			first = cmpErr(first, err)
			continue
		}
		var failure error
		if got.Incomplete() {
			failure = fmt.Errorf("网易列出的结算单不全（说有 %d 张，列出 %d 张）", got.Count, got.Listed)
		} else if err := s.save(context.WithoutCancel(ctx), accountID, p, got); err != nil {
			failure = fmt.Errorf("保存结算单失败：%w", err)
		} else if s.AfterSave != nil {
			if err := s.AfterSave(context.WithoutCancel(ctx)); err != nil {
				s.logger().Error("按结算单填到账失败，下次读到结算单时再填", "account_id", accountID, "platform", p, "err", err)
			}
		}
		if failure != nil {
			if nerr := s.noteFailure(context.WithoutCancel(ctx), accountID, p, failure); nerr != nil {
				return errors.Join(failure, nerr)
			}
			first = cmpErr(first, failure)
		}
	}
	return first
}

func (s *Store) logger() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}
	return s.Log
}

func cmpErr(first, err error) error {
	if first != nil {
		return first
	}
	return err
}

func (s *Store) noteFailure(ctx context.Context, accountID int64, platform string, failure error) error {
	msg := strings.TrimSpace(failure.Error())
	if utf8.RuneCountInString(msg) > maxErrorRunes {
		msg = string([]rune(msg)[:maxErrorRunes]) + "…"
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO netease_statement_reads (account_id, platform, failures, last_error, last_error_at)
		VALUES (?, ?, 1, ?, ?)
		ON CONFLICT (account_id, platform) DO UPDATE SET failures = failures + 1, last_error = excluded.last_error,
			last_error_at = excluded.last_error_at`, accountID, platform, msg, s.now().Unix())
	return err
}

// amountFields 是一张结算单里"金额变了要记审计"的各项（审计详情里写的名字就是网易回复里的字段名）。
var amountFields = []string{"income", "tax", "play_plan_income", "incentive_income", "available_income", "tech_service_fee",
	"total_usage_price", "total_diamond", "adjust_diamond"}

func amountsOf(st netease.Statement) []int64 {
	return []int64{st.IncomeFen, st.TaxFen, st.PlayPlanFen, st.IncentiveFen, st.AvailableFen, st.TechServiceFeeFen, st.TotalUsageFen,
		st.TotalDiamond, st.AdjustDiamond}
}

// save 在一个事务里存一个平台读到的结算单：新的插入（不是第一次读成功的那一批时交给 Notify），已有的按网易的编号更新（金额变了
// 记审计），最后记下这次读成功。
func (s *Store) save(ctx context.Context, accountID int64, platform string, got *netease.StatementList) error {
	at := s.now()
	now := at.Unix()
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		r, err := loadRead(ctx, tx, accountID, platform)
		if err != nil {
			return err
		}
		baseline := r == nil || !r.firstOK.Valid
		// 在等上个月的结算单（monthly.go）：记下上一次读成功时列出的张数，存完再比。
		wasHunting, err := hunting(ctx, tx, accountID, platform, at)
		if err != nil {
			return err
		}
		listedPrev := 0
		if wasHunting {
			if listedPrev, err = listedBefore(ctx, tx, accountID, platform, r, r.skipped); err != nil {
				return err
			}
		}
		var label string
		if err := tx.QueryRowContext(ctx, `SELECT label FROM netease_accounts WHERE id = ?`, accountID).Scan(&label); err != nil {
			return err
		}
		for _, st := range got.Statements {
			var id int64
			var month string
			old := make([]int64, len(amountFields))
			dst := []any{&id, &month}
			for i := range old {
				dst = append(dst, &old[i])
			}
			err := tx.QueryRowContext(ctx, `SELECT id, month, income_fen, tax_fen, play_plan_fen, incentive_fen, available_fen,
					tech_service_fee_fen, total_usage_fen, total_diamond, adjust_diamond
				FROM netease_statements WHERE account_id = ? AND platform = ? AND netease_id = ?`, accountID, platform, st.ID).Scan(dst...)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				res, err := tx.ExecContext(ctx, `INSERT INTO netease_statements (account_id, platform, netease_id, month, income_fen, tax_fen,
						play_plan_fen, incentive_fen, available_fen, tech_service_fee_fen, total_usage_fen, total_diamond, adjust_diamond,
						status, type, op_time, first_seen_at, last_seen_at)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					accountID, platform, st.ID, st.Month, st.IncomeFen, st.TaxFen, st.PlayPlanFen, st.IncentiveFen, st.AvailableFen,
					st.TechServiceFeeFen, st.TotalUsageFen, st.TotalDiamond, st.AdjustDiamond, st.Status, st.Type, st.OpTime, now, now)
				if err != nil {
					return err
				}
				if baseline || s.Notify == nil {
					continue
				}
				newID, err := res.LastInsertId()
				if err != nil {
					return err
				}
				if err := s.Notify(ctx, tx, Event{StatementID: newID, AccountID: accountID, AccountLabel: label, Platform: platform,
					Month: st.Month}); err != nil {
					return err
				}
				continue
			case err != nil:
				return err
			}
			var changed []string
			for i, v := range amountsOf(st) {
				if v != old[i] {
					changed = append(changed, amountFields[i])
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE netease_statements SET month = ?, income_fen = ?, tax_fen = ?, play_plan_fen = ?,
					incentive_fen = ?, available_fen = ?, tech_service_fee_fen = ?, total_usage_fen = ?, total_diamond = ?, adjust_diamond = ?,
					status = ?, type = ?, op_time = ?, last_seen_at = MAX(?, first_seen_at)
				WHERE id = ?`, st.Month, st.IncomeFen, st.TaxFen, st.PlayPlanFen, st.IncentiveFen, st.AvailableFen, st.TechServiceFeeFen,
				st.TotalUsageFen, st.TotalDiamond, st.AdjustDiamond, st.Status, st.Type, st.OpTime, now, id); err != nil {
				return err
			}
			if month != st.Month {
				changed = append(changed, "data_month")
			}
			if len(changed) > 0 {
				detail := map[string]any{"account_id": accountID, "account_label": label, "platform": platform, "month": st.Month,
					"netease_id": st.ID, "fields": changed}
				if err := s.audit(ctx, tx, "income.statement_changed", statementTarget(accountID, platform, st.Month), detail); err != nil {
					return err
				}
			}
		}
		if wasHunting && got.Listed > listedPrev {
			// 列出的张数多了：网易出了新的。上个月那一行存进来了的自然不再等；没有的（解析不了、月份写成了别的月）记下这个月不再等。
			month := huntMonth(at)
			var arrived bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM netease_statements WHERE account_id = ? AND platform = ? AND month = ?)`,
				accountID, platform, month).Scan(&arrived); err != nil {
				return err
			}
			if !arrived {
				if err := stopHunting(ctx, tx, accountID, platform, month, now); err != nil {
					return err
				}
				s.logger().Warn("在等上个月的结算单时网易列出的张数多了，但库里还没有那个月的（解析不了或月份不是那个月）：这个月不再每分钟读",
					"account_id", accountID, "platform", platform, "month", month, "listed", got.Listed, "listed_before", listedPrev,
					"skipped", got.Skipped)
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO netease_statement_reads (account_id, platform, first_ok_at, last_ok_at, failures, skipped)
			VALUES (?, ?, ?, ?, 0, ?)
			ON CONFLICT (account_id, platform) DO UPDATE SET first_ok_at = COALESCE(first_ok_at, excluded.first_ok_at),
				last_ok_at = excluded.last_ok_at, failures = 0, last_error = NULL, last_error_at = NULL, skipped = excluded.skipped`,
			accountID, platform, now, now, got.Skipped)
		return err
	})
}

// statementTarget 是结算单审计的操作对象："账号编号/平台/月份"，如 3/pe/2026-11。
func statementTarget(accountID int64, platform, month string) string {
	return strconv.FormatInt(accountID, 10) + "/" + platform + "/" + month
}

// ───── 读 ─────

// Row 是库里的一张结算单。
type Row struct {
	ID          int64
	AccountID   int64
	Platform    string
	Statement   netease.Statement // Platform 字段为空（平台看 Row.Platform）
	FirstSeenAt int64
	LastSeenAt  int64
	// Listed：网易最近一次（读成功的那次）的回复里还列着它（last_seen_at 不早于这个"账号 × 平台"的 last_ok_at）。不再列出的
	// 留着、不删，反推和结算期详情只看还列着的。
	Listed bool
}

// Filter 是列结算单的条件：AccountID 为 0、Platform 为空时不限；Months 不为空时只要这些月份；OnlyListed 只要还列着的。
type Filter struct {
	AccountID  int64
	Platform   string
	Months     []string
	OnlyListed bool
}

// listedExpr 是 netease_statements s 的一行"还列着"（见 Row.Listed）：这个"账号 × 平台"还没读成功过的（不会有行）也算。
const listedExpr = `(r.last_ok_at IS NULL OR s.last_seen_at >= r.last_ok_at)`

// ListIn 在 q（例如一个回答的只读事务）里列结算单：按账号、平台（手机版在前）、月份（新的在前）、编号。
func ListIn(ctx context.Context, q db.Querier, f Filter) ([]Row, error) {
	query := `SELECT s.id, s.account_id, s.platform, s.netease_id, s.month, s.income_fen, s.tax_fen, s.play_plan_fen, s.incentive_fen,
			s.available_fen, s.tech_service_fee_fen, s.total_usage_fen, s.total_diamond, s.adjust_diamond, s.status, s.type, s.op_time,
			s.first_seen_at, s.last_seen_at, ` + listedExpr + `
		FROM netease_statements s
		LEFT JOIN netease_statement_reads r ON r.account_id = s.account_id AND r.platform = s.platform
		WHERE 1 = 1`
	var args []any
	if f.AccountID != 0 {
		query += ` AND s.account_id = ?`
		args = append(args, f.AccountID)
	}
	if f.Platform != "" {
		query += ` AND s.platform = ?`
		args = append(args, f.Platform)
	}
	if len(f.Months) > 0 {
		query += ` AND s.month IN (` + strings.TrimSuffix(strings.Repeat("?,", len(f.Months)), ",") + `)`
		for _, m := range f.Months {
			args = append(args, m)
		}
	}
	if f.OnlyListed {
		query += ` AND ` + listedExpr
	}
	query += ` ORDER BY s.account_id, s.platform DESC, s.month DESC, s.id`
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Row{}
	for rows.Next() {
		var r Row
		st := &r.Statement
		if err := rows.Scan(&r.ID, &r.AccountID, &r.Platform, &st.ID, &st.Month, &st.IncomeFen, &st.TaxFen, &st.PlayPlanFen, &st.IncentiveFen,
			&st.AvailableFen, &st.TechServiceFeeFen, &st.TotalUsageFen, &st.TotalDiamond, &st.AdjustDiamond, &st.Status, &st.Type, &st.OpTime,
			&r.FirstSeenAt, &r.LastSeenAt, &r.Listed); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ReadState 是一个"账号 × 平台"读结算单的进度（给管理员看）。
type ReadState struct {
	AccountID   int64
	Platform    string
	FirstOKAt   *int64
	LastOKAt    *int64
	Failures    int
	LastError   string
	LastErrorAt *int64
	Skipped     int
}

// ReadStatesIn 在 q 里列各"账号 × 平台"读结算单的进度（没读过的没有）。
func ReadStatesIn(ctx context.Context, q db.Querier) ([]ReadState, error) {
	rows, err := q.QueryContext(ctx, `SELECT account_id, platform, first_ok_at, last_ok_at, failures, COALESCE(last_error, ''), last_error_at,
			skipped
		FROM netease_statement_reads ORDER BY account_id, platform DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReadState{}
	for rows.Next() {
		var r ReadState
		var first, last, errAt sql.NullInt64
		if err := rows.Scan(&r.AccountID, &r.Platform, &first, &last, &r.Failures, &r.LastError, &errAt, &r.Skipped); err != nil {
			return nil, err
		}
		r.FirstOKAt, r.LastOKAt, r.LastErrorAt = ptr(first), ptr(last), ptr(errAt)
		out = append(out, r)
	}
	return out, rows.Err()
}

func ptr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

// PayTypesIn 在 q 里读各网易账号的结算类型（还没读到的不在结果里）。
func PayTypesIn(ctx context.Context, q db.Querier) (map[int64]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, pay_type FROM netease_accounts WHERE pay_type IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var v string
		if err := rows.Scan(&id, &v); err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, rows.Err()
}

// Months 是 rows 里出现过的月份，新的在前、去重。
func Months(rows []Row) []string {
	var out []string
	for _, r := range rows {
		if !slices.Contains(out, r.Statement.Month) {
			out = append(out, r.Statement.Month)
		}
	}
	slices.Sort(out)
	slices.Reverse(out)
	return out
}
