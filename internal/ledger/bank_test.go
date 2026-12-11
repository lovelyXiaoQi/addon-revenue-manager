package ledger

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/flow"
)

// sharesOf 列出这一期每一笔应得："组件 × 平台/成员:金额"，按 listing、成员排。
func (w *world) sharesOf() string {
	w.t.Helper()
	rows, err := w.conn.Query(`SELECT COALESCE(listing_id, 0), member_id, earned_fen FROM period_shares WHERE period_id = ?
		ORDER BY listing_id, member_id`, w.period.ID)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var listing, member, fen int64
		if err := rows.Scan(&listing, &member, &fen); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%d/%d:%d", listing, member, fen))
	}
	return strings.Join(out, " ")
}

// 原样再存一次同样的到账金额：什么都不做，不清计算、不写审计。（审阅报告 F2：修之前算好的分成被清掉，应得随之减少。）
func TestSameBankAmountIsANoOp(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.setBank("账号 1", "pc", 100_000)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	before := w.sharesOf()
	rec := &auditCapture{}
	w.svc.Audit = rec.hook
	w.setBank("账号 1", "pc", 100_000)
	if err := w.svc.SetBankAmount(ctx, w.period.ID, w.account["账号 2"], "pe", nil, nil); err != nil { // 本来就没录
		t.Fatal(err)
	}
	if after := w.sharesOf(); after != before || !w.row(w.detail(), "账号 1", "pc").Calculated() || len(rec.details) != 0 {
		t.Fatalf("没变就什么都不做：%s → %s，审计 %v", before, after, rec.details)
	}
}

// 已经计算的改成另一个金额：在定格的钻石和比例上重新分配，不看之后改了的比例和流水；想用现在的，要点重新计算。
// （审阅报告 F2：修之前改一次到账就清掉定格，再算就换成了新的比例。）
func TestBankChangeRedistributesOnFrozenData(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.setBank("账号 1", "pc", 100_000) // 齿轮工坊电脑版：甲 40%、乙 40%、丙 20%
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	// 算完以后：比例改成丁 100%（生效日在这一期里），流水也变了。
	if _, err := w.cat.SetShares(ctx, w.component["账号 1/齿轮工坊"], "2026-11-01",
		[]catalog.ShareInput{{MemberID: w.member["丁"], RatioBps: 10000}}, "", nil); err != nil {
		t.Fatal(err)
	}
	more := map[bjtime.Day]flow.Totals{"2026-11-01": {OrderCount: 20, GrossDiamonds: 800_000, NetDiamonds: 800_000}}
	if err := w.fl.SaveRange(ctx, w.listing["账号 1/pc/齿轮工坊"], "2026-11-01", "2026-11-01", more); err != nil {
		t.Fatal(err)
	}
	w.setBank("账号 1", "pc", 250_001)
	d := w.detail()
	r := w.row(d, "账号 1", "pc")
	if !r.Calculated() || *r.DistributableFen != 250_001 || *r.CompanyFen != 0 || r.TotalDiamonds != 412_800 {
		t.Fatalf("一直是已计算，定格的钻石不变：%+v", r)
	}
	if got := w.memberTotals(d); got["甲"] != 100_001 || got["乙"] != 100_000 || got["丙"] != 50_000 || got["丁"] != 0 {
		t.Fatalf("按定格的比例重新分配：%v", got)
	}
	// 重新分配和"当时用同样的数据、按新金额计算"一分不差。
	fresh := newWorld(t)
	fresh.setBank("账号 1", "pc", 250_001)
	if _, err := fresh.svc.Calculate(ctx, fresh.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := w.sharesOf(), fresh.sharesOf(); got != want {
		t.Fatalf("重新分配：%s\n重新计算：%s", got, want)
	}
	// 想用现在的比例和流水：重新计算。
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got := w.memberTotals(w.detail()); got["丁"] != 250_001 || got["甲"] != 0 {
		t.Fatalf("重新计算用现在的：%v", got)
	}
}

// rowState 是一个"账号 × 平台"在库里的样子：到账、可分配、公账，每一笔应得（listing/成员/比例:金额），
// 定格记录里每行的钻石和分得（没参与分成的是 -）。两个 world 的编号相同，可以直接比。
func (w *world) rowState(account, platform string) string {
	w.t.Helper()
	acct := w.account[account]
	var bank, dist, company sql.NullInt64
	if err := w.conn.QueryRow(`SELECT bank_amount_fen, distributable_fen, company_fen FROM period_accounts
		WHERE period_id = ? AND account_id = ? AND platform = ?`, w.period.ID, acct, platform).Scan(&bank, &dist, &company); err != nil {
		w.t.Fatal(err)
	}
	out := []string{fmt.Sprintf("到账 %v 可分配 %v 公账 %v；应得", bank.Int64, dist.Int64, company.Int64)}
	rows, err := w.conn.Query(`SELECT listing_id, member_id, ratio_bps, earned_fen FROM period_shares
		WHERE period_id = ? AND account_id = ? AND platform = ? ORDER BY listing_id, member_id`, w.period.ID, acct, platform)
	if err != nil {
		w.t.Fatal(err)
	}
	for rows.Next() {
		var listing, member, bps, fen int64
		if err := rows.Scan(&listing, &member, &bps, &fen); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%d/%d/%d:%d", listing, member, bps, fen))
	}
	rows.Close()
	out = append(out, "；定格")
	rows, err = w.conn.Query(`SELECT pr.listing_id, pr.net_diamonds, pr.earned_fen FROM period_records pr
		JOIN listings l ON l.id = pr.listing_id JOIN components c ON c.id = l.component_id
		WHERE pr.period_id = ? AND c.account_id = ? AND l.platform = ? ORDER BY pr.listing_id`, w.period.ID, acct, platform)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var listing, net int64
		var earned sql.NullInt64
		if err := rows.Scan(&listing, &net, &earned); err != nil {
			w.t.Fatal(err)
		}
		e := "-"
		if earned.Valid {
			e = fmt.Sprint(earned.Int64)
		}
		out = append(out, fmt.Sprintf("%d/%d:%s", listing, net, e))
	}
	return strings.Join(out, " ")
}

// checkRow 检查一个已计算的"账号 × 平台"自己是否对得上：各笔应得之和 = 可分配额，可分配额 + 公账 = 到账，
// 定格记录里每行的分得 = 这一行各笔应得之和（没有应得的行为空）。
func (w *world) checkRow(account, platform, when string) {
	w.t.Helper()
	acct := w.account[account]
	var bank, dist, company, shares int64
	if err := w.conn.QueryRow(`SELECT bank_amount_fen, distributable_fen, company_fen,
		COALESCE((SELECT SUM(earned_fen) FROM period_shares ps WHERE ps.period_id = pa.period_id AND ps.account_id = pa.account_id
		          AND ps.platform = pa.platform), 0)
		FROM period_accounts pa WHERE period_id = ? AND account_id = ? AND platform = ?`, w.period.ID, acct, platform).
		Scan(&bank, &dist, &company, &shares); err != nil {
		w.t.Fatal(err)
	}
	if shares != dist || dist+company != bank {
		w.t.Errorf("%s：到账 %d、可分配 %d、公账 %d，各笔应得之和 %d", when, bank, dist, company, shares)
	}
	var bad int
	if err := w.conn.QueryRow(`SELECT COUNT(*) FROM period_records pr
		JOIN listings l ON l.id = pr.listing_id JOIN components c ON c.id = l.component_id
		WHERE pr.period_id = ? AND c.account_id = ? AND l.platform = ?
		  AND pr.earned_fen IS NOT (SELECT SUM(earned_fen) FROM period_shares ps WHERE ps.period_id = pr.period_id AND ps.listing_id = pr.listing_id)`,
		w.period.ID, acct, platform).Scan(&bad); err != nil {
		w.t.Fatal(err)
	}
	if bad != 0 {
		w.t.Errorf("%s：定格记录里有 %d 行的分得与应得对不上：%s", when, bad, w.rowState(account, platform))
	}
}

// 已经计算的行，到账不管改过几次、改成什么（包括 0、从 0 改起、改到 0 再改回来），库里的应得、可分配、公账和定格记录
// 里的分得，都与"用同样的数据直接按最后这个金额计算"一分不差。账号 2 手机版：田园厨房（乙 60%、丁 40%）、旅行背包
// （丙 100%），另有一件没登记的作品，它那部分留在公账。
func TestRedistributeMatchesFreshCalculation(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		steps []int64 // 第一个是计算时的到账，后面依次改成这些
	}{
		{"改成另一个金额", []int64{528_561, 500_000}},
		{"改到 0", []int64{528_561, 0}},
		{"从 0 改起", []int64{0, 528_561}},
		{"改到 0 再改回来", []int64{528_561, 0, 528_561}},
		{"从 0 改成 1 分", []int64{0, 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			w.setBank("账号 2", "pe", c.steps[0])
			if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
				t.Fatal(err)
			}
			w.checkRow("账号 2", "pe", fmt.Sprintf("按 %d 计算", c.steps[0]))
			for _, fen := range c.steps[1:] {
				w.setBank("账号 2", "pe", fen)
				w.checkRow("账号 2", "pe", fmt.Sprintf("改成 %d", fen))
			}
			last := c.steps[len(c.steps)-1]
			fresh := newWorld(t)
			fresh.setBank("账号 2", "pe", last)
			if _, err := fresh.svc.Calculate(ctx, fresh.period.ID, nil); err != nil {
				t.Fatal(err)
			}
			if got, want := w.rowState("账号 2", "pe"), fresh.rowState("账号 2", "pe"); got != want {
				t.Errorf("重新分配：%s\n直接计算：%s", got, want)
			}
		})
	}
}

// 按 0 计算的"账号 × 平台"：参与分成的每一笔都存成金额 0 的应得（比例定格下来）。别处看到的：成员应得里多了参与
// 分成、应得 0 的成员，按结算期抵扣多了 0/0/0 的一期，定格记录里参与分成的行分得 0（没参与的仍为空）；各种合计、
// 结余、年终结算都不变。
func TestZeroAmountCalculationFreezesParticipants(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.setBank("账号 2", "pe", 0)
	res, err := w.svc.Calculate(ctx, w.period.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.DistributableFen != 0 || res.CompanyFen != 0 || fmt.Sprint(res.ByMember) != fmt.Sprintf("map[%d:0 %d:0 %d:0]",
		w.member["乙"], w.member["丙"], w.member["丁"]) {
		t.Fatalf("计算结果（审计详情的 members 由它来）：%+v", res)
	}
	d := w.detail()
	if r := w.row(d, "账号 2", "pe"); !r.Calculated() || *r.DistributableFen != 0 || *r.CompanyFen != 0 || r.RegisteredDiamonds != 1_511_200 {
		t.Fatalf("%+v", r)
	}
	for _, rec := range d.Records {
		participates := rec.ListingID == w.listing["账号 2/pe/田园厨房"] || rec.ListingID == w.listing["账号 2/pe/旅行背包"]
		if rec.AccountID == w.account["账号 2"] && (participates != (rec.EarnedFen != nil) || (participates && *rec.EarnedFen != 0)) {
			t.Fatalf("定格记录：%+v", rec)
		}
	}
	if got := w.memberTotals(d); len(got) != 3 || got["乙"] != 0 || got["丙"] != 0 || got["丁"] != 0 {
		t.Fatalf("成员应得：%v", got)
	}
	// 结算期列表的汇总同一口径：这三位"这一期有应得记录"（金额 0）。只有 income.view.own 的人按它判断看不看得到这一期。
	sums, err := w.svc.Summaries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if e := sums[0].Earned; len(e) != 3 || e[w.member["乙"]] != 0 || e[w.member["丙"]] != 0 || e[w.member["丁"]] != 0 {
		t.Fatalf("汇总里的应得：%v", e)
	}
	payouts, err := w.svc.Payouts(ctx, w.member["丁"])
	if err != nil {
		t.Fatal(err)
	}
	if p := payouts[w.member["丁"]]; len(p) != 1 || p[0].EarnedFen != 0 || p[0].PaidFen != 0 || p[0].UnpaidFen != 0 {
		t.Fatalf("按结算期抵扣：%+v", p)
	}
	bals, err := w.svc.Balances(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bals {
		if b.EarnedFen != 0 || b.BalanceFen != 0 {
			t.Fatalf("结余：%+v", b)
		}
	}
	w.deactivate("丙") // 停用、这一年只有 0 分的应得行、没打过款：年终结算照样列出（有过应得行，L1）
	rows, err := w.svc.YearEnd(ctx, 2026, 0)
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, r := range rows {
		listed = listed || r.MemberID == w.member["丙"]
		if r.EarnedFen != 0 {
			t.Fatalf("年终结算：%+v", rows)
		}
	}
	if !listed {
		t.Fatalf("有 0 分应得行的停用成员也要列出：%+v", rows)
	}
	// 照样能改到账、能重新计算；改成真实金额就按定格的比例分。
	w.setBank("账号 2", "pe", 528_561)
	if got := w.memberTotals(w.detail()); got["乙"] == 0 || got["丙"] == 0 || got["丁"] == 0 {
		t.Fatalf("从 0 改起：%v", got)
	}
}

// 计算时这个"账号 × 平台"没有一件设了比例（没有参与分成的）：改成什么金额都是整笔留在公账、一笔应得都没有；
// 算完以后才补设的比例不算（要用它就重新计算）。
func TestNothingRegisteredStaysWithCompany(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	for _, name := range []string{"账号 3/星辉矿业", "账号 3/方块家具"} {
		var setID int64
		if err := w.conn.QueryRow(`SELECT id FROM share_sets WHERE component_id = ?`, w.component[name]).Scan(&setID); err != nil {
			t.Fatal(err)
		}
		if err := w.cat.DeleteShareSet(ctx, w.component[name], setID); err != nil {
			t.Fatal(err)
		}
	}
	w.setBank("账号 3", "pe", 100_000)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.cat.SetShares(ctx, w.component["账号 3/星辉矿业"], "2026-03-01",
		[]catalog.ShareInput{{MemberID: w.member["甲"], RatioBps: 10000}}, "", nil); err != nil {
		t.Fatal(err)
	}
	for _, fen := range []int64{0, 55_555, 100_000} {
		w.setBank("账号 3", "pe", fen)
		w.checkRow("账号 3", "pe", fmt.Sprintf("改成 %d", fen))
		if r := w.row(w.detail(), "账号 3", "pe"); *r.DistributableFen != 0 || *r.CompanyFen != fen || r.RegisteredDiamonds != 0 {
			t.Fatalf("改成 %d：%+v", fen, r)
		}
		if s := w.sharesOf(); s != "" {
			t.Fatalf("改成 %d：不该有应得 %s", fen, s)
		}
	}
}
