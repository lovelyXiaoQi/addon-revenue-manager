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
)

// 账本与流水的又一组新发现 1、2、3（见下面各条）在流水这一侧的样子。复现测试原来断言的是
// 修之前的错误表现，这里改成断言修好之后的表现。

// pulledToday 同调度器刚把库里每个有没裁决争议的"组件 × 平台"从最早的争议日之后一直拉到今天（上游没变）：那些日子库里
// 有的行取数时刻刷新成此刻、没有的补一行 0 单，挂着的争议记成此刻又看到了一次候选值。不测这件事的测试在裁决"保留库里的"
// 之前用它。
func (fx *fixture) pulledToday() {
	fx.t.Helper()
	now, today := fx.now.Unix(), bjtime.Of(fx.now)
	rows, err := fx.conn.Query(`SELECT listing_id, MIN(day) FROM flow_disputes WHERE resolution IS NULL GROUP BY listing_id`)
	if err != nil {
		fx.t.Fatal(err)
	}
	first := map[int64]bjtime.Day{}
	for rows.Next() {
		var id int64
		var day string
		if err := rows.Scan(&id, &day); err != nil {
			fx.t.Fatal(err)
		}
		first[id] = bjtime.Day(day)
	}
	rows.Close()
	for id, day := range first {
		for _, q := range []string{
			`UPDATE flow_daily SET fetched_at = MAX(fetched_at, ?) WHERE listing_id = ? AND day > ? AND fetched_at > 0`,
			`UPDATE flow_disputes SET new_fetched_at = MAX(new_fetched_at, ?) WHERE listing_id = ? AND resolution IS NULL AND day > ?`,
		} {
			if _, err := fx.conn.Exec(q, now, id, string(day)); err != nil {
				fx.t.Fatal(err)
			}
		}
		for _, d := range bjtime.Range(day.AddDays(1), today) {
			if _, err := fx.conn.Exec(`INSERT INTO flow_daily (listing_id, day, order_count, refund_count, gross_diamonds, refund_diamonds,
				net_diamonds, fetched_at, seen_since) VALUES (?, ?, 0, 0, 0, 0, 0, ?, ?) ON CONFLICT DO NOTHING`, id, string(d), now, now); err != nil {
				fx.t.Fatal(err)
			}
		}
	}
}

func (fx *fixture) seenSince(id int64, day bjtime.Day) int64 {
	fx.t.Helper()
	var at int64
	if err := fx.conn.QueryRow(`SELECT seen_since FROM flow_daily WHERE listing_id = ? AND day = ?`, id, string(day)).Scan(&at); err != nil {
		fx.t.Fatal(err)
	}
	return at
}

// failFrom 是只在窗口从 from 或更晚开始时出错的取数（模拟"接着拉到今天"那一段没拉成）。
type failFrom struct {
	Source
	from bjtime.Day
	err  error
}

func (f failFrom) DailyTotals(ctx context.Context, accountID int64, platform, itemID string, from, to bjtime.Day) (map[bjtime.Day]Totals, error) {
	if from >= f.from {
		return nil, f.err
	}
	return f.Source.DailyTotals(ctx, accountID, platform, itemID, from, to)
}

// 新发现 1：一单从 11-21 挪到 11-22。对旧期"重新拉取这一期"（窗口只到 11-21）看到 11-21 变少：同一次任务里接着把这件作品
// 拉到今天，11-22 的变多当场被看见、挂成关联日（修之前关联日 0 个，当场保留之后再也不挂）；拉到过今天，可以保留。
func TestDisputingPullContinuesToToday(t *testing.T) {
	fx := newFixture(t) // 今天 2026-12-07
	ctx := context.Background()
	acct := fx.account("A", "ok")
	id := fx.listing(acct, "pe", "1")
	key := fmt.Sprintf("%d/pe/1", acct)
	a, b := bjtime.Day("2026-11-21"), bjtime.Day("2026-11-22")
	fx.saveAt(id, "2026-10-23", "2026-12-06", map[bjtime.Day]Totals{a: tot(1, 100)}, afterDay("2026-12-06", 1))
	fx.source.mu.Lock()
	fx.source.data[key] = map[bjtime.Day]Totals{b: tot(1, 100)}
	fx.source.mu.Unlock()
	fx.source.takeCalls()
	sum, err := fx.syncer.SyncNow(ctx, Filter{ListingIDs: []int64{id}}, "2026-10-23", a, nil)
	calls := fx.source.takeCalls()
	if err != nil || sum.Failed != 1 || len(calls) != 2 || !strings.HasSuffix(calls[1], "2026-11-22~2026-12-07") {
		t.Fatalf("%+v %v %v", sum, err, calls)
	}
	open := fx.disputes(DisputeFilter{OpenOnly: true})
	links := fx.links(b, b)
	if len(open) != 1 || open[0].Day != a || len(links) != 1 || links[0].Batch != open[0].Batch || links[0].OldOrderCount != 0 ||
		links[0].NewOrderCount != 1 {
		t.Fatalf("争议 %+v 关联日 %+v", open, links)
	}
	if _, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: []int64{open[0].ID}}, map[int64]int64{open[0].ID: open[0].Version},
		ResolveKeep, nil); err != nil {
		t.Fatalf("拉到过今天，可以保留：%v", err)
	}
}

// 接着拉到今天那一段没拉成：争议照记，拉取状态里写着原因；争议日之后的日子没重新拉过，"保留"回 409 keep_needs_pull（写着
// 哪几天）、什么都不改；"采用上游的"不受限。拉一次（立即拉取一个组件的默认窗口，盖住了那几天）之后"保留"照常。
func TestKeepNeedsPullAfterContinuationFails(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("A", "ok")
	id := fx.listing(acct, "pe", "1")
	other := fx.listing(acct, "pe", "2")
	key, key2 := fmt.Sprintf("%d/pe/1", acct), fmt.Sprintf("%d/pe/2", acct)
	a, b := bjtime.Day("2026-11-21"), bjtime.Day("2026-11-22")
	fx.saveAt(id, "2026-10-23", "2026-12-06", map[bjtime.Day]Totals{a: tot(1, 100)}, afterDay("2026-12-06", 1))
	fx.saveAt(other, "2026-10-23", "2026-12-06", map[bjtime.Day]Totals{a: tot(2, 200)}, afterDay("2026-12-06", 1))
	fx.source.mu.Lock()
	fx.source.data[key] = map[bjtime.Day]Totals{b: tot(1, 100)}
	fx.source.data[key2] = map[bjtime.Day]Totals{a: tot(1, 100)}
	fx.source.mu.Unlock()
	fx.syncer.Source = failFrom{Source: fx.source, from: b, err: errors.New("网易出错")}
	if _, err := fx.syncer.SyncNow(ctx, Filter{ListingIDs: []int64{id, other}}, "2026-10-23", a, nil); err != nil {
		t.Fatal(err)
	}
	open := fx.disputes(DisputeFilter{OpenOnly: true})
	st := fx.state(id)
	if len(open) != 2 || !strings.Contains(st.LastError, "已记为待核对；接着拉到今天：网易出错") {
		t.Fatalf("%+v %+v", open, st)
	}
	seen := map[int64]int64{open[0].ID: open[0].Version, open[1].ID: open[1].Version}
	before, _, _ := fx.dayRow(id, a)
	_, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: []int64{open[0].ID, open[1].ID}}, seen, ResolveKeep, nil)
	var kp *KeepNeedsPullError
	if !errors.As(err, &kp) || codeOf(err) != "keep_needs_pull" || len(kp.Blockers) != 2 || kp.Blockers[0].Reason != BlockedToday ||
		err.Error() != "先拉到今天再保留：2026-11-21（2026-11-22 至 2026-12-07 没重新拉过）、2026-11-21（2026-11-22 至 2026-12-07 没重新拉过）" {
		t.Fatalf("%v", err)
	}
	if after, _, _ := fx.dayRow(id, a); after != before || len(fx.disputes(DisputeFilter{OpenOnly: true})) != 2 {
		t.Fatal("什么都不改")
	}
	// 采用上游的不受限。
	if _, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: []int64{open[1].ID}}, map[int64]int64{open[1].ID: open[1].Version},
		ResolveAccept, nil); err != nil {
		t.Fatal(err)
	}
	fx.syncer.Source = fx.source
	if sum, err := fx.syncer.SyncNow(ctx, Filter{ListingIDs: []int64{id}}, "", "", nil); err != nil || sum.Failed != 1 {
		t.Fatalf("%+v %v", sum, err) // 拉到今天：11-21 仍是争议（还是 0 单），11-22 挂上
	}
	open = fx.disputes(DisputeFilter{OpenOnly: true})
	if len(open) != 1 || len(fx.links(b, b)) != 1 {
		t.Fatalf("%+v", open)
	}
	if _, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: []int64{open[0].ID}}, map[int64]int64{open[0].ID: open[0].Version},
		ResolveKeep, nil); err != nil {
		t.Fatal(err)
	}
}

// 保留看的是争议日之后的每一天有没有在候选值那一次或之后取过数：整段在候选值之前拉的不算；候选值之后只拉了今天（短窗口）
// 也不算——说明里写着哪几天没重新拉过；把争议日之后到今天整段拉一遍才行。候选值变了，又要重新拉。
func TestKeepNeedsPullCountsFromTheCandidate(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	x := bjtime.Day("2026-11-01")
	today := bjtime.Of(fx.now)
	fx.saveAt(id, x, today, map[bjtime.Day]Totals{x: tot(2, 20)}, fx.now.Add(-25*time.Hour).Unix()) // 昨天拉到过当天
	fx.saveAt(id, x, x, map[bjtime.Day]Totals{x: tot(1, 10)}, fx.now.Add(-time.Hour).Unix())
	keep := func() error {
		open := fx.disputes(DisputeFilter{OpenOnly: true})
		_, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: []int64{open[0].ID}}, map[int64]int64{open[0].ID: open[0].Version},
			ResolveKeep, nil)
		return err
	}
	if err := keep(); codeOf(err) != "keep_needs_pull" || err.Error() != "先拉到今天再保留：2026-11-01（2026-11-02 至 2026-12-07 没重新拉过）" {
		t.Fatalf("候选值之前拉的不算：%v", err)
	}
	fx.saveAt(id, today.AddDays(-1), today, nil, fx.now.Add(-30*time.Minute).Unix()) // 候选值之后的短窗口
	if err := keep(); codeOf(err) != "keep_needs_pull" || err.Error() != "先拉到今天再保留：2026-11-01（2026-11-02 至 2026-12-05 没重新拉过）" {
		t.Fatalf("短窗口不够：%v", err)
	}
	fx.saveAt(id, x.AddDays(1), today, nil, fx.now.Add(-20*time.Minute).Unix())
	fx.saveAt(id, x, x, map[bjtime.Day]Totals{x: tot(0, 0)}, fx.now.Add(-10*time.Minute).Unix())
	if codeOf(keep()) != "keep_needs_pull" {
		t.Fatal("候选值变了，在那之前拉的不算")
	}
	fx.saveAt(id, x, today, map[bjtime.Day]Totals{}, fx.now.Unix())
	if err := keep(); err != nil {
		t.Fatal(err)
	}
}

// 并发的"保留"和拉取：争议挂着、这件作品还没拉到过今天；一边拉到今天（11-22 变多，挂上关联日，版本加一），一边按看到的版本
// 保留。不论谁先，都保留不成——保留在前是 keep_needs_pull，拉取在前是 dispute_changed（看到的版本里没有这个关联日）——库里
// 11-21 不动；之后按此刻的版本保留照常。
func TestKeepRacesPullToToday(t *testing.T) {
	for i := 0; i < 30; i++ {
		fx := newFixture(t)
		ctx := context.Background()
		id := fx.listing(fx.account("A", "ok"), "pe", "1")
		a, b := bjtime.Day("2026-11-21"), bjtime.Day("2026-11-22")
		today := bjtime.Of(fx.now)
		fx.saveAt(id, a, b, map[bjtime.Day]Totals{a: tot(1, 100)}, afterDay(b, 1))
		if de := fx.saveAt(id, a, a, nil, afterDay(b, 2)); de == nil {
			t.Fatal("11-21 应成争议")
		}
		shown := fx.disputes(DisputeFilter{OpenOnly: true})
		start := make(chan struct{})
		var wg sync.WaitGroup
		var pullErr, keepErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			pullErr = fx.store.saveFetched(context.Background(), id, b, today, map[bjtime.Day]Totals{b: tot(1, 100)}, fx.now.Unix())
		}()
		delay := time.Duration(i%3) * 2 * time.Millisecond
		go func() {
			defer wg.Done()
			<-start
			time.Sleep(delay)
			_, keepErr = fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: []int64{shown[0].ID}},
				map[int64]int64{shown[0].ID: shown[0].Version}, ResolveKeep, nil)
		}()
		close(start)
		wg.Wait()
		if pullErr != nil {
			t.Fatal(pullErr)
		}
		if c := codeOf(keepErr); c != "keep_needs_pull" && c != "dispute_changed" {
			t.Fatalf("i=%d 不该保留成：%v", i, keepErr)
		}
		open := fx.disputes(DisputeFilter{OpenOnly: true})
		if n, _, at := fx.dayRow(id, a); n != 1 || at != 0 || len(open) != 1 || open[0].Version != 2 || len(fx.links(b, b)) != 1 {
			t.Fatalf("i=%d %d %d %+v", i, n, at, open)
		}
		if _, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: []int64{open[0].ID}}, map[int64]int64{open[0].ID: open[0].Version},
			ResolveKeep, nil); err != nil {
			t.Fatal(err)
		}
	}
}

// 新发现 2，场景 A（了结后重开）：11-20 → 11-22 挪单（挂上关联日）；挪回 11-20（11-20 的争议系统了结、11-22 变少成争议）；
// 再挪到 11-22（11-20 又变少）。11-20 的 1 单第一次被看到是在最开始，值没变的重拉不推后它：新的争议照样挂上 11-22（修之前
// 0 条，两期都算）。
func TestSupersededThenReopenedLinks(t *testing.T) {
	fx := newFixture(t)
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	x, y := bjtime.Day("2026-11-20"), bjtime.Day("2026-11-22")
	at := afterDay(y, 0)
	step := func(days map[bjtime.Day]Totals) *DisputeError {
		at += 3600
		return fx.saveAt(id, x, y, days, at)
	}
	step(map[bjtime.Day]Totals{x: tot(1, 100)})
	first := at
	if de := step(map[bjtime.Day]Totals{y: tot(1, 100)}); de == nil {
		t.Fatal("x 应变少")
	}
	if l := fx.links(y, y); len(l) != 1 {
		t.Fatalf("第一次挪单：%+v", l)
	}
	step(map[bjtime.Day]Totals{x: tot(1, 100)}) // 挪回 x：x 的争议了结，y 变少成争议
	if fx.seenSince(id, x) != first {
		t.Fatal("x 的值没变，第一次被看到的时刻不动")
	}
	de := step(map[bjtime.Day]Totals{y: tot(1, 100)}) // 再挪到 y：x 新的争议，y 的争议了结
	open := fx.disputes(DisputeFilter{OpenOnly: true})
	links := fx.links(y, y)
	if de == nil || len(open) != 1 || open[0].Day != x || len(links) != 1 || links[0].Batch != open[0].Batch || links[0].OldOrderCount != 0 ||
		links[0].NewOrderCount != 1 {
		t.Fatalf("重开之后：%+v %+v", open, links)
	}
}

// 新发现 2，场景 B（短暂重复）：y 先多了这一单，随后一次核对 x 仍是 1 单，之后 x 才变少。x 的 1 单第一次被看到早于 y 变多：
// y 挂上（修之前 0 条）。
func TestTransientDuplicateLinks(t *testing.T) {
	fx := newFixture(t)
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	x, y := bjtime.Day("2026-11-20"), bjtime.Day("2026-11-22")
	fx.saveAt(id, x, y, map[bjtime.Day]Totals{x: tot(1, 100)}, afterDay(y, 10))
	fx.saveAt(id, y, y, map[bjtime.Day]Totals{y: tot(1, 100)}, afterDay(y, 20))
	fx.saveAt(id, x, x, map[bjtime.Day]Totals{x: tot(1, 100)}, afterDay(y, 30))
	de := fx.saveAt(id, x, y, map[bjtime.Day]Totals{y: tot(1, 100)}, afterDay(y, 40))
	links := fx.links(y, y)
	if de == nil || len(links) != 1 || links[0].OldOrderCount != 0 || links[0].NewOrderCount != 1 {
		t.Fatalf("%v %+v", de, links)
	}
}

// seen_since：订单数变了才改成这次的取数时刻，没变（退款、钻石变了也一样）不动；采用上游的记成这条争议最早被看到的时刻。
func TestSeenSinceFollowsTheOrderCount(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	d := bjtime.Day("2026-11-01")
	fx.saveAt(id, d, d, map[bjtime.Day]Totals{d: tot(3, 30)}, afterDay(d, 1))
	fx.saveAt(id, d, d, map[bjtime.Day]Totals{d: {OrderCount: 3, RefundCount: 1, GrossDiamonds: 30, RefundDiamonds: 10, NetDiamonds: 20}}, afterDay(d, 2))
	if got := fx.seenSince(id, d); got != afterDay(d, 1) {
		t.Fatalf("订单数没变：%d", got)
	}
	fx.saveAt(id, d, d, map[bjtime.Day]Totals{d: tot(4, 40)}, afterDay(d, 3))
	if got := fx.seenSince(id, d); got != afterDay(d, 3) {
		t.Fatalf("变多：%d", got)
	}
	fx.saveAt(id, d, d, map[bjtime.Day]Totals{d: tot(2, 20)}, afterDay(d, 4))
	fx.saveAt(id, d, d, map[bjtime.Day]Totals{d: tot(2, 20)}, afterDay(d, 5))
	open := fx.disputes(DisputeFilter{OpenOnly: true})
	if len(open) != 1 || fx.seenSince(id, d) != afterDay(d, 3) {
		t.Fatalf("争议挂着，库里的值不变：%+v", open)
	}
	if _, err := fx.store.ResolveDisputes(ctx, DisputeSelection{ListingID: id}, ResolveAccept, nil); err != nil {
		t.Fatal(err)
	}
	if got := fx.seenSince(id, d); got != min(open[0].FirstSeenAt, open[0].UpstreamAt) {
		t.Fatalf("采用：%d %+v", got, open[0])
	}
}

// ───── 第七轮补充：已消失的、拉不了的 ─────

// vanishAt 把 id 记成在 day 那天中午从作品列表消失（同刷新作品列表时发现它不见了）。
func (fx *fixture) vanishAt(id int64, day bjtime.Day) int64 {
	fx.t.Helper()
	at := day.Start().Add(12 * time.Hour).Unix()
	if _, err := fx.conn.Exec(`UPDATE listings SET missing_since = ? WHERE id = ?`, at, id); err != nil {
		fx.t.Fatal(err)
	}
	return at
}

// 已经从作品列表消失的：它能拉到的最后一天是消失那天。11-10 的一单挪到了 11-12，作品 11-15 消失。11-10 的争议之后 11-11 到
// 11-15 都没重新拉过：保留回 keep_needs_pull，说明写"已消失，先补拉到 2026-11-15"和哪几天。补拉已消失的平台（到消失那天）
// 之后：11-12 挂上关联日，可以保留——不用在裁决当天补拉（两天以后照样可以）。
func TestVanishedKeepNeedsPullThroughVanishDay(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("A", "ok")
	id := fx.listing(acct, "pe", "1")
	key := fmt.Sprintf("%d/pe/1", acct)
	x, y, v := bjtime.Day("2026-11-10"), bjtime.Day("2026-11-12"), bjtime.Day("2026-11-15")
	fx.saveAt(id, "2026-11-01", "2026-11-14", map[bjtime.Day]Totals{x: tot(1, 100)}, afterDay("2026-11-14", 1))
	if de := fx.saveAt(id, x, x, nil, v.Start().Add(8*time.Hour).Unix()); de == nil {
		t.Fatal("11-10 应成争议")
	}
	fx.vanishAt(id, v)
	keep := func() error {
		open := fx.disputes(DisputeFilter{OpenOnly: true})
		_, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: []int64{open[0].ID}}, map[int64]int64{open[0].ID: open[0].Version},
			ResolveKeep, nil)
		return err
	}
	err := keep()
	var kp *KeepNeedsPullError
	if !errors.As(err, &kp) || len(kp.Blockers) != 1 || kp.Blockers[0].Reason != BlockedVanished || kp.Blockers[0].Through != v ||
		err.Error() != "已消失，先补拉到 2026-11-15 再保留：2026-11-10（2026-11-11 至 2026-11-15 没重新拉过）" {
		t.Fatalf("%v", err)
	}
	fx.source.mu.Lock()
	fx.source.data[key] = map[bjtime.Day]Totals{y: tot(1, 100)}
	fx.source.mu.Unlock()
	fx.source.takeCalls()
	if sum, err := fx.syncer.SyncVanished(ctx, Filter{ListingIDs: []int64{id}}, "2026-11-01", "", nil); err != nil || sum.Total != 1 {
		t.Fatalf("%+v %v", sum, err)
	}
	if calls := fx.source.takeCalls(); len(calls) != 1 || !strings.HasSuffix(calls[0], "2026-11-01~2026-11-15") {
		t.Fatalf("补拉到消失那天：%v", calls)
	}
	if l := fx.links(y, y); len(l) != 1 || l[0].OldOrderCount != 0 || l[0].NewOrderCount != 1 {
		t.Fatalf("关联日：%+v", l)
	}
	fx.now = fx.now.Add(48 * time.Hour)
	if err := keep(); err != nil {
		t.Fatal(err)
	}
}

// 已消失的作品，补拉的窗口没到消失那天就产生了争议：同一次任务里接着拉到消失那天为止（不是今天），关联日当场挂上，可以保留。
func TestVanishedContinuationStopsAtVanishDay(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("A", "ok")
	id := fx.listing(acct, "pe", "1")
	key := fmt.Sprintf("%d/pe/1", acct)
	x, y, v := bjtime.Day("2026-11-10"), bjtime.Day("2026-11-12"), bjtime.Day("2026-11-15")
	fx.saveAt(id, "2026-11-01", v, map[bjtime.Day]Totals{x: tot(1, 100)}, afterDay(v, 1))
	fx.vanishAt(id, v)
	fx.source.mu.Lock()
	fx.source.data[key] = map[bjtime.Day]Totals{y: tot(1, 100)}
	fx.source.mu.Unlock()
	fx.source.takeCalls()
	sum, err := fx.syncer.SyncVanished(ctx, Filter{ListingIDs: []int64{id}}, "2026-11-01", x, nil)
	calls := fx.source.takeCalls()
	if err != nil || sum.Failed != 1 || len(calls) != 2 || !strings.HasSuffix(calls[1], "2026-11-11~2026-11-15") {
		t.Fatalf("%+v %v %v", sum, err, calls)
	}
	open := fx.disputes(DisputeFilter{OpenOnly: true})
	if l := fx.links(y, y); len(open) != 1 || len(l) != 1 || l[0].Batch != open[0].Batch {
		t.Fatalf("%+v %+v", open, l)
	}
	if _, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: []int64{open[0].ID}}, map[int64]int64{open[0].ID: open[0].Version},
		ResolveKeep, nil); err != nil {
		t.Fatal(err)
	}
}

// 拉不了的：账号已停用、平台设了跳过拉取，保留回 keep_needs_pull，说明写明原因；和已消失的、还没拉到今天的混在一次裁决里时
// 各归各。之前（候选值之后）拉到过的照样可以保留：拉不了不是理由，没核对过别的日子才是。
func TestKeepNeedsPullReasons(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	a := fx.account("A", "ok")
	b := fx.account("B", "ok")
	plain, gone, skip := fx.listing(a, "pe", "1"), fx.listing(a, "pe", "2"), fx.listing(a, "pc", "3")
	off := fx.listing(b, "pe", "4")
	days := map[int64]bjtime.Day{plain: "2026-11-10", gone: "2026-11-11", skip: "2026-11-12", off: "2026-11-13"}
	for id, d := range days {
		fx.saveAt(id, d, d, map[bjtime.Day]Totals{d: tot(1, 10)}, afterDay(d, 1))
		if de := fx.saveAt(id, d, d, nil, afterDay(d, 2)); de == nil {
			t.Fatalf("%d 应成争议", id)
		}
	}
	fx.vanishAt(gone, "2026-11-20")
	if _, err := fx.conn.Exec(`UPDATE listings SET skip_sync = 1 WHERE id = ?`, skip); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.conn.Exec(`UPDATE netease_accounts SET is_active = 0 WHERE id = ?`, b); err != nil {
		t.Fatal(err)
	}
	open := fx.disputes(DisputeFilter{OpenOnly: true})
	var ids []int64
	seen := map[int64]int64{}
	for _, d := range open {
		ids = append(ids, d.ID)
		seen[d.ID] = d.Version
	}
	_, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: ids}, seen, ResolveKeep, nil)
	if codeOf(err) != "keep_needs_pull" || err.Error() != "先拉到今天再保留：2026-11-10（2026-11-11 至 2026-12-07 没重新拉过）；"+
		"已消失，先补拉到 2026-11-20 再保留：2026-11-11（2026-11-12 至 2026-11-20 没重新拉过）；"+
		"账号已停用，启用并拉完再保留：2026-11-13；已设跳过拉取，取消跳过并拉完再保留：2026-11-12" {
		t.Fatalf("%v", err)
	}
	if len(fx.disputes(DisputeFilter{OpenOnly: true})) != 4 {
		t.Fatal("什么都不改")
	}
	// 争议日之后都在候选值之后拉过的：账号停用、设了跳过拉取也照样可以保留。
	fx.pulledToday()
	picked := map[int64]int64{}
	for _, d := range open {
		if d.ListingID == skip || d.ListingID == off {
			picked[d.ID] = d.Version
		}
	}
	var pickedIDs []int64
	for id := range picked {
		pickedIDs = append(pickedIDs, id)
	}
	if r, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: pickedIDs}, picked, ResolveKeep, nil); err != nil || len(r) != 2 {
		t.Fatalf("%+v %v", r, err)
	}
}

// ───── 第七轮最后核对：保留看争议日之后的每一天 ─────

// longWindowsFail：含 after 之后日子、跨度超过 maxDays 天的窗口一律失败（网易拆成很多次请求仍没拉全、超时这一类），短的照常。
type longWindowsFail struct {
	Source
	after   bjtime.Day
	maxDays int
}

func (s longWindowsFail) DailyTotals(ctx context.Context, accountID int64, platform, itemID string, from, to bjtime.Day) (map[bjtime.Day]Totals, error) {
	if to > s.after && from.DaysUntil(to) > s.maxDays {
		return nil, errors.New("拆成 20 次请求仍未拉全")
	}
	return s.Source.DailyTotals(ctx, accountID, platform, itemID, from, to)
}

// 评审 TestOpus7ShortPullAfterFailedFollowUpAllowsKeep：12-08 08:00 重新拉取 2026-11 期（到 11-21），11-21 成争议；接着拉
// [11-22, 12-08] 失败；当天的回补、补缺口也失败，调度器退回平时的 [12-07, 12-08] 成功。修之前这时保留就放行（11-22 的变多从没
// 被看见、两期各算一次）；现在每一轮之后保留都回 keep_needs_pull，说明写着 11-22 起哪几天没重新拉过。第二天回补成功：11-22
// 挂上关联日，保留通过。
func TestShortPullAfterFailedFollowUpStillBlocksKeep(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("A", "ok")
	id := fx.listing(acct, "pe", "1")
	key := fmt.Sprintf("%d/pe/1", acct)
	x, y := bjtime.Day("2026-11-21"), bjtime.Day("2026-11-22")
	fx.saveAt(id, "2026-10-01", "2026-12-07", map[bjtime.Day]Totals{x: tot(1, 100)}, afterDay("2026-12-07", 1))
	fx.source.mu.Lock()
	fx.source.data[key] = map[bjtime.Day]Totals{y: tot(1, 100)} // 上游把这一单挪到了 11-22
	fx.source.mu.Unlock()
	fx.syncer.Source = longWindowsFail{Source: fx.source, after: x, maxDays: 5}
	fx.now = bj("2026-12-08", 8, 0)
	if _, err := fx.syncer.SyncNow(ctx, Filter{ListingIDs: []int64{id}}, "2026-10-23", x, nil); err != nil { // 重新拉取 2026-11 期
		t.Fatal(err)
	}
	keep := func() error {
		open := fx.disputes(DisputeFilter{OpenOnly: true})
		_, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: []int64{open[0].ID}}, map[int64]int64{open[0].ID: open[0].Version},
			ResolveKeep, nil)
		return err
	}
	if err := keep(); codeOf(err) != "keep_needs_pull" || err.Error() != "先拉到今天再保留：2026-11-21（2026-11-22 至 2026-12-08 没重新拉过）" {
		t.Fatalf("接着拉失败之后：%v", err)
	}
	var calls []string
	for m := 9 * 60; m <= 15*60; m += 30 {
		fx.source.takeCalls()
		fx.at("2026-12-08", m/60, m%60)
		calls = append(calls, fx.source.takeCalls()...)
		if err := keep(); codeOf(err) != "keep_needs_pull" || !strings.HasPrefix(err.Error(), "先拉到今天再保留：2026-11-21（2026-11-22 至 2026-12-0") {
			t.Fatalf("%02d:%02d 之后：%v（窗口 %v）", m/60, m%60, err, calls)
		}
	}
	if !strings.HasSuffix(calls[len(calls)-1], "2026-12-07~2026-12-08") {
		t.Fatalf("短窗口照常成功：%v", calls)
	}
	if err := keep(); err.Error() != "先拉到今天再保留：2026-11-21（2026-11-22 至 2026-12-06 没重新拉过）" {
		t.Fatalf("短窗口只盖住了最后两天：%v", err)
	}
	fx.syncer.Source = fx.source
	fx.at("2026-12-09", 4, 30) // 第二天的回补成功
	if n, _, _ := fx.dayRow(id, y); n != 1 || len(fx.links(y, y)) != 1 {
		t.Fatalf("回补之后 11-22：%d 单，关联日 %+v", n, fx.links(y, y))
	}
	if err := keep(); err != nil {
		t.Fatal(err)
	}
}

// 已消失的同理：接着拉到消失那天失败之后，只补拉消失那一天不够（11-22 至 11-24 没重新拉过）；从争议日起补拉到消失那天，11-22
// 挂上关联日，保留通过。
func TestVanishedNeedsEveryDayThroughVanishDay(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("A", "ok")
	id := fx.listing(acct, "pe", "1")
	key := fmt.Sprintf("%d/pe/1", acct)
	x, y, v := bjtime.Day("2026-11-21"), bjtime.Day("2026-11-22"), bjtime.Day("2026-11-25")
	fx.saveAt(id, "2026-11-01", v, map[bjtime.Day]Totals{x: tot(1, 100)}, afterDay(v, 1))
	fx.vanishAt(id, v)
	fx.source.mu.Lock()
	fx.source.data[key] = map[bjtime.Day]Totals{y: tot(1, 100)}
	fx.source.mu.Unlock()
	fx.syncer.Source = failFrom{Source: fx.source, from: y, err: errors.New("网易出错")}
	if _, err := fx.syncer.SyncVanished(ctx, Filter{ListingIDs: []int64{id}}, "2026-11-01", x, nil); err != nil {
		t.Fatal(err)
	}
	keep := func() error {
		open := fx.disputes(DisputeFilter{OpenOnly: true})
		_, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: []int64{open[0].ID}}, map[int64]int64{open[0].ID: open[0].Version},
			ResolveKeep, nil)
		return err
	}
	if err := keep(); codeOf(err) != "keep_needs_pull" || err.Error() != "已消失，先补拉到 2026-11-25 再保留：2026-11-21（2026-11-22 至 2026-11-25 没重新拉过）" {
		t.Fatalf("%v", err)
	}
	fx.syncer.Source = fx.source
	if _, err := fx.syncer.SyncVanished(ctx, Filter{ListingIDs: []int64{id}}, v, v, nil); err != nil {
		t.Fatal(err)
	}
	if err := keep(); codeOf(err) != "keep_needs_pull" || err.Error() != "已消失，先补拉到 2026-11-25 再保留：2026-11-21（2026-11-22 至 2026-11-24 没重新拉过）" {
		t.Fatalf("只补拉消失那一天：%v", err)
	}
	if _, err := fx.syncer.SyncVanished(ctx, Filter{ListingIDs: []int64{id}}, x, "", nil); err != nil {
		t.Fatal(err)
	}
	if l := fx.links(y, y); len(l) != 1 || l[0].NewOrderCount != 1 {
		t.Fatalf("%+v", l)
	}
	if err := keep(); err != nil {
		t.Fatal(err)
	}
}
