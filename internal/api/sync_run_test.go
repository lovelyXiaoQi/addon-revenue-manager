package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/catalog"
	"arris/internal/flow"
)

// 测试时钟的"今天"是 2027-01-15，默认回补 35 天：最近一段是 2026-12-12 到 2027-01-15。
const (
	recentFrom = "2026-12-12"
	recentTo   = testToday
)

// waitJob 等某个范围的后台拉取结束（审计已经写完、范围已经空出来）。
func (h *harness) waitJob(key string) {
	h.t.Helper()
	j := h.srv.jobs.lookup(key)
	if j == nil {
		return
	}
	select {
	case <-j.done:
	case <-time.After(10 * time.Second):
		h.t.Fatalf("后台拉取 %s 10 秒内没有结束", key)
	}
}

// wantStarted 等假调度器开始被调用。
func wantStarted(t *testing.T, started <-chan string, what string) {
	t.Helper()
	select {
	case got := <-started:
		if got != what {
			t.Fatalf("开始的是 %s，want %s", got, what)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("10 秒内没有开始 %s", what)
	}
}

// filterText 把调度器的筛选条件写成一段文字，方便比较（Filter 里有切片，不能直接比较）。
func filterText(f flow.Filter) string { return fmt.Sprintf("%+v", f) }

// jobKeys 是后台拉取任务（syncJobView）的字段。
var jobKeys = []string{"id", "status", "scope", "account_id", "period_id", "period_label", "component_id", "component_name",
	"component_item_id", "from", "to", "started_at", "finished_at", "requested_by", "requested_by_name", "result"}

func wantBy(t *testing.T, by *int64, user *testUser) {
	t.Helper()
	if by == nil || *by != user.ID {
		t.Fatalf("发起人应传给调度器：%v, want %d", by, user.ID)
	}
}

// 立即拉取一个组件：只拉这个组件、最近一段，拉完再回答；发起人传给调度器；审计记结果摘要。
func TestSyncComponentNow(t *testing.T) {
	e := newComponentEnv(t)
	e.syncer.set(func(f *fakeSyncer) {
		f.summary = flow.Summary{RunIDs: []int64{9}, Total: 2, Succeeded: 1, Failed: 1, Errors: []string{"网易开发者平台请求失败（HTTP 502）"}}
	})
	r := e.c.post(e.path(e.gear, "/sync"), nil).wantStatus(http.StatusOK)
	wantKeys(t, "立即拉取的结果", r.body, "done", "total", "succeeded", "failed", "errors")
	var v componentSyncView
	r.decode(&v)
	if !v.Done || v.Total != 2 || v.Succeeded != 1 || v.Failed != 1 || len(v.Errors) != 1 || v.Errors[0] != "网易开发者平台请求失败（HTTP 502）" {
		t.Fatalf("结果：%s", r.body)
	}
	calls := e.syncer.takeCalls()
	if len(calls) != 1 || filterText(calls[0].filter) != filterText(flow.Filter{ComponentID: e.gear}) || calls[0].from != recentFrom ||
		calls[0].to != recentTo {
		t.Fatalf("只拉这个组件、最近一段：%+v", calls)
	}
	wantBy(t, calls[0].by, e.admin)
	e.wantAudit(e.admin, "sync.component_synced", itoa(e.gear), fmt.Sprintf(`{"account_id":%d,"component_id":%d,`+
		`"errors":["网易开发者平台请求失败（HTTP 502）"],"failed":1,"from":"%s","succeeded":1,"to":"%s","total":2}`, e.acct1, e.gear, recentFrom, recentTo))

	// 都成功：errors 是空数组。
	e.syncer.set(func(f *fakeSyncer) { f.summary = flow.Summary{RunIDs: []int64{10}, Total: 1, Succeeded: 1} })
	r = e.c.post(e.path(e.kitchen, "/sync"), nil).wantStatus(http.StatusOK)
	if !strings.Contains(string(r.body), `"errors":[]`) {
		t.Fatalf("没有错误时是空数组：%s", r.body)
	}

	// 账号不可用（调度器明说的）：409 netease_unavailable，前端能直接显示原因；审计里带上被跳过的账号。
	const reason = "网易账号还没有登录，请先登录或导入 Cookie"
	e.syncer.set(func(f *fakeSyncer) {
		f.summary = flow.Summary{RunIDs: []int64{11}, Total: 2, Errors: []string{reason},
			Unavailable: []flow.UnavailableAccount{{AccountID: e.acct1, Reason: reason, Skipped: 2}}}
	})
	if got := e.c.post(e.path(e.gear, "/sync"), nil).wantError(http.StatusConflict, "netease_unavailable"); got.Detail != reason {
		t.Fatalf("原因：%s", got.Detail)
	}
	rows := e.auditOf("frank", "sync.component_synced")
	if len(rows) != 3 || !strings.Contains(rows[2].Detail, fmt.Sprintf(`"unavailable":[{"account_id":%d,"label":"账号 1","reason":"%s","skipped":2}]`,
		e.acct1, reason)) {
		t.Fatalf("没拉成也记审计，带上被跳过的账号：%+v", rows)
	}
	// 不再靠推断：拉了的比要拉的少、有错误、有拉取记录，可调度器没说账号不可用，就照实回答结果。
	e.syncer.set(func(f *fakeSyncer) {
		f.summary = flow.Summary{RunIDs: []int64{12}, Total: 2, Succeeded: 1, Errors: []string{"别的原因"}}
	})
	var partial componentSyncView
	e.c.post(e.path(e.gear, "/sync"), nil).wantStatus(http.StatusOK).decode(&partial)
	if !partial.Done || partial.Total != 2 || partial.Succeeded != 1 || fmt.Sprint(partial.Errors) != "[别的原因]" {
		t.Fatalf("%+v", partial)
	}

	// 停用的账号调度器根本不拉：先说清楚，不去调调度器。
	e.setAccount(e.acct2, "is_active = 0")
	e.syncer.takeCalls()
	if got := e.c.post(e.path(e.kitchen, "/sync"), nil).wantError(http.StatusConflict, "netease_unavailable"); got.Detail != "网易账号已停用" {
		t.Fatalf("原因：%s", got.Detail)
	}
	if calls := e.syncer.takeCalls(); len(calls) != 0 {
		t.Fatalf("停用的账号不调调度器：%+v", calls)
	}

	// 调度器的业务错误原样返回；组件不存在 404。
	e.syncer.set(func(f *fakeSyncer) {
		f.err = apperr.New(http.StatusBadGateway, "netease_error", "连接网易开发者平台失败：请求超时")
	})
	e.c.post(e.path(e.gear, "/sync"), nil).wantError(http.StatusBadGateway, "netease_error")
	e.c.post(e.path(999, "/sync"), nil).wantError(http.StatusNotFound, "not_found")
	// 拉取记录都没写成（数据库出错）：500，不把数据库的错误文字交给前端。
	e.syncer.set(func(f *fakeSyncer) {
		f.err, f.summary = nil, flow.Summary{Total: 2, Errors: []string{"database is locked"}}
	})
	r = e.c.post(e.path(e.gear, "/sync"), nil)
	r.wantError(http.StatusInternalServerError, "internal")
	if strings.Contains(string(r.body), "database") {
		t.Fatalf("%s", r.body)
	}
}

// 这个账号手上有别的拉取在跑、等不及时：先回答 202（done 为 false），拉取在后台接着跑完、照样记审计。
// 同一个组件正在拉时再点：409 sync_running。
func TestSyncComponentNowWhenTheAccountIsBusy(t *testing.T) {
	h := newHarness(t, withDeps(func(d *Deps) { d.SyncWait = 50 * time.Millisecond }))
	admin := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
	c := h.loggedIn(admin)
	acct := h.addAccount("账号 1", 0)
	gear := h.addComponent(acct, itemGear, "齿轮工坊", catalog.PlatformPE)
	hold, started := make(chan struct{}), make(chan string, 4)
	h.syncer.set(func(f *fakeSyncer) {
		f.hold, f.started = hold, started
		f.summary = flow.Summary{RunIDs: []int64{1}, Total: 1, Succeeded: 1}
	})
	path := "/api/components/" + itoa(gear) + "/sync"
	r := c.post(path, nil).wantStatus(http.StatusAccepted)
	wantKeys(t, "转到后台的任务", r.body, jobKeys...)
	var v syncJobView
	r.decode(&v)
	if len(v.ID) != 16 || v.Status != "running" || v.Scope != "component" || v.ComponentID == nil || *v.ComponentID != gear ||
		v.ComponentName == nil || *v.ComponentName != "齿轮工坊" || v.ComponentItemID == nil || *v.ComponentItemID != itemGear ||
		v.AccountID == nil || *v.AccountID != acct || v.FinishedAt != nil || v.Result != nil || v.RequestedBy != admin.ID {
		t.Fatalf("转到后台，回答任务本身：%s", r.body)
	}
	wantStarted(t, started, "sync")
	c.post(path, nil).wantError(http.StatusConflict, "sync_running")
	if n := h.auditCount("sync.component_synced"); n != 0 {
		t.Fatalf("还没拉完：%d", n)
	}
	close(hold)
	h.waitJob("component:" + itoa(gear))
	if rows := h.auditOf("frank", "sync.component_synced"); len(rows) != 1 || !strings.Contains(rows[0].Detail, `"succeeded":1`) ||
		rows[0].IP != "192.0.2.10" {
		t.Fatalf("后台拉完也记在发起人名下：%+v", rows)
	}
	// 结束以后按编号查得到结果；调度器拿到的 ctx 里带着这个编号。
	var finished syncJobView
	c.get("/api/sync/jobs/" + v.ID).wantStatus(http.StatusOK).decode(&finished)
	if finished.Status != "finished" || finished.Result == nil || finished.Result.Succeeded != 1 || finished.Result.Total != 1 ||
		mustJSON(finished.Result.RunIDs) != "[1]" {
		t.Fatalf("结束以后：%+v %+v", finished, finished.Result)
	}
	if calls := h.syncer.takeCalls(); len(calls) != 1 || calls[0].job != v.ID {
		t.Fatalf("任务编号传给调度器：%+v", calls)
	}
	// 结束以后可以再拉。
	c.post(path, nil).wantStatus(http.StatusOK)
}

// 立即拉取一批：发起后立刻回答 202，在后台跑；同一范围再发起 409；范围不同的照常；结束后可以再发起。
func TestSyncBatchRunsInTheBackground(t *testing.T) {
	e := newComponentEnv(t)
	hold, started := make(chan struct{}), make(chan string, 8)
	e.syncer.set(func(f *fakeSyncer) {
		f.hold, f.started = hold, started
		// 这一批里账号 1 不可用，没拉。
		f.summary = flow.Summary{RunIDs: []int64{1, 2}, Total: 3, Succeeded: 2, Failed: 1, Errors: []string{"网易接口超时"},
			Unavailable: []flow.UnavailableAccount{{AccountID: e.acct1, Reason: "网易账号已停用", Skipped: 1}}}
	})

	// 全部（不带请求体）：立刻回答，调度器还在"跑"。
	r := e.c.post("/api/sync/run", nil).wantStatus(http.StatusAccepted)
	wantKeys(t, "发起的拉取", r.body, jobKeys...)
	var all syncJobView
	r.decode(&all)
	if all.Scope != "all" || all.AccountID != nil || all.PeriodID != nil || all.ComponentID != nil || all.From != recentFrom ||
		all.To != recentTo || all.StartedAt != e.clock.Now().Unix() || all.RequestedBy != e.admin.ID || all.RequestedByName != "frank" ||
		len(all.ID) != 16 || all.Status != "running" || all.Result != nil || all.FinishedAt != nil || all.PeriodLabel != nil ||
		all.ComponentName != nil || all.ComponentItemID != nil {
		t.Fatalf("全部：%s", r.body)
	}
	wantStarted(t, started, "sync")
	got := e.c.post("/api/sync/run", map[string]any{}).wantError(http.StatusConflict, "sync_running")
	if !strings.Contains(got.Detail, "开始") {
		t.Fatalf("文案：%s", got.Detail)
	}
	e.c.post("/api/sync/run", map[string]any{"account_id": nil}).wantError(http.StatusConflict, "sync_running")

	// 某个账号：范围不同，照常发起。
	var one syncJobView
	e.c.post("/api/sync/run", map[string]any{"account_id": e.acct2}).wantStatus(http.StatusAccepted).decode(&one)
	if one.Scope != "account" || one.AccountID == nil || *one.AccountID != e.acct2 || one.From != recentFrom {
		t.Fatalf("某个账号：%+v", one)
	}
	wantStarted(t, started, "sync")
	e.c.post("/api/sync/run", map[string]any{"account_id": e.acct2}).wantError(http.StatusConflict, "sync_running")
	if n := e.auditCount("sync.all_synced") + e.auditCount("sync.account_synced"); n != 0 {
		t.Fatalf("还没拉完就记了审计：%d", n)
	}

	close(hold)
	e.waitJob("all")
	e.waitJob("account:" + itoa(e.acct2))
	calls := e.syncer.takeCalls()
	if len(calls) != 2 {
		t.Fatalf("调度器被调了 %d 次", len(calls))
	}
	var scopes []string
	for _, c := range calls {
		scopes = append(scopes, filterText(c.filter))
		wantBy(t, c.by, e.admin)
		if c.from != recentFrom || c.to != recentTo {
			t.Fatalf("日期：%+v", c)
		}
	}
	slices.Sort(scopes)
	if want := []string{filterText(flow.Filter{}), filterText(flow.Filter{AccountID: e.acct2})}; !slices.Equal(scopes, want) {
		t.Fatalf("范围：%v, want %v", scopes, want)
	}
	// 审计详情带上被跳过的账号：事后看得出这一批其实有一个账号没拉。
	summary := fmt.Sprintf(`"errors":["网易接口超时"],"failed":1,"from":"%s","succeeded":2,"to":"%s","total":3,`+
		`"unavailable":[{"account_id":%d,"label":"账号 1","reason":"网易账号已停用","skipped":1}]}`, recentFrom, recentTo, e.acct1)
	e.wantAudit(e.admin, "sync.all_synced", "", "{"+summary)
	e.wantAudit(e.admin, "sync.account_synced", "账号 2", fmt.Sprintf(`{"account_id":%d,`, e.acct2)+summary)
	// 结果摘要：与审计一样的数字，带上没拉的账号和这一批写下的拉取记录。
	r = e.c.get("/api/sync/jobs/" + all.ID).wantStatus(http.StatusOK)
	var raw map[string]json.RawMessage
	r.decode(&raw)
	wantKeys(t, "结果摘要", raw["result"], "total", "succeeded", "failed", "skipped", "unavailable", "errors", "aborted", "error",
		"error_code", "run_ids", "listings")
	var done syncJobView
	r.decode(&done)
	want := fmt.Sprintf(`{"total":3,"succeeded":2,"failed":1,"skipped":0,"unavailable":[{"account_id":%d,"account_label":"账号 1",`+
		`"reason":"网易账号已停用","skipped":1}],"errors":["网易接口超时"],"aborted":false,"error":"","error_code":"","run_ids":[1,2],"listings":null}`, e.acct1)
	if done.Status != "finished" || done.FinishedAt == nil || *done.FinishedAt != e.clock.Now().Unix() || string(raw["result"]) != want {
		t.Fatalf("结果摘要：%s\nwant %s", raw["result"], want)
	}
	for _, c := range calls {
		if c.job == "" || (c.job != all.ID && c.job != one.ID) {
			t.Fatalf("任务编号传给调度器：%+v（%s / %s）", c, all.ID, one.ID)
		}
	}

	// 结束以后可以再发起。
	e.c.post("/api/sync/run", nil).wantStatus(http.StatusAccepted)
	e.waitJob("all")

	// 账号不存在 404；停用的 409。
	e.c.post("/api/sync/run", map[string]any{"account_id": 999}).wantError(http.StatusNotFound, "not_found")
	e.setAccount(e.acct2, "is_active = 0")
	if got := e.c.post("/api/sync/run", map[string]any{"account_id": e.acct2}).wantError(http.StatusConflict, "netease_unavailable"); got.Detail != "网易账号已停用" {
		t.Fatalf("%s", got.Detail)
	}
	e.c.post("/api/sync/run", map[string]any{"account_id": "2"}).wantError(http.StatusBadRequest, "invalid_input")
	if logs := e.logs.String(); !strings.Contains(logs, "后台拉取开始") || !strings.Contains(logs, "拉取没有全部成功") {
		t.Fatalf("后台拉取要写日志：%s", logs)
	}
}

// 重新拉取这一期：拉这一期的日期范围（没过完的只到今天），审计的对象是结算期 ID，结算期的"本期记录"里列出它。
func TestPeriodResync(t *testing.T) {
	e := newSettleEnv(t)
	nov := e.createPeriod(e.c, 2026, 11) // 2026-10-23 至 2026-11-21
	e.syncer.set(func(f *fakeSyncer) {
		f.summary = flow.Summary{RunIDs: []int64{1, 2, 3}, Total: 10, Succeeded: 9, Failed: 1}
	})
	e.clock.Advance(time.Minute)

	var v syncJobView
	e.c.post(e.periodPath(nov.ID, "/sync"), nil).wantStatus(http.StatusAccepted).decode(&v)
	if v.Scope != "period" || v.PeriodID == nil || *v.PeriodID != nov.ID || v.AccountID != nil || v.From != "2026-10-23" || v.To != "2026-11-21" ||
		v.PeriodLabel == nil || *v.PeriodLabel != "2026-11" {
		t.Fatalf("这一期：%+v", v)
	}
	e.waitJob("period:" + itoa(nov.ID))
	calls := e.syncer.takeCalls()
	if len(calls) != 1 || filterText(calls[0].filter) != filterText(flow.Filter{}) || calls[0].from != "2026-10-23" ||
		calls[0].to != "2026-11-21" {
		t.Fatalf("拉这一期的日期范围：%+v", calls)
	}
	wantBy(t, calls[0].by, e.admin)
	e.wantAudit(e.admin, "sync.period_synced", itoa(nov.ID),
		`{"failed":1,"from":"2026-10-23","period":"2026-11","succeeded":9,"to":"2026-11-21","total":10}`)

	// 本期记录：新建之后多了一条有操作人的"拉取完成"。
	var events []periodEventView
	r := e.c.get(e.periodPath(nov.ID, "/events")).wantStatus(http.StatusOK)
	r.decode(&events)
	if len(events) != 2 || events[0].Kind != "synced" || events[0].Actor == nil || *events[0].Actor != "frank" ||
		events[0].Components != 9 || events[0].Failed != 1 || events[0].At != e.clock.Now().Unix() || events[1].Kind != "created" {
		t.Fatalf("本期记录：%s", r.body)
	}
	var raw []json.RawMessage
	r.decode(&raw)
	wantKeys(t, "重新拉取", raw[0], "id", "at", "actor", "actor_deleted", "kind", "components", "failed", "total", "skipped", "unavailable", "errors",
		"aborted", "error")
	// 别的结算期看不到它。
	dec := e.createPeriod(e.c, 2026, 12)
	var decEvents []periodEventView
	e.c.get(e.periodPath(dec.ID, "/events")).wantStatus(http.StatusOK).decode(&decEvents)
	if len(decEvents) != 1 || decEvents[0].Kind != "created" {
		t.Fatalf("2026-12：%+v", decEvents)
	}

	// 还没过完的结算期只拉到今天；还没开始的不拉；不存在的 404。
	jan := e.createPeriod(e.c, 2027, 1) // 2026-12-23 至 2027-01-22
	e.c.post(e.periodPath(jan.ID, "/sync"), nil).wantStatus(http.StatusAccepted).decode(&v)
	if v.From != "2026-12-23" || v.To != testToday {
		t.Fatalf("没过完的只到今天：%+v", v)
	}
	e.waitJob("period:" + itoa(jan.ID))
	mar := e.createPeriod(e.c, 2027, 3)
	if got := e.c.post(e.periodPath(mar.ID, "/sync"), nil).wantError(http.StatusBadRequest, "period_not_started"); got.Detail == "" {
		t.Fatal("文案")
	}
	e.c.post(e.periodPath(999, "/sync"), nil).wantError(http.StatusNotFound, "not_found")

	// 出错的也列进本期记录，带上原因（人点了"重新拉取"，这里要看得到结果）。
	e.syncer.set(func(f *fakeSyncer) { f.err = apperr.New(http.StatusBadGateway, "netease_error", "网易出错") })
	e.c.post(e.periodPath(nov.ID, "/sync"), nil).wantStatus(http.StatusAccepted)
	e.waitJob("period:" + itoa(nov.ID))
	var evs []map[string]json.RawMessage
	e.c.get(e.periodPath(nov.ID, "/events")).wantStatus(http.StatusOK).decode(&evs)
	if len(evs) != 3 || string(evs[0]["kind"]) != `"synced"` || string(evs[0]["error"]) != `"网易出错"` || string(evs[1]["error"]) != `""` ||
		e.auditCount("sync.period_synced") != 3 {
		t.Fatalf("出错的也列出：%+v", evs)
	}
	if rows := e.auditOf("frank", "sync.period_synced"); !strings.Contains(rows[len(rows)-1].Detail, `"error":"网易出错"`) {
		t.Fatalf("出错也记审计：%+v", rows[len(rows)-1])
	}
}

// 重新拉取这一期在本期记录里说清楚发生了什么：网易账号不可用、一个都没拉时，写明没拉几个、哪个账号、为什么；
// 被中止的标出来、剩下没拉的算出来。（修之前不可用时显示"0 个成功、0 个失败"，被中止的整条不列。）
func TestPeriodResyncEventsExplainWhatHappened(t *testing.T) {
	e := newSettleEnv(t)
	nov := e.createPeriod(e.c, 2026, 11)
	run := func(sum flow.Summary) map[string]json.RawMessage {
		t.Helper()
		e.syncer.set(func(f *fakeSyncer) { f.summary = sum })
		e.clock.Advance(time.Minute)
		e.c.post(e.periodPath(nov.ID, "/sync"), nil).wantStatus(http.StatusAccepted)
		e.waitJob("period:" + itoa(nov.ID))
		var evs []map[string]json.RawMessage
		e.c.get(e.periodPath(nov.ID, "/events")).wantStatus(http.StatusOK).decode(&evs)
		if len(evs) < 2 || string(evs[0]["kind"]) != `"synced"` {
			t.Fatalf("本期记录：%+v", evs)
		}
		return evs[0]
	}
	fields := func(ev map[string]json.RawMessage, keys ...string) string {
		var parts []string
		for _, k := range keys {
			parts = append(parts, k+"="+string(ev[k]))
		}
		return strings.Join(parts, " ")
	}
	const notLoggedIn = "网易账号还没有登录，请先登录或导入 Cookie"
	ev := run(flow.Summary{Total: 7, Errors: []string{notLoggedIn}, Unavailable: []flow.UnavailableAccount{
		{AccountID: e.acct["账号 1"], Reason: notLoggedIn, Skipped: 5}, {AccountID: e.acct["账号 2"], Reason: "网易账号登录已失效", Skipped: 2}}})
	want := fmt.Sprintf(`total=7 components=0 failed=0 skipped=7 unavailable=[{"account_id":%d,"account_label":"账号 1","reason":"%s","skipped":5},`+
		`{"account_id":%d,"account_label":"账号 2","reason":"网易账号登录已失效","skipped":2}] aborted=false error=""`,
		e.acct["账号 1"], notLoggedIn, e.acct["账号 2"])
	if got := fields(ev, "total", "components", "failed", "skipped", "unavailable", "aborted", "error"); got != want {
		t.Fatalf("账号不可用：%s\nwant %s", got, want)
	}
	ev = run(flow.Summary{RunIDs: []int64{1}, Total: 10, Succeeded: 3, Errors: []string{"已中止"}, Aborted: true})
	if got := fields(ev, "total", "components", "failed", "skipped", "unavailable", "errors", "aborted"); got !=
		`total=10 components=3 failed=0 skipped=7 unavailable=[] errors=["已中止"] aborted=true` {
		t.Fatalf("被中止：%s", got)
	}
}

// 服务退出时取消还在跑的拉取并等它结束；被中止的照样记审计；之后再发起回答 503。
func TestSyncJobsStopWithTheServer(t *testing.T) {
	e := newComponentEnv(t)
	started := make(chan string, 2)
	e.syncer.set(func(f *fakeSyncer) { f.hold, f.started = make(chan struct{}), started }) // 不会自己结束
	e.c.post("/api/sync/run", nil).wantStatus(http.StatusAccepted)
	wantStarted(t, started, "sync")

	closed := make(chan struct{})
	go func() {
		e.srv.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("Close 应取消后台拉取并等它结束")
	}
	rows := e.auditOf("frank", "sync.all_synced")
	if len(rows) != 1 || !strings.Contains(rows[0].Detail, `"aborted":true`) || !strings.Contains(rows[0].Detail, "已中止") {
		t.Fatalf("被中止的也记审计：%+v", rows)
	}
	e.c.post("/api/sync/run", nil).wantError(http.StatusServiceUnavailable, "shutting_down")
	e.c.post(e.path(e.gear, "/sync"), nil).wantError(http.StatusServiceUnavailable, "shutting_down")
	if !strings.Contains(e.logs.String(), "aborted=true") {
		t.Fatalf("被中止要写日志：%s", e.logs.String())
	}
}

// 刷新一个账号的作品列表：返回镜像的结果，发起人传给调度器，审计记结果。
func TestRefreshListings(t *testing.T) {
	e := newComponentEnv(t)
	e.syncer.set(func(f *fakeSyncer) {
		f.refresh = catalog.MirrorResult{NewComponents: 2, Added: 3, Updated: 5, Renamed: 1, Missing: 1, Mismatched: 1}
	})
	path := "/api/sync/accounts/" + itoa(e.acct1) + "/listings"
	r := e.c.post(path, nil).wantStatus(http.StatusOK)
	wantKeys(t, "刷新的结果", r.body, "done", "new_components", "added", "updated", "renamed", "missing", "unseen", "mismatched")
	var v listingsRefreshView
	r.decode(&v)
	if v != (listingsRefreshView{Done: true, NewComponents: 2, Added: 3, Updated: 5, Renamed: 1, Missing: 1, Mismatched: 1}) {
		t.Fatalf("%+v", v)
	}
	if len(e.syncer.refreshes) != 1 || e.syncer.refreshes[0] != e.acct1 {
		t.Fatalf("刷新的账号：%v", e.syncer.refreshes)
	}
	wantBy(t, e.syncer.refreshBy[0], e.admin)
	e.wantAudit(e.admin, "sync.listings_refreshed", "账号 1", fmt.Sprintf(
		`{"account_id":%d,"added":3,"mismatched":1,"missing":1,"new_components":2,"renamed":1,"unseen":0,"updated":5}`, e.acct1))

	// 账号不可用：调度器的错误（错误链里的 409 netease_unavailable）原样返回；也记审计。
	e.syncer.set(func(f *fakeSyncer) {
		f.refresh = catalog.MirrorResult{}
		f.refreshErr = fmt.Errorf("pe: %w", apperr.New(http.StatusConflict, "netease_unavailable", "网易账号已停用"))
	})
	if got := e.c.post(path, nil).wantError(http.StatusConflict, "netease_unavailable"); got.Detail != "网易账号已停用" {
		t.Fatalf("%s", got.Detail)
	}
	e.wantAudit(e.admin, "sync.listings_refreshed", "账号 1", fmt.Sprintf(
		`{"account_id":%d,"added":0,"error":"网易账号已停用","mismatched":0,"missing":0,"new_components":0,"renamed":0,"unseen":0,"updated":0}`, e.acct1))
	e.c.post("/api/sync/accounts/999/listings", nil).wantError(http.StatusNotFound, "not_found")
}

// 拉取的动作都要 sync.manage。
func TestSyncActionPermissions(t *testing.T) {
	e := newComponentEnv(t)
	p := e.createPeriodForSync()
	actions := []string{e.path(e.gear, "/sync"), "/api/sync/run", "/api/periods/" + itoa(p) + "/sync",
		"/api/sync/accounts/" + itoa(e.acct1) + "/listings"}
	e.makeRole("netease-only", "settings.netease", "items.manage")
	for _, u := range []*testUser{
		e.makeUser("viewer", userOpts{roles: []string{"viewer"}}),
		e.makeUser("keeper", userOpts{roles: []string{"netease-only"}, totp: true}),
	} {
		c := e.loggedIn(u)
		for _, path := range actions {
			c.post(path, nil).wantError(http.StatusForbidden, "forbidden")
		}
	}
	if calls := e.syncer.takeCalls(); len(calls) != 0 || len(e.syncer.refreshes) != 0 {
		t.Fatal("没权限的请求不该到调度器")
	}
	// 财务有 sync.manage。
	cashier := e.makeUser("cashier", userOpts{roles: []string{"finance"}, totp: true})
	fc := e.loggedIn(cashier)
	fc.post(e.path(e.gear, "/sync"), nil).wantStatus(http.StatusOK)
	e.wantAudit(cashier, "sync.component_synced", itoa(e.gear), fmt.Sprintf(
		`{"account_id":%d,"component_id":%d,"failed":0,"from":"%s","succeeded":0,"to":"%s","total":0}`, e.acct1, e.gear, recentFrom, recentTo))
}

func (e *componentEnv) createPeriodForSync() int64 {
	e.t.Helper()
	var p periodView
	e.c.post("/api/periods", map[string]any{"year": 2026, "month": 11}).wantStatus(http.StatusOK).decode(&p)
	return p.ID
}

// 拉取状态里每一行的作品 ID 是这个平台上的作品自己的：电脑版那一行是电脑版的 ID，不是组件的主 ID。
func TestSyncStatesShowEachPlatformsItemID(t *testing.T) {
	e := newAdminEnv(t)
	acct := e.addAccount("账号 1", 0)
	const pe, pc = "4620000000000001375", "4620000000000009375"
	id := e.addMergedComponent(acct, pe, pc, "齿轮工坊")
	var states []syncStateRow
	e.c.get("/api/sync/states").wantStatus(http.StatusOK).decode(&states)
	if len(states) != 2 || states[0].ComponentID != id || states[0].Platform != "pe" || states[0].ItemID != pe ||
		states[1].Platform != "pc" || states[1].ItemID != pc {
		t.Fatalf("拉取状态：%+v", states)
	}
}

// 正在跑的后台拉取：每个的范围（含单个组件的拉取、刷新作品列表）、日期范围、开始时间、发起人；结束后就不在列表里。
func TestRunningSyncJobs(t *testing.T) {
	h := newHarness(t, withDeps(func(d *Deps) { d.SyncWait = 20 * time.Millisecond }))
	admin := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
	cashier := h.makeUser("cashier", userOpts{roles: []string{"finance"}, totp: true})
	c, fc := h.loggedIn(admin), h.loggedIn(cashier)
	acct := h.addAccount("账号 1", 0)
	gear := h.addComponent(acct, itemGear, "齿轮工坊", catalog.PlatformPE)
	var period periodView
	c.post("/api/periods", map[string]any{"year": 2026, "month": 11}).wantStatus(http.StatusOK).decode(&period)
	if r := c.get("/api/sync/jobs").wantStatus(http.StatusOK); string(r.body) != "[]\n" {
		t.Fatalf("没有在跑的：%s", r.body)
	}

	hold, started := make(chan struct{}), make(chan string, 8)
	h.syncer.set(func(f *fakeSyncer) { f.hold, f.started = hold, started })
	c.post("/api/sync/run", nil).wantStatus(http.StatusAccepted)
	wantStarted(t, started, "sync")
	h.clock.Advance(time.Second)
	fc.post("/api/components/"+itoa(gear)+"/sync", nil).wantStatus(http.StatusAccepted) // 等不及，转到后台
	wantStarted(t, started, "sync")
	h.clock.Advance(time.Second)
	c.post("/api/sync/accounts/"+itoa(acct)+"/listings", nil).wantStatus(http.StatusAccepted)
	wantStarted(t, started, "listings")
	h.clock.Advance(time.Second)
	c.post("/api/periods/"+itoa(period.ID)+"/sync", nil).wantStatus(http.StatusAccepted)
	wantStarted(t, started, "sync")

	r := c.get("/api/sync/jobs").wantStatus(http.StatusOK)
	var raw []json.RawMessage
	r.decode(&raw)
	var jobs []syncJobView
	r.decode(&jobs)
	if len(jobs) != 4 {
		t.Fatalf("四个在跑：%s", r.body)
	}
	for _, one := range raw {
		wantKeys(t, "在跑的拉取", one, jobKeys...)
	}
	for _, j := range jobs {
		if j.Status != "running" || j.Result != nil || len(j.ID) != 16 {
			t.Fatalf("在跑的：%+v", j)
		}
	}
	all, comp, listings, per := jobs[0], jobs[1], jobs[2], jobs[3]
	if !(all.StartedAt < comp.StartedAt && comp.StartedAt < listings.StartedAt && listings.StartedAt < per.StartedAt) {
		t.Fatalf("按开始时间排：%s", r.body)
	}
	if all.Scope != "all" || all.AccountID != nil || all.ComponentID != nil || all.From != recentFrom || all.To != recentTo ||
		all.RequestedBy != admin.ID || all.RequestedByName != "frank" {
		t.Fatalf("全部：%+v", all)
	}
	if comp.Scope != "component" || comp.ComponentID == nil || *comp.ComponentID != gear || comp.AccountID == nil || *comp.AccountID != acct ||
		comp.PeriodID != nil || comp.From != recentFrom || comp.RequestedBy != cashier.ID || comp.RequestedByName != "cashier" ||
		comp.ComponentName == nil || *comp.ComponentName != "齿轮工坊" || comp.ComponentItemID == nil || *comp.ComponentItemID != itemGear {
		t.Fatalf("一个组件：%+v", comp)
	}
	if listings.Scope != "listings" || listings.AccountID == nil || *listings.AccountID != acct || listings.ComponentID != nil ||
		listings.From != "" || listings.To != "" || listings.RequestedByName != "frank" {
		t.Fatalf("刷新作品列表：%+v", listings)
	}
	if per.Scope != "period" || per.PeriodID == nil || *per.PeriodID != period.ID || per.From != "2026-10-23" || per.To != "2026-11-21" ||
		per.PeriodLabel == nil || *per.PeriodLabel != "2026-11" || per.ComponentName != nil {
		t.Fatalf("这一期：%+v", per)
	}

	// 看它要 sync.manage（同拉取记录）。
	h.loggedIn(h.makeUser("viewer", userOpts{roles: []string{"viewer"}})).get("/api/sync/jobs").wantError(http.StatusForbidden, "forbidden")

	// 结束以后就不在列表里。
	close(hold)
	for _, key := range []string{"all", "component:" + itoa(gear), "listings:" + itoa(acct), "period:" + itoa(period.ID)} {
		h.waitJob(key)
	}
	if r := c.get("/api/sync/jobs").wantStatus(http.StatusOK); string(r.body) != "[]\n" {
		t.Fatalf("都结束了：%s", r.body)
	}
}

// 按任务编号查一个后台拉取：还在跑的、结束了的（带结果摘要，刷新作品列表的数字按这个任务写下的拉取记录算）；
// 结束超过 24 小时的查不到；查不到 404；要 sync.manage。
func TestSyncJobLookup(t *testing.T) {
	h := newHarness(t, withDeps(func(d *Deps) { d.SyncWait = 20 * time.Millisecond }))
	admin := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
	c := h.loggedIn(admin)
	acct := h.addAccount("账号 1", 0)
	if got := c.get("/api/sync/jobs/0123456789abcdef").wantError(http.StatusNotFound, "not_found"); got.Detail != "拉取任务不存在" {
		t.Fatalf("文案：%s", got.Detail)
	}
	c.get("/api/sync/jobs/"+strings.Repeat("a", 65)).wantError(http.StatusBadRequest, "invalid_input")

	hold, started := make(chan struct{}), make(chan string, 2)
	h.syncer.set(func(f *fakeSyncer) {
		f.hold, f.started = hold, started
		f.refresh = catalog.MirrorResult{NewComponents: 1, Added: 2, Updated: 3, Renamed: 0, Missing: 4, Mismatched: 5}
	})
	r := c.post("/api/sync/accounts/"+itoa(acct)+"/listings", nil).wantStatus(http.StatusAccepted) // 等不及，回答任务本身
	wantKeys(t, "转到后台的任务", r.body, jobKeys...)
	var job syncJobView
	r.decode(&job)
	if job.Scope != "listings" || job.AccountID == nil || *job.AccountID != acct || job.Status != "running" || job.From != "" {
		t.Fatalf("刷新作品列表：%s", r.body)
	}
	wantStarted(t, started, "listings")
	var running syncJobView
	c.get("/api/sync/jobs/" + job.ID).wantStatus(http.StatusOK).decode(&running)
	if running.ID != job.ID || running.Status != "running" || running.Result != nil || running.FinishedAt != nil {
		t.Fatalf("还在跑：%+v", running)
	}
	// 调度器写的拉取记录带着任务编号（假调度器不写，这里替它写一条：两个平台读了，电脑版失败）。
	res, err := h.conn.Exec(`INSERT INTO sync_runs (kind, account_id, requested_by, started_at, finished_at, total, succeeded, failed, error, job_id)
		VALUES ('listings', ?, ?, ?, ?, 2, 1, 1, 'pc: 网易开发者平台请求失败（HTTP 502）', ?)`, acct, admin.ID, h.clock.Now().Unix(),
		h.clock.Now().Unix(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	runID, _ := res.LastInsertId()
	h.clock.Advance(time.Minute)
	close(hold)
	h.waitJob("listings:" + itoa(acct))
	if h.syncer.refreshJob[0] != job.ID {
		t.Fatalf("任务编号传给调度器：%v", h.syncer.refreshJob)
	}

	r = c.get("/api/sync/jobs/" + job.ID).wantStatus(http.StatusOK)
	var raw map[string]json.RawMessage
	r.decode(&raw)
	want := fmt.Sprintf(`{"total":2,"succeeded":1,"failed":1,"skipped":0,"unavailable":[],"errors":["pc: 网易开发者平台请求失败（HTTP 502）"],`+
		`"aborted":false,"error":"","error_code":"","run_ids":[%d],"listings":{"new_components":1,"added":2,"updated":3,"renamed":0,"missing":4,"unseen":0,"mismatched":5}}`, runID)
	if string(raw["result"]) != want || string(raw["status"]) != `"finished"` || string(raw["finished_at"]) != itoa(h.clock.Now().Unix()) {
		t.Fatalf("结束了：%s\nwant result %s", r.body, want)
	}
	if r := c.get("/api/sync/jobs").wantStatus(http.StatusOK); string(r.body) != "[]\n" {
		t.Fatalf("结束了就不在正在跑的列表里：%s", r.body)
	}
	var runs []syncRunView
	c.get("/api/sync/runs").wantStatus(http.StatusOK).decode(&runs)
	if len(runs) != 1 || runs[0].JobID == nil || *runs[0].JobID != job.ID || runs[0].RequestedByName == nil || *runs[0].RequestedByName != "frank" {
		t.Fatalf("拉取记录带着任务编号：%+v", runs)
	}

	// 出错的：结果里有原因（业务错误的说明）。一小时以后发起。
	h.clock.Advance(time.Hour)
	h.syncer.set(func(f *fakeSyncer) {
		f.hold, f.started = nil, nil
		f.refreshErr = apperr.New(http.StatusBadGateway, "netease_list_incomplete", "网易给的作品列表不完整")
	})
	c.post("/api/sync/accounts/"+itoa(acct)+"/listings", nil).wantError(http.StatusBadGateway, "netease_list_incomplete")
	h.waitJob("listings:" + itoa(acct))
	second := h.syncer.refreshJob[1]
	var failed syncJobView
	c.get("/api/sync/jobs/" + second).wantStatus(http.StatusOK).decode(&failed)
	if second == job.ID || failed.Result == nil || failed.Result.Error != "网易给的作品列表不完整" || failed.Result.Listings == nil {
		t.Fatalf("出错的：%+v", failed.Result)
	}

	// 结束超过 24 小时就查不到了（会话早就过期了，重新登录）。
	h.clock.Advance(jobRetention - time.Hour - time.Minute)
	c = h.loggedIn(admin)
	c.get("/api/sync/jobs/" + job.ID).wantStatus(http.StatusOK)
	h.clock.Advance(time.Minute + time.Second)
	c.get("/api/sync/jobs/"+job.ID).wantError(http.StatusNotFound, "not_found")
	c.get("/api/sync/jobs/" + second).wantStatus(http.StatusOK) // 后结束的还在

	h.loggedIn(h.makeUser("viewer", userOpts{roles: []string{"viewer"}})).get("/api/sync/jobs/"+second).
		wantError(http.StatusForbidden, "forbidden")
}

// 立即拉取一个组件、刷新作品列表的文档里分别写着 200 和 202 的响应体：202 是任务本身。
func TestSyncAcceptedResponsesAreDocumented(t *testing.T) {
	h := newHarness(t)
	for path, ok := range map[string]string{
		"/api/components/{component_id}/sync":      "ComponentSyncView",
		"/api/sync/accounts/{account_id}/listings": "ListingsRefreshView",
	} {
		op := h.srv.api.OpenAPI().Paths[path].Post
		ref := func(status string) string {
			r := op.Responses[status]
			if r == nil || r.Content["application/json"] == nil || r.Content["application/json"].Schema == nil {
				return ""
			}
			return r.Content["application/json"].Schema.Ref
		}
		if ref("200") != "#/components/schemas/"+ok || ref("202") != "#/components/schemas/SyncJobView" {
			t.Fatalf("%s：200 %q，202 %q", path, ref("200"), ref("202"))
		}
	}
}

// 后台任务里 panic 了（兜底）：任务照常结束，结果摘要说服务器内部错误（error_code internal），同一范围可以再发起；
// 日志里有位置和堆栈，没有 panic 的值（可能带 Cookie、回复原文）。
func TestSyncJobSurvivesAPanic(t *testing.T) {
	e := newComponentEnv(t)
	e.syncer.set(func(f *fakeSyncer) { f.panicWith = "Cookie: NTES_SESS=secret-session; someone@example.com" })
	var job syncJobView
	e.c.post("/api/sync/run", nil).wantStatus(http.StatusAccepted).decode(&job)
	e.waitJob("all")
	var done syncJobView
	e.c.get("/api/sync/jobs/" + job.ID).wantStatus(http.StatusOK).decode(&done)
	if done.Status != "finished" || done.Result == nil || done.Result.Error != "服务器内部错误" || done.Result.ErrorCode != "internal" {
		t.Fatalf("%+v %+v", done, done.Result)
	}
	e.syncer.set(func(f *fakeSyncer) { f.panicWith = nil })
	e.c.post("/api/sync/run", nil).wantStatus(http.StatusAccepted) // 任务登记放开了
	e.waitJob("all")
	logs := e.logs.String()
	if !strings.Contains(logs, "where=由人发起的拉取") || !strings.Contains(logs, "stack=") {
		t.Fatalf("日志：%s", logs)
	}
	if strings.Contains(logs, "NTES_SESS") || strings.Contains(logs, "someone@") {
		t.Fatalf("日志里不该有 panic 的值：%s", logs)
	}
}

// 后台任务的结果摘要带错误代号：界面按 error_code 分支，不用认"网易作品列表不完整"这样的开头。
func TestRefreshJobResultCarriesErrorCode(t *testing.T) {
	e := newComponentEnv(t)
	e.syncer.set(func(f *fakeSyncer) {
		f.refreshErr = apperr.New(http.StatusBadGateway, "netease_list_incomplete", "网易作品列表不完整：网易说有 3 件，只拿到 1 件")
	})
	e.c.post("/api/sync/accounts/"+itoa(e.acct1)+"/listings", nil).wantError(http.StatusBadGateway, "netease_list_incomplete")
	e.waitJob("listings:" + itoa(e.acct1))
	var jobID string
	e.syncer.set(func(f *fakeSyncer) { jobID = f.refreshJob[0] })
	var done syncJobView
	e.c.get("/api/sync/jobs/" + jobID).wantStatus(http.StatusOK).decode(&done)
	if done.Result == nil || done.Result.ErrorCode != "netease_list_incomplete" || !strings.HasPrefix(done.Result.Error, "网易作品列表不完整") {
		t.Fatalf("%+v", done.Result)
	}
}
