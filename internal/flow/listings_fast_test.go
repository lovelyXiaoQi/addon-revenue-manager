package flow

import (
	"context"
	"errors"
	"testing"
	"time"
)

// fastStatus 把 listing 的网易状态改成 status。
func (fx *fixture) fastStatus(listingID int64, status string) {
	fx.t.Helper()
	if _, err := fx.conn.Exec(`UPDATE listings SET status = ? WHERE id = ?`, status, listingID); err != nil {
		fx.t.Fatal(err)
	}
}

// workOp 记一次平台自己发的作品操作（kind、state，发出的时刻 written）。
func (fx *fixture) workOp(accountID, listingID int64, kind, state string, written time.Time) {
	fx.t.Helper()
	if _, err := fx.conn.Exec(`INSERT INTO work_operations (listing_id, account_id, platform, item_id, kind, state, created_at, updated_at,
		written_at) VALUES (?, ?, 'pe', '4600000000000000001', ?, ?, ?, ?, ?)`, listingID, accountID, kind, state, written.Unix(),
		written.Unix(), written.Unix()); err != nil {
		fx.t.Fatal(err)
	}
}

// listingsRuns 是账号刷新过几次作品列表（拉取记录里 kind = listings 的）。
func (fx *fixture) listingsRuns(accountID int64) int {
	fx.t.Helper()
	var n int
	if err := fx.conn.QueryRow(`SELECT COUNT(*) FROM sync_runs WHERE kind = 'listings' AND account_id = ?`, accountID).Scan(&n); err != nil {
		fx.t.Fatal(err)
	}
	return n
}

func (fx *fixture) listingsEvery(minutes int) {
	fx.t.Helper()
	st := DefaultSettings()
	st.ListingsRefreshMinutes = minutes
	if err := fx.store.SaveSettings(context.Background(), st, nil); err != nil {
		fx.t.Fatal(err)
	}
}

// 哪些账号加快、为什么：在等结果的状态（审核准备中、审核中、自测准备中；自测中不算、已经从列表消失的不算、停用的账号不算）；
// 平台自己一小时内发出、网易接受了或结果不明的提审 / 申请自测（失败的、别的种类、超过一小时的不算）；镜像到的 apply_review_time
// 在一小时内（认不出的、超过一小时的不算）。
func TestListingsFastAt(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	reviewing := fx.account("在审", "ok")
	selfTest := fx.account("自测", "ok")
	op := fx.account("刚提审", "ok")
	web := fx.account("网页提审", "ok")
	off := fx.account("停用", "ok")
	gone := fx.account("消失", "ok")
	var ids []int64
	var statuses []string
	for _, s := range []struct {
		acct   int64
		item   string
		status string
	}{{reviewing, "1", "reviewing"}, {reviewing, "2", "preparing"}, {reviewing, "3", "self_test_prepare"}, {reviewing, "4", "self_test"},
		{selfTest, "5", "self_test"}, {selfTest, "6", "online"}, {off, "7", "reviewing"}, {gone, "8", "reviewing"}} {
		ids = append(ids, fx.listing(s.acct, "pe", s.item))
		statuses = append(statuses, s.status)
	}
	for i, id := range ids { // 同账号再镜像会把状态盖回去：都建好以后再改
		fx.fastStatus(id, statuses[i])
	}
	if _, err := fx.conn.Exec(`UPDATE netease_accounts SET is_active = 0 WHERE id = ?`, off); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.conn.Exec(`UPDATE listings SET missing_since = 1 WHERE account_id = ?`, gone); err != nil {
		t.Fatal(err)
	}
	opListing := fx.listing(op, "pe", "9")
	fx.workOp(op, opListing, "apply_review", "done", fx.now.Add(-10*time.Minute))
	fx.workOp(op, opListing, "self_test", "failed", fx.now.Add(-time.Minute))  // 没生效
	fx.workOp(op, opListing, "online", "done", fx.now.Add(-time.Minute))       // 别的种类
	fx.workOp(op, opListing, "self_test", "unknown", fx.now.Add(-2*time.Hour)) // 太早
	webListing := fx.listing(web, "pe", "10")
	if _, err := fx.conn.Exec(`UPDATE listings SET status = 'reject', apply_review_time = ? WHERE id = ?`,
		fx.now.Add(-20*time.Minute).UTC().Format("2006-01-02T15:04:05.000000+00:00"), webListing); err != nil {
		t.Fatal(err)
	}
	other := fx.listing(web, "pc", "11")
	if _, err := fx.conn.Exec(`UPDATE listings SET apply_review_time = '不是时刻' WHERE id = ?`, other); err != nil {
		t.Fatal(err)
	}

	got, err := fx.store.ListingsFastAt(ctx, fx.now)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]ListingsFast{
		reviewing: {AccountID: reviewing, Awaiting: 3},
		op:        {AccountID: op, RecentOperation: true, Until: fx.now.Add(50 * time.Minute).Unix()},
		web:       {AccountID: web, RecentApplyReview: true, Until: fx.now.Add(40 * time.Minute).Unix()},
	}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for id, w := range want {
		if got[id] != w {
			t.Fatalf("账号 %d：%+v，应为 %+v", id, got[id], w)
		}
	}
	// 过了一小时回落；在等结果的一直加快。
	later, err := fx.store.ListingsFastAt(ctx, fx.now.Add(51*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := later[op]; ok || len(later) != 1 || later[reviewing].Awaiting != 3 {
		t.Fatalf("一小时后：%+v", later)
	}
	// 既在等结果、又刚提审：Until 为 0（等到结果出来）。
	fx.fastStatus(opListing, "reviewing")
	if both, err := fx.store.ListingsFastAt(ctx, fx.now); err != nil || both[op] != (ListingsFast{AccountID: op, Awaiting: 1, RecentOperation: true}) {
		t.Fatalf("%+v %v", both[op], err)
	}
}

// 定时任务：拉取计划里作品列表 60 分钟刷新一次时，有在审的账号 5 分钟刷新一次，别的账号（只有自测中的）照 60 分钟；结果出来
// （状态变成驳回）以后回到 60 分钟。
func TestListingsRefreshFastWhileAwaiting(t *testing.T) {
	fx := newFixture(t)
	fx.listingsEvery(60)
	waiting := fx.account("在审", "ok")
	idle := fx.account("自测", "ok")
	l := fx.listing(waiting, "pe", "1")
	fx.fastStatus(fx.listing(idle, "pe", "2"), "self_test")
	fx.runDue() // 这个进程第一次：都刷新
	fx.fastStatus(l, "reviewing")
	if fx.listingsRuns(waiting) != 1 || fx.listingsRuns(idle) != 1 {
		t.Fatal("第一轮都刷新")
	}
	// 刷新会把状态镜像回假列表里的（已上架）：让假列表里也是审核中。
	fx.source.items["1/pe"][0].Status = "reviewing"
	start := fx.now
	for minute := 1; minute <= 15; minute++ {
		fx.now = start.Add(time.Duration(minute) * time.Minute)
		fx.runDue()
	}
	if got := fx.listingsRuns(waiting); got != 1+3 { // 5、10、15 分
		t.Fatalf("在审的账号 15 分钟里刷新了 %d 次", got-1)
	}
	if fx.listingsRuns(idle) != 1 {
		t.Fatal("只有自测中的账号照拉取计划的 60 分钟")
	}
	// 机审驳回：下一次（5 分钟内的那次）刷新看到 reject，之后回到 60 分钟。
	fx.source.items["1/pe"][0].Status = "reject"
	fx.now = start.Add(20 * time.Minute)
	fx.runDue()
	if fx.listingsRuns(waiting) != 5 {
		t.Fatal("20 分时刷新、看到驳回")
	}
	for minute := 21; minute <= 59; minute++ {
		fx.now = start.Add(time.Duration(minute) * time.Minute)
		fx.runDue()
	}
	if fx.listingsRuns(waiting) != 5 {
		t.Fatal("结果出来以后照拉取计划")
	}
	fx.now = start.Add(60 * time.Minute)
	fx.runDue()
	if fx.listingsRuns(idle) != 2 {
		t.Fatal("60 分钟到了")
	}
}

// 在网易网页上提审的：刷新看到 apply_review_time 在一小时内，按 5 分钟刷新，到那个时刻满一小时回落（这期间状态已经不是在等的）。
func TestListingsRefreshFastAfterWebApply(t *testing.T) {
	fx := newFixture(t)
	fx.listingsEvery(60)
	acct := fx.account("账号 1", "ok")
	fx.listing(acct, "pe", "1")
	fx.runDue()
	applied := fx.now.Add(-10 * time.Minute)
	fx.source.items["1/pe"][0].Status = "accept"
	fx.source.items["1/pe"][0].ApplyReviewTime = applied.UTC().Format("2006-01-02T15:04:05.203000+00:00")
	fx.now = fx.now.Add(60 * time.Minute) // 平常的那次刷新看到它（这时离提审已经 70 分钟：不加快）
	fx.runDue()
	if fx.listingsRuns(acct) != 2 {
		t.Fatal("60 分钟的那次")
	}
	fx.now = fx.now.Add(5 * time.Minute)
	fx.runDue()
	if fx.listingsRuns(acct) != 2 {
		t.Fatal("提审已经超过一小时，不加快")
	}
	// 再提审一次，刷新看到新的时刻：之后 5 分钟一次，到提审满一小时为止。
	applied = fx.now.Add(-time.Minute)
	fx.source.items["1/pe"][0].ApplyReviewTime = applied.UTC().Format("2006-01-02T15:04:05.203000+00:00")
	if _, err := fx.syncer.RefreshListings(context.Background(), acct, nil); err != nil {
		t.Fatal(err)
	}
	runs := fx.listingsRuns(acct)
	fx.now = fx.now.Add(5 * time.Minute)
	fx.runDue()
	if fx.listingsRuns(acct) != runs+1 {
		t.Fatal("一小时内刚提审：5 分钟")
	}
	fx.now = applied.Add(time.Hour).Add(time.Minute) // 满一小时之后
	before := fx.listingsRuns(acct)
	for i := 0; i < 10; i++ {
		fx.runDue()
		fx.now = fx.now.Add(time.Minute)
	}
	if fx.listingsRuns(acct) > before+1 {
		t.Fatalf("满一小时回落：%d 次", fx.listingsRuns(acct)-before)
	}
}

// 加快的账号刷新失败了照常退避：10 分钟、20 分钟……，不按 5 分钟重试。
func TestListingsFastKeepsFailureBackoff(t *testing.T) {
	fx := newFixture(t)
	fx.listingsEvery(60)
	acct := fx.account("账号 1", "ok")
	l := fx.listing(acct, "pe", "1")
	fx.source.items["1/pe"][0].Status = "reviewing"
	fx.runDue()
	fx.fastStatus(l, "reviewing")
	fx.source.errs["1/pe"] = errors.New("网易开发者平台请求失败（HTTP 502）")
	start := fx.now
	fx.now = start.Add(5 * time.Minute)
	fx.runDue() // 失败第 1 次
	if fx.listingsRuns(acct) != 2 {
		t.Fatal("5 分钟到了")
	}
	for _, step := range []struct {
		at   time.Duration
		runs int
	}{{14 * time.Minute, 2}, {15 * time.Minute, 3}, {34 * time.Minute, 3}, {35 * time.Minute, 4}} {
		fx.now = start.Add(step.at)
		fx.runDue()
		if got := fx.listingsRuns(acct); got != step.runs {
			t.Fatalf("%v：刷新 %d 次，应为 %d", step.at, got, step.runs)
		}
	}
	// 好了以后回到 5 分钟。
	delete(fx.source.errs, "1/pe")
	fx.now = start.Add(75 * time.Minute) // 第 3 次失败后退避 40 分钟
	fx.runDue()
	fx.now = fx.now.Add(5 * time.Minute)
	fx.runDue()
	if got := fx.listingsRuns(acct); got != 6 {
		t.Fatalf("恢复以后：%d", got)
	}
}
