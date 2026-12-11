package ledger

import (
	"context"
	"database/sql"

	"arris/internal/bjtime"
	"arris/internal/db"
)

// 这个文件是给待处理事项（internal/pending）的结算期提醒：到账已填还没算的、和网易结算单不一致的、扣除项或分成设置在计算之后
// 改过的。只给事实（结算期、"账号 × 平台"、个数），不给金额。

// RowRef 是一期里的一个"账号 × 平台"。Components 只有分成设置变了时才有：变了几个组件。
type RowRef struct {
	AccountID    int64
	AccountLabel string
	Platform     string
	Components   int
}

// PeriodNote 是一期要提醒的几件事（都没有的期不在结果里）。
type PeriodNote struct {
	Period Period
	// Uncalculated：已经结束的期里，录了到账（手动或按结算单）、还没算分成的行（"待计算"）。
	Uncalculated []RowRef
	// Mismatch：到账和网易结算单不一样的行；以及按结算单填的、还没算的行，那张结算单后来用不了、同月有了不止
	// 一张或者网易不再列出（对照的状态是 unusable、ambiguous、none）。计算不拦。
	Mismatch []RowRef
	// DeductionsChanged：扣除项在计算之后改过。
	DeductionsChanged bool
	// SharesChanged：已经计算的行，分成设置在计算之后变了（比例往回填、改了比例）。
	SharesChanged []RowRef
}

// PeriodNotes 给出各期要提醒的事，早的在前。today 用来判断期结束了没有。
func (s *Service) PeriodNotes(ctx context.Context, today bjtime.Day) ([]PeriodNote, error) {
	var out []PeriodNote
	err := db.ReadTx(ctx, s.DB, func(tx *sql.Tx) error {
		sums, err := s.summariesIn(ctx, tx)
		if err != nil {
			return err
		}
		checks, err := loadStatementChecks(ctx, tx, "")
		if err != nil {
			return err
		}
		changed, err := deductionsChangedPeriods(ctx, tx)
		if err != nil {
			return err
		}
		drifts, err := s.sharesDriftAll(ctx, tx, sums)
		if err != nil {
			return err
		}
		fromStatement, err := uncalculatedStatementRows(ctx, tx)
		if err != nil {
			return err
		}
		for i := len(sums) - 1; i >= 0; i-- { // Summaries 是新的在前
			sum := sums[i]
			n := PeriodNote{Period: sum.Period, DeductionsChanged: changed[sum.Period.ID]}
			for _, r := range sum.Accounts {
				ref := RowRef{AccountID: r.AccountID, AccountLabel: r.AccountLabel, Platform: r.Platform}
				if r.BankAmountFen != nil && !r.Calculated() && sum.Period.EndDay < today {
					n.Uncalculated = append(n.Uncalculated, ref)
				}
				if r.BankAmountFen != nil {
					switch checks.Check(sum.Period.Label(), r.AccountID, r.Platform, r.BankAmountFen).State {
					case StatementMismatch:
						n.Mismatch = append(n.Mismatch, ref)
					case StatementNone, StatementAmbiguous, StatementUnusable:
						if !r.Calculated() && fromStatement[sum.Period.ID][accountPlatform{r.AccountID, r.Platform}] {
							n.Mismatch = append(n.Mismatch, ref) // 依据的结算单不再可用
						}
					}
				}
				if c := drifts[sum.Period.ID][accountPlatform{r.AccountID, r.Platform}]; c > 0 {
					ref.Components = c
					n.SharesChanged = append(n.SharesChanged, ref)
				}
			}
			if len(n.Uncalculated) > 0 || len(n.Mismatch) > 0 || n.DeductionsChanged || len(n.SharesChanged) > 0 {
				out = append(out, n)
			}
		}
		return nil
	})
	return out, mapSQLOverflow(err)
}

// uncalculatedStatementRows 是按结算单填了到账、还没算的行（结算期 → "账号 × 平台"）。
func uncalculatedStatementRows(ctx context.Context, q db.Querier) (map[int64]map[accountPlatform]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT period_id, account_id, platform FROM period_accounts
		WHERE bank_source = ? AND bank_amount_fen IS NOT NULL AND calculated_at IS NULL`, BankStatement)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]map[accountPlatform]bool{}
	for rows.Next() {
		var period int64
		var key accountPlatform
		if err := rows.Scan(&period, &key.AccountID, &key.Platform); err != nil {
			return nil, err
		}
		if out[period] == nil {
			out[period] = map[accountPlatform]bool{}
		}
		out[period][key] = true
	}
	return out, rows.Err()
}

// deductionsChangedPeriods 是扣除项在计算之后改过的期（同 deductionsChangedIn，一次查全部）。
func deductionsChangedPeriods(ctx context.Context, q db.Querier) (map[int64]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT pa.period_id FROM period_accounts pa JOIN periods p ON p.id = pa.period_id
		WHERE pa.calculated_at IS NOT NULL AND COALESCE(pa.deductions_revision, 0) <> p.deductions_revision`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// sharesDriftAll 是各期已经计算的行里分成设置变了的组件个数（结算期 → "账号 × 平台" → 个数），口径同详情的 SharesDrift。
func (s *Service) sharesDriftAll(ctx context.Context, q db.Querier, sums []Summary) (map[int64]map[accountPlatform]int, error) {
	out := map[int64]map[accountPlatform]int{}
	listings, err := s.loadListings(ctx, q)
	if err != nil {
		return nil, err
	}
	byKey := make(map[accountPlatform][]listingInfo)
	for _, l := range listings {
		key := accountPlatform{l.AccountID, l.Platform}
		byKey[key] = append(byKey[key], l)
	}
	for _, sum := range sums {
		var keys []accountPlatform
		for _, r := range sum.Accounts {
			if r.Calculated() {
				keys = append(keys, accountPlatform{r.AccountID, r.Platform})
			}
		}
		if len(keys) == 0 {
			continue
		}
		frozen, err := s.loadFrozenRecords(ctx, q, sum.Period.ID)
		if err != nil {
			return nil, err
		}
		frozenShares, err := s.loadFrozenShareEntries(ctx, q, sum.Period.ID)
		if err != nil {
			return nil, err
		}
		shares, err := s.Catalog.AllSharesOn(ctx, q, sum.Period.EndDay)
		if err != nil {
			return nil, err
		}
		for _, key := range keys {
			if d := sharesDrift(byKey[key], frozen, frozenShares, shares); d != nil {
				if out[sum.Period.ID] == nil {
					out[sum.Period.ID] = map[accountPlatform]int{}
				}
				out[sum.Period.ID][key] = d.Components
			}
		}
	}
	return out, nil
}

// BankMissingRows 是 sum 里该催录到账的行：有流水、还没录到账（AccountRow.MissingBank），并且不是在等网易——
// 这个"账号 × 平台"读成功过结算单、而网易还没出这个月的，不催（结算单出了会自动填）；出了却没填上（同月多张、状态或金额用不了）
// 的照催；从没读成功过结算单的（读不到、还没接上）照旧催。
func BankMissingRows(sum Summary, checks *StatementChecks) []AccountRow {
	var out []AccountRow
	for _, r := range sum.Accounts {
		if !r.MissingBank() {
			continue
		}
		if checks != nil && checks.Read(r.AccountID, r.Platform) &&
			checks.Check(sum.Period.Label(), r.AccountID, r.Platform, nil).State == StatementNone {
			continue
		}
		out = append(out, r)
	}
	return out
}
