package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/catalog"
)

// 收益预估的接口（数字全是编的）。测试时钟的"今天"是 2027-01-15（2027-01 期：2026-12-22 至 2027-01-22）。
//
//	账号 1：甲 120 万钻、乙 30 万钻、丙 5 万钻（手机版，都在 2026-12-01，即 2026-12 期：2026-11-22 至 2026-12-22），电脑版丁 412,800 钻；
//	        甲 Frank 40% / 小明 60%，乙 司马某 100%，丙没设比例（留在公账）；结算类型个人代扣代缴。
//	2026-11 期（2026-10-23 至 2026-11-21）甲 100 万钻；网易 2026-11 的手机版结算单 income 4000.00、畅玩计划 130.00、激励 300.00
//	→ A = 3570.00，W = 5250.00，e = 32%。
type estimateEnv struct {
	*adminEnv
	acct              int64
	jia, yi, bing, pc int64
}

func newEstimateEnv(t *testing.T) *estimateEnv {
	e := &estimateEnv{adminEnv: newAdminEnv(t)}
	e.acct = e.addAccount("账号 1", 0)
	e.jia = e.addComponent(e.acct, "4600000000000000001", "甲", "pe")
	e.yi = e.addComponent(e.acct, "4600000000000000002", "乙", "pe")
	e.bing = e.addComponent(e.acct, "4600000000000000003", "丙", "pe")
	e.pc = e.addComponent(e.acct, "4600000000000000004", "丁", "pc")
	e.addFlow(e.jia, "pe", "2026-12-01", 10, 1_200_000, 0)
	e.addFlow(e.yi, "pe", "2026-12-01", 10, 300_000, 0)
	e.addFlow(e.bing, "pe", "2026-12-01", 10, 50_000, 0)
	e.addFlow(e.pc, "pc", "2026-12-01", 10, 412_900, 100)
	e.addFlow(e.jia, "pe", "2026-11-01", 10, 1_000_000, 0)
	e.coverFlows("2026-10-23", "2026-11-21")
	e.coverFlows("2026-11-22", "2026-12-22")
	e.setShares(e.jia, "2026-03-01", catalog.ShareInput{MemberID: memberFrank, RatioBps: 4000}, catalog.ShareInput{MemberID: memberWalter, RatioBps: 6000})
	e.setShares(e.yi, "2026-03-01", catalog.ShareInput{MemberID: memberSM, RatioBps: 10000})
	if _, err := e.conn.Exec(`UPDATE netease_accounts SET pay_type = 'individual_withhold' WHERE id = ?`, e.acct); err != nil {
		t.Fatal(err)
	}
	e.addStatement("pe", "s-2026-11-pe", "2026-11", 400_000, 13_000, 30_000, 1_010_000)
	return e
}

func (e *estimateEnv) addStatement(platform, neteaseID, month string, income, playPlan, incentive, totalDiamond int64) {
	e.t.Helper()
	if _, err := e.conn.Exec(`INSERT INTO netease_statements (account_id, platform, netease_id, month, income_fen, tax_fen, play_plan_fen,
		incentive_fen, available_fen, tech_service_fee_fen, total_usage_fen, total_diamond, adjust_diamond, status, type, op_time,
		first_seen_at, last_seen_at) VALUES (?, ?, ?, ?, ?, 0, ?, ?, ?, 0, 0, ?, 0, 'applying', 'individual_withhold', '2026-12-10 08:00:00', 1, 1)`,
		e.acct, platform, neteaseID, month, income, playPlan, incentive, income, totalDiamond); err != nil {
		e.t.Fatal(err)
	}
}

func (e *estimateEnv) estimate(c *client, period string) (estimateView, []byte) {
	e.t.Helper()
	var v estimateView
	path := "/api/estimate"
	if period != "" {
		path += "?period=" + period
	}
	r := c.get(path).wantStatus(http.StatusOK)
	r.decode(&v)
	return v, r.body
}

func accountOf(t *testing.T, v estimateView, platform string) estimateAccountView {
	t.Helper()
	for _, a := range v.Accounts {
		if a.Platform == platform {
			return a
		}
	}
	t.Fatalf("没有 %s：%+v", platform, v.Accounts)
	return estimateAccountView{}
}

// 一个已经结束的期（2026-12）：费率从 2026-11 的结算单反推（32%）；模型、激励、税；电脑版只给流水；已经结束的期不外推；每人预估
// 应得和把同一个税后数当成到账交给正式结算算出来的一模一样——结算日之后改过比例也一样（评审 L2：比例取结算日那天生效的）。
func TestEstimateEndedPeriodMatchesSettlement(t *testing.T) {
	e := newEstimateEnv(t)
	e.setShares(e.jia, "2027-01-01", catalog.ShareInput{MemberID: memberFrank, RatioBps: 10000}) // 结算日之后才生效
	v, raw := e.estimate(e.c, "2026-12")
	if v.Period != "2026-12" || v.StartDay != "2026-11-22" || v.EndDay != "2026-12-22" || v.ThroughDay == nil || *v.ThroughDay != "2026-12-22" ||
		v.DaysTotal != 31 || v.DaysCounted != 31 || v.TodaySyncedAt != nil || v.Window != "period" || len(v.Accounts) != 2 {
		t.Fatalf("%s", raw)
	}
	pe := accountOf(t, v, "pe")
	m := pe.Model
	if !pe.Supported || pe.PayType == nil || *pe.PayType != "individual_withhold" || pe.Diamonds != 1_550_000 || pe.FlowFen != 1_550_000 ||
		!pe.Flow.Complete || m == nil {
		t.Fatalf("手机版：%+v", pe)
	}
	if m.EcoRatePPM != 320_000 || m.EcoRateSource != "derived" || m.EcoRateDerived == nil || m.EcoRateDerived.Month != "2026-11" ||
		*m.EcoRateDerived.AFen != 357_000 || *m.EcoRateDerived.WFen != 525_000 || m.EcoRateDerived.Window != "period" ||
		len(m.Lookback) != 3 || m.Lookback[1].Reason != "no_statement" {
		t.Fatalf("费率：%+v %+v", m, m.Lookback)
	}
	// W = 805000；分成 = 805000 × 0.68 = 547400；激励 1000 + 100 + 200 元；税前 6774.00；税 16% = 1083.84。
	if m.SDiamonds != 1_550_000 || m.WFen != 805_000 || m.ShareFen != 547_400 || m.ModuleIncentiveFen != 110_000 || m.FlowIncentiveFen != 20_000 ||
		m.IncentivesFen != 130_000 || m.Capped || m.Main != "with_incentives" || m.PretaxFen != 677_400 || m.TaxFen != 108_384 ||
		m.AfterTaxFen != 569_016 || m.WithoutIncentives.PretaxFen != 547_400 || m.Projection.ElapsedDays != 31 ||
		m.Projection.ProjectedDiamonds != nil || m.Projection.CrossesCap {
		t.Fatalf("模型：%+v", m)
	}
	if len(m.Items) != 3 || m.Items[0].ComponentID != e.jia || m.Items[0].IncomeFen != 428_400 || m.Items[0].Tier != 3 || m.Items[0].ShareRatePPM != 525_000 ||
		m.Items[2].ComponentID != e.bing || m.Items[2].IncentiveFen != 0 {
		t.Fatalf("各件：%+v", m.Items)
	}
	pc := accountOf(t, v, "pc")
	if pc.Supported || pc.Model != nil || pc.Diamonds != 412_800 || pc.GrossDiamonds != 412_900 || pc.FlowFen != 412_800 {
		t.Fatalf("电脑版：%+v", pc)
	}
	// 每人预估应得：569016 当成到账、按今天生效的比例分（丙没设比例，那部分留在公账）。
	if v.CompanyFen == nil || *v.CompanyFen != m.CompanyFen || m.DistributableFen+m.CompanyFen != 569_016 {
		t.Fatalf("公账：%v %+v", v.CompanyFen, m)
	}

	// 同一个数交给正式结算：建 2026-12 期、录手机版到账、计算，成员应得逐人逐笔对得上。
	p := settleCreatePeriod(t, e.c, 2026, 12)
	r := e.c.do(http.MethodPut, "/api/periods/"+itoa(p)+"/accounts/"+itoa(e.acct)+"/pe", map[string]any{"bank_amount_fen": m.AfterTaxFen})
	r.wantStatus(http.StatusNoContent)
	e.c.post("/api/periods/"+itoa(p)+"/calculate", nil).wantStatus(http.StatusOK)
	var d periodDetailView
	e.c.get("/api/periods/" + itoa(p)).wantStatus(http.StatusOK).decode(&d)
	if len(d.MemberShares) != len(v.Members) || len(v.Members) != 3 || v.Members[1].MemberID != memberWalter {
		t.Fatalf("成员：%+v\n%+v", d.MemberShares, v.Members)
	}
	for i, ms := range d.MemberShares {
		em := v.Members[i]
		if em.MemberID != ms.MemberID || em.EstimatedFen != ms.EarnedFen || em.MemberName != ms.MemberName || len(em.Items) != len(ms.Items) {
			t.Fatalf("第 %d 位：%+v ≠ %+v", i, em, ms)
		}
		for j, it := range ms.Items {
			if em.Items[j].ComponentID != *it.ComponentID || em.Items[j].EstimatedFen != it.EarnedFen || em.Items[j].RatioBps != *it.RatioBps ||
				em.Items[j].Platform != it.Platform {
				t.Fatalf("第 %d 位第 %d 笔：%+v ≠ %+v", i, j, em.Items[j], it)
			}
		}
	}
	if d.CompanyFen != *v.CompanyFen {
		t.Fatalf("公账：%d ≠ %d", d.CompanyFen, *v.CompanyFen)
	}
	// 预估不写库：没有新的结算期、审计、定格。
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action LIKE 'income.estimate%'`); n != 0 {
		t.Fatalf("%d", n)
	}
}

func settleCreatePeriod(t *testing.T, c *client, year, month int) int64 {
	t.Helper()
	var p periodView
	c.post("/api/periods", map[string]any{"year": year, "month": month}).wantStatus(http.StatusOK).decode(&p)
	return p.ID
}

// 本期（2027-01，到昨天 2027-01-14）：流水不齐时标出缺哪件、缺几天，外推时这些日子不算已过的天数；今天的流水不计入，只给拉到的时刻；
// 没有能反推的月份（2026-12 的结算单还没出、2026-11 的那段日子按自然月不齐）时用 30%；手动设了用手动的。
func TestEstimateCurrentPeriodFlagsAndRates(t *testing.T) {
	e := newEstimateEnv(t)
	e.addFlow(e.jia, "pe", "2027-01-05", 5, 20_000, 0)
	e.addFlow(e.jia, "pe", "2027-01-15", 1, 999, 0) // 今天：不计入
	e.coverFlows("2026-12-23", "2027-01-14")
	if _, err := e.conn.Exec(`DELETE FROM flow_daily WHERE listing_id = ? AND day = '2027-01-10'`, e.listingID(e.yi, "pe")); err != nil {
		t.Fatal(err)
	}
	// 2026-11 的自然月（11-01 至 11-30）里丙缺一天（11-25）：按自然月反推无效。
	if _, err := e.conn.Exec(`DELETE FROM flow_daily WHERE listing_id = ? AND day = '2026-11-25'`, e.listingID(e.bing, "pe")); err != nil {
		t.Fatal(err)
	}
	v, raw := e.estimate(e.c, "")
	if v.Period != "2027-01" || v.StartDay != "2026-12-23" || v.EndDay != "2027-01-22" || *v.ThroughDay != "2027-01-14" || v.DaysCounted != 23 ||
		v.DaysTotal != 31 || v.TodaySyncedAt == nil || *v.TodaySyncedAt != e.clock.Now().Unix() {
		t.Fatalf("%s", raw)
	}
	pe := accountOf(t, v, "pe")
	if pe.Diamonds != 20_000 || pe.Flow.Complete || pe.Flow.Incomplete != 1 || pe.Flow.MissingDays != 1 || pe.Flow.BadDays != 1 ||
		len(pe.Flow.Gaps) != 1 || pe.Flow.Gaps[0].ComponentID != e.yi || pe.Flow.Gaps[0].Ranges[0] != "2027-01-10" {
		t.Fatalf("流水：%+v", pe.Flow)
	}
	m := pe.Model
	if m.Projection.ElapsedDays != 22 || m.EcoRateSource != "derived" || m.EcoRateDerived.Month != "2026-11" ||
		m.Lookback[0].Month != "2026-12" || m.Lookback[0].Reason != "no_statement" {
		t.Fatalf("%+v", m)
	}
	// 2026-11 的结算单按自然月（11-01 至 11-30）：丙缺 11-25，反推无效 → 30%。
	e.c.do(http.MethodPut, "/api/estimate/settings", map[string]any{"window": "natural"}).wantStatus(http.StatusOK)
	v, _ = e.estimate(e.c, "")
	m = accountOf(t, v, "pe").Model
	if v.Window != "natural" || m.EcoRatePPM != 300_000 || m.EcoRateSource != "default" || m.EcoRateDerived != nil ||
		m.Lookback[1].Reason != "flow_incomplete" || m.Lookback[1].From != "2026-11-01" || m.Lookback[1].To != "2026-11-30" {
		t.Fatalf("%+v", m)
	}
	// 手动设了：用手动的，不再往前找。
	e.c.do(http.MethodPut, "/api/estimate/settings", map[string]any{"eco_rate_ppm": 350_000}).wantStatus(http.StatusOK)
	v, _ = e.estimate(e.c, "")
	if m = accountOf(t, v, "pe").Model; m.EcoRatePPM != 350_000 || m.EcoRateSource != "manual" || len(m.Lookback) != 0 {
		t.Fatalf("%+v", m)
	}
	// 还没开始的期：through_day 为 null，全是 0。
	v, raw = e.estimate(e.c, "2027-03")
	if v.ThroughDay != nil || v.DaysCounted != 0 || accountOf(t, v, "pe").Diamonds != 0 {
		t.Fatalf("%s", raw)
	}
	e.c.get("/api/estimate?period=2027-1").wantError(http.StatusBadRequest, "bad_period")
	e.c.get("/api/estimate?period=2027-13").wantError(http.StatusBadRequest, "bad_period")
}

// 期中还没到 5000 万钻、外推会过线：主数字用不含激励的那组（含激励的照样给出），每人预估应得跟着主数字走。
func TestEstimateProjectionDropsIncentives(t *testing.T) {
	e := &estimateEnv{adminEnv: newAdminEnv(t)}
	e.acct = e.addAccount("账号 1", 0)
	e.jia = e.addComponent(e.acct, "4600000000000000001", "甲", "pe")
	e.addFlow(e.jia, "pe", "2027-01-05", 100, 40_000_000, 0)
	e.coverFlows("2026-12-23", "2027-01-14")
	e.setShares(e.jia, "2026-03-01", catalog.ShareInput{MemberID: memberFrank, RatioBps: 10000})
	v, raw := e.estimate(e.c, "")
	m := accountOf(t, v, "pe").Model
	// 40,000,000 ÷ 23 × 31 = 53,913,043 ≥ 5000 万。
	if m.Projection.ProjectedDiamonds == nil || *m.Projection.ProjectedDiamonds != 53_913_043 || !m.Projection.CrossesCap || m.Capped ||
		m.Main != "without_incentives" || m.ModuleIncentiveFen != 500_000 || m.WithIncentives.PretaxFen != m.ShareFen+500_000 ||
		m.PretaxFen != m.ShareFen || m.TaxFen != 0 || m.AfterTaxFen != m.ShareFen || m.Projection.CapDiamonds != 50_000_000 {
		t.Fatalf("%s", raw)
	}
	if len(v.Members) != 1 || v.Members[0].EstimatedFen != m.AfterTaxFen {
		t.Fatalf("应得跟着主数字：%+v", v.Members)
	}
}

// 只有 income.view.own：看不到各账号和公账，只有自己那一行和自己的组件；没有收益权限 403。
func TestEstimateOwnScope(t *testing.T) {
	e := newEstimateEnv(t)
	walter := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	v, raw := e.estimate(walter, "2026-12")
	if len(v.Accounts) != 0 || v.CompanyFen != nil || len(v.Members) != 1 || v.Members[0].MemberID != memberWalter ||
		len(v.Members[0].Items) != 1 || v.Members[0].Items[0].ComponentID != e.jia || v.Members[0].EstimatedFen == 0 {
		t.Fatalf("%s", raw)
	}
	onlyMember(t, raw, memberWalter)
	if strings.Contains(string(raw), "569016") || strings.Contains(string(raw), "eco_rate_ppm") {
		t.Fatalf("不该带出账号的数：%s", raw)
	}
	// 绑定的成员这一期没有应得：只有自己一行、0。
	sm := e.loggedIn(e.makeUser("nobody", userOpts{roles: []string{"member"}, member: 3}))
	if _, err := e.conn.Exec(`DELETE FROM share_entries WHERE member_id = 3`); err != nil {
		t.Fatal(err)
	}
	if v, raw := e.estimate(sm, "2026-12"); len(v.Members) != 1 || v.Members[0].EstimatedFen != 0 || len(v.Members[0].Items) != 0 {
		t.Fatalf("%s", raw)
	}
	plain := e.loggedIn(e.makeUser("plain", userOpts{}))
	plain.get("/api/estimate").wantError(http.StatusForbidden, "forbidden")
	plain.get("/api/statements").wantError(http.StatusForbidden, "forbidden")
	walter.get("/api/statements").wantError(http.StatusForbidden, "forbidden")
	walter.get("/api/estimate/settings").wantError(http.StatusForbidden, "forbidden")
}

// 结算单列表：金额是分；两种时间窗的钻石合计、和 total_diamond 的差、流水齐不齐、各自反推的费率（无效写明为什么）；电脑版不反推。
func TestStatementsList(t *testing.T) {
	e := newEstimateEnv(t)
	e.addStatement("pc", "s-2026-11-pc", "2026-11", 50_000, 0, 0, 0)
	if _, err := e.conn.Exec(`INSERT INTO netease_statement_reads (account_id, platform, first_ok_at, last_ok_at, failures, skipped)
		VALUES (?, 'pe', 1, 1, 0, 1)`, e.acct); err != nil {
		t.Fatal(err)
	}
	// 自然月里丙缺一天（11-25）。
	if _, err := e.conn.Exec(`DELETE FROM flow_daily WHERE listing_id = ? AND day = '2026-11-25'`, e.listingID(e.bing, "pe")); err != nil {
		t.Fatal(err)
	}
	var v statementsView
	r := e.c.get("/api/statements").wantStatus(http.StatusOK)
	r.decode(&v)
	if v.Window != "period" || len(v.Statements) != 2 || len(v.Reads) != 1 || v.Reads[0].Skipped != 1 || v.Reads[0].AccountLabel != "账号 1" {
		t.Fatalf("%s", r.body)
	}
	s := v.Statements[0]
	if s.Platform != "pe" || s.IncomeFen != 400_000 || s.PlayPlanFen != 13_000 || s.IncentiveFen != 30_000 || s.TotalDiamond != 1_010_000 ||
		s.AccountLabel != "账号 1" {
		t.Fatalf("%+v", s)
	}
	p, n := s.Compare.Period, s.Compare.Natural
	if p.From != "2026-10-23" || p.To != "2026-11-21" || p.NetDiamonds != 1_000_000 || p.NetDiffBps == nil || *p.NetDiffBps != -99 ||
		!p.Ended || !p.FlowComplete || !p.Valid || p.EcoRatePPM == nil || *p.EcoRatePPM != 320_000 || *p.AFen != 357_000 || *p.WFen != 525_000 {
		t.Fatalf("结算期：%+v", p)
	}
	if n.From != "2026-11-01" || n.To != "2026-11-30" || n.NetDiamonds != 1_000_000 || n.FlowComplete || n.Valid || n.Reason != "flow_incomplete" ||
		n.EcoRatePPM != nil {
		t.Fatalf("自然月：%+v", n)
	}
	pc := v.Statements[1]
	if pc.Platform != "pc" || pc.Compare.Period.Reason != "pc_unsupported" || pc.Compare.Period.AFen != nil || pc.Compare.Period.NetDiffBps != nil {
		t.Fatalf("电脑版：%+v", pc)
	}
	r = e.c.get("/api/statements?platform=pc&account_id=" + itoa(e.acct)).wantStatus(http.StatusOK)
	r.decode(&v)
	if len(v.Statements) != 1 || len(v.Reads) != 0 {
		t.Fatalf("%s", r.body)
	}
	e.c.get("/api/statements?platform=comp").wantError(http.StatusBadRequest, "bad_platform")

	// 结算期详情带出这一期的结算单：手机版有，电脑版有，账号 2 没出是 null。
	other := e.addAccount("账号 2", 1)
	comp := e.addComponent(other, "4600000000000000009", "戊", "pe")
	e.addFlow(comp, "pe", "2026-11-02", 1, 100, 0)
	id := settleCreatePeriod(t, e.c, 2026, 11)
	var d periodDetailView
	e.c.get("/api/periods/" + itoa(id)).wantStatus(http.StatusOK).decode(&d)
	found := 0
	for _, a := range d.Accounts {
		switch {
		case a.AccountID == e.acct && a.Platform == "pe":
			if a.Statement == nil || a.Statement.IncomeFen != 400_000 || a.Statement.PlayPlanFen != 13_000 || a.Statement.IncentiveFen != 30_000 ||
				a.Statement.Status != "applying" || a.Statement.Month != "2026-11" {
				t.Fatalf("%+v", a.Statement)
			}
			found++
		case a.AccountID == other:
			if a.Statement != nil {
				t.Fatalf("没出应为 null：%+v", a.Statement)
			}
			found++
		}
	}
	if found != 2 {
		t.Fatalf("%+v", d.Accounts)
	}
	// 只有 .own 的人：结算期详情里没有账号行，也就没有结算单。
	walter := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	if body := walter.get("/api/periods/" + itoa(id)).wantStatus(http.StatusOK).body; strings.Contains(string(body), "income_fen") {
		t.Fatalf("%s", body)
	}
}

// 设定：读、改（要身份确认、记审计）、和现在一样时不写；不认识的时间窗、超出范围的费率拒绝；没有 income.manage 403。
func TestEstimateSettings(t *testing.T) {
	e := newEstimateEnv(t)
	var st estimateSettingsView
	e.c.get("/api/estimate/settings").wantStatus(http.StatusOK).decode(&st)
	if st.Window != "period" || st.EcoRatePPM != nil {
		t.Fatalf("%+v", st)
	}
	fresh := e.loggedIn(e.admin) // 没做身份确认
	fresh.do(http.MethodPut, "/api/estimate/settings", map[string]any{"window": "natural"}).wantError(http.StatusForbidden, "reauth_required")
	if n := e.count(`SELECT COUNT(*) FROM settings WHERE key = 'estimate'`); n != 0 {
		t.Fatalf("没确认不该改：%d", n)
	}
	e.c.do(http.MethodPut, "/api/estimate/settings", map[string]any{"window": "natural", "eco_rate_ppm": 352_500}).wantStatus(http.StatusOK).decode(&st)
	if st.Window != "natural" || st.EcoRatePPM == nil || *st.EcoRatePPM != 352_500 {
		t.Fatalf("%+v", st)
	}
	var detail string
	if err := e.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = 'income.estimate_settings_updated' AND username = 'frank'`).Scan(&detail); err != nil ||
		detail != `{"eco_rate_ppm":352500,"window":"natural"}` {
		t.Fatalf("审计：%s %v", detail, err)
	}
	e.c.do(http.MethodPut, "/api/estimate/settings", map[string]any{"window": "natural"}).wantStatus(http.StatusOK)
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'income.estimate_settings_updated'`); n != 1 {
		t.Fatalf("一样时不写：%d", n)
	}
	e.c.do(http.MethodPut, "/api/estimate/settings", map[string]any{"eco_rate_ppm": nil}).wantStatus(http.StatusOK).decode(&st)
	if st.EcoRatePPM != nil || st.Window != "natural" {
		t.Fatalf("%+v", st)
	}
	for _, body := range []map[string]any{{"eco_rate_ppm": 1_000_000}, {"eco_rate_ppm": -1}} {
		e.c.do(http.MethodPut, "/api/estimate/settings", body).wantError(http.StatusBadRequest, "bad_eco_rate")
	}
	if r := e.c.do(http.MethodPut, "/api/estimate/settings", map[string]any{"window": "month"}); r.status != http.StatusBadRequest &&
		r.status != http.StatusUnprocessableEntity {
		t.Fatalf("%d %s", r.status, r.body)
	}
	e.makeRole("income-viewer", "income.view.all")
	viewer := e.loggedIn(e.makeUser("viewer", userOpts{roles: []string{"income-viewer"}}))
	viewer.get("/api/estimate/settings").wantError(http.StatusForbidden, "forbidden")
	var list statementsView
	viewer.get("/api/statements").wantStatus(http.StatusOK).decode(&list)
	if _, raw := e.estimate(viewer, "2026-12"); !json.Valid(raw) {
		t.Fatal("看全部的人能看预估")
	}
}

// 评审 L1：外推的分子、分母是同一批日子。本期（2027-01，到 01-14，23 天）甲 01-05 有 3000 万钻、01-10 有 1000 万钻，乙 01-10 没拉
// 全：齐的 22 天里是 3000 万 → 3000 万 ÷ 22 × 31 = 42,272,727，不过线，主数字含激励（只扣天数、不扣钻石会是 5636 万、误判过线）。
// 已经结束的期（2026-12，甲 4700 万、乙缺 3 天）不外推，主数字含激励。
func TestEstimateProjectionUsesCompleteDays(t *testing.T) {
	e := &estimateEnv{adminEnv: newAdminEnv(t)}
	e.acct = e.addAccount("账号 1", 0)
	e.jia = e.addComponent(e.acct, "4600000000000000001", "甲", "pe")
	e.yi = e.addComponent(e.acct, "4600000000000000002", "乙", "pe")
	e.addFlow(e.jia, "pe", "2027-01-05", 100, 30_000_000, 0)
	e.addFlow(e.jia, "pe", "2027-01-10", 100, 10_000_000, 0)
	e.addFlow(e.jia, "pe", "2026-12-01", 100, 47_000_000, 0)
	e.coverFlows("2026-11-22", "2027-01-14")
	for _, day := range []string{"2027-01-10", "2026-12-03", "2026-12-04", "2026-12-05"} {
		if _, err := e.conn.Exec(`DELETE FROM flow_daily WHERE listing_id = ? AND day = ?`, e.listingID(e.yi, "pe"), day); err != nil {
			t.Fatal(err)
		}
	}
	v, raw := e.estimate(e.c, "")
	m := accountOf(t, v, "pe").Model
	if m.SDiamonds != 40_000_000 || m.Projection.ElapsedDays != 22 || m.Projection.ProjectedDiamonds == nil ||
		*m.Projection.ProjectedDiamonds != 42_272_727 || m.Projection.CrossesCap || m.Main != "with_incentives" || m.PretaxFen != m.WithIncentives.PretaxFen {
		t.Fatalf("%s", raw)
	}
	v, raw = e.estimate(e.c, "2026-12")
	m = accountOf(t, v, "pe").Model
	if m.SDiamonds != 47_000_000 || accountOf(t, v, "pe").Flow.BadDays != 3 || m.Projection.ElapsedDays != 28 || m.Projection.ProjectedDiamonds != nil ||
		m.Projection.CrossesCap || m.Main != "with_incentives" || m.ModuleIncentiveFen != 500_000 || m.PretaxFen != m.ShareFen+500_000 {
		t.Fatalf("%s", raw)
	}
}

// 评审 L5、L6：反推和结算期详情只看网易最近一次还列着的结算单；同一个月还列着的不止一张时有歧义——反推不用，结算期详情 statement
// 为 null、statements 列出几张；状态是 need_modify 的不用来反推；反推出来不在 15%～50% 的不用。
func TestEstimateStatementsListedAmbiguousAndStatus(t *testing.T) {
	e := newEstimateEnv(t)
	// 网易读成功过一次（时刻 5）：原来那张 2026-11 的结算单那次还列着；另有一张旧的同月结算单那次已经不列了。
	if _, err := e.conn.Exec(`INSERT INTO netease_statement_reads (account_id, platform, first_ok_at, last_ok_at) VALUES (?, 'pe', 1, 5)`,
		e.acct); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := e.conn.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE netease_statements SET last_seen_at = 5 WHERE netease_id = 's-2026-11-pe'`)
	e.addStatement("pe", "s-2026-11-old", "2026-11", 999_000, 0, 0, 1) // last_seen 1 < 5：已经不列了
	v, _ := e.estimate(e.c, "2026-12")
	if m := accountOf(t, v, "pe").Model; m.EcoRateSource != "derived" || m.EcoRatePPM != 320_000 {
		t.Fatalf("不再列出的不算：%+v", m.Lookback)
	}
	var list statementsView
	e.c.get("/api/statements?platform=pe").wantStatus(http.StatusOK).decode(&list)
	for _, s := range list.Statements {
		switch s.NeteaseID {
		case "s-2026-11-old":
			if s.Listed || s.Compare.Period.Valid || s.Compare.Period.Reason != "not_listed" {
				t.Fatalf("%+v", s)
			}
		case "s-2026-11-pe":
			if !s.Listed || !s.Compare.Period.Valid {
				t.Fatalf("%+v", s)
			}
		}
	}
	id := settleCreatePeriod(t, e.c, 2026, 11)
	row := func() accountRowView {
		t.Helper()
		var d periodDetailView
		e.c.get("/api/periods/" + itoa(id)).wantStatus(http.StatusOK).decode(&d)
		for _, a := range d.Accounts {
			if a.AccountID == e.acct && a.Platform == "pe" {
				return a
			}
		}
		t.Fatal("没有账号 1 手机版")
		return accountRowView{}
	}
	if a := row(); a.Statement == nil || a.Statement.IncomeFen != 400_000 || len(a.Statements) != 1 {
		t.Fatalf("%+v %+v", a.Statement, a.Statements)
	}

	// 网易又列出一张同月的（也还列着）：有歧义。
	e.addStatement("pe", "s-2026-11-new", "2026-11", 410_000, 0, 0, 1)
	exec(`UPDATE netease_statements SET last_seen_at = 5 WHERE netease_id = 's-2026-11-new'`)
	v, _ = e.estimate(e.c, "2026-12")
	if m := accountOf(t, v, "pe").Model; m.EcoRateSource != "default" || m.Lookback[0].Reason != "ambiguous" || m.Lookback[0].AFen != nil {
		t.Fatalf("有歧义：%+v", m.Lookback)
	}
	if a := row(); a.Statement != nil || len(a.Statements) != 2 || a.Statements[0].IncomeFen != 400_000 || a.Statements[1].IncomeFen != 410_000 {
		t.Fatalf("%+v %+v", a.Statement, a.Statements)
	}
	e.c.get("/api/statements?platform=pe").wantStatus(http.StatusOK).decode(&list)
	for _, s := range list.Statements {
		if s.NeteaseID == "s-2026-11-new" && (s.Compare.Period.Valid || s.Compare.Period.Reason != "ambiguous") {
			t.Fatalf("%+v", s)
		}
	}

	// 新的那张不列了，原来那张的状态变成 need_modify：不拿来反推。
	exec(`UPDATE netease_statements SET last_seen_at = 1 WHERE netease_id = 's-2026-11-new'`)
	exec(`UPDATE netease_statements SET status = 'need_modify' WHERE netease_id = 's-2026-11-pe'`)
	v, _ = e.estimate(e.c, "2026-12")
	if m := accountOf(t, v, "pe").Model; m.EcoRateSource != "default" || m.Lookback[0].Reason != "bad_status" || *m.Lookback[0].AFen != 357_000 {
		t.Fatalf("状态：%+v", m.Lookback)
	}
	// 状态恢复，但金额改成反推出来 10%（A = 525000 × 0.9 = 472500）：不在 15%～50%，不用。
	exec(`UPDATE netease_statements SET status = 'pay_success', income_fen = 515500 WHERE netease_id = 's-2026-11-pe'`)
	v, _ = e.estimate(e.c, "2026-12")
	if m := accountOf(t, v, "pe").Model; m.EcoRateSource != "default" || m.Lookback[0].Reason != "out_of_range" {
		t.Fatalf("区间：%+v", m.Lookback)
	}
}

// 评审 L3：预估、结算单列表按"结算期 + 设定 + 流水、争议、结算单、比例的版本"缓存整份结果，几分钟内有效、数据变了马上失效；
// 缓存的是裁剪之前的，只有 .own 的人拿到的仍是裁剪过的。
func TestEstimateCache(t *testing.T) {
	e := newEstimateEnv(t)
	computes := func() int64 { return e.srv.results.computes.Load() }
	v1, _ := e.estimate(e.c, "2026-12")
	n := computes()
	v2, _ := e.estimate(e.c, "2026-12")
	if computes() != n || v2.Members[0].EstimatedFen != v1.Members[0].EstimatedFen {
		t.Fatalf("第二次应命中缓存：%d → %d", n, computes())
	}
	walter := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	v, raw := e.estimate(walter, "2026-12")
	if computes() != n || len(v.Accounts) != 0 || v.CompanyFen != nil || len(v.Members) != 1 || v.Members[0].MemberID != memberWalter {
		t.Fatalf("命中缓存也要裁剪：%s", raw)
	}
	onlyMember(t, raw, memberWalter)
	if v, _ := e.estimate(e.c, "2026-12"); len(v.Accounts) != 2 || len(v.Members) != 3 {
		t.Fatalf("裁剪不能改到缓存里的：%+v", v)
	}
	// 流水变了：马上失效。
	e.addFlow(e.yi, "pe", "2026-12-02", 1, 1000, 0)
	if v, _ := e.estimate(e.c, "2026-12"); computes() != n+1 || accountOf(t, v, "pe").Diamonds != 1_551_000 {
		t.Fatalf("流水变了应重算：%d", computes())
	}
	// 设定变了：马上失效。
	e.c.do(http.MethodPut, "/api/estimate/settings", map[string]any{"eco_rate_ppm": 300_000}).wantStatus(http.StatusOK)
	if v, _ := e.estimate(e.c, "2026-12"); computes() != n+2 || accountOf(t, v, "pe").Model.EcoRateSource != "manual" {
		t.Fatalf("设定变了应重算：%d", computes())
	}
	// 到期：重算。
	e.estimate(e.c, "2026-12")
	if computes() != n+2 {
		t.Fatal("没到期")
	}
	e.clock.Advance(estimateCacheTTL)
	e.estimate(e.c, "2026-12")
	if computes() != n+3 {
		t.Fatalf("到期应重算：%d", computes())
	}
	// 结算单列表：同样缓存，筛选在出口做。
	var list statementsView
	e.c.get("/api/statements").wantStatus(http.StatusOK).decode(&list)
	m := computes()
	e.c.get("/api/statements?platform=pc").wantStatus(http.StatusOK).decode(&list)
	if computes() != m || len(list.Statements) != 0 {
		t.Fatalf("筛选不重算：%d %+v", computes(), list)
	}
	e.addStatement("pc", "s-2026-11-pc", "2026-11", 50_000, 0, 0, 0)
	e.c.get("/api/statements?platform=pc").wantStatus(http.StatusOK).decode(&list)
	if computes() != m+1 || len(list.Statements) != 1 {
		t.Fatalf("结算单变了应重算：%d %+v", computes(), list)
	}
}

// 评审 L3：预估、结算单列表按人、按接口限速：每人每个接口每分钟 30 次，超了 429 rate_limited（带 retry_after），过一会儿补回来。
func TestEstimateReadRateLimit(t *testing.T) {
	e := newEstimateEnv(t)
	for i := range 30 {
		if r := e.c.get("/api/estimate"); r.status != http.StatusOK {
			t.Fatalf("第 %d 次：%d %s", i+1, r.status, r.body)
		}
	}
	e.c.get("/api/estimate").wantError(http.StatusTooManyRequests, "rate_limited")
	e.c.get("/api/statements").wantStatus(http.StatusOK) // 另一个接口另算
	other := e.loggedIn(e.makeUser("other", userOpts{roles: []string{"admin"}, totp: true}))
	other.get("/api/estimate").wantStatus(http.StatusOK) // 别人另算
	e.clock.Advance(2 * time.Second)
	e.c.get("/api/estimate").wantStatus(http.StatusOK)
}

// 同一个键并发时只算一次，后到的等先到的算完；算出错的不留（下一次重算）。
func TestResultCacheSingleflight(t *testing.T) {
	var c resultCache
	now := func() time.Time { return time.Unix(1_800_000_000, 0) }
	var calls atomic.Int64
	release := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]any, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], _ = c.get(context.Background(), "k", now, func(context.Context) (any, error) {
				calls.Add(1)
				<-release
				return "v", nil
			})
		}()
	}
	for calls.Load() == 0 {
		runtime.Gosched()
	}
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("算了 %d 次", calls.Load())
	}
	for i, r := range results {
		if r != "v" {
			t.Fatalf("第 %d 个：%v", i, r)
		}
	}
	if _, err := c.get(context.Background(), "bad", now, func(context.Context) (any, error) { return nil, errors.New("x") }); err == nil {
		t.Fatal("应报错")
	}
	if v, err := c.get(context.Background(), "bad", now, func(context.Context) (any, error) { return "ok", nil }); err != nil || v != "ok" {
		t.Fatalf("出错的不留：%v %v", v, err)
	}
}

// 预估跟着扣：这一期还没建时用它会抄到的那一份（上一期的税费、非组件成本）；建了用这一期的（含组件成本）；组件成本超过它预估分到的
// 不报错，记 0 并标出；没有扣除项时和原来一样。另给参考实现那边有的几样数：返还、不含返还的分成、各档作品数、流水折合的元、逐件的
// 小计、有没有登记比例。
func TestEstimateDeductionsAndExtraFields(t *testing.T) {
	e := newEstimateEnv(t)
	v0, _ := e.estimate(e.c, "2026-12")
	if v0.Deductions == nil || v0.Deductions.Source != "none" || len(v0.Deductions.Items) != 0 || v0.Deductions.NetFen != 569_016 {
		t.Fatalf("没有扣除项：%+v", v0.Deductions)
	}
	m := accountOf(t, v0, "pe").Model
	if m.RebateFen != 0 || m.BaseShareFen != m.ShareFen || m.FlowYuan != "15500.00" || len(m.TierCounts) != 6 || m.TierCounts[3] != 1 ||
		m.TierCounts[1] != 1 || m.TierCounts[0] != 1 || m.UnregisteredItems != 1 || m.Deduction.NetFen != 569_016 {
		t.Fatalf("%+v", m)
	}
	for _, it := range m.Items {
		if it.SubtotalFen != it.IncomeFen+it.IncentiveFen || it.BaseFen != it.IncomeFen-it.RebateFen || it.Registered != (it.ComponentID != e.bing) {
			t.Fatalf("%+v", it)
		}
	}
	// 上一期设了税费：这一期还没建，沿用。
	var nov periodView
	e.c.post("/api/periods", map[string]any{"year": 2026, "month": 11}).wantStatus(http.StatusOK).decode(&nov)
	e.c.do(http.MethodPut, "/api/periods/"+itoa(nov.ID)+"/deductions", map[string]any{"revision": 0, "items": []map[string]any{
		{"name": "增值税", "stage": "tax", "kind": "percent", "value": 600},
	}}).wantStatus(http.StatusOK)
	v1, _ := e.estimate(e.c, "2026-12")
	m = accountOf(t, v1, "pe").Model
	if v1.Deductions.Source != "previous" || v1.Deductions.From != "2026-11" || m.Deduction.TaxFen != 34_141 || m.Deduction.NetFen != 569_016-34_141 ||
		m.DistributableFen+m.CompanyFen != m.Deduction.NetFen {
		t.Fatalf("%+v %+v", v1.Deductions, m.Deduction)
	}
	var sum int64
	for _, mem := range v1.Members {
		sum += mem.EstimatedFen
	}
	if sum+*v1.CompanyFen != m.Deduction.NetFen {
		t.Fatalf("应得 %d + 公账 %d ≠ 净额 %d", sum, *v1.CompanyFen, m.Deduction.NetFen)
	}
	// 这一期建了、给甲设了组件成本：只有甲的成员少了，司马某（乙）一分不变。
	var dec periodView
	e.c.post("/api/periods", map[string]any{"year": 2026, "month": 12}).wantStatus(http.StatusOK).decode(&dec)
	var ded deductionsView
	d := periodDetailOf(t, e.c, dec.ID)
	e.c.do(http.MethodPut, "/api/periods/"+itoa(dec.ID)+"/deductions", map[string]any{"revision": d.Deductions.Revision, "items": []map[string]any{
		{"name": "增值税", "stage": "tax", "kind": "percent", "value": 600},
		{"name": "宣传", "stage": "cost", "kind": "fixed", "value": 10_000, "component_id": e.jia},
	}}).wantStatus(http.StatusOK).decode(&ded)
	v2, _ := e.estimate(e.c, "2026-12")
	if v2.Deductions.Source != "period" || len(v2.Deductions.ComponentCosts) != 1 || v2.Deductions.ComponentCosts[0].CostFen != 10_000 ||
		v2.Deductions.ComponentCosts[0].Name != "甲" || v2.Deductions.ComponentCosts[0].Capped || v2.Deductions.ComponentCosts[0].AccountID != e.acct {
		t.Fatalf("%+v", v2.Deductions)
	}
	byName := func(v estimateView) map[string]int64 {
		out := map[string]int64{}
		for _, mem := range v.Members {
			out[mem.MemberName] = mem.EstimatedFen
		}
		return out
	}
	b1, b2 := byName(v1), byName(v2)
	if b2["司马某"] != b1["司马某"] || b2["Frank"]+b2["小明"] != b1["Frank"]+b1["小明"]-10_000 || *v2.CompanyFen != *v1.CompanyFen {
		t.Fatalf("%v → %v", b1, b2)
	}
	// 组件成本超过它分到的：不报错，甲的成员记 0，标出。
	e.c.do(http.MethodPut, "/api/periods/"+itoa(dec.ID)+"/deductions", map[string]any{"revision": ded.Revision, "items": []map[string]any{
		{"name": "宣传", "stage": "cost", "kind": "fixed", "value": 90_000_000, "component_id": e.jia},
	}}).wantStatus(http.StatusOK)
	v3, _ := e.estimate(e.c, "2026-12")
	if !v3.Deductions.ComponentCosts[0].Capped || byName(v3)["Frank"] != 0 || byName(v3)["小明"] != 0 || byName(v3)["司马某"] == 0 {
		t.Fatalf("%+v %v", v3.Deductions, byName(v3))
	}
}

func periodDetailOf(t *testing.T, c *client, id int64) periodDetailView {
	t.Helper()
	var d periodDetailView
	c.get("/api/periods/" + itoa(id)).wantStatus(http.StatusOK).decode(&d)
	return d
}

// 生态费率与预估的历史：每个「账号 × 手机版」从最早的结算单或流水所在的月起、到已经结束的最近一期，每月一行——网易没出的也列（写明
// 原因）；反推的费率、生态费金额、那段日子的流水、按 30% 当时会估成多少与实际的差。
func TestEstimateHistory(t *testing.T) {
	e := newEstimateEnv(t)
	var v estimateHistoryView
	e.c.get("/api/estimate/history").wantStatus(http.StatusOK).decode(&v)
	if v.Window != "period" || len(v.Items) != 2 {
		t.Fatalf("%+v", v)
	}
	// 2026-12 期（已经结束的最近一期）：网易还没出，照样列。
	if dec := v.Items[0]; dec.Month != "2026-12" || dec.Eco.Valid || dec.Eco.Reason != "no_statement" || dec.IncomeFen != nil || dec.DiffFen != nil ||
		dec.FlowDiamonds != 1_550_000 || dec.EcoFeeFen != nil {
		t.Fatalf("%+v", dec)
	}
	it := v.Items[1]
	// 2026-11 期甲 100 万钻：30% 时 W = 525000 × 0.7 = 367500，模组激励 1000 元、流水激励 200 元 → 487500；实际税前 400000；
	// 生态费 = 1000000 × 32% = 320000。
	if it.Month != "2026-11" || it.AccountLabel != "账号 1" || *it.IncomeFen != 400_000 || it.FlowDiamonds != 1_000_000 || !it.FlowComplete ||
		!it.Eco.Valid || *it.Eco.EcoRatePPM != 320_000 || it.DefaultEstimateFen != 487_500 || *it.DiffFen != 87_500 || *it.EcoFeeFen != 320_000 {
		t.Fatalf("%+v", it)
	}
	plain := e.loggedIn(e.makeUser("viewer2", userOpts{roles: []string{"member"}, member: memberWalter}))
	plain.get("/api/estimate/history").wantError(http.StatusForbidden, "forbidden")
}
