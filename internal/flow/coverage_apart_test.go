package flow

import (
	"context"
	"fmt"
	"testing"

	"arris/internal/bjtime"
)

// 拉取状态给界面看的覆盖情况：有没裁决的争议的日子只算争议（DisputedDays），不算缺失，也不打断"连续拉全到"；真没拉到的日子
// 照算缺失。争议裁决以后那一天按取数时刻正常判断。调度器用的 RecentCoverage 照旧把争议日当成没拉全。
func TestRecentCoverageKeepsDisputesApart(t *testing.T) {
	fx := newFixture(t) // 今天 2026-12-07
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	id := fx.listing(acct, "pe", "100")
	key := fmt.Sprintf("%d/pe/100", acct)
	today := bjtime.Of(fx.now)
	from := today.AddDays(-(RecentDays - 1))
	all := map[bjtime.Day]Totals{}
	for _, d := range bjtime.Range(from, today) {
		all[d] = Totals{OrderCount: 2, GrossDiamonds: 20, NetDiamonds: 20}
	}
	fx.source.data[key] = all
	if _, err := fx.syncer.SyncNow(ctx, Filter{ListingIDs: []int64{id}}, from, today, nil); err != nil {
		t.Fatal(err)
	}
	// 12-01 上游变少：记成争议；11-20 这一行删掉：真没拉到。
	disputed := bjtime.Day("2026-12-01")
	less := map[bjtime.Day]Totals{}
	for d, v := range all {
		less[d] = v
	}
	less[disputed] = Totals{OrderCount: 1, GrossDiamonds: 10, NetDiamonds: 10}
	fx.source.mu.Lock()
	fx.source.data[key] = less
	fx.source.mu.Unlock()
	if _, err := fx.syncer.SyncNow(ctx, Filter{ListingIDs: []int64{id}}, disputed, disputed, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.conn.Exec(`DELETE FROM flow_daily WHERE listing_id = ? AND day = '2026-11-20'`, id); err != nil {
		t.Fatal(err)
	}
	apart, err := fx.store.RecentCoverageDisputesApart(ctx, []int64{id}, today)
	if err != nil {
		t.Fatal(err)
	}
	if c := apart[id]; c.MissingDays != 1 || c.DisputedDays != 1 || c.CoveredThrough != "2026-11-19" {
		t.Fatalf("争议另算：%+v", c)
	}
	old, err := fx.store.RecentCoverage(ctx, []int64{id}, today)
	if err != nil {
		t.Fatal(err)
	}
	if c := old[id]; c.MissingDays != 2 {
		t.Fatalf("调度器用的照旧：%+v", c)
	}
	fx.pulledToday()
	if _, err := fx.store.ResolveDisputes(ctx, DisputeSelection{ListingID: id}, ResolveKeep, nil); err != nil {
		t.Fatal(err)
	}
	if apart, _ = fx.store.RecentCoverageDisputesApart(ctx, []int64{id}, today); apart[id].MissingDays != 1 || apart[id].DisputedDays != 0 {
		t.Fatalf("裁决之后：%+v", apart[id])
	}
}
