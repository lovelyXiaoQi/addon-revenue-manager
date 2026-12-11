package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/catalog"
	"arris/internal/db"
)

// 账本的几处修复落在接口层的样子，和账务操作的身份确认。
// 环境是 settleEnv：2026-11 结算期（10-23 ~ 11-21），今天 2027-01-15。

// dispute 在 component 的 platform 上记一条没裁决的流水争议：那一天库里的值留着、取数时刻清成 0（同 flow.saveFetched），
// 上游这次给 orders 单、net 钻石，取数时刻是现在。返回争议的编号。
func (e *settleEnv) dispute(key, platform, day, batch string, orders, net int64) int64 {
	e.t.Helper()
	listing := e.listingID(e.component[key], platform)
	res, err := e.conn.Exec(`INSERT INTO flow_disputes (listing_id, day, kind, batch, old_order_count, old_refund_count,
		old_gross_diamonds, old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds,
		new_refund_diamonds, new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at)
		SELECT listing_id, day, 'shrunk', ?, order_count, refund_count, gross_diamonds, refund_diamonds, net_diamonds, fetched_at,
		       ?, 0, ?, 0, ?, ?, ?, ?
		FROM flow_daily WHERE listing_id = ? AND day = ?`, batch, orders, net, net, e.clock.Now().Unix(), e.clock.Now().Unix(),
		e.clock.Now().Unix(), listing, day)
	if err != nil {
		e.t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		e.t.Fatalf("没有 %s/%s %s 这一天的流水", key, platform, day)
	}
	id, _ := res.LastInsertId()
	if _, err := e.conn.Exec(`UPDATE flow_daily SET fetched_at = 0 WHERE listing_id = ? AND day = ?`, listing, day); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// 流水争议从头到尾：结算期详情看得到（哪件作品、哪天、库里几单、上游几单），页头数得到；默认计算被拦；列出（默认只列没裁决的，
// 按结算期、账号、组件、平台筛）；没完成身份确认时裁决 403、什么都没改；整组采用上游的以后能算，审计里有每一天的前后值。
func TestDisputesEndToEnd(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	e.setBank(e.c, p.ID, "账号 1", "pe", 663_432)
	disputeAt := e.clock.Now().Unix()
	id := e.dispute("账号 1/齿轮工坊", "pe", "2026-11-01", "batch-1", 1, 100)

	d := e.detail(e.c, p.ID)
	cov := e.accountRow(d, "账号 1", "pe").Coverage
	if cov.DisputedDays != 1 || len(cov.Disputes) != 1 || cov.Disputes[0].ID != id || cov.Disputes[0].Name != "齿轮工坊" ||
		cov.Disputes[0].Day != "2026-11-01" || cov.Disputes[0].StoredOrders != 10 || cov.Disputes[0].UpstreamOrders != 1 ||
		cov.Disputes[0].StoredNet != 1_932_400 || cov.Disputes[0].UpstreamNet != 100 || cov.Disputes[0].Batch != "batch-1" ||
		cov.Disputes[0].Kind != "shrunk" || cov.Incomplete != 0 || cov.MissingDays != 0 || len(cov.Gaps) != 0 {
		t.Fatalf("详情里的争议（只算争议、不算缺失）：%+v", cov)
	}
	if d.Sync.DisputedDays != 1 || d.Sync.Incomplete != 0 || d.Sync.MissingDays != 0 {
		t.Fatalf("页头：%+v", d.Sync)
	}
	got := e.c.post(e.periodPath(p.ID, "/calculate"), nil).wantError(http.StatusConflict, "flow_incomplete")
	// 只有争议、没有缺失：开头照实写"有没裁决的流水争议"，不说"流水没拉全"。
	if got.Detail != "有没裁决的流水争议：账号 1 手机版：1 天流水有争议（齿轮工坊 2026-11-01 库里 10 单、上游 1 单）。" {
		t.Fatalf("%s", got.Detail)
	}

	list := func(c *client, query string) []disputeView {
		t.Helper()
		var out []disputeView
		c.get("/api/flow/disputes" + query).wantStatus(http.StatusOK).decode(&out)
		return out
	}
	if l := list(e.c, ""); len(l) != 1 || l[0].ID != id || l[0].ComponentID != e.component["账号 1/齿轮工坊"] ||
		l[0].ItemID != "4600000000000000001" || l[0].AccountLabel != "账号 1" || l[0].Platform != "pe" || l[0].Resolution != nil ||
		l[0].Stored.NetDiamonds != 1_932_400 || l[0].Upstream.OrderCount != 1 || l[0].ResolvedAt != nil {
		t.Fatalf("列出：%+v", l)
	}
	for query, n := range map[string]int{
		"?period_id=" + itoa(p.ID): 1, "?account_id=" + itoa(e.acct["账号 2"]): 0, "?platform=pc": 0,
		"?component_id=" + itoa(e.component["账号 1/齿轮工坊"]): 1, "?component_id=99999": 0, "?from=2026-11-02": 0, "?to=2026-11-01": 1,
	} {
		if l := list(e.c, query); len(l) != n {
			t.Fatalf("%s：%+v", query, l)
		}
	}
	e.c.get("/api/flow/disputes?status=bogus").wantError(http.StatusBadRequest, "invalid_input")

	// 权限：只读（income.view.all）能列、不能裁决；只看自己的不能列。
	viewer := e.loggedIn(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	if l := list(viewer, ""); len(l) != 1 {
		t.Fatalf("只读：%+v", l)
	}
	body := map[string]any{"decision": "accept", "batch": "batch-1", "seen": seenOf(t, e.conn, "batch = 'batch-1'")}
	viewer.post("/api/flow/disputes/resolve", body).wantError(http.StatusForbidden, "forbidden")
	member := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	member.get("/api/flow/disputes").wantError(http.StatusForbidden, "forbidden")

	// 没完成身份确认：403，争议还在、流水没变、没有审计。
	fresh := e.loggedIn(e.admin)
	fresh.post("/api/flow/disputes/resolve", body).wantError(http.StatusForbidden, "reauth_required")
	if n := e.count(`SELECT COUNT(*) FROM flow_disputes WHERE resolution IS NULL`); n != 1 {
		t.Fatalf("被要求确认时不该裁决：%d", n)
	}
	if n := e.count(`SELECT net_diamonds FROM flow_daily WHERE listing_id = ? AND day = '2026-11-01'`,
		e.listingID(e.component["账号 1/齿轮工坊"], "pe")); n != 1_932_400 || e.auditCount(actionDisputesResolved) != 0 {
		t.Fatalf("被要求确认时流水不该变：%d", n)
	}

	// 选法不对的；没带 seen 的。
	seen := body["seen"]
	e.c.post("/api/flow/disputes/resolve", map[string]any{"decision": "accept", "seen": seen}).wantError(http.StatusBadRequest, "bad_selection")
	e.c.post("/api/flow/disputes/resolve", map[string]any{"decision": "accept", "component_id": e.component["账号 1/齿轮工坊"], "seen": seen}).
		wantError(http.StatusBadRequest, "invalid_input")
	e.c.post("/api/flow/disputes/resolve", map[string]any{"decision": "maybe", "batch": "batch-1", "seen": seen}).wantError(http.StatusBadRequest, "invalid_input")
	e.c.post("/api/flow/disputes/resolve", map[string]any{"decision": "accept", "batch": "batch-1"}).wantError(http.StatusBadRequest, "invalid_input")
	e.c.post("/api/flow/disputes/resolve", map[string]any{"decision": "accept", "batch": "batch-1", "seen": []any{}}).
		wantError(http.StatusBadRequest, "invalid_input")
	// 选中的和看到的不一样（这里选了一个不存在的批次）：整组不做，current 是此刻选中的（空）。
	e.c.post("/api/flow/disputes/resolve", map[string]any{"decision": "accept", "batch": "nope", "seen": seen}).
		wantError(http.StatusConflict, "dispute_changed")

	fresh.reauth(e.admin)
	var res resolveDisputesView
	fresh.post("/api/flow/disputes/resolve", body).wantStatus(http.StatusOK).decode(&res)
	if len(res.Resolved) != 1 || res.Resolved[0].ID != id || res.Resolved[0].Resolution == nil || *res.Resolved[0].Resolution != "accept" ||
		res.Resolved[0].Before.NetDiamonds != 1_932_400 || res.Resolved[0].After.NetDiamonds != 100 || res.Resolved[0].CompleteBefore ||
		!res.Resolved[0].CompleteAfter || res.Resolved[0].ResolvedByName == nil || *res.Resolved[0].ResolvedByName != "frank" {
		t.Fatalf("裁决：%+v", res)
	}
	e.wantAudit(e.admin, actionDisputesResolved, itoa(e.component["账号 1/齿轮工坊"]), fmt.Sprintf(
		`{"account_id":%d,"days":[{"after":{"fetched_at":%d,"gross_diamonds":100,"net_diamonds":100,"order_count":1,"refund_count":0,`+
			`"refund_diamonds":0},"batch":"batch-1","before":{"fetched_at":0,"gross_diamonds":1932400,"net_diamonds":1932400,"order_count":10,`+
			`"refund_count":0,"refund_diamonds":0},"complete_after":true,"complete_before":false,"day":"2026-11-01","dispute_id":%d,"kind":"shrunk",`+
			`"version":1}],`+
			`"decision":"accept","item_id":"4600000000000000001","platform":"pe"}`, e.acct["账号 1"], disputeAt, id))
	fresh.post("/api/flow/disputes/resolve", body).wantError(http.StatusConflict, "dispute_changed")
	if l := list(e.c, ""); len(l) != 0 {
		t.Fatalf("默认只列没裁决的：%+v", l)
	}
	if l := list(e.c, "?status=all"); len(l) != 1 || l[0].Resolution == nil || *l[0].Resolution != "accept" || l[0].ResolvedBy == nil ||
		*l[0].ResolvedBy != e.admin.ID || l[0].ResolvedByName == nil {
		t.Fatalf("连裁决过的：%+v", l)
	}
	var calc calcResultView
	fresh.post(e.periodPath(p.ID, "/calculate"), nil).wantStatus(http.StatusOK).decode(&calc)
	if calc.Rows != 1 || len(calc.Incomplete) != 0 {
		t.Fatalf("裁决之后能算：%+v", calc)
	}
	// 采用上游的之后，齿轮工坊手机版只剩 100 钻：到账几乎全给了没登记的作品那部分（进公账）。
	if row := e.accountRow(e.detail(e.c, p.ID), "账号 1", "pe"); row.TotalDiamonds != 78_100 {
		t.Fatalf("%+v", row)
	}
}

// 按组件 + 平台 + 日期保留库里的；确认照算时争议列进计算结果和审计。
func TestDisputeKeepByComponentAndConfirmedCalculation(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	e.setBank(e.c, p.ID, "账号 1", "pe", 663_432)
	e.dispute("账号 1/齿轮工坊", "pe", "2026-11-01", "b1", 1, 100)
	e.dispute("账号 1/没登记的作品", "pe", "2026-11-01", "b2", 0, 0)
	var calc calcResultView
	e.c.post(e.periodPath(p.ID, "/calculate"), confirmed(t, e.c, e.periodPath(p.ID))).wantStatus(http.StatusOK).decode(&calc)
	if len(calc.Incomplete) != 1 || calc.Incomplete[0].DisputedDays != 2 || calc.Incomplete[0].Components != 0 ||
		calc.Incomplete[0].MissingDays != 0 {
		t.Fatalf("%+v", calc.Incomplete)
	}
	if a := e.lastAuditDetail("income.calculated"); !strings.Contains(a, `"disputed_days":2`) || !strings.Contains(a, `"upstream_orders":1`) {
		t.Fatalf("审计：%s", a)
	}
	var res resolveDisputesView
	e.pulledToday()
	e.c.post("/api/flow/disputes/resolve", map[string]any{"decision": "keep", "component_id": e.component["账号 1/没登记的作品"], "platform": "pe",
		"from": "2026-11-01", "to": "2026-11-30", "seen": seenOf(t, e.conn, "batch = 'b2'")}).wantStatus(http.StatusOK).decode(&res)
	if len(res.Resolved) != 1 || res.Resolved[0].ComponentID != e.component["账号 1/没登记的作品"] || res.Resolved[0].After != res.Resolved[0].Before ||
		!res.Resolved[0].CompleteAfter {
		t.Fatalf("%+v", res)
	}
	if cov := e.accountRow(e.detail(e.c, p.ID), "账号 1", "pe").Coverage; cov.DisputedDays != 1 || cov.Disputes[0].Day != "2026-11-01" {
		t.Fatalf("%+v", cov)
	}
}

// 账务操作要先完成身份确认（负责人 2026-12-08 定的）：录到账、计算、记打款、删打款、设分成比例、删分成比例。没确认时
// 403 reauth_required、库里什么都没变（带请求编号的打款：编号没有用掉）；确认之后同一个请求成功。
func TestFinanceWritesNeedStepUp(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	var existing paymentView
	e.c.post("/api/payments", map[string]any{"member_id": memberWalter, "amount_fen": 5, "payment_date": "2027-01-10"}).
		wantStatus(http.StatusOK).decode(&existing)
	var set shareSetView
	e.c.post("/api/components/"+itoa(e.component["账号 2/田园厨房"])+"/shares", map[string]any{
		"effective_from": "2026-12-01", "entries": []map[string]any{{"member_id": memberSM, "ratio_bps": 10000}}}).
		wantStatus(http.StatusOK).decode(&set)

	type write struct {
		name, method, path string
		body               any
		ok                 int
	}
	writes := []write{
		{"录到账", http.MethodPut, e.bankPath(p.ID, "账号 1", "pe"), map[string]any{"bank_amount_fen": 663_432}, http.StatusNoContent},
		{"计算", http.MethodPost, e.periodPath(p.ID, "/calculate"), nil, http.StatusOK},
		{"记打款", http.MethodPost, "/api/payments", map[string]any{"member_id": memberFrank, "amount_fen": 100, "payment_date": "2027-01-10",
			"request_id": "req-1"}, http.StatusOK},
		{"删打款", http.MethodDelete, "/api/payments/" + itoa(existing.ID), nil, http.StatusOK},
		{"设分成比例", http.MethodPost, "/api/components/" + itoa(e.component["账号 3/方块家具"]) + "/shares", map[string]any{
			"effective_from": "2027-01-01", "entries": []map[string]any{{"member_id": memberSM, "ratio_bps": 10000}}}, http.StatusOK},
		{"删分成比例", http.MethodDelete, "/api/components/" + itoa(e.component["账号 2/田园厨房"]) + "/shares/" + itoa(set.ID), nil, http.StatusOK},
	}
	state := func() string {
		return fmt.Sprint(e.count(`SELECT COUNT(*) FROM period_accounts WHERE bank_amount_fen IS NOT NULL`),
			e.count(`SELECT COUNT(*) FROM period_accounts WHERE calculated_at IS NOT NULL`), e.count(`SELECT COUNT(*) FROM payments`),
			e.count(`SELECT COUNT(*) FROM payment_requests`), e.count(`SELECT COUNT(*) FROM share_sets`), e.count(`SELECT COUNT(*) FROM audit_log`))
	}
	fresh := e.loggedIn(e.admin) // 新登录的会话：还没确认过
	before := state()
	for _, w := range writes {
		fresh.do(w.method, w.path, w.body).wantError(http.StatusForbidden, "reauth_required")
		if got := state(); got != before {
			t.Fatalf("%s：被要求确认时不该有任何变化：%s → %s", w.name, before, got)
		}
	}
	fresh.reauth(e.admin)
	for _, w := range writes {
		fresh.do(w.method, w.path, w.body).wantStatus(w.ok)
	}
	// 记打款重发一次（前端确认后自动重发的样子）：同一个编号只记一笔。
	var again paymentView
	fresh.post("/api/payments", writes[2].body).wantStatus(http.StatusOK).decode(&again)
	if n := e.count(`SELECT COUNT(*) FROM payments WHERE request_id = 'req-1'`); n != 1 {
		t.Fatalf("同一个请求编号只记一笔：%d", n)
	}
	// 删掉以后，迟到的同一个请求不再记一笔。
	fresh.delete("/api/payments/" + itoa(again.ID)).wantStatus(http.StatusOK)
	fresh.post("/api/payments", writes[2].body).wantError(http.StatusConflict, "payment_deleted")
	if n := e.count(`SELECT COUNT(*) FROM payments WHERE member_id = ?`, memberFrank); n != 0 {
		t.Fatalf("删掉的打款不该被重发记回来：%d", n)
	}
	// 不纳入的照旧不要确认：新建结算期、改备注、设跳过拉取。
	other := e.loggedIn(e.admin)
	other.post("/api/periods", map[string]any{"year": 2026, "month": 12}).wantStatus(http.StatusOK)
	other.patch(e.periodPath(p.ID), map[string]any{"notes": "备注"}).wantStatus(http.StatusOK)
	other.patch("/api/components/"+itoa(e.component["账号 1/齿轮工坊"])+"/platforms/pc", map[string]any{"skip_sync": true}).wantStatus(http.StatusOK)
}

// H10（评审的 TestRound2PeriodSnapshot）：读详情的事务开始以后，另一个人把到账从 100 改成 1000、在详情读完之前提交：同一份回答里
// 成员应得、来源明细之和、已付加未付三者相等。（修之前五次都是 earned=40、sum(items)=400、unpaid=400。）
func TestPeriodDetailIsOneSnapshot(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	e.setBank(e.c, p.ID, "账号 1", "pc", 100)
	e.calculate(e.c, p.ID)
	e.conn.SetMaxOpenConns(1)
	old := e.led.Now
	var entered atomic.Bool
	done := make(chan error, 1)
	e.led.Now = func() time.Time {
		if entered.CompareAndSwap(false, true) {
			waits := e.conn.Stats().WaitCount
			go func() {
				amount := int64(1000)
				done <- e.led.SetBankAmount(e.ctx, p.ID, e.acct["账号 1"], "pc", &amount, nil)
			}()
			deadline := time.Now().Add(3 * time.Second)
			for e.conn.Stats().WaitCount == waits && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
		}
		return old()
	}
	d := e.detail(e.c, p.ID)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	e.led.Now = old
	for _, m := range d.MemberShares {
		var sum int64
		for _, it := range m.Items {
			sum += it.EarnedFen
		}
		if m.EarnedFen != sum || m.PaidFen == nil || *m.PaidFen+*m.UnpaidFen != m.EarnedFen {
			t.Fatalf("同一份回答里对不上：%+v", m)
		}
	}
	if got := e.memberEarned(e.detail(e.c, p.ID), memberFrank); got != 400 {
		t.Fatalf("改完以后：%d", got)
	}
}

func (e *settleEnv) memberEarned(d periodDetailView, member int64) int64 {
	for _, m := range d.MemberShares {
		if m.MemberID == member {
			return m.EarnedFen
		}
	}
	return 0
}

// M3（评审的 TestRound2SyncPanicEvent）：后台重拉在调度器里出了程序错误：任务结果是 internal，本期记录里照样有这一次（带出错的
// 原因）。（修之前任务结束了，本期记录里没有。）
func TestPeriodSyncPanicIsRecorded(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	e.syncer.set(func(f *fakeSyncer) { f.panicWith = "synthetic" })
	var job syncJobView
	e.c.post(e.periodPath(p.ID, "/sync"), nil).wantStatus(http.StatusAccepted).decode(&job)
	e.waitJob("period:" + itoa(p.ID))
	var done syncJobView
	e.c.get("/api/sync/jobs/" + job.ID).wantStatus(http.StatusOK).decode(&done)
	var events []periodEventView
	e.c.get(e.periodPath(p.ID, "/events")).wantStatus(http.StatusOK).decode(&events)
	n := 0
	for _, ev := range events {
		if ev.Kind == "synced" && ev.Error == "服务器内部错误" && ev.Actor != nil {
			n++
		}
	}
	if done.Result == nil || done.Result.ErrorCode != "internal" || n != 1 {
		t.Fatalf("%+v %+v", done.Result, events)
	}
	if strings.Contains(e.logs.String(), "synthetic") {
		t.Fatal("日志里不该有 panic 的值")
	}
}

// M1（评审的 TestRound2HiddenGapInSyncSummary）：算完之后才新增的电脑版作品没有定格、不在组件明细里，页头照样数它的缺口
// （与账号行同一口径）。（修之前账号行缺 30 天，页头 0。）
func TestHeaderCountsComponentsAddedAfterCalculation(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	e.setBank(e.c, p.ID, "账号 1", "pc", 100)
	e.calculate(e.c, p.ID)
	e.addComponent(e.acct["账号 1"], "4600000000000098765", "NEW", "pc")
	d := e.detail(e.c, p.ID)
	if row := e.accountRow(d, "账号 1", "pc"); row.Coverage.MissingDays != 30 || d.Sync.MissingDays != 30 || d.Sync.Incomplete != 1 {
		t.Fatalf("账号行 %+v，页头 %+v", row.Coverage, d.Sync)
	}
}

// M4（评审的 TestReviewUnverifiedProgress、TestReviewSoldHeader）：一个平台已算、另一个平台没录到账又没拉全：账号行标出待核对，
// 进度把它算进 rows、单列 unverified，所以进度不满格、整期部分结清；算没算过给明确的布尔值。卖过的作品下架并清空上架时间：
// 页头照样数它的缺口。
func TestUnverifiedRowsInProgressAndHeader(t *testing.T) {
	e := newGapEnv(t)
	pc := e.addComponent(e.acct, "4600000000000000777", "PC", "pc")
	e.save(e.gear, "2026-11-10", "2026-11-21")
	e.c.do(http.MethodPut, e.path("/accounts/"+itoa(e.acct)+"/pe"), map[string]any{"bank_amount_fen": 100}).wantStatus(http.StatusNoContent)
	e.c.post(e.path("/calculate"), nil).wantStatus(http.StatusOK)
	d := e.detail()
	if d.Status != "partial" || d.Progress.Rows != 2 || d.Progress.Entered != 1 || d.Progress.Calculated != 1 || d.Progress.Unverified != 1 {
		t.Fatalf("进度：%s %+v", d.Status, d.Progress)
	}
	var pe, pcRow accountRowView
	for _, r := range d.Accounts {
		if r.Platform == "pe" {
			pe = r
		} else {
			pcRow = r
		}
	}
	if !pe.Calculated || pe.Unverified || pcRow.Calculated || !pcRow.Unverified || pcRow.CalculatedAt != 0 {
		t.Fatalf("账号行：%+v / %+v", pe, pcRow)
	}
	_ = pc

	g := newGapEnv(t)
	if _, err := g.conn.Exec(`UPDATE listings SET status = 'offline', online_time = NULL WHERE component_id = ?`, g.gear); err != nil {
		t.Fatal(err)
	}
	gd := g.detail()
	if gd.Sync.MissingDays != 12 || gd.Accounts[0].Coverage.MissingDays != 12 {
		t.Fatalf("页头和账号行同一口径：%+v %+v", gd.Sync, gd.Accounts[0].Coverage)
	}
}

// H7（报表）：年终合计、结算期列表合计越界时 422 amount_overflow，不给出回绕的数字。（修之前 HTTP 200、−2^63。）
func TestReportSumsDoNotWrap(t *testing.T) {
	e := newGapEnv(t)
	for _, name := range []string{"X", "Y"} {
		m, err := e.cat.CreateMember(e.ctx, name, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.conn.Exec(`INSERT INTO period_shares (period_id, member_id, platform, earned_fen) VALUES (?, ?, 'pe', ?)`,
			e.period.ID, m.ID, int64(1)<<62); err != nil {
			t.Fatal(err)
		}
	}
	e.c.get("/api/settlements/2026").wantError(http.StatusUnprocessableEntity, "amount_overflow")

	g := newGapEnv(t)
	a2 := g.addAccount("second", 1)
	id2 := g.addComponent(a2, "4600000000000000777", "second", "pe")
	if _, err := g.conn.Exec(`DELETE FROM flow_daily`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{g.listingID(g.gear, "pe"), g.listingID(id2, "pe")} {
		if _, err := g.conn.Exec(`INSERT INTO flow_daily (listing_id, day, order_count, gross_diamonds, net_diamonds, fetched_at)
			VALUES (?, '2026-11-01', 1, ?, ?, 0)`, id, int64(1)<<62, int64(1)<<62); err != nil {
			t.Fatal(err)
		}
	}
	g.c.get("/api/periods").wantError(http.StatusUnprocessableEntity, "amount_overflow")
	// 同一个组件跨两天：SQLite 自己求和越界，也是 422。
	if _, err := g.conn.Exec(`INSERT INTO flow_daily (listing_id, day, order_count, gross_diamonds, net_diamonds, fetched_at)
		VALUES (?, '2026-11-02', 1, ?, ?, 0)`, g.listingID(g.gear, "pe"), int64(1)<<62, int64(1)<<62); err != nil {
		t.Fatal(err)
	}
	g.c.get("/api/flow/components?from=2026-11-01&to=2026-11-30").wantError(http.StatusUnprocessableEntity, "amount_overflow")
}

// H8（接口层）：账号绑定的成员编号是 0（手工改过的库里可能有）：当成没绑定，只看自己的人什么都看不到——不会因为 0 在账本里
// 表示"不限成员"而看到全部。
func TestMemberZeroBindingSeesNothing(t *testing.T) {
	e := newBalanceEnv(t)
	if _, err := e.conn.Exec(`INSERT INTO members (id, name, created_at, updated_at) VALUES (0, '零', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	u := e.makeUser("zero", userOpts{roles: []string{"member"}})
	if _, err := e.conn.Exec(`UPDATE users SET member_id = 0 WHERE id = ?`, u.ID); err != nil {
		t.Fatal(err)
	}
	c := e.loggedIn(u)
	var page paymentPageView
	c.get("/api/payments").wantStatus(http.StatusOK).decode(&page)
	var balances []balanceView
	c.get("/api/balances").wantStatus(http.StatusOK).decode(&balances)
	var year settlementView
	c.get("/api/settlements/2026").wantStatus(http.StatusOK).decode(&year)
	var periods []periodSummaryView
	c.get("/api/periods").wantStatus(http.StatusOK).decode(&periods)
	var years yearsView
	c.get("/api/years").wantStatus(http.StatusOK).decode(&years)
	if page.Total != 0 || len(page.Items) != 0 || len(balances) != 0 || len(year.Members) != 0 || len(periods) != 0 || len(years.Years) != 0 {
		t.Fatalf("什么都不该看到：%+v %+v %+v %+v %+v", page, balances, year, periods, years)
	}
	c.get("/api/members/0").wantError(http.StatusNotFound, "not_found")
}

// 成员列表：有 admin.users 的人每位成员带绑定的平台账号（没有绑定的是空数组）；没有这个权限的人响应里没有这个字段。
func TestMemberListCarriesBoundAccountsForAdmins(t *testing.T) {
	e := newAdminEnv(t)
	var raw []map[string]json.RawMessage
	e.c.get("/api/members").wantStatus(http.StatusOK).decode(&raw)
	if string(raw[0]["accounts"]) == "" || string(raw[1]["accounts"]) != "[]" {
		t.Fatalf("管理员：%v / %s", raw[0], raw[1]["accounts"])
	}
	viewer := e.loggedIn(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	var plain []map[string]json.RawMessage
	viewer.get("/api/members").wantStatus(http.StatusOK).decode(&plain)
	for _, m := range plain {
		if _, ok := m["accounts"]; ok {
			t.Fatalf("没有 admin.users 不该有 accounts：%v", m)
		}
	}
}

// 组件和它的各平台带 never_listed、free（catalog 的判断，含"曾经确认上架过"）和 needs_shares（同待处理事项的 shares_missing）；
// 拉取状态的行带 never_listed。
func TestComponentListingFlags(t *testing.T) {
	e := newComponentEnv(t)
	// 从未上架：审核中、没有上架时间、没确认上架过。
	var never int64
	if err := db.Tx(e.ctx, e.conn, func(tx *sql.Tx) error {
		got, err := e.cat.EnsureListing(e.ctx, tx, e.acct2, "pe", catalog.RemoteItem{ItemID: "4600000000000000555", Name: "审核中的",
			Status: "reviewing", PriceType: "free"})
		never = got.ComponentID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// 曾经确认上架过、后来下架清空了上架时间：不算从未上架。
	if _, err := e.conn.Exec(`UPDATE listings SET status = 'offline', online_time = NULL WHERE component_id = ?`, e.kitchen); err != nil {
		t.Fatal(err)
	}
	e.addFlow(e.lib, "pe", "2026-12-01", 1, 300, 0)
	var list []componentView
	e.c.get("/api/components").wantStatus(http.StatusOK).decode(&list)
	byID := map[int64]componentView{}
	for _, c := range list {
		byID[c.ID] = c
	}
	if c := byID[never]; !c.NeverListed || !c.Free || !c.Platforms[0].NeverListed || !c.Platforms[0].Free || c.NeedsShares {
		t.Fatalf("从未上架、免费：%+v", c)
	}
	if c := byID[e.kitchen]; c.NeverListed || c.Platforms[0].NeverListed {
		t.Fatalf("曾经上架过：%+v", c)
	}
	if c := byID[e.lib]; !c.NeedsShares || c.Free {
		t.Fatalf("有流水、没比例：%+v", c)
	}
	var states []syncStateRow
	e.c.get("/api/sync/states").wantStatus(http.StatusOK).decode(&states)
	for _, s := range states {
		if (s.ComponentID == never) != s.NeverListed {
			t.Fatalf("拉取状态：%+v", s)
		}
	}
}

// L3：手动刷新作品列表的回复、任务结果、审计带上"这次没看到"的个数。
func TestRefreshListingsReportsUnseen(t *testing.T) {
	e := newComponentEnv(t)
	e.syncer.set(func(f *fakeSyncer) { f.refresh = catalog.MirrorResult{Updated: 3, Unseen: 2} })
	var v listingsRefreshView
	e.c.post("/api/sync/accounts/"+itoa(e.acct1)+"/listings", nil).wantStatus(http.StatusOK).decode(&v)
	if v.Unseen != 2 || v.Missing != 0 {
		t.Fatalf("%+v", v)
	}
	if a := e.lastAuditDetail("sync.listings_refreshed"); !strings.Contains(a, `"unseen":2`) {
		t.Fatalf("审计：%s", a)
	}
}

// F5：库里有 1999 年的历史打款：年终结算和打款记录都能按 1999 年打开。
func TestYearBefore2000WithData(t *testing.T) {
	e := newSettleEnv(t)
	e.c.get("/api/settlements/1999").wantError(http.StatusBadRequest, "bad_year")
	if _, err := e.conn.Exec(`INSERT INTO payments (member_id, amount_fen, payment_date, created_at) VALUES (?, 77, '1999-12-31', 0)`,
		memberFrank); err != nil {
		t.Fatal(err)
	}
	var year settlementView
	e.c.get("/api/settlements/1999").wantStatus(http.StatusOK).decode(&year)
	var page paymentPageView
	e.c.get("/api/payments?year=1999").wantStatus(http.StatusOK).decode(&page)
	if len(year.Members) == 0 || year.Members[0].PaidFen != 77 || page.Total != 1 {
		t.Fatalf("%+v %+v", year, page)
	}
}

// 跳过拉取的平台：库里已有的流水照常计入结算期，明细里标着 skip_sync。
func TestSkippedPlatformInPeriodDetail(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	e.c.patch("/api/components/"+itoa(e.component["账号 1/齿轮工坊"])+"/platforms/pc", map[string]any{"skip_sync": true}).wantStatus(http.StatusOK)
	e.setBank(e.c, p.ID, "账号 1", "pc", 136_224)
	res := e.calculate(e.c, p.ID)
	d := e.detail(e.c, p.ID)
	rec := e.record(d, "账号 1/齿轮工坊", "pc")
	if !rec.SkipSync || rec.Totals.NetDiamonds != 412_800 || res.DistributableFen != 136_224 || res.CompanyFen != 0 {
		t.Fatalf("%+v %+v", rec, res)
	}
}

// 账号视图带已识别设备这一路的锁定（device_locked_until）：只锁了某个已识别设备时 locked 是 false、它不是 null；解锁之后是 null。
func TestUserViewShowsDeviceLock(t *testing.T) {
	e := newAdminEnv(t)
	u := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	for range 5 {
		if _, err := e.conn.Exec(`INSERT INTO login_attempts (scope, user_key, user_id, ip, device, outcome, created_at)
			VALUES ('device', 'alice', ?, '192.0.2.20', 'dev-hash', 0, ?)`, u.ID, e.clock.Now().Unix()); err != nil {
			t.Fatal(err)
		}
	}
	var raw map[string]json.RawMessage
	for _, v := range e.usersRaw() {
		if jsonInt(t, v["id"]) == u.ID {
			raw = v
		}
	}
	if string(raw["locked"]) != "false" || string(raw["device_locked_until"]) != itoa(e.clock.Now().Add(15*time.Minute).Unix()) {
		t.Fatalf("只锁了已识别设备：%s %s", raw["locked"], raw["device_locked_until"])
	}
	e.c.post("/api/admin/users/"+itoa(u.ID)+"/unlock", nil).wantStatus(http.StatusOK)
	if v := e.userView(u.ID); v.DeviceLockedUntil != nil {
		t.Fatalf("解锁之后：%+v", v.DeviceLockedUntil)
	}
}

func (e *adminEnv) usersRaw() []map[string]json.RawMessage {
	e.t.Helper()
	var out []map[string]json.RawMessage
	e.c.get("/api/admin/users").wantStatus(http.StatusOK).decode(&out)
	return out
}

// 网易账号列表、拉取状态（/api/sync/states、组件里各平台的 sync）的行带最近一次错误的代号；没有时是空字符串。
func TestRowsCarryLastErrorCode(t *testing.T) {
	e := newComponentEnv(t)
	if _, err := e.conn.Exec(`UPDATE netease_accounts SET session_state = 'error', last_error = '网易出错', last_error_code = 'netease_error',
		last_error_at = 1 WHERE id = ?`, e.acct1); err != nil {
		t.Fatal(err)
	}
	if _, err := e.conn.Exec(`UPDATE sync_state SET last_error_code = 'netease_orders_incomplete' WHERE listing_id = ?`,
		e.listingID(e.gear, catalog.PlatformPE)); err != nil {
		t.Fatal(err)
	}
	var accounts []neteaseAccountView
	e.c.get("/api/netease/accounts").wantStatus(http.StatusOK).decode(&accounts)
	for _, a := range accounts {
		if want := map[bool]string{true: "netease_error", false: ""}[a.ID == e.acct1]; a.LastErrorCode != want {
			t.Fatalf("网易账号：%+v", a)
		}
	}
	var states []syncStateRow
	e.c.get("/api/sync/states").wantStatus(http.StatusOK).decode(&states)
	n := 0
	for _, s := range states {
		if s.ComponentID == e.gear && s.Platform == "pe" {
			n++
			if s.LastErrorCode != "netease_orders_incomplete" || s.LastError != "网易接口超时" {
				t.Fatalf("拉取状态：%+v", s)
			}
		} else if s.LastErrorCode != "" {
			t.Fatalf("没有错误的行：%+v", s)
		}
	}
	if c := e.component(e.gear); n != 1 || c.Platforms[0].Sync == nil || c.Platforms[0].Sync.LastErrorCode != "netease_orders_incomplete" {
		t.Fatalf("组件里的拉取状态：%+v", c.Platforms)
	}
}

// 裁决和它的审计在同一个事务里：审计写不成时（这里用触发器让写审计失败）回答 500，流水、争议都没变；审计恢复以后同一个请求成功。
// （修之前裁决先提交、再写审计，审计失败时流水已经改了却没有审计。）
func TestDisputeResolutionRollsBackWhenAuditFails(t *testing.T) {
	e := newSettleEnv(t)
	id := e.dispute("账号 1/齿轮工坊", "pe", "2026-11-01", "batch-1", 1, 100)
	listing := e.listingID(e.component["账号 1/齿轮工坊"], "pe")
	snapshot := func() string {
		var net, fetched int64
		var resolution any
		if err := e.conn.QueryRow(`SELECT net_diamonds, fetched_at FROM flow_daily WHERE listing_id = ? AND day = '2026-11-01'`, listing).
			Scan(&net, &fetched); err != nil {
			t.Fatal(err)
		}
		if err := e.conn.QueryRow(`SELECT resolution FROM flow_disputes WHERE id = ?`, id).Scan(&resolution); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(net, fetched, resolution, e.auditCount(actionDisputesResolved))
	}
	before := snapshot()
	if _, err := e.conn.Exec(`CREATE TRIGGER fail_dispute_audit BEFORE INSERT ON audit_log WHEN NEW.action = 'flow.disputes_resolved'
		BEGIN SELECT RAISE(ABORT, 'audit unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"decision": "accept", "batch": "batch-1", "seen": seenOf(t, e.conn, "batch = 'batch-1'")}
	e.c.post("/api/flow/disputes/resolve", body).wantError(http.StatusInternalServerError, "internal")
	if got := snapshot(); got != before {
		t.Fatalf("审计写不成时裁决要回滚：%s → %s", before, got)
	}
	if _, err := e.conn.Exec(`DROP TRIGGER fail_dispute_audit`); err != nil {
		t.Fatal(err)
	}
	e.c.post("/api/flow/disputes/resolve", body).wantStatus(http.StatusOK)
	if got := snapshot(); got == before || e.auditCount(actionDisputesResolved) != 1 {
		t.Fatalf("恢复以后：%s", got)
	}
}

// 争议日只算争议、不算缺失：同一个账号行 11-10 真没拉到、11-01 有争议——详情的账号行、页头、组件明细里缺失 1 天、争议 1 天，
// 缺口清单只有 11-10、争议清单只有 11-01；拉取状态（/api/sync/states、组件里的 sync）同样分开数；默认计算被拦，说明里各写
// 各的；确认照算的结果里缺失 1 天、争议 1 天。裁决之后争议清零、缺失不变，计算照样被拦。
func TestDisputedDaysAreNotMissingInPeriodDetail(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	e.setBank(e.c, p.ID, "账号 1", "pe", 663_432)
	gear := e.listingID(e.component["账号 1/齿轮工坊"], "pe")
	e.dispute("账号 1/齿轮工坊", "pe", "2026-11-01", "batch-1", 1, 100)
	if _, err := e.conn.Exec(`DELETE FROM flow_daily WHERE listing_id = ? AND day = '2026-11-10'`, gear); err != nil {
		t.Fatal(err)
	}
	check := func(disputed int) {
		t.Helper()
		d := e.detail(e.c, p.ID)
		cov := e.accountRow(d, "账号 1", "pe").Coverage
		if cov.Incomplete != 1 || cov.MissingDays != 1 || cov.FirstMissing != "2026-11-10" || len(cov.Gaps) != 1 ||
			strings.Join(cov.Gaps[0].Ranges, ",") != "2026-11-10" || cov.DisputedDays != disputed || len(cov.Disputes) != disputed {
			t.Fatalf("账号行：%+v", cov)
		}
		if disputed == 1 && cov.Disputes[0].Day != "2026-11-01" {
			t.Fatalf("争议清单：%+v", cov.Disputes)
		}
		if d.Sync.MissingDays != 1 || d.Sync.Incomplete != 1 || d.Sync.DisputedDays != disputed || d.Sync.SyncedTo != "2026-11-09" {
			t.Fatalf("页头：%+v", d.Sync)
		}
		if r := e.record(d, "账号 1/齿轮工坊", "pe"); r.MissingDays != 1 || r.CoveredThrough != "2026-11-09" {
			t.Fatalf("组件明细：%+v", r)
		}
	}
	check(1)
	// 拉取状态看最近 62 天（2026-11-15 ~ 2027-01-15）：11-22 有一条争议（结算期之外），它只算争议，不打断"连续拉全到"；
	// 11-23 以后没有流水，照算缺失。
	e.dispute("账号 1/齿轮工坊", "pe", "2026-11-22", "batch-2", 0, 0)
	var states []syncStateRow
	e.c.get("/api/sync/states").wantStatus(http.StatusOK).decode(&states)
	found := false
	for _, s := range states {
		if s.ComponentID == e.component["账号 1/齿轮工坊"] && s.Platform == "pe" {
			found = true
			if s.RecentMissingDays != 53 || s.RecentDisputedDays != 1 || s.CoveredThrough != "2026-11-22" {
				t.Fatalf("拉取状态：%+v", s)
			}
		}
	}
	var cv componentView
	e.c.get("/api/components/" + itoa(e.component["账号 1/齿轮工坊"])).wantStatus(http.StatusOK).decode(&cv)
	if !found || cv.Platforms[0].Sync == nil || cv.Platforms[0].Sync.RecentDisputedDays != 1 || cv.Platforms[0].Sync.RecentMissingDays != 53 {
		t.Fatalf("组件里的拉取状态：%+v", cv.Platforms)
	}
	got := e.c.post(e.periodPath(p.ID, "/calculate"), nil).wantError(http.StatusConflict, "flow_incomplete")
	if got.Detail != "流水没拉全，有没裁决的流水争议：账号 1 手机版：1 个组件缺 1 天（齿轮工坊 2026-11-10），1 天流水有争议（齿轮工坊 2026-11-01 库里 10 单、上游 1 单）。" {
		t.Fatalf("%s", got.Detail)
	}
	var calc calcResultView
	e.c.post(e.periodPath(p.ID, "/calculate"), confirmed(t, e.c, e.periodPath(p.ID))).wantStatus(http.StatusOK).decode(&calc)
	if len(calc.Incomplete) != 1 || calc.Incomplete[0].Components != 1 || calc.Incomplete[0].MissingDays != 1 ||
		calc.Incomplete[0].DisputedDays != 1 || calc.Incomplete[0].FirstMissing != "2026-11-10" {
		t.Fatalf("确认照算：%+v", calc.Incomplete)
	}

	// 11-10 还缺着（争议日之后的日子没全拉过）：保留先挡下；采用上游的照常。
	got = e.c.post("/api/flow/disputes/resolve", map[string]any{"decision": "keep", "batch": "batch-1",
		"seen": seenOf(t, e.conn, "batch = 'batch-1'")}).wantError(http.StatusConflict, "keep_needs_pull")
	if !strings.Contains(got.Detail, "齿轮工坊 手机版 2026-11-01（2026-11-10 至 ") {
		t.Fatalf("%s", got.Detail)
	}
	e.c.post("/api/flow/disputes/resolve", map[string]any{"decision": "accept", "batch": "batch-1",
		"seen": seenOf(t, e.conn, "batch = 'batch-1'")}).wantStatus(http.StatusOK)
	check(0)
	got = e.c.post(e.periodPath(p.ID, "/calculate"), nil).wantError(http.StatusConflict, "flow_incomplete")
	if got.Detail != "流水没拉全：账号 1 手机版：1 个组件缺 1 天（齿轮工坊 2026-11-10）。" {
		t.Fatalf("%s", got.Detail)
	}
}
