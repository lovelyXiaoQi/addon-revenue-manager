package ledger

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"arris/internal/db"
)

// stmt 插一张网易结算单（金额是编的）：lastSeen 不早于这个"账号 × 平台"的 last_ok_at 才算还列着。
func (w *world) stmt(account, platform, month, id string, income, tax int64, status string, lastSeen int64) int64 {
	w.t.Helper()
	res, err := w.conn.Exec(`INSERT INTO netease_statements (account_id, platform, netease_id, month, income_fen, tax_fen, play_plan_fen,
		incentive_fen, available_fen, tech_service_fee_fen, total_usage_fen, total_diamond, adjust_diamond, status, type, op_time,
		first_seen_at, last_seen_at) VALUES (?, ?, ?, ?, ?, ?, 0, 0, 0, 100, 0, 0, 0, ?, 'company_owned', '', 1, ?)`,
		w.account[account], platform, id, month, income, tax, status, lastSeen)
	if err != nil {
		w.t.Fatal(err)
	}
	n, _ := res.LastInsertId()
	return n
}

func (w *world) statementRead(account, platform string, lastOK int64) {
	w.t.Helper()
	if _, err := w.conn.Exec(`INSERT INTO netease_statement_reads (account_id, platform, first_ok_at, last_ok_at) VALUES (?, ?, 1, ?)
		ON CONFLICT (account_id, platform) DO UPDATE SET last_ok_at = excluded.last_ok_at`, w.account[account], platform, lastOK); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) rowExtra(d *Detail, account, platform string) RowExtra {
	w.t.Helper()
	for i, r := range d.Accounts {
		if r.AccountID == w.account[account] && r.Platform == platform {
			return d.Extras[i]
		}
	}
	w.t.Fatalf("没有 %s/%s", account, platform)
	return RowExtra{}
}

// 按网易结算单自动填到账：M 月的结算单填 M 月期（不存在、晚于库里最晚的期时才建，照抄上一期的扣除项）；到账 = 税前 − 税 −
// 技术服务费 − 使用费；只填还列着、同月只有一张、状态能用的；手动录过的、算过的不动（不一致时标出）；结算单变了而到账是它填的、
// 还没算的跟着更新；早于库里最晚的期、又不存在的月不建；改回结算单的数；待处理的"到账未录"在等网易时不催。
func TestFillFromStatements(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rec := &auditRecorder{t: t}
	w.svc.Audit = rec.hook
	var events []BankFilled
	w.svc.OnBankFilled = func(_ context.Context, q db.Querier, e BankFilled) error {
		if _, ok := q.(*sql.Tx); !ok {
			t.Errorf("通知应在填到账的事务里记：%T", q)
		}
		events = append(events, e)
		return nil
	}
	for _, a := range []string{"账号 1", "账号 2"} {
		w.statementRead(a, "pe", 10)
	}
	w.statementRead("账号 1", "pc", 10)
	pe1 := w.stmt("账号 1", "pe", "2026-11", "s1", 700_000, 36_468, "applying", 10) // 到账 700000 − 36468 − 100 = 663432
	w.stmt("账号 2", "pe", "2026-11", "s2a", 500_000, 0, "applying", 10)
	w.stmt("账号 2", "pe", "2026-11", "s2b", 510_000, 0, "applying", 10) // 同月两张：有歧义
	w.stmt("账号 3", "pe", "2026-11", "s3", 300_000, 0, "need_modify", 10)
	w.stmt("账号 1", "pe", "2026-10", "old", 900_000, 0, "pay_success", 10) // 2026-10 期不存在、早于库里最晚的期（2026-11）
	dec := w.stmt("账号 1", "pe", "2026-12", "s12", 5_100, 0, "applying", 10)
	w.stmt("账号 2", "pe", "2026-12", "gone", 7_000, 0, "applying", 5) // 已经不列了

	// 待处理：账号 1 电脑版读成功过结算单、网易还没出：在等，不催；出了还没填的、有歧义的、状态用不了的照催。
	sums, _ := w.svc.Summaries(ctx)
	checks, _ := w.svc.StatementChecks(ctx)
	var missing []string
	for _, sum := range sums {
		if sum.Period.Label() == "2026-11" {
			for _, r := range BankMissingRows(sum, checks) {
				missing = append(missing, r.AccountLabel+"/"+r.Platform)
			}
		}
	}
	if strings.Join(missing, " ") != "账号 1/pe 账号 2/pe 账号 3/pe" {
		t.Fatalf("到账未录：%v", missing)
	}

	n, err := w.svc.FillFromStatements(ctx)
	if err != nil || n != 2 {
		t.Fatalf("填了 %d 行：%v", n, err)
	}
	d := w.detail()
	if r := w.row(d, "账号 1", "pe"); r.BankAmountFen == nil || *r.BankAmountFen != 663_432 || r.Calculated() {
		t.Fatalf("%+v", r)
	}
	if x := w.rowExtra(d, "账号 1", "pe"); x.BankSource != BankStatement || x.BankStatementID != pe1 || x.Statement.State != StatementMatch {
		t.Fatalf("%+v", x)
	}
	if x := w.rowExtra(d, "账号 2", "pe"); x.Statement.State != StatementAmbiguous || x.Statement.Count != 2 || x.BankSource != "" {
		t.Fatalf("%+v", x)
	}
	if x := w.rowExtra(d, "账号 3", "pe"); x.Statement.State != StatementUnusable {
		t.Fatalf("%+v", x)
	}
	if n := w.count(`SELECT COUNT(*) FROM periods WHERE year = 2026 AND month = 10`); n != 0 {
		t.Fatal("早于库里最晚的期的不往回建")
	}
	p12, err := periodByMonthIn(ctx, w.conn, 2026, 12)
	if err != nil || p12 == nil {
		t.Fatalf("2026-12 应建出来：%v", err)
	}
	if len(events) != 2 || events[0].PeriodLabel != "2026-11" || events[0].NewPeriod || events[1].PeriodLabel != "2026-12" || !events[1].NewPeriod ||
		events[1].StatementID != dec || events[1].AccountLabel != "账号 1" {
		t.Fatalf("通知：%+v", events)
	}
	audits := strings.Join(rec.calls, "\n")
	if !strings.Contains(audits, `income.period_created|2026-12|`) || !strings.Contains(audits, `"source":"statement"`) {
		t.Fatalf("审计：%s", audits)
	}
	rec.calls, events = nil, nil
	if n, _ := w.svc.FillFromStatements(ctx); n != 0 || len(events) != 0 {
		t.Fatal("再填一次什么都不做")
	}

	// 手动录过的不动：账号 1 电脑版录 100，结算单后来出了（136224），不一致。
	w.setBank("账号 1", "pc", 100)
	w.stmt("账号 1", "pc", "2026-11", "spc", 136_324, 0, "applying", 10)
	if n, _ := w.svc.FillFromStatements(ctx); n != 0 {
		t.Fatal("手动录过的不动")
	}
	d = w.detail()
	if x := w.rowExtra(d, "账号 1", "pc"); x.BankSource != BankManual || x.Statement.State != StatementMismatch || *x.Statement.AmountFen != 136_224 {
		t.Fatalf("%+v", x)
	}
	// 改回结算单的数。
	if err := w.svc.SetBankFromStatement(ctx, w.period.ID, w.account["账号 1"], "pc", nil); err != nil {
		t.Fatal(err)
	}
	d = w.detail()
	if r, x := w.row(d, "账号 1", "pc"), w.rowExtra(d, "账号 1", "pc"); *r.BankAmountFen != 136_224 || x.BankSource != BankStatement ||
		x.Statement.State != StatementMatch {
		t.Fatalf("%+v %+v", r, x)
	}
	for account, code := range map[string]string{"账号 2": "statement_ambiguous", "账号 3": "statement_unusable"} {
		if err := w.svc.SetBankFromStatement(ctx, w.period.ID, w.account[account], "pe", nil); codeOf(err) != code {
			t.Errorf("%s：%v", account, err)
		}
	}
	if err := w.svc.SetBankFromStatement(ctx, p12.ID, w.account["账号 1"], "pc", nil); codeOf(err) != "statement_missing" {
		t.Fatalf("%v", err)
	}

	// 结算单变了：到账是它填的、还没算的跟着更新。
	w.exec(`UPDATE netease_statements SET income_fen = 700100 WHERE id = ?`, pe1)
	if n, _ := w.svc.FillFromStatements(ctx); n != 1 || *w.row(w.detail(), "账号 1", "pe").BankAmountFen != 663_532 {
		t.Fatal("没算的跟着更新")
	}
	// 算过以后结算单又变了：不动，标出不一致。
	w.setBank("账号 1", "pe", 663_432) // 管理员改回（来源变手动）
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE netease_statements SET income_fen = 700000 WHERE id = ?`, pe1)
	if err := w.svc.SetBankFromStatement(ctx, w.period.ID, w.account["账号 1"], "pe", nil); err != nil { // 金额一样，只换来源
		t.Fatal(err)
	}
	w.exec(`UPDATE netease_statements SET income_fen = 700500 WHERE id = ?`, pe1)
	if n, _ := w.svc.FillFromStatements(ctx); n != 0 {
		t.Fatal("算过的不动")
	}
	d = w.detail()
	if r, x := w.row(d, "账号 1", "pe"), w.rowExtra(d, "账号 1", "pe"); !r.Calculated() || *r.BankAmountFen != 663_432 ||
		x.Statement.State != StatementMismatch || x.BankSource != BankStatement {
		t.Fatalf("%+v %+v", r, x)
	}
	notes, err := w.svc.PeriodNotes(ctx, "2026-12-07")
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, n := range notes {
		if len(n.Mismatch) > 0 {
			kinds = append(kinds, n.Period.Label()+" mismatch")
		}
		if len(n.Uncalculated) > 0 {
			kinds = append(kinds, n.Period.Label()+" uncalculated")
		}
	}
	if strings.Join(kinds, ",") != "2026-11 mismatch" {
		t.Fatalf("待处理：%v", kinds) // 2026-12 还没结束，不算"待计算"
	}
}
