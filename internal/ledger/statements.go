package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
)

// 这个文件是结算期的到账和网易结算单（netease_statements，internal/statements 读来存下的）：
//
//   - 对应关系：结算单的月份 M 对应 M 月结算期的同一个"账号 × 平台"（团队一直以来的记账约定，和预估时"结算单的月对哪段日子的
//     流水"那个设定无关）。
//   - 结算单的到账 = 税前 − 税 − 技术服务费 − 使用费（income − tax − tech_service_fee − total_usage_price）。
//   - 只认网易最近一次还列着的（last_seen_at 不早于这个"账号 × 平台"最近一次读成功的时刻，同 statements.Row.Listed）；同月还列着
//     的不止一张是"有歧义"；状态是 fail、need_modify（金额可能还要改）、到账算出来是负数或超出上限的"用不了"。
//
// 自动填（FillFromStatements，读到结算单之后由 internal/statements 调；新建结算期时也对那个月调一次）：对每张用得了的结算单——
//
//   - M 月的结算期已经存在：不论哪个月都填；
//   - M 月的结算期不存在：只在 M 晚于库里最晚的、已经开始的结算期时才建（系统建，照抄上一期的扣除项；还没开始的期——有人提前
//     建的靠后的期——不算，免得挡住中间的月份）；库里一个已经开始的结算期都没有时，只建到账大于 0 的结算单里最晚的那个月。建期
//     至少要有一张到账大于 0 的。往回补流水、读到几年前的结算单都不会多建期；
//   - 这个"账号 × 平台"还没录到账、或者上次就是按结算单填的，并且这一行还没算过分成：写入到账，来源"结算单"、记下是哪一张；
//     结算单的金额后来变了而这一行还没算的，跟着更新。到账正好是 0 的也填 0（不发通知），这一行就不再算"到账未录"。只碰没算过
//     的行，别的行已经算好的结果不动（见 SetBankAmount），这一期进待计算；
//   - 管理员手动录过的、已经算过的不动（和结算单不一样时详情里标出"不一致"）。
//
// 自动填了不自动算分成。每填一行到账大于 0 的交给 OnBankFilled（通知，不带金额）。

// 结算期一行和结算单对照的状态（StatementCheck.State）。
const (
	StatementNone      = "none"      // 网易还没出这个月的结算单（或者这个账号这个平台没有）
	StatementAmbiguous = "ambiguous" // 同月网易还列着的不止一张
	StatementUnusable  = "unusable"  // 状态是 fail、need_modify，或者算出来的到账是负数、超出上限
	StatementUnfilled  = "unfilled"  // 有一张用得了的，这一行还没录到账
	StatementMatch     = "match"     // 到账和结算单一样
	StatementMismatch  = "mismatch"  // 到账和结算单不一样（手动录的不同，或者算过之后结算单变了）
)

// StatementCheck 是结算期一行和网易结算单的对照。
type StatementCheck struct {
	State       string
	StatementID int64  // 同月只有一张时是它；没有、不止一张时为 0
	AmountFen   *int64 // 那一张算出来的到账；用不了的（状态、金额不对）、没有、不止一张时为 nil
	Count       int    // 同月网易还列着几张
	Reason      string // 只有 State 是 unusable 时有：UnusableBadStatus / UnusableNegative / UnusableTooLarge
}

// 结算单用不了的原因（StatementCheck.Reason）。
const (
	UnusableBadStatus = "bad_status" // 状态是 fail、need_modify
	UnusableNegative  = "negative"   // 算出来的到账是负数
	UnusableTooLarge  = "too_large"  // 算出来的到账超出上限
)

// statementFact 是一个"账号 × 平台 × 月"网易还列着的结算单。
type statementFact struct {
	ids     []int64
	amount  int64  // 只有一张时：它算出来的到账
	status  string // 只有一张时：它的状态
	usable  bool   // 只有一张、状态能用、到账在 0 到上限之间
	present bool
}

// unusableStatus 是不能拿来填到账的结算单状态（同 estimate.UnusableStatuses）。
var unusableStatus = map[string]bool{"fail": true, "need_modify": true}

// unusableReason 是只有一张时它用不了的原因；用得了时为空。状态不对的先报状态。
func (f *statementFact) unusableReason() string {
	switch {
	case unusableStatus[f.status]:
		return UnusableBadStatus
	case f.amount < 0:
		return UnusableNegative
	case f.amount >= maxFen:
		return UnusableTooLarge
	}
	return ""
}

// StatementChecks 是读出来的全部结算单的对照材料（同一时刻）。
type StatementChecks struct {
	facts map[string]map[accountPlatform]*statementFact // 月份 → "账号 × 平台" → 还列着的
	read  map[accountPlatform]bool                      // 读成功过结算单的"账号 × 平台"
}

// loadStatementChecks 读还列着的结算单（month 不为空时只读那个月的）和读成功过的"账号 × 平台"。
func loadStatementChecks(ctx context.Context, q db.Querier, month string) (*StatementChecks, error) {
	query := `SELECT s.id, s.account_id, s.platform, s.month, s.income_fen - s.tax_fen - s.tech_service_fee_fen - s.total_usage_fen, s.status
		FROM netease_statements s
		LEFT JOIN netease_statement_reads r ON r.account_id = s.account_id AND r.platform = s.platform
		WHERE (r.last_ok_at IS NULL OR s.last_seen_at >= r.last_ok_at)`
	var args []any
	if month != "" {
		query += ` AND s.month = ?`
		args = append(args, month)
	}
	rows, err := q.QueryContext(ctx, query+` ORDER BY s.id`, args...)
	if err != nil {
		return nil, err
	}
	out := &StatementChecks{facts: map[string]map[accountPlatform]*statementFact{}, read: map[accountPlatform]bool{}}
	for rows.Next() {
		var id, amount int64
		var key accountPlatform
		var m, status string
		if err := rows.Scan(&id, &key.AccountID, &key.Platform, &m, &amount, &status); err != nil {
			rows.Close()
			return nil, err
		}
		if out.facts[m] == nil {
			out.facts[m] = map[accountPlatform]*statementFact{}
		}
		f := out.facts[m][key]
		if f == nil {
			f = &statementFact{present: true}
			out.facts[m][key] = f
		}
		f.ids = append(f.ids, id)
		f.amount, f.status = amount, status
		f.usable = len(f.ids) == 1 && f.unusableReason() == ""
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	reads, err := q.QueryContext(ctx, `SELECT account_id, platform FROM netease_statement_reads WHERE first_ok_at IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer reads.Close()
	for reads.Next() {
		var key accountPlatform
		if err := reads.Scan(&key.AccountID, &key.Platform); err != nil {
			return nil, err
		}
		out.read[key] = true
	}
	return out, reads.Err()
}

// Check 是"账号 × 平台"在 label（"2026-11"）那一期、到账 bank 时和结算单的对照。
func (c *StatementChecks) Check(label string, accountID int64, platform string, bank *int64) StatementCheck {
	f := c.facts[label][accountPlatform{accountID, platform}]
	switch {
	case f == nil:
		return StatementCheck{State: StatementNone}
	case len(f.ids) > 1:
		return StatementCheck{State: StatementAmbiguous, Count: len(f.ids)}
	}
	out := StatementCheck{StatementID: f.ids[0], Count: 1}
	if !f.usable {
		out.State, out.Reason = StatementUnusable, f.unusableReason()
		return out
	}
	amount := f.amount
	out.AmountFen = &amount
	switch {
	case bank == nil:
		out.State = StatementUnfilled
	case *bank == amount:
		out.State = StatementMatch
	default:
		out.State = StatementMismatch
	}
	return out
}

// Read 报告这个"账号 × 平台"读成功过结算单（读不到结算单的账号，"还没出"无从说起）。
func (c *StatementChecks) Read(accountID int64, platform string) bool {
	return c.read[accountPlatform{accountID, platform}]
}

// StatementChecks 读全部结算单的对照材料。
func (s *Service) StatementChecks(ctx context.Context) (*StatementChecks, error) {
	return loadStatementChecks(ctx, s.DB, "")
}

// BankFilled 是按结算单自动填了一行到账（交给 OnBankFilled 发通知）：不带金额。
type BankFilled struct {
	StatementID  int64
	PeriodID     int64
	PeriodLabel  string
	AccountID    int64
	AccountLabel string
	Platform     string
	NewPeriod    bool // 这一期是这次按结算单新建出来的
}

// BankFilledFunc 在填到账的同一个事务 q 里记下一件"到账已按结算单填入"的事（notify.Service.BankFilledEvent）。
type BankFilledFunc func(ctx context.Context, q db.Querier, e BankFilled) error

// FillFromStatements 按网易结算单自动填到账（见文件开头），返回填了几行。系统发起：审计按系统操作记（ctx 里没有当前用户）。
func (s *Service) FillFromStatements(ctx context.Context) (int, error) {
	var n int
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		filled, err := s.fillIn(ctx, tx, "")
		n = filled
		return err
	})
	return n, mapSQLOverflow(err)
}

// fillIn 是 FillFromStatements 的实现，在调用方的事务里；month 不为空时只填那个月的。
func (s *Service) fillIn(ctx context.Context, tx *sql.Tx, month string) (int, error) {
	checks, err := loadStatementChecks(ctx, tx, month)
	if err != nil {
		return 0, err
	}
	labels, order, err := s.accountLabels(ctx, tx)
	if err != nil {
		return 0, err
	}
	pos := make(map[int64]int, len(order))
	for i, id := range order {
		pos[id] = i
	}
	// 每个月要看的"账号 × 平台"：用得了的、账号还在的；positive 是其中有到账大于 0 的月份。
	usable := map[string][]accountPlatform{}
	positive := map[string]bool{}
	months := make([]string, 0, len(checks.facts))
	for m, facts := range checks.facts {
		for key, f := range facts {
			if _, ok := labels[key.AccountID]; !ok || !f.usable {
				continue
			}
			usable[m] = append(usable[m], key)
			positive[m] = positive[m] || f.amount > 0
		}
		if len(usable[m]) > 0 {
			months = append(months, m)
		}
	}
	slices.Sort(months)
	// 可以新建的月份：晚于库里最晚的、已经开始的结算期（开始日不晚于今天）；一个都没有时只有到账大于 0 的里最晚的那个月。
	var latest sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT MAX(printf('%04d-%02d', year, month)) FROM periods WHERE start_day <= ?`,
		string(bjtime.Of(s.Now()))).Scan(&latest); err != nil {
		return 0, err
	}
	if !latest.Valid {
		for _, m := range months {
			if positive[m] {
				latest = sql.NullString{String: m, Valid: true} // 最后会是最晚的
			}
		}
		if latest.Valid {
			latest.String = previousLabel(latest.String) // 只有它晚于这个
		}
	}
	filled := 0
	for _, m := range months {
		keys := usable[m]
		slices.SortFunc(keys, func(a, b accountPlatform) int {
			if pa, pb := pos[a.AccountID], pos[b.AccountID]; pa != pb {
				return pa - pb
			}
			if a.Platform == b.Platform {
				return 0
			}
			if a.Platform > b.Platform {
				return -1
			}
			return 1
		})
		var y, mo int
		if _, err := fmt.Sscanf(m, "%04d-%02d", &y, &mo); err != nil {
			continue
		}
		period, err := periodByMonthIn(ctx, tx, y, mo)
		if err != nil {
			return filled, err
		}
		created := false
		if period == nil {
			if !positive[m] || !latest.Valid || m <= latest.String {
				continue // 不往回建；建期要有到账大于 0 的
			}
			if period, err = s.createPeriodIn(ctx, tx, y, mo, nil); err != nil {
				return filled, err
			}
			created, latest.String = true, m
		}
		for _, key := range keys {
			stored, err := s.loadStoredAccountRows(ctx, tx, period.ID)
			if err != nil {
				return filled, err
			}
			st, f := stored[key], checks.facts[m][key]
			switch {
			case st.CalculatedAt.Valid:
				continue // 算过的不动
			case st.Bank.Valid && st.BankSource != BankStatement:
				continue // 管理员手动录过的不动
			case st.Bank.Valid && st.Bank.Int64 == f.amount && st.StatementID.Int64 == f.ids[0]:
				continue // 已经是它了
			}
			amount := f.amount
			if err := s.setBankIn(ctx, tx, period.ID, m, key.AccountID, key.Platform, &amount,
				bankSource{kind: BankStatement, statementID: f.ids[0]}, nil); err != nil {
				return filled, err
			}
			filled++
			if s.OnBankFilled != nil && amount > 0 {
				if err := s.OnBankFilled(ctx, tx, BankFilled{StatementID: f.ids[0], PeriodID: period.ID, PeriodLabel: m,
					AccountID: key.AccountID, AccountLabel: labels[key.AccountID], Platform: key.Platform, NewPeriod: created}); err != nil {
					return filled, err
				}
			}
		}
	}
	return filled, nil
}

// previousLabel 是 label（"2026-11"）的上一个月。
func previousLabel(label string) string {
	var y, m int
	if _, err := fmt.Sscanf(label, "%04d-%02d", &y, &m); err != nil {
		return label
	}
	t := time.Date(y, time.Month(m)-1, 1, 0, 0, 0, 0, time.UTC)
	return Period{Year: t.Year(), Month: int(t.Month())}.Label()
}

// periodByMonthIn 取 year-month 的结算期；不存在时为 nil。
func periodByMonthIn(ctx context.Context, q db.Querier, year, month int) (*Period, error) {
	p, err := scanPeriod(q.QueryRowContext(ctx, `SELECT `+periodColumns+` FROM periods WHERE year = ? AND month = ?`, year, month))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

// SetBankFromStatement 把一个"账号 × 平台"的到账改回网易结算单的数（来源变回"结算单"）：同月网易还列着的只有一张、用得了时
// 才行，否则 409 statement_missing（还没出）、statement_ambiguous（不止一张）、statement_unusable（状态、金额不对）。之后同
// SetBankAmount：没算过的只改金额；算过的行，这一期算的时候没用扣除项的在定格的数据上重新分配，用了扣除项的这一期所有算过的
// 行的计算作废、要重新计算。审计动作同录到账（income.bank_amounts_set），详情另带 source、statement_id。
func (s *Service) SetBankFromStatement(ctx context.Context, periodID, accountID int64, platform string, by *int64) error {
	if !catalog.ValidPlatform(platform) {
		return apperr.BadRequest("bad_platform", "平台只能是 pe 或 pc")
	}
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		label, err := periodLabelIn(ctx, tx, periodID)
		if err != nil {
			return err
		}
		checks, err := loadStatementChecks(ctx, tx, label)
		if err != nil {
			return err
		}
		c := checks.Check(label, accountID, platform, nil)
		switch c.State {
		case StatementNone:
			return apperr.New(http.StatusConflict, "statement_missing", "网易还没有这个月这个账号这个平台的结算单")
		case StatementAmbiguous:
			return apperr.New(http.StatusConflict, "statement_ambiguous", fmt.Sprintf("网易同月列着 %d 张结算单，说不准用哪张", c.Count))
		case StatementUnusable:
			return apperr.New(http.StatusConflict, "statement_unusable", "这张结算单的状态或金额不能拿来填到账")
		}
		return s.setBankIn(ctx, tx, periodID, label, accountID, platform, c.AmountFen, bankSource{kind: BankStatement, statementID: c.StatementID}, by)
	})
	return mapSQLOverflow(err)
}
