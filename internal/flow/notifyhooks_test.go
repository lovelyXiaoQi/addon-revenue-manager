package flow

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"arris/internal/bjtime"
)

// 给通知用的两样：空回复报出来（OnEmptyReply），作品列表连续刷新失败的次数（RefreshStreaks）。

// 空回复：没有覆盖的时候报一次（哪个"组件 × 平台"、哪段日期、库里原有多少单），定时的、手动的都报；
// 补缺口时延长的那段被挡下、退回平时的窗口拉成功了，也报。
func TestEmptyRepliesAreReported(t *testing.T) {
	fx := newFixture(t)
	var mu sync.Mutex
	var got []EmptyReply
	fx.syncer.OnEmptyReply = func(r EmptyReply) {
		mu.Lock()
		got = append(got, r)
		mu.Unlock()
	}
	acct := fx.account("账号 1", "ok")
	l := fx.listing(acct, "pe", "1")
	fx.everyDay(acct, "pe", "1", "2026-11-20", "2026-12-31") // 网易只保留了 11-20 以后的
	old := map[bjtime.Day]Totals{}
	for _, d := range bjtime.Range("2026-10-07", "2026-12-07") {
		old[d] = Totals{OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}
	}
	fx.now = bj("2026-12-07", 1, 0)
	if err := fx.store.SaveRange(context.Background(), l, "2026-10-07", "2026-12-07", old); err != nil {
		t.Fatal(err)
	}
	fx.dropDay(l, "2026-10-10") // 补缺口：窗口往前延长到 10-10，开头那段网易一单都没有
	if sum := fx.at("2026-12-07", 2, 0); sum.Succeeded != 1 {
		t.Fatalf("退回平时的窗口算成功：%+v", sum)
	}
	// 回补（补缺口的退避已经过了）：先试延长到 10-10 的窗口，又被挡下；退回回补窗口，开头 11-03 ~ 11-19 一单都没有，也挡下。
	if sum := fx.at("2026-12-07", 4, 30); sum.Failed != 1 {
		t.Fatalf("回补：%+v", sum)
	}
	if _, err := fx.syncer.SyncNow(context.Background(), Filter{ListingIDs: []int64{l}}, "2026-11-10", "2026-11-25", nil); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := fmt.Sprintf("[{%[1]d %[2]d 2026-10-10 2026-11-19 40} {%[1]d %[2]d 2026-10-10 2026-11-19 40} {%[1]d %[2]d 2026-11-03 2026-11-19 17} "+
		"{%[1]d %[2]d 2026-11-10 2026-11-19 10}]", acct, l)
	var strs []string
	for _, r := range got {
		if r.At == 0 {
			t.Fatalf("没带时间：%+v", r)
		}
		strs = append(strs, fmt.Sprintf("{%d %d %s %s %d}", r.AccountID, r.ListingID, r.From, r.To, r.Orders))
	}
	if fmt.Sprint(strs) != want {
		t.Fatalf("报出来的：%v\nwant %s", strs, want)
	}
}

// 作品列表连续刷新失败的次数：从最近一次往前数，成功一次就断；被中止的不算；只看作品列表的刷新、已经结束的；
// 最近一次成功了的、从没刷新过的账号不在结果里。
func TestRefreshStreaks(t *testing.T) {
	fx := newFixture(t)
	a := fx.account("账号 1", "ok")
	b := fx.account("账号 2", "ok")
	c := fx.account("账号 3", "ok")
	d := fx.account("账号 4", "ok")
	at := int64(1_800_000_000)
	run := func(account int64, kind, errText string, finished bool) {
		t.Helper()
		at += 600
		var fin any
		if finished {
			fin = at + 5
		}
		if _, err := fx.conn.Exec(`INSERT INTO sync_runs (kind, account_id, started_at, finished_at, error) VALUES (?, ?, ?, ?, NULLIF(?, ''))`,
			kind, account, at, fin, errText); err != nil {
			t.Fatal(err)
		}
	}
	run(a, "listings", "", true)
	run(a, "listings", "第一次失败", true)
	firstFail := at
	run(a, "listings", abortedMessage, true)
	run(a, "listings", "第二次失败", true)
	run(a, "schedule", "拉流水失败（不是作品列表）", true)
	run(a, "listings", restartAbortMessage, true)
	run(a, "listings", legacyRestartAbortMessage, true) // 改写法之前写下的
	run(a, "listings", "", false)                       // 还没结束
	run(b, "listings", "失败", true)
	run(b, "listings", "", true) // 最近一次成功了
	for range 5 {
		run(c, "listings", "一直失败", true)
	}
	streaks, err := fx.store.RefreshStreaks(context.Background(), []int64{a, b, c, d}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(streaks) != 2 {
		t.Fatalf("%+v", streaks)
	}
	if s := streaks[a]; s.Failures != 2 || s.LastError != "第二次失败" || s.Since != firstFail || s.AccountID != a {
		t.Fatalf("账号 1：%+v", s)
	}
	if s := streaks[c]; s.Failures != 3 || s.LastError != "一直失败" {
		t.Fatalf("账号 3 只数到 limit：%+v", s)
	}
}
