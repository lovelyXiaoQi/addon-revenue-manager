package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"arris/internal/catalog"
)

// memberDetailKeys 是成员详情的字段：每一块都在，没有权限的那一块是 null。
var memberDetailKeys = []string{"member", "balance", "periods", "shares", "payments", "accounts"}

// detailOf 取成员详情，检查字段齐全，返回解出来的视图和原始的各块。
func detailOf(t *testing.T, c *client, memberID int64) (memberDetailView, map[string]json.RawMessage) {
	t.Helper()
	r := c.get("/api/members/" + itoa(memberID)).wantStatus(http.StatusOK)
	// 另有删除用的 can_delete、delete_blockers（没有 members.manage 时为 null，见 members_delete_test.go）。
	wantKeys(t, "成员详情", r.body, append(append([]string{}, memberDetailKeys...), "can_delete", "delete_blockers")...)
	var v memberDetailView
	r.decode(&v)
	var raw map[string]json.RawMessage
	r.decode(&raw)
	return v, raw
}

// nullBlocks 列出详情里是 null 的块。
func nullBlocks(raw map[string]json.RawMessage) []string {
	var out []string
	for _, k := range memberDetailKeys {
		if string(raw[k]) == "null" {
			out = append(out, k)
		}
	}
	return out
}

// 成员详情一次取全：基本信息、结余、各结算期的应得/已付/未付、有份的和负责的组件、最近的打款和合计、绑定的平台账号。
func TestMemberDetail(t *testing.T) {
	e := newBalanceEnv(t)
	walter := e.member["乙"]
	e.setOwner(e.component["账号 1/齿轮工坊"], walter)                             // 有份又负责
	e.setOwner(e.component["账号 3/方块家具"], walter)                             // 只负责，没有份
	e.setShares(e.component["账号 2/旅行背包"], "2027-02-01", e.share("乙", 10000)) // 将来才生效的不算"现在有份"
	bound := e.makeUser("walter", userOpts{roles: []string{"member"}, member: walter})
	old := e.makeUser("walter-old", userOpts{roles: []string{"member"}, member: walter, inactive: true})
	e.makeUser("someone-else", userOpts{roles: []string{"member"}, member: memberSM})

	v, raw := detailOf(t, e.c, walter)
	if len(nullBlocks(raw)) != 0 {
		t.Fatalf("管理员什么都看得到：%v", nullBlocks(raw))
	}
	wantKeys(t, "成员", raw["member"], "id", "name", "is_active", "payout_cycle_days")
	if v.Member.ID != walter || v.Member.Name != "小明" || !v.Member.IsActive || v.Member.PayoutCycleDays == nil || *v.Member.PayoutCycleDays != 30 {
		t.Fatalf("基本信息：%+v", v.Member)
	}

	// 结余与 /api/balances 里他那一行一模一样。
	var balances []balanceView
	e.c.get("/api/balances").wantStatus(http.StatusOK).decode(&balances)
	if mustJSON(v.Balance) != mustJSON(balances[1]) || v.Balance.BalanceFen != 204_854 {
		t.Fatalf("结余：%s\nwant %s", mustJSON(v.Balance), mustJSON(balances[1]))
	}

	// 各结算期：打款合计依次抵扣各期应得（ledger.Payouts）。
	var periods []json.RawMessage
	_ = json.Unmarshal(raw["periods"], &periods)
	wantKeys(t, "结算期", periods[0], "period_id", "label", "year", "month", "earned_fen", "paid_fen", "unpaid_fen")
	if len(v.Periods) != 1 || v.Periods[0].Label != "2026-11" || v.Periods[0].Year != 2026 || v.Periods[0].Month != 11 ||
		v.Periods[0].EarnedFen != 504_854 || v.Periods[0].PaidFen != 300_000 || v.Periods[0].UnpaidFen != 204_854 {
		t.Fatalf("各结算期：%+v", v.Periods)
	}
	// 再建一期（2026-12）算出来：新的在前，打款先抵最早的一期。
	p12 := e.createPeriod(e.c, 2026, 12)
	e.addFlow(e.component["账号 1/齿轮工坊"], "pe", "2026-12-01", 1, 100_000, 0)
	e.coverFlows(p12.StartDay, p12.EndDay)
	e.setBank(e.c, p12.ID, "账号 1", "pe", 50_000)
	e.calculate(e.c, p12.ID)
	v, _ = detailOf(t, e.c, walter)
	if len(v.Periods) != 2 || v.Periods[0].PeriodID != p12.ID || v.Periods[0].Label != "2026-12" || v.Periods[0].PaidFen != 0 ||
		v.Periods[0].UnpaidFen != v.Periods[0].EarnedFen || v.Periods[0].EarnedFen <= 0 ||
		v.Periods[1].Label != "2026-11" || v.Periods[1].PaidFen != 300_000 {
		t.Fatalf("两期：%+v", v.Periods)
	}

	// 组件：今天生效的比例里有他的，加上他负责的，按组件 id；将来才生效的不算。
	var shares []json.RawMessage
	_ = json.Unmarshal(raw["shares"], &shares)
	wantKeys(t, "组件", shares[0], "component_id", "name", "item_id", "account_id", "account_label", "ratio_bps",
		"effective_from", "is_owner")
	type row struct {
		component int64
		ratio     int
		owner     bool
	}
	var got []row
	for _, s := range v.Shares {
		r := row{component: s.ComponentID, owner: s.IsOwner}
		if s.RatioBps != nil {
			r.ratio = *s.RatioBps
			if s.EffectiveFrom == nil || *s.EffectiveFrom != "2026-03-01" {
				t.Fatalf("生效日期：%+v", s)
			}
		} else if s.EffectiveFrom != nil {
			t.Fatalf("没有份额时生效日期应为 null：%+v", s)
		}
		got = append(got, r)
	}
	want := []row{
		{e.component["账号 1/齿轮工坊"], 4000, true},
		{e.component["账号 2/田园厨房"], 6000, false},
		{e.component["账号 3/方块家具"], 0, true},
	}
	if mustJSON(got) != mustJSON(want) {
		t.Fatalf("组件：%+v\nwant %+v", got, want)
	}
	if s := v.Shares[0]; s.Name != "齿轮工坊" || s.AccountID != e.acct["账号 1"] || s.AccountLabel != "账号 1" || s.ItemID == "" {
		t.Fatalf("组件的名字、账号：%+v", s)
	}

	// 打款：最近的（新的在前）和合计。
	wantKeys(t, "打款", raw["payments"], "recent", "totals")
	var pays map[string]json.RawMessage
	_ = json.Unmarshal(raw["payments"], &pays)
	wantKeys(t, "合计", pays["totals"], "count", "amount_fen", "post_tax_fen", "post_tax_missing")
	e.c.post("/api/payments", map[string]any{"member_id": walter, "amount_fen": 40_000, "post_tax_fen": 36_000,
		"payment_date": "2027-01-10"}).wantStatus(http.StatusOK)
	e.c.post("/api/payments", map[string]any{"member_id": walter, "amount_fen": -1_000, "payment_date": "2027-01-11"}).
		wantStatus(http.StatusOK)
	v, _ = detailOf(t, e.c, walter)
	if len(v.Payments.Recent) != 3 || v.Payments.Recent[0].PaymentDate != "2027-01-11" || v.Payments.Recent[2].AmountFen != 300_000 ||
		v.Payments.Totals != (paymentTotalsView{Count: 3, AmountFen: 339_000, PostTaxFen: 36_000, PostTaxMissing: 2}) {
		t.Fatalf("打款：%+v", v.Payments)
	}
	// 最近的只列 20 笔，合计照算全部。
	for i := 0; i < 20; i++ {
		e.c.post("/api/payments", map[string]any{"member_id": walter, "amount_fen": 100, "payment_date": "2026-01-01"}).
			wantStatus(http.StatusOK)
	}
	v, _ = detailOf(t, e.c, walter)
	if len(v.Payments.Recent) != memberRecentPayments || v.Payments.Recent[0].PaymentDate != "2027-01-11" ||
		v.Payments.Totals.Count != 23 || v.Payments.Totals.AmountFen != 341_000 {
		t.Fatalf("最近 20 笔：%d 笔，合计 %+v", len(v.Payments.Recent), v.Payments.Totals)
	}

	// 绑定的平台账号（含停用的），按 id。
	wantAccounts := []memberAccountView{
		{ID: bound.ID, Username: "walter", DisplayName: "walter", IsActive: true},
		{ID: old.ID, Username: "walter-old", DisplayName: "walter-old", IsActive: false},
	}
	if mustJSON(v.Accounts) != mustJSON(wantAccounts) {
		t.Fatalf("绑定的账号：%s", mustJSON(v.Accounts))
	}

	// 没有份额、没有打款、没有账号的成员：各块是空数组，不是 null。
	ding, raw := detailOf(t, e.c, e.member["丁"])
	if string(raw["accounts"]) != "[]" || ding.Payments.Totals.Count != 1 {
		t.Fatalf("丁：%s %s", raw["accounts"], raw["payments"])
	}
	fresh, err := e.cat.CreateMember(e.ctx, "新人", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, raw = detailOf(t, e.c, fresh.ID)
	for _, k := range []string{"periods", "shares", "accounts"} {
		if string(raw[k]) != "[]" {
			t.Fatalf("新人的 %s：%s", k, raw[k])
		}
	}
	if string(raw["payments"]) != `{"recent":[],"totals":{"count":0,"amount_fen":0,"post_tax_fen":0,"post_tax_missing":0}}` {
		t.Fatalf("新人的打款：%s", raw["payments"])
	}

	// 停用的成员照样有结余。
	off := false
	if _, err := e.cat.UpdateMember(e.ctx, e.member["丁"], catalog.MemberPatch{IsActive: &off}); err != nil {
		t.Fatal(err)
	}
	ding, _ = detailOf(t, e.c, e.member["丁"])
	if ding.Member.IsActive || ding.Balance == nil || ding.Balance.BalanceFen != 110_192 || ding.Balance.IsActive {
		t.Fatalf("停用的成员：%+v %+v", ding.Member, ding.Balance)
	}

	// 不存在、参数不对。
	if e.c.get("/api/members/999").wantError(http.StatusNotFound, "not_found").Detail != "成员不存在" {
		t.Fatal("文案")
	}
	e.c.get("/api/members/abc").wantError(http.StatusBadRequest, "invalid_input")
}

// 只有"看自己的"权限的人只能看自己绑定的那位：看别人的与成员不存在回答得一模一样（状态、响应体、响应头），
// 看不到别人的任何数字；没绑定成员的看谁都是不存在。
func TestMemberDetailDataScope(t *testing.T) {
	e := newBalanceEnv(t)
	walter := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	missing := walter.get("/api/members/999").wantStatus(http.StatusNotFound)
	missing.wantError(http.StatusNotFound, "not_found")
	for _, id := range []int64{memberFrank, memberSM, e.member["丁"], 0} {
		r := walter.get("/api/members/" + itoa(id))
		if r.status != missing.status || string(r.body) != string(missing.body) || !sameHeaders(r.header, missing.header) {
			t.Fatalf("小明看 %d 应与不存在一样：%d %s", id, r.status, r.body)
		}
	}
	// 看自己：结余、各结算期、组件、打款都有（member 角色有这三个 .own），没有账号管理权限所以没有绑定的账号。
	v, raw := detailOf(t, walter, memberWalter)
	if got := nullBlocks(raw); mustJSON(got) != `["accounts"]` {
		t.Fatalf("小明看自己，null 的块：%v", got)
	}
	if v.Balance.BalanceFen != 204_854 || len(v.Periods) != 1 || len(v.Shares) != 2 || v.Payments.Totals.Count != 1 {
		t.Fatalf("小明看自己：%s", mustJSON(v))
	}
	// 自己的组件里只有自己的比例，看不到同组件别人的份额（视图里本来就只有他一个人的比例）。
	for _, s := range v.Shares {
		if s.RatioBps == nil {
			t.Fatalf("小明的组件：%+v", s)
		}
	}

	floating := e.loggedIn(e.makeUser("floating", userOpts{roles: []string{"member"}}))
	missing = floating.get("/api/members/999").wantStatus(http.StatusNotFound)
	for _, id := range []int64{memberFrank, memberWalter} {
		if r := floating.get("/api/members/" + itoa(id)); r.status != missing.status || string(r.body) != string(missing.body) {
			t.Fatalf("没绑定成员看 %d：%d %s", id, r.status, r.body)
		}
	}

	// 只有 income.view.own（访客）：只给组件这一块。
	visitor := e.loggedIn(e.makeUser("visitor", userOpts{roles: []string{"visitor"}, member: memberSM}))
	v, raw = detailOf(t, visitor, memberSM)
	if got := nullBlocks(raw); mustJSON(got) != `["balance","periods","payments","accounts"]` {
		t.Fatalf("访客看自己，null 的块：%v", got)
	}
	if len(v.Shares) != 2 {
		t.Fatalf("访客的组件：%+v", v.Shares)
	}
	missing = visitor.get("/api/members/999").wantStatus(http.StatusNotFound)
	if r := visitor.get("/api/members/" + itoa(memberWalter)); string(r.body) != string(missing.body) {
		t.Fatalf("访客看别人：%s", r.body)
	}
}

// 每一块按各自的权限给：能看成员名单的人看谁都行，但别人的结余、打款要相应的 .all。
func TestMemberDetailBlocksFollowTheirOwnPermissions(t *testing.T) {
	e := newBalanceEnv(t)
	// 只读角色（各 .all、members.view、items.view）：除了绑定的账号都有。
	viewer := e.loggedIn(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	_, raw := detailOf(t, viewer, memberWalter)
	if got := nullBlocks(raw); mustJSON(got) != `["accounts"]` {
		t.Fatalf("只读，null 的块：%v", got)
	}

	// 成员名单 + 只看自己的结余：看谁都行，结余只有自己的。
	e.makeRole("roster", "members.view", "balance.view.own")
	roster := e.loggedIn(e.makeUser("roster", userOpts{roles: []string{"roster"}, member: memberWalter}))
	_, raw = detailOf(t, roster, memberFrank)
	if got := nullBlocks(raw); mustJSON(got) != `["balance","periods","shares","payments","accounts"]` {
		t.Fatalf("名单看别人，null 的块：%v", got)
	}
	v, raw := detailOf(t, roster, memberWalter)
	if got := nullBlocks(raw); mustJSON(got) != `["shares","payments","accounts"]` || v.Balance.BalanceFen != 204_854 {
		t.Fatalf("名单看自己，null 的块：%v", got)
	}

	// 只有 items.view：组件这一块；只有 payments.view.all：打款这一块（没有 members.view 也能看任何一位）。
	e.makeRole("catalog", "members.view", "items.view")
	_, raw = detailOf(t, e.loggedIn(e.makeUser("catalog", userOpts{roles: []string{"catalog"}})), memberWalter)
	if got := nullBlocks(raw); mustJSON(got) != `["balance","periods","payments","accounts"]` {
		t.Fatalf("组件管理，null 的块：%v", got)
	}
	e.makeRole("cashier", "payments.view.all")
	_, raw = detailOf(t, e.loggedIn(e.makeUser("cashier", userOpts{roles: []string{"cashier"}})), memberWalter)
	if got := nullBlocks(raw); mustJSON(got) != `["balance","periods","shares","accounts"]` {
		t.Fatalf("只看打款，null 的块：%v", got)
	}

	// 账号管理员（admin.users，要两步验证）才有绑定的账号。
	e.makeRole("hr", "members.view", "admin.users")
	_, raw = detailOf(t, e.loggedIn(e.makeUser("hr", userOpts{roles: []string{"hr"}, totp: true})), memberWalter)
	if got := nullBlocks(raw); mustJSON(got) != `["balance","periods","shares","payments"]` {
		t.Fatalf("账号管理，null 的块：%v", got)
	}

	// 别的权限（只有组件、只管拉取）不行。
	e.makeRole("items-only", "items.view")
	e.loggedIn(e.makeUser("items-only", userOpts{roles: []string{"items-only"}})).get("/api/members/2").
		wantError(http.StatusForbidden, "forbidden")
	e.makeRole("syncer", "sync.manage")
	e.loggedIn(e.makeUser("syncer", userOpts{roles: []string{"syncer"}, totp: true})).get("/api/members/2").
		wantError(http.StatusForbidden, "forbidden")
}
