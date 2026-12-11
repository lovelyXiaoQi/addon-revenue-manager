package flow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"arris/internal/bjtime"
)

func TestSumListings(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	a, b, c := fx.listing(acct, "pe", "1"), fx.listing(acct, "pc", "1"), fx.listing(acct, "pe", "2")
	save := func(listing int64, from, to bjtime.Day, days map[bjtime.Day]Totals) {
		t.Helper()
		if err := fx.store.SaveRange(ctx, listing, from, to, days); err != nil {
			t.Fatal(err)
		}
	}
	save(a, "2026-11-01", "2026-11-03", map[bjtime.Day]Totals{
		"2026-11-01": {OrderCount: 2, GrossDiamonds: 600, NetDiamonds: 600},
		"2026-11-03": {OrderCount: 1, RefundCount: 1, GrossDiamonds: 300, RefundDiamonds: 300},
	})
	save(b, "2026-11-02", "2026-11-02", nil) // 拉过、确实是 0
	save(c, "2026-11-01", "2026-11-01", map[bjtime.Day]Totals{"2026-11-01": {OrderCount: 9, GrossDiamonds: 9000, NetDiamonds: 9000}})

	got, err := fx.store.SumListings(ctx, []int64{a, b}, "2026-11-01", "2026-11-30")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[a] != (Totals{OrderCount: 3, RefundCount: 1, GrossDiamonds: 900, RefundDiamonds: 300, NetDiamonds: 600}) ||
		got[b] != (Totals{}) {
		t.Fatalf("只算给的两个，拉过是 0 的也在结果里：%+v", got)
	}
	// 与 SumByListing 对得上；日期两端都算。
	all, err := fx.store.SumByListing(ctx, fx.conn, "2026-11-01", "2026-11-03")
	if err != nil {
		t.Fatal(err)
	}
	one, _ := fx.store.SumListings(ctx, []int64{a, b, c}, "2026-11-01", "2026-11-03")
	if len(one) != 3 || one[a] != all[a] || one[c] != all[c] {
		t.Fatalf("%+v / %+v", one, all)
	}
	if only, _ := fx.store.SumListings(ctx, []int64{a}, "2026-11-02", "2026-11-02"); len(only) != 1 || only[a] != (Totals{}) {
		t.Fatalf("范围里只有补的 0：%+v", only)
	}
	if none, err := fx.store.SumListings(ctx, nil, "2026-11-01", "2026-11-30"); err != nil || len(none) != 0 {
		t.Fatalf("没给 listing：%+v, %v", none, err)
	}
	if none, _ := fx.store.SumListings(ctx, []int64{a}, "2026-12-01", "2026-12-31"); len(none) != 0 {
		t.Fatalf("范围外：%+v", none)
	}
}

func TestDailyRows(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	a, b, c := fx.listing(acct, "pe", "1"), fx.listing(acct, "pc", "1"), fx.listing(acct, "pe", "2")
	save := func(listing int64, from, to bjtime.Day, days map[bjtime.Day]Totals) {
		t.Helper()
		if err := fx.store.SaveRange(ctx, listing, from, to, days); err != nil {
			t.Fatal(err)
		}
	}
	refundOnly := Totals{RefundCount: 1, RefundDiamonds: 300, NetDiamonds: -300}
	save(a, "2026-11-01", "2026-11-03", map[bjtime.Day]Totals{
		"2026-11-01": {OrderCount: 2, GrossDiamonds: 600, NetDiamonds: 600},
		"2026-11-03": refundOnly, // 只有退款的一天也算有数字
	})
	save(b, "2026-11-01", "2026-11-02", map[bjtime.Day]Totals{"2026-11-02": {OrderCount: 1, GrossDiamonds: 5, NetDiamonds: 5}})
	save(c, "2026-11-01", "2026-11-01", map[bjtime.Day]Totals{"2026-11-01": {OrderCount: 9, GrossDiamonds: 9000, NetDiamonds: 9000}})

	got, err := fx.store.DailyRows(ctx, []int64{b, a}, "2026-11-01", "2026-11-30")
	if err != nil {
		t.Fatal(err)
	}
	// 按日期、listing 排；拉过、全是 0 的日子（a 的 11-02，b 的 11-01）不列；没给的 c 不列。
	want := []ListingDay{
		{ListingID: a, Day: "2026-11-01", Totals: Totals{OrderCount: 2, GrossDiamonds: 600, NetDiamonds: 600}},
		{ListingID: b, Day: "2026-11-02", Totals: Totals{OrderCount: 1, GrossDiamonds: 5, NetDiamonds: 5}},
		{ListingID: a, Day: "2026-11-03", Totals: refundOnly},
	}
	if a > b {
		t.Fatalf("测试假设 a 的 ID 比 b 小：%d %d", a, b)
	}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 行：%+v, want %+v", i, got[i], want[i])
		}
	}
	// 日期两端都含；范围外的不列。
	if got, _ := fx.store.DailyRows(ctx, []int64{a, b, c}, "2026-11-02", "2026-11-03"); len(got) != 2 || got[0].ListingID != b ||
		got[1].Day != "2026-11-03" {
		t.Fatalf("[11-02, 11-03]：%+v", got)
	}
	if got, err := fx.store.DailyRows(ctx, []int64{a}, "2026-12-01", "2026-12-31"); err != nil || len(got) != 0 {
		t.Fatalf("范围外：%+v, %v", got, err)
	}
	if got, err := fx.store.DailyRows(ctx, nil, "2026-11-01", "2026-11-30"); err != nil || got != nil {
		t.Fatalf("没给 listing：%+v, %v", got, err)
	}
}

func TestFinishedRuns(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	other := fx.account("账号 2", "ok")
	for _, r := range []struct {
		kind     string
		account  int64
		started  int64
		finished any
	}{
		{"schedule", acct, 1000, 1010},
		{"schedule", other, 1001, 1020},
		{"schedule", acct, 2000, nil}, // 还在跑
		{"backfill", acct, 1500, 1600},
		{"schedule", acct, 3000, 3005},
	} {
		if _, err := fx.conn.Exec(`INSERT INTO sync_runs (kind, account_id, started_at, finished_at, total, succeeded, failed)
			VALUES (?, ?, ?, ?, 2, 1, 1)`, r.kind, r.account, r.started, r.finished); err != nil {
			t.Fatal(err)
		}
	}
	runs, err := fx.store.FinishedRuns(ctx, "schedule", 1000, 3000, 10)
	if err != nil {
		t.Fatal(err)
	}
	// [1000, 3000)：不含还在跑的、不含 3000 那条、不含别的种类；新的在前。
	if len(runs) != 2 || runs[0].StartedAt != 1001 || runs[0].AccountID != other || runs[0].FinishedAt != 1020 ||
		runs[1].StartedAt != 1000 || runs[0].Total != 2 || runs[0].Succeeded != 1 || runs[0].Failed != 1 {
		t.Fatalf("%+v", runs)
	}
	if runs, _ := fx.store.FinishedRuns(ctx, "schedule", 0, 10_000, 1); len(runs) != 1 || runs[0].StartedAt != 3000 {
		t.Fatalf("limit：%+v", runs)
	}
	if runs, _ := fx.store.FinishedRuns(ctx, "backfill", 0, 10_000, 0); len(runs) != 1 || runs[0].Kind != "backfill" {
		t.Fatalf("backfill：%+v", runs)
	}
}

// PruneRuns 只删开始时间早于保留期、已经结束的记录（正好在边界上的留着），还在跑的不删，返回删了几条。
func TestPruneRuns(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	cutoff := fx.now.Add(-400 * 24 * time.Hour).Unix()
	for _, r := range []struct {
		started  int64
		finished any
	}{
		{cutoff - 1, cutoff + 30}, // 删
		{cutoff - 5000, nil},      // 还在跑：不删
		{cutoff, cutoff + 30},     // 正好在边界上：留
		{fx.now.Unix() - 60, fx.now.Unix()},
	} {
		if _, err := fx.conn.Exec(`INSERT INTO sync_runs (kind, account_id, started_at, finished_at) VALUES ('schedule', ?, ?, ?)`,
			acct, r.started, r.finished); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := fx.store.PruneRuns(ctx, 400*24*time.Hour); err != nil || n != 1 {
		t.Fatalf("PruneRuns = %d, %v", n, err)
	}
	var left []int64
	rows, err := fx.conn.Query(`SELECT started_at FROM sync_runs ORDER BY started_at`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var at int64
		if err := rows.Scan(&at); err != nil {
			t.Fatal(err)
		}
		left = append(left, at)
	}
	if fmt.Sprint(left) != fmt.Sprint([]int64{cutoff - 5000, cutoff, fx.now.Unix() - 60}) {
		t.Fatalf("留下的：%v", left)
	}
	if n, err := fx.store.PruneRuns(ctx, 400*24*time.Hour); err != nil || n != 0 {
		t.Fatalf("再清一次：%d, %v", n, err)
	}
}

// 由人发起的拉取带着后台任务编号（WithJob）：这次写下的拉取记录（流水的、作品列表的）都记着它，能按编号找回来；
// 定时的没有编号。拉取记录带着发起人现在的显示名。
func TestRunsCarryTheJobAndTheRequesterName(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	other := fx.account("账号 2", "ok")
	fx.listing(acct, "pe", "100")
	fx.listing(other, "pe", "200")
	res, err := fx.conn.Exec(`INSERT INTO users (username, display_name, password_hash, created_at, updated_at)
		VALUES ('frank', '小D', 'x', 0, 0)`)
	if err != nil {
		t.Fatal(err)
	}
	by, _ := res.LastInsertId()

	fx.runDue() // 定时的：没有编号、没有发起人
	if _, err := fx.syncer.SyncNow(WithJob(ctx, "job-a"), Filter{}, "", "", &by); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.syncer.RefreshListings(WithJob(ctx, "job-b"), acct, &by); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.syncer.SyncNow(ctx, Filter{AccountID: acct}, "", "", &by); err != nil { // 没带编号
		t.Fatal(err)
	}

	runs, err := fx.store.RecentRuns(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	jobs := map[string]int{}
	for _, r := range runs {
		jobs[r.JobID]++
		if r.RequestedBy == 0 && (r.RequestedByName != "" || r.JobID != "") || r.RequestedBy == by && r.RequestedByName != "小D" {
			t.Fatalf("发起人、编号：%+v", r)
		}
	}
	if jobs["job-a"] != 2 || jobs["job-b"] != 1 || jobs[""] != len(runs)-3 {
		t.Fatalf("按编号：%v", jobs)
	}
	a, err := fx.store.RunsOfJob(ctx, "job-a")
	if err != nil || len(a) != 2 || a[0].Kind != "manual" || a[0].ID > a[1].ID || a[0].RequestedByName != "小D" ||
		a[0].FinishedAt == 0 {
		t.Fatalf("job-a：%+v %v", a, err)
	}
	if b, _ := fx.store.RunsOfJob(ctx, "job-b"); len(b) != 1 || b[0].Kind != "listings" || b[0].AccountID != acct || b[0].Total != 2 {
		t.Fatalf("job-b：%+v", b)
	}
	if none, err := fx.store.RunsOfJob(ctx, "nope"); err != nil || none == nil || len(none) != 0 {
		t.Fatalf("没有的编号：%#v %v", none, err)
	}
	if JobOf(ctx) != "" || JobOf(WithJob(ctx, "x")) != "x" {
		t.Fatal("JobOf")
	}

	// 发起人改了显示名：显示现在的；账号删了：发起人和名字都没了（外键 SET NULL）。
	if _, err := fx.conn.Exec(`UPDATE users SET display_name = '大D' WHERE id = ?`, by); err != nil {
		t.Fatal(err)
	}
	if b, _ := fx.store.RunsOfJob(ctx, "job-b"); b[0].RequestedByName != "大D" {
		t.Fatalf("现在的显示名：%+v", b[0])
	}
	if _, err := fx.conn.Exec(`DELETE FROM users WHERE id = ?`, by); err != nil {
		t.Fatal(err)
	}
	if b, _ := fx.store.RunsOfJob(ctx, "job-b"); b[0].RequestedBy != 0 || b[0].RequestedByName != "" || b[0].JobID != "job-b" {
		t.Fatalf("账号删了：%+v", b[0])
	}
	// FinishedRuns 也带着这两项。
	fin, err := fx.store.FinishedRuns(ctx, "listings", 0, fx.now.Unix()+1, 10)
	if err != nil || len(fin) == 0 || fin[0].JobID != "job-b" {
		t.Fatalf("FinishedRuns：%+v %v", fin, err)
	}
}
