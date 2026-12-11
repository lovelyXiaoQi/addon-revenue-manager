package flow

import (
	"context"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
)

// 后台兜底：拉某一个作品、刷新某一个平台、处理某一个账号时 panic 了，这一件按失败算（记失败、退避），别的照常；
// 拉取记录照常收尾，账号锁照常放开；日志里有位置和堆栈，没有 panic 的值（可能带 Cookie、邮箱、回复原文）。

const sensitive = "Cookie: NTES_SESS=secret-session-value; owner someone@example.com; 订单 202612080001"

func wantPanicLog(t *testing.T, logs, where string) {
	t.Helper()
	for _, want := range []string{"level=ERROR", "where=" + where, "stack="} {
		if !strings.Contains(logs, want) {
			t.Fatalf("日志里应有 %q：\n%s", want, logs)
		}
	}
	for _, bad := range []string{"NTES_SESS", "someone@", "202612080001"} {
		if strings.Contains(logs, bad) {
			t.Fatalf("日志里不该有 %q：\n%s", bad, logs)
		}
	}
}

// runsUnfinished 是还停在"进行中"的拉取记录数。
func (fx *fixture) runsUnfinished() int {
	fx.t.Helper()
	var n int
	if err := fx.conn.QueryRow(`SELECT COUNT(*) FROM sync_runs WHERE finished_at IS NULL`).Scan(&n); err != nil {
		fx.t.Fatal(err)
	}
	return n
}

// 定时拉取里一个作品 panic：它按失败算、退避，同账号的另一个照常拉成；拉取记录收尾；账号锁放开（紧接着手动拉同一个
// 账号不会卡住）；下一轮不会马上再去拉它（不会每分钟再崩一次）。
func TestPanicWhilePullingOneItem(t *testing.T) {
	fx := newFixture(t)
	logs := fx.captureLogs()
	acct := fx.account("账号 1", "ok")
	bad := fx.listing(acct, "pe", "4600000000000000001")
	good := fx.listing(acct, "pe", "4600000000000000002")
	fx.source.panics["1/pe/4600000000000000001"] = sensitive
	sum := fx.runDue()
	if sum.Total != 2 || sum.Succeeded != 1 || sum.Failed != 1 || len(sum.Errors) != 1 || !strings.Contains(sum.Errors[0], "程序错误") {
		t.Fatalf("%+v", sum)
	}
	if st := fx.state(bad); st.Failures != 1 || !strings.Contains(st.LastError, "程序错误") || st.NextDueAt <= fx.now.Unix() {
		t.Fatalf("panic 的那个应按失败退避：%+v", st)
	}
	if st := fx.state(good); st.Failures != 0 || st.SyncedTo == "" {
		t.Fatalf("另一个照常：%+v", st)
	}
	if n := fx.runsUnfinished(); n != 0 {
		t.Fatalf("拉取记录停在进行中：%d", n)
	}
	runs, err := fx.store.RecentRuns(context.Background(), 10) // 新的在前：这一轮的流水拉取，之前是刷新作品列表
	if err != nil || len(runs) != 2 || runs[0].Kind != "schedule" || runs[0].Failed != 1 || runs[0].Succeeded != 1 ||
		!strings.Contains(runs[0].Error, "程序错误") {
		t.Fatalf("%+v %v", runs, err)
	}
	wantPanicLog(t, logs.String(), "拉取一个作品的流水")

	// 账号锁放开了：手动拉同一个账号马上开始（等不到锁就超时失败）
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	delete(fx.source.panics, "1/pe/4600000000000000001")
	if s, err := fx.syncer.SyncNow(ctx, Filter{AccountID: acct}, bjtime.Day("2026-12-06"), bjtime.Day("2026-12-07"), nil); err != nil ||
		s.Aborted || s.Succeeded != 2 {
		t.Fatalf("%+v %v", s, err)
	}
	// 下一轮：panic 过的那个按退避还没到期，不会马上再拉
	fx.source.panics["1/pe/4600000000000000001"] = sensitive
	fx.source.takeCalls()
	fx.now = fx.now.Add(time.Minute)
	fx.runDue()
	for _, c := range fx.source.takeCalls() {
		if strings.HasPrefix(c, "1/pe/4600000000000000001") {
			t.Fatalf("退避期内不该再拉：%s", c)
		}
	}
}

// 刷新作品列表时手机版 panic：这个平台按失败算，电脑版照常；拉取记录收尾；账号锁放开；按失败退避（下一轮不马上再刷）。
func TestPanicWhileRefreshingListings(t *testing.T) {
	fx := newFixture(t)
	logs := fx.captureLogs()
	acct := fx.account("账号 1", "ok")
	fx.listing(acct, "pc", "4610000000000000001")
	fx.source.panics["1/pe"] = sensitive
	_, err := fx.syncer.RefreshListings(context.Background(), acct, nil)
	if err == nil || !strings.Contains(err.Error(), "手机版：") || !strings.Contains(err.Error(), "程序错误") {
		t.Fatalf("%v", err)
	}
	runs, _ := fx.store.RecentRuns(context.Background(), 10)
	if len(runs) != 1 || runs[0].FinishedAt == 0 || runs[0].Total != 2 || runs[0].Succeeded != 1 || runs[0].Failed != 1 {
		t.Fatalf("%+v", runs)
	}
	wantPanicLog(t, logs.String(), "刷新一个平台的作品列表")
	if !fx.syncer.gate(acct).tryLock() {
		t.Fatal("账号锁应已放开")
	}
	fx.syncer.gate(acct).unlock()
	// 定时那一路：按失败退避，下一轮不马上再刷
	if fx.syncer.listingsDue(readyAccount{id: acct}, fx.now.Add(time.Minute), time.Hour) {
		t.Fatal("刚失败过，不该马上再刷")
	}
}

// 处理一个账号时（排队等锁的地方）panic：这个账号这一批按失败算，别的账号照常；锁不被占着。
func TestPanicWhileHandlingOneAccount(t *testing.T) {
	fx := newFixture(t)
	logs := fx.captureLogs()
	a1, a2 := fx.account("账号 1", "ok"), fx.account("账号 2", "ok")
	fx.listing(a1, "pe", "4600000000000000001")
	fx.listing(a2, "pe", "4600000000000000002")
	g := fx.syncer.gate(a1)
	g.tryLock() // 账号 1 正忙：手动拉取要排队，排队前调 waiting
	fx.syncer.waiting = func(int64) { panic(sensitive) }
	sum, err := fx.syncer.SyncNow(context.Background(), Filter{}, bjtime.Day("2026-12-06"), bjtime.Day("2026-12-07"), nil)
	if err != nil || sum.Total != 2 || sum.Succeeded != 1 || sum.Failed != 1 || !strings.Contains(strings.Join(sum.Errors, ""), "程序错误") {
		t.Fatalf("%+v %v", sum, err)
	}
	g.unlock()
	if !g.tryLock() {
		t.Fatal("锁不该被占着")
	}
	g.unlock()
	wantPanicLog(t, logs.String(), "拉取一个账号的流水")
}

// 拉取记录的出错说明给人看：平台写手机版、电脑版；刷新作品列表碰到账号不可用，同一批拉取一样记成"没拉"
// （不算失败），说明就是不可用的原因。
func TestListingsRunRecordsSpeakLikeBatches(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("账号 1", "ok")
	fx.source.errs["1/pc"] = errListIncomplete("pc", ItemList{Want: 3})
	_, err := fx.syncer.RefreshListings(context.Background(), acct, nil)
	runs, _ := fx.store.RecentRuns(context.Background(), 10)
	if err == nil || len(runs) != 1 || !strings.HasPrefix(runs[0].Error, "电脑版：网易作品列表不完整") || strings.Contains(runs[0].Error, "pc:") ||
		runs[0].Total != 2 || runs[0].Succeeded != 1 || runs[0].Failed != 1 {
		t.Fatalf("%+v %v", runs, err)
	}

	unavailable := &testUnavailable{reason: "网易账号未登录"}
	fx.source.errs["1/pe"] = unavailable
	delete(fx.source.errs, "1/pc")
	_, err = fx.syncer.RefreshListings(context.Background(), acct, nil)
	runs, _ = fx.store.RecentRuns(context.Background(), 10)
	if err == nil || runs[0].Total != 2 || runs[0].Succeeded != 0 || runs[0].Failed != 0 || runs[0].Error != unavailable.reason {
		t.Fatalf("账号不可用：两个平台都没拉、不算失败，说明是原因本身：%+v %v", runs[0], err)
	}
}

// testUnavailable 是 Source 在账号不可用时给的错误（包着 ErrAccountUnavailable）。
type testUnavailable struct{ reason string }

func (e *testUnavailable) Error() string        { return e.reason }
func (e *testUnavailable) Is(target error) bool { return target == ErrAccountUnavailable }
