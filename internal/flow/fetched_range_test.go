package flow

import (
	"context"
	"slices"
	"testing"

	"arris/internal/bjtime"
)

// FetchedRange 分清"拉到了"和"还没拉到"：过去的日子要在那天结束以后取的才算；今天拉过就算，今天没拉过算没拉到；争议日只算
// 争议；从未上架的不用拉；一行都没有的全缺；范围的结尾超过今天时只看到今天。
func TestFetchedRangeTellsFetchedFromMissing(t *testing.T) {
	fx := newFixture(t) // 今天 2026-12-07
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	full := fx.listing(acct, "pe", "100")
	gappy := fx.listing(acct, "pe", "101")
	disputed := fx.listing(acct, "pe", "102")
	never := fx.listing(acct, "pe", "103")
	empty := fx.listing(acct, "pe", "104")
	if _, err := fx.conn.Exec(`UPDATE listings SET status = 'reviewing', online_time = NULL, ever_listed = 0 WHERE id = ?`, never); err != nil {
		t.Fatal(err)
	}
	row := func(listing int64, day string, fetchedAt int64, orders int64) {
		t.Helper()
		if _, err := fx.conn.Exec(`INSERT INTO flow_daily (listing_id, day, order_count, gross_diamonds, net_diamonds, fetched_at)
			VALUES (?, ?, ?, ?, ?, ?)`, listing, day, orders, orders*10, orders*10, fetchedAt); err != nil {
			t.Fatal(err)
		}
	}
	after := func(day string) int64 { return bjtime.Day(day).AddDays(1).Start().Unix() + 60 }
	todayAt := bj("2026-12-07", 1, 30).Unix()
	for _, d := range []string{"2026-12-03", "2026-12-04", "2026-12-05", "2026-12-06"} {
		row(full, d, after(d), 1)
		row(disputed, d, after(d), 1)
	}
	row(full, "2026-12-07", todayAt, 0)
	row(gappy, "2026-12-03", after("2026-12-03"), 2)
	row(gappy, "2026-12-04", bj("2026-12-04", 12, 0).Unix(), 2) // 当天中午取的：不算拉全
	row(gappy, "2026-12-06", after("2026-12-06"), 0)
	if _, err := fx.conn.Exec(`UPDATE flow_daily SET fetched_at = 0 WHERE listing_id = ? AND day = '2026-12-05'`, disputed); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.conn.Exec(`INSERT INTO flow_disputes (listing_id, day, kind, batch, old_order_count, old_refund_count,
		old_gross_diamonds, old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count,
		new_gross_diamonds, new_refund_diamonds, new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at)
		VALUES (?, '2026-12-05', 'shrunk', 'b', 1, 0, 10, 0, 10, 1, 0, 0, 0, 0, 0, 2, 0, 0)`, disputed); err != nil {
		t.Fatal(err)
	}

	got, err := fx.store.FetchedRange(ctx, []int64{full, gappy, disputed, never, empty}, "2026-12-03", "2026-12-21", "2026-12-07")
	if err != nil {
		t.Fatal(err)
	}
	days := func(ds ...string) []bjtime.Day {
		var out []bjtime.Day
		for _, d := range ds {
			out = append(out, bjtime.Day(d))
		}
		return out
	}
	check := func(name string, f RangeFetch, missing, disputedDays []bjtime.Day, rows int, at int64, neverListed bool) {
		t.Helper()
		if !slices.Equal(f.Missing, missing) || !slices.Equal(f.Disputed, disputedDays) || f.Rows != rows || f.TodayAt != at ||
			f.NeverListed != neverListed {
			t.Errorf("%s：%+v", name, f)
		}
	}
	check("每天都拉全了", got[full], nil, nil, 5, todayAt, false)
	check("有缺口", got[gappy], days("2026-12-04", "2026-12-05", "2026-12-07"), nil, 3, 0, false)
	check("争议日", got[disputed], days("2026-12-07"), days("2026-12-05"), 4, 0, false)
	check("从未上架", got[never], nil, nil, 0, 0, true)
	check("一行都没有", got[empty], days("2026-12-03", "2026-12-04", "2026-12-05", "2026-12-06", "2026-12-07"), nil, 0, 0, false)

	// 范围整个在今天以后：什么都不看。
	got, err = fx.store.FetchedRange(ctx, []int64{full}, "2026-12-08", "2026-12-09", "2026-12-07")
	if err != nil || len(got) != 1 || got[full].Rows != 0 || got[full].Missing != nil {
		t.Fatalf("今天以后：%+v %v", got, err)
	}
}
