package ledger

// 扣除项评审（r6）的复现，断言改成现在的行为：用了扣除项的期改、清一个算过的行的到账整期作废，没算过的行录到账、自动填不动别的
// 行；指向没在算的行、组件的扣除项不扣、不
// 报错、标出没落上；自动填不往回建期、到账 0 也填；新期只抄按比例的项；手动录和结算单一样的数来源变手动；按
// 结算单填的行结算单后来用不了时进待处理；重新计算的审计不拿没有前值的行按 0 算差。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"arris/internal/bjtime"
	"arris/internal/db"
	"arris/internal/flow"
)

// deductionItemSum 是这一期定格的扣除项 name 在各行上扣的合计。
func (w *world) deductionItemSum(name string) int64 {
	w.t.Helper()
	var n sql.NullInt64
	if err := w.conn.QueryRow(`SELECT SUM(a.amount_fen) FROM period_deduction_amounts a JOIN period_deduction_snapshot s
		ON s.period_id = a.period_id AND s.position = a.position WHERE a.period_id = ? AND s.name = ?`, w.period.ID, name).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n.Int64
}

// assertSettleIdentity：算过的每一行，到账 = 税费 + 共有成本 + 组件成本 + 公账 + 成员应得。
func (w *world) assertSettleIdentity() {
	w.t.Helper()
	rows, err := w.conn.Query(`SELECT pa.account_id, pa.platform, pa.bank_amount_fen, COALESCE(pa.tax_fen, 0), COALESCE(pa.cost_fen, 0),
		COALESCE(pa.component_cost_fen, 0), pa.company_fen,
		(SELECT COALESCE(SUM(earned_fen), 0) FROM period_shares ps WHERE ps.period_id = pa.period_id AND ps.account_id = pa.account_id
		 AND ps.platform = pa.platform) FROM period_accounts pa WHERE pa.period_id = ? AND pa.calculated_at IS NOT NULL`, w.period.ID)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var a int64
		var p string
		var bank, tax, cost, comp, company, members int64
		if err := rows.Scan(&a, &p, &bank, &tax, &cost, &comp, &company, &members); err != nil {
			w.t.Fatal(err)
		}
		if bank != tax+cost+comp+company+members {
			w.t.Fatalf("账号 %d %s：到账 %d ≠ 税 %d + 成本 %d + 组件成本 %d + 公账 %d + 成员 %d", a, p, bank, tax, cost, comp, company, members)
		}
	}
	if err := rows.Err(); err != nil {
		w.t.Fatal(err)
	}
}

// uncalculatedRefs 是待处理里这一期"待计算"的行（"账号 1/pe" 这样）。
func (w *world) uncalculatedRefs() string {
	w.t.Helper()
	notes, err := w.svc.PeriodNotes(context.Background(), bjtime.Of(w.now))
	if err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, n := range notes {
		if n.Period.ID == w.period.ID {
			for _, r := range n.Uncalculated {
				out = append(out, r.AccountLabel+"/"+r.Platform)
			}
		}
	}
	return strings.Join(out, " ")
}

// fourBanks 给四行录到账：账号 1 两个平台、账号 2、账号 3 的手机版。
func fourBanks(w *world) {
	w.setBank("账号 1", "pe", 1_000_000)
	w.setBank("账号 1", "pc", 200_000)
	w.setBank("账号 2", "pe", 800_000)
	w.setBank("账号 3", "pe", 300_000)
}

func (w *world) calcAccepting() {
	w.t.Helper()
	if _, err := w.svc.CalculateWith(context.Background(), w.period.ID, CalcOptions{AcceptIncomplete: true}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) setDeductions(items ...Deduction) {
	w.t.Helper()
	pd, err := w.svc.Deductions(context.Background(), w.period.ID)
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.svc.SetDeductions(context.Background(), w.period.ID, pd.Revision, items); err != nil {
		w.t.Fatal(err)
	}
}

// 用了扣除项的期清掉一行的到账：整期算过的行都作废（定格的扣除一起清掉）、进"待计算"，审计带 period_cleared 和作废的行；重新
// 计算后全部范围的固定金额又整笔扣足。（r6 A.5：原来别的行照旧定格着按四行摊的那份，这一项只扣了一部分，也不提醒。）
func TestClearBankInvalidatesPeriodWithDeductions(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rec := &auditRecorder{t: t}
	w.svc.Audit = rec.hook
	fourBanks(w)
	w.setDeductions(Deduction{Name: "广告费", Stage: StageCost, Kind: DeductionFixed, Value: 300_000},
		Deduction{Name: "增值税", Stage: StageTax, Kind: DeductionPercent, Value: 600})
	w.calcAccepting()
	w.assertSettleIdentity()
	if sum := w.deductionItemSum("广告费"); sum != 300_000 {
		t.Fatalf("算完：%d", sum)
	}
	earnedBefore := membersDetail(w.memberEarned())
	rec.calls = nil
	if err := w.svc.SetBankAmount(ctx, w.period.ID, w.account["账号 1"], "pc", nil, nil); err != nil {
		t.Fatal(err)
	}
	d := w.detail()
	for _, r := range d.Accounts {
		if r.Calculated() {
			t.Fatalf("整期作废：%+v", r)
		}
	}
	if r := w.row(d, "账号 1", "pc"); r.BankAmountFen != nil {
		t.Fatalf("清掉的那一行：%+v", r)
	}
	if n := w.count(`SELECT COUNT(*) FROM period_deduction_amounts WHERE period_id = ?`, w.period.ID) +
		w.count(`SELECT COUNT(*) FROM period_shares WHERE period_id = ?`, w.period.ID); n != 0 {
		t.Fatalf("定格的扣除、应得没清：%d", n)
	}
	a1, a2, a3 := itoa64(w.account["账号 1"]), itoa64(w.account["账号 2"]), itoa64(w.account["账号 3"])
	// previous_members：作废之前各成员的应得（之后重新计算时这些行没有前值，钱的变化在这里接上）。
	previous, err := json.Marshal(earnedBefore)
	if err != nil {
		t.Fatal(err)
	}
	rec.want(w.ids(`income.bank_amounts_set|{period}|{"account_id":` + a1 + `,"amount_fen":null,"calculation_cleared":true,` +
		`"cleared_rows":[{"account_id":` + a1 + `,"platform":"pe"},{"account_id":` + a1 + `,"platform":"pc"},{"account_id":` + a2 +
		`,"platform":"pe"},{"account_id":` + a3 + `,"platform":"pe"}],"period":"2026-11","period_cleared":true,"platform":"pc","previous_fen":200000,` +
		`"previous_members":` + string(previous) + `}`))
	if got := w.uncalculatedRefs(); got != "账号 1/pe 账号 2/pe 账号 3/pe" {
		t.Fatalf("待计算：%s", got)
	}
	w.calcAccepting()
	w.assertSettleIdentity()
	if sum := w.deductionItemSum("广告费"); sum != 300_000 {
		t.Fatalf("重新计算之后：%d", sum)
	}
}

// 用了扣除项的期改一行的到账：整期作废，重新计算后各行按新的到账重新摊；重新计算的审计里没有前值（被作废过）的行不按 0 算差。
func TestChangeBankInvalidatesPeriodWithDeductions(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rec := &auditRecorder{t: t}
	w.svc.Audit = rec.hook
	fourBanks(w)
	w.setDeductions(Deduction{Name: "广告费", Stage: StageCost, Kind: DeductionFixed, Value: 300_000})
	w.calcAccepting()
	if err := w.svc.SetBankAmount(ctx, w.period.ID, w.account["账号 1"], "pe", p64(2_000_000), nil); err != nil {
		t.Fatal(err)
	}
	if got := w.uncalculatedRefs(); got != "账号 1/pe 账号 1/pc 账号 2/pe 账号 3/pe" {
		t.Fatalf("待计算：%s", got)
	}
	rec.calls = nil
	w.calcAccepting()
	w.assertSettleIdentity()
	if sum := w.deductionItemSum("广告费"); sum != 300_000 {
		t.Fatalf("重新计算之后：%d", sum)
	}
	// 账号 1 手机版的到账占 2,000,000 / 3,300,000：摊到 181,818 分。
	var pe int64
	if err := w.conn.QueryRow(`SELECT amount_fen FROM period_deduction_amounts WHERE period_id = ? AND account_id = ? AND platform = 'pe'`,
		w.period.ID, w.account["账号 1"]).Scan(&pe); err != nil || pe != 181_818 {
		t.Fatalf("账号 1 手机版摊到 %d：%v", pe, err)
	}
	if len(rec.calls) != 1 || strings.Contains(rec.calls[0], "previous_members") || strings.Contains(rec.calls[0], "member_changes") {
		t.Fatalf("整期作废过、没有前值：%v", rec.calls)
	}
}

// 重新计算的审计：没有前值的行（被清掉又录回来）不按 0 算差，列在 previous_missing；差只算原来算过的行。
func TestRecalculationAuditSkipsRowsWithoutPrevious(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rec := &auditRecorder{t: t}
	w.svc.Audit = rec.hook
	w.setBank("账号 1", "pe", 663_432)
	w.setBank("账号 2", "pe", 528_561)
	w.calcAccepting()
	// 没有扣除项：清掉账号 2 只作废这一行。
	if err := w.svc.SetBankAmount(ctx, w.period.ID, w.account["账号 2"], "pe", nil, nil); err != nil {
		t.Fatal(err)
	}
	if !w.row(w.detail(), "账号 1", "pe").Calculated() {
		t.Fatal("没有扣除项的期只清这一行")
	}
	w.setBank("账号 2", "pe", 528_561)
	rec.calls = nil
	w.calcAccepting()
	if len(rec.calls) != 1 {
		t.Fatalf("%v", rec.calls)
	}
	call := rec.calls[0]
	missing := `"previous_missing":[{"account_id":` + itoa64(w.account["账号 2"]) + `,"platform":"pe"}]`
	if !strings.Contains(call, missing) || !strings.Contains(call, `"member_changes":[]`) {
		t.Fatalf("审计：%s", call)
	}
	// 原来各成员的应得只算账号 1 手机版的（齿轮工坊：甲、乙、丙），没有丁（只在账号 2、3）。
	var detail struct {
		Previous []struct {
			MemberID int64 `json:"member_id"`
		} `json:"previous_members"`
	}
	if err := json.Unmarshal([]byte(call[strings.LastIndex(call, "|")+1:]), &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Previous) != 3 {
		t.Fatalf("前值只算原来算过的行：%s", call)
	}
	for _, m := range detail.Previous {
		if m.MemberID == w.member["丁"] {
			t.Fatalf("前值只算原来算过的行：%s", call)
		}
	}
}

// 范围是某个"账号 × 平台"的固定金额，那一行没录到账：计算照过，这一项不扣、不报错，详情里标成没落上（applied 为假）。
func TestRowFixedOnUnbankedRowIsNotApplied(t *testing.T) {
	w := newWorld(t)
	w.setBank("账号 1", "pe", 1_000_000)
	w.setDeductions(Deduction{Name: "账号3推广", Stage: StageCost, Kind: DeductionFixed, Value: 50_000, AccountID: w.account["账号 3"], Platform: "pe"},
		Deduction{Name: "田园宣传", Stage: StageCost, Kind: DeductionFixed, Value: 1_000, ComponentID: w.component["账号 2/田园厨房"]},
		Deduction{Name: "增值税", Stage: StageTax, Kind: DeductionPercent, Value: 600})
	d := w.detail()
	if d.DeductionsError != nil || len(d.DeductionsApplied) != 3 || d.DeductionsApplied[0] || d.DeductionsApplied[1] || !d.DeductionsApplied[2] {
		t.Fatalf("预览：%v %v", d.DeductionsError, d.DeductionsApplied)
	}
	w.calcAccepting()
	d = w.detail()
	if w.deductionItemSum("账号3推广") != 0 || w.deductionItemSum("田园宣传") != 0 || d.DeductionsApplied[0] || d.DeductionsApplied[1] ||
		!d.DeductionsApplied[2] {
		t.Fatalf("算完：%v", d.DeductionsApplied)
	}
	// 账号 3 录了到账（没算过的行，别的行不动）、重新计算：这一项落上了。
	w.setBank("账号 3", "pe", 300_000)
	w.calcAccepting()
	if d := w.detail(); w.deductionItemSum("账号3推广") != 50_000 || !d.DeductionsApplied[0] || d.DeductionsApplied[1] {
		t.Fatalf("录了到账以后：%v", d.DeductionsApplied)
	}
}

// 自动填不往回建期：库里已有 2026-11 期，2025-01 起每个月的结算单都只填已有的 2026-11；往回补出一天（全 0 的）流水之后再填一次，
// 也不会建出老的期。（r6 B.2：原来按最早的流水所在的月为下限，补一天流水就一口气建出几十个期、都进"待计算"。）
func TestBackfillDoesNotCreateOldPeriods(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	var events []BankFilled
	w.svc.OnBankFilled = func(_ context.Context, _ db.Querier, e BankFilled) error { events = append(events, e); return nil }
	w.statementRead("账号 1", "pe", 10)
	for y := 2025; y <= 2026; y++ {
		for m := 1; m <= 11; m++ {
			label := Period{Year: y, Month: m}.Label()
			w.stmt("账号 1", "pe", label, "s"+label, 500_000, 0, "pay_success", 10)
		}
	}
	if n, err := w.svc.FillFromStatements(ctx); err != nil || n != 1 || len(events) != 1 || events[0].PeriodLabel != "2026-11" || events[0].NewPeriod {
		t.Fatalf("第一次：%d %v %+v", n, err, events)
	}
	if n := w.count(`SELECT COUNT(*) FROM periods`); n != 1 {
		t.Fatalf("结算期 %d 个", n)
	}
	events = nil
	if err := w.fl.SaveRange(ctx, w.listing["账号 1/pe/齿轮工坊"], "2025-03-05", "2025-03-05", map[bjtime.Day]flow.Totals{}); err != nil {
		t.Fatal(err)
	}
	if n, err := w.svc.FillFromStatements(ctx); err != nil || n != 0 || len(events) != 0 || w.count(`SELECT COUNT(*) FROM periods`) != 1 {
		t.Fatalf("补了一天流水之后：%d %v %+v", n, err, events)
	}
	// 晚于库里最晚的期的照建。
	w.stmt("账号 1", "pe", "2026-12", "s2026-12", 500_000, 0, "pay_success", 10)
	if n, err := w.svc.FillFromStatements(ctx); err != nil || n != 1 || len(events) != 1 || !events[0].NewPeriod || events[0].PeriodLabel != "2026-12" {
		t.Fatalf("新的月份：%d %v %+v", n, err, events)
	}
}

// 库里一个结算期都没有：只建到账大于 0 的结算单里最晚的那个月；之后更晚的月份照建，早的不建。
func TestFillWithoutPeriodsCreatesOnlyLatest(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.exec(`DELETE FROM periods WHERE id = ?`, w.period.ID)
	w.statementRead("账号 1", "pe", 10)
	w.stmt("账号 1", "pe", "2026-09", "s9", 500_000, 0, "pay_success", 10)
	w.stmt("账号 1", "pe", "2026-10", "s10", 400_000, 0, "pay_success", 10)
	w.stmt("账号 1", "pe", "2026-11", "s11", 100, 0, "pay_success", 10) // 到账 0：不够建期
	if n, err := w.svc.FillFromStatements(ctx); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	var months []string
	rows, err := w.conn.Query(`SELECT printf('%04d-%02d', year, month) FROM periods ORDER BY year, month`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var m string
		_ = rows.Scan(&m)
		months = append(months, m)
	}
	rows.Close()
	if strings.Join(months, " ") != "2026-10" {
		t.Fatalf("建了 %v", months)
	}
	w.stmt("账号 1", "pe", "2026-12", "s12", 300_000, 0, "pay_success", 10)
	if n, err := w.svc.FillFromStatements(ctx); err != nil || n != 1 || w.count(`SELECT COUNT(*) FROM periods`) != 2 ||
		w.count(`SELECT COUNT(*) FROM periods WHERE year = 2026 AND month IN (9, 11)`) != 0 {
		t.Fatalf("%d %v", n, err)
	}
}

// 期已存在时到账正好是 0 的结算单填 0（来源结算单，不发通知），这一行就不再催；到账是负数的照催，对照里给出原因。（r6 B.3：
// 原来到账 0 的不填，这一行每期都被催。）
func TestZeroStatementFillsZero(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	var events []BankFilled
	w.svc.OnBankFilled = func(_ context.Context, _ db.Querier, e BankFilled) error { events = append(events, e); return nil }
	for _, a := range []string{"账号 1", "账号 2"} {
		w.statementRead(a, "pe", 10)
	}
	w.statementRead("账号 1", "pc", 10)
	w.stmt("账号 1", "pe", "2026-11", "pe11", 700_000, 0, "pay_success", 10)
	w.stmt("账号 1", "pc", "2026-11", "pc11", 0, 0, "pay_success", 10) // 税前 0、技术服务费 100 → 到账 −100
	w.stmt("账号 2", "pe", "2026-11", "a2", 100, 0, "pay_success", 10) // 税前 1 元、技术服务费 1 元 → 到账 0
	if n, err := w.svc.FillFromStatements(ctx); err != nil || n != 2 || len(events) != 1 || events[0].AccountLabel != "账号 1" {
		t.Fatalf("%d %v %+v", n, err, events)
	}
	d := w.detail()
	if r, x := w.row(d, "账号 2", "pe"), w.rowExtra(d, "账号 2", "pe"); r.BankAmountFen == nil || *r.BankAmountFen != 0 ||
		x.BankSource != BankStatement || x.Statement.State != StatementMatch {
		t.Fatalf("到账 0：%+v %+v", r, x)
	}
	if x := w.rowExtra(d, "账号 1", "pc"); x.Statement.State != StatementUnusable || x.Statement.Reason != UnusableNegative {
		t.Fatalf("负数：%+v", x.Statement)
	}
	sums, _ := w.svc.Summaries(ctx)
	checks, _ := w.svc.StatementChecks(ctx)
	var missing []string
	for _, sum := range sums {
		if sum.Period.ID == w.period.ID {
			for _, r := range BankMissingRows(sum, checks) {
				missing = append(missing, r.AccountLabel+"/"+r.Platform)
			}
		}
	}
	if strings.Join(missing, " ") != "账号 1/pc 账号 3/pe" {
		t.Fatalf("还在催的：%v", missing)
	}
	// 状态不对的原因是 bad_status（先于金额）；超出上限的是 too_large。
	w.stmt("账号 3", "pe", "2026-11", "a3", 0, 0, "fail", 10)
	w.statementRead("账号 3", "pe", 10)
	w.stmt("账号 2", "pc", "2026-11", "big", maxFen+100, 0, "pay_success", 10)
	checks, _ = w.svc.StatementChecks(ctx)
	if c := checks.Check("2026-11", w.account["账号 3"], "pe", nil); c.Reason != UnusableBadStatus {
		t.Fatalf("%+v", c)
	}
	if c := checks.Check("2026-11", w.account["账号 2"], "pc", nil); c.Reason != UnusableTooLarge {
		t.Fatalf("%+v", c)
	}
	if c := checks.Check("2026-11", w.account["账号 1"], "pe", nil); c.Reason != "" {
		t.Fatalf("用得了的没有原因：%+v", c)
	}
}

// 新期只抄"最近的上一期"（按年月）里按比例的项：固定金额、组件成本、指向已停用账号的不抄。
func TestCopyOnlyPercentDeductions(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.setDeductions(
		Deduction{Name: "增值税", Stage: StageTax, Kind: DeductionPercent, Value: 600},
		Deduction{Name: "账号3专项", Stage: StageCost, Kind: DeductionFixed, Value: 1000, AccountID: w.account["账号 3"], Platform: "pe"},
		Deduction{Name: "账号3比例", Stage: StageCost, Kind: DeductionPercent, Value: 100, AccountID: w.account["账号 3"], Platform: "pe"},
		Deduction{Name: "账号2比例", Stage: StageCost, Kind: DeductionPercent, Value: 200, AccountID: w.account["账号 2"], Platform: "pe"},
		Deduction{Name: "房租", Stage: StageCost, Kind: DeductionFixed, Value: 1000},
		Deduction{Name: "宣传", Stage: StageCost, Kind: DeductionPercent, Value: 1000, ComponentID: w.component["账号 1/齿轮工坊"]},
	)
	w.exec(`UPDATE netease_accounts SET is_active = 0 WHERE id = ?`, w.account["账号 3"])
	old, err := w.svc.CreatePeriod(ctx, 2026, 5, nil) // 比 11 月早：没有上一期
	if err != nil {
		t.Fatal(err)
	}
	next, err := w.svc.CreatePeriod(ctx, 2026, 12, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := w.svc.Deductions(ctx, old.ID)
	b, _ := w.svc.Deductions(ctx, next.ID)
	var names []string
	for _, d := range b.Items {
		names = append(names, d.Name)
	}
	if len(a.Items) != 0 || strings.Join(names, ",") != "增值税,账号2比例" {
		t.Fatalf("2026-05 抄到 %d 项；2026-12 抄到 %v", len(a.Items), names)
	}
	if items, from, exists, err := DeductionsFor(ctx, w.conn, 2027, 1); err != nil || exists || from != "2026-12" || len(items) != 2 {
		t.Fatalf("预估用的那一份：%+v %s %v %v", items, from, exists, err)
	}
}

// 手动录了和结算单一样的金额：来源改成手动（记审计），之后结算单变了也不自动改。
func TestManualSameAmountBecomesManual(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rec := &auditRecorder{t: t}
	w.svc.Audit = rec.hook
	w.statementRead("账号 1", "pe", 10)
	id := w.stmt("账号 1", "pe", "2026-11", "s1", 700_000, 36_468, "applying", 10) // 到账 663432
	if n, err := w.svc.FillFromStatements(ctx); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	rec.calls = nil
	w.setBank("账号 1", "pe", 663_432)
	rec.want(w.ids(`income.bank_amounts_set|{period}|{"account_id":{账号 1},"amount_fen":663432,"period":"2026-11","platform":"pe","previous_fen":663432,"source":"manual"}`))
	if x := w.rowExtra(w.detail(), "账号 1", "pe"); x.BankSource != BankManual || x.BankStatementID != 0 {
		t.Fatalf("%+v", x)
	}
	w.setBank("账号 1", "pe", 663_432)
	rec.wantNone("已经是手动的同样金额")
	w.exec(`UPDATE netease_statements SET income_fen = 700100 WHERE id = ?`, id)
	if n, _ := w.svc.FillFromStatements(ctx); n != 0 || *w.row(w.detail(), "账号 1", "pe").BankAmountFen != 663_432 {
		t.Fatal("手动的不自动改")
	}
}

// 按结算单填的、还没算的行，那张结算单后来用不了、同月多出一张或者网易不再列出：待处理里算"到账与结算单不一致"，计算不拦，对照如实。
func TestStatementGoneFlagsMismatch(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.statementRead("账号 1", "pe", 10)
	w.statementRead("账号 2", "pe", 10)
	w.statementRead("账号 3", "pe", 10)
	s1 := w.stmt("账号 1", "pe", "2026-11", "s1", 700_000, 0, "applying", 10)
	w.stmt("账号 2", "pe", "2026-11", "s2", 500_000, 0, "applying", 10)
	w.stmt("账号 3", "pe", "2026-11", "s3", 300_000, 0, "applying", 10)
	if n, err := w.svc.FillFromStatements(ctx); err != nil || n != 3 {
		t.Fatalf("%d %v", n, err)
	}
	mismatch := func() string {
		notes, err := w.svc.PeriodNotes(ctx, bjtime.Of(w.now))
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, n := range notes {
			for _, r := range n.Mismatch {
				out = append(out, r.AccountLabel)
			}
		}
		return strings.Join(out, " ")
	}
	if got := mismatch(); got != "" {
		t.Fatalf("%s", got)
	}
	w.exec(`UPDATE netease_statements SET status = 'need_modify' WHERE id = ?`, s1) // 用不了
	w.stmt("账号 2", "pe", "2026-11", "s2b", 510_000, 0, "applying", 10)              // 有歧义
	w.statementRead("账号 3", "pe", 20)                                               // 不再列出
	if got := mismatch(); got != "账号 1 账号 2 账号 3" {
		t.Fatalf("待处理：%s", got)
	}
	d := w.detail()
	if w.rowExtra(d, "账号 1", "pe").Statement.State != StatementUnusable || w.rowExtra(d, "账号 2", "pe").Statement.State != StatementAmbiguous ||
		w.rowExtra(d, "账号 3", "pe").Statement.State != StatementNone {
		t.Fatal("对照如实")
	}
	w.calcAccepting() // 不拦
	if got := mismatch(); got != "" {
		t.Fatalf("算过之后（定格的到账就是它）：%s", got)
	}
}

// threeBanksWithDeductions 录三行到账（账号 3 空着）、设扣除项（宣传落在账号 3 的星辉矿业上，账号 3 没录时落不上）、算。
func threeBanksWithDeductions(w *world) {
	w.t.Helper()
	w.setBank("账号 1", "pe", 1_000_000)
	w.setBank("账号 1", "pc", 200_000)
	w.setBank("账号 2", "pe", 800_000)
	w.setDeductions(Deduction{Name: "广告费", Stage: StageCost, Kind: DeductionFixed, Value: 300_000},
		Deduction{Name: "增值税", Stage: StageTax, Kind: DeductionPercent, Value: 600},
		Deduction{Name: "宣传", Stage: StageCost, Kind: DeductionFixed, Value: 20_000, ComponentID: w.component["账号 3/星辉矿业"]})
	w.calcAccepting()
	if w.uncalculatedRefs() != "" || w.deductionItemSum("广告费") != 300_000 || w.deductionItemSum("宣传") != 0 {
		w.t.Fatal("算完")
	}
}

// 算完（用了扣除项）以后，按结算单自动填补上一行原来空着的到账：只写那一行，别的行定格的原样、审计不带 period_cleared；这一期进
// 待计算；结算单又变了（这一行还没算）照样只改这一行。重新计算时整期重摊。
func TestFillAfterCalculationKeepsFrozenRows(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rec := &auditRecorder{t: t}
	w.svc.Audit = rec.hook
	var events []BankFilled
	w.svc.OnBankFilled = func(_ context.Context, _ db.Querier, e BankFilled) error { events = append(events, e); return nil }
	threeBanksWithDeductions(w)
	before := w.frozenFingerprint()
	w.statementRead("账号 3", "pe", 10)
	id := w.stmt("账号 3", "pe", "2026-11", "s3", 300_100, 0, "pay_success", 10) // 到账 300000
	rec.calls = nil
	for _, income := range []int64{300_100, 310_100} {
		w.exec(`UPDATE netease_statements SET income_fen = ? WHERE id = ?`, income, id)
		if n, err := w.svc.FillFromStatements(ctx); err != nil || n != 1 {
			t.Fatalf("%d %v", n, err)
		}
		if got := w.frozenFingerprint(); got != before {
			t.Fatalf("别的行定格的变了：\n%s\n%s", before, got)
		}
		if *w.row(w.detail(), "账号 3", "pe").BankAmountFen != income-100 {
			t.Fatal("这一行跟着结算单")
		}
	}
	if len(rec.calls) != 2 || strings.Contains(strings.Join(rec.calls, "\n"), "period_cleared") ||
		strings.Contains(strings.Join(rec.calls, "\n"), "calculation_cleared") || len(events) != 2 {
		t.Fatalf("审计：%v；通知：%+v", rec.calls, events)
	}
	if got := w.uncalculatedRefs(); got != "账号 3/pe" {
		t.Fatalf("待计算：%s", got)
	}
	w.checkFrozenWhole("自动填之后")
	w.calcAccepting()
	w.assertSettleIdentity()
	if w.deductionItemSum("广告费") != 300_000 || w.deductionItemSum("宣传") != 20_000 || w.uncalculatedRefs() != "" {
		t.Fatal("重新计算时整期重摊")
	}
}

// 管理员给没算过的行录到账、改金额、补 0、清掉：同上，别的行定格的原样；改一个算过的行才整期作废。
func TestBankOnUncalculatedRowKeepsFrozenRows(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rec := &auditRecorder{t: t}
	w.svc.Audit = rec.hook
	threeBanksWithDeductions(w)
	before := w.frozenFingerprint()
	for _, step := range []struct {
		fen  *int64
		want string
	}{{p64(300_000), "账号 3/pe"}, {p64(310_000), "账号 3/pe"}, {p64(0), "账号 3/pe"}, {nil, ""}} {
		rec.calls = nil
		if err := w.svc.SetBankAmount(ctx, w.period.ID, w.account["账号 3"], "pe", step.fen, nil); err != nil {
			t.Fatal(err)
		}
		if got := w.frozenFingerprint(); got != before {
			t.Fatalf("%v：别的行定格的变了", step.fen)
		}
		if len(rec.calls) != 1 || strings.Contains(rec.calls[0], "period_cleared") || strings.Contains(rec.calls[0], "calculation_cleared") {
			t.Fatalf("审计：%v", rec.calls)
		}
		if got := w.uncalculatedRefs(); got != step.want {
			t.Fatalf("%v：待计算 %s", step.fen, got)
		}
		w.checkFrozenWhole("录没算过的行之后")
	}
	// 改一个算过的行：整期作废。
	rec.calls = nil
	w.setBank("账号 2", "pe", 810_000)
	if got := w.uncalculatedRefs(); got != "账号 1/pe 账号 1/pc 账号 2/pe" || len(rec.calls) != 1 || !strings.Contains(rec.calls[0], `"period_cleared":true`) {
		t.Fatalf("待计算 %s；审计 %v", got, rec.calls)
	}
}

// memberEarned 是这一期各成员现在的应得合计（新版算的，带 listing 的）。
func (w *world) memberEarned() map[int64]int64 {
	w.t.Helper()
	out := map[int64]int64{}
	rows, err := w.conn.Query(`SELECT member_id, SUM(earned_fen) FROM period_shares WHERE period_id = ? AND listing_id IS NOT NULL GROUP BY member_id`,
		w.period.ID)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var m, fen int64
		if err := rows.Scan(&m, &fen); err != nil {
			w.t.Fatal(err)
		}
		out[m] = fen
	}
	return out
}

// 有人提前建了一个还没开始的、靠后的期（2027-06）：算"库里最晚的期"时不看它，中间的月份照常按结算单建期；还是不往回建。
func TestFillIgnoresUnstartedPeriods(t *testing.T) {
	w := newWorld(t) // 今天 2026-12-07，库里有 2026-11
	ctx := context.Background()
	if _, err := w.svc.CreatePeriod(ctx, 2027, 6, nil); err != nil {
		t.Fatal(err)
	}
	w.statementRead("账号 1", "pe", 10)
	w.stmt("账号 1", "pe", "2026-10", "s10", 500_000, 0, "applying", 10) // 早于最晚的已经开始的期：不建
	w.stmt("账号 1", "pe", "2026-12", "s12", 500_000, 0, "applying", 10)
	w.stmt("账号 1", "pe", "2027-07", "s07", 500_000, 0, "applying", 10)
	if n, err := w.svc.FillFromStatements(ctx); err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	var months []string
	rows, err := w.conn.Query(`SELECT printf('%04d-%02d', year, month) FROM periods ORDER BY year, month`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var m string
		_ = rows.Scan(&m)
		months = append(months, m)
	}
	rows.Close()
	if strings.Join(months, " ") != "2026-11 2026-12 2027-06 2027-07" {
		t.Fatalf("结算期：%v", months)
	}
	// 只有还没开始的期：当作一个都没有，只建到账大于 0 的里最晚的那个月。
	w2 := newWorld(t)
	w2.exec(`DELETE FROM periods WHERE id = ?`, w2.period.ID)
	if _, err := w2.svc.CreatePeriod(ctx, 2027, 6, nil); err != nil {
		t.Fatal(err)
	}
	w2.statementRead("账号 1", "pe", 10)
	w2.stmt("账号 1", "pe", "2026-10", "s10", 500_000, 0, "applying", 10)
	w2.stmt("账号 1", "pe", "2026-11", "s11", 400_000, 0, "applying", 10)
	if n, err := w2.svc.FillFromStatements(ctx); err != nil || n != 1 ||
		w2.count(`SELECT COUNT(*) FROM periods WHERE year = 2026 AND month = 11`) != 1 ||
		w2.count(`SELECT COUNT(*) FROM periods WHERE year = 2026 AND month = 10`) != 0 {
		t.Fatalf("只有还没开始的期：%d %v", n, err)
	}
}

// 详情里每一项全期扣了多少：算过、算后没改过时是定格的合计；算后改过、没算过时是预览的合计；没落上的、算不下去时为 nil。
func TestDeductionAmountsInDetail(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.setBank("账号 1", "pe", 1_000_000)
	w.setBank("账号 2", "pe", 800_000)
	w.setDeductions(Deduction{Name: "增值税", Stage: StageTax, Kind: DeductionPercent, Value: 600},
		Deduction{Name: "广告费", Stage: StageCost, Kind: DeductionFixed, Value: 300_000},
		Deduction{Name: "账号3推广", Stage: StageCost, Kind: DeductionFixed, Value: 50_000, AccountID: w.account["账号 3"], Platform: "pe"})
	amounts := func() string {
		d := w.detail()
		var out []string
		for _, a := range d.DeductionsAmounts {
			if a == nil {
				out = append(out, "nil")
			} else {
				out = append(out, itoa64(*a))
			}
		}
		return strings.Join(out, ",")
	}
	if got := amounts(); got != "108000,300000,nil" {
		t.Fatalf("预览：%s", got)
	}
	w.calcAccepting()
	if got := amounts(); got != "108000,300000,nil" {
		t.Fatalf("定格：%s", got)
	}
	w.setDeductions(Deduction{Name: "增值税", Stage: StageTax, Kind: DeductionPercent, Value: 300},
		Deduction{Name: "广告费", Stage: StageCost, Kind: DeductionFixed, Value: 300_000},
		Deduction{Name: "账号3推广", Stage: StageCost, Kind: DeductionFixed, Value: 50_000, AccountID: w.account["账号 3"], Platform: "pe"})
	if got := amounts(); got != "54000,300000,nil" {
		t.Fatalf("算后改过、看预览：%s", got)
	}
	w.setDeductions(Deduction{Name: "增值税", Stage: StageTax, Kind: DeductionPercent, Value: 300},
		Deduction{Name: "房租", Stage: StageCost, Kind: DeductionFixed, Value: 5_000_000})
	d := w.detail()
	if got := amounts(); got != "nil,nil" || d.DeductionsError == nil || d.DeductionsErrorIndex == nil || *d.DeductionsErrorIndex != 1 {
		t.Fatalf("算不下去：%s %v", got, d.DeductionsError)
	}
	_, err := w.svc.CalculateWith(ctx, w.period.ID, CalcOptions{AcceptIncomplete: true})
	var ie *ItemError
	if !errors.As(err, &ie) || ie.Index != 1 || codeOf(err) != "deduction_exceeds_bank" {
		t.Fatalf("计算：%v", err)
	}
}
