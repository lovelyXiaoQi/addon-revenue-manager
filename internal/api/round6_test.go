package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"arris/internal/accounts"
)

// 账本与流水第六轮落在接口层的样子：相邻日不可信的争议（kind untrusted、stored_missing，只能采用上游的）、确认照算的摘要里
// 关联日带着量和那批争议的版本、没带 confirm 的确认照算的说明、same_account 只在起作用时记审计并带接受的网易身份。

// untrusted 在 component 的 platform 上记一条相邻日不可信的争议：库里没有这一天（删掉那一行），上游给 0 单。返回编号。
func (e *settleEnv) untrusted(key, platform, day string) int64 {
	e.t.Helper()
	listing := e.listingID(e.component[key], platform)
	if _, err := e.conn.Exec(`DELETE FROM flow_daily WHERE listing_id = ? AND day = ?`, listing, day); err != nil {
		e.t.Fatal(err)
	}
	now := e.clock.Now().Unix()
	res, err := e.conn.Exec(`INSERT INTO flow_disputes (listing_id, day, kind, batch, stored, old_order_count, old_refund_count,
		old_gross_diamonds, old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds,
		new_refund_diamonds, new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at)
		VALUES (?, ?, 'untrusted', 'u1', 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, ?, ?, ?)`, listing, day, now, now, now)
	if err != nil {
		e.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

// 相邻日不可信：结算期详情、争议列表里是 kind untrusted、stored_missing；默认计算的拒绝写明原因；"保留库里的"是 400
// bad_decision、什么都不改；"采用上游的"写进那一天（审计带 stored_missing），之后默认计算通过。
func TestUntrustedDisputeOnlyAccepts(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	e.setBank(e.c, p.ID, "账号 1", "pe", 1_000)
	id := e.untrusted("账号 1/齿轮工坊", "pe", "2026-11-05")

	cov := e.accountRow(e.detail(e.c, p.ID), "账号 1", "pe").Coverage
	if cov.DisputedDays != 1 || cov.MissingDays != 0 || cov.Disputes[0].ID != id || cov.Disputes[0].Kind != "untrusted" ||
		!cov.Disputes[0].StoredMissing || cov.Disputes[0].StoredOrders != 0 {
		t.Fatalf("%+v", cov)
	}
	var list []disputeView
	e.c.get("/api/flow/disputes").wantStatus(http.StatusOK).decode(&list)
	if len(list) != 1 || list[0].Kind != "untrusted" || !list[0].StoredMissing || list[0].StoredFetchedAt != 0 {
		t.Fatalf("%+v", list)
	}
	got := e.c.post(e.periodPath(p.ID, "/calculate"), nil).wantError(http.StatusConflict, "flow_incomplete")
	if !strings.Contains(got.Detail, "齿轮工坊 2026-11-05 库里没有、上游 0 单（相邻日的上游值被否过，未采信）") {
		t.Fatalf("%s", got.Detail)
	}
	seen := []map[string]any{{"id": id, "version": 1}}
	e.c.post("/api/flow/disputes/resolve", map[string]any{"decision": "keep", "ids": []int64{id}, "seen": seen}).
		wantError(http.StatusBadRequest, "bad_decision")
	if n := e.count(`SELECT COUNT(*) FROM flow_disputes WHERE resolution IS NULL`); n != 1 || e.auditCount(actionDisputesResolved) != 0 {
		t.Fatalf("什么都不改：%d", n)
	}
	var out resolveDisputesView
	e.c.post("/api/flow/disputes/resolve", map[string]any{"decision": "accept", "ids": []int64{id}, "seen": seen}).
		wantStatus(http.StatusOK).decode(&out)
	if len(out.Resolved) != 1 || !out.Resolved[0].StoredMissing || out.Resolved[0].CompleteBefore || !out.Resolved[0].CompleteAfter {
		t.Fatalf("%+v", out)
	}
	if a := e.lastAuditDetail(actionDisputesResolved); !strings.Contains(a, `"stored_missing":true`) || !strings.Contains(a, `"kind":"untrusted"`) {
		t.Fatalf("审计：%s", a)
	}
	e.c.post(e.periodPath(p.ID, "/calculate"), nil).wantStatus(http.StatusOK)
}

// 确认照算的摘要里关联日带着变多之前和此刻的量、那批争议的编号和版本：预览之后关联日又多了、或者那批争议的候选值变了，
// 拿预览时的确认照算都是 409 confirm_stale（带此刻的）；只带批次、组件、日子的旧写法也是 confirm_stale（不是 422）；
// 带此刻的才算，审计里关联日的量和争议都在。没带 confirm 的确认照算，说明写的是"请求里没有带待确认的内容"。
func TestConfirmLinkCarriesGrowthAndVersions(t *testing.T) {
	e := newSettleEnv(t)
	dec := e.createPeriod(e.c, 2026, 12)
	e.coverFlows("2026-11-22", "2026-12-22")
	gear := e.listingID(e.component["账号 1/齿轮工坊"], "pe")
	if _, err := e.conn.Exec(`UPDATE flow_daily SET order_count = 1, gross_diamonds = 100, net_diamonds = 100 WHERE listing_id = ? AND day = '2026-11-21'`,
		gear); err != nil {
		t.Fatal(err)
	}
	mv := e.dispute("账号 1/齿轮工坊", "pe", "2026-11-21", "mv", 0, 0)
	if _, err := e.conn.Exec(`INSERT INTO flow_dispute_links (batch, listing_id, day, old_order_count, old_net_diamonds, new_order_count,
		new_net_diamonds, created_at) VALUES ('mv', ?, '2026-11-22', 0, 0, 1, 100, ?)`, gear, e.clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	e.setBank(e.c, dec.ID, "账号 1", "pe", 1_000)
	seen := confirmed(t, e.c, e.periodPath(dec.ID))
	v := seen["confirm"].(*confirmView)
	if len(v.Links) != 1 || v.Links[0].NewOrders != 1 || v.Links[0].NewNetDiamonds != 100 || len(v.Links[0].Disputes) != 1 ||
		v.Links[0].Disputes[0] != (confirmDisputeView{ID: mv, Version: 1}) {
		t.Fatalf("%+v", v.Links)
	}

	got := e.c.post(e.periodPath(dec.ID, "/calculate"), map[string]any{"confirm_incomplete": true}).wantError(http.StatusConflict, "confirm_stale")
	if got.Detail != "请求里没有带待确认的内容（confirm），没有计算" {
		t.Fatalf("%s", got.Detail)
	}
	old := map[string]any{"confirm_incomplete": true, "confirm": map[string]any{"links": []map[string]any{{"batch": "mv",
		"component_id": e.component["账号 1/齿轮工坊"], "platform": "pe", "day": "2026-11-22"}}}}
	if got := e.c.post(e.periodPath(dec.ID, "/calculate"), old).wantError(http.StatusConflict, "confirm_stale"); got.Detail != "待确认的内容已有变化，没有计算" {
		t.Fatalf("%s", got.Detail)
	}

	if _, err := e.conn.Exec(`UPDATE flow_dispute_links SET new_order_count = 5, new_net_diamonds = 500 WHERE batch = 'mv'`); err != nil {
		t.Fatal(err)
	}
	r := e.c.post(e.periodPath(dec.ID, "/calculate"), seen)
	r.wantError(http.StatusConflict, "confirm_stale")
	var stale struct {
		Confirm confirmView `json:"confirm"`
	}
	r.decode(&stale)
	if len(stale.Confirm.Links) != 1 || stale.Confirm.Links[0].NewOrders != 5 || stale.Confirm.Links[0].NewNetDiamonds != 500 {
		t.Fatalf("%+v", stale.Confirm)
	}
	now := map[string]any{"confirm_incomplete": true, "confirm": stale.Confirm}
	if _, err := e.conn.Exec(`UPDATE flow_disputes SET version = 2, new_order_count = 0 WHERE id = ?`, mv); err != nil {
		t.Fatal(err)
	}
	e.c.post(e.periodPath(dec.ID, "/calculate"), now).wantError(http.StatusConflict, "confirm_stale")
	if e.auditCount("income.calculated") != 0 || e.count(`SELECT COUNT(*) FROM period_shares`) != 0 {
		t.Fatal("confirm_stale 什么都不写")
	}
	e.c.post(e.periodPath(dec.ID, "/calculate"), confirmed(t, e.c, e.periodPath(dec.ID))).wantStatus(http.StatusOK)
	if a := e.lastAuditDetail("income.calculated"); !strings.Contains(a, `"new_orders":5`) || !strings.Contains(a, `"new_net_diamonds":500`) ||
		!strings.Contains(a, fmt.Sprintf(`"disputes":[{"dispute_id":%d,"version":2}]`, mv)) {
		t.Fatalf("审计：%s", a)
	}
}

// sameAccountAccounts 在假的账号管理器外面按真的账号管理器的规则填 accounts.SwapReport（规则本身在 internal/accounts 里测）：
// 身份核对不了（unverified）时带 same_account 换成功才算起作用——要过安全验证的，在回答安全验证、登录完成时；记下的网易身份
// 是 userID。
type sameAccountAccounts struct {
	*fakeAccounts
	userID  string
	pending map[string]bool // 带 same_account 发起、还在等安全验证的挑战
}

func (a *sameAccountAccounts) unverifiedNow() bool {
	a.fakeAccounts.mu.Lock()
	defer a.fakeAccounts.mu.Unlock()
	return a.fakeAccounts.unverified
}

func (a *sameAccountAccounts) used(ctx context.Context, id int64) {
	if r := accounts.SwapReportFrom(ctx); r != nil {
		r.Used, r.AccountID, r.UserID = true, id, a.userID
	}
}

func (a *sameAccountAccounts) LoginWith(ctx context.Context, id int64, email, password string, save bool, userID int64,
	opts accounts.SwapOptions) (*accounts.Challenge, error) {
	ch, err := a.fakeAccounts.LoginWith(ctx, id, email, password, save, userID, opts)
	if err == nil && opts.SameAccount && a.unverifiedNow() {
		if ch != nil {
			a.pending[ch.ID] = true
		} else {
			a.used(ctx, id)
		}
	}
	return ch, err
}

func (a *sameAccountAccounts) AnswerChallenge(ctx context.Context, challengeID, validate string, userID int64) (*accounts.Challenge, error) {
	ch, _ := a.fakeAccounts.LookupChallenge(challengeID, userID)
	next, err := a.fakeAccounts.AnswerChallenge(ctx, challengeID, validate, userID)
	if err == nil && ch != nil && a.pending[challengeID] {
		delete(a.pending, challengeID)
		if next != nil {
			a.pending[next.ID] = true
		} else {
			a.used(ctx, ch.AccountID)
		}
	}
	return next, err
}

func (a *sameAccountAccounts) ImportCookieWith(ctx context.Context, id int64, raw string, opts accounts.SwapOptions) (*accounts.Account, error) {
	out, err := a.fakeAccounts.ImportCookieWith(ctx, id, raw, opts)
	if err == nil && opts.SameAccount && a.unverifiedNow() {
		a.used(ctx, id)
	}
	return out, err
}

// same_account 没起作用（身份核对得了）时不记 settings.netease_same_account_confirmed；要过安全验证的，发起时不记，回答安全
// 验证、登录完成时记，带接受的网易身份。
func TestSameAccountAuditOnlyWhenItTookEffect(t *testing.T) {
	e := newAdminEnv(t)
	e.srv.deps.Accounts = &sameAccountAccounts{fakeAccounts: e.accts, userID: "U-1", pending: map[string]bool{}}
	id := e.newNeteaseAccount("账号 1")
	body := loginBody(true)
	body["same_account"] = true
	if v := decodeLogin(t, e.c.post(neteasePath(id, "/login"), body)); v.Result != "logged_in" {
		t.Fatalf("%+v", v)
	}
	e.c.do(http.MethodPut, neteasePath(id, "/cookie"), map[string]any{"cookie": neteaseCookie, "same_account": true}).wantStatus(http.StatusOK)
	if n := e.auditCount(actionNeteaseSameAccount); n != 0 {
		t.Fatalf("没起作用不记：%d", n)
	}
	e.accts.unverified = true
	e.accts.script(loginStep{captcha: "slide"})
	v := decodeLogin(t, e.c.post(neteasePath(id, "/login"), body))
	if v.Result != "captcha_required" || e.auditCount(actionNeteaseSameAccount) != 0 {
		t.Fatalf("发起时不记：%+v", v)
	}
	e.c.post("/api/netease/challenges/"+v.Challenge.ID, map[string]any{"validate": neteaseValidate}).wantStatus(http.StatusOK)
	rows := e.auditOf("frank", actionNeteaseSameAccount)
	if len(rows) != 1 || !strings.Contains(rows[0].Detail, `"via":"login"`) || !strings.Contains(rows[0].Detail, `"user_id":"U-1"`) ||
		!strings.Contains(rows[0].Detail, fmt.Sprintf(`"account_id":%d`, id)) {
		t.Fatalf("审计：%+v", rows)
	}
}

// 账务类操作要先完成身份确认（评审的，保留）：录到账、确认照算、记打款、删打款、改比例、删比例、裁决流水争议，7 个 403
// reauth_required，除了会话表（记下这次被要求确认）什么表都没写——用测试里临时建的触发器记下每一次写。
func TestFinanceReauthWritesNothingButSessions(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	c := e.loggedIn(e.admin)
	rows, err := e.conn.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var tbl string
		if err := rows.Scan(&tbl); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, tbl)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if _, err := e.conn.Exec(`CREATE TABLE changed (tbl TEXT)`); err != nil {
		t.Fatal(err)
	}
	for _, tbl := range tables {
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			if _, err := e.conn.Exec(fmt.Sprintf(`CREATE TRIGGER review_%s_%s AFTER %s ON %s BEGIN INSERT INTO changed (tbl) VALUES ('%s'); END`,
				tbl, op, op, tbl, tbl)); err != nil {
				t.Fatal(err)
			}
		}
	}
	shares := "/api/components/" + itoa(e.component["账号 1/齿轮工坊"]) + "/shares"
	for _, req := range []struct {
		verb, uri string
		body      any
	}{
		{http.MethodPut, e.bankPath(p.ID, "账号 1", "pe"), map[string]any{"bank_amount_fen": nil}},
		{http.MethodPost, e.periodPath(p.ID, "/calculate"), map[string]any{"confirm_incomplete": true, "confirm": map[string]any{}}},
		{http.MethodPost, "/api/payments", map[string]any{"member_id": memberFrank, "amount_fen": 7, "payment_date": "2027-01-10", "request_id": "free"}},
		{http.MethodDelete, "/api/payments/1", nil},
		{http.MethodPost, shares, map[string]any{"effective_from": "2027-01-01", "entries": []map[string]any{{"member_id": 1, "ratio_bps": 10000}}}},
		{http.MethodDelete, shares + "/1", nil},
		{http.MethodPost, "/api/flow/disputes/resolve", map[string]any{"decision": "accept", "ids": []int64{1}, "seen": []map[string]any{{"id": 1, "version": 1}}}},
	} {
		e.clock.Advance(time.Minute)
		c.do(req.verb, req.uri, req.body).wantError(http.StatusForbidden, "reauth_required")
	}
	var count, other int
	if err := e.conn.QueryRow(`SELECT COUNT(*), COALESCE(SUM(tbl <> 'sessions'), 0) FROM changed`).Scan(&count, &other); err != nil || count != 7 || other != 0 {
		t.Fatal(count, other, err)
	}
}
