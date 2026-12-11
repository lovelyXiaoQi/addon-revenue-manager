package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/flow"
)

// 账本与流水的几处修复落在账本的那几条（含审计明细）。
// 复现测试原来断言的是修之前的错误行为，这里改成断言正确的行为。2026-11 结算期是 10-23 ~ 11-21，时钟在 12-07。

// pullVanished 对已经从网易作品列表消失的 listing 按日期补拉（flow.Syncer.SyncVanished），网易回 days。
func (w *world) pullVanished(id int64, from, to bjtime.Day, days map[bjtime.Day]flow.Totals) flow.Summary {
	w.t.Helper()
	syncer := flow.NewSyncer(w.fl, w.cat, worldSource{fixedSource{days}, w.conn, from, to}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	syncer.Now = w.svc.Now
	sum, err := syncer.SyncVanished(context.Background(), flow.Filter{ListingIDs: []int64{id}}, from, to, nil)
	if err != nil {
		w.t.Fatal(err)
	}
	return sum
}

// H2：11-15 08:00 作品还在售，13:00、18:00 两份完整的作品列表里都没有它（记成消失），之前卖过；15 日没有拉全。消失那天
// 本身要拦（修之前只提醒，成员 96 分；补上那天上午的销售后应是 49 分）。普通的手动拉取选不到消失了的，补拉（SyncVanished）
// 能拉到消失那一天，补上以后照常算出 49 分。
func TestSaleOnTheVanishingDayBlocksUntilPulled(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	acct := w.account["账号 1"]
	id := w.listing["账号 1/pe/没登记的作品"]
	d := bjtime.Day("2026-11-15")
	orig := w.now
	var gear, unreg string
	if err := w.conn.QueryRow(`SELECT item_id FROM listings WHERE id = ?`, w.listing["账号 1/pe/齿轮工坊"]).Scan(&gear); err != nil {
		t.Fatal(err)
	}
	if err := w.conn.QueryRow(`SELECT item_id FROM listings WHERE id = ?`, id).Scan(&unreg); err != nil {
		t.Fatal(err)
	}
	mirror := func(hour int, ids ...string) {
		w.now = d.Start().Add(time.Duration(hour) * time.Hour)
		var items []catalog.RemoteItem
		for _, s := range ids {
			items = append(items, catalog.RemoteItem{ItemID: s, Status: "online"})
		}
		if _, err := w.cat.MirrorListings(ctx, acct, "pe", items); err != nil {
			t.Fatal(err)
		}
	}
	mirror(8, gear, unreg)
	w.dropFlow(id, string(d), string(d))
	mirror(13, gear)
	mirror(18, gear)
	w.now = orig
	w.setBank("账号 1", "pe", 100)

	c := w.check(w.detail(), "账号 1", "pe").Coverage
	if c.Incomplete != 1 || c.MissingDays != 1 || c.FirstMissing != d || c.VanishedMissingDays != 0 || len(c.Gaps) != 1 ||
		!c.Gaps[0].Blocking || !c.Gaps[0].Vanished {
		t.Fatalf("消失那天要拦：%+v", c)
	}
	_, err := w.svc.Calculate(ctx, w.period.ID, nil)
	if e, _ := apperr.As(err); e == nil || e.Code != "flow_incomplete" || !strings.Contains(e.Message, "没登记的作品 2026-11-15") {
		t.Fatalf("%v", err)
	}
	if sum := w.pull(id, d, d, nil); sum.Total != 0 {
		t.Fatalf("普通的手动拉取不拉消失了的：%+v", sum)
	}
	if sum := w.pullVanished(id, d, d, map[bjtime.Day]flow.Totals{d: {OrderCount: 1, GrossDiamonds: 1_932_400, NetDiamonds: 1_932_400}}); sum.Total != 1 ||
		sum.Succeeded != 1 {
		t.Fatalf("补拉：%+v", sum)
	}
	fixed, err := w.svc.Calculate(ctx, w.period.ID, nil)
	if err != nil || fixed.DistributableFen != 49 || fixed.CompanyFen != 51 {
		t.Fatalf("补上以后：%+v %v", fixed, err)
	}
}

// H8：看到的待确认内容是 1 个缺口、0 条争议；提交之前齿轮工坊多了一条 1,932,400 钻的争议。拿看到的那份确认照算：不算，
// 409 confirm_stale，带此刻的内容（多了那条争议、它的版本）；什么都没写。拿此刻的再确认：照算，审计里有这条争议和它的版本。
// （修之前一枚确认就盖过了新出现的争议，成员分 96 分。）
func TestConfirmationCoversOnlyWhatWasSeen(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rec := &auditCapture{}
	w.svc.Audit = rec.hook
	w.setBank("账号 1", "pe", 100)
	unreg := w.listing["账号 1/pe/没登记的作品"]
	w.dropFlow(unreg, "2026-11-06", "2026-11-06")
	shown := w.detail().Confirm
	if len(shown.Gaps) != 1 || shown.Gaps[0].ListingID != unreg || len(shown.Disputes) != 0 || shown.Empty() {
		t.Fatalf("看到的：%+v", shown)
	}
	gear := w.listing["账号 1/pe/齿轮工坊"]
	a := bjtime.Day("2026-11-01")
	w.pull(gear, a, a, nil)
	_, err := w.svc.CalculateWith(ctx, w.period.ID, CalcOptions{AcceptIncomplete: true, Confirmed: &shown})
	var stale *ConfirmStaleError
	if !errors.As(err, &stale) || codeOf(err) != "confirm_stale" || len(stale.Current.Disputes) != 1 || stale.Current.Disputes[0].Version != 1 ||
		len(stale.Current.Gaps) != 1 {
		t.Fatalf("看到的已经变了：%v %+v", err, stale)
	}
	if n := w.count(`SELECT COUNT(*) FROM period_shares`); n != 0 || len(rec.details["income.calculated"]) != 0 {
		t.Fatalf("不算、不记审计：%d", n)
	}
	now := w.detail().Confirm
	if !now.Equal(stale.Current) {
		t.Fatalf("详情里的和 409 带回的应一样：%+v %+v", now, stale.Current)
	}
	r, err := w.svc.CalculateWith(ctx, w.period.ID, CalcOptions{AcceptIncomplete: true, Confirmed: &now})
	if err != nil || r.DistributableFen != 96 || len(r.Incomplete) != 1 || len(r.Incomplete[0].Disputes) != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	if a := rec.details["income.calculated"]; len(a) != 1 || !strings.Contains(a[0], `"dispute_id":`) || !strings.Contains(a[0], `"version":1`) ||
		!strings.Contains(a[0], `"ranges":["2026-11-06~2026-11-06"]`) {
		t.Fatalf("审计：%v", a)
	}
	// 争议的候选值变了（版本变了）也是看到的不一样。
	w.exec(`UPDATE flow_disputes SET version = version + 1, new_order_count = 2`)
	if _, err := w.svc.CalculateWith(ctx, w.period.ID, CalcOptions{AcceptIncomplete: true, Confirmed: &now}); codeOf(err) != "confirm_stale" {
		t.Fatalf("候选值变了：%v", err)
	}
	// 此刻没有要确认的：带什么都照常算（和默认计算一样）。
	w.exec(`DELETE FROM flow_disputes`)
	w.saveFlow(unreg, "2026-11-06", "2026-11-06", 0)
	w.exec(`UPDATE flow_daily SET fetched_at = ? WHERE listing_id = ? AND day = ?`, w.now.Unix(), gear, string(a))
	if c := w.detail().Confirm; !c.Empty() {
		t.Fatalf("应没有要确认的：%+v", c)
	}
	if _, err := w.svc.CalculateWith(ctx, w.period.ID, CalcOptions{AcceptIncomplete: true, Confirmed: &shown}); err != nil {
		t.Fatal(err)
	}
}

// Normalize / Equal 与顺序无关；nil 和空一样。
func TestConfirmationEquality(t *testing.T) {
	a := Confirmation{Gaps: []ConfirmGap{{ListingID: 2, Ranges: []DayRange{{"2026-11-03", "2026-11-04"}, {"2026-11-01", "2026-11-01"}}}, {ListingID: 1}},
		Disputes: []ConfirmDispute{{ID: 9, Version: 2}, {ID: 3, Version: 1}}, Links: []ConfirmLink{{Batch: "b", ListingID: 1, Day: "2026-11-02"}},
		ItemLists: []ConfirmItemList{{AccountID: 2, Platform: "pe"}, {AccountID: 1, Platform: "pc"}}, Unfinished: 3}
	b := Confirmation{Gaps: []ConfirmGap{{ListingID: 1, Ranges: []DayRange{}}, {ListingID: 2, Ranges: []DayRange{{"2026-11-01", "2026-11-01"}, {"2026-11-03", "2026-11-04"}}}},
		Disputes: []ConfirmDispute{{ID: 3, Version: 1}, {ID: 9, Version: 2}}, Links: []ConfirmLink{{Batch: "b", ListingID: 1, Day: "2026-11-02"}},
		ItemLists: []ConfirmItemList{{AccountID: 1, Platform: "pc"}, {AccountID: 2, Platform: "pe"}}, Unfinished: 3}
	if !a.Equal(b) || !b.Equal(a) {
		t.Fatal("顺序不同应相等")
	}
	for _, change := range []func(c *Confirmation){
		func(c *Confirmation) { c.Disputes[0].Version++ },
		func(c *Confirmation) { c.Unfinished = 2 },
		func(c *Confirmation) { c.Gaps[1].Ranges[0].To = "2026-11-02" },
		func(c *Confirmation) { c.Links = nil },
		func(c *Confirmation) { c.ItemLists = c.ItemLists[:1] },
	} {
		c := b.Normalize()
		change(&c)
		if a.Equal(c) {
			t.Fatalf("应不相等：%+v", c)
		}
	}
	if !(Confirmation{}).Equal(Confirmation{Gaps: []ConfirmGap{}}) || !(Confirmation{}).Empty() {
		t.Fatal("nil 和空一样")
	}
}

// H7：100 钻从旧期最后一天（11-21）挪到新期第一天（11-22）。旧期已经按 11-21 有 1 单定格了 50 分；重拉时 11-21 变少成了争议
// （保留原值），11-22 多了的 1 单照常写进流水、记成关联日。修之前新期默认计算直接又分了 50 分（两期同一笔钱各算一次），旧期
// 的 drift 也看不出来。现在：新期默认计算被拦（flow_incomplete，说明里写着对应的争议在 2026-11 期 2026-11-21），详情里有
// 这个关联日；旧期的争议带着它的关联日（11-22，在 2026-12 期）。采用上游的之后两期都能算：旧期 0 分、新期 50 分。
func TestMovedOrderBlocksBothPeriodsUntilResolved(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	id := w.listing["账号 1/pe/齿轮工坊"]
	other := w.listing["账号 1/pe/没登记的作品"]
	a := w.period.EndDay
	b := a.AddDays(1)
	w.exec(`UPDATE flow_daily SET order_count = 0, gross_diamonds = 0, net_diamonds = 0 WHERE listing_id = ? AND day = '2026-11-01'`, id)
	w.exec(`UPDATE flow_daily SET gross_diamonds = 100, net_diamonds = 100 WHERE listing_id = ? AND day = '2026-11-01'`, other)
	if err := w.fl.SaveRange(ctx, id, a, b, map[bjtime.Day]flow.Totals{a: {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}}); err != nil {
		t.Fatal(err)
	}
	w.setBank("账号 1", "pe", 100)
	if r, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil || r.DistributableFen != 50 {
		t.Fatalf("旧期：%+v %v", r, err)
	}
	if sum := w.pull(id, a, b, map[bjtime.Day]flow.Totals{b: {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}}); sum.Failed != 1 {
		t.Fatalf("%+v", sum)
	}
	next, err := w.svc.CreatePeriod(ctx, 2026, 12, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.now = next.EndDay.AddDays(2).Start()
	w.completeLists()
	w.pull(id, b.AddDays(1), next.EndDay, nil)
	w.pull(other, next.StartDay, next.EndDay, map[bjtime.Day]flow.Totals{b: {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}})
	if err := w.svc.SetBankAmount(ctx, next.ID, w.account["账号 1"], "pe", p64(100), nil); err != nil {
		t.Fatal(err)
	}

	_, err = w.svc.Calculate(ctx, next.ID, nil)
	e, _ := apperr.As(err)
	if e == nil || e.Code != "flow_incomplete" || !strings.HasPrefix(e.Message, "有没裁决的流水争议的关联日：") ||
		!strings.Contains(e.Message, "齿轮工坊 2026-11-22 多 1 单，对应的争议在 2026-11 期 2026-11-21") {
		t.Fatalf("新期默认计算要拦：%v", err)
	}
	nd, err := w.svc.Detail(ctx, next.ID)
	if err != nil {
		t.Fatal(err)
	}
	nc := w.check(nd, "账号 1", "pe").Coverage
	if len(nc.Links) != 1 || nc.Links[0].Day != b || nc.Links[0].ListingID != id || nc.Links[0].Period != "2026-12" ||
		len(nc.Links[0].Disputes) != 1 || nc.Links[0].Disputes[0].Day != a || nc.Links[0].Disputes[0].Period != "2026-11" ||
		nc.Links[0].Disputes[0].Version != 1 || nc.Links[0].Disputes[0].ID == 0 || len(nc.Disputes) != 0 ||
		nc.Incomplete != 0 || listingCheck(nd, id).Linked != 1 || len(nd.Confirm.Links) != 1 {
		t.Fatalf("新期的关联日：%+v", nc)
	}
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); codeOf(err) != "flow_incomplete" {
		t.Fatalf("旧期重算要拦：%v", err)
	}
	oc := w.check(w.detail(), "账号 1", "pe")
	if oc.Drift.Changed() || len(oc.Coverage.Disputes) != 1 || len(oc.Coverage.Disputes[0].LinkedDays) != 1 ||
		oc.Coverage.Disputes[0].LinkedDays[0].Day != b || oc.Coverage.Disputes[0].LinkedDays[0].Period != "2026-12" {
		t.Fatalf("旧期的争议带着关联日：%+v", oc)
	}
	if _, err := w.fl.ResolveDisputes(ctx, flow.DisputeSelection{ListingID: id, From: a, To: a}, flow.ResolveAccept, nil); err != nil {
		t.Fatal(err)
	}
	fixed, err := w.svc.Calculate(ctx, w.period.ID, nil)
	if err != nil || fixed.DistributableFen != 0 {
		t.Fatalf("旧期采用更正后：%+v %v", fixed, err)
	}
	r, err := w.svc.Calculate(ctx, next.ID, nil)
	if err != nil || r.DistributableFen != 50 {
		t.Fatalf("新期：%+v %v", r, err)
	}
}

// 确认照算的审计完整保存缺口和争议（修之前只留 20 件、每件 10 段、50 条争议）：21 件、每件 11 段、51 条争议、12 个关联日都在。
func TestConfirmedAuditKeepsEveryItem(t *testing.T) {
	var cov Coverage
	for i := 1; i <= 21; i++ {
		g := ListingGap{ComponentID: int64(i), ItemID: fmt.Sprint(i), Blocking: true, MissingDays: 11}
		for j := 0; j < 11; j++ {
			d := bjtime.Day("2026-10-23").AddDays(j * 2)
			g.Ranges = append(g.Ranges, DayRange{d, d})
		}
		cov.Gaps = append(cov.Gaps, g)
		cov.MissingDays += 11
		cov.Incomplete++
	}
	for i := 1; i <= 51; i++ {
		cov.Disputes = append(cov.Disputes, DisputeGap{ID: int64(i), Version: 2})
	}
	for i := 1; i <= 12; i++ {
		cov.Links = append(cov.Links, LinkGap{MovedDay: MovedDay{Batch: "b", Day: bjtime.Day("2026-11-01").AddDays(i)},
			Disputes: []DisputeDay{{Day: "2026-10-31", Period: "2026-11"}}})
	}
	v := coverageDetail([]RowCoverage{{AccountID: 1, Platform: "pe", Coverage: cov}}, false)[0]
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Items []struct {
			Ranges []string `json:"ranges"`
		} `json:"items"`
		Disputes []struct {
			Version int64 `json:"version"`
		} `json:"disputes"`
		Links []struct {
			DisputeDays []string `json:"dispute_days"`
		} `json:"links"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 21 || len(got.Items[20].Ranges) != 11 || len(got.Disputes) != 51 || got.Disputes[50].Version != 2 ||
		len(got.Links) != 12 || len(got.Links[0].DisputeDays) != 1 {
		t.Fatalf("审计明细：%s", raw)
	}
}

// 评审 ChronicOverride：停用的账号、已经消失又卖过的作品——补拉（停用的账号不拉）选中 0 件，缺口和作品列表都要确认；
// 照着详情给的待确认内容确认，连续两次都能算。
func TestDisabledVanishedSoldCanStillBeConfirmed(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.setBank("账号 1", "pe", 100)
	id := w.listing["账号 1/pe/齿轮工坊"]
	w.exec(`DELETE FROM item_list_checks WHERE account_id = ? AND platform = 'pe'`, w.account["账号 1"])
	w.exec(`UPDATE netease_accounts SET is_active = 0 WHERE id = ?`, w.account["账号 1"])
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); codeOf(err) != "item_list_unverified" {
		t.Fatal(err)
	}
	w.dropFlow(id, "2026-11-02", "2026-11-02")
	w.exec(`UPDATE listings SET missing_since = ? WHERE id = ?`, bjtime.Day("2026-11-05").Start().Unix(), id)
	if sum := w.pullVanished(id, "2026-11-02", "2026-11-02", nil); sum.Total != 0 {
		t.Fatalf("停用的账号不拉：%+v", sum)
	}
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); codeOf(err) != "flow_incomplete" {
		t.Fatal(err)
	}
	for range 2 {
		seen := w.detail().Confirm
		if len(seen.Gaps) != 1 || len(seen.ItemLists) != 1 {
			t.Fatalf("待确认：%+v", seen)
		}
		r, err := w.svc.CalculateWith(ctx, w.period.ID, CalcOptions{AcceptIncomplete: true, Confirmed: &seen})
		if err != nil || len(r.ItemListUnverified) != 1 || len(r.Incomplete) != 1 {
			t.Fatal(r, err)
		}
	}
}

// 评审 CatalogueCrossesMidnight：期末 23:59:59 开始取、00:00:01 才拿到的电脑版作品列表，按开始取的时刻算，不是这一期结束之后
// 的列表（修之前当成期后的完整列表放行，成员直接分走 100 分）：计算要确认（item_list_unverified）。
func TestListFetchedAcrossMidnightIsNotAfterTheEnd(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	acct := w.account["账号 1"]
	w.setBank("账号 1", "pc", 100)
	w.exec(`DELETE FROM item_list_checks WHERE account_id = ?`, acct)
	cutoff := w.period.EndDay.AddDays(1).Start()
	w.now = cutoff.Add(-time.Second)
	var pc string
	if err := w.conn.QueryRow(`SELECT item_id FROM listings WHERE account_id = ? AND platform = 'pc'`, acct).Scan(&pc); err != nil {
		t.Fatal(err)
	}
	s := flow.NewSyncer(w.fl, w.cat, midnightList{w: w, pc: pc}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.Now = w.svc.Now
	if _, err := s.RefreshListings(ctx, acct, nil); err != nil {
		t.Fatal(err)
	}
	got := w.check(w.detail(), "账号 1", "pc")
	if got.ItemListAfterEnd || got.ItemListAt != cutoff.Unix()-1 {
		t.Fatalf("%+v", got)
	}
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); codeOf(err) != "item_list_unverified" {
		t.Fatal(err)
	}
}

// midnightList：手机版的列表马上给；电脑版的列表在开始取以后 2 秒（跨过零点）才给。
type midnightList struct {
	fixedSource
	w  *world
	pc string
}

func (m midnightList) ListItems(_ context.Context, _ int64, p string) (flow.ItemList, error) {
	if p == "pe" {
		return flow.ItemList{Complete: true}, nil
	}
	m.w.now = m.w.now.Add(2 * time.Second)
	return flow.ItemList{Complete: true, Items: []catalog.RemoteItem{{ItemID: m.pc, Status: "online"}}}, nil
}

// 评审 SkippedRecalc（证实没问题的那一条，留作回归）：65 次随机的跳过拉取、消失、金额组合，每次重算都对上独立的整数公式，
// 成员合计 + 公账 = 1,000 分，算后变动照常标出、重算后清掉。
func TestRandomSkipsAndRecalculationsAddUp(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	id := w.listing["账号 1/pe/齿轮工坊"]
	other := w.listing["账号 1/pe/没登记的作品"]
	rng := rand.New(rand.NewSource(77))
	w.setBank("账号 1", "pe", 1000)
	for i := range 65 {
		net := int64(rng.Intn(10000) + 1)
		ung := int64(rng.Intn(10000) + 1)
		for l, n := range map[int64]int64{id: net, other: ung} {
			w.exec(`UPDATE flow_daily SET net_diamonds = ?, gross_diamonds = ? WHERE listing_id = ? AND day = '2026-11-01'`, n, n, l)
			w.exec(`UPDATE listings SET skip_sync = ?, missing_since = ? WHERE id = ?`, rng.Intn(2), []any{nil, w.now.Unix()}[rng.Intn(2)], l)
		}
		if i > 0 && !w.check(w.detail(), "账号 1", "pe").Drift.Changed() {
			t.Fatal("算后流水变了要标出")
		}
		seen := w.detail().Confirm
		r, err := w.svc.CalculateWith(ctx, w.period.ID, CalcOptions{AcceptIncomplete: true, Confirmed: &seen})
		if err != nil {
			t.Fatal(err)
		}
		want := (2000*net + net + ung) / (2 * (net + ung))
		row := w.row(w.detail(), "账号 1", "pe")
		var actual int64
		for _, v := range w.memberTotals(w.detail()) {
			actual += v
		}
		if actual != want || r.CompanyFen != 1000-want || row.TotalDiamonds != net+ung || row.RegisteredDiamonds != net ||
			w.check(w.detail(), "账号 1", "pe").Drift.Changed() {
			t.Fatalf("第 %d 次：应 %d，得 %d/%d", i, want, actual, r.CompanyFen)
		}
	}
}

// 评审 BothSidesOfDispute（回归）：10-29 缺、11-01 争议、11-05 缺：最早缺 10-29、连续拉全到 10-28、缺 2 天、争议 1 天；补上
// 10-29 后最早缺 11-05、连续拉全到 11-04。
func TestGapsOnBothSidesOfADispute(t *testing.T) {
	w := newWorld(t)
	id := w.listing["账号 1/pe/齿轮工坊"]
	d := bjtime.Day("2026-11-01")
	w.pull(id, d, d, nil)
	w.dropFlow(id, "2026-10-29", "2026-10-29")
	w.dropFlow(id, "2026-11-05", "2026-11-05")
	c := w.check(w.detail(), "账号 1", "pe").Coverage
	l := listingCheck(w.detail(), id)
	if c.MissingDays != 2 || c.FirstMissing != "2026-10-29" || len(c.Disputes) != 1 || l.CoveredThrough != "2026-10-28" {
		t.Fatal(c, l)
	}
	w.pull(id, "2026-10-29", "2026-10-29", nil)
	l = listingCheck(w.detail(), id)
	c = w.check(w.detail(), "账号 1", "pe").Coverage
	if l.CoveredThrough != "2026-11-04" || c.FirstMissing != "2026-11-05" || c.MissingDays != 1 {
		t.Fatal(c, l)
	}
}

// 评审 ConcurrentRequest（回归）：24 个并发的同号同内容请求只记一笔；内容任一项不同是 request_id_conflict；删除后重发是
// payment_deleted。
func TestConcurrentPaymentRequestsRecordOnce(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	in := PaymentInput{MemberID: w.member["甲"], AmountFen: 100, PaymentDate: "2026-11-01", RequestID: "once", Notes: "  检查  "}
	type result struct {
		p   *Payment
		err error
	}
	done := make(chan result, 24)
	start := make(chan struct{})
	for range 24 {
		go func() { <-start; p, e := w.svc.CreatePayment(ctx, in, nil); done <- result{p, e} }()
	}
	close(start)
	var id int64
	for range 24 {
		v := <-done
		if v.err != nil || id != 0 && v.p.ID != id {
			t.Fatal(v)
		}
		id = v.p.ID
	}
	if n := w.count(`SELECT (SELECT COUNT(*) FROM payments) * 10 + (SELECT COUNT(*) FROM payment_requests)`); n != 11 {
		t.Fatalf("一笔、一条请求记录：%d", n)
	}
	in.Notes = "检查"
	if p, err := w.svc.CreatePayment(ctx, in, nil); err != nil || p.ID != id {
		t.Fatal(p, err)
	}
	for k := range 5 {
		v := in
		switch k {
		case 0:
			v.MemberID++
		case 1:
			v.PostTaxFen = p64(0)
		case 2:
			v.AmountFen++
		case 3:
			v.PaymentDate = v.PaymentDate.AddDays(1)
		case 4:
			v.Notes = "另"
		}
		if _, err := w.svc.CreatePayment(ctx, v, nil); codeOf(err) != "request_id_conflict" {
			t.Fatal(k, err)
		}
	}
	if _, err := w.svc.DeletePayment(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.CreatePayment(ctx, in, nil); codeOf(err) != "payment_deleted" {
		t.Fatal(err)
	}
}

// 评审 PaymentListSnapshot（回归）：同一个 Reader 里列表和合计读自同一个时刻，中途提交的打款要新读才看得到。
func TestPaymentListAndSumShareOneSnapshot(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	in := PaymentInput{MemberID: w.member["甲"], PaymentDate: "2026-11-01", AmountFen: 100}
	if _, err := w.svc.CreatePayment(ctx, in, nil); err != nil {
		t.Fatal(err)
	}
	err := w.svc.Read(ctx, func(r *Reader) error {
		page, n, err := r.ListPayments(ctx, PaymentFilter{})
		if err != nil {
			return err
		}
		in.AmountFen = 60
		if _, err := w.svc.CreatePayment(ctx, in, nil); err != nil {
			return err
		}
		sum, err := r.SumPayments(ctx, PaymentFilter{})
		if err != nil {
			return err
		}
		if len(page) != 1 || n != 1 || sum.Count != 1 || sum.AmountFen != 100 {
			t.Fatal(page, n, sum)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if sum, err := w.svc.SumPayments(ctx, PaymentFilter{}); err != nil || sum.Count != 2 || sum.AmountFen != 160 {
		t.Fatal(sum, err)
	}
}

// 评审 V2ToV5（回归，升到最新）：带数据的 0002 库连升两次到最新，完整性、外键都对，库头带上应用标识；升级前就有的请求编号
// 仍指向原来那一笔，升级前删掉的那一笔的编号重放时新记一笔。
func TestUpgradeFromVersion2KeepsPaymentRequests(t *testing.T) {
	ctx := context.Background()
	conn, err := db.Open(filepath.Join(t.TempDir(), "synthetic.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err = db.MigrateTo(ctx, conn, 2); err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Exec(`INSERT INTO members (id, name, created_at, updated_at) VALUES (1, 'A', 1, 1);
		INSERT INTO payments (id, member_id, amount_fen, payment_date, request_id, created_at)
		VALUES (8, 1, 100, '2026-11-01', 'deleted-on-v2', 1), (9, 1, 45, '2026-11-01', 'live-on-v2', 1);
		DELETE FROM payments WHERE id = 8;`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = db.Migrate(ctx, conn); err != nil {
			t.Fatal(err)
		}
	}
	latest, _ := db.LatestVersion()
	var ver, fk int
	var chk string
	if err = conn.QueryRow(`PRAGMA user_version`).Scan(&ver); err != nil || ver != latest {
		t.Fatal(ver, err)
	}
	if id, err := db.ApplicationIDOf(ctx, conn); err != nil || id != db.ApplicationID {
		t.Fatal(id, err)
	}
	if err = conn.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&fk); err != nil || fk != 0 {
		t.Fatal(fk, err)
	}
	if err = conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatal(chk, err)
	}
	s := NewService(conn, nil, nil)
	s.Now = func() time.Time { return bjtime.Day("2026-11-30").Start() }
	in := PaymentInput{MemberID: 1, AmountFen: 45, PaymentDate: "2026-11-01", RequestID: "live-on-v2"}
	if p, err := s.CreatePayment(ctx, in, nil); err != nil || p.ID != 9 {
		t.Fatal(p, err)
	}
	in.RequestID, in.AmountFen = "deleted-on-v2", 100
	if p, err := s.CreatePayment(ctx, in, nil); err != nil || p.ID <= 9 {
		t.Fatal(p, err)
	}
}

// count 是一条返回一个整数的查询。
func (w *world) count(q string, args ...any) int64 {
	w.t.Helper()
	var n int64
	if err := w.conn.QueryRow(q, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}
