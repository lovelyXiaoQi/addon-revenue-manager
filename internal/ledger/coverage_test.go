package ledger

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/db"
	"arris/internal/flow"
)

// dropFlow 删掉一个"组件 × 平台"在 [from, to] 的流水行：这些日子没拉过（例如账号掉线）。
func (w *world) dropFlow(listing int64, from, to string) {
	w.t.Helper()
	if _, err := w.conn.Exec(`DELETE FROM flow_daily WHERE listing_id = ? AND day BETWEEN ? AND ?`, listing, from, to); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) check(d *Detail, account, platform string) FlowCheck {
	w.t.Helper()
	for i, r := range d.Accounts {
		if r.AccountID == w.account[account] && r.Platform == platform {
			if d.Checks[i].AccountID != r.AccountID || d.Checks[i].Platform != r.Platform {
				w.t.Fatalf("Checks 与 Accounts 没有一一对应：%+v / %+v", d.Checks[i], r)
			}
			return d.Checks[i]
		}
	}
	w.t.Fatalf("没有 %s/%s 这一行", account, platform)
	return FlowCheck{}
}

func codeOf(err error) string {
	if e, ok := apperr.As(err); ok {
		return e.Code
	}
	return ""
}

// auditCapture 记下审计回调收到的详情。
type auditCapture struct{ details map[string][]string }

func (a *auditCapture) hook(_ context.Context, _ db.Querier, action, _ string, detail any) error {
	raw, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	if a.details == nil {
		a.details = map[string][]string{}
	}
	a.details[action] = append(a.details[action], string(raw))
	return nil
}

// 流水没拉全（账号掉线留下的几天、当天只拉了一部分的一天）：默认拒绝计算，说清楚是哪个账号哪个平台、哪个组件、
// 哪些天，什么都不改；确认后照算，缺了什么写进审计。（审阅报告 F1：修之前照算不误、状态显示已结清。）
func TestCalculateRejectsIncompleteFlow(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rec := &auditCapture{}
	w.svc.Audit = rec.hook
	gear := w.listing["账号 1/pe/齿轮工坊"]
	w.dropFlow(gear, "2026-11-10", "2026-11-21")
	// 11-05 那一行是当天中午拉的：只有一部分，不算拉全。
	partial := bjtime.MustParse("2026-11-05").Start().Add(12 * time.Hour).Unix()
	if _, err := w.conn.Exec(`UPDATE flow_daily SET fetched_at = ? WHERE listing_id = ? AND day = '2026-11-05'`, partial, gear); err != nil {
		t.Fatal(err)
	}
	w.setBank("账号 1", "pe", 663_432)
	w.setBank("账号 1", "pc", 136_224)

	_, err := w.svc.Calculate(ctx, w.period.ID, nil)
	if codeOf(err) != "flow_incomplete" {
		t.Fatalf("应拒绝：%v", err)
	}
	e, _ := apperr.As(err)
	for _, s := range []string{"账号 1 手机版：1 个组件缺 13 天", "齿轮工坊 2026-11-05、2026-11-10 至 2026-11-21"} {
		if !strings.Contains(e.Message, s) {
			t.Fatalf("说明里应有「%s」：%s", s, e.Message)
		}
	}
	if e.Status != 409 || strings.Contains(e.Message, "电脑版") {
		t.Fatalf("电脑版拉全了，不该提：%+v", e)
	}
	d := w.detail()
	if r := w.row(d, "账号 1", "pe"); r.Calculated() || len(d.MemberShares) != 0 || len(rec.details["income.calculated"]) != 0 {
		t.Fatalf("拒绝时什么都不改：%+v", r)
	}

	// 确认照算。
	res, err := w.svc.CalculateWith(ctx, w.period.ID, CalcOptions{AcceptIncomplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Rows != 2 || len(res.Incomplete) != 1 || res.Incomplete[0].AccountID != w.account["账号 1"] || res.Incomplete[0].Platform != "pe" ||
		res.Incomplete[0].Incomplete != 1 || res.Incomplete[0].MissingDays != 13 || res.Incomplete[0].FirstMissing != "2026-11-05" ||
		len(res.Vanished) != 0 || res.Unfinished != 0 {
		t.Fatalf("照算的结果：%+v", res)
	}
	audits := rec.details["income.calculated"]
	if len(audits) != 1 || !strings.Contains(audits[0], `"incomplete":[{"account_id":`) ||
		!strings.Contains(audits[0], `"ranges":["2026-11-05~2026-11-05","2026-11-10~2026-11-21"]`) ||
		!strings.Contains(audits[0], `"first_missing":"2026-11-05","items":[{"component_id":`) {
		t.Fatalf("审计要写明缺了什么：%v", audits)
	}

	// 补上以后再算：不用确认，审计里也没有 incomplete。
	if err := w.fl.SaveRange(ctx, gear, "2026-11-05", "2026-11-21", map[bjtime.Day]flow.Totals{}); err != nil {
		t.Fatal(err)
	}
	if res, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil || len(res.Incomplete) != 0 {
		t.Fatalf("拉全了：%+v, %v", res, err)
	}
	if last := rec.details["income.calculated"][1]; strings.Contains(last, "incomplete") {
		t.Fatalf("%s", last)
	}
}

// 跳过拉取的不看；已经从网易作品列表消失的不拦计算，只在结果和审计里提醒。
func TestCalculateIgnoresSkippedAndRemindsVanished(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rec := &auditCapture{}
	w.svc.Audit = rec.hook
	other := w.listing["账号 2/pe/没登记的作品"]
	backpack := w.listing["账号 2/pe/旅行背包"]
	w.dropFlow(other, "2026-10-23", "2026-11-21")
	w.dropFlow(backpack, "2026-11-20", "2026-11-21")
	if err := w.cat.SetSkipSync(ctx, w.component["账号 2/没登记的作品"], "pe", true); err != nil {
		t.Fatal(err)
	}
	if _, err := w.conn.Exec(`UPDATE listings SET missing_since = 1 WHERE id = ?`, backpack); err != nil {
		t.Fatal(err)
	}
	w.setBank("账号 2", "pe", 528_561)
	res, err := w.svc.Calculate(ctx, w.period.ID, nil)
	if err != nil {
		t.Fatalf("跳过拉取的、已经消失的都不拦：%v", err)
	}
	if len(res.Incomplete) != 0 || len(res.Vanished) != 1 || res.Vanished[0].Vanished != 1 || res.Vanished[0].VanishedMissingDays != 2 {
		t.Fatalf("消失的要提醒：%+v", res)
	}
	if a := rec.details["income.calculated"]; len(a) != 1 || !strings.Contains(a[0], `"vanished":[{"account_id":`) ||
		strings.Contains(a[0], `"incomplete"`) {
		t.Fatalf("审计：%v", a)
	}
	c := w.check(w.detail(), "账号 2", "pe")
	if c.Coverage.Components != 1 || !c.Coverage.Complete() || c.Coverage.Vanished != 1 || len(c.Coverage.Gaps) != 1 || !c.Coverage.Gaps[0].Vanished {
		t.Fatalf("详情里：%+v", c.Coverage)
	}
}

// 结算期还没结束：最后几天的流水还没有，默认拒绝（409 period_not_ended），确认后照算。
func TestCalculateRejectsUnfinishedPeriod(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	dec, err := w.svc.CreatePeriod(ctx, 2026, 12, nil) // 11-22 ~ 12-22
	if err != nil {
		t.Fatal(err)
	}
	// 12-08 凌晨：已经过去的 11-22 ~ 12-07 都在那之后拉过（拉全了），今天也拉了一次（还没过完）。
	w.now = bjtime.MustParse("2026-12-08").Start().Add(time.Hour)
	for _, l := range w.listing {
		if err := w.fl.SaveRange(ctx, l, "2026-11-22", "2026-12-08", map[bjtime.Day]flow.Totals{}); err != nil {
			t.Fatal(err)
		}
	}
	fen := int64(5_000)
	if err := w.svc.SetBankAmount(ctx, dec.ID, w.account["账号 3"], "pe", &fen, nil); err != nil {
		t.Fatal(err)
	}
	_, err = w.svc.Calculate(ctx, dec.ID, nil)
	if e, _ := apperr.As(err); e == nil || e.Code != "period_not_ended" || e.Status != 409 ||
		e.Message != "这一期到 2026-12-22 结束，还有 15 天没到。" {
		t.Fatalf("%v", err)
	}
	d, err := w.svc.Detail(ctx, dec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.Unfinished != 15 || !w.check(d, "账号 3", "pe").Coverage.Complete() {
		t.Fatalf("已经过去的日子都拉全了，还剩 15 天：%d %+v", d.Unfinished, w.check(d, "账号 3", "pe"))
	}
	res, err := w.svc.CalculateWith(ctx, dec.ID, CalcOptions{AcceptIncomplete: true})
	if err != nil || res.Unfinished != 15 || res.Rows != 1 {
		t.Fatalf("确认照算：%+v, %v", res, err)
	}
}

// 详情里看得到流水齐不齐；算过之后流水又变了（补上了缺口、晚到的退款）要标出来、给出差多少钻石，但不自动重算、
// 定格的结果不动。
func TestDetailShowsCoverageAndDrift(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	gear := w.listing["账号 1/pc/齿轮工坊"]
	w.dropFlow(gear, "2026-11-10", "2026-11-21")
	d := w.detail()
	c := w.check(d, "账号 1", "pc")
	if c.Drift != nil || c.Coverage.Components != 1 || c.Coverage.Incomplete != 1 || c.Coverage.MissingDays != 12 ||
		c.Coverage.FirstMissing != "2026-11-10" || len(c.Coverage.Gaps) != 1 ||
		c.Coverage.Gaps[0].Ranges[0] != (DayRange{From: "2026-11-10", To: "2026-11-21"}) || c.Coverage.Gaps[0].ComponentName != "齿轮工坊" ||
		c.Coverage.Gaps[0].ItemID == "" || c.Coverage.Gaps[0].ItemID == w.detail().Records[0].ItemID {
		t.Fatalf("缺的那一段（作品 ID 是电脑版自己的）：%+v", c.Coverage)
	}
	for _, r := range d.Records {
		if r.ListingID == gear && (r.MissingDays != 12 || r.CoveredThrough != "2026-11-09" || r.LiveTotals != nil) {
			t.Fatalf("这一行：%+v", r)
		}
	}
	if pe := w.check(d, "账号 1", "pe"); !pe.Coverage.Complete() || pe.Coverage.Components != 2 || pe.Coverage.Gaps != nil {
		t.Fatalf("手机版拉全了：%+v", pe.Coverage)
	}

	// 确认照算，然后回补补上了缺的日子，并且 11-15 有一笔 5,000 钻的订单。
	w.setBank("账号 1", "pc", 136_224)
	if _, err := w.svc.CalculateWith(ctx, w.period.ID, CalcOptions{AcceptIncomplete: true}); err != nil {
		t.Fatal(err)
	}
	before := w.memberTotals(w.detail())
	if c := w.check(w.detail(), "账号 1", "pc"); c.Drift == nil || c.Drift.Changed() || c.Drift.DiffDiamonds != 0 {
		t.Fatalf("刚算完没有变化：%+v", c.Drift)
	}
	late := map[bjtime.Day]flow.Totals{"2026-11-15": {OrderCount: 1, GrossDiamonds: 5_000, NetDiamonds: 5_000}}
	if err := w.fl.SaveRange(ctx, gear, "2026-11-10", "2026-11-21", late); err != nil {
		t.Fatal(err)
	}
	d = w.detail()
	c = w.check(d, "账号 1", "pc")
	if c.Drift == nil || !c.Drift.Changed() || c.Drift.Components != 1 || c.Drift.DiffDiamonds != 5_000 ||
		c.Drift.LiveTotalDiamonds != 412_800+5_000 || !c.Coverage.Complete() {
		t.Fatalf("流水变了要标出来：%+v %+v", c.Drift, c.Coverage)
	}
	r := w.row(d, "账号 1", "pc")
	if r.TotalDiamonds != 412_800 || *r.DistributableFen != 136_224 || d.Status != StatusPartial {
		t.Fatalf("定格的数字不动：%+v", r)
	}
	for _, rec := range d.Records {
		if rec.ListingID == gear && (!rec.Frozen || rec.Totals.NetDiamonds != 412_800 || rec.LiveTotals == nil ||
			rec.LiveTotals.NetDiamonds != 417_800) {
			t.Fatalf("这一行定格的和现在的：%+v", rec)
		}
	}
	if after := w.memberTotals(d); after["甲"] != before["甲"] {
		t.Fatalf("不自动重算：%v → %v", before, after)
	}
}

// 拉全了的判断：在那一天结束以后写的才算。
func TestCompleteDayBoundary(t *testing.T) {
	end := bjtime.MustParse("2026-11-21").AddDays(1).Start().Unix()
	if flow.CompleteDay("2026-11-21", end-1) || !flow.CompleteDay("2026-11-21", end) || flow.CompleteDay("bad", end) {
		t.Fatal("边界")
	}
	if got := dayRanges([]bjtime.Day{"2026-11-01", "2026-11-02", "2026-11-04", "2026-11-30", "2026-12-01"}); len(got) != 3 ||
		got[0] != (DayRange{"2026-11-01", "2026-11-02"}) || got[1] != (DayRange{"2026-11-04", "2026-11-04"}) ||
		got[2] != (DayRange{"2026-11-30", "2026-12-01"}) {
		t.Fatalf("%+v", got)
	}
	p := Period{StartDay: "2026-11-22", EndDay: "2026-12-22"}
	for today, want := range map[bjtime.Day]int{"2026-11-01": 31, "2026-11-22": 31, "2026-12-22": 1, "2026-12-23": 0} {
		if got := unfinishedDays(p, today); got != want {
			t.Errorf("今天 %s：%d, want %d", today, got, want)
		}
	}
}
