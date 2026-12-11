package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

// 这个文件测结算期一类接口上"收益、账目（结余）、打款"三种查看权限各管各的：用收益的权限拿不到打款的情况，
// 用打款的权限拿不到收益和应得。

// paidOf 取出结算期详情里每位成员的已付、未付（原样的 JSON：null 或数字），键是 member_id。
func paidOf(t *testing.T, body []byte) map[int64][2]string {
	t.Helper()
	var raw struct {
		MemberShares []map[string]json.RawMessage `json:"member_shares"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	out := map[int64][2]string{}
	for _, m := range raw.MemberShares {
		var id int64
		if err := json.Unmarshal(m["member_id"], &id); err != nil {
			t.Fatal(err)
		}
		out[id] = [2]string{string(m["paid_fen"]), string(m["unpaid_fen"])}
	}
	return out
}

// 结算期详情里每位成员这一期的已付、未付是打款的情况：看的人对这位成员有打款（payments.view）或账目（balance.view，
// 它本来就看得到这位的已付合计和各期应得）的查看权限时才给，否则为 null。只有收益权限的人看得到应得，看不到已付。
// （修之前只要看得到应得就同时拿到已付、未付。）
func TestPeriodPaidFollowsPaymentScope(t *testing.T) {
	e := newSettleEnv(t)
	nov := e.createPeriod(e.c, 2026, 11)
	e.setBank(e.c, nov.ID, "账号 1", "pe", 663_432)
	e.setBank(e.c, nov.ID, "账号 1", "pc", 136_224)
	e.setBank(e.c, nov.ID, "账号 2", "pe", 528_561)
	e.calculate(e.c, nov.ID)
	e.c.post("/api/payments", map[string]any{"member_id": memberWalter, "amount_fen": 300_000, "payment_date": "2026-12-10"}).
		wantStatus(http.StatusOK)
	const walterPaid = `["300000","204854"]`
	hidden := `["null","null"]`
	members := []int64{memberFrank, memberWalter, memberSM, e.member["丁"]}

	for i, c := range []struct {
		name   string
		nodes  []string
		member int64
		want   map[int64]string // 列出的成员 → 已付、未付；不在里面的成员不该出现
	}{
		{"只有收益权限（看全部），没有打款、账目权限", []string{"income.view.all"}, 0,
			map[int64]string{memberFrank: hidden, memberWalter: hidden, memberSM: hidden, e.member["丁"]: hidden}},
		{"收益看全部、打款只看自己的", []string{"income.view.all", "payments.view.own"}, memberWalter,
			map[int64]string{memberFrank: hidden, memberWalter: walterPaid, memberSM: hidden, e.member["丁"]: hidden}},
		{"收益、账目都看全部，没有打款权限", []string{"income.view.all", "balance.view.all"}, 0, nil},
		{"收益和打款都只看自己的", []string{"income.view.own", "payments.view.own"}, memberWalter,
			map[int64]string{memberWalter: walterPaid}},
		{"只有看自己的收益", []string{"income.view.own"}, memberWalter, map[int64]string{memberWalter: hidden}},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := e.loggedIn(e.makeUser(fmt.Sprintf("paid%d", i), userOpts{nodes: c.nodes, member: c.member}))
			got := paidOf(t, u.get(e.periodPath(nov.ID)).wantStatus(http.StatusOK).body)
			if c.want == nil { // 账目看全部：每一位都给
				if len(got) != len(members) || fmt.Sprint(got[memberWalter]) != fmt.Sprint([2]string{"300000", "204854"}) {
					t.Fatalf("%v", got)
				}
				for _, id := range members {
					if got[id][0] == "null" || got[id][1] == "null" {
						t.Fatalf("成员 %d：%v", id, got[id])
					}
				}
				return
			}
			if len(got) != len(c.want) {
				t.Fatalf("列出的成员：%v", got)
			}
			for id, want := range c.want {
				if v, ok := got[id]; !ok || fmt.Sprintf(`["%s","%s"]`, v[0], v[1]) != want {
					t.Errorf("成员 %d：%v，want %s", id, v, want)
				}
			}
		})
	}

	// 只有打款权限、没有收益权限：结算期的列表和详情都进不去（拿不到应得）。成员详情里只有打款那一块。
	pay := e.loggedIn(e.makeUser("payonly", userOpts{nodes: []string{"payments.view.all"}}))
	pay.get("/api/periods").wantError(http.StatusForbidden, "forbidden")
	pay.get(e.periodPath(nov.ID)).wantError(http.StatusForbidden, "forbidden")
	var m map[string]json.RawMessage
	pay.get("/api/members/" + itoa(memberWalter)).wantStatus(http.StatusOK).decode(&m)
	if string(m["balance"]) != "null" || string(m["periods"]) != "null" || string(m["shares"]) != "null" || string(m["payments"]) == "null" {
		t.Fatalf("只有打款权限的成员详情：%v", m)
	}
}

// 有数据的年份：结算期的年份只给看得到结算期（收益）或应得（账目）的人，打款的年份只给看得到打款或已付（账目）的人；
// 只看自己的那一档只看与自己绑定的成员有关的。（修之前任一权限都拿到全部两种年份，收益看全部的人能知道哪几年有打款。）
func TestYearsFollowEachScope(t *testing.T) {
	e := newSettleEnv(t)
	nov := e.createPeriod(e.c, 2026, 11)
	e.setBank(e.c, nov.ID, "账号 2", "pe", 528_561) // 小明、丁、司马某在 2026 年有应得，甲没有
	e.calculate(e.c, nov.ID)
	for _, p := range []map[string]any{
		{"member_id": memberWalter, "amount_fen": 100, "payment_date": "2025-06-01"},
		{"member_id": memberFrank, "amount_fen": 100, "payment_date": "2024-03-01"},
	} {
		e.c.post("/api/payments", p).wantStatus(http.StatusOK)
	}
	var all yearsView
	e.c.get("/api/years").wantStatus(http.StatusOK).decode(&all)
	if fmt.Sprint(all.Years) != "[2026 2025 2024]" {
		t.Fatalf("管理员：%v", all.Years)
	}
	for i, c := range []struct {
		name   string
		nodes  []string
		member int64
		want   string
	}{
		{"只有收益（看全部）", []string{"income.view.all"}, 0, "[2026]"},
		{"只有打款（看全部）", []string{"payments.view.all"}, 0, "[2025 2024]"},
		{"只有账目（看全部）", []string{"balance.view.all"}, 0, "[2026 2025 2024]"},
		{"收益看全部、打款只看自己的", []string{"income.view.all", "payments.view.own"}, memberWalter, "[2026 2025]"},
		{"三种都只看自己的", []string{"income.view.own", "payments.view.own", "balance.view.own"}, memberWalter, "[2026 2025]"},
		{"只看自己的收益", []string{"income.view.own"}, memberWalter, "[2026]"},
		{"只看自己的打款", []string{"payments.view.own"}, memberFrank, "[2024]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := e.loggedIn(e.makeUser(fmt.Sprintf("years%d", i), userOpts{nodes: c.nodes, member: c.member}))
			var got yearsView
			u.get("/api/years").wantStatus(http.StatusOK).decode(&got)
			if fmt.Sprint(got.Years) != c.want {
				t.Fatalf("%v，want %s", got.Years, c.want)
			}
		})
	}
}
