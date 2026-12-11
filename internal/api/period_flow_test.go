package api

import (
	"net/http"
	"strings"
	"testing"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/flow"
)

// 这个文件测结算期"流水齐不齐"在接口上的样子：详情里的覆盖情况和算过之后的变化、计算前的把关和确认照算、
// 本期记录里推断出来的定时拉取。

// gapEnv：账号 1 下两个作品，齿轮工坊（甲 100%）和没登记的作品，每天各 100 钻。齿轮工坊在 2026-11 结算期
// （10-23 ~ 11-21）里 11-10 起没拉到（账号掉线），恢复后只拉了 11-24、11-25。今天是 2027-01-15。
type gapEnv struct {
	*harness
	c          *client
	acct       int64
	gear, misc int64 // 组件
	period     periodView
}

func newGapEnv(t *testing.T) *gapEnv {
	t.Helper()
	h := newHarness(t)
	e := &gapEnv{harness: h}
	admin := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true, member: memberFrank})
	e.c = h.loggedIn(admin)
	e.c.reauth(admin) // 录到账、计算要先完成身份确认
	e.acct = h.addAccount("账号 1", 0)
	e.gear = h.addComponent(e.acct, "4600000000000000001", "齿轮工坊", "pe")
	e.misc = h.addComponent(e.acct, "4600000000000000002", "没登记的作品", "pe")
	h.setShares(e.gear, "2026-03-01", catalog.ShareInput{MemberID: memberFrank, RatioBps: 10000})
	e.save(e.gear, "2026-10-06", "2026-11-09")
	e.save(e.gear, "2026-11-24", "2026-11-25")
	e.save(e.misc, "2026-10-06", "2026-11-25")
	e.c.post("/api/periods", map[string]any{"year": 2026, "month": 11}).wantStatus(http.StatusOK).decode(&e.period)
	return e
}

// save 整段写入 [from, to] 每天 100 钻（和调度器一样一次写一段）。
func (e *gapEnv) save(component int64, from, to string) {
	e.t.Helper()
	days := map[bjtime.Day]flow.Totals{}
	for _, d := range bjtime.Range(bjtime.Day(from), bjtime.Day(to)) {
		days[d] = flow.Totals{OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}
	}
	if err := e.fl.SaveRange(e.ctx, e.listingID(component, "pe"), bjtime.Day(from), bjtime.Day(to), days); err != nil {
		e.t.Fatal(err)
	}
}

func (e *gapEnv) path(rest string) string { return "/api/periods/" + itoa(e.period.ID) + rest }

func (e *gapEnv) detail() periodDetailView {
	e.t.Helper()
	var d periodDetailView
	e.c.get(e.path("")).wantStatus(http.StatusOK).decode(&d)
	return d
}

// 流水有缺口时：详情说清楚缺在哪（不再拿"拉到过的最晚一天"冒充齐了），计算被拦下、说明缺了什么；确认后照算并记进
// 审计；之后缺口补上了，详情标出流水变了、差多少钻石，不自动重算。
// （审阅报告 F1：修之前详情显示 synced_to 2026-11-25、照算、状态已结清，甲按缺了 12 天的流水少分 7,500 分，
// 补上以后也没有任何提示。）
func TestPeriodFlowGapIsShownAndBlocksCalculation(t *testing.T) {
	e := newGapEnv(t)
	d := e.detail()
	if d.Sync.SyncedTo != "2026-11-09" || d.Sync.Incomplete != 1 || d.Sync.MissingDays != 12 || d.UnfinishedDays != 0 {
		t.Fatalf("拉取情况：%+v", d.Sync)
	}
	cov := d.Accounts[0].Coverage
	if cov == nil || cov.Components != 2 || cov.Incomplete != 1 || cov.MissingDays != 12 || cov.FirstMissing != "2026-11-10" ||
		len(cov.Gaps) != 1 || cov.Gaps[0].ComponentID != e.gear || cov.Gaps[0].Name != "齿轮工坊" || cov.Gaps[0].ItemID != "4600000000000000001" ||
		strings.Join(cov.Gaps[0].Ranges, ",") != "2026-11-10~2026-11-21" || cov.Gaps[0].Vanished || cov.Gaps[0].MissingDays != 12 {
		t.Fatalf("覆盖情况：%+v", cov)
	}
	for _, r := range d.Records {
		if r.ComponentID == e.gear && (r.MissingDays != 12 || r.CoveredThrough != "2026-11-09" || r.LiveNetDiamonds != nil) {
			t.Fatalf("齿轮工坊这一行：%+v", r)
		}
	}

	e.c.do(http.MethodPut, e.path("/accounts/"+itoa(e.acct)+"/pe"), map[string]any{"bank_amount_fen": 60_000}).wantStatus(http.StatusNoContent)
	got := e.c.post(e.path("/calculate"), nil).wantError(http.StatusConflict, "flow_incomplete")
	if !strings.Contains(got.Detail, "账号 1 手机版：1 个组件缺 12 天（齿轮工坊 2026-11-10 至 2026-11-21）") {
		t.Fatalf("说明：%s", got.Detail)
	}
	if n := e.count(`SELECT COUNT(*) FROM period_shares`); n != 0 || e.auditCount("income.calculated") != 0 {
		t.Fatalf("拒绝时不算、不记审计：%d", n)
	}
	// 请求体里 confirm_incomplete 为假也一样拦。
	e.c.post(e.path("/calculate"), map[string]any{"confirm_incomplete": false}).wantError(http.StatusConflict, "flow_incomplete")

	var res calcResultView
	e.c.post(e.path("/calculate"), confirmed(t, e.c, e.path(""))).wantStatus(http.StatusOK).decode(&res)
	if res.Rows != 1 || len(res.Incomplete) != 1 || res.Incomplete[0] != (rowCoverageView{AccountID: e.acct, AccountLabel: "账号 1",
		Platform: "pe", Components: 1, MissingDays: 12, FirstMissing: "2026-11-10"}) || len(res.Vanished) != 0 {
		t.Fatalf("确认照算：%+v", res)
	}
	audits := e.auditOf("frank", "income.calculated")
	if len(audits) != 1 || !strings.Contains(audits[0].Detail, `"incomplete":[{"account_id":1,"components":1,"first_missing":"2026-11-10",`+
		`"items":[{"component_id":1,"item_id":"4600000000000000001","missing_days":12,"ranges":["2026-11-10~2026-11-21"]}],`+
		`"missing_days":12,"platform":"pe"}]`) {
		t.Fatalf("审计：%+v", audits)
	}
	d = e.detail()
	if d.Status != "settled" || earnedBy(d.MemberShares) != "Frank:22500" || d.Accounts[0].Drift == nil || d.Accounts[0].Drift.Components != 0 {
		t.Fatalf("照算的结果：%s %+v", earnedBy(d.MemberShares), d.Accounts[0].Drift)
	}

	// 回补把缺的日子补上了：标出流水变了、差 1,200 钻；定格的数字、应得都不动。
	e.save(e.gear, "2026-10-23", "2026-11-25")
	d = e.detail()
	drift := d.Accounts[0].Drift
	if drift == nil || drift.Components != 1 || drift.DiffDiamonds != 1_200 || drift.LiveTotalDiamonds != 6_000 ||
		d.Accounts[0].TotalDiamonds != 4_800 || d.Accounts[0].Coverage.Incomplete != 0 || d.Sync.SyncedTo != "2026-11-21" {
		t.Fatalf("流水变了：%+v %+v", drift, d.Accounts[0])
	}
	if earnedBy(d.MemberShares) != "Frank:22500" || d.Status != "settled" {
		t.Fatalf("不自动重算：%s", earnedBy(d.MemberShares))
	}
	for _, r := range d.Records {
		if r.ComponentID == e.gear && (!r.Frozen || r.Totals.NetDiamonds != 1_800 || r.LiveNetDiamonds == nil || *r.LiveNetDiamonds != 3_000) {
			t.Fatalf("齿轮工坊定格的和现在的：%+v", r)
		}
	}
	// 重新计算：用补全的流水，不用确认；甲分到一半。
	e.c.post(e.path("/calculate"), nil).wantStatus(http.StatusOK)
	if d = e.detail(); earnedBy(d.MemberShares) != "Frank:30000" || d.Accounts[0].Drift.Components != 0 {
		t.Fatalf("重算：%s %+v", earnedBy(d.MemberShares), d.Accounts[0].Drift)
	}
}

// 只看自己的人：看得到自己能看的那几行缺了多少，看不到各"账号 × 平台"的覆盖和变化（accounts 是空的）。
func TestPeriodFlowGapUnderOwnScope(t *testing.T) {
	e := newGapEnv(t)
	e.c.do(http.MethodPut, e.path("/accounts/"+itoa(e.acct)+"/pe"), map[string]any{"bank_amount_fen": 60_000}).wantStatus(http.StatusNoContent)
	e.c.post(e.path("/calculate"), confirmed(t, e.c, e.path(""))).wantStatus(http.StatusOK)
	me := e.loggedIn(e.makeUser("frank-own", userOpts{roles: []string{"member"}, member: memberFrank}))
	r := me.get(e.path("")).wantStatus(http.StatusOK)
	var d periodDetailView
	r.decode(&d)
	if len(d.Accounts) != 0 || strings.Contains(string(r.body), `"coverage"`) || strings.Contains(string(r.body), `"drift"`) {
		t.Fatalf("看不到各账号的覆盖和变化：%s", r.body)
	}
	if len(d.Records) != 1 || d.Records[0].ComponentID != e.gear || d.Records[0].MissingDays != 12 || d.Sync.Incomplete != 1 {
		t.Fatalf("自己能看的那一行：%+v %+v", d.Records, d.Sync)
	}
}

// 这一期还没结束：默认拒绝（409 period_not_ended），详情里有还剩几天；确认后照算。
func TestPeriodNotEndedNeedsConfirmation(t *testing.T) {
	e := newGapEnv(t)
	var jan periodView
	e.c.post("/api/periods", map[string]any{"year": 2027, "month": 1}).wantStatus(http.StatusOK).decode(&jan) // 12-23 ~ 01-22
	e.save(e.gear, "2026-12-23", testToday)
	e.save(e.misc, "2026-12-23", testToday)
	path := "/api/periods/" + itoa(jan.ID)
	var d periodDetailView
	e.c.get(path).wantStatus(http.StatusOK).decode(&d)
	if d.UnfinishedDays != 8 || d.Accounts[0].Coverage.Incomplete != 0 {
		t.Fatalf("还剩 8 天（01-15 ~ 01-22）：%d %+v", d.UnfinishedDays, d.Accounts[0].Coverage)
	}
	e.c.do(http.MethodPut, path+"/accounts/"+itoa(e.acct)+"/pe", map[string]any{"bank_amount_fen": 1_000}).wantStatus(http.StatusNoContent)
	got := e.c.post(path+"/calculate", nil).wantError(http.StatusConflict, "period_not_ended")
	if got.Detail != "这一期到 2027-01-22 结束，还有 8 天没到。" {
		t.Fatalf("%s", got.Detail)
	}
	var res calcResultView
	e.c.post(path+"/calculate", confirmed(t, e.c, path)).wantStatus(http.StatusOK).decode(&res)
	if res.UnfinishedDays != 8 || res.Rows != 1 || len(res.Incomplete) != 0 {
		t.Fatalf("%+v", res)
	}
	if a := e.auditOf("frank", "income.calculated"); len(a) != 1 || !strings.Contains(a[0].Detail, `"unfinished_days":8`) {
		t.Fatalf("审计：%+v", a)
	}
}

// 本期记录里按日期推断出来的"定时拉取拉到了这一期"：这一期的流水还有缺口时不列，补全以后列出。
func TestPeriodEventsHideInferredSyncWhileFlowIncomplete(t *testing.T) {
	e := newGapEnv(t)
	start := bjtime.MustParse("2026-11-26").Start().Unix() + 4*3600 // 11-26 4:00 的回补，拉 10-23 起：沾边
	if _, err := e.conn.Exec(`INSERT INTO sync_runs (kind, account_id, started_at, finished_at, total, succeeded, failed)
		VALUES ('backfill', ?, ?, ?, 2, 2, 0)`, e.acct, start, start+60); err != nil {
		t.Fatal(err)
	}
	kinds := func() string {
		var events []periodEventView
		e.c.get(e.path("/events")).wantStatus(http.StatusOK).decode(&events)
		var out []string
		for _, ev := range events {
			out = append(out, ev.Kind)
		}
		return strings.Join(out, ",")
	}
	if got := kinds(); got != "created" {
		t.Fatalf("有缺口时不列推断的拉取：%s", got)
	}
	e.save(e.gear, "2026-10-23", "2026-11-25")
	if got := kinds(); got != "created,synced" {
		t.Fatalf("补全以后：%s", got)
	}
}

// 重新拉取结束超过 60 天的结算期：不带确认回答 409 old_period_confirm，带了才发起；60 天以内的照常。
func TestPeriodSyncOfOldPeriodNeedsConfirmation(t *testing.T) {
	e := newGapEnv(t) // 今天 2027-01-15；2026-11 期 11-21 结束，55 天
	var sep periodView
	e.c.post("/api/periods", map[string]any{"year": 2026, "month": 9}).wantStatus(http.StatusOK).decode(&sep) // 09-21 结束，116 天
	got := e.c.post("/api/periods/"+itoa(sep.ID)+"/sync", nil).wantError(http.StatusConflict, "old_period_confirm")
	// 说明是给人看的，只写事实（结束的日子、过去几天、比库里少时保留库里的、记成争议），没有参数写法。
	if got.Detail != "这一期 2026-09-21 结束，已经过去 116 天。网易给的某一天订单比库里少时，保留库里的值，记成流水争议。" {
		t.Fatalf("%s", got.Detail)
	}
	e.c.post("/api/periods/"+itoa(sep.ID)+"/sync", map[string]any{"confirm_old": false}).wantError(http.StatusConflict, "old_period_confirm")
	e.c.post("/api/periods/"+itoa(sep.ID)+"/sync", map[string]any{"confirm_old": true}).wantStatus(http.StatusAccepted)
	e.c.post(e.path("/sync"), nil).wantStatus(http.StatusAccepted)
}
