package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"arris/internal/catalog"
)

// newBalanceEnv 在结算环境上算好 2026-11（账号 1 两个平台、账号 2 手机版），应得是
// 甲 309,566、乙 504,854、丙 328,000、丁 130,192；再记几笔打款、设打款周期（今天 2027-01-15）：
//
//	甲：不提醒；2026-12-01 打 100,000，2027-01-05 打 50,000
//	乙：30 天；2026-12-10 打 300,000（距今 36 天，2027-01-09 到期——该提醒了）
//	丙：15 天；从没打过款（该提醒了）
//	丁：60 天；2027-01-01 打 20,000（距今 14 天，还早）
func newBalanceEnv(t *testing.T) *settleEnv {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	e.setBank(e.c, p.ID, "账号 1", "pe", 663_432)
	e.setBank(e.c, p.ID, "账号 1", "pc", 136_224)
	e.setBank(e.c, p.ID, "账号 2", "pe", 528_561)
	e.calculate(e.c, p.ID)
	for _, pay := range []struct {
		member string
		fen    int64
		day    string
	}{{"甲", 100_000, "2026-12-01"}, {"甲", 50_000, "2027-01-05"}, {"乙", 300_000, "2026-12-10"}, {"丁", 20_000, "2027-01-01"}} {
		e.c.post("/api/payments", map[string]any{"member_id": e.member[pay.member], "amount_fen": pay.fen, "payment_date": pay.day}).
			wantStatus(http.StatusOK)
	}
	for member, days := range map[string]int64{"乙": 30, "丙": 15, "丁": 60} {
		cycle := days
		if _, err := e.cat.UpdateMember(e.ctx, e.member[member], catalog.MemberPatch{SetCycle: true, PayoutCycleDays: &cycle}); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func TestBalances(t *testing.T) {
	e := newBalanceEnv(t)
	r := e.c.get("/api/balances").wantStatus(http.StatusOK)
	var raw []json.RawMessage
	r.decode(&raw)
	wantKeys(t, "结余", raw[0], "member_id", "name", "is_active", "earned_fen", "paid_fen", "balance_fen", "last_payment_date",
		"days_since_payment", "next_deadline", "payout_cycle_days", "overdue_soon", "in_current_shares")
	var list []balanceView
	r.decode(&list)
	c30, c15, c60 := int64(30), int64(15), int64(60)
	want := []balanceView{
		{MemberID: 1, Name: "Frank", IsActive: true, EarnedFen: 309_566, PaidFen: 150_000, BalanceFen: 159_566,
			LastPaymentDate: "2027-01-05", DaysSincePayment: 10, InCurrentShares: true},
		{MemberID: 2, Name: "小明", IsActive: true, EarnedFen: 504_854, PaidFen: 300_000, BalanceFen: 204_854,
			LastPaymentDate: "2026-12-10", DaysSincePayment: 36, NextDeadline: "2027-01-09", PayoutCycleDays: &c30, OverdueSoon: true,
			InCurrentShares: true},
		{MemberID: 3, Name: "司马某", IsActive: true, EarnedFen: 328_000, BalanceFen: 328_000, PayoutCycleDays: &c15, OverdueSoon: true,
			InCurrentShares: true},
		{MemberID: e.member["丁"], Name: "丁", IsActive: true, EarnedFen: 130_192, PaidFen: 20_000, BalanceFen: 110_192,
			LastPaymentDate: "2027-01-01", DaysSincePayment: 14, NextDeadline: "2027-03-02", PayoutCycleDays: &c60, InCurrentShares: true},
	}
	if mustJSON(list) != mustJSON(want) {
		t.Fatalf("结余：\n%s\nwant\n%s", mustJSON(list), mustJSON(want))
	}

	// 只看自己的：只有自己那一行；没绑定成员的是空列表；只读看全部。
	walter := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	var own []balanceView
	walter.get("/api/balances").wantStatus(http.StatusOK).decode(&own)
	if mustJSON(own) != mustJSON(want[1:2]) {
		t.Fatalf("小明：%s", mustJSON(own))
	}
	floating := e.loggedIn(e.makeUser("floating", userOpts{roles: []string{"member"}}))
	if r := floating.get("/api/balances").wantStatus(http.StatusOK); string(r.body) != "[]\n" {
		t.Fatalf("没绑定成员：%s", r.body)
	}
	viewer := e.loggedIn(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	var all []balanceView
	viewer.get("/api/balances").wantStatus(http.StatusOK).decode(&all)
	if len(all) != 4 {
		t.Fatalf("只读：%+v", all)
	}

	// 停用了的成员：还欠着他钱（也还在分成里），照样在全部的列表里，标着停用；绑定他的账号照样看得到自己。
	off := false
	if _, err := e.cat.UpdateMember(e.ctx, e.member["丁"], catalog.MemberPatch{IsActive: &off}); err != nil {
		t.Fatal(err)
	}
	e.c.get("/api/balances").wantStatus(http.StatusOK).decode(&all)
	if len(all) != 4 || all[3].Name != "丁" || all[3].IsActive || all[3].BalanceFen != 110_192 {
		t.Fatalf("停用的成员不从账上消失：%+v", all)
	}
	ding := e.loggedIn(e.makeUser("ding", userOpts{roles: []string{"member"}, member: e.member["丁"]}))
	ding.get("/api/balances").wantStatus(http.StatusOK).decode(&own)
	if len(own) != 1 || own[0].Name != "丁" || own[0].IsActive || own[0].BalanceFen != 110_192 {
		t.Fatalf("停用的成员看自己：%+v", own)
	}

	e.makeRole("catalog", "items.view")
	e.loggedIn(e.makeUser("cat", userOpts{roles: []string{"catalog"}})).get("/api/balances").wantError(http.StatusForbidden, "forbidden")
}

func TestSettlements(t *testing.T) {
	e := newBalanceEnv(t)
	// 丁停用了，但 2026 年有应得、2027 年有打款，两年的年终结算里都有他。
	off := false
	if _, err := e.cat.UpdateMember(e.ctx, e.member["丁"], catalog.MemberPatch{IsActive: &off}); err != nil {
		t.Fatal(err)
	}
	r := e.c.get("/api/settlements/2026").wantStatus(http.StatusOK)
	wantKeys(t, "年终结算", r.body, "year", "members", "total_surplus_fen")
	var raw struct {
		Members []json.RawMessage `json:"members"`
	}
	r.decode(&raw)
	wantKeys(t, "年终结算的一行", raw.Members[0], "member_id", "name", "is_active", "earned_fen", "paid_fen", "surplus_fen")
	var y2026 settlementView
	r.decode(&y2026)
	want := settlementView{Year: 2026, TotalSurplusFen: 209_566 + 204_854 + 328_000 + 130_192, Members: []yearRowView{
		{MemberID: 1, Name: "Frank", IsActive: true, EarnedFen: 309_566, PaidFen: 100_000, SurplusFen: 209_566},
		{MemberID: 2, Name: "小明", IsActive: true, EarnedFen: 504_854, PaidFen: 300_000, SurplusFen: 204_854},
		{MemberID: 3, Name: "司马某", IsActive: true, EarnedFen: 328_000, SurplusFen: 328_000},
		{MemberID: e.member["丁"], Name: "丁", EarnedFen: 130_192, SurplusFen: 130_192},
	}}
	if mustJSON(y2026) != mustJSON(want) {
		t.Fatalf("2026：\n%s\nwant\n%s", mustJSON(y2026), mustJSON(want))
	}
	var y2027 settlementView
	e.c.get("/api/settlements/2027").wantStatus(http.StatusOK).decode(&y2027)
	if len(y2027.Members) != 4 || y2027.Members[0].PaidFen != 50_000 || y2027.Members[0].SurplusFen != -50_000 ||
		y2027.Members[3].PaidFen != 20_000 || y2027.TotalSurplusFen != -70_000 {
		t.Fatalf("2027：%+v", y2027)
	}
	if e.c.get("/api/settlements/1999").wantError(http.StatusBadRequest, "bad_year").Detail != "年份应在 2000–2100 之间" {
		t.Fatal("文案")
	}
	e.c.get("/api/settlements/abc").wantError(http.StatusBadRequest, "invalid_input")

	// 只看自己的：只有自己那一行，合计也只是自己的；没绑定成员的是空的。
	walter := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	var own settlementView
	walter.get("/api/settlements/2026").wantStatus(http.StatusOK).decode(&own)
	if mustJSON(own) != mustJSON(settlementView{Year: 2026, Members: want.Members[1:2], TotalSurplusFen: 204_854}) {
		t.Fatalf("小明：%s", mustJSON(own))
	}
	floating := e.loggedIn(e.makeUser("floating", userOpts{roles: []string{"member"}}))
	if r := floating.get("/api/settlements/2026").wantStatus(http.StatusOK); string(r.body) != `{"year":2026,"members":[],"total_surplus_fen":0}`+"\n" {
		t.Fatalf("没绑定成员：%s", r.body)
	}
	e.makeRole("catalog", "items.view")
	e.loggedIn(e.makeUser("cat", userOpts{roles: []string{"catalog"}})).get("/api/settlements/2026").wantError(http.StatusForbidden, "forbidden")
}

// 打款提醒也包括还欠着钱的已停用成员：停用了不等于不用给他打款。
func TestPayoutDueIncludesInactiveMembersOwedMoney(t *testing.T) {
	e := newBalanceEnv(t) // 司马某：周期 15 天，从没打过款，应得 328,000
	off := false
	if _, err := e.cat.UpdateMember(e.ctx, memberSM, catalog.MemberPatch{IsActive: &off}); err != nil {
		t.Fatal(err)
	}
	var todos []map[string]any
	e.c.get("/api/overview/todos").wantStatus(http.StatusOK).decode(&todos)
	found := false
	for _, td := range todos {
		if td["kind"] == "payout_due" && td["member_name"] == "司马某" {
			found = true
		}
	}
	if !found {
		t.Fatalf("停用但还欠着钱的司马某应在打款提醒里：%v", todos)
	}
}

// 有数据的年份（给年份选择用）：看全部的人看全部；只有 .own 的只看与自己绑定的那位有关的；没绑定成员的是空的。
func TestYears(t *testing.T) {
	e := newPaymentsEnv(t) // 打款在 2026、2027 年
	years := func(c *client) string {
		t.Helper()
		r := c.get("/api/years").wantStatus(http.StatusOK)
		wantKeys(t, "年份", r.body, "years")
		var v yearsView
		r.decode(&v)
		return mustJSON(v.Years)
	}
	if got := years(e.c); got != "[2027,2026]" {
		t.Fatalf("管理员：%s", got)
	}
	e.c.post("/api/periods", map[string]any{"year": 2025, "month": 12}).wantStatus(http.StatusOK)
	if got := years(e.c); got != "[2027,2026,2025]" {
		t.Fatalf("加了 2025-12 结算期：%s", got)
	}
	viewer := e.loggedIn(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	if got := years(viewer); got != "[2027,2026,2025]" {
		t.Fatalf("只读：%s", got)
	}
	// 小明的打款在 2027-01-10、2026-11-11；2025-12 那一期还没算，她在那一期没有应得记录。
	walter := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	if got := years(walter); got != "[2027,2026]" {
		t.Fatalf("小明：%s", got)
	}
	// 访客只有看自己的收益（income.view.own），没有打款、账目权限：打款的年份不给（司马某 2026 年的打款），
	// 他又没有应得记录：空的。
	sm := e.loggedIn(e.makeUser("sm", userOpts{roles: []string{"visitor"}, member: memberSM}))
	if got := years(sm); got != "[]" {
		t.Fatalf("司马某：%s", got)
	}
	floating := e.loggedIn(e.makeUser("floating", userOpts{roles: []string{"member"}}))
	if r := floating.get("/api/years").wantStatus(http.StatusOK); string(r.body) != `{"years":[]}`+"\n" {
		t.Fatalf("没绑定成员：%s", r.body)
	}
	e.makeRole("catalog", "items.view", "members.view")
	e.loggedIn(e.makeUser("cat", userOpts{roles: []string{"catalog"}})).get("/api/years").wantError(http.StatusForbidden, "forbidden")
}
