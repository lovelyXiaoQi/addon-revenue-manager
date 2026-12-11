package ledger

import (
	"database/sql"
	"testing"
)

// 跨版本对拍的随机场景（scenario_dump_test.go）平时跑的那一半：没有扣除项时，新建的期不照抄任何扣除项；算过的每一行税费、共有
// 成本、组件成本都是 0，到账 = 可分配 + 公账，成员应得之和 = 可分配；定格的记录里分到的 = 应得、没有组件成本；没有定格的扣除项和
// 扣除金额。种子少、年份短。
func TestScenarioWithoutDeductions(t *testing.T) {
	seeds := 2
	if testing.Short() {
		seeds = 1
	}
	for seed := 1; seed <= seeds; seed++ {
		conn, _, calculated := runScenario(t, uint64(seed), 2025, 2026)
		if calculated == 0 {
			t.Fatalf("种子 %d：一行都没算", seed)
		}
		for _, table := range []string{"period_deductions", "period_deduction_snapshot", "period_deduction_amounts"} {
			if n := countOf(t, conn, `SELECT COUNT(*) FROM `+table); n != 0 {
				t.Fatalf("种子 %d：%s 有 %d 行", seed, table, n)
			}
		}
		rows, err := conn.Query(`SELECT pa.period_id, pa.account_id, pa.platform, pa.bank_amount_fen, pa.distributable_fen, pa.company_fen,
			COALESCE(pa.tax_fen, 0), COALESCE(pa.cost_fen, 0), COALESCE(pa.component_cost_fen, 0),
			(SELECT COALESCE(SUM(ps.earned_fen), 0) FROM period_shares ps WHERE ps.period_id = pa.period_id AND ps.account_id = pa.account_id
			 AND ps.platform = pa.platform)
			FROM period_accounts pa WHERE pa.calculated_at IS NOT NULL`)
		if err != nil {
			t.Fatal(err)
		}
		checked := 0
		for rows.Next() {
			var period, account int64
			var platform string
			var bank, dist, company sql.NullInt64
			var tax, cost, comp, members int64
			if err := rows.Scan(&period, &account, &platform, &bank, &dist, &company, &tax, &cost, &comp, &members); err != nil {
				t.Fatal(err)
			}
			if tax != 0 || cost != 0 || comp != 0 || !bank.Valid || bank.Int64 != dist.Int64+company.Int64 || members != dist.Int64 {
				t.Fatalf("种子 %d 期 %d 账号 %d %s：到账 %v 可分配 %v 公账 %v 应得 %d 扣除 %d/%d/%d", seed, period, account, platform,
					bank, dist, company, members, tax, cost, comp)
			}
			checked++
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		if checked == 0 {
			t.Fatalf("种子 %d：最后一行算过的都没有", seed)
		}
		if n := countOf(t, conn, `SELECT COUNT(*) FROM period_records WHERE component_cost_fen IS NOT NULL
			OR (earned_fen IS NULL) <> (allotted_fen IS NULL) OR allotted_fen <> earned_fen`); n != 0 {
			t.Fatalf("种子 %d：定格的记录里分到的和应得不一样、或者有组件成本：%d 行", seed, n)
		}
	}
}

func countOf(t *testing.T, conn *sql.DB, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := conn.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
