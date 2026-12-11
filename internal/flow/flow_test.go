package flow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db/dbtest"
)

// fakeSource 按 (账号, 平台, 作品) 返回预置的每日数据，并记下每次被问的日期窗口。
type fakeSource struct {
	mu    sync.Mutex
	items map[string][]catalog.RemoteItem  // "账号/平台" → 作品列表
	data  map[string]map[bjtime.Day]Totals // "账号/平台/作品" → 每日数据
	errs  map[string]error                 // 同上的键，或 "账号/平台"（列表）
	want  map[string]int64                 // "账号/平台" → 网易说的作品数；比列表长时这份列表不完整
	calls []string                         // "账号/平台/作品 from~to"
	// panics：同 errs 的键，问到时 panic（值就是 panic 的值）——模拟解析网易回复时出了程序错误。
	panics map[string]any
}

func newFakeSource() *fakeSource {
	return &fakeSource{
		items:  map[string][]catalog.RemoteItem{},
		data:   map[string]map[bjtime.Day]Totals{},
		errs:   map[string]error{},
		want:   map[string]int64{},
		panics: map[string]any{},
	}
}

func (f *fakeSource) ListItems(_ context.Context, accountID int64, platform string) (ItemList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := fmt.Sprintf("%d/%s", accountID, platform)
	if p := f.panics[key]; p != nil {
		panic(p)
	}
	if err := f.errs[key]; err != nil {
		return ItemList{}, err
	}
	items := make([]catalog.RemoteItem, 0, len(f.items[key]))
	for _, it := range f.items[key] {
		items = append(items, listed(it))
	}
	want, ok := f.want[key]
	if !ok {
		want = int64(len(items))
	}
	return ItemList{Items: items, Complete: int64(len(items)) >= want, Want: want}, nil
}

// listedSince 是测试里作品默认的上架时间：早于各个测试里的日子，不影响拉哪几天。
const listedSince = "2026-01-01 10:00:00"

// listed 给没写网易状态的作品补上"已上架"：不测上架情况的测试不用每件都写；要测从未上架的，把 Status 写成别的（如 init）。
func listed(it catalog.RemoteItem) catalog.RemoteItem {
	if it.Status == "" {
		it.Status, it.OnlineTime = "online", listedSince
	}
	return it
}

func (f *fakeSource) DailyTotals(_ context.Context, accountID int64, platform, itemID string, from, to bjtime.Day) (map[bjtime.Day]Totals, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := fmt.Sprintf("%d/%s/%s", accountID, platform, itemID)
	f.calls = append(f.calls, fmt.Sprintf("%s %s~%s", key, from, to))
	if p := f.panics[key]; p != nil {
		panic(p)
	}
	if err := f.errs[key]; err != nil {
		return nil, err
	}
	out := map[bjtime.Day]Totals{}
	for day, t := range f.data[key] {
		if day >= from && day <= to {
			out[day] = t
		}
	}
	return out, nil
}

func (f *fakeSource) takeCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := f.calls
	f.calls = nil
	return calls
}

type fixture struct {
	t      *testing.T
	conn   *sql.DB
	store  *Store
	cat    *catalog.Store
	source *fakeSource
	syncer *Syncer
	now    time.Time
}

// bj 构造一个北京时间的时刻。
func bj(day string, hour, minute int) time.Time {
	return bjtime.MustParse(day).Start().Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	conn := dbtest.New(t)
	fx := &fixture{t: t, conn: conn, source: newFakeSource(), now: bj("2026-12-07", 2, 0)}
	clock := func() time.Time { return fx.now }
	fx.store = NewStore(conn)
	fx.store.Now = clock
	fx.cat = catalog.New(conn)
	fx.cat.Now = clock
	fx.syncer = NewSyncer(fx.store, fx.cat, fx.source, slog.New(slog.NewTextHandler(io.Discard, nil)))
	fx.syncer.Now = clock
	return fx
}

func (fx *fixture) account(label, state string) int64 {
	fx.t.Helper()
	res, err := fx.conn.Exec(
		`INSERT INTO netease_accounts (label, session_state, created_at, updated_at) VALUES (?, ?, 0, 0)`, label, state)
	if err != nil {
		fx.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

// listing 让一件作品出现在某账号某平台的作品列表里并镜像进库，返回它在这个平台的 listing ID。
func (fx *fixture) listing(accountID int64, platform, itemID string) int64 {
	fx.t.Helper()
	return fx.related(accountID, platform, itemID, "")
}

// related 与 listing 相同，只是作品带着关联字段 relate（电脑版作品指向手机版那件的 ID）。
func (fx *fixture) related(accountID int64, platform, itemID, relate string) int64 {
	fx.t.Helper()
	key := fmt.Sprintf("%d/%s", accountID, platform)
	fx.source.items[key] = append(fx.source.items[key], catalog.RemoteItem{ItemID: itemID, Name: "作品" + itemID, RelateItemID: relate})
	fx.mirror(accountID, platform)
	var id int64
	err := fx.conn.QueryRow(`SELECT id FROM listings WHERE account_id = ? AND platform = ? AND item_id = ?`,
		accountID, platform, itemID).Scan(&id)
	if err != nil {
		fx.t.Fatal(err)
	}
	return id
}

// mirror 把假的作品列表里某账号某平台的作品（没写状态的按已上架，见 listed）镜像进库，同正式运行时刷新作品列表。
func (fx *fixture) mirror(accountID int64, platform string) {
	fx.t.Helper()
	var items []catalog.RemoteItem
	for _, it := range fx.source.items[fmt.Sprintf("%d/%s", accountID, platform)] {
		items = append(items, listed(it))
	}
	if _, err := fx.cat.MirrorListings(context.Background(), accountID, platform, items); err != nil {
		fx.t.Fatal(err)
	}
}

// component 返回 listing 所属的组件。
func (fx *fixture) component(listingID int64) int64 {
	fx.t.Helper()
	var id int64
	if err := fx.conn.QueryRow(`SELECT component_id FROM listings WHERE id = ?`, listingID).Scan(&id); err != nil {
		fx.t.Fatal(err)
	}
	return id
}

func (fx *fixture) state(listingID int64) State {
	fx.t.Helper()
	states, err := fx.store.States(context.Background())
	if err != nil {
		fx.t.Fatal(err)
	}
	return states[listingID]
}

func (fx *fixture) runDue() Summary {
	fx.t.Helper()
	sum, err := fx.syncer.RunDue(context.Background())
	if err != nil {
		fx.t.Fatal(err)
	}
	return sum
}

func TestSaveRangeReplacesAndFillsZeros(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	l := fx.listing(acct, "pe", "1")

	first := map[bjtime.Day]Totals{
		"2026-12-01": {OrderCount: 3, RefundCount: 1, GrossDiamonds: 900, RefundDiamonds: 300, NetDiamonds: 600},
		"2026-12-03": {OrderCount: 1, GrossDiamonds: 300, NetDiamonds: 300},
	}
	if err := fx.store.SaveRange(ctx, l, "2026-12-01", "2026-12-03", first); err != nil {
		t.Fatal(err)
	}
	points, err := fx.store.Daily(ctx, []int64{l}, "2026-11-30", "2026-12-04")
	if err != nil {
		t.Fatal(err)
	}
	gotNet := []int64{}
	for _, p := range points {
		gotNet = append(gotNet, p.NetDiamonds)
	}
	if fmt.Sprint(gotNet) != "[0 600 0 300 0]" {
		t.Fatalf("每日净钻石 = %v", gotNet)
	}
	var rows int
	fx.conn.QueryRow(`SELECT COUNT(*) FROM flow_daily WHERE listing_id = ?`, l).Scan(&rows)
	if rows != 3 {
		t.Fatalf("区间内每天都应有一行（含 0）, got %d", rows)
	}

	// 重拉其中一段：12-03 那单后来退款了，12-01 不在这次窗口里，不应被动到。
	second := map[bjtime.Day]Totals{
		"2026-12-03": {OrderCount: 1, RefundCount: 1, GrossDiamonds: 300, RefundDiamonds: 300},
	}
	if err := fx.store.SaveRange(ctx, l, "2026-12-02", "2026-12-04", second); err != nil {
		t.Fatal(err)
	}
	sums, err := fx.store.SumByListing(ctx, fx.conn, "2026-12-01", "2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	want := Totals{OrderCount: 4, RefundCount: 2, GrossDiamonds: 1200, RefundDiamonds: 600, NetDiamonds: 600}
	if sums[l] != want {
		t.Fatalf("合计 = %+v, want %+v", sums[l], want)
	}

	if empty, _ := fx.store.Daily(ctx, nil, "2026-12-01", "2026-12-02"); len(empty) != 2 || empty[0].NetDiamonds != 0 {
		t.Fatalf("不给 listing 时应返回全 0 序列: %+v", empty)
	}
}

func TestSettingsDefaultsAndValidation(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	got, err := fx.store.LoadSettings(ctx)
	if err != nil || got != DefaultSettings() {
		t.Fatalf("默认设置: %+v, %v", got, err)
	}
	custom := got
	custom.DefaultIntervalMinutes, custom.BackfillDays, custom.Enabled = 10, 40, false
	if err := fx.store.SaveSettings(ctx, custom, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ = fx.store.LoadSettings(ctx); got != custom {
		t.Fatalf("保存后读回: %+v", got)
	}
	for _, bad := range []Settings{
		{DefaultIntervalMinutes: 1, BackfillDays: 35, BackfillHour: 4, ListingsRefreshMinutes: 60},
		{DefaultIntervalMinutes: 30, BackfillDays: 0, BackfillHour: 4, ListingsRefreshMinutes: 60},
		{DefaultIntervalMinutes: 30, BackfillDays: 35, BackfillHour: 24, ListingsRefreshMinutes: 60},
		{DefaultIntervalMinutes: 30, BackfillDays: 35, BackfillHour: 4, ListingsRefreshMinutes: 1},
	} {
		if err := fx.store.SaveSettings(ctx, bad, nil); err == nil {
			t.Errorf("应被拒绝: %+v", bad)
		}
	}
}

func TestRunDueFollowsIntervals(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	fast := fx.listing(acct, "pe", "100") // 所属组件单独设了 10 分钟
	slow := fx.listing(acct, "pe", "200") // 组件没单独设，跟随全局 30 分钟

	ten := int64(10)
	if _, err := fx.cat.UpdateComponent(ctx, fx.component(fast), catalog.ComponentPatch{SetInterval: true, Interval: &ten}); err != nil {
		t.Fatal(err)
	}
	fx.source.data[fmt.Sprintf("%d/pe/100", acct)] = map[bjtime.Day]Totals{"2026-12-06": {OrderCount: 2, GrossDiamonds: 600, NetDiamonds: 600}}

	// 第一轮：两个都从未拉过，各自补齐本期和上一期（62 天：10-07 ~ 12-07，见 coverage.go 的 recentPeriodsDays）。
	sum := fx.runDue()
	if sum.Total != 2 || sum.Succeeded != 2 || sum.Failed != 0 {
		t.Fatalf("第一轮: %+v", sum)
	}
	calls := fx.source.takeCalls()
	if len(calls) != 2 || calls[0] != fmt.Sprintf("%d/pe/100 2026-10-07~2026-12-07", acct) {
		t.Fatalf("第一轮的窗口: %v", calls)
	}
	if st := fx.state(fast); st.NextDueAt != fx.now.Add(10*time.Minute).Unix() || st.SyncedFrom != "2026-10-07" || st.SyncedTo != "2026-12-07" {
		t.Fatalf("fast 的状态: %+v", st)
	}
	if st := fx.state(slow); st.NextDueAt != fx.now.Add(30*time.Minute).Unix() {
		t.Fatalf("slow 的状态: %+v", st)
	}
	sums, _ := fx.store.SumByListing(ctx, fx.conn, "2026-12-01", "2026-12-07")
	if sums[fast].NetDiamonds != 600 {
		t.Fatalf("流水没有落库: %+v", sums)
	}

	// 5 分钟后：都还没到期。
	fx.now = fx.now.Add(5 * time.Minute)
	if sum := fx.runDue(); sum.Total != 0 {
		t.Fatalf("没到期不该拉: %+v", sum)
	}

	// 再过 6 分钟（共 11 分钟）：只有 10 分钟间隔的到期，而且只重拉昨天和今天。
	fx.now = fx.now.Add(6 * time.Minute)
	if sum := fx.runDue(); sum.Total != 1 || sum.Succeeded != 1 {
		t.Fatalf("11 分钟时: %+v", sum)
	}
	calls = fx.source.takeCalls()
	if len(calls) != 1 || calls[0] != fmt.Sprintf("%d/pe/100 2026-12-06~2026-12-07", acct) {
		t.Fatalf("增量窗口: %v", calls)
	}

	// 到 31 分钟：两个都到期。
	fx.now = fx.now.Add(20 * time.Minute)
	if sum := fx.runDue(); sum.Total != 2 {
		t.Fatalf("31 分钟时: %+v", sum)
	}

	// 三轮流水拉取各记一条；第一轮之前、31 分钟那一轮之前各顺带刷新了一次作品列表（默认 15 分钟刷新一次，11 分钟那轮还不到）。
	runs, err := fx.store.RecentRuns(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, r := range runs {
		kinds[r.Kind]++
		if r.FinishedAt == 0 || r.AccountID != acct {
			t.Fatalf("拉取记录不完整: %+v", r)
		}
	}
	if kinds["schedule"] != 3 || kinds["listings"] != 2 {
		t.Fatalf("拉取记录: %+v", runs)
	}
}

func TestRunDueDailyBackfillOncePerDay(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("账号 1", "ok")
	l := fx.listing(acct, "pe", "100")

	fx.runDue() // 02:00 首次拉取
	fx.source.takeCalls()

	// 04:30：过了回补时间，即使没到期也整段重拉。
	fx.now = bj("2026-12-07", 4, 30)
	st := fx.state(l)
	if _, err := fx.conn.Exec(`UPDATE sync_state SET next_due_at = ? WHERE listing_id = ?`, fx.now.Add(time.Hour).Unix(), l); err != nil {
		t.Fatal(err)
	}
	sum := fx.runDue()
	calls := fx.source.takeCalls()
	if sum.Total != 1 || len(calls) != 1 || calls[0] != fmt.Sprintf("%d/pe/100 2026-11-03~2026-12-07", acct) {
		t.Fatalf("回补: %+v %v (之前的状态 %+v)", sum, calls, st)
	}
	runs, _ := fx.store.RecentRuns(context.Background(), 1)
	if runs[0].Kind != "backfill" {
		t.Fatalf("应记为 backfill: %+v", runs[0])
	}

	// 同一天稍后不再回补。
	fx.now = bj("2026-12-07", 4, 40)
	if sum := fx.runDue(); sum.Total != 0 {
		t.Fatalf("同一天不该重复回补: %+v", sum)
	}

	// 第二天 03:59 还没到点；04:00 起再回补一次。
	fx.now = bj("2026-12-08", 3, 59)
	fx.runDue()
	for _, c := range fx.source.takeCalls() {
		if c == fmt.Sprintf("%d/pe/100 2026-11-04~2026-12-08", acct) {
			t.Fatalf("还没到回补时间就整段重拉了: %s", c)
		}
	}
	fx.now = bj("2026-12-08", 4, 0)
	fx.runDue()
	calls = fx.source.takeCalls()
	if len(calls) != 1 || calls[0] != fmt.Sprintf("%d/pe/100 2026-11-04~2026-12-08", acct) {
		t.Fatalf("第二天的回补: %v", calls)
	}
}

func TestFailuresBackOffAndRecover(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("账号 1", "ok")
	l := fx.listing(acct, "pe", "100")
	key := fmt.Sprintf("%d/pe/100", acct)
	fx.source.errs[key] = errors.New("网易接口超时")

	sum := fx.runDue()
	if sum.Failed != 1 || len(sum.Errors) != 1 {
		t.Fatalf("%+v", sum)
	}
	st := fx.state(l)
	if st.Failures != 1 || st.LastError != "网易接口超时" || st.NextDueAt != fx.now.Add(30*time.Minute).Unix() || st.LastSuccessAt != 0 {
		t.Fatalf("第一次失败: %+v", st)
	}

	// 第二、三次失败：等待时间加倍。
	fx.now = time.Unix(st.NextDueAt, 0)
	fx.runDue()
	st = fx.state(l)
	if st.Failures != 2 || st.NextDueAt != fx.now.Add(60*time.Minute).Unix() {
		t.Fatalf("第二次失败: %+v", st)
	}
	fx.now = time.Unix(st.NextDueAt, 0)
	fx.runDue()
	if st = fx.state(l); st.Failures != 3 || st.NextDueAt != fx.now.Add(120*time.Minute).Unix() {
		t.Fatalf("第三次失败: %+v", st)
	}

	// 恢复后计数清零，回到正常间隔。
	delete(fx.source.errs, key)
	fx.now = time.Unix(st.NextDueAt, 0)
	if sum := fx.runDue(); sum.Succeeded != 1 {
		t.Fatalf("%+v", sum)
	}
	if st = fx.state(l); st.Failures != 0 || st.LastError != "" || st.NextDueAt != fx.now.Add(30*time.Minute).Unix() {
		t.Fatalf("恢复后: %+v", st)
	}

	if got := backoff(30*time.Minute, 20); got != 6*time.Hour {
		t.Fatalf("退避上限 = %v", got)
	}
}

func TestAccountUnavailableStopsThatAccountOnly(t *testing.T) {
	fx := newFixture(t)
	down := fx.account("账号 1", "ok")
	up := fx.account("账号 2", "ok")
	d1 := fx.listing(down, "pe", "1")
	d2 := fx.listing(down, "pe", "2")
	u1 := fx.listing(up, "pe", "3")
	fx.source.errs[fmt.Sprintf("%d/pe/1", down)] = fmt.Errorf("users/me: %w", ErrAccountUnavailable)

	sum := fx.runDue()
	if sum.Succeeded != 1 || sum.Failed != 0 || len(sum.Errors) != 1 {
		t.Fatalf("%+v", sum)
	}
	// 掉线账号的作品不记失败，也没有被继续尝试。
	if st := fx.state(d1); st.Failures != 0 || st.LastAttemptAt != 0 {
		t.Fatalf("d1: %+v", st)
	}
	if st := fx.state(d2); st.LastAttemptAt != 0 {
		t.Fatalf("d2 不该被尝试: %+v", st)
	}
	if st := fx.state(u1); st.LastSuccessAt == 0 {
		t.Fatalf("另一个账号应照常拉取: %+v", st)
	}
	for _, c := range fx.source.takeCalls() {
		if c == fmt.Sprintf("%d/pe/2 2026-10-07~2026-12-07", down) {
			t.Fatal("掉线后还在请求同账号的下一个作品")
		}
	}
}

func TestRunDueSkipsUnreadyAccountsSkippedAndMissingListings(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	expired := fx.account("过期账号", "expired")
	ok := fx.account("正常账号", "ok")
	fx.listing(expired, "pe", "1")
	normal := fx.listing(ok, "pe", "2")
	skipped := fx.listing(ok, "pe", "3")
	if err := fx.cat.SetSkipSync(ctx, fx.component(skipped), "pe", true); err != nil {
		t.Fatal(err)
	}
	// 作品 4 之后从网易列表里消失：连续两次完整的列表里都没有（两次之间至少隔 10 分钟，r15 F1），记上消失时间。
	fx.listing(ok, "pe", "4")
	key := fmt.Sprintf("%d/pe", ok)
	fx.source.items[key] = fx.source.items[key][:2]
	for range 2 {
		fx.now = fx.now.Add(10 * time.Minute)
		if _, err := fx.syncer.RefreshListings(ctx, ok, nil); err != nil {
			t.Fatal(err)
		}
	}

	sum := fx.runDue()
	if sum.Total != 1 || sum.Succeeded != 1 {
		t.Fatalf("只该拉 1 个: %+v", sum)
	}
	if st := fx.state(normal); st.LastSuccessAt == 0 {
		t.Fatal("正常的作品没被拉取")
	}

	// 手动拉取不跳过会话过期的账号：让错误明确报出来。
	fx.source.errs[fmt.Sprintf("%d/pe/1", expired)] = ErrAccountUnavailable
	manual, err := fx.syncer.SyncNow(ctx, Filter{AccountID: expired}, "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if manual.Total != 1 || manual.Succeeded != 0 || len(manual.Errors) != 1 {
		t.Fatalf("手动拉取过期账号: %+v", manual)
	}
}

func TestSyncNowWithExplicitRange(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	l := fx.listing(acct, "pc", "9")
	fx.source.data[fmt.Sprintf("%d/pc/9", acct)] = map[bjtime.Day]Totals{
		"2026-10-25": {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100},
		"2026-11-25": {OrderCount: 1, GrossDiamonds: 999, NetDiamonds: 999}, // 窗口之外
	}
	res, err := fx.conn.Exec(`INSERT INTO users (username, display_name, password_hash, created_at, updated_at) VALUES ('u', 'U', 'x', 0, 0)`)
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := res.LastInsertId()

	sum, err := fx.syncer.SyncNow(ctx, Filter{ListingIDs: []int64{l}}, "2026-10-23", "2026-11-21", &uid)
	if err != nil || sum.Succeeded != 1 || len(sum.RunIDs) != 1 {
		t.Fatalf("%+v, %v", sum, err)
	}
	sums, _ := fx.store.SumByListing(ctx, fx.conn, "2026-10-01", "2026-12-31")
	if sums[l].NetDiamonds != 100 {
		t.Fatalf("只应写入窗口内的数据: %+v", sums[l])
	}
	runs, _ := fx.store.RecentRuns(ctx, 1)
	if runs[0].Kind != "manual" || runs[0].RequestedBy != uid {
		t.Fatalf("%+v", runs[0])
	}
	if _, err := fx.syncer.SyncNow(ctx, Filter{}, "2026-11-21", "2026-10-23", nil); err == nil {
		t.Fatal("颠倒的区间应被拒绝")
	}
}

func TestRunDueDisabled(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("账号 1", "ok")
	fx.listing(acct, "pe", "1")
	st := DefaultSettings()
	st.Enabled = false
	if err := fx.store.SaveSettings(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	if sum := fx.runDue(); sum.Total != 0 || len(fx.source.takeCalls()) != 0 {
		t.Fatalf("关掉后不该自动拉取: %+v", sum)
	}
}

func TestRefreshListingsMirrorsBothPlatforms(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	// 作品 1 两个平台都上架了：电脑版是另一个作品 ID 7，用关联字段指向 1。作品 2 只有手机版。
	fx.source.items[fmt.Sprintf("%d/pe", acct)] = []catalog.RemoteItem{{ItemID: "1", Name: "齿轮工坊"}, {ItemID: "2", Name: "核心前置库"}}
	fx.source.items[fmt.Sprintf("%d/pc", acct)] = []catalog.RemoteItem{{ItemID: "7", Name: "齿轮工坊", RelateItemID: "1"}}

	res, err := fx.syncer.RefreshListings(ctx, acct, nil)
	if err != nil || res != (catalog.MirrorResult{NewComponents: 2, Added: 3}) {
		t.Fatalf("%+v, %v", res, err)
	}
	components, _ := fx.cat.ListComponents(ctx)
	if len(components) != 2 || components[0].ItemID != "1" || len(components[0].Platforms) != 2 ||
		components[0].Platforms[1].ItemID != "7" || len(components[1].Platforms) != 1 {
		t.Fatalf("应是 2 个组件，作品 1 有两个平台: %+v", components)
	}

	// 一个平台失败不影响另一个，并把错误带出来。
	fx.source.errs[fmt.Sprintf("%d/pc", acct)] = errors.New("没有端游权限")
	fx.source.items[fmt.Sprintf("%d/pe", acct)] = append(fx.source.items[fmt.Sprintf("%d/pe", acct)], catalog.RemoteItem{ItemID: "3", Name: "田园厨房"})
	res, err = fx.syncer.RefreshListings(ctx, acct, nil)
	if err == nil || res != (catalog.MirrorResult{NewComponents: 1, Added: 1, Updated: 2}) {
		t.Fatalf("%+v, %v", res, err)
	}
	runs, _ := fx.store.RecentRuns(ctx, 1)
	if runs[0].Kind != "listings" || runs[0].Succeeded != 1 || runs[0].Failed != 1 || runs[0].Error == "" {
		t.Fatalf("%+v", runs[0])
	}
}

func TestComponentOnBothPlatformsIsPulledPerPlatform(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	// 实测的形状：同一件作品的电脑版是另一个作品 ID，用关联字段指向手机版那件。
	const item, itemPC = "4620000000000001375", "4620000000000009375"
	pe := fx.listing(acct, "pe", item)
	pc := fx.related(acct, "pc", itemPC, item)
	other := fx.listing(acct, "pe", "4620000000000002222")
	component := fx.component(pe)
	if fx.component(pc) != component || fx.component(other) == component {
		t.Fatal("同一个作品的两个平台应属于同一个组件")
	}
	fx.source.data[fmt.Sprintf("%d/pe/%s", acct, item)] = map[bjtime.Day]Totals{"2026-12-06": {OrderCount: 1, GrossDiamonds: 300, NetDiamonds: 300}}
	fx.source.data[fmt.Sprintf("%d/pc/%s", acct, itemPC)] = map[bjtime.Day]Totals{"2026-12-06": {OrderCount: 2, GrossDiamonds: 800, NetDiamonds: 800}}
	// 拿手机版的 ID 去取电脑版的订单，网易返回失败（实测）。
	fx.source.errs[fmt.Sprintf("%d/pc/%s", acct, item)] = errors.New("网易：作品不存在")

	// 按组件手动拉取：两个平台各用自己的作品 ID 拉一次，别的组件不动。
	sum, err := fx.syncer.SyncNow(ctx, Filter{ComponentID: component}, "2026-12-01", "2026-12-07", nil)
	if err != nil || sum.Total != 2 || sum.Succeeded != 2 {
		t.Fatalf("%+v, %v", sum, err)
	}
	calls := fx.source.takeCalls()
	want := []string{
		fmt.Sprintf("%d/pe/%s 2026-12-01~2026-12-07", acct, item),
		fmt.Sprintf("%d/pc/%s 2026-12-01~2026-12-07", acct, itemPC),
	}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	sums, _ := fx.store.SumByListing(ctx, fx.conn, "2026-12-01", "2026-12-07")
	if sums[pe].NetDiamonds != 300 || sums[pc].NetDiamonds != 800 {
		t.Fatalf("两个平台的流水应分开记: %+v", sums)
	}
	if points, _ := fx.store.Daily(ctx, []int64{pe, pc}, "2026-12-06", "2026-12-06"); points[0].NetDiamonds != 1100 {
		t.Fatalf("两个平台合计: %+v", points)
	}

	// 组件的拉取间隔对两个平台都生效；跳过拉取只按平台。
	twenty := int64(20)
	if _, err := fx.cat.UpdateComponent(ctx, component, catalog.ComponentPatch{SetInterval: true, Interval: &twenty}); err != nil {
		t.Fatal(err)
	}
	if err := fx.cat.SetSkipSync(ctx, component, "pc", true); err != nil {
		t.Fatal(err)
	}
	if err := fx.store.MakeDue(ctx, []int64{pe, pc, other}); err != nil {
		t.Fatal(err)
	}
	if sum := fx.runDue(); sum.Total != 2 || sum.Succeeded != 2 {
		t.Fatalf("%+v", sum)
	}
	calls = fx.source.takeCalls()
	want = []string{
		// 手机版只手动拉过 12-01 ~ 12-07，更早的本期和上一期没拉全：顺带往前补到 10-07（平时只重拉昨天和今天）。
		fmt.Sprintf("%d/pe/%s 2026-10-07~2026-12-07", acct, item),
		fmt.Sprintf("%d/pe/4620000000000002222 2026-10-07~2026-12-07", acct), // 从未拉过
	}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Fatalf("跳过拉取的电脑版不该被拉: calls = %v, want %v", calls, want)
	}
	if st := fx.state(pe); st.NextDueAt != fx.now.Add(20*time.Minute).Unix() {
		t.Fatalf("手机版应按组件的 20 分钟: %+v", st)
	}
	if st := fx.state(other); st.NextDueAt != fx.now.Add(30*time.Minute).Unix() {
		t.Fatalf("别的组件跟随全局: %+v", st)
	}
}
