package accounts

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/flow"
	"arris/internal/netease"
)

// 订单请求超时、而这一段比一天长时，当成"太大"拆开重拉（2026-12 真机：一件热门作品 62 天的订单网易 30 秒内给不出来，
// 35 天的可以）。一次拉取最多因超时拆 3 次；一天以内的超时、调用方取消或到期、别的网络错误都不拆。
// 这些测试走真的 http.Client 超时：客户端的超时调短，假网易把要拖的订单请求一直拖着不回复，直到客户端放弃。

// stallTimeout：测试里把网易客户端的超时调到这么短（真机是 30 秒），拖着的订单请求不用真等 30 秒。不拖的请求在本机几毫秒
// 就回来，离它很远。
const stallTimeout = 300 * time.Millisecond

const timeoutSplitMsg = "拉取流水时订单请求超时，把这一段拆开重拉"

// shortTimeout 把网易客户端的超时调成 stallTimeout（导入 Cookie 之后再调）。
func (h *harness) shortTimeout() { h.m.Client.HTTP.Timeout = stallTimeout }

// longerThan 是 fakeNetEase.stall 的一种写法：时段长于 d 的订单请求拖着不回复。
func longerThan(d time.Duration) func(begin, end time.Time) bool {
	return func(begin, end time.Time) bool { return end.Sub(begin) > d }
}

// days 是北京日期 from 到 to（含两端）的整段，写法同说明里的时段（span）。
func days(from, to string) string {
	return span(bjtime.MustParse(from).Start(), bjtime.MustParse(to).End())
}

// requestedWindows 是假网易收到的订单请求的时段，按先后；拖着没回复的后面写"（拖着）"。
func (h *harness) requestedWindows() []string {
	var out []string
	for _, w := range h.f.orderWindows() {
		s := span(w.begin, w.end)
		if w.stalled {
			s += "（拖着）"
		}
		out = append(out, s)
	}
	return out
}

func wantWindows(t *testing.T, h *harness, want ...string) {
	t.Helper()
	if got := h.requestedWindows(); !slices.Equal(got, want) {
		t.Fatalf("订单请求的时段：\n得到 %q\n应为 %q", got, want)
	}
}

// wantTimeoutSplitLog 要求日志里"超时后拆开"的 INFO 正好有这几行：依次是 windows 那几段、第 1、2…… 次；没有订单号。
func wantTimeoutSplitLog(t *testing.T, logs string, accountID int64, windows ...string) {
	t.Helper()
	var lines []string
	for line := range strings.Lines(logs) {
		if strings.Contains(line, timeoutSplitMsg) {
			lines = append(lines, line)
		}
	}
	if len(lines) != len(windows) {
		t.Fatalf("超时后拆开的日志应有 %d 行：\n%s", len(windows), logs)
	}
	for i, line := range lines {
		for _, want := range []string{"level=INFO", fmt.Sprintf("account=%d ", accountID), "platform=pe ", "item=" + testItemID + " ",
			`window="` + windows[i] + `"`, fmt.Sprintf("split=%d ", i+1), "max_splits=3"} {
			if !strings.Contains(line, want) {
				t.Fatalf("第 %d 行应有 %q：\n%s", i+1, want, line)
			}
		}
	}
	if strings.Contains(logs, "ORDER-SECRET") || strings.Contains(logs, "buyer-id") {
		t.Fatalf("日志里不能有订单号、买家：\n%s", logs)
	}
}

// wantTimeoutError：交出来的是那次超时本身——502 netease_error，说明是"请求超时"，错误链里认得出超时；不算账号不可用。
func wantTimeoutError(t *testing.T, h *harness, err error) {
	t.Helper()
	if err == nil || codeOf(t, err) != "netease_error" || statusOf(t, err) != http.StatusBadGateway || err.Error() != "连接网易开发者平台失败：请求超时" ||
		!requestTimedOut(h.ctx, err) || errors.Is(err, flow.ErrAccountUnavailable) {
		t.Fatalf("应交出超时的错误：%v", err)
	}
}

// fourDays 在 2026-11-01～11-04 每天一单（钻石数 1、2、4、8），返回应得的按天汇总。
func fourDays(h *harness) map[bjtime.Day]flow.Totals {
	want := map[bjtime.Day]flow.Totals{}
	var orders []fakeOrder
	for i := range 4 {
		day := bjtime.Day("2026-11-01").AddDays(i)
		point := int64(1) << i
		orders = append(orders, fakeOrder{at: bj(string(day), 10+i, 0, 0), point: point})
		want[day] = flow.Totals{OrderCount: 1, GrossDiamonds: point, NetDiamonds: point}
	}
	h.f.set(func(f *fakeNetEase) { f.orders = orders })
	return want
}

// 整段（4 天）超时：拆成两半各 2 天，各自成功，结果等于两半之和；日志一行 INFO（哪一段、第 1 次）；账号状态不动。
// 等回复时超时、读回复读到一半超时都一样。请求次数照旧算进 MaxOrderRequests。
func TestTimedOutWindowIsSplit(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	h.shortTimeout()
	want := fourDays(h)
	h.f.set(func(f *fakeNetEase) { f.stall = longerThan(3 * 24 * time.Hour) })
	for _, midBody := range []bool{false, true} {
		h.f.reset()
		h.f.set(func(f *fakeNetEase) { f.stallMidBody = midBody })
		logs := h.withLogs()
		got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-01", "2026-11-04")
		if err != nil {
			t.Fatalf("读到一半：%v；%v", midBody, err)
		}
		expectTotals(t, got, want)
		wantWindows(t, h, days("2026-11-01", "2026-11-04")+"（拖着）", days("2026-11-01", "2026-11-02"), days("2026-11-03", "2026-11-04"))
		wantTimeoutSplitLog(t, logs.String(), id, days("2026-11-01", "2026-11-04"))
		if s := h.stored(id); s.state != StateOK || s.lastError != "" || s.lastErrorAt.Valid {
			t.Fatalf("超时是这次拉取自己的事，不记到账号上：%+v", s)
		}
	}

	// 请求次数上限 2：整段（超时）用掉 1 次、左半 1 次，右半就超了。
	h.f.reset()
	h.f.set(func(f *fakeNetEase) { f.stallMidBody = false })
	h.m.MaxOrderRequests = 2
	if _, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-01", "2026-11-04"); codeOf(t, err) != "netease_orders_incomplete" ||
		!strings.Contains(err.Error(), "拆成 2 次请求仍未拉全") {
		t.Fatalf("%v", err)
	}
	wantWindows(t, h, days("2026-11-01", "2026-11-04")+"（拖着）", days("2026-11-01", "2026-11-02"))
}

// 整段（8 天）超时，左半（4 天，仍比一天长）再超时：再拆，成功；日志两行，第 1、2 次。
func TestTimedOutHalfIsSplitAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	logs := h.withLogs()
	h.shortTimeout()
	want := map[bjtime.Day]flow.Totals{}
	var orders []fakeOrder
	for i := range 8 {
		day := bjtime.Day("2026-11-01").AddDays(i)
		point := int64(1) << i
		orders = append(orders, fakeOrder{at: bj(string(day), 12, 0, 0), point: point})
		want[day] = flow.Totals{OrderCount: 1, GrossDiamonds: point, NetDiamonds: point}
	}
	first := bjtime.Day("2026-11-01").Start()
	h.f.set(func(f *fakeNetEase) {
		f.orders = orders
		// 从 11-01 开始、长于两天的拖着：整段和左半
		f.stall = func(begin, end time.Time) bool { return begin.Equal(first) && end.Sub(begin) > 2*24*time.Hour }
	})
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-01", "2026-11-08")
	if err != nil {
		t.Fatal(err)
	}
	expectTotals(t, got, want)
	wantWindows(t, h, days("2026-11-01", "2026-11-08")+"（拖着）", days("2026-11-01", "2026-11-04")+"（拖着）",
		days("2026-11-01", "2026-11-02"), days("2026-11-03", "2026-11-04"), days("2026-11-05", "2026-11-08"))
	wantTimeoutSplitLog(t, logs.String(), id, days("2026-11-01", "2026-11-08"), days("2026-11-01", "2026-11-04"))
}

// 超时拆满 3 次以后再超时（仍比一天长）：不再拆，交出那次超时的错误（netease_error，"请求超时"）；日志 3 行。
// 上限按一次拉取算：下一次拉取又能拆。
func TestTimeoutSplitsAreCapped(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	logs := h.withLogs()
	h.shortTimeout()
	fourDays(h)
	h.f.set(func(f *fakeNetEase) { f.stall = longerThan(24*time.Hour - time.Millisecond) }) // 比一天长的一律拖着
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-01", "2026-11-16")
	if got != nil {
		t.Fatalf("%+v", got)
	}
	wantTimeoutError(t, h, err)
	wantWindows(t, h, days("2026-11-01", "2026-11-16")+"（拖着）", days("2026-11-01", "2026-11-08")+"（拖着）",
		days("2026-11-01", "2026-11-04")+"（拖着）", days("2026-11-01", "2026-11-02")+"（拖着）")
	wantTimeoutSplitLog(t, logs.String(), id, days("2026-11-01", "2026-11-16"), days("2026-11-01", "2026-11-08"),
		days("2026-11-01", "2026-11-04"))
	if s := h.stored(id); s.state != StateOK || s.lastError != "" || s.lastErrorAt.Valid {
		t.Fatalf("不记到账号上：%+v", s)
	}

	h.f.reset()
	logs = h.withLogs()
	got, err = h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-01", "2026-11-02")
	if err != nil || got["2026-11-01"].OrderCount != 1 || got["2026-11-02"].OrderCount != 1 {
		t.Fatalf("下一次拉取重新算：%+v %v", got, err)
	}
	wantWindows(t, h, days("2026-11-01", "2026-11-02")+"（拖着）", days("2026-11-01", "2026-11-01"), days("2026-11-02", "2026-11-02"))
	wantTimeoutSplitLog(t, logs.String(), id, days("2026-11-01", "2026-11-02"))
}

// 一天以内的超时不是时段大小的问题：不拆，失败（下一轮再试）。拆开以后的一天也一样：两天的整段超时拆开，左边那一天再超时
// 就失败，右边那一天不再拉。
func TestOneDayTimeoutIsNotSplit(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	logs := h.withLogs()
	h.shortTimeout()
	fourDays(h)
	h.f.set(func(f *fakeNetEase) { f.stall = func(time.Time, time.Time) bool { return true } })
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-04", "2026-11-04")
	if got != nil {
		t.Fatalf("%+v", got)
	}
	wantTimeoutError(t, h, err)
	wantWindows(t, h, days("2026-11-04", "2026-11-04")+"（拖着）")
	wantTimeoutSplitLog(t, logs.String(), id)

	h.f.reset()
	logs = h.withLogs()
	_, err = h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-03", "2026-11-04")
	wantTimeoutError(t, h, err)
	wantWindows(t, h, days("2026-11-03", "2026-11-04")+"（拖着）", days("2026-11-03", "2026-11-03")+"（拖着）")
	wantTimeoutSplitLog(t, logs.String(), id, days("2026-11-03", "2026-11-04"))
}

// 调用方不等了（ctx 取消、到期）不是这一段太大：不拆，原样返回 ctx 的错误，不记日志、不动账号。客户端的超时保持 30 秒，
// 所以请求一定是被调用方打断的。到期的那个和客户端自己的超时一样认 context.DeadlineExceeded，靠的是先看 ctx。
func TestCallerGivingUpIsNotSplit(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	logs := h.withLogs()
	fourDays(h)
	whole := days("2026-11-01", "2026-11-04")

	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	h.f.set(func(f *fakeNetEase) {
		f.stall = func(time.Time, time.Time) bool { return true }
		f.onStall = cancel // 请求拖着的时候调用方取消
	})
	if got, err := h.m.DailyTotals(ctx, id, "pe", testItemID, "2026-11-01", "2026-11-04"); !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("取消：%+v %v", got, err)
	}
	wantWindows(t, h, whole+"（拖着）")

	h.f.reset()
	h.f.set(func(f *fakeNetEase) { f.onStall = nil })
	ctx, cancel = context.WithTimeout(h.ctx, stallTimeout)
	defer cancel()
	if got, err := h.m.DailyTotals(ctx, id, "pe", testItemID, "2026-11-01", "2026-11-04"); !errors.Is(err, context.DeadlineExceeded) || got != nil {
		t.Fatalf("到期：%+v %v", got, err)
	}
	// 机器很慢时，期限可能在请求发出去之前就到了；无论如何不能有拆开的那几段。
	if got := h.requestedWindows(); len(got) > 1 || len(got) == 1 && got[0] != whole+"（拖着）" {
		t.Fatalf("到期：不该拆开：%q", got)
	}
	if s := logs.String(); strings.Contains(s, timeoutSplitMsg) {
		t.Fatalf("不该记超时拆开：\n%s", s)
	}
	if s := h.stored(id); s.state != StateOK || s.lastError != "" {
		t.Fatalf("%+v", s)
	}
}

// 别的网络错误（连接断开、被拒之类）不是时段太大：不拆，照旧失败。
func TestOtherNetworkErrorsAreNotSplit(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	logs := h.withLogs()
	h.shortTimeout()
	fourDays(h)
	h.f.set(func(f *fakeNetEase) { f.drop = true })
	_, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-01", "2026-11-04")
	if codeOf(t, err) != "netease_error" || !strings.HasPrefix(err.Error(), "连接网易开发者平台失败：") || strings.Contains(err.Error(), "请求超时") {
		t.Fatalf("%v", err)
	}
	calls := h.f.find("/items/categories/pe/" + testItemID + "/incomes/")
	if len(calls) == 0 {
		t.Fatal("应试过")
	}
	for _, c := range calls { // 断开后客户端可能换新连接重试同一个请求，但不会拆
		if c.query != "begin_time=2026-10-31T16:00:00.000Z&end_time=2026-11-04T15:59:59.999Z" {
			t.Fatalf("不该拆开：%+v", calls)
		}
	}
	if s := logs.String(); strings.Contains(s, timeoutSplitMsg) {
		t.Fatalf("不该记超时拆开：\n%s", s)
	}
}

// 超时拆开的两半各自照旧核对：左半被截断（说 3 条、给 2 行）再拆成两天，两天的行数之和对上左半的 count；右半有一对内容
// 相同的重复行，并成一条、记进并掉的行数。整段超时不知道总数，不和谁比。左半拆开以后的行数比它的 count 少照旧作废。
func TestTimeoutSplitHalvesAreCheckedAsUsual(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	logs := h.withLogs()
	h.shortTimeout()
	h.f.set(func(f *fakeNetEase) { f.stall = longerThan(3 * 24 * time.Hour) }) // 只有整段拖着
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	d1, d2, d3, d4 := bjtime.Day("2026-11-01"), bjtime.Day("2026-11-02"), bjtime.Day("2026-11-03"), bjtime.Day("2026-11-04")
	o1 := dupRow("ORDER-SECRET-1", "付费钻石", 100, "", d1, "10:00:00")
	o2 := dupRow("ORDER-SECRET-2", "付费钻石", 200, "", d1, "11:00:00")
	o3 := dupRow("ORDER-SECRET-3", "付费钻石", 50, "", d2, "12:00:00")
	o4 := dupRow("ORDER-SECRET-4", "付费钻石", 30, "", d3, "13:00:00")
	o5 := dupRow("ORDER-SECRET-5", "付费钻石", 20, "", d4, "14:00:00")
	// 拖着的整段不用掉脚本：依次是左半、左半的前一天、后一天、右半。
	h.f.scriptAPI(path, ordersReply(3, o1, o2), ordersReply(2, o1, o2), ordersReply(1, o3), ordersReply(3, o4, o4, o5))
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d1, d4)
	if err != nil {
		t.Fatal(err)
	}
	expectTotals(t, got, map[bjtime.Day]flow.Totals{
		d1: {OrderCount: 2, GrossDiamonds: 300, NetDiamonds: 300},
		d2: {OrderCount: 1, GrossDiamonds: 50, NetDiamonds: 50},
		d3: {OrderCount: 1, GrossDiamonds: 30, NetDiamonds: 30},
		d4: {OrderCount: 1, GrossDiamonds: 20, NetDiamonds: 20},
	})
	var queries []string
	for _, c := range h.f.find(path) {
		queries = append(queries, c.query)
	}
	q := func(from, to bjtime.Day) string {
		return "begin_time=" + from.Start().UTC().Format(apiLayout) + "&end_time=" + to.End().UTC().Format(apiLayout)
	}
	if want := []string{q(d1, d4), q(d1, d2), q(d1, d1), q(d2, d2), q(d3, d4)}; !slices.Equal(queries, want) {
		t.Fatalf("请求：\n%q\n%q", queries, want)
	}
	s := logs.String()
	wantTimeoutSplitLog(t, s, id, days("2026-11-01", "2026-11-04"))
	if strings.Count(s, "\n") != 2 || !strings.Contains(s, "folded_rows=1 ") || !strings.Contains(s, "days=2026-11-03") {
		t.Fatalf("另有一行并掉的重复行（1 行，11-03）：\n%s", s)
	}

	h.f.reset()
	h.f.scriptAPI(path, ordersReply(4, o1, o2), ordersReply(2, o1, o2), ordersReply(1, o3), ordersReply(3, o4, o4, o5))
	if got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d1, d4); codeOf(t, err) != "netease_orders_incomplete" || got != nil ||
		err.Error() != "网易说 2026-11-01 00:00:00 到 2026-11-02 23:59:59 有 4 条订单，拆开以后一共只给了 3 条" {
		t.Fatalf("%v %v", got, err)
	}
}

// requestTimedOut 只认这次请求自己超时：错误链里有 Timeout() 为真的网络错误或 context.DeadlineExceeded，而调用方的 ctx
// 还在。调用方取消、到期，请求已取消，连接被拒，回复太大，只是文字相同的，都不算。
func TestRequestTimedOutNeedsTheRequestItself(t *testing.T) {
	live := context.Background()
	cancelled, cancel := context.WithCancel(live)
	cancel()
	expired, cancel2 := context.WithDeadline(live, time.Unix(0, 0))
	defer cancel2()
	ioTimeout := &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	wrap := func(cause error) error {
		return errNetease(fmt.Errorf("连接网易开发者平台失败：%w", cause))
	}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"读回复时超时", live, wrap(ioTimeout), true},
		{"请求自己的期限到了", live, wrap(context.DeadlineExceeded), true},
		{"调用方取消了", cancelled, wrap(ioTimeout), false},
		{"调用方的期限到了", expired, context.DeadlineExceeded, false},
		{"请求已取消", live, wrap(context.Canceled), false},
		{"连接被拒", live, wrap(refused), false},
		{"回复太大", live, wrap(netease.ErrResponseTooLarge), false},
		{"只是文字相同", live, errNetease(errors.New("连接网易开发者平台失败：请求超时")), false},
		{"没有错误", live, nil, false},
	} {
		if got := requestTimedOut(tc.ctx, tc.err); got != tc.want {
			t.Errorf("%s：%v，应为 %v", tc.name, got, tc.want)
		}
	}
}
