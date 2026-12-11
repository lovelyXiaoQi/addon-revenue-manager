package flow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
)

// lockedBuffer 是并发安全的日志缓冲。
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLogs 让调度器的日志写进缓冲。
func (fx *fixture) captureLogs() *lockedBuffer {
	buf := &lockedBuffer{}
	fx.syncer.Log = slog.New(slog.NewTextHandler(buf, nil))
	return buf
}

// gatedSource 包着 fakeSource，给某些调用装"闸门"（键同 fakeSource："账号/平台/作品"，作品列表是"账号/平台"）：
//
//   - hold：调用先在 entered 上报键，然后一直等到这道闸被打开（close）或 ctx 结束；ctx 结束时像真的网易客户端
//     一样返回 ctx.Err()（被取消的请求）；
//   - cancelAfter：数据拿到手、交回去之前调用（模拟"网易刚回复就被取消"）。
type gatedSource struct {
	*fakeSource
	mu          sync.Mutex
	hold        map[string]chan struct{}
	cancelAfter map[string]func()
	entered     chan string
}

func newGatedSource(f *fakeSource) *gatedSource {
	return &gatedSource{fakeSource: f, hold: map[string]chan struct{}{}, cancelAfter: map[string]func(){},
		entered: make(chan string, 16)}
}

func (g *gatedSource) gate(ctx context.Context, key string) error {
	g.mu.Lock()
	gate := g.hold[key]
	g.mu.Unlock()
	if gate == nil {
		return nil
	}
	g.entered <- key
	select {
	case <-gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *gatedSource) after(key string) {
	g.mu.Lock()
	fn := g.cancelAfter[key]
	g.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (g *gatedSource) ListItems(ctx context.Context, accountID int64, platform string) (ItemList, error) {
	key := fmt.Sprintf("%d/%s", accountID, platform)
	if err := g.gate(ctx, key); err != nil {
		return ItemList{}, err
	}
	list, err := g.fakeSource.ListItems(ctx, accountID, platform)
	g.after(key)
	return list, err
}

func (g *gatedSource) DailyTotals(ctx context.Context, accountID int64, platform, itemID string, from, to bjtime.Day) (map[bjtime.Day]Totals, error) {
	key := fmt.Sprintf("%d/%s/%s", accountID, platform, itemID)
	if err := g.gate(ctx, key); err != nil {
		return nil, err
	}
	days, err := g.fakeSource.DailyTotals(ctx, accountID, platform, itemID, from, to)
	g.after(key)
	return days, err
}

// gated 把调度器的流水来源换成带闸门的。
func (fx *fixture) gated() *gatedSource {
	g := newGatedSource(fx.source)
	fx.syncer.Source = g
	return g
}

func waitEntered(t *testing.T, g *gatedSource, key string) {
	t.Helper()
	select {
	case got := <-g.entered:
		if got != key {
			t.Fatalf("先到闸门的是 %s，want %s", got, key)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("10 秒内没有走到 %s", key)
	}
}

// waitDone 等一个应当很快结束的调用；10 秒还没结束就是卡住了（防止测试本身挂死，不靠它判定结果）。
func waitDone(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s 卡住了", what)
	}
}

// runsOf 找出某种拉取、某个账号的全部拉取记录（还在跑的也算），新的在前。
func (fx *fixture) runsOf(kind string, accountID int64) []Run {
	fx.t.Helper()
	runs, err := fx.store.RecentRuns(context.Background(), 200)
	if err != nil {
		fx.t.Fatal(err)
	}
	var out []Run
	for _, r := range runs {
		if r.Kind == kind && r.AccountID == accountID {
			out = append(out, r)
		}
	}
	return out
}

// ───────────────────────── 1. 刷新作品列表的汇总 ─────────────────────────

// addMirror 要把 MirrorResult 的每一项都加上：以后 catalog 加了新的计数，这里漏加就会失败。
func TestAddMirrorSumsEveryField(t *testing.T) {
	var one catalog.MirrorResult
	v := reflect.ValueOf(&one).Elem()
	for i := range v.NumField() {
		if v.Field(i).Kind() != reflect.Int {
			t.Fatalf("MirrorResult.%s 不是整数，addMirror 要另外处理", v.Type().Field(i).Name)
		}
		v.Field(i).SetInt(int64(i + 1))
	}
	var total catalog.MirrorResult
	addMirror(&total, one)
	addMirror(&total, one)
	tv := reflect.ValueOf(total)
	for i := range tv.NumField() {
		if tv.Field(i).Int() != int64(2*(i+1)) {
			t.Fatalf("MirrorResult.%s 没有加进合计：%+v", tv.Type().Field(i).Name, total)
		}
	}
}

// 两件电脑版作品指向同一件手机版作品：后一件只好自成一个组件（Mismatched）。真的镜像数出来的要出现在汇总里。
func TestRefreshListingsCountsMismatched(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	fx.source.items[fmt.Sprintf("%d/pe", acct)] = []catalog.RemoteItem{{ItemID: "1", Name: "齿轮工坊"}}
	fx.source.items[fmt.Sprintf("%d/pc", acct)] = []catalog.RemoteItem{
		{ItemID: "7", Name: "齿轮工坊", RelateItemID: "1"},
		{ItemID: "8", Name: "齿轮工坊（旧）", RelateItemID: "1"},
	}
	res, err := fx.syncer.RefreshListings(ctx, acct, nil)
	if err != nil || res != (catalog.MirrorResult{NewComponents: 2, Added: 3, Mismatched: 1}) {
		t.Fatalf("第一次：%+v, %v", res, err)
	}
	// 每次镜像都重新数一遍。
	res, err = fx.syncer.RefreshListings(ctx, acct, nil)
	if err != nil || res != (catalog.MirrorResult{Updated: 3, Mismatched: 1}) {
		t.Fatalf("第二次：%+v, %v", res, err)
	}
}

// ───────────────────────── 2. 被取消时的收尾 ─────────────────────────

// 拉到一半被取消：拉取记录以"已中止"收尾（有结束时间，数字是取消前做完的）；被打断的那个不算失败、拉取状态不动；
// 没轮到的不碰；日志里没有 ERROR，也没有"拉取失败"。之后再拉一次能正常完成。
func TestCancelMidRunFinishesTheRunAsAborted(t *testing.T) {
	fx := newFixture(t)
	logs := fx.captureLogs()
	acct := fx.account("账号 1", "ok")
	a, b, c := fx.listing(acct, "pe", "1"), fx.listing(acct, "pe", "2"), fx.listing(acct, "pe", "3")
	fx.source.data[fmt.Sprintf("%d/pe/1", acct)] = map[bjtime.Day]Totals{"2026-12-06": {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}}
	g := fx.gated()
	keyB := fmt.Sprintf("%d/pe/2", acct)
	g.hold[keyB] = make(chan struct{})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var sum Summary
	var err error
	go func() {
		defer close(done)
		sum, err = fx.syncer.SyncNow(ctx, Filter{AccountID: acct}, "2026-12-01", "2026-12-07", nil)
	}()
	waitEntered(t, g, keyB) // 第一个已经拉完，第二个正在等网易
	cancel()
	waitDone(t, done, "被取消的拉取")

	if err != nil || sum.Total != 3 || sum.Succeeded != 1 || sum.Failed != 0 {
		t.Fatalf("取消前做完了一个，被打断的不算失败：%+v, %v", sum, err)
	}
	runs := fx.runsOf("manual", acct)
	if len(runs) != 1 || runs[0].FinishedAt == 0 || runs[0].Error != "已中止" || runs[0].Total != 3 || runs[0].Succeeded != 1 ||
		runs[0].Failed != 0 {
		t.Fatalf("拉取记录应以已中止收尾：%+v", runs)
	}
	if st := fx.state(a); st.LastSuccessAt == 0 || st.SyncedTo != "2026-12-07" {
		t.Fatalf("取消前拉完的照常记下：%+v", st)
	}
	if st := fx.state(b); st != (State{}) {
		t.Fatalf("被打断的那个拉取状态不该动：%+v", st)
	}
	if st := fx.state(c); st != (State{}) {
		t.Fatalf("没轮到的不该动：%+v", st)
	}
	if out := logs.String(); strings.Contains(out, "level=ERROR") || strings.Contains(out, "拉取流水失败") {
		t.Fatalf("取消不是出错：%s", out)
	}

	// 之后再拉一次：都能正常完成。
	close(g.hold[keyB])
	sum, err = fx.syncer.SyncNow(context.Background(), Filter{AccountID: acct}, "2026-12-01", "2026-12-07", nil)
	if err != nil || sum.Total != 3 || sum.Succeeded != 3 {
		t.Fatalf("再拉一次：%+v, %v", sum, err)
	}
	if st := fx.state(b); st.LastSuccessAt == 0 || st.Failures != 0 {
		t.Fatalf("再拉一次以后：%+v", st)
	}
}

// 网易刚回复、数据已经在手上时被取消：这一个的数据整段保存、记成成功（不能拿到了又扔掉，更不能存一半），
// 后面的不再拉。
func TestDataInHandIsSavedWholeWhenCancelled(t *testing.T) {
	fx := newFixture(t)
	logs := fx.captureLogs()
	acct := fx.account("账号 1", "ok")
	a, b := fx.listing(acct, "pe", "1"), fx.listing(acct, "pe", "2")
	fx.source.data[fmt.Sprintf("%d/pe/1", acct)] = map[bjtime.Day]Totals{
		"2026-12-02": {OrderCount: 2, GrossDiamonds: 600, NetDiamonds: 600},
		"2026-12-05": {OrderCount: 1, GrossDiamonds: 300, NetDiamonds: 300},
	}
	g := fx.gated()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g.cancelAfter[fmt.Sprintf("%d/pe/1", acct)] = cancel

	sum, err := fx.syncer.SyncNow(ctx, Filter{AccountID: acct}, "2026-12-01", "2026-12-07", nil)
	if err != nil || sum.Succeeded != 1 || sum.Failed != 0 {
		t.Fatalf("拿到手的那个算成功：%+v, %v", sum, err)
	}
	var rows int
	if err := fx.conn.QueryRow(`SELECT COUNT(*) FROM flow_daily WHERE listing_id = ? AND day BETWEEN '2026-12-01' AND '2026-12-07'`, a).
		Scan(&rows); err != nil {
		t.Fatal(err)
	}
	sums, _ := fx.store.SumByListing(context.Background(), fx.conn, "2026-12-01", "2026-12-07")
	if rows != 7 || sums[a].NetDiamonds != 900 {
		t.Fatalf("整段 7 天都要保存：%d 行，%+v", rows, sums[a])
	}
	if st := fx.state(a); st.LastSuccessAt == 0 || st.SyncedFrom != "2026-12-01" || st.SyncedTo != "2026-12-07" {
		t.Fatalf("保存了就记成功：%+v", st)
	}
	if st := fx.state(b); st != (State{}) {
		t.Fatalf("后面的不再拉：%+v", st)
	}
	if runs := fx.runsOf("manual", acct); len(runs) != 1 || runs[0].FinishedAt == 0 || runs[0].Error != "已中止" || runs[0].Succeeded != 1 {
		t.Fatalf("拉取记录：%+v", runs)
	}
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("日志：%s", logs.String())
	}
}

// 刷新作品列表时被取消：已经镜像了的平台算数，正在读的那个平台不算失败；拉取记录以"已中止"收尾；没有 ERROR。
func TestCancelDuringRefreshListings(t *testing.T) {
	fx := newFixture(t)
	logs := fx.captureLogs()
	acct := fx.account("账号 1", "ok")
	fx.source.items[fmt.Sprintf("%d/pe", acct)] = []catalog.RemoteItem{{ItemID: "1", Name: "齿轮工坊"}}
	fx.source.items[fmt.Sprintf("%d/pc", acct)] = []catalog.RemoteItem{{ItemID: "7", Name: "齿轮工坊", RelateItemID: "1"}}
	g := fx.gated()
	keyPC := fmt.Sprintf("%d/pc", acct)
	g.hold[keyPC] = make(chan struct{})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var res catalog.MirrorResult
	var err error
	go func() {
		defer close(done)
		res, err = fx.syncer.RefreshListings(ctx, acct, nil)
	}()
	waitEntered(t, g, keyPC)
	cancel()
	waitDone(t, done, "被取消的刷新")
	if !errors.Is(err, context.Canceled) || res != (catalog.MirrorResult{NewComponents: 1, Added: 1}) {
		t.Fatalf("手机版已经镜像了，返回的错误说明被取消了：%+v, %v", res, err)
	}
	runs := fx.runsOf("listings", acct)
	if len(runs) != 1 || runs[0].FinishedAt == 0 || runs[0].Error != "已中止" || runs[0].Succeeded != 1 || runs[0].Failed != 0 {
		t.Fatalf("拉取记录应以已中止收尾：%+v", runs)
	}
	if out := logs.String(); strings.Contains(out, "level=ERROR") {
		t.Fatalf("取消不是出错：%s", out)
	}
	// 之后再刷新一次：电脑版也镜像进来。
	close(g.hold[keyPC])
	if res, err := fx.syncer.RefreshListings(context.Background(), acct, nil); err != nil || res.Added != 1 || res.Updated != 1 {
		t.Fatalf("再刷新一次：%+v, %v", res, err)
	}
}

// 排队等一个正忙的账号时被取消：不用等那边跑完就停下，不记拉取记录。
func TestCancelWhileWaitingForABusyAccount(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("账号 1", "ok")
	fx.listing(acct, "pe", "1")
	g := fx.gated()
	key := fmt.Sprintf("%d/pe/1", acct)
	g.hold[key] = make(chan struct{})
	first := make(chan struct{})
	go func() {
		defer close(first)
		_, _ = fx.syncer.SyncNow(context.Background(), Filter{AccountID: acct}, "2026-12-01", "2026-12-07", nil)
	}()
	waitEntered(t, g, key) // 账号被第一批占着
	queued := make(chan int64, 4)
	fx.syncer.waiting = func(accountID int64) { queued <- accountID }

	// 手动拉取排上队以后再取消。
	ctx, cancel := context.WithCancel(context.Background())
	second := make(chan struct{})
	var sum Summary
	var err error
	go func() {
		defer close(second)
		sum, err = fx.syncer.SyncNow(ctx, Filter{AccountID: acct}, "2026-12-01", "2026-12-07", nil)
	}()
	if got := <-queued; got != acct {
		t.Fatalf("排队的账号：%d", got)
	}
	cancel()
	waitDone(t, second, "排队时被取消的拉取")
	if err != nil || !sum.Aborted || sum.Total != 1 || sum.Succeeded != 0 || sum.Failed != 0 || len(sum.RunIDs) != 0 ||
		fmt.Sprint(sum.Errors) != "[已中止]" {
		t.Fatalf("排队时被取消：%+v, %v", sum, err)
	}

	// 人工刷新作品列表排上队以后再取消。
	ctx, cancel = context.WithCancel(context.Background())
	third := make(chan struct{})
	var refreshErr error
	go func() {
		defer close(third)
		_, refreshErr = fx.syncer.RefreshListings(ctx, acct, nil)
	}()
	<-queued
	cancel()
	waitDone(t, third, "排队时被取消的刷新")
	if !errors.Is(refreshErr, context.Canceled) {
		t.Fatalf("排队时被取消的刷新：%v", refreshErr)
	}
	if runs := fx.runsOf("manual", acct); len(runs) != 1 {
		t.Fatalf("只有第一批的拉取记录：%+v", runs)
	}
	if runs := fx.runsOf("listings", acct); len(runs) != 0 {
		t.Fatalf("排队时被取消的刷新不记拉取记录：%+v", runs)
	}
	close(g.hold[key])
	waitDone(t, first, "第一批")
}

// ───────────────────────── 4. 定时任务不被一个忙账号堵住 ─────────────────────────

// 一个账号正被一大批手动拉取占着：定时任务这一轮跳过它（作品列表、流水都是），照样把别的账号刷新、拉完；
// 被跳过的下一轮再来。
func TestScheduleSkipsABusyAccount(t *testing.T) {
	fx := newFixture(t)
	busy := fx.account("账号 1", "ok")
	free := fx.account("账号 2", "ok")
	b1 := fx.listing(busy, "pe", "1")
	f1 := fx.listing(free, "pe", "2")
	g := fx.gated()
	key := fmt.Sprintf("%d/pe/1", busy)
	g.hold[key] = make(chan struct{})
	manual := make(chan struct{})
	go func() {
		defer close(manual)
		_, _ = fx.syncer.SyncNow(context.Background(), Filter{AccountID: busy}, "2026-11-01", "2026-12-07", nil)
	}()
	waitEntered(t, g, key)

	round := make(chan struct{})
	var sum Summary
	go func() {
		defer close(round)
		sum = fx.runDue()
	}()
	waitDone(t, round, "账号 1 正忙时的定时任务")
	if sum.Total != 1 || sum.Succeeded != 1 {
		t.Fatalf("这一轮只拉了空闲的账号：%+v", sum)
	}
	if st := fx.state(f1); st.LastSuccessAt == 0 {
		t.Fatalf("空闲账号的流水照常拉：%+v", st)
	}
	if runs := fx.runsOf("listings", free); len(runs) != 1 || runs[0].FinishedAt == 0 {
		t.Fatalf("空闲账号的作品列表照常刷新：%+v", runs)
	}
	if runs := fx.runsOf("listings", busy); len(runs) != 0 {
		t.Fatalf("正忙的账号这一轮不刷新：%+v", runs)
	}

	// 手动的那一批结束以后，下一轮补上正忙账号的作品列表（流水刚被手动拉过，还没到期）。
	close(g.hold[key])
	waitDone(t, manual, "手动拉取")
	fx.now = fx.now.Add(time.Minute)
	fx.runDue()
	if runs := fx.runsOf("listings", busy); len(runs) != 1 || runs[0].FinishedAt == 0 {
		t.Fatalf("下一轮补上：%+v", runs)
	}
	if st := fx.state(b1); st.LastSuccessAt == 0 {
		t.Fatalf("手动拉取照常完成：%+v", st)
	}
}

// ───────────────────────── 5. 刷新作品列表失败后的重试间隔 ─────────────────────────

// 刷新失败后不是每一轮都重试：10 分钟后再试，之后连续失败时间隔加倍；账号重新登录过就马上再试；
// 人工刷新不受间隔限制，它不论成败都让定时那一路重新计时。
func TestFailedListingsRefreshBacksOff(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	key := fmt.Sprintf("%d/pe", acct)
	fx.source.items[key] = []catalog.RemoteItem{{ItemID: "1", Name: "齿轮工坊"}}
	fx.source.errs[key] = errors.New("网易开发者平台请求失败（HTTP 502）")
	start := fx.now
	attempts := func() int { return len(fx.runsOf("listings", acct)) }
	at := func(d time.Duration) {
		t.Helper()
		fx.now = start.Add(d)
		fx.runDue()
	}

	at(0)
	if attempts() != 1 {
		t.Fatalf("第一轮就刷新：%d", attempts())
	}
	at(time.Minute)
	at(9 * time.Minute)
	if attempts() != 1 {
		t.Fatalf("失败后不该每一轮都重试：%d", attempts())
	}
	at(10 * time.Minute) // 第一次失败后 10 分钟
	if attempts() != 2 {
		t.Fatalf("10 分钟后再试：%d", attempts())
	}
	at(29 * time.Minute)
	if attempts() != 2 {
		t.Fatalf("第二次失败后等 20 分钟：%d", attempts())
	}
	at(30 * time.Minute)
	if attempts() != 3 {
		t.Fatalf("20 分钟后再试：%d", attempts())
	}

	// 账号重新登录过（会话失效后恢复、换了 Cookie）：马上再试，不等间隔。
	at(31 * time.Minute)
	if attempts() != 3 {
		t.Fatalf("%d", attempts())
	}
	if _, err := fx.conn.Exec(`UPDATE netease_accounts SET last_login_at = ? WHERE id = ?`, start.Add(31*time.Minute+30*time.Second).Unix(), acct); err != nil {
		t.Fatal(err)
	}
	at(32 * time.Minute)
	if attempts() != 4 {
		t.Fatalf("重新登录以后马上再试：%d", attempts())
	}
	at(33 * time.Minute)
	if attempts() != 4 {
		t.Fatalf("重新登录只让它提前一次：%d", attempts())
	}

	// 人工刷新不受间隔限制；成功了，定时那一路从这时起按刷新间隔（默认 15 分钟）重新计时。
	delete(fx.source.errs, key)
	fx.now = start.Add(34 * time.Minute)
	if _, err := fx.syncer.RefreshListings(ctx, acct, nil); err != nil {
		t.Fatal(err)
	}
	if attempts() != 5 {
		t.Fatalf("人工刷新：%d", attempts())
	}
	at(34*time.Minute + 14*time.Minute)
	if attempts() != 5 {
		t.Fatalf("成功以后按刷新间隔：%d", attempts())
	}
	at(34*time.Minute + 15*time.Minute)
	if attempts() != 6 {
		t.Fatalf("到了刷新间隔：%d", attempts())
	}

	// 人工刷新失败也重新计时：从这次失败算起 10 分钟后定时再试（连续失败的次数从头算）。
	fx.source.errs[key] = errors.New("网易作品列表自相矛盾")
	fx.now = start.Add(100 * time.Minute)
	if _, err := fx.syncer.RefreshListings(ctx, acct, nil); err == nil {
		t.Fatal("应当失败")
	}
	at(109 * time.Minute)
	if attempts() != 7 {
		t.Fatalf("人工失败以后：%d", attempts())
	}
	at(110 * time.Minute)
	if attempts() != 8 {
		t.Fatalf("人工失败 10 分钟后定时再试：%d", attempts())
	}
}

// 定时任务刷新作品列表时服务退出：这条拉取记录以"已中止"收尾，不算刷新失败，不打 WARN、ERROR，
// 这一轮也不再往下拉流水。
func TestCancelDuringScheduledRound(t *testing.T) {
	fx := newFixture(t)
	logs := fx.captureLogs()
	acct := fx.account("账号 1", "ok")
	l := fx.listing(acct, "pe", "1")
	g := fx.gated()
	key := fmt.Sprintf("%d/pe", acct)
	g.hold[key] = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = fx.syncer.RunDue(ctx)
	}()
	waitEntered(t, g, key)
	cancel()
	waitDone(t, done, "被取消的定时任务")
	if runs := fx.runsOf("listings", acct); len(runs) != 1 || runs[0].FinishedAt == 0 || runs[0].Error != "已中止" {
		t.Fatalf("刷新作品列表的记录：%+v", runs)
	}
	if st := fx.state(l); st != (State{}) {
		t.Fatalf("这一轮不再往下拉：%+v", st)
	}
	if out := logs.String(); strings.Contains(out, "level=ERROR") || strings.Contains(out, "level=WARN") {
		t.Fatalf("取消不是出错：%s", out)
	}
	// 被取消的不算一次失败：下一轮照常刷新。
	close(g.hold[key])
	fx.now = fx.now.Add(time.Minute)
	fx.runDue()
	if runs := fx.runsOf("listings", acct); len(runs) != 2 || runs[0].Error != "" {
		t.Fatalf("下一轮照常刷新：%+v", runs)
	}
}

// ───────────────────────── 3. 上次进程留下的"进行中"记录 ─────────────────────────

// 服务启动时把没有结束时间的拉取记录收掉：结束时间记成现在，原因是服务重启；数字不动，已经结束的不碰。
func TestAbortUnfinishedRuns(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	for _, r := range []struct {
		kind     string
		started  int64
		finished any
		errText  any
	}{
		{"schedule", 100, 160, nil},
		{"manual", 200, nil, nil},
		{"listings", 300, nil, nil},
		{"backfill", 400, 460, "网易接口超时"},
	} {
		if _, err := fx.conn.Exec(`INSERT INTO sync_runs (kind, account_id, started_at, finished_at, total, succeeded, failed, error)
			VALUES (?, ?, ?, ?, 3, 1, 1, ?)`, r.kind, acct, r.started, r.finished, r.errText); err != nil {
			t.Fatal(err)
		}
	}
	n, err := fx.store.AbortUnfinishedRuns(ctx)
	if err != nil || n != 2 {
		t.Fatalf("收掉了 %d 条：%v", n, err)
	}
	runs, _ := fx.store.RecentRuns(ctx, 10)
	got := map[string]Run{}
	for _, r := range runs {
		got[r.Kind] = r
	}
	for _, kind := range []string{"manual", "listings"} {
		if r := got[kind]; r.FinishedAt != fx.now.Unix() || r.Error != "已中止：服务重启" || r.Total != 3 ||
			r.Succeeded != 1 || r.Failed != 1 {
			t.Fatalf("%s：%+v", kind, r)
		}
	}
	if r := got["schedule"]; r.FinishedAt != 160 || r.Error != "" {
		t.Fatalf("已经结束的不碰：%+v", r)
	}
	if r := got["backfill"]; r.FinishedAt != 460 || r.Error != "网易接口超时" {
		t.Fatalf("已经结束的不碰：%+v", r)
	}
	if n, err := fx.store.AbortUnfinishedRuns(ctx); err != nil || n != 0 {
		t.Fatalf("第二次：%d, %v", n, err)
	}
}

// ───────────────────────── 6. 明说哪些账号不可用 ─────────────────────────

// 拉取的结果明说哪些账号因为不可用没拉完、原因、跳过了几个；那个账号剩下的不再尝试、不算失败。
func TestSummaryNamesUnavailableAccounts(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	down := fx.account("账号 1", "ok")
	up := fx.account("账号 2", "ok")
	d1, d2, d3 := fx.listing(down, "pe", "1"), fx.listing(down, "pe", "2"), fx.listing(down, "pe", "3")
	u1 := fx.listing(up, "pe", "4")
	// 第二个作品时发现会话失效、又没能重新登录。
	fx.source.errs[fmt.Sprintf("%d/pe/2", down)] = fmt.Errorf("拉取流水：%w", ErrAccountUnavailable)

	sum, err := fx.syncer.SyncNow(ctx, Filter{}, "2026-12-01", "2026-12-07", nil)
	if err != nil || sum.Total != 4 || sum.Succeeded != 2 || sum.Failed != 0 || sum.Aborted {
		t.Fatalf("%+v, %v", sum, err)
	}
	want := []UnavailableAccount{{AccountID: down, Reason: "拉取流水：网易账号不可用", Skipped: 2}}
	if !reflect.DeepEqual(sum.Unavailable, want) {
		t.Fatalf("不可用的账号：%+v, want %+v", sum.Unavailable, want)
	}
	if fx.state(d1).LastSuccessAt == 0 || fx.state(d2) != (State{}) || fx.state(d3) != (State{}) || fx.state(u1).LastSuccessAt == 0 {
		t.Fatal("不可用的账号剩下的不再尝试、不记失败；别的账号照常")
	}
	if runs := fx.runsOf("manual", down); len(runs) != 1 || runs[0].Error != "拉取流水：网易账号不可用" || runs[0].Failed != 0 {
		t.Fatalf("拉取记录：%+v", runs)
	}

	// 都可用：没有这一项。
	delete(fx.source.errs, fmt.Sprintf("%d/pe/2", down))
	if sum, err := fx.syncer.SyncNow(ctx, Filter{}, "2026-12-01", "2026-12-07", nil); err != nil || sum.Unavailable != nil {
		t.Fatalf("%+v, %v", sum, err)
	}
}

// 定时循环在一轮进行中被取消（服务退出）：这一轮停下，循环退出，日志里没有 ERROR、WARN。
func TestLoopStopsQuietlyWhenCancelled(t *testing.T) {
	fx := newFixture(t)
	logs := fx.captureLogs()
	acct := fx.account("账号 1", "ok")
	fx.listing(acct, "pe", "1")
	g := fx.gated()
	key := fmt.Sprintf("%d/pe/1", acct)
	g.hold[key] = make(chan struct{}) // 第一轮拉流水时卡在网易那边
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		fx.syncer.Loop(ctx, time.Hour)
	}()
	waitEntered(t, g, key)
	cancel()
	waitDone(t, done, "被取消的定时循环")
	if runs := fx.runsOf("schedule", acct); len(runs) != 1 || runs[0].FinishedAt == 0 || runs[0].Error != "已中止" {
		t.Fatalf("这一轮的拉取记录：%+v", runs)
	}
	if out := logs.String(); strings.Contains(out, "level=ERROR") || strings.Contains(out, "level=WARN") {
		t.Fatalf("取消不是出错：%s", out)
	}
}
