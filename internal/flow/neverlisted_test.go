package flow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"arris/internal/catalog"
)

// 这个文件测"从未上架的不拉流水、不算缺口、不报失败"，以及上架以后从上架那天起拉。

// pulledItems 是这批调用里拉过的作品 ID（"账号/平台/作品 from~to" 里的作品），按调用的先后。
func pulledItems(calls []string) []string {
	var out []string
	for _, c := range calls {
		head, _, _ := strings.Cut(c, " ")
		out = append(out, head[strings.LastIndexByte(head, '/')+1:])
	}
	return out
}

// 从未上架的（没有上架时间、状态不是 online）定时不拉、手动也不拉；手动拉一个从未上架的组件，结果是"没有要拉的"，
// 不是失败。状态是 online 的，没有上架时间也照常拉（同前端的判断）。
// （修之前它们照样拉，网易回答出错，攒成"拉取连续失败"。）
func TestNeverListedIsNotPulled(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	fx.listing(acct, "pe", "1")
	key := fmt.Sprintf("%d/pe", acct)
	fx.source.items[key] = append(fx.source.items[key],
		catalog.RemoteItem{ItemID: "2", Name: "待提交", Status: "init"},
		catalog.RemoteItem{ItemID: "3", Name: "审核中", Status: "reviewing", OnlineTime: "   "},
		catalog.RemoteItem{ItemID: "4", Name: "只有状态", Status: "online"},
	)
	fx.mirror(acct, "pe")
	for _, item := range []string{"2", "3"} {
		fx.source.errs[key+"/"+item] = errors.New("网易：作品未上架")
	}

	fx.at("2026-12-08", 10, 0)
	if got := pulledItems(fx.source.takeCalls()); fmt.Sprint(got) != "[1 4]" {
		t.Fatalf("定时拉取：%v", got)
	}
	never := fx.listingOf(acct, "pe", "2")
	if st := fx.state(never); st != (State{ListingID: 0}) {
		t.Fatalf("从未上架的没有拉取状态：%+v", st)
	}

	sum, err := fx.syncer.SyncNow(ctx, Filter{ComponentID: fx.component(never)}, "", "", nil)
	if err != nil || sum.Total != 0 || sum.Failed != 0 || len(sum.Errors) != 0 || len(sum.RunIDs) != 0 {
		t.Fatalf("手动拉从未上架的组件：%+v, %v", sum, err)
	}
	sum, err = fx.syncer.SyncNow(ctx, Filter{AccountID: acct}, "2026-12-07", "2026-12-08", nil)
	if err != nil || sum.Total != 2 || sum.Succeeded != 2 || sum.Failed != 0 {
		t.Fatalf("手动拉整个账号：%+v, %v", sum, err)
	}
	if got := pulledItems(fx.source.takeCalls()); fmt.Sprint(got) != "[1 4]" {
		t.Fatalf("手动拉取：%v", got)
	}
}

// listingOf 返回某账号某平台上作品 itemID 的 listing ID。
func (fx *fixture) listingOf(accountID int64, platform, itemID string) int64 {
	fx.t.Helper()
	var id int64
	if err := fx.conn.QueryRow(`SELECT id FROM listings WHERE account_id = ? AND platform = ? AND item_id = ?`,
		accountID, platform, itemID).Scan(&id); err != nil {
		fx.t.Fatal(err)
	}
	return id
}

// 从未上架的以前攒下的失败（连续失败次数、最近的错误、下次到期）每一轮清掉，拉取计划停了也清；最近尝试、成功的时间和
// 拉过的范围是历史，不动。上过架的失败照旧。（修之前它们一直挂着"连续失败 N 次"。）
func TestNeverListedFailuresAreCleared(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	listed := fx.listing(acct, "pe", "1")
	key := fmt.Sprintf("%d/pe", acct)
	fx.source.items[key] = append(fx.source.items[key], catalog.RemoteItem{ItemID: "2", Name: "待提交", Status: "init"})
	fx.mirror(acct, "pe")
	never := fx.listingOf(acct, "pe", "2")
	for _, id := range []int64{listed, never} {
		if _, err := fx.conn.Exec(`INSERT INTO sync_state (listing_id, last_attempt_at, last_success_at, last_error, failures, next_due_at,
			synced_from_day, synced_to_day) VALUES (?, 1000, 900, '网易：作品未上架', 3, 9999999999, '2026-11-01', '2026-11-02')`, id); err != nil {
			t.Fatal(err)
		}
	}
	st := DefaultSettings()
	st.Enabled = false
	if err := fx.store.SaveSettings(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	fx.runDue()
	want := State{ListingID: never, LastAttemptAt: 1000, LastSuccessAt: 900, SyncedFrom: "2026-11-01", SyncedTo: "2026-11-02"}
	if got := fx.state(never); got != want {
		t.Fatalf("从未上架的：%+v", got)
	}
	if got := fx.state(listed); got.Failures != 3 || got.LastError == "" || got.NextDueAt != 9999999999 {
		t.Fatalf("上过架的失败照旧：%+v", got)
	}
}

// 一上架就自动恢复：下一轮刷新作品列表后照常拉，并且从最后一次确认它还没上架的那天（12-03 那一轮刷新列表时）补起，
// 不从结算期、补缺口范围的第一天算出一串永远是空的缺口；最近 62 天的覆盖也从那天算。网易说的上架日（12-05）不用：
// 它会被覆盖，确认没上架的那天之后、它说的上架日之前的日子照拉。（修之前上架后第一轮从 62 天前拉起，上架之前的日子
// 都算缺；第四轮按网易的上架日起拉，第五轮改成按确认没上架的那天。）
func TestListedLaterPullsFromListingDay(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("账号 1", "ok")
	fx.listing(acct, "pe", "1")
	key := fmt.Sprintf("%d/pe", acct)
	fx.source.items[key] = append(fx.source.items[key], catalog.RemoteItem{ItemID: "2", Name: "新作品", Status: "accept"})
	fx.now = bj("2026-12-01", 10, 0)
	fx.mirror(acct, "pe")
	fx.source.errs[key+"/2"] = errors.New("网易：作品未上架")
	l := fx.listingOf(acct, "pe", "2")

	fx.at("2026-12-03", 10, 0)
	if got := pulledItems(fx.source.takeCalls()); fmt.Sprint(got) != "[1]" {
		t.Fatalf("还没上架：%v", got)
	}

	// 12-05 上架（审核通过后手动上架）。12-07 凌晨这一轮先刷新作品列表，然后从 12-03 拉起。
	fx.source.items[key][1] = catalog.RemoteItem{ItemID: "2", Name: "新作品", Status: "online", OnlineTime: "2026-12-05 09:30:00"}
	delete(fx.source.errs, key+"/2")
	fx.everyDay(acct, "pe", "2", "2026-12-05", "2026-12-31")
	fx.at("2026-12-07", 2, 0)
	calls := fx.source.takeCalls()
	if !strings.Contains(fmt.Sprint(calls), fmt.Sprintf("%d/pe/2 2026-12-03~2026-12-07", acct)) {
		t.Fatalf("上架后第一轮：%v", calls)
	}
	if st := fx.state(l); st.Failures != 0 || st.SyncedFrom != "2026-12-03" {
		t.Fatalf("拉取状态：%+v", st)
	}
	if got := fx.coverageOf("2026-12-07", l)[l]; got != (Coverage{CoveredThrough: "2026-12-07"}) {
		t.Fatalf("最近 62 天：上架之前的不算缺：%+v", got)
	}
	// 之后平时只拉昨天和今天；回补也从那天起。
	fx.at("2026-12-07", 2, 31)
	if got := fx.source.takeCalls(); fmt.Sprint(got) != fmt.Sprintf("[%d/pe/1 2026-12-06~2026-12-07 %d/pe/2 2026-12-06~2026-12-07]", acct, acct) {
		t.Fatalf("平时：%v", got)
	}
	fx.at("2026-12-07", 5, 0)
	if got := fx.source.takeCalls(); !strings.Contains(fmt.Sprint(got), fmt.Sprintf("%d/pe/2 2026-12-03~2026-12-07", acct)) {
		t.Fatalf("回补：%v", got)
	}
}

// 第一次见到就已经上架的（哪怕上架时间写在将来）：没有下限，整段照常拉——上架的历史只信亲眼看见的，网易给的上架时间
// 不能拿来说"那之前没有销售"。（第三轮时按上架时间跳过它，第四轮改掉：评审对照表的"上架时间是 2099 年"一行。）
func TestFutureOnlineTimeIsNotABound(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("账号 1", "ok")
	key := fmt.Sprintf("%d/pe", acct)
	fx.source.items[key] = []catalog.RemoteItem{{ItemID: "1", Name: "定时上架", Status: "online", OnlineTime: "2099-12-01 20:00:00"}}
	fx.mirror(acct, "pe")
	fx.at("2026-12-08", 10, 0)
	if calls := fx.source.takeCalls(); fmt.Sprint(calls) != fmt.Sprintf("[%d/pe/1 2026-10-08~2026-12-08]", acct) {
		t.Fatalf("整段照常拉：%v", calls)
	}
}

// 下限只给亲眼看见过从未上架变成上架的：定格成最后一次确认它还没上架的那一天，网易给的上架时间（不论写的是哪天、
// 认不认得出来）不参与；之前有过订单的不信；第一次见到就已经上架的没有下限；早于 after 的不用看；从未上架的单独
// 标出来。下限定格以后，下架清空上架时间、再上架换了上架时间都不改它。（第四轮时 2 号的下限取网易说的 12-05，下架
// 清空时间之后变成看见上架的 12-06：往后挪了，12-04 的销售会漏掉。）
func TestListingStarts(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	key := fmt.Sprintf("%d/pe", acct)
	never := func(id string) catalog.RemoteItem { return catalog.RemoteItem{ItemID: id, Status: "reviewing"} }
	fx.source.items[key] = []catalog.RemoteItem{never("1"), never("2"), never("3"), never("5"), never("6"),
		{ItemID: "4", Status: "online", OnlineTime: "2026-12-05 10:00:00"}} // 第一次见到就上架了
	fx.now = bj("2026-12-04", 10, 0)
	fx.mirror(acct, "pe")
	ids := map[string]int64{}
	var all []int64
	for _, it := range []string{"1", "2", "3", "4", "5", "6"} {
		ids[it] = fx.listingOf(acct, "pe", it)
		all = append(all, ids[it])
	}
	if err := fx.store.SaveRange(ctx, ids["2"], "2026-11-20", "2026-11-21", nil); err != nil { // 只有拉过的 0
		t.Fatal(err)
	}
	// 12-06 看见它们上架：1 说 12-05 上架；2 说 12-05；3 的格式认不出来；6 说 2099 年（不信，用看见的那天）。
	fx.now = bj("2026-12-06", 10, 0)
	fx.source.items[key] = []catalog.RemoteItem{
		{ItemID: "1", Status: "online", OnlineTime: "2026-12-05 10:00:00"},
		{ItemID: "2", Status: "online", OnlineTime: "1796428800"}, // 秒：北京 2026-12-05 08:00
		{ItemID: "3", Status: "online", OnlineTime: "明天"},
		{ItemID: "4", Status: "online", OnlineTime: "2026-12-05 10:00:00"},
		never("5"),
		{ItemID: "6", Status: "online", OnlineTime: "2099-12-01"},
	}
	fx.mirror(acct, "pe")
	// 1 在上架之前有过订单（不该发生；万一有就不信下限）。
	if _, err := fx.conn.Exec(`INSERT INTO flow_daily (listing_id, day, order_count, gross_diamonds, net_diamonds, fetched_at)
		VALUES (?, '2026-11-20', 1, 100, 100, 1)`, ids["1"]); err != nil {
		t.Fatal(err)
	}
	got, err := ListingStarts(ctx, fx.conn, all, "2026-10-01")
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]ListingStart{ids["2"]: {From: "2026-12-04"}, ids["3"]: {From: "2026-12-04"}, ids["5"]: {NeverListed: true},
		ids["6"]: {From: "2026-12-04"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	// 下限正好在 after 之前或当天：不影响 after 以后的日子，不在结果里。
	if got, _ := ListingStarts(ctx, fx.conn, []int64{ids["2"]}, "2026-12-04"); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	// 12-08 下架、上架时间清空；12-09 再上架、上架时间变成 12-09：下限不动。5 号 12-08 还没上架，确认的日子往后走。
	fx.now = bj("2026-12-08", 10, 0)
	fx.source.items[key] = []catalog.RemoteItem{{ItemID: "2", Status: "init"}, never("5")}
	fx.mirror(acct, "pe")
	fx.now = bj("2026-12-09", 10, 0)
	fx.source.items[key] = []catalog.RemoteItem{{ItemID: "2", Status: "online", OnlineTime: "2026-12-09 09:00:00"}}
	fx.mirror(acct, "pe")
	if got, _ := ListingStarts(ctx, fx.conn, []int64{ids["2"]}, "2026-10-01"); fmt.Sprint(got) != fmt.Sprint(map[int64]ListingStart{ids["2"]: {From: "2026-12-04"}}) {
		t.Fatalf("定格以后不改：%v", got)
	}
	if l, err := fx.cat.GetListing(ctx, ids["5"]); err != nil || l.UnlistedSeenDay != "2026-12-08" || l.ListedFrom != "" {
		t.Fatalf("5 号：%+v %v", l, err)
	}
}

// 最近 62 天的覆盖：从未上架的不拉也不缺（零值）。（修之前从未上架的算缺 61 天。）
func TestRecentCoverageOfNeverListed(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("账号 1", "ok")
	key := fmt.Sprintf("%d/pe", acct)
	fx.source.items[key] = []catalog.RemoteItem{{ItemID: "1", Status: "init"}}
	fx.mirror(acct, "pe")
	l := fx.listingOf(acct, "pe", "1")
	if got := fx.coverageOf("2026-12-07", l)[l]; got != (Coverage{}) {
		t.Fatalf("%+v", got)
	}
}

// 看见上架之后时钟往回拨（看见的那天晚于今天）：照常拉今天，不倒过来拉，也不报错。
func TestSeenDayAfterTodayPullsToday(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("账号 1", "ok")
	key := fmt.Sprintf("%d/pe", acct)
	fx.source.items[key] = []catalog.RemoteItem{{ItemID: "1", Name: "新作品", Status: "reviewing"}}
	fx.now = bj("2026-12-07", 10, 0)
	fx.mirror(acct, "pe")
	fx.now = bj("2026-12-08", 10, 0)
	fx.source.items[key] = []catalog.RemoteItem{{ItemID: "1", Name: "新作品", Status: "online", OnlineTime: "2026-12-08 09:00:00"}}
	fx.mirror(acct, "pe")
	sum := fx.at("2026-12-06", 10, 0)
	if calls := fx.source.takeCalls(); fmt.Sprint(calls) != fmt.Sprintf("[%d/pe/1 2026-12-06~2026-12-06]", acct) {
		t.Fatalf("只拉今天：%v", calls)
	}
	if sum.Failed != 0 || len(sum.Errors) != 0 {
		t.Fatalf("%+v", sum)
	}
}
