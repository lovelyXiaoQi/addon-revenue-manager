package flow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/catalog"
)

// 重拉时比库里少的日子记成争议、等人裁决。

func tot(n, net int64) Totals { return Totals{OrderCount: n, GrossDiamonds: net, NetDiamonds: net} }

// afterDay 是 day 结束以后的某个时刻（在它开始取的数算拉全）。
func afterDay(day bjtime.Day, minutes int) int64 {
	return day.AddDays(1).Start().Add(time.Duration(minutes) * time.Minute).Unix()
}

func (fx *fixture) disputes(f DisputeFilter) []Dispute {
	fx.t.Helper()
	list, err := fx.store.Disputes(context.Background(), f)
	if err != nil {
		fx.t.Fatal(err)
	}
	return list
}

// 开头一天从 1 单变成 0 单：库里的值保留、这一天算没拉全、记一条争议（开头一段变成零单）；同一次拉回来的别的日子照常
// 存（同单数改金额、新增的订单）。（修之前整次不写、旧行照样算拉全，同一批的补单退款也一起丢了。）
func TestLeadingZeroBecomesDispute(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	a, b, c := bjtime.Day("2026-11-01"), bjtime.Day("2026-11-02"), bjtime.Day("2026-11-03")
	if err := fx.store.saveFetched(ctx, id, a, c, map[bjtime.Day]Totals{a: tot(1, 20), b: tot(2, 60)}, afterDay(c, 1)); err != nil {
		t.Fatal(err)
	}
	err := fx.store.saveFetched(ctx, id, a, c, map[bjtime.Day]Totals{b: tot(2, 30), c: tot(1, 20)}, afterDay(c, 10))
	var disputed *DisputeError
	if !errors.As(err, &disputed) || err.Error() != "2026-11-01 库里 1 单、上游 0 单，已记为待核对" || disputed.Batch == "" {
		t.Fatalf("%v", err)
	}
	if _, an, _ := fx.dayRow(id, a); an != 20 || fmt.Sprint(fx.incompleteDays(id, string(a), string(c))) != "[2026-11-01]" {
		t.Fatalf("库里保留、算没拉全：%d %v", an, fx.incompleteDays(id, string(a), string(c)))
	}
	if _, bn, _ := fx.dayRow(id, b); bn != 30 {
		t.Fatalf("同一批的别的日子照常存：%d", bn)
	}
	if _, cn, _ := fx.dayRow(id, c); cn != 20 {
		t.Fatalf("新增的订单照常存：%d", cn)
	}
	list := fx.disputes(DisputeFilter{OpenOnly: true})
	if len(list) != 1 || list[0].Kind != DisputeLeadZero || list[0].Day != a || list[0].Stored != tot(1, 20) ||
		list[0].Upstream != (Totals{}) || list[0].Batch != disputed.Batch || list[0].UpstreamAt != afterDay(c, 10) {
		t.Fatalf("%+v", list)
	}
	// 整段为空：同一套规则，种类是 empty。
	err = fx.store.saveFetched(ctx, id, a, c, nil, afterDay(c, 20))
	if !errors.As(err, &disputed) || len(disputed.Days) != 3 || disputed.Days[0].Kind != DisputeEmpty {
		t.Fatalf("%v", err)
	}
	if n := len(fx.disputes(DisputeFilter{OpenOnly: true})); n != 3 {
		t.Fatalf("同一天只有一条没裁决的：%d", n)
	}
}

// 开头一段零单里已经有争议（网易多半取不到那么早的了）：这一段里库里本来没有的日子不写成"拉全了、0 单"。
func TestSuspiciousLeadDoesNotFillGapsWithZero(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	a, b, c := bjtime.Day("2026-11-01"), bjtime.Day("2026-11-02"), bjtime.Day("2026-11-03")
	if err := fx.store.saveFetched(ctx, id, b, b, map[bjtime.Day]Totals{b: tot(1, 10)}, afterDay(c, 1)); err != nil {
		t.Fatal(err)
	}
	if err := fx.store.saveFetched(ctx, id, a, c, map[bjtime.Day]Totals{c: tot(1, 10)}, afterDay(c, 2)); err == nil {
		t.Fatal("应有争议")
	}
	if missing := fx.incompleteDays(id, string(a), string(c)); fmt.Sprint(missing) != "[2026-11-01 2026-11-02]" {
		t.Fatalf("%v", missing)
	}
}

// 一笔订单从 B 天挪到 C 天，重拉四次：B 天的争议只有一条（每次更新它），C 天的增加照常写进去；按那次拉取整组采用以后
// 总数对（80），B 天重新算拉全。（修之前 B 保留旧值、C 按新值写，总数一直是 110，没有采纳的入口。）
func TestAcceptingTheBatchFixesAMovedOrder(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	a, b, c := bjtime.Day("2026-11-01"), bjtime.Day("2026-11-02"), bjtime.Day("2026-11-03")
	if err := fx.store.saveFetched(ctx, id, a, c, map[bjtime.Day]Totals{a: tot(1, 20), b: tot(2, 60)}, afterDay(c, 1)); err != nil {
		t.Fatal(err)
	}
	moved := map[bjtime.Day]Totals{a: tot(1, 20), b: tot(1, 30), c: tot(1, 30)}
	var last *DisputeError
	for i := range 4 {
		if err := fx.store.saveFetched(ctx, id, a, c, moved, afterDay(c, 10+i)); !errors.As(err, &last) {
			t.Fatalf("第 %d 次：%v", i, err)
		}
	}
	if got := fx.netOf(id, string(a), string(c)); got != 110 {
		t.Fatalf("裁决之前：%d", got)
	}
	list := fx.disputes(DisputeFilter{OpenOnly: true})
	if len(list) != 1 || list[0].Batch != last.Batch || list[0].FirstSeenAt == 0 || list[0].LastSeenAt < list[0].FirstSeenAt {
		t.Fatalf("%+v", list)
	}
	if _, err := fx.conn.Exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at)
		VALUES (7, 'admin', '管理员', 'x', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	by := int64(7)
	res, err := fx.store.ResolveDisputes(ctx, DisputeSelection{Batch: last.Batch}, ResolveAccept, &by)
	if err != nil || len(res) != 1 || res[0].Before != tot(2, 60) || res[0].After != tot(1, 30) || res[0].CompleteBefore ||
		!res[0].CompleteAfter || res[0].Resolution != ResolveAccept || *res[0].ResolvedBy != 7 {
		t.Fatalf("%+v %v", res, err)
	}
	if got := fx.netOf(id, string(a), string(c)); got != 80 {
		t.Fatalf("采用以后：%d", got)
	}
	if missing := fx.incompleteDays(id, string(a), string(c)); len(missing) != 0 {
		t.Fatalf("%v", missing)
	}
	// 再拉一次同样的：没有争议了。
	if err := fx.store.saveFetched(ctx, id, a, c, moved, afterDay(c, 30)); err != nil {
		t.Fatal(err)
	}
}

// 保留库里的：这一天重新算拉全；上游以后还给同一个值不报、不覆盖；给了别的（还是比库里少的）值再报。
func TestKeepingRemembersTheRejectedValue(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	d := bjtime.Day("2026-11-01")
	if err := fx.store.saveFetched(ctx, id, d, d, map[bjtime.Day]Totals{d: tot(10, 1000)}, afterDay(d, 1)); err != nil {
		t.Fatal(err)
	}
	one := map[bjtime.Day]Totals{d: tot(1, 100)}
	if err := fx.store.saveFetched(ctx, id, d, d, one, afterDay(d, 2)); err == nil {
		t.Fatal("应有争议")
	}
	fx.pulledToday()
	res, err := fx.store.ResolveDisputes(ctx, DisputeSelection{ListingID: id, From: d, To: d}, ResolveKeep, nil)
	if err != nil || len(res) != 1 || res[0].After != tot(10, 1000) || !res[0].CompleteAfter {
		t.Fatalf("%+v %v", res, err)
	}
	if err := fx.store.saveFetched(ctx, id, d, d, one, afterDay(d, 3)); err != nil {
		t.Fatalf("否掉的值再来：%v", err)
	}
	if _, net, at := fx.dayRow(id, d); net != 1000 || !CompleteDay(d, at) {
		t.Fatalf("不覆盖、照样拉全：%d %d", net, at)
	}
	if err := fx.store.saveFetched(ctx, id, d, d, map[bjtime.Day]Totals{d: tot(2, 200)}, afterDay(d, 4)); err == nil {
		t.Fatal("别的值再报")
	}
	if n := len(fx.disputes(DisputeFilter{OpenOnly: true})); n != 1 {
		t.Fatalf("%d", n)
	}
}

// 没裁决之前上游又给回了不少于库里的数：照常写进去，这一条自动了结（没有裁决人），这一天重新算拉全。
func TestDisputeIsSupersededWhenUpstreamAgreesAgain(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	d := bjtime.Day("2026-11-01")
	fx.store.saveFetched(ctx, id, d, d, map[bjtime.Day]Totals{d: tot(3, 300)}, afterDay(d, 1))
	fx.store.saveFetched(ctx, id, d, d, map[bjtime.Day]Totals{d: tot(1, 100)}, afterDay(d, 2))
	if err := fx.store.saveFetched(ctx, id, d, d, map[bjtime.Day]Totals{d: tot(3, 300)}, afterDay(d, 3)); err != nil {
		t.Fatal(err)
	}
	list := fx.disputes(DisputeFilter{})
	if len(list) != 1 || list[0].Resolution != ResolveSuperseded || list[0].ResolvedBy != nil || len(fx.incompleteDays(id, string(d), string(d))) != 0 {
		t.Fatalf("%+v", list)
	}
}

// 为补缺口延长的窗口里有一天变少了（记成争议），退回平时的窗口拉成功了：争议还在、那天还算没拉全，拉取状态的
// "最近的错误"照样写着还有几天待核对。（修之前短窗口成功把最近的错误清掉了，看不出还有问题。）
func TestShortWindowSuccessKeepsDisputeVisible(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("A", "ok")
	l := fx.listing(acct, "pe", "1")
	fx.everyDay(acct, "pe", "1", "2026-09-01", "2026-12-31")
	fx.at("2026-12-07", 2, 0)
	key := fmt.Sprintf("%d/pe/1", acct)
	fx.source.mu.Lock()
	delete(fx.source.data[key], "2026-11-20") // 网易这次少给了 11-20 那一单
	fx.source.mu.Unlock()
	fx.dropDay(l, "2026-11-15") // 有个缺口：下一轮往前延长到 11-15
	fx.at("2026-12-07", 2, 31)
	st := fx.state(l)
	if st.Failures != 0 || st.LastError != "1 天待核对（最早 2026-11-20）" {
		t.Fatalf("%+v", st)
	}
	if missing := fx.incompleteDays(l, "2026-11-20", "2026-11-20"); len(missing) != 1 {
		t.Fatalf("%v", missing)
	}
	if n := len(fx.disputes(DisputeFilter{OpenOnly: true})); n != 1 {
		t.Fatalf("%d", n)
	}
}

// 列出：按日期段（比如一个结算期）、账号、平台、上架项筛，可以只要没裁决的。裁决：没选、裁决写错、选中的都已经裁决了，报错。
func TestListAndResolveDisputes(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	a1, a2 := fx.account("A", "ok"), fx.account("B", "ok")
	pe, pc, other := fx.listing(a1, "pe", "1"), fx.listing(a1, "pc", "2"), fx.listing(a2, "pe", "3")
	d1, d2 := bjtime.Day("2026-10-30"), bjtime.Day("2026-11-05")
	for _, l := range []int64{pe, pc, other} {
		for _, d := range []bjtime.Day{d1, d2} {
			fx.store.saveFetched(ctx, l, d, d, map[bjtime.Day]Totals{d: tot(2, 20)}, afterDay(d, 1))
			fx.store.saveFetched(ctx, l, d, d, map[bjtime.Day]Totals{d: tot(1, 10)}, afterDay(d, 2))
		}
	}
	count := func(f DisputeFilter) int { return len(fx.disputes(f)) }
	if count(DisputeFilter{}) != 6 || count(DisputeFilter{AccountID: a1}) != 4 || count(DisputeFilter{AccountID: a1, Platform: "pc"}) != 2 ||
		count(DisputeFilter{From: "2026-10-23", To: "2026-11-01"}) != 3 || count(DisputeFilter{ListingIDs: []int64{other}}) != 2 {
		t.Fatal("筛选不对")
	}
	if _, err := fx.store.ResolveDisputes(ctx, DisputeSelection{}, ResolveKeep, nil); codeOf(err) != "bad_selection" {
		t.Fatalf("%v", err)
	}
	if _, err := fx.store.ResolveDisputes(ctx, DisputeSelection{ListingID: pe}, "maybe", nil); codeOf(err) != "bad_decision" {
		t.Fatalf("%v", err)
	}
	fx.pulledToday()
	res, err := fx.store.ResolveDisputes(ctx, DisputeSelection{ListingID: pe, From: d2, To: d2}, ResolveKeep, nil)
	if err != nil || len(res) != 1 || res[0].Day != d2 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := fx.store.ResolveDisputes(ctx, DisputeSelection{IDs: []int64{res[0].ID}}, ResolveAccept, nil); codeOf(err) != "not_found" {
		t.Fatalf("已经裁决了的：%v", err)
	}
	if count(DisputeFilter{OpenOnly: true}) != 5 {
		t.Fatal("只裁决了一条")
	}
}

func codeOf(err error) string {
	if e, ok := apperr.As(err); ok {
		return e.Code
	}
	return ""
}

// 取数时刻为 0（不明）先判掉：哪一天都不算拉全，今天也不算"拉过"。（修之前 1969-12-31 配 0 算拉全，今天有一行 0 也算覆盖到今天。）
func TestZeroFetchTimeIsUnknown(t *testing.T) {
	if CompleteDay("1969-12-31", 0) || CompleteDay("2026-12-01", 0) {
		t.Fatal("0 不算拉全")
	}
	fx := newFixture(t)
	id := fx.listing(fx.account("A", "ok"), "pe", "1")
	d := bjtime.Day("2026-11-21")
	if err := fx.store.SaveRange(context.Background(), id, d.AddDays(-61), d, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.conn.Exec(`UPDATE flow_daily SET fetched_at = 0 WHERE listing_id = ? AND day = ?`, id, string(d)); err != nil {
		t.Fatal(err)
	}
	if got := fx.coverageOf(string(d), id)[id]; got.CoveredThrough != d.AddDays(-1) {
		t.Fatalf("今天取数时刻不明：%+v", got)
	}
}

// 9 月的结算期：手机版算过了，电脑版没录到账、一点流水都没拉到（待核对）：它在 120 天以内，补缺口照样往前延到这一期。
// （修之前只看有流水的没算平台，补缺口最远只到 62 天前，这一期永远补不上。）
func TestUnverifiedPeriodIsCaughtUp(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("A", "ok")
	fx.listing(acct, "pe", "1")
	fx.listing(acct, "pc", "2")
	fx.addPeriod(2026, 9, "2026-08-23", "2026-09-21", acct)
	today := bjtime.Day("2026-12-07")
	if h, err := fx.store.catchUpFrom(context.Background(), today, today.AddDays(-29)); err != nil || h != "2026-08-23" {
		t.Fatalf("%s %v", h, err)
	}
}

// 有订单的流水写进来，上架项就记上"曾经上架过"：之后网易把上架时间清空，也不按从未上架处理。
func TestOrdersMarkTheListingAsListed(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("A", "ok")
	key := fmt.Sprintf("%d/pe", acct)
	fx.source.items[key] = []catalog.RemoteItem{{ItemID: "1", Status: "reviewing"}}
	fx.mirror(acct, "pe")
	id := fx.listingOf(acct, "pe", "1")
	d := bjtime.Day("2026-11-01")
	if err := fx.store.saveFetched(context.Background(), id, d, d, map[bjtime.Day]Totals{d: tot(1, 10)}, afterDay(d, 1)); err != nil {
		t.Fatal(err)
	}
	l, err := fx.cat.GetListing(context.Background(), id)
	if err != nil || !l.EverListed || l.NeverListed() || strings.TrimSpace(l.OnlineTime) != "" {
		t.Fatalf("%+v %v", l, err)
	}
}
