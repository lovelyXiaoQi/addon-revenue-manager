package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// paymentIDs 取一页打款记录的 id 和总数，写成 "[1 3 2] 5"。
func paymentIDs(t *testing.T, c *client, query string) string {
	t.Helper()
	var page paymentPageView
	c.get("/api/payments" + query).wantStatus(http.StatusOK).decode(&page)
	ids := make([]int64, 0, len(page.Items))
	for _, p := range page.Items {
		ids = append(ids, p.ID)
	}
	return fmt.Sprintf("%v %d", ids, page.Total)
}

// newPaymentsEnv 记五笔打款（id 1–5）：
//
//	1 小明 2027-01-10 300,000（税后 276,000，备注"一月"）
//	2 Frank 2026-12-01 100,000
//	3 Frank 2027-01-05 50,000
//	4 司马某 2026-06-30 20,000
//	5 小明 2026-11-11 −5,000（冲正）
func newPaymentsEnv(t *testing.T) *adminEnv {
	e := newAdminEnv(t)
	var first paymentView
	e.c.post("/api/payments", map[string]any{"member_id": memberWalter, "amount_fen": 300_000, "post_tax_fen": 276_000,
		"payment_date": "2027-01-10", "notes": " 一月 "}).wantStatus(http.StatusOK).decode(&first)
	if first != (paymentView{ID: 1, MemberID: memberWalter, MemberName: "小明", AmountFen: 300_000, PostTaxFen: first.PostTaxFen,
		PaymentDate: "2027-01-10", Notes: "一月", CreatedAt: e.clock.Now().Unix()}) || !eqFen(first.PostTaxFen, 276_000) {
		t.Fatalf("新建的打款：%+v", first)
	}
	e.wantAudit(e.admin, "payments.created", "小明",
		`{"amount_fen":300000,"id":1,"member_id":2,"payment_date":"2027-01-10","post_tax_fen":276000}`)
	for _, tc := range []struct {
		body   map[string]any
		amount int64
	}{
		{map[string]any{"member_id": memberFrank, "amount_fen": 100_000, "payment_date": "2026-12-01"}, 100_000},
		{map[string]any{"member_id": memberFrank, "amount_fen": 50_000, "payment_date": "2027-01-05", "post_tax_fen": nil}, 50_000},
		{map[string]any{"member_id": memberSM, "amount_fen": 20_000, "payment_date": "2026-06-30"}, 20_000},
		{map[string]any{"member_id": memberWalter, "amount_fen": -5_000, "payment_date": "2026-11-11", "notes": "冲正"}, -5_000},
	} {
		var p paymentView
		e.c.post("/api/payments", tc.body).wantStatus(http.StatusOK).decode(&p)
		if p.PostTaxFen != nil || p.AmountFen != tc.amount {
			t.Fatalf("%v：%+v", tc.body, p)
		}
	}
	return e
}

func TestPaymentList(t *testing.T) {
	e := newPaymentsEnv(t)
	// 形状与 web/src/types/payments.ts 的 Payment、endpoints/payments.ts 的 PaymentPage 一致。
	r := e.c.get("/api/payments").wantStatus(http.StatusOK)
	var page map[string]json.RawMessage
	r.decode(&page)
	wantKeys(t, "一页打款", r.body, "items", "total", "totals")
	var items []json.RawMessage
	_ = json.Unmarshal(page["items"], &items)
	wantKeys(t, "打款", items[0], "id", "member_id", "member_name", "amount_fen", "post_tax_fen", "payment_date", "notes", "created_at")
	wantKeys(t, "合计", page["totals"], "count", "amount_fen", "post_tax_fen", "post_tax_missing")

	for query, want := range map[string]string{
		"":                               "[1 3 2 5 4] 5", // 按打款日期新的在前
		"?member_id=1":                   "[3 2] 2",
		"?year=2026":                     "[2 5 4] 3",
		"?year=2027":                     "[1 3] 2",
		"?from=2026-11-01&to=2026-12-31": "[2 5] 2",
		"?from=2027-01-05":               "[1 3] 2",
		"?to=2026-06-30":                 "[4] 1",
		"?year=2026&from=2026-07-01":     "[2 5] 2", // year 与 from/to 取交集
		"?year=2027&to=2026-12-31":       "[] 0",
		"?limit=2&offset=1":              "[3 2] 5", // 总数不受分页影响
		"?limit=2&offset=4":              "[4] 5",
		"?member_id=2&year=2026":         "[5] 1",
		"?member_id=999":                 "[] 0",
		"?limit=500&offset=1000000":      "[] 5",
		"?member_id=3&from=2026-06-30&to=2026-06-30": "[4] 1",
	} {
		if got := paymentIDs(t, e.c, query); got != want {
			t.Errorf("%s：%s, want %s", query, got, want)
		}
	}
	for query, detail := range map[string]string{
		"limit=0": "", "limit=501": "", "offset=-1": "", "offset=1000001": "", "year=0": "", "year=2101": "",
		"from=2026-1-1": "", "to=2026-02-30": "", "member_id=0": "", "member_id=abc": "",
		"from=2026-12-01&to=2026-11-01": "开始日期不能晚于结束日期",
	} {
		got := e.c.get("/api/payments?"+query).wantError(http.StatusBadRequest, "invalid_input")
		if detail != "" && got.Detail != detail {
			t.Errorf("%s：%s", query, got.Detail)
		}
	}
}

func TestPaymentCreateAndDeleteErrors(t *testing.T) {
	e := newPaymentsEnv(t)
	before := e.auditCount("payments.created") + e.auditCount("payments.deleted")
	for _, tc := range []struct {
		body         map[string]any
		status       int
		code, detail string
	}{
		{map[string]any{"member_id": 2, "amount_fen": 0, "payment_date": "2027-01-15"}, 400, "bad_amount", "金额格式不对"},
		{map[string]any{"member_id": 2, "amount_fen": 100_000_000_000, "payment_date": "2027-01-15"}, 400, "bad_amount", ""},
		{map[string]any{"member_id": 2, "amount_fen": -100_000_000_000, "payment_date": "2027-01-15"}, 400, "bad_amount", ""},
		{map[string]any{"member_id": 2, "amount_fen": 1, "post_tax_fen": 100_000_000_000, "payment_date": "2027-01-15"}, 400, "bad_amount", ""},
		{map[string]any{"member_id": 999, "amount_fen": 1, "payment_date": "2027-01-15"}, 404, "not_found", "成员不存在"},
		{map[string]any{"member_id": 2, "amount_fen": 1, "payment_date": "2027-1-15"}, 400, "bad_date", "打款日期格式应为 YYYY-MM-DD"},
		{map[string]any{"member_id": 2, "amount_fen": 1, "payment_date": ""}, 400, "bad_date", ""},
		{map[string]any{"member_id": 2, "amount_fen": 1, "payment_date": "2027-01-15", "notes": strings.Repeat("长", 501)}, 400, "bad_notes", "备注不能超过 500 个字符"},
		// HTTP 层：金额只收整数分，不收小数的元；缺字段、类型不对、多余的字段。
		{map[string]any{"member_id": 2, "amount_fen": 3000.5, "payment_date": "2027-01-15"}, 400, "invalid_input", ""},
		{map[string]any{"member_id": 2, "amount_fen": "3000", "payment_date": "2027-01-15"}, 400, "invalid_input", ""},
		{map[string]any{"member_id": 2, "payment_date": "2027-01-15"}, 400, "invalid_input", "请求参数不正确：税前金额（body.amount_fen）"},
		{map[string]any{"amount_fen": 1, "payment_date": "2027-01-15"}, 400, "invalid_input", ""},
		{map[string]any{"member_id": 2, "amount_fen": 1, "payment_date": "2027-01-15", "amount_yuan": 1}, 400, "invalid_input", ""},
	} {
		r := e.c.post("/api/payments", tc.body)
		if r.status != tc.status {
			t.Fatalf("%v：%d %s", tc.body, r.status, r.body)
		}
		if got := r.wantError(tc.status, tc.code); tc.detail != "" && got.Detail != tc.detail {
			t.Fatalf("%v：%s", tc.body, got.Detail)
		}
	}
	if e.c.delete("/api/payments/999").wantError(http.StatusNotFound, "not_found").Detail != "打款记录不存在" {
		t.Fatal("文案")
	}
	e.c.delete("/api/payments/abc").wantError(http.StatusBadRequest, "invalid_input")
	if n := e.auditCount("payments.created") + e.auditCount("payments.deleted"); n != before {
		t.Fatalf("失败的写操作不该留下审计：%d → %d", before, n)
	}
	if n := e.count(`SELECT COUNT(*) FROM payments`); n != 5 {
		t.Fatalf("失败的写操作不该改数据：%d", n)
	}

	// 删除：审计留下被删记录的内容；再删一次是 404。
	var ok okBody
	e.c.delete("/api/payments/1").wantStatus(http.StatusOK).decode(&ok)
	if !ok.OK {
		t.Fatal("应返回 {ok: true}")
	}
	e.wantAudit(e.admin, "payments.deleted", "小明",
		`{"amount_fen":300000,"id":1,"member_id":2,"notes":"一月","payment_date":"2027-01-10","post_tax_fen":276000}`)
	e.c.delete("/api/payments/1").wantError(http.StatusNotFound, "not_found")
	if got := paymentIDs(t, e.c, ""); got != "[3 2 5 4] 4" {
		t.Fatalf("删除后：%s", got)
	}
	if n := e.auditCount("payments.deleted"); n != 1 {
		t.Fatalf("只有成功的删除留下审计：%d", n)
	}
}

// 只有 payments.view.own 的人只看到自己的；按别人筛选和"没有记录"回答得一模一样；没绑定成员的什么都看不到。
func TestPaymentDataScope(t *testing.T) {
	e := newPaymentsEnv(t)
	walter := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	for query, want := range map[string]string{
		"": "[1 5] 2", "?member_id=2": "[1 5] 2", "?year=2026": "[5] 1", "?limit=1": "[1] 2",
	} {
		if got := paymentIDs(t, walter, query); got != want {
			t.Errorf("小明 %s：%s, want %s", query, got, want)
		}
	}
	empty := e.c.get("/api/payments?member_id=999").wantStatus(http.StatusOK) // 管理员筛一个没有记录的成员
	if string(empty.body) != `{"items":[],"total":0,"totals":{"count":0,"amount_fen":0,"post_tax_fen":0,"post_tax_missing":0}}`+"\n" {
		t.Fatalf("没有记录：%s", empty.body)
	}
	// 小明自己的合计：只算她的两笔（300,000 和冲正的 −5,000）。
	var own paymentPageView
	walter.get("/api/payments?limit=1").wantStatus(http.StatusOK).decode(&own)
	if own.Totals != (paymentTotalsView{Count: 2, AmountFen: 295_000, PostTaxFen: 276_000, PostTaxMissing: 1}) {
		t.Fatalf("小明的合计：%+v", own.Totals)
	}
	for _, query := range []string{"?member_id=1", "?member_id=3", "?member_id=999", "?member_id=1&year=2026"} {
		r := walter.get("/api/payments" + query).wantStatus(http.StatusOK)
		if string(r.body) != string(empty.body) || !sameHeaders(r.header, empty.header) {
			t.Fatalf("小明筛 %s 应与没有记录一样：%s", query, r.body)
		}
	}
	floating := e.loggedIn(e.makeUser("floating", userOpts{roles: []string{"member"}}))
	for _, query := range []string{"", "?member_id=2"} {
		if r := floating.get("/api/payments" + query).wantStatus(http.StatusOK); string(r.body) != string(empty.body) {
			t.Fatalf("没绑定成员：%s", r.body)
		}
	}
}

func TestPaymentPermissions(t *testing.T) {
	e := newPaymentsEnv(t)
	viewer := e.loggedIn(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	member := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	if got := paymentIDs(t, viewer, ""); got != "[1 3 2 5 4] 5" {
		t.Fatalf("只读看全部：%s", got)
	}
	body := map[string]any{"member_id": 2, "amount_fen": 1, "payment_date": "2027-01-15"}
	for _, c := range []*client{viewer, member} {
		c.post("/api/payments", body).wantError(http.StatusForbidden, "forbidden")
		c.delete("/api/payments/2").wantError(http.StatusForbidden, "forbidden")
	}
	e.makeRole("catalog", "items.view")
	e.loggedIn(e.makeUser("cat", userOpts{roles: []string{"catalog"}})).get("/api/payments").wantError(http.StatusForbidden, "forbidden")
	if n := e.count(`SELECT COUNT(*) FROM payments`); n != 5 {
		t.Fatalf("没权限的写操作不该改数据：%d", n)
	}
	// 财务（payments.manage，特权节点，要两步验证）能记、能删，审计记在财务名下。
	cashier := e.makeUser("cashier", userOpts{roles: []string{"finance"}, totp: true})
	fc := e.loggedIn(cashier)
	fc.reauth(cashier) // 记打款、删打款要先完成身份确认
	var p paymentView
	fc.post("/api/payments", body).wantStatus(http.StatusOK).decode(&p)
	e.wantAudit(cashier, "payments.created", "小明", `{"amount_fen":1,"id":6,"member_id":2,"payment_date":"2027-01-15","post_tax_fen":null}`)
	fc.delete("/api/payments/6").wantStatus(http.StatusOK)
	e.wantAudit(cashier, "payments.deleted", "小明",
		`{"amount_fen":1,"id":6,"member_id":2,"notes":"","payment_date":"2027-01-15","post_tax_fen":null}`)
}

// 记打款带 request_id：重复提交只记一次，两次回答逐字节一样；同一个编号内容不一样 409；日期超出范围 400。
func TestCreatePaymentRequestID(t *testing.T) {
	e := newSettleEnv(t) // 今天 2027-01-15
	body := map[string]any{"member_id": memberWalter, "amount_fen": 30_000, "payment_date": "2027-01-10", "request_id": "pay-0115-1"}
	first := e.c.post("/api/payments", body).wantStatus(http.StatusOK)
	again := e.c.post("/api/payments", body).wantStatus(http.StatusOK)
	if string(first.body) != string(again.body) {
		t.Fatalf("两次回答应一样：%s / %s", first.body, again.body)
	}
	if n := e.count(`SELECT COUNT(*) FROM payments`); n != 1 || e.auditCount("payments.created") != 1 {
		t.Fatalf("只记一次：%d", n)
	}
	body["amount_fen"] = 40_000
	e.c.post("/api/payments", body).wantError(http.StatusConflict, "request_id_conflict")
	body["request_id"] = "坏 编号"
	e.c.post("/api/payments", body).wantError(http.StatusBadRequest, "bad_request_id")
	delete(body, "request_id")
	body["payment_date"] = "2027-01-23" // 今天之后 8 天
	if got := e.c.post("/api/payments", body).wantError(http.StatusBadRequest, "bad_date"); got.Detail != "打款日期应在 2000-01-01 到 2027-01-22 之间" {
		t.Fatalf("%s", got.Detail)
	}
}

// 金额合计按筛选条件算全部符合的，不受分页影响；冲正的负数照减；没填税后的单独计数。
func TestPaymentTotals(t *testing.T) {
	e := newPaymentsEnv(t)
	for query, want := range map[string]paymentTotalsView{
		"":                    {Count: 5, AmountFen: 465_000, PostTaxFen: 276_000, PostTaxMissing: 4},
		"?limit=1&offset=3":   {Count: 5, AmountFen: 465_000, PostTaxFen: 276_000, PostTaxMissing: 4},
		"?year=2026":          {Count: 3, AmountFen: 115_000, PostTaxFen: 0, PostTaxMissing: 3},
		"?member_id=2":        {Count: 2, AmountFen: 295_000, PostTaxFen: 276_000, PostTaxMissing: 1},
		"?from=2027-01-01":    {Count: 2, AmountFen: 350_000, PostTaxFen: 276_000, PostTaxMissing: 1},
		"?member_id=999":      {},
		"?offset=100&limit=1": {Count: 5, AmountFen: 465_000, PostTaxFen: 276_000, PostTaxMissing: 4},
	} {
		var page paymentPageView
		e.c.get("/api/payments" + query).wantStatus(http.StatusOK).decode(&page)
		if page.Totals != want || page.Totals.Count != page.Total {
			t.Errorf("%s：%+v（total %d）, want %+v", query, page.Totals, page.Total, want)
		}
	}
}
