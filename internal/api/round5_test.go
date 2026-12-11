package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/notify"
	"arris/internal/qqcmd"
)

// 账本与流水第五轮的后一半落在接口层的样子：裁决带版本（dispute_changed）、确认照算带待确认内容（confirm_stale）、关联日、
// 结算期详情和成员详情读自同一个时刻、换凭据的显式确认、取数暂停的账号、补拉已消失的平台、QQ 绑定码的剩余秒数、通知渠道
// 输入的长度。评审的复现测试（独立评审第四轮）改成断言正确的行为。

// 评审 PeriodMixedSnapshot：读详情的中途有人给齿轮工坊电脑版开了跳过拉取。修之前同一个回答里账号行缺 1 天、页头缺 0 天；
// 现在整份详情读自同一个时刻，两处一样。
func TestPeriodDetailReadsOneMoment(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	lid := e.listingID(e.component["账号 1/齿轮工坊"], "pc")
	if _, err := e.conn.Exec(`DELETE FROM flow_daily WHERE listing_id = ? AND day = '2026-11-05'`, lid); err != nil {
		t.Fatal(err)
	}
	old := e.led.Now
	called := false
	e.led.Now = func() time.Time {
		if !called {
			called = true
			if err := db.Tx(e.ctx, e.conn, func(tx *sql.Tx) error {
				_, err := tx.Exec(`UPDATE listings SET skip_sync = 1 WHERE id = ?`, lid)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		return old()
	}
	d := e.detail(e.c, p.ID)
	e.led.Now = old
	acc := e.accountRow(d, "账号 1", "pc")
	if !called || acc.Coverage.MissingDays != d.Sync.MissingDays || acc.Coverage.Incomplete != d.Sync.Incomplete {
		t.Fatalf("账号行 %+v，页头 %+v", acc.Coverage, d.Sync)
	}
}

// 评审 MemberMixedSnapshot：读成员详情的中途有人停用了这位成员。修之前 member.is_active 是 true、balance.is_active 是
// false；现在整份详情读自同一个时刻，两处一样。
func TestMemberDetailReadsOneMoment(t *testing.T) {
	e := newSettleEnv(t)
	old := e.led.Now
	called := false
	e.led.Now = func() time.Time {
		if !called {
			called = true
			if _, err := e.conn.Exec(`UPDATE members SET is_active = 0 WHERE id = ?`, memberFrank); err != nil {
				t.Fatal(err)
			}
		}
		return old()
	}
	d, _ := detailOf(t, e.c, memberFrank)
	e.led.Now = old
	if !called || d.Balance == nil || d.Member.IsActive != d.Balance.IsActive {
		t.Fatalf("member=%+v balance=%+v", d.Member, d.Balance)
	}
}

// 评审 Finance403TableChanges：七类账务写入口没完成身份确认时各回答 403 reauth_required；用触发器盯着全部应用表，只有
// sessions（会话的最近活动时间）有写入，别的表、审计、打款的请求编号都没动。
func TestReauthRequiredOnlyTouchesTheSession(t *testing.T) {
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
	rows.Close()
	if _, err = e.conn.Exec(`CREATE TABLE changed (tbl TEXT)`); err != nil {
		t.Fatal(err)
	}
	for _, tbl := range tables {
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			if _, err = e.conn.Exec(fmt.Sprintf(`CREATE TRIGGER watch_%s_%s AFTER %s ON %s BEGIN INSERT INTO changed (tbl) VALUES ('%s'); END`,
				tbl, op, op, tbl, tbl)); err != nil {
				t.Fatal(err)
			}
		}
	}
	shares := "/api/components/" + itoa(e.component["账号 1/齿轮工坊"]) + "/shares"
	for _, req := range []struct {
		verb, uri string
		b         any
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
		c.do(req.verb, req.uri, req.b).wantError(http.StatusForbidden, "reauth_required")
	}
	var count, other int
	if err := e.conn.QueryRow(`SELECT COUNT(*), COALESCE(SUM(tbl != 'sessions'), 0) FROM changed`).Scan(&count, &other); err != nil ||
		count != 7 || other != 0 {
		t.Fatalf("写入：%d 次，sessions 以外 %d 次（%v）", count, other, err)
	}
}

// H4：裁决核对看到的版本。列出时每条带版本和候选值的取数时刻；预览以后候选值变了（版本 2）、或者同一批多了一条，按原来
// 看到的裁决：409 dispute_changed，current 是此刻的各条，流水、争议、审计都没动；按此刻的重发才裁决。
func TestResolvingChecksTheVersionsSeen(t *testing.T) {
	e := newSettleEnv(t)
	gear := e.listingID(e.component["账号 1/齿轮工坊"], "pe")
	at := e.clock.Now().Unix()
	id := e.dispute("账号 1/齿轮工坊", "pe", "2026-11-01", "b1", 1, 100)
	var list []disputeView
	e.c.get("/api/flow/disputes").wantStatus(http.StatusOK).decode(&list)
	if len(list) != 1 || list[0].Version != 1 || list[0].UpstreamFetchedAt != at || list[0].LinkedDays == nil {
		t.Fatalf("列出：%+v", list)
	}
	seen := []map[string]any{{"id": id, "version": 1}}
	// 预览以后上游给了另一个值。
	e.clock.Advance(time.Minute)
	if _, err := e.conn.Exec(`UPDATE flow_disputes SET version = 2, new_order_count = 2, new_gross_diamonds = 200, new_net_diamonds = 200, new_fetched_at = ?`,
		e.clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		return fmt.Sprint(e.count(`SELECT net_diamonds FROM flow_daily WHERE listing_id = ? AND day = '2026-11-01'`, gear),
			e.count(`SELECT COUNT(*) FROM flow_disputes WHERE resolution IS NULL`), e.auditCount(actionDisputesResolved))
	}
	before := snapshot()
	r := e.c.post("/api/flow/disputes/resolve", map[string]any{"decision": "accept", "batch": "b1", "seen": seen})
	r.wantError(http.StatusConflict, "dispute_changed")
	var changed struct {
		Current []disputeView `json:"current"`
	}
	r.decode(&changed)
	if len(changed.Current) != 1 || changed.Current[0].Version != 2 || changed.Current[0].Upstream.OrderCount != 2 ||
		changed.Current[0].UpstreamFetchedAt != e.clock.Now().Unix() || snapshot() != before {
		t.Fatalf("此刻的：%+v；%s → %s", changed.Current, before, snapshot())
	}
	// 同一批多了一条，只带了原来那一条。
	id2 := e.dispute("账号 1/没登记的作品", "pe", "2026-11-01", "b1", 0, 0)
	before = snapshot()
	seen = []map[string]any{{"id": id, "version": 2}}
	r = e.c.post("/api/flow/disputes/resolve", map[string]any{"decision": "accept", "batch": "b1", "seen": seen})
	r.wantError(http.StatusConflict, "dispute_changed")
	r.decode(&changed)
	if len(changed.Current) != 2 || snapshot() != before {
		t.Fatalf("多了一条：%+v", changed.Current)
	}
	var res resolveDisputesView
	e.c.post("/api/flow/disputes/resolve", map[string]any{"decision": "accept", "batch": "b1",
		"seen": []map[string]any{{"id": id, "version": 2}, {"id": id2, "version": 1}}}).wantStatus(http.StatusOK).decode(&res)
	if len(res.Resolved) != 2 || res.Resolved[0].After.NetDiamonds != 200 {
		t.Fatalf("%+v", res)
	}
	rows := e.auditOf("frank", actionDisputesResolved)
	if len(rows) != 2 || !strings.Contains(rows[0].Detail+rows[1].Detail, fmt.Sprintf(`"dispute_id":%d,"kind":"shrunk","version":2`, id)) {
		t.Fatalf("审计带核对的版本：%+v", rows)
	}
}

// H8：确认照算要带详情里的待确认内容。看到的是 1 条争议；提交之前又多了一条：409 confirm_stale，confirm 是此刻的（2 条），
// 什么都没算、没记审计；没带 confirm 的确认也是 409；带此刻的重发才算，审计里两条争议都在、带版本。
func TestConfirmedCalculationMustMatchWhatWasSeen(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	e.setBank(e.c, p.ID, "账号 1", "pe", 663_432)
	first := e.dispute("账号 1/齿轮工坊", "pe", "2026-11-01", "b1", 1, 100)
	seen := confirmed(t, e.c, e.periodPath(p.ID))
	if v := seen["confirm"].(*confirmView); v.Empty || len(v.Disputes) != 1 || v.Disputes[0] != (confirmDisputeView{ID: first, Version: 1}) {
		t.Fatalf("看到的：%+v", v)
	}
	second := e.dispute("账号 1/没登记的作品", "pe", "2026-11-01", "b2", 0, 0)
	r := e.c.post(e.periodPath(p.ID, "/calculate"), seen)
	r.wantError(http.StatusConflict, "confirm_stale")
	var stale struct {
		Confirm confirmView `json:"confirm"`
	}
	r.decode(&stale)
	if len(stale.Confirm.Disputes) != 2 || stale.Confirm.Disputes[1].ID != second || e.auditCount("income.calculated") != 0 ||
		e.count(`SELECT COUNT(*) FROM period_shares`) != 0 {
		t.Fatalf("此刻的：%+v", stale.Confirm)
	}
	e.c.post(e.periodPath(p.ID, "/calculate"), map[string]any{"confirm_incomplete": true}).wantError(http.StatusConflict, "confirm_stale")
	e.c.post(e.periodPath(p.ID, "/calculate"), map[string]any{"confirm_incomplete": true, "confirm": stale.Confirm}).wantStatus(http.StatusOK)
	if a := e.lastAuditDetail("income.calculated"); !strings.Contains(a, fmt.Sprintf(`"dispute_id":%d`, first)) ||
		!strings.Contains(a, fmt.Sprintf(`"dispute_id":%d`, second)) || !strings.Contains(a, `"version":1`) {
		t.Fatalf("审计：%s", a)
	}
}

// H7：一笔订单从 11-21（2026-11 期最后一天）挪到 11-22（2026-12 期第一天）。11-21 成了争议，11-22 是那批争议的关联日：
// 12 月期的详情、待确认内容、页头都看得到这个关联日和对应的争议在哪一期哪天，默认计算被拦；11 月期的争议带着它的关联日；
// 争议列表也带着。裁决之后 12 月期照常计算。
func TestLinkedDaysAreShownAndBlock(t *testing.T) {
	e := newSettleEnv(t)
	nov := e.createPeriod(e.c, 2026, 11)
	dec := e.createPeriod(e.c, 2026, 12)
	e.coverFlows("2026-11-22", "2026-12-22")
	gear := e.listingID(e.component["账号 1/齿轮工坊"], "pe")
	if _, err := e.conn.Exec(`UPDATE flow_daily SET order_count = 1, gross_diamonds = 100, net_diamonds = 100 WHERE listing_id = ? AND day = '2026-11-21'`,
		gear); err != nil {
		t.Fatal(err)
	}
	mv := e.dispute("账号 1/齿轮工坊", "pe", "2026-11-21", "mv", 0, 0)
	if _, err := e.conn.Exec(`INSERT INTO flow_dispute_links (batch, listing_id, day, old_order_count, old_net_diamonds, new_order_count,
		new_net_diamonds, created_at) VALUES ('mv', ?, '2026-11-22', 0, 0, 1, 999999, ?)`, gear, e.clock.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	e.setBank(e.c, dec.ID, "账号 1", "pe", 1_000)

	d := e.detail(e.c, dec.ID)
	cov := e.accountRow(d, "账号 1", "pe").Coverage
	if cov.LinkedDays != 1 || len(cov.Links) != 1 || cov.Links[0].Day != "2026-11-22" || cov.Links[0].Period != "2026-12" ||
		cov.Links[0].Batch != "mv" || cov.Links[0].NewOrders != 1 || cov.Links[0].Name != "齿轮工坊" ||
		len(cov.Links[0].Disputes) != 1 || cov.Links[0].Disputes[0] != (disputeDayView{ID: mv, Version: 1, Day: "2026-11-21", Period: "2026-11"}) ||
		cov.DisputedDays != 0 || d.Sync.LinkedDays != 1 || d.Confirm == nil || len(d.Confirm.Links) != 1 ||
		!reflect.DeepEqual(d.Confirm.Links[0], confirmLinkView{Batch: "mv", ComponentID: e.component["账号 1/齿轮工坊"], Platform: "pe",
			Day: "2026-11-22", NewOrders: 1, NewNetDiamonds: 999999, Disputes: []confirmDisputeView{{ID: mv, Version: 1}}}) {
		t.Fatalf("12 月期：%+v %+v %+v", cov, d.Sync, d.Confirm)
	}
	got := e.c.post(e.periodPath(dec.ID, "/calculate"), nil).wantError(http.StatusConflict, "flow_incomplete")
	if got.Detail != "有没裁决的流水争议的关联日：账号 1 手机版：1 天是没裁决的流水争议的关联日（齿轮工坊 2026-11-22 多 1 单，"+
		"对应的争议在 2026-11 期 2026-11-21）。" {
		t.Fatalf("%s", got.Detail)
	}
	nd := e.accountRow(e.detail(e.c, nov.ID), "账号 1", "pe").Coverage
	if len(nd.Disputes) != 1 || len(nd.Disputes[0].LinkedDays) != 1 || nd.Disputes[0].LinkedDays[0].Day != "2026-11-22" ||
		nd.Disputes[0].LinkedDays[0].Period != "2026-12" || nd.Disputes[0].Version != 1 {
		t.Fatalf("11 月期的争议：%+v", nd.Disputes)
	}
	var list []disputeView
	e.c.get("/api/flow/disputes").wantStatus(http.StatusOK).decode(&list)
	if len(list) != 1 || len(list[0].LinkedDays) != 1 || list[0].LinkedDays[0].Period != "2026-12" {
		t.Fatalf("争议列表：%+v", list)
	}
	e.c.post("/api/flow/disputes/resolve", map[string]any{"decision": "accept", "batch": "mv", "seen": seenOf(t, e.conn, "batch = 'mv'")}).
		wantStatus(http.StatusOK)
	if cov := e.accountRow(e.detail(e.c, dec.ID), "账号 1", "pe").Coverage; cov.LinkedDays != 0 {
		t.Fatalf("裁决之后：%+v", cov)
	}
	e.c.post(e.periodPath(dec.ID, "/calculate"), nil).wantStatus(http.StatusOK)
}

// 换凭据的显式确认：账号已有作品、网易身份还没记下、原来的会话核对不了时，登录和导入 Cookie 回答 409
// netease_identity_unverified，什么都没改、不记审计；带 same_account: true 重发才换，并记 settings.netease_same_account_confirmed
// （带接受的网易身份；起没起作用由账号管理器报，这里用 sameAccountAccounts 按它的规则报）。
func TestCredentialSwapNeedsExplicitConfirmation(t *testing.T) {
	e := newAdminEnv(t)
	e.srv.deps.Accounts = &sameAccountAccounts{fakeAccounts: e.accts, userID: "U-1", pending: map[string]bool{}}
	id := e.newNeteaseAccount("账号 1")
	e.accts.unverified = true
	e.c.post(neteasePath(id, "/login"), loginBody(true)).wantError(http.StatusConflict, "netease_identity_unverified")
	e.c.do(http.MethodPut, neteasePath(id, "/cookie"), map[string]any{"cookie": neteaseCookie}).wantError(http.StatusConflict, "netease_identity_unverified")
	if n := e.auditCount(actionNeteaseSameAccount) + e.auditCount(actionNeteaseSaved) + e.auditCount(actionNeteaseCookie); n != 0 {
		t.Fatalf("没换就不记：%d", n)
	}
	body := loginBody(true)
	body["same_account"] = true
	v := decodeLogin(t, e.c.post(neteasePath(id, "/login"), body))
	if v.Result != "logged_in" {
		t.Fatalf("%+v", v)
	}
	e.c.do(http.MethodPut, neteasePath(id, "/cookie"), map[string]any{"cookie": neteaseCookie, "same_account": true}).wantStatus(http.StatusOK)
	calls := e.accts.takeCalls()
	if len(calls) != 4 || calls[0].same || calls[1].same || !calls[2].same || !calls[3].same {
		t.Fatalf("确认原样交给账号管理器：%+v", calls)
	}
	rows := e.auditOf("frank", actionNeteaseSameAccount)
	if len(rows) != 2 || !strings.Contains(rows[0].Detail, `"via":"login"`) || !strings.Contains(rows[1].Detail, `"via":"cookie"`) ||
		!strings.Contains(rows[0].Detail, fmt.Sprintf(`"account_id":%d`, id)) || !strings.Contains(rows[1].Detail, `"user_id":"U-1"`) {
		t.Fatalf("审计：%+v", rows)
	}
}

// 发现过另一个网易身份、还没核对成功的账号：账号列表标出 identity_blocked；刷新作品列表、拉一个组件、拉这个账号、补拉都
// 回答 409 netease_identity_mismatch，调度器一次都没被调用。
func TestIdentityBlockedAccountsDoNotFetch(t *testing.T) {
	e := newAdminEnv(t)
	acct := e.addAccount("账号 1", 0)
	comp := e.addComponent(acct, itemGear, "齿轮工坊", catalog.PlatformPE)
	if _, err := e.conn.Exec(`UPDATE netease_accounts SET identity_mismatch_at = 1 WHERE id = ?`, acct); err != nil {
		t.Fatal(err)
	}
	var list []neteaseAccountView
	e.c.get("/api/netease/accounts").wantStatus(http.StatusOK).decode(&list)
	if len(list) != 1 || !list[0].IdentityBlocked {
		t.Fatalf("%+v", list)
	}
	e.c.post("/api/sync/accounts/"+itoa(acct)+"/listings", nil).wantError(http.StatusConflict, "netease_identity_mismatch")
	e.c.post("/api/components/"+itoa(comp)+"/sync", nil).wantError(http.StatusConflict, "netease_identity_mismatch")
	e.c.post("/api/sync/run", map[string]any{"account_id": acct}).wantError(http.StatusConflict, "netease_identity_mismatch")
	e.c.post("/api/components/"+itoa(comp)+"/sync-vanished", map[string]any{"from": "2027-01-01", "to": "2027-01-10"}).
		wantError(http.StatusConflict, "netease_identity_mismatch")
	if calls := e.syncer.takeCalls(); len(calls) != 0 || len(e.syncer.refreshes) != 0 {
		t.Fatalf("不该发起：%+v %v", calls, e.syncer.refreshes)
	}
}

// 补拉已消失的平台：交给调度器的 SyncVanished（选中这个组件、给了平台时只那一个平台、日期原样），拉完再回答，记审计
// sync.vanished_synced；日期颠倒、超过 120 天是 400，组件没有这个平台是 404。
func TestSyncVanishedHandsTheRangeToTheScheduler(t *testing.T) {
	e := newAdminEnv(t)
	acct := e.addAccount("账号 1", 0)
	comp := e.addComponent(acct, itemGear, "齿轮工坊", catalog.PlatformPE)
	listing := e.listingID(comp, "pe")
	if _, err := e.conn.Exec(`UPDATE listings SET missing_since = ? WHERE id = ?`, e.clock.Now().Add(-48*time.Hour).Unix(), listing); err != nil {
		t.Fatal(err)
	}
	e.syncer.set(func(f *fakeSyncer) { f.summary.Total, f.summary.Succeeded, f.summary.RunIDs = 1, 1, []int64{7} })
	path := "/api/components/" + itoa(comp) + "/sync-vanished"
	var v componentSyncView
	e.c.post(path, map[string]any{"platform": "pe", "from": "2027-01-01", "to": "2027-01-13"}).wantStatus(http.StatusOK).decode(&v)
	calls := e.syncer.takeCalls()
	if !v.Done || v.Total != 1 || len(calls) != 1 || !calls[0].vanished || calls[0].filter.ComponentID != comp ||
		len(calls[0].filter.ListingIDs) != 1 || calls[0].filter.ListingIDs[0] != listing || calls[0].from != "2027-01-01" ||
		calls[0].to != "2027-01-13" || calls[0].by == nil || *calls[0].by != e.admin.ID {
		t.Fatalf("%+v %+v", v, calls)
	}
	if rows := e.auditOf("frank", actionSyncVanished); len(rows) != 1 || rows[0].Target != itoa(comp) ||
		!strings.Contains(rows[0].Detail, `"platform":"pe"`) || !strings.Contains(rows[0].Detail, `"from":"2027-01-01"`) {
		t.Fatalf("审计：%+v", rows)
	}
	e.c.post(path, map[string]any{"from": "2027-01-10", "to": "2027-01-01"}).wantError(http.StatusBadRequest, "invalid_input")
	e.c.post(path, map[string]any{"from": "2026-01-01", "to": "2027-01-01"}).wantError(http.StatusBadRequest, "invalid_input")
	e.c.post(path, map[string]any{"platform": "pc", "from": "2027-01-01", "to": "2027-01-02"}).wantError(http.StatusNotFound, "not_found")
	if calls := e.syncer.takeCalls(); len(calls) != 0 {
		t.Fatalf("%+v", calls)
	}
}

// QQ 绑定码的回答带 expires_in（还剩多少秒，按服务器时钟），倒计时不依赖两边时钟一致。
func TestQQBindCodeHasSecondsLeft(t *testing.T) {
	h := newHarness(t)
	c := h.loggedIn(h.makeUser("carol", userOpts{roles: []string{"member"}}))
	var code qqBindCodeView
	r := c.post("/api/auth/qq-bindings/code", nil).wantStatus(http.StatusOK)
	wantKeys(t, "绑定码", r.body, "code", "expires_at", "expires_in")
	r.decode(&code)
	if code.ExpiresIn != int64(qqcmd.CodeTTL/time.Second) || code.ExpiresAt != h.clock.Now().Unix()+code.ExpiresIn {
		t.Fatalf("%+v", code)
	}
}

// 通知渠道输入的长度声明和服务实际的规则一致：取 internal/notify 检查用的常量（notify.MaxWebhookLen、notify.MaxSecretLen）。
func TestNotifyChannelInputLengthsMatchTheService(t *testing.T) {
	h := newHarness(t, withConfig(func(c *configT) { c.EnableDocs = true }))
	var doc struct {
		Comps struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					MaxLength *int `json:"maxLength"`
				} `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	c := h.loggedIn(h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true}))
	raw := c.get("/api/openapi.json").wantStatus(http.StatusOK).body
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	found := 0
	for name, s := range doc.Comps.Schemas {
		if !strings.Contains(name, "NotifyChannel") {
			continue
		}
		for field, want := range map[string]int{"webhook_url": notify.MaxWebhookLen, "secret": notify.MaxSecretLen} {
			if p, ok := s.Properties[field]; ok {
				found++
				if p.MaxLength == nil || *p.MaxLength != want {
					t.Fatalf("%s.%s 的 maxLength：%v，want %d", name, field, p.MaxLength, want)
				}
			}
		}
	}
	if found != 4 {
		t.Fatalf("新建、修改两个输入各两项：%d", found)
	}
}
