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

// 这个文件测调度器"不留下以为拉了、其实没拉的日子"：没拉全的日子自动补上、补多远、补失败了怎么办，
// 以及每日回补按账号记。

// everyDay 让作品在 [from, to] 每天都有一单 100 钻。
func (fx *fixture) everyDay(accountID int64, platform, itemID, from, to string) {
	key := fmt.Sprintf("%d/%s/%s", accountID, platform, itemID)
	fx.source.mu.Lock()
	defer fx.source.mu.Unlock()
	fx.source.data[key] = map[bjtime.Day]Totals{}
	for _, d := range bjtime.Range(bjtime.Day(from), bjtime.Day(to)) {
		fx.source.data[key][d] = Totals{OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}
	}
}

func (fx *fixture) at(day string, hour, minute int) Summary {
	fx.t.Helper()
	fx.now = bj(day, hour, minute)
	return fx.runDue()
}

func (fx *fixture) setState(accountID int64, state string) {
	fx.t.Helper()
	if _, err := fx.conn.Exec(`UPDATE netease_accounts SET session_state = ? WHERE id = ?`, state, accountID); err != nil {
		fx.t.Fatal(err)
	}
}

// netOf 是 listing 在 [from, to] 的净钻石合计。
func (fx *fixture) netOf(listingID int64, from, to string) int64 {
	fx.t.Helper()
	sums, err := fx.store.SumByListing(context.Background(), fx.conn, bjtime.Day(from), bjtime.Day(to))
	if err != nil {
		fx.t.Fatal(err)
	}
	return sums[listingID].NetDiamonds
}

// incompleteDays 列出 listing 在 [from, to] 里没拉全的日子（没有这一行，或者是当天拉的）。
func (fx *fixture) incompleteDays(listingID int64, from, to string) []string {
	fx.t.Helper()
	var out []string
	for _, d := range bjtime.Range(bjtime.Day(from), bjtime.Day(to)) {
		var at int64
		err := fx.conn.QueryRow(`SELECT fetched_at FROM flow_daily WHERE listing_id = ? AND day = ?`, listingID, string(d)).Scan(&at)
		if err != nil || !CompleteDay(d, at) {
			out = append(out, string(d))
		}
	}
	return out
}

// 账号 11-10 起掉线，11-26 凌晨恢复：恢复后的第一轮（还没到回补时间）就把掉线期间没拉到的日子补上，从掉线前那个
// 只拉了一部分的 11-09 开始；2026-11 结算期（10-23 ~ 11-21）一天不缺，不用等第二天的回补。
// （审阅报告 F1 场景 b：修之前恢复后只拉昨天和今天，缺的 12 天要等到第二天 4 点的回补。）
func TestCatchUpAfterAccountOutage(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("账号 1", "ok")
	l := fx.listing(acct, "pe", "1")
	fx.everyDay(acct, "pe", "1", "2026-09-01", "2026-12-31")

	fx.at("2026-11-09", 10, 0) // 第一次拉取
	fx.setState(acct, "expired")
	for _, d := range bjtime.Range("2026-11-10", "2026-11-25") {
		fx.at(string(d), 5, 0) // 每天都过了回补时间：掉线的账号被跳过
	}
	fx.setState(acct, "ok")
	fx.source.takeCalls()

	fx.at("2026-11-26", 2, 0)
	if calls := fx.source.takeCalls(); fmt.Sprint(calls) != fmt.Sprintf("[%d/pe/1 2026-11-09~2026-11-26]", acct) {
		t.Fatalf("恢复后第一轮的窗口应从掉线前只拉了一部分的 11-09 开始：%v", calls)
	}
	if got := fx.netOf(l, "2026-10-23", "2026-11-21"); got != 3000 {
		t.Fatalf("2026-11 结算期 30 天应是 3000 钻：%d", got)
	}
	if missing := fx.incompleteDays(l, "2026-09-25", "2026-11-25"); len(missing) != 0 {
		t.Fatalf("还有没拉全的日子：%v", missing)
	}
	// 补完以后平时只拉昨天和今天。
	fx.at("2026-11-26", 2, 31)
	if calls := fx.source.takeCalls(); fmt.Sprint(calls) != fmt.Sprintf("[%d/pe/1 2026-11-25~2026-11-26]", acct) {
		t.Fatalf("补完以后：%v", calls)
	}
}

// 上线当天第一次拉取：本期和上一期都整段拉到（不只是回补的 35 天），2026-11 结算期的前 12 天不会一直空着。
// 之后的定时任务不再重拉这一大段。（审阅报告 F1 场景 a。）
func TestFirstSyncCoversCurrentAndPreviousPeriod(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("账号 1", "ok")
	l := fx.listing(acct, "pe", "1")
	fx.everyDay(acct, "pe", "1", "2026-09-01", "2026-12-31")

	fx.at("2026-12-08", 10, 0)
	if calls := fx.source.takeCalls(); fmt.Sprint(calls) != fmt.Sprintf("[%d/pe/1 2026-10-08~2026-12-08]", acct) {
		t.Fatalf("第一次拉取的窗口：%v", calls)
	}
	if got := fx.netOf(l, "2026-10-23", "2026-11-21"); got != 3000 {
		t.Fatalf("2026-11 结算期 30 天应是 3000 钻：%d", got)
	}
	for _, d := range bjtime.Range("2026-12-09", "2026-12-20") {
		fx.at(string(d), 10, 0) // 每天的回补
		fx.at(string(d), 10, 31)
	}
	for _, c := range fx.source.takeCalls() {
		if strings.Contains(c, "2026-10-08~") {
			t.Fatalf("第一次之后不该再从 10-08 整段重拉：%s", c)
		}
	}
	if got := fx.netOf(l, "2026-10-23", "2026-11-21"); got != 3000 {
		t.Fatalf("之后仍然完整：%d", got)
	}
}

// addPeriod 直接建一个结算期（flow 不依赖 ledger），calculated 为真时给它一行已经算好的"账号 × 平台"。
func (fx *fixture) addPeriod(year, month int, start, end string, calculatedFor int64) {
	fx.t.Helper()
	res, err := fx.conn.Exec(`INSERT INTO periods (year, month, start_day, end_day, settlement_day, created_at) VALUES (?, ?, ?, ?, 21, 0)`,
		year, month, start, end)
	if err != nil {
		fx.t.Fatal(err)
	}
	if calculatedFor == 0 {
		return
	}
	id, _ := res.LastInsertId()
	if _, err := fx.conn.Exec(`INSERT INTO period_accounts (period_id, account_id, platform, bank_amount_fen, total_diamonds,
		registered_diamonds, distributable_fen, company_fen, calculated_at) VALUES (?, ?, 'pe', 100, 0, 0, 0, 100, 1)`, id, calculatedFor); err != nil {
		fx.t.Fatal(err)
	}
}

// 补多远：至少本期和上一期；建了、还没算完的结算期往前延到它的第一天；最远 120 天（含今天）。算完了的不往前延。
func TestCatchUpReachesOpenPeriodsWithinLimit(t *testing.T) {
	first := func(setup func(fx *fixture, acct int64)) string {
		t.Helper()
		fx := newFixture(t)
		acct := fx.account("账号 1", "ok")
		fx.listing(acct, "pe", "1")
		setup(fx, acct)
		fx.at("2026-12-08", 2, 0) // 还没到回补时间：平时那一轮
		calls := fx.source.takeCalls()
		if len(calls) != 1 {
			t.Fatalf("%v", calls)
		}
		return strings.TrimPrefix(calls[0], fmt.Sprintf("%d/pe/1 ", acct))
	}
	if got := first(func(*fixture, int64) {}); got != "2026-10-08~2026-12-08" {
		t.Fatalf("没有结算期：本期和上一期 %s", got)
	}
	// 2026-09（08-23 ~ 09-22）建了还没算：延到 08-23。
	if got := first(func(fx *fixture, _ int64) { fx.addPeriod(2026, 9, "2026-08-23", "2026-09-22", 0) }); got != "2026-08-23~2026-12-08" {
		t.Fatalf("还没算完的 2026-09：%s", got)
	}
	// 还有更早的 2026-08（07-23 ~ 08-22）没算：最远只到 120 天前的 08-11。
	if got := first(func(fx *fixture, _ int64) {
		fx.addPeriod(2026, 8, "2026-07-23", "2026-08-22", 0)
		fx.addPeriod(2026, 9, "2026-08-23", "2026-09-22", 0)
	}); got != "2026-08-11~2026-12-08" {
		t.Fatalf("最远 120 天：%s", got)
	}
	// 2026-09 已经算完了（有算好的一行，也没有别的账号有流水没算）：不往前延。
	if got := first(func(fx *fixture, acct int64) { fx.addPeriod(2026, 9, "2026-08-23", "2026-09-22", acct) }); got != "2026-10-08~2026-12-08" {
		t.Fatalf("算完了的不延：%s", got)
	}
}

// 每日回补按账号记：会话失效、正忙、拉到一半发现不可用的账号不算"今天已回补"，恢复、空出来以后当天还会补；
// 回补过的账号当天不再回补。（修之前一轮回补之后不管谁被跳过都记成今天已回补。）
func TestBackfillIsRecordedPerAccount(t *testing.T) {
	fx := newFixture(t)
	a := fx.account("账号 1", "ok")
	b := fx.account("账号 2", "expired")
	c := fx.account("账号 3", "ok")
	fx.listing(a, "pe", "1")
	fx.listing(b, "pe", "2")
	fx.listing(c, "pe", "3")
	backfills := func(acct int64) int { return len(fx.runsOf("backfill", acct)) }

	fx.at("2026-12-07", 2, 0) // 回补时间之前：账号 1、3 第一次拉取
	// 4:30 账号 3 正被一批手动拉取占着；账号 1 回补；账号 2 会话失效被跳过。
	fx.now = bj("2026-12-07", 4, 30) // 先拨好时钟再起手动拉取：它在另一个 goroutine 里读时钟
	g := fx.gated()
	key := fmt.Sprintf("%d/pe/3", c)
	g.hold[key] = make(chan struct{})
	manual := make(chan struct{})
	go func() {
		defer close(manual)
		_, _ = fx.syncer.SyncNow(context.Background(), Filter{AccountID: c}, "2026-12-01", "2026-12-07", nil)
	}()
	waitEntered(t, g, key)
	fx.runDue()
	if backfills(a) != 1 || backfills(b) != 0 || backfills(c) != 0 {
		t.Fatalf("4:30：%d %d %d", backfills(a), backfills(b), backfills(c))
	}
	close(g.hold[key])
	waitDone(t, manual, "手动拉取")

	// 4:31：账号 3 空出来了，当天补上回补；账号 1 不再回补。
	fx.at("2026-12-07", 4, 31)
	if backfills(a) != 1 || backfills(c) != 1 {
		t.Fatalf("4:31：%d %d", backfills(a), backfills(c))
	}
	// 10:00：账号 2 恢复了，当天补上回补。
	fx.setState(b, "ok")
	fx.at("2026-12-07", 10, 0)
	if backfills(b) != 1 || backfills(a) != 1 || backfills(c) != 1 {
		t.Fatalf("10:00：%d %d %d", backfills(a), backfills(b), backfills(c))
	}
	if got, _ := fx.store.backfilledToday(context.Background(), "2026-12-07"); !got[a] || !got[b] || !got[c] {
		t.Fatalf("今天已回补：%v", got)
	}

	// 第二天：账号 1 回补到一半发现会话失效，不算回补过；恢复后当天再补。
	fx.source.errs[fmt.Sprintf("%d/pe/1", a)] = fmt.Errorf("拉取流水：%w", ErrAccountUnavailable)
	fx.at("2026-12-08", 4, 0)
	if got, _ := fx.store.backfilledToday(context.Background(), "2026-12-08"); got[a] || !got[b] || !got[c] {
		t.Fatalf("12-08 4:00：%v", got)
	}
	delete(fx.source.errs, fmt.Sprintf("%d/pe/1", a))
	fx.at("2026-12-08", 4, 5)
	if backfills(a) != 3 {
		t.Fatalf("恢复后当天再补：%d", backfills(a))
	}
	if got, _ := fx.store.backfilledToday(context.Background(), "2026-12-08"); !got[a] {
		t.Fatalf("12-08 4:05：%v", got)
	}
}

// 作品从网易作品列表里消失了几天又回来：回来后的第一轮把消失期间没拉的日子补上。第一次没看到的那天照常拉（连续两次
// 完整的列表里都没有才记消失），所以从 12-02（那天只拉到凌晨）补起。
func TestCatchUpAfterListingReappears(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("账号 1", "ok")
	l := fx.listing(acct, "pe", "1")
	fx.everyDay(acct, "pe", "1", "2026-09-01", "2026-12-31")
	key := fmt.Sprintf("%d/pe", acct)
	items := fx.source.items[key]

	fx.at("2026-12-01", 2, 0)
	fx.source.items[key] = nil // 下一次刷新作品列表时它不见了
	for _, d := range bjtime.Range("2026-12-02", "2026-12-05") {
		fx.at(string(d), 2, 0)
	}
	if missing := fx.incompleteDays(l, "2026-12-01", "2026-12-04"); fmt.Sprint(missing) != "[2026-12-02 2026-12-03 2026-12-04]" {
		t.Fatalf("消失期间不拉：%v", missing)
	}
	fx.source.items[key] = items // 又出现了
	fx.source.takeCalls()
	fx.at("2026-12-06", 2, 0)
	if calls := fx.source.takeCalls(); fmt.Sprint(calls) != fmt.Sprintf("[%d/pe/1 2026-12-02~2026-12-06]", acct) {
		t.Fatalf("回来后的第一轮：%v", calls)
	}
	if missing := fx.incompleteDays(l, "2026-10-06", "2026-12-05"); len(missing) != 0 {
		t.Fatalf("还有没拉全的：%v", missing)
	}
}

// 连续拉取失败几天后恢复：恢复的那一次从第一天没拉全的日子拉起。
func TestCatchUpAfterConsecutiveFailures(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("账号 1", "ok")
	l := fx.listing(acct, "pe", "1")
	fx.everyDay(acct, "pe", "1", "2026-09-01", "2026-12-31")
	key := fmt.Sprintf("%d/pe/1", acct)

	fx.at("2026-12-01", 2, 0)
	fx.source.errs[key] = errors.New("网易接口超时")
	for _, d := range bjtime.Range("2026-12-02", "2026-12-04") {
		if sum := fx.at(string(d), 2, 0); sum.Failed != 1 {
			t.Fatalf("%s：%+v", d, sum)
		}
	}
	delete(fx.source.errs, key)
	fx.source.takeCalls()
	if sum := fx.at("2026-12-05", 2, 0); sum.Succeeded != 1 {
		t.Fatalf("恢复：%+v", sum)
	}
	if calls := fx.source.takeCalls(); fmt.Sprint(calls) != fmt.Sprintf("[%d/pe/1 2026-12-01~2026-12-05]", acct) {
		t.Fatalf("恢复的那一次：%v", calls)
	}
	if missing := fx.incompleteDays(l, "2026-10-05", "2026-12-04"); len(missing) != 0 {
		t.Fatalf("还有没拉全的：%v", missing)
	}
	if st := fx.state(l); st.Failures != 0 || st.LastError != "" {
		t.Fatalf("%+v", st)
	}
}

// oldDaysFail 包着 fakeSource：窗口从 before 之前开始时报错，模拟网易取不回老日子。
type oldDaysFail struct {
	*fakeSource
	before bjtime.Day
}

func (o *oldDaysFail) DailyTotals(ctx context.Context, accountID int64, platform, itemID string, from, to bjtime.Day) (map[bjtime.Day]Totals, error) {
	o.fakeSource.mu.Lock()
	before := o.before
	if from < before {
		o.fakeSource.calls = append(o.fakeSource.calls, fmt.Sprintf("%d/%s/%s %s~%s 失败", accountID, platform, itemID, from, to))
		o.fakeSource.mu.Unlock()
		return nil, errors.New("网易：开始时间太早")
	}
	o.fakeSource.mu.Unlock()
	return o.fakeSource.DailyTotals(ctx, accountID, platform, itemID, from, to)
}

// 补缺口的那一段拉失败了：马上退回平时的窗口，今天的流水照样拉到、记成功；补缺口按退避时间再试（不是每一轮都试），
// 网易那边好了就补上。
func TestCatchUpFailureFallsBackAndBacksOff(t *testing.T) {
	fx := newFixture(t)
	logs := fx.captureLogs()
	acct := fx.account("账号 1", "ok")
	l := fx.listing(acct, "pe", "1")
	fx.everyDay(acct, "pe", "1", "2026-09-01", "2026-12-31")
	src := &oldDaysFail{fakeSource: fx.source, before: "2026-12-06"}
	fx.syncer.Source = src
	want := func(at string, calls ...string) {
		t.Helper()
		if got := fx.source.takeCalls(); fmt.Sprint(got) != fmt.Sprint(calls) {
			t.Fatalf("%s：%v\nwant %v", at, got, calls)
		}
	}
	pe := fmt.Sprintf("%d/pe/1 ", acct)

	if sum := fx.at("2026-12-07", 2, 0); sum.Succeeded != 1 || sum.Failed != 0 {
		t.Fatalf("退回平时的窗口算成功：%+v", sum)
	}
	want("2:00", pe+"2026-10-07~2026-12-07 失败", pe+"2026-12-06~2026-12-07")
	if st := fx.state(l); st.Failures != 0 || st.LastSuccessAt == 0 || fx.netOf(l, "2026-12-06", "2026-12-07") != 200 {
		t.Fatalf("今天的流水照样拉到：%+v", st)
	}
	if !strings.Contains(logs.String(), "补拉没拉全的日子失败") {
		t.Fatalf("日志：%s", logs.String())
	}

	fx.at("2026-12-07", 2, 30) // 到期；补缺口失败后 30 分钟可以再试
	want("2:30", pe+"2026-10-07~2026-12-07 失败", pe+"2026-12-06~2026-12-07")
	fx.at("2026-12-07", 3, 0) // 到期；第二次失败后要等 1 小时，这一轮只拉平时的
	want("3:00", pe+"2026-12-06~2026-12-07")

	src.mu.Lock()
	src.before = "" // 网易好了
	src.mu.Unlock()
	fx.at("2026-12-07", 3, 30)
	want("3:30", pe+"2026-10-07~2026-12-07")
	if missing := fx.incompleteDays(l, "2026-10-07", "2026-12-06"); len(missing) != 0 {
		t.Fatalf("补上了：%v", missing)
	}
}

// 补缺口不受取消影响的那部分：服务退出时被打断的不记补缺口失败，下次照常补。
func TestCancelledCatchUpIsNotAFailure(t *testing.T) {
	fx := newFixture(t)
	logs := fx.captureLogs()
	acct := fx.account("账号 1", "ok")
	l := fx.listing(acct, "pe", "1")
	g := fx.gated()
	key := fmt.Sprintf("%d/pe/1", acct)
	g.hold[key] = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = fx.syncer.RunDue(ctx)
	}()
	waitEntered(t, g, key)
	cancel()
	waitDone(t, done, "被取消的一轮")
	if fx.syncer.catchUpAllowed(l, fx.now) != true || strings.Contains(logs.String(), "补拉没拉全的日子失败") {
		t.Fatalf("取消不是补缺口失败：%s", logs.String())
	}
	close(g.hold[key])
	fx.now = fx.now.Add(time.Minute)
	fx.source.takeCalls()
	fx.runDue()
	if calls := fx.source.takeCalls(); len(calls) != 1 || !strings.Contains(calls[0], "2026-10-07~") {
		t.Fatalf("下一轮照常补：%v", calls)
	}
}

// 网易作品列表不完整（说有 3 件，只给了 1 件）：拿到的照常新增、更新，一件都不标消失；这次刷新记成失败、写清原因，
// 没拿到的作品照常拉流水。（修之前没拿到的全被标成"已消失"，调度器从此不拉它们。）
func TestIncompleteItemListMarksNothingVanished(t *testing.T) {
	fx := newFixture(t)
	logs := fx.captureLogs()
	acct := fx.account("账号 1", "ok")
	a := fx.listing(acct, "pe", "1")
	b := fx.listing(acct, "pe", "2")
	key := fmt.Sprintf("%d/pe", acct)
	fx.source.items[key] = []catalog.RemoteItem{{ItemID: "1", Name: "改了名"}, {ItemID: "3", Name: "新作品"}}
	fx.source.want[key] = 5

	_, err := fx.syncer.RefreshListings(context.Background(), acct, nil)
	if e, ok := apperr.As(err); !ok || e.Code != "netease_list_incomplete" || !strings.Contains(e.Message, "网易说有 5 件，只拿到 2 件") {
		t.Fatalf("%v", err)
	}
	var missing int
	if err := fx.conn.QueryRow(`SELECT COUNT(*) FROM listings WHERE missing_since IS NOT NULL`).Scan(&missing); err != nil || missing != 0 {
		t.Fatalf("不该标消失：%d, %v", missing, err)
	}
	var name string
	fx.conn.QueryRow(`SELECT name FROM components WHERE id = ?`, fx.component(a)).Scan(&name)
	var added int
	fx.conn.QueryRow(`SELECT COUNT(*) FROM listings WHERE item_id = '3'`).Scan(&added)
	if name != "改了名" || added != 1 {
		t.Fatalf("拿到的照常更新、新增：%q %d", name, added)
	}
	runs := fx.runsOf("listings", acct)
	if len(runs) != 1 || runs[0].Failed != 1 || !strings.Contains(runs[0].Error, "作品列表不完整") {
		t.Fatalf("拉取记录：%+v", runs)
	}
	// 定时任务里同样：日志里有一条 WARN，没拿到的作品 2 照常拉流水。
	fx.now = fx.now.Add(11 * time.Minute)
	fx.source.takeCalls()
	fx.runDue()
	if !strings.Contains(logs.String(), "作品列表不完整") {
		t.Fatalf("日志：%s", logs.String())
	}
	if st := fx.state(b); st.LastSuccessAt == 0 {
		t.Fatalf("作品 2 照常拉：%+v", st)
	}
}

// coverageOf 是 RecentCoverage 里 id 那一项。
func (fx *fixture) coverageOf(today string, ids ...int64) map[int64]Coverage {
	fx.t.Helper()
	got, err := fx.store.RecentCoverage(context.Background(), ids, bjtime.Day(today))
	if err != nil {
		fx.t.Fatal(err)
	}
	return got
}

// 拉取状态里"实际拉全到哪天"按流水算，不看拉过的范围：账号掉线期间 synced_to 停在掉线那天，看不出掉线当天只拉了
// 一部分、之后一天没拉；这里要数出来。恢复、补完以后没有缺口，今天拉过就算到今天。从没拉过的全缺。
func TestRecentCoverage(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("账号 1", "ok")
	l := fx.listing(acct, "pe", "1")
	skipped := fx.listing(acct, "pe", "2")
	if _, err := fx.conn.Exec(`UPDATE listings SET skip_sync = 1 WHERE id = ?`, skipped); err != nil {
		t.Fatal(err)
	}
	fx.everyDay(acct, "pe", "1", "2026-09-01", "2026-12-31")

	fx.at("2026-11-09", 10, 0) // 第一次拉取：09-09 ~ 11-09，11-09 只拉到 10 点
	fx.setState(acct, "expired")
	fx.now = bj("2026-11-25", 12, 0)
	fx.runDue()
	if st := fx.state(l); st.SyncedTo != "2026-11-09" {
		t.Fatalf("拉取状态：%+v", st)
	}
	// 最近 62 天是 09-25 ~ 11-25：拉全到 11-08；11-09（只拉了一部分）和 11-10 ~ 11-24 共 16 天没拉全，今天不算。
	got := fx.coverageOf("2026-11-25", l, skipped)
	if got[l] != (Coverage{CoveredThrough: "2026-11-08", MissingDays: 16}) {
		t.Fatalf("掉线期间：%+v", got[l])
	}
	if got[skipped] != (Coverage{MissingDays: RecentDays - 1}) {
		t.Fatalf("从没拉过的：%+v", got[skipped])
	}

	fx.setState(acct, "ok")
	fx.at("2026-11-26", 2, 0) // 恢复后第一轮补上 11-09 ~ 11-26
	if got := fx.coverageOf("2026-11-26", l)[l]; got != (Coverage{CoveredThrough: "2026-11-26"}) {
		t.Fatalf("补完以后：%+v", got)
	}
	// 第二天还没拉：今天不算缺口，昨天只拉到凌晨 2 点、算缺 1 天；这一轮拉完（昨天和今天）就齐了。
	if got := fx.coverageOf("2026-11-27", l)[l]; got != (Coverage{CoveredThrough: "2026-11-25", MissingDays: 1}) {
		t.Fatalf("第二天还没拉：%+v", got)
	}
	fx.at("2026-11-27", 0, 30)
	if got := fx.coverageOf("2026-11-27", l)[l]; got != (Coverage{CoveredThrough: "2026-11-27"}) {
		t.Fatalf("第二天拉过：%+v", got)
	}
	// 中间缺一天：连续拉全到它的前一天，缺 1 天。
	fx.dropDay(l, "2026-11-20")
	if got := fx.coverageOf("2026-11-26", l)[l]; got != (Coverage{CoveredThrough: "2026-11-19", MissingDays: 1}) {
		t.Fatalf("中间缺一天：%+v", got)
	}

	// 只读这段日子的行：走 day 上的索引，不扫整张流水表。
	rows, err := fx.conn.Query(`EXPLAIN QUERY PLAN `+recentCoverageQuery, "2026-09-25", "2026-11-25")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if p := strings.Join(plan, "; "); !strings.Contains(p, "idx_flow_daily_day") {
		t.Fatalf("查询计划：%s", p)
	}
}
