package flow

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
)

// 流水与目录的几处边界情况（含"保留之后永远算不全""目录跨零点"）。

// saveAt 在 at（Unix 秒）开始取数，保存 listing 在 [from, to] 的流水；争议照常返回（*DisputeError），别的错误直接失败。
func (fx *fixture) saveAt(listing int64, from, to bjtime.Day, days map[bjtime.Day]Totals, at int64) *DisputeError {
	fx.t.Helper()
	err := fx.store.saveFetched(context.Background(), listing, from, to, days, at)
	var de *DisputeError
	if err != nil && !errors.As(err, &de) {
		fx.t.Fatal(err)
	}
	return de
}

// 当天裁决"保留"之后，上游一直给那个否掉的值：过了零点再拉一次就按那次的取数时刻算拉全，库里的值不动。之后上游给了
// 新的候选值、又回到否掉的值：那条过时的候选由系统了结，不会再被采用。（修之前四次日终后的回复都停在当天的取数时刻、
// 永远算不全；回到否掉的值之后，那条候选照样挂着，采用时写进去的是上游早就不再给的 2 单。）
func TestRejectedValueAfterDayEndCompletesTheDay(t *testing.T) {
	fx := newFixture(t)
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	d := bjtime.Day("2026-11-01")
	one := map[bjtime.Day]Totals{d: tot(1, 10)}
	fx.saveAt(id, d, d, map[bjtime.Day]Totals{d: tot(10, 100)}, d.Start().Unix()+1)
	if de := fx.saveAt(id, d, d, one, d.Start().Unix()+2); de == nil {
		t.Fatal("应记争议")
	}
	fx.pulledToday()
	if _, err := fx.store.ResolveDisputes(context.Background(), DisputeSelection{ListingID: id}, ResolveKeep, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, at := fx.dayRow(id, d); CompleteDay(d, at) {
		t.Fatal("当天裁决的还不算拉全")
	}
	for i := 1; i <= 4; i++ {
		if de := fx.saveAt(id, d, d, one, afterDay(d, i)); de != nil {
			t.Fatalf("否掉的值不再报：%v", de)
		}
	}
	if n, net, at := fx.dayRow(id, d); n != 10 || net != 100 || at != afterDay(d, 4) || !CompleteDay(d, at) {
		t.Fatalf("库里的值不动、按日终后的取数时刻算拉全：%d %d %d", n, net, at)
	}

	fx.saveAt(id, d, d, map[bjtime.Day]Totals{d: tot(2, 20)}, afterDay(d, 6))
	if open := fx.disputes(DisputeFilter{OpenOnly: true}); len(open) != 1 || open[0].Upstream.OrderCount != 2 {
		t.Fatalf("新的候选值：%+v", open)
	}
	fx.saveAt(id, d, d, one, afterDay(d, 7))
	if open := fx.disputes(DisputeFilter{OpenOnly: true}); len(open) != 0 {
		t.Fatalf("回到否掉的值：过时的候选了结：%+v", open)
	}
	all := fx.disputes(DisputeFilter{})
	if last := all[len(all)-1]; last.Resolution != ResolveSuperseded || last.ResolvedBy != nil {
		t.Fatalf("系统了结：%+v", last)
	}
	if _, err := fx.store.ResolveDisputes(context.Background(), DisputeSelection{ListingID: id}, ResolveAccept, nil); codeOf(err) != "not_found" {
		t.Fatalf("没有可以采用的：%v", err)
	}
	if n, _, at := fx.dayRow(id, d); n != 10 || at != afterDay(d, 7) {
		t.Fatalf("%d %d", n, at)
	}
}

// 争议带版本：上游候选值每变一次加一（同一个值再来不加）。按看到的版本裁决：版本对不上、选中的多了少了，整组不做，
// 返回现在的各条；对得上才做。不核对版本的旧入口照旧按此刻的候选值做。（修之前界面看到 3 单，重拉成 4 单后按原编号
// 采用，写进去的是没看到过的 4 单。）
func TestResolvingChecksTheVersionSeen(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	d := bjtime.Day("2026-11-01")
	fx.saveAt(id, d, d, map[bjtime.Day]Totals{d: tot(10, 100)}, afterDay(d, 1))
	fx.saveAt(id, d, d, map[bjtime.Day]Totals{d: tot(3, 30)}, afterDay(d, 2))
	shown := fx.disputes(DisputeFilter{OpenOnly: true})[0]
	fx.saveAt(id, d, d, map[bjtime.Day]Totals{d: tot(3, 30)}, afterDay(d, 3))
	if again := fx.disputes(DisputeFilter{OpenOnly: true})[0]; again.Version != shown.Version || again.UpstreamAt != afterDay(d, 3) {
		t.Fatalf("同一个值不加版本：%+v %+v", shown, again)
	}
	fx.saveAt(id, d, d, map[bjtime.Day]Totals{d: tot(4, 40)}, afterDay(d, 4))
	now := fx.disputes(DisputeFilter{OpenOnly: true})[0]
	if now.Version != shown.Version+1 || now.Upstream.OrderCount != 4 {
		t.Fatalf("候选值变了加版本：%+v", now)
	}

	_, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: []int64{shown.ID}}, map[int64]int64{shown.ID: shown.Version}, ResolveAccept, nil)
	var changed *DisputesChangedError
	if !errors.As(err, &changed) || codeOf(err) != "dispute_changed" || len(changed.Current) != 1 || changed.Current[0].Upstream.OrderCount != 4 {
		t.Fatalf("版本对不上：%v", err)
	}
	if n, _, _ := fx.dayRow(id, d); n != 10 {
		t.Fatalf("什么都没改：%d", n)
	}
	if _, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{ListingID: id}, map[int64]int64{}, ResolveAccept, nil); !errors.As(err, &changed) {
		t.Fatalf("选中的比看到的多：%v", err)
	}
	r, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: []int64{now.ID}}, map[int64]int64{now.ID: now.Version}, ResolveAccept, nil)
	if err != nil || len(r) != 1 || r[0].After.OrderCount != 4 {
		t.Fatalf("对得上：%+v %v", r, err)
	}
	if _, err := fx.store.ResolveDisputesSeen(ctx, DisputeSelection{IDs: []int64{now.ID}}, map[int64]int64{now.ID: now.Version}, ResolveAccept, nil); !errors.As(err, &changed) || len(changed.Current) != 0 {
		t.Fatalf("已经了结：%v", err)
	}

	// 不核对版本的旧入口：按此刻的候选值。
	e := bjtime.Day("2026-11-02")
	fx.saveAt(id, e, e, map[bjtime.Day]Totals{e: tot(10, 100)}, afterDay(e, 1))
	fx.saveAt(id, e, e, map[bjtime.Day]Totals{e: tot(5, 50)}, afterDay(e, 2))
	if r, err := fx.store.ResolveDisputes(ctx, DisputeSelection{ListingID: id}, ResolveAccept, nil); err != nil || r[0].After.OrderCount != 5 {
		t.Fatalf("%+v %v", r, err)
	}
}

// 批次的成员不因重拉而变：两天各少一单、一天多了 30 钻（关联日），只重拉其中一天，那一天还在原来的批次里；按原批次整组
// 采用，两天一起改。（修之前重拉的那天换了批次，按原批次只裁了一条，另一条接着拦计算。）
func TestBatchMembersStayTogether(t *testing.T) {
	fx := newFixture(t)
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	a := bjtime.Day("2026-11-01")
	b, c := a.AddDays(1), a.AddDays(2)
	fx.saveAt(id, a, c, map[bjtime.Day]Totals{a: tot(1, 10), b: tot(1, 20)}, afterDay(c, 10))
	de := fx.saveAt(id, a, c, map[bjtime.Day]Totals{c: tot(2, 30)}, afterDay(c, 11))
	if de == nil || len(de.Days) != 2 {
		t.Fatalf("%v", de)
	}
	if again := fx.saveAt(id, b, b, nil, afterDay(c, 12)); again == nil || again.Batch != de.Batch {
		t.Fatalf("重拉一天：批次不变：%+v", again)
	}
	for _, d := range fx.disputes(DisputeFilter{OpenOnly: true}) {
		if d.Batch != de.Batch {
			t.Fatalf("%+v", d)
		}
	}
	links, err := OpenDisputeLinks(context.Background(), fx.conn, a, c)
	if err != nil || len(links) != 1 || links[0].Day != c || links[0].Batch != de.Batch || links[0].NewNetDiamonds != 30 ||
		fmt.Sprint(links[0].OpenDays) != "[2026-11-01 2026-11-02]" {
		t.Fatalf("关联日：%+v %v", links, err)
	}
	rs, err := fx.store.ResolveDisputes(context.Background(), DisputeSelection{Batch: de.Batch}, ResolveAccept, nil)
	if err != nil || len(rs) != 2 || len(fx.disputes(DisputeFilter{OpenOnly: true})) != 0 || fx.netOf(id, string(a), string(c)) != 30 {
		t.Fatalf("整组采用：%v %v", rs, err)
	}
	if links, err := OpenDisputeLinks(context.Background(), fx.conn, a, c); err != nil || len(links) != 0 {
		t.Fatalf("裁决之后关联日不再算：%+v %v", links, err)
	}
}

// 一笔订单从旧期最后一天挪到新期第一天：旧期那天成了争议（保留原值），新期那天照常写进了一单，记成这批争议的关联日；
// 只看新期的日子也查得到它，在这批争议裁决之前一直算数。没有争议的拉取不记关联日。关联日的 old 是旧期那天上一次核对
// 无误时（第一次拉取）新期那天的值 0，不是这一次拉取之前的 2（第六轮：关联日不依赖同一次拉取）。
func TestMovedOrderLinksTheNewDay(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	a := bjtime.Day("2026-11-21") // 旧期最后一天
	b := a.AddDays(1)             // 新期第一天
	if de := fx.saveAt(id, a, b, map[bjtime.Day]Totals{a: tot(1, 100)}, afterDay(b, 1)); de != nil {
		t.Fatal(de)
	}
	if de := fx.saveAt(id, b, b, map[bjtime.Day]Totals{b: tot(2, 200)}, afterDay(b, 2)); de != nil {
		t.Fatal("只有变多的不是争议")
	}
	if links, _ := OpenDisputeLinks(ctx, fx.conn, a, b); len(links) != 0 {
		t.Fatalf("没有争议不记关联日：%+v", links)
	}
	de := fx.saveAt(id, a, b, map[bjtime.Day]Totals{b: tot(3, 300)}, afterDay(b, 3))
	if de == nil {
		t.Fatal("旧期那天应记争议")
	}
	links, err := OpenDisputeLinks(ctx, fx.conn, b, b)
	if err != nil || len(links) != 1 || links[0].ListingID != id || links[0].OldOrderCount != 0 || links[0].NewOrderCount != 3 ||
		links[0].NewNetDiamonds != 300 || fmt.Sprint(links[0].OpenDays) != "[2026-11-21]" || len(links[0].Open) != 1 ||
		links[0].Open[0].Version != 1 {
		t.Fatalf("%+v %v", links, err)
	}
	if links, _ := OpenDisputeLinks(ctx, fx.conn, a, a); len(links) != 0 {
		t.Fatalf("只按关联日所在的日子查：%+v", links)
	}
	if links, err := DisputeLinksOf(ctx, fx.conn, de.Batch); err != nil || len(links) != 1 || links[0].Day != b {
		t.Fatalf("按批次查（旧期那一边）：%+v %v", links, err)
	}
	fx.pulledToday()
	if _, err := fx.store.ResolveDisputes(ctx, DisputeSelection{Batch: de.Batch}, ResolveKeep, nil); err != nil {
		t.Fatal(err)
	}
	if links, _ := OpenDisputeLinks(ctx, fx.conn, a, b); len(links) != 0 {
		t.Fatalf("保留也算裁决了：%+v", links)
	}
}

// 库里只有第 2 天的 1 单，空回复：第 1 天留着没拉全、第 2 天记争议。保留第 2 天之后同样的空回复再来：第 2 天按这次的取数
// 时刻算拉全，第 1 天不写成零单——否掉的零回复仍然说明这一段不可信。（修之前第 1 天被写成拉全了的零单。）第六轮起第 1 天
// 记成相邻日不可信的争议（库里没有、上游 0 单），只能采用上游的；采用之后才拉全。
func TestRejectedLeadKeepsNeighborUnknown(t *testing.T) {
	fx := newFixture(t)
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	a := bjtime.Day("2026-11-01")
	b := a.AddDays(1)
	fx.saveAt(id, b, b, map[bjtime.Day]Totals{b: tot(1, 20)}, afterDay(b, 1))
	if de := fx.saveAt(id, a, b, nil, afterDay(b, 2)); de == nil {
		t.Fatal("应记争议")
	}
	if got := fx.incompleteDays(id, string(a), string(b)); len(got) != 2 {
		t.Fatalf("%v", got)
	}
	fx.pulledToday()
	if _, err := fx.store.ResolveDisputes(context.Background(), DisputeSelection{ListingID: id}, ResolveKeep, nil); err != nil {
		t.Fatal(err)
	}
	de := fx.saveAt(id, a, b, nil, afterDay(b, 3))
	if de == nil || len(de.Days) != 1 || de.Days[0].Day != a || de.Days[0].Kind != DisputeUntrusted || !de.Days[0].StoredMissing {
		t.Fatalf("否掉的值不再报，第 1 天记成相邻日不可信：%+v", de)
	}
	if got := fx.incompleteDays(id, string(a), string(b)); fmt.Sprint(got) != "[2026-11-01]" {
		t.Fatalf("第 1 天仍然没拉全：%v", got)
	}
	if n, _, _ := fx.dayRow(id, b); n != 1 {
		t.Fatalf("第 2 天保留：%d", n)
	}
	open := fx.disputes(DisputeFilter{OpenOnly: true})
	if len(open) != 1 || !open[0].StoredMissing || open[0].Kind != DisputeUntrusted || open[0].Upstream != (Totals{}) {
		t.Fatalf("%+v", open)
	}
	if _, err := fx.store.ResolveDisputes(context.Background(), DisputeSelection{IDs: []int64{open[0].ID}}, ResolveKeep, nil); codeOf(err) != "bad_decision" {
		t.Fatalf("只能采用上游的：%v", err)
	}
	res, err := fx.store.ResolveDisputes(context.Background(), DisputeSelection{IDs: []int64{open[0].ID}}, ResolveAccept, nil)
	if err != nil || len(res) != 1 || res[0].CompleteBefore || !res[0].CompleteAfter {
		t.Fatalf("%+v %v", res, err)
	}
	if got := fx.incompleteDays(id, string(a), string(b)); len(got) != 0 {
		t.Fatalf("采用之后拉全：%v", got)
	}
	// 之后同样的空回复：第 1 天已经拉全了，不再问。
	if de := fx.saveAt(id, a, b, nil, afterDay(b, 4)); de != nil {
		t.Fatalf("%+v", de)
	}
}

// 320 步随机的"拉取 / 保留 / 采用"：库里的值始终等于最后被接受的值；有没裁决的争议时这一天取数时刻为 0；上游给了否掉过
// 的值时库里不动、挂着的候选了结。
func TestRandomAcceptedValue(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	d := bjtime.Day("2026-11-01")
	rng := rand.New(rand.NewSource(901))
	var current, proposed Totals
	pending := false
	rejected := map[Totals]bool{}
	for i := 0; i < 320; i++ {
		if pending && rng.Intn(4) == 0 {
			dec := ResolveKeep
			if rng.Intn(2) == 0 {
				dec = ResolveAccept
				current = proposed
			} else {
				rejected[proposed] = true
			}
			fx.pulledToday()
			if _, err := fx.store.ResolveDisputes(ctx, DisputeSelection{ListingID: id}, dec, nil); err != nil {
				t.Fatal(err)
			}
			pending = false
		} else {
			n := int64(rng.Intn(7))
			v := tot(n, n*int64(rng.Intn(5)+1))
			de := fx.saveAt(id, d, d, map[bjtime.Day]Totals{d: v}, afterDay(d, i+1))
			switch {
			case v.OrderCount >= current.OrderCount:
				current, pending = v, false
				if de != nil {
					t.Fatal(de)
				}
			case rejected[v]:
				pending = false
				if de != nil {
					t.Fatal(de)
				}
			default:
				pending, proposed = true, v
				if de == nil {
					t.Fatalf("step %d：应记争议", i)
				}
			}
		}
		n, net, at := fx.dayRow(id, d)
		if n != current.OrderCount || net != current.NetDiamonds || pending != (at == 0) {
			t.Fatalf("step=%d got=%d/%d/%d model=%+v/%v", i, n, net, at, current, pending)
		}
	}
}

// 裁决和重拉同时发生：不论谁先，结果都是上游最后给的 6 单、拉全、没有待裁决的。
func TestResolveRacesPull(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	base := bjtime.Day("2026-10-01")
	for i := 0; i < 20; i++ {
		d := base.AddDays(i)
		pull := func(n int64) error {
			return fx.store.saveFetched(ctx, id, d, d, map[bjtime.Day]Totals{d: tot(n, n*10)}, afterDay(d, int(n)))
		}
		if err := pull(5); err != nil {
			t.Fatal(err)
		}
		if err := pull(1); err == nil {
			t.Fatal("应记争议")
		}
		start := make(chan struct{})
		a, b := make(chan error, 1), make(chan error, 1)
		go func() { <-start; a <- pull(6) }()
		go func() {
			<-start
			_, err := fx.store.ResolveDisputes(ctx, DisputeSelection{ListingID: id, From: d, To: d}, ResolveAccept, nil)
			b <- err
		}()
		close(start)
		if err := <-a; err != nil {
			t.Fatal(err)
		}
		if err := <-b; err != nil && codeOf(err) != "not_found" {
			t.Fatal(err)
		}
		if n, _, at := fx.dayRow(id, d); n != 6 || !CompleteDay(d, at) || len(fx.disputes(DisputeFilter{OpenOnly: true})) != 0 {
			t.Fatal(i, n, at)
		}
	}
}

// 选法的组合由存储层自己核对：给了几样就同时满足几样，批次加日期也取交集（修之前只给批次加日期时日期被忽略，选中了
// 前一天）；只给日期、日期颠倒都不选。
func TestSelectionIsAnIntersection(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("A", "ok")
	first, other := fx.listing(acct, "pe", "101"), fx.listing(acct, "pe", "102")
	a := bjtime.Day("2026-11-01")
	b := a.AddDays(1)
	batches := map[int64]string{}
	for _, id := range []int64{first, other} {
		fx.saveAt(id, a, b, map[bjtime.Day]Totals{a: tot(5, 50), b: tot(6, 60)}, afterDay(b, 2))
		batches[id] = fx.saveAt(id, a, b, nil, afterDay(b, 4)).Batch
	}
	var ids []int64
	for _, d := range fx.disputes(DisputeFilter{OpenOnly: true}) {
		ids = append(ids, d.ID)
	}
	r, err := fx.store.ResolveDisputes(ctx, DisputeSelection{ListingID: first, IDs: ids, Batch: batches[first], From: b, To: b}, ResolveAccept, nil)
	if err != nil || len(r) != 1 || r[0].ListingID != first || r[0].Day != b {
		t.Fatal(r, err)
	}
	if _, err := fx.store.ResolveDisputes(ctx, DisputeSelection{Batch: batches[first], From: b, To: b}, ResolveAccept, nil); codeOf(err) != "not_found" {
		t.Fatalf("批次加日期取交集，那一天已经裁决了：%v", err)
	}
	fx.pulledToday()
	if r, err := fx.store.ResolveDisputes(ctx, DisputeSelection{Batch: batches[other], To: a}, ResolveKeep, nil); err != nil || len(r) != 1 || r[0].Day != a {
		t.Fatal(r, err)
	}
	for _, sel := range []DisputeSelection{{From: a, To: b}, {ListingID: other, From: b, To: a}} {
		if _, err := fx.store.ResolveDisputes(ctx, sel, ResolveAccept, nil); codeOf(err) != "bad_selection" {
			t.Errorf("%+v：%v", sel, err)
		}
	}
	if got := fx.disputes(DisputeFilter{Batch: batches[other], OpenOnly: true}); len(got) != 1 || got[0].Day != b {
		t.Fatalf("按批次列出：%+v", got)
	}
}

// 上架下限不看网易的上架时间：10-31 列表里还是审核中，11-04 看到已上架（网易说 11-01 上架），11-05 下架、上架时间清空。
// 下限始终是 10-31（最后一次确认它没上架的那天），11-01～11-03 的销售照样要拉。（修之前下限先是 11-01，下架清空时间后
// 变成 11-04，11-02 的 412,800 钻漏掉，成员拿了 100 分而应得 50 分。）
func TestListedBoundComesFromConfirmedUnlistedDay(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	observe := func(day bjtime.Day, status, online string) {
		t.Helper()
		fx.now = day.Start().Add(9 * time.Hour)
		if _, err := fx.cat.MirrorPartial(ctx, acct, "pc", []catalog.RemoteItem{{ItemID: "1234", Name: "新增", Status: status, OnlineTime: online}}); err != nil {
			t.Fatal(err)
		}
	}
	observe("2026-10-28", "reviewing", "")
	observe("2026-10-31", "reviewing", "")
	id := fx.listingOf(acct, "pc", "1234")
	bound := func() ListingStart {
		m, err := ListingStarts(ctx, fx.conn, []int64{id}, "2026-10-22")
		if err != nil {
			t.Fatal(err)
		}
		return m[id]
	}
	if st := bound(); !st.NeverListed {
		t.Fatalf("还没上架：%+v", st)
	}
	observe("2026-11-04", "online", "2026-11-01")
	if st := bound(); st.From != "2026-10-31" {
		t.Fatalf("定格成 10-31：%+v", st)
	}
	observe("2026-11-05", "offline", "")
	observe("2026-11-20", "online", "2026-11-20T09:00:00.000000+00:00")
	if st := bound(); st.From != "2026-10-31" {
		t.Fatalf("之后不再改：%+v", st)
	}
}

// 只在网易作品列表里看到过已上架的（第一次见到就已经上架的）没有下限：没有平台自己确认过的"没上架"。
func TestNoBoundWithoutConfirmedUnlistedDay(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	fx.now = bj("2026-11-04", 9, 0)
	if _, err := fx.cat.MirrorPartial(ctx, acct, "pe", []catalog.RemoteItem{{ItemID: "1", Status: "online", OnlineTime: "2026-11-01"}}); err != nil {
		t.Fatal(err)
	}
	id := fx.listingOf(acct, "pe", "1")
	if m, err := ListingStarts(ctx, fx.conn, []int64{id}, "2026-10-01"); err != nil || len(m) != 0 {
		t.Fatalf("%v %v", m, err)
	}
}

// listClock 是在读作品列表的途中把时钟往后拨的来源：23:59:59 开始取的列表，00:00:01 才拿到。
type listClock struct {
	*fakeSource
	fx *fixture
}

func (l listClock) ListItems(ctx context.Context, accountID int64, platform string) (ItemList, error) {
	l.fx.now = l.fx.now.Add(2 * time.Second)
	return l.fakeSource.ListItems(ctx, accountID, platform)
}

// 完整作品列表的时刻、确认没上架的那一天按开始取列表的时刻记：前一天 23:59:59 开始取、零点之后才拿到的列表，记成
// 23:59:59（不算零点以后的列表），列表里还没上架的作品记成前一天确认的。（修之前记成拿到的时刻，结算期结束前生成的
// 列表被当成期后的完整列表。）
func TestListTimesFollowTheFetchStart(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	key := fmt.Sprintf("%d/pc", acct)
	fx.source.items[key] = []catalog.RemoteItem{{ItemID: "9", Status: "reviewing"}}
	fx.syncer.Source = listClock{fx.source, fx}
	cutoff := bjtime.Day("2026-11-22").Start()
	fx.now = cutoff.Add(-3 * time.Second)
	if _, err := fx.syncer.RefreshListings(ctx, acct, nil); err != nil {
		t.Fatal(err)
	}
	times, err := catalog.CompleteListTimes(ctx, fx.conn)
	if err != nil {
		t.Fatal(err)
	}
	pc := times[catalog.AccountPlatform{AccountID: acct, Platform: "pc"}]
	if pc >= cutoff.Unix() || pc != cutoff.Unix()-1 {
		t.Fatalf("电脑版的列表：%d（零点 %d）", pc, cutoff.Unix())
	}
	l, err := fx.cat.GetListing(ctx, fx.listingOf(acct, "pc", "9"))
	if err != nil || l.UnlistedSeenDay != "2026-11-21" {
		t.Fatalf("%+v %v", l, err)
	}
}

// 已经从作品列表消失的作品可以按日期定向补拉：只拉到它消失的那天（消失当天上午还可能有销售），之后的不拉；消失那天
// 早于要拉的范围的不拉。定时任务、普通的手动拉取照旧不拉它。（修之前消失的作品人工也选不到，消失当天的销售补不回来。）
func TestVanishedListingCanBePulledUpToItsDay(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	gone := fx.listing(acct, "pe", "1")
	fx.listing(acct, "pe", "2")
	key := fmt.Sprintf("%d/pe", acct)
	fx.source.items[key] = fx.source.items[key][1:] // 1 号不在列表里了
	for _, h := range []int{13, 18} {
		fx.now = bj("2026-11-15", h, 0)
		fx.mirror(acct, "pe")
	}
	fx.now = bj("2026-12-07", 10, 0)
	if sum, err := fx.syncer.SyncNow(ctx, Filter{ListingIDs: []int64{gone}}, "2026-11-10", "2026-11-20", nil); err != nil || sum.Total != 0 {
		t.Fatalf("普通的手动拉取选不到：%+v %v", sum, err)
	}
	fx.source.takeCalls()
	sum, err := fx.syncer.SyncVanished(ctx, Filter{AccountID: acct}, "2026-11-10", "2026-11-20", nil)
	if err != nil || sum.Total != 1 || sum.Succeeded != 1 {
		t.Fatalf("%+v %v", sum, err)
	}
	if calls := fx.source.takeCalls(); fmt.Sprint(calls) != fmt.Sprintf("[%d/pe/1 2026-11-10~2026-11-15]", acct) {
		t.Fatalf("拉到消失那天：%v", calls)
	}
	if got := fx.incompleteDays(gone, "2026-11-10", "2026-11-15"); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	if sum, err := fx.syncer.SyncVanished(ctx, Filter{AccountID: acct}, "2026-11-16", "2026-11-20", nil); err != nil || sum.Total != 0 {
		t.Fatalf("消失之后的不拉：%+v %v", sum, err)
	}
	fx.runDue()
	for _, c := range fx.source.takeCalls() {
		if strings.HasPrefix(c, fmt.Sprintf("%d/pe/1 ", acct)) {
			t.Fatalf("定时任务不拉消失了的：%s", c)
		}
	}
	if got := fx.state(gone); got.SyncedTo != "2026-11-15" {
		t.Fatalf("拉取状态：%+v", got)
	}
}
