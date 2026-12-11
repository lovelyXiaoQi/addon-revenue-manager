package flow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
)

// 流水的几处边界情况（重拉变少、并发保存、零点的快照、两次完整列表才算消失），和"卖过的不按从未上架处理"的保险。

// dayRow 读 listing 在 day 那一行的订单数、净钻石和取数时刻。
func (fx *fixture) dayRow(listing int64, day bjtime.Day) (orders, net, at int64) {
	fx.t.Helper()
	if err := fx.conn.QueryRow(`SELECT order_count, net_diamonds, fetched_at FROM flow_daily WHERE listing_id = ? AND day = ?`,
		listing, string(day)).Scan(&orders, &net, &at); err != nil {
		fx.t.Fatal(err)
	}
	return orders, net, at
}

// H4：库里三天是 1、0、1 单（10、0、90 钻），重拉时网易只回了第一天：第三天保留 90 钻、算没拉全、记成失败并说明是哪天；
// 别的日子照常存。原来就没有订单的日子可以存 0；退款不减少订单数，照常覆盖。
// （修之前第三天被写成 0，还算拉全了。）
func TestShrunkDaysKeepOldFlows(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	a, b := bjtime.Day("2026-11-01"), bjtime.Day("2026-11-03")
	now := fx.now.Unix()
	days := map[bjtime.Day]Totals{a: {OrderCount: 1, GrossDiamonds: 10, NetDiamonds: 10}, b: {OrderCount: 1, GrossDiamonds: 90, NetDiamonds: 90}}
	if err := fx.store.saveFetched(ctx, id, a, b, days, now); err != nil {
		t.Fatal(err)
	}
	later := map[bjtime.Day]Totals{a: {OrderCount: 1, GrossDiamonds: 10, RefundCount: 1, RefundDiamonds: 10}}
	err := fx.store.saveFetched(ctx, id, a, b, later, now+60)
	var disputed *DisputeError
	if !errors.As(err, &disputed) || len(disputed.Days) != 1 || disputed.Days[0].Day != b || disputed.Days[0].Kind != DisputeShrunk ||
		err.Error() != "2026-11-03 库里 1 单、上游 0 单，已记为待核对" {
		t.Fatalf("%v", err)
	}
	if orders, net, at := fx.dayRow(id, b); orders != 1 || net != 90 || CompleteDay(b, at) {
		t.Fatalf("第三天：%d 单 %d 钻 %d", orders, net, at)
	}
	if orders, net, at := fx.dayRow(id, a); orders != 1 || net != 0 || at != now+60 {
		t.Fatalf("退款照常覆盖：%d 单 %d 钻 %d", orders, net, at)
	}
	if _, net, at := fx.dayRow(id, "2026-11-02"); net != 0 || at != now+60 {
		t.Fatalf("原来就是 0 的日子照常存：%d %d", net, at)
	}
	// 再拉回完整的：照常覆盖，算拉全。
	if err := fx.store.saveFetched(ctx, id, a, b, days, now+120); err != nil {
		t.Fatal(err)
	}
	if orders, net, at := fx.dayRow(id, b); orders != 1 || net != 90 || !CompleteDay(b, at) {
		t.Fatalf("补回来：%d %d %d", orders, net, at)
	}
}

// H4 的并发：同一个"组件 × 平台"同时有拿全了的和只拿到一部分的两种回复在存（定时拉取和人发起的拉取），无论先后，
// 库里那一天都不会变少；只拿到一部分的那些都报失败。（修之前谁最后写谁算，常常剩下少的那份。）
func TestConcurrentSavesNeverLoseOrders(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	d := bjtime.Day("2026-11-01")
	full := map[bjtime.Day]Totals{d: {OrderCount: 5, GrossDiamonds: 500, NetDiamonds: 500}}
	part := map[bjtime.Day]Totals{d: {OrderCount: 3, GrossDiamonds: 300, NetDiamonds: 300}}
	if err := fx.store.saveFetched(ctx, id, d, d, full, fx.now.Unix()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var shrunk, other int
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			days := full
			if i%2 == 1 {
				days = part
			}
			err := fx.store.saveFetched(ctx, id, d, d, days, fx.now.Unix())
			var s *DisputeError
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.As(err, &s):
				shrunk++
			case err != nil:
				other++
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if orders, net, _ := fx.dayRow(id, d); orders != 5 || net != 500 || shrunk != 20 || other != 0 {
		t.Fatalf("%d 单 %d 钻；%d 次报少了，%d 次别的错", orders, net, shrunk, other)
	}
}

// H4：调度器里重拉时订单少了，这一个"组件 × 平台"记成失败、写清是哪几天；下次网易回全了，照常成功、补上。
func TestShrunkPullIsRecordedAsFailure(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("A", "ok")
	l := fx.listing(acct, "pe", "1")
	fx.everyDay(acct, "pe", "1", "2026-09-01", "2026-12-31")
	fx.at("2026-12-07", 10, 0)
	key := fmt.Sprintf("%d/pe/1", acct)
	fx.source.mu.Lock()
	delete(fx.source.data[key], "2026-11-20") // 第二天回补时，网易少给了 11-20 那一单
	fx.source.mu.Unlock()
	fx.at("2026-12-08", 5, 0)
	if st := fx.state(l); st.Failures != 1 || !strings.Contains(st.LastError, "2026-11-20 库里 1 单、上游 0 单") {
		t.Fatalf("%+v", st)
	}
	if missing := fx.incompleteDays(l, "2026-11-19", "2026-11-21"); fmt.Sprint(missing) != "[2026-11-20]" {
		t.Fatalf("没拉全的：%v", missing)
	}
	if fx.netOf(l, "2026-11-20", "2026-11-20") != 100 || fx.netOf(l, "2026-12-07", "2026-12-07") != 100 {
		t.Fatal("少了的那天保留原来的，别的日子照常存")
	}
	fx.everyDay(acct, "pe", "1", "2026-09-01", "2026-12-31")
	fx.at("2026-12-09", 5, 0)
	if st := fx.state(l); st.Failures != 0 {
		t.Fatalf("%+v", st)
	}
	if missing := fx.incompleteDays(l, "2026-11-05", "2026-12-08"); len(missing) != 0 {
		t.Fatalf("没拉全的：%v", missing)
	}
}

// delayedSource 模拟回复慢：网易在发出请求时取的数，回到的时候已经过了零点。
type delayedSource struct {
	*fakeSource
	fx *fixture
}

func (s delayedSource) DailyTotals(ctx context.Context, account int64, platform, item string, from, to bjtime.Day) (map[bjtime.Day]Totals, error) {
	days, err := s.fakeSource.DailyTotals(ctx, account, platform, item, from, to)
	s.fx.now = to.AddDays(1).Start().Add(time.Second)
	return days, err
}

// H6：23:59:58 开始取、00:00:01 才存进库的那一天不算拉全（看不到 23:59:59 的订单）；之后再拉一次就算。
// （修之前按写库的时刻算，当成拉全了。）
func TestMidnightSnapshotIsNotComplete(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	a := fx.account("A", "ok")
	id := fx.listing(a, "pe", "1")
	day := bjtime.Day("2026-11-21")
	fx.now = day.AddDays(1).Start().Add(-2 * time.Second)
	fx.syncer.Source = delayedSource{fx.source, fx}
	tg := target{AccountID: a, ListingID: id, Platform: "pe", ItemID: "1"}
	if _, err := fx.syncer.pullOne(ctx, ctx, tg, span{From: day, To: day}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if gaps, err := fx.store.firstGaps(ctx, []int64{id}, day, day, nil); err != nil || gaps[id] != day {
		t.Fatalf("跨零点的快照：%v %v", gaps, err)
	}
	if _, _, at := fx.dayRow(id, day); at != day.AddDays(1).Start().Add(-2*time.Second).Unix() {
		t.Fatalf("记的是开始取数的时刻：%d", at)
	}
	if _, err := fx.syncer.pullOne(ctx, ctx, tg, span{From: day, To: day}, time.Minute); err != nil {
		t.Fatal(err)
	}
	if gaps, _ := fx.store.firstGaps(ctx, []int64{id}, day, day, nil); len(gaps) != 0 {
		t.Fatalf("零点以后开始取的：%v", gaps)
	}
}

// H7：作品从完整的作品列表里消失，第一次只记下没看到、照常拉；连续第二次完整的列表里还没有，才记消失、不再拉。
// 证据不足的列表（没给总数）一件都不标；两次之间被看到过的从头算。（修之前第一次没看到就标消失、停拉。）
func TestListingVanishesAfterTwoCompleteLists(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("A", "ok")
	fx.listing(acct, "pe", "1")
	gone := fx.listing(acct, "pe", "2")
	key := fmt.Sprintf("%d/pe", acct)
	items := fx.source.items[key]
	missing := func() bool {
		t.Helper()
		var n int
		if err := fx.conn.QueryRow(`SELECT missing_since IS NOT NULL FROM listings WHERE id = ?`, gone).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	refresh := func(at string, hour int) {
		t.Helper()
		fx.now = bj(at, hour, 0)
		fx.syncer.RefreshListings(context.Background(), acct, nil) //nolint:errcheck // 不完整的列表会报错，这里只看结果
	}
	fx.source.items[key] = items[:1]
	refresh("2026-12-07", 1)
	if missing() {
		t.Fatal("第一次没看到就标了消失")
	}
	fx.source.items[key] = items // 中间一次又看到了：从头算
	refresh("2026-12-07", 3)
	fx.source.items[key] = items[:1]
	refresh("2026-12-07", 4)
	if missing() {
		t.Fatal("看到过以后又只缺一次")
	}
	fx.source.mu.Lock()
	fx.source.want[key] = 2 // 不完整的列表（网易说 2 件，只给了 1 件）：不算一次"没看到"
	fx.source.mu.Unlock()
	refresh("2026-12-07", 5)
	if missing() {
		t.Fatal("不完整的列表标了消失")
	}
	delete(fx.source.want, key)
	fx.source.items[key] = items[:1]
	refresh("2026-12-07", 6)
	if !missing() {
		t.Fatal("连续两次完整的列表里都没有，应记消失")
	}
	var since int64
	fx.conn.QueryRow(`SELECT missing_since FROM listings WHERE id = ?`, gone).Scan(&since)
	if since != bj("2026-12-07", 6, 0).Unix() {
		t.Fatalf("消失时间记成标消失的那一次：%d", since)
	}
}

// 保险：看上去从未上架（没有上架时间、状态不是 online）、库里却有过订单的作品照常拉、失败不清、缺口照算——万一网易下架时
// 清空了上架时间，卖过的作品不能因此停拉（退款还会变）。（修之前一律按从未上架停拉、清失败。）
func TestSoldNeverListedIsStillPulled(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("A", "ok")
	key := fmt.Sprintf("%d/pe", acct)
	fx.source.items[key] = []catalog.RemoteItem{{ItemID: "1", Name: "下架了", Status: "offline"}, {ItemID: "2", Name: "没卖过", Status: "init"}}
	fx.mirror(acct, "pe")
	sold, unsold := fx.listingOf(acct, "pe", "1"), fx.listingOf(acct, "pe", "2")
	fx.source.data[key+"/1"] = map[bjtime.Day]Totals{"2026-11-01": {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}}
	if err := fx.store.SaveRange(ctx, sold, "2026-11-01", "2026-11-01",
		map[bjtime.Day]Totals{"2026-11-01": {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{sold, unsold} {
		if _, err := fx.conn.Exec(`INSERT INTO sync_state (listing_id, failures, last_error, next_due_at) VALUES (?, 3, '超时', 0)`, id); err != nil {
			t.Fatal(err)
		}
	}
	fx.at("2026-12-08", 2, 0)
	if got := pulledItems(fx.source.takeCalls()); fmt.Sprint(got) != "[1]" {
		t.Fatalf("拉取：%v", got)
	}
	if st := fx.state(sold); st.Failures != 0 || st.LastSuccessAt == 0 {
		t.Fatalf("卖过的照常拉：%+v", st)
	}
	if st := fx.state(unsold); st.Failures != 0 || st.LastError != "" {
		t.Fatalf("没卖过的失败清掉：%+v", st)
	}
	fx.source.errs[key+"/1"] = errors.New("超时")
	fx.at("2026-12-08", 2, 31)
	if st := fx.state(sold); st.Failures != 1 {
		t.Fatalf("卖过的失败照记、不清：%+v", st)
	}
	starts, err := ListingStarts(ctx, fx.conn, []int64{sold, unsold}, "2026-10-01")
	if err != nil || starts[sold].NeverListed || !starts[unsold].NeverListed {
		t.Fatalf("%v %v", starts, err)
	}
}
