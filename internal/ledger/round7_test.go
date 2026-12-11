package ledger

import (
	"context"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/flow"
)

// 账本与流水的又一组新发现 1、3（见下面各条）落在账本的样子。复现测试原来断言的是修之前的
// 错误表现，这里改成断言修好之后的表现。2026-11 结算期是 10-23 ~ 11-21，时钟在 12-07。

// 新发现 1：旧期已算（11-21 一单 100 钻，成员 50）；上游把它挪到 11-22。管理员对旧期"重新拉取这一期"（窗口只到 11-21）：
// 同一次任务里接着拉到今天，11-22 的变多当场挂成关联日（修之前 0 个，当场保留之后两期各算一次）。裁决时看得到它；新期默认
// 计算被拦；采用上游的之后新期照常算（成员 50），旧期定格的 50 有了 drift。
func TestPeriodResyncSeesTheMoveBeforeKeep(t *testing.T) {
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
	moved := map[bjtime.Day]flow.Totals{b: {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}}
	if sum := w.pull(id, w.period.StartDay, w.period.EndDay, moved); sum.Failed != 1 { // 重新拉取这一期：只到 11-21
		t.Fatalf("%+v", sum)
	}
	open, _ := w.fl.Disputes(ctx, flow.DisputeFilter{OpenOnly: true})
	links, _ := flow.DisputeLinksOf(ctx, w.conn, open[0].Batch)
	if len(open) != 1 || open[0].Day != a || len(links) != 1 || links[0].Day != b || links[0].OldOrderCount != 0 || links[0].NewOrderCount != 1 {
		t.Fatalf("裁决时看到：%+v %+v", open, links)
	}
	next, err := w.svc.CreatePeriod(ctx, 2026, 12, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.now = next.EndDay.AddDays(2).Start()
	w.completeLists()
	w.pull(id, b.AddDays(1), next.EndDay, nil)
	w.pull(other, next.StartDay, next.EndDay, moved)
	if err := w.svc.SetBankAmount(ctx, next.ID, w.account["账号 1"], "pe", p64(100), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Calculate(ctx, next.ID, nil); codeOf(err) != "flow_incomplete" {
		t.Fatalf("新期默认计算要拦：%v", err)
	}
	open, _ = w.fl.Disputes(ctx, flow.DisputeFilter{OpenOnly: true})
	if _, err := w.fl.ResolveDisputesSeen(ctx, flow.DisputeSelection{Batch: open[0].Batch}, map[int64]int64{open[0].ID: open[0].Version},
		flow.ResolveAccept, nil); err != nil {
		t.Fatal(err)
	}
	if r, err := w.svc.Calculate(ctx, next.ID, nil); err != nil || r.DistributableFen != 50 {
		t.Fatalf("新期：%+v %v", r, err)
	}
	if !w.check(w.detail(), "账号 1", "pe").Drift.Changed() {
		t.Fatal("旧期定格之后 11-21 变成 0 单，应有 drift")
	}
}

// 新发现 3：电脑版新作品 10-31 确认没上架、11-04 看见上架（下限 10-31），11-10 有 1 单；上游丢了它，管理员保留；再"重新
// 拉取这一期"（窗口不按下限截）。下限之前的 10-23 ~ 10-30 本来免查，不记相邻日不可信的争议（修之前记了 8 条、拦默认计算）：
// 这次拉取没有争议，默认计算照常。
func TestUntrustedSkipsDaysBeforeListingBound(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	account := w.account["账号 1"]
	orig := w.now
	for _, o := range []struct {
		day, status, online string
	}{{"2026-10-31", "reviewing", ""}, {"2026-11-04", "online", "2026-11-04"}} {
		w.now = bjtime.Day(o.day).Start().Add(9 * time.Hour)
		if _, err := w.cat.MirrorPartial(ctx, account, "pc", []catalog.RemoteItem{{ItemID: "1234", Name: "新增", Status: o.status, OnlineTime: o.online}}); err != nil {
			t.Fatal(err)
		}
	}
	w.now = orig
	var id int64
	if err := w.conn.QueryRow(`SELECT id FROM listings WHERE item_id = '1234'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	w.pull(id, "2026-10-31", w.period.EndDay, map[bjtime.Day]flow.Totals{"2026-11-10": {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}})
	w.setBank("账号 1", "pc", 100)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatalf("准备：%v", err)
	}
	w.now = w.now.Add(time.Hour)
	if sum := w.pull(id, w.period.StartDay, w.period.EndDay, nil); sum.Failed != 1 {
		t.Fatalf("11-10 应成争议：%+v", sum)
	}
	open, _ := w.fl.Disputes(ctx, flow.DisputeFilter{OpenOnly: true})
	if _, err := w.fl.ResolveDisputesSeen(ctx, flow.DisputeSelection{IDs: []int64{open[0].ID}}, map[int64]int64{open[0].ID: open[0].Version},
		flow.ResolveKeep, nil); err != nil {
		t.Fatal(err)
	}
	w.now = w.now.Add(time.Hour)
	sum := w.pull(id, w.period.StartDay, w.period.EndDay, nil)
	open, _ = w.fl.Disputes(ctx, flow.DisputeFilter{OpenOnly: true})
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil || len(open) != 0 || sum.Failed != 0 {
		t.Fatalf("没裁决 %+v；%+v；默认计算 %v", open, sum, err)
	}
	// 下限以后没拉全的日子照样记：删掉 11-05 那一行再拉，11-05 是相邻日不可信的争议。
	w.exec(`DELETE FROM flow_daily WHERE listing_id = ? AND day = '2026-11-05'`, id)
	w.now = w.now.Add(time.Hour)
	w.pull(id, w.period.StartDay, w.period.EndDay, nil)
	open, _ = w.fl.Disputes(ctx, flow.DisputeFilter{OpenOnly: true})
	if len(open) != 1 || open[0].Day != "2026-11-05" || open[0].Kind != flow.DisputeUntrusted {
		t.Fatalf("%+v", open)
	}
}

// repulled 同调度器刚把库里每个有没裁决争议的"组件 × 平台"从最早的争议日之后一直拉到今天（上游没变）：那些日子库里有的行
// 取数时刻刷新成此刻、没有的补一行 0 单，挂着的争议记成此刻又看到了一次候选值。
func (w *world) repulled() {
	w.t.Helper()
	now := w.now.Unix()
	rows, err := w.conn.Query(`SELECT listing_id, MIN(day) FROM flow_disputes WHERE resolution IS NULL GROUP BY listing_id`)
	if err != nil {
		w.t.Fatal(err)
	}
	first := map[int64]bjtime.Day{}
	for rows.Next() {
		var id int64
		var day string
		if err := rows.Scan(&id, &day); err != nil {
			w.t.Fatal(err)
		}
		first[id] = bjtime.Day(day)
	}
	rows.Close()
	for id, day := range first {
		w.exec(`UPDATE flow_daily SET fetched_at = MAX(fetched_at, ?) WHERE listing_id = ? AND day > ? AND fetched_at > 0`, now, id, string(day))
		w.exec(`UPDATE flow_disputes SET new_fetched_at = MAX(new_fetched_at, ?) WHERE listing_id = ? AND resolution IS NULL AND day > ?`,
			now, id, string(day))
		for _, d := range bjtime.Range(day.AddDays(1), bjtime.Of(w.now)) {
			w.exec(`INSERT INTO flow_daily (listing_id, day, order_count, refund_count, gross_diamonds, refund_diamonds, net_diamonds,
				fetched_at, seen_since) VALUES (?, ?, 0, 0, 0, 0, 0, ?, ?) ON CONFLICT DO NOTHING`, id, string(d), now, now)
		}
	}
}
