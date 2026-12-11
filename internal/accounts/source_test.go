package accounts

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/flow"
	"arris/internal/netease"
)

func TestListItems(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	h.f.set(func(f *fakeNetEase) {
		f.items["pe"] = []fakeItem{{ItemID: testItemID, Name: "甲", Status: "online"}, {ItemID: "4668510487232153602", Name: "乙", Status: "reviewing"}}
		f.items["comp"] = []fakeItem{{ItemID: testItemID, Name: "甲", Status: "online"}}
	})
	peList, err := h.m.ListItems(h.ctx, id, "pe")
	pe := peList.Items
	if err != nil {
		t.Fatal(err)
	}
	want := []catalog.RemoteItem{{ItemID: testItemID, Name: "甲", Status: "online"}, {ItemID: "4668510487232153602", Name: "乙", Status: "reviewing"}}
	if !reflect.DeepEqual(pe, want) {
		t.Fatalf("%+v", pe)
	}
	pc, err := h.m.ListItems(h.ctx, id, "pc")
	if err != nil || len(pc.Items) != 1 || !pc.Complete || !peList.Complete || h.f.count("/items/categories/comp/") != 1 {
		t.Fatalf("电脑版走 comp：%+v %v %v", pc, err, h.f.names())
	}
	h.f.reset()
	if _, err := h.m.ListItems(h.ctx, id, "java"); codeOf(t, err) != "bad_platform" || len(h.f.allCalls()) != 0 {
		t.Fatalf("%v", err)
	}
}

// expectTotals 比较 DailyTotals 的结果。
func expectTotals(t *testing.T, got map[bjtime.Day]flow.Totals, want map[bjtime.Day]flow.Totals) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("按天汇总：\n得到 %+v\n应为 %+v", got, want)
	}
}

func TestDailyTotalsGroupsByBeijingDay(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	h.f.set(func(f *fakeNetEase) {
		f.orders = []fakeOrder{
			{at: bj("2026-11-03", 23, 59, 59), point: 100},                           // 北京时间 23:59:59 还算 11-03
			{at: bj("2026-11-04", 0, 0, 0), point: 200},                              // 00:00 是新的一天
			{at: bj("2026-11-04", 12, 0, 0), point: 50, refund: "已退款"},               // 退款
			{at: bj("2026-11-04", 13, 0, 0), point: 30, refund: "退款中"},               // 退款中也算退款
			{at: bj("2026-11-04", 14, 0, 0), point: 999, pointType: "绿宝石"},           // 不是付费钻石，不算
			{at: bj("2026-11-05", 9, 0, 0), point: 5, refund: "退款失败"},                // 别的退款状态不算退款
			{at: bj("2026-11-05", 10, 0, 0), ship: "2026-11-05T02:00:00Z", point: 7}, // UTC 写法，北京时间 10:00
		}
	})
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-03", "2026-11-05")
	if err != nil {
		t.Fatal(err)
	}
	expectTotals(t, got, map[bjtime.Day]flow.Totals{
		"2026-11-03": {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100},
		"2026-11-04": {OrderCount: 3, RefundCount: 2, GrossDiamonds: 280, RefundDiamonds: 80, NetDiamonds: 200},
		"2026-11-05": {OrderCount: 2, GrossDiamonds: 12, NetDiamonds: 12},
	})
	calls := h.f.find("/items/categories/pe/" + testItemID + "/incomes/")
	if len(calls) != 1 || calls[0].query != "begin_time=2026-11-02T16:00:00.000Z&end_time=2026-11-05T15:59:59.999Z" {
		t.Fatalf("一次请求整个北京日期区间：%+v", calls)
	}

	// 没有订单的日子不在结果里；电脑版走 comp
	got, err = h.m.DailyTotals(h.ctx, id, "pc", testItemID, "2026-11-10", "2026-11-11")
	if err != nil || len(got) != 0 || h.f.count("/items/categories/comp/"+testItemID+"/incomes/") != 1 {
		t.Fatalf("%v %v", got, err)
	}
}

func TestDailyTotalsSplitsTruncatedLists(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	var orders []fakeOrder
	want := map[bjtime.Day]flow.Totals{}
	add := func(at time.Time, point int64) {
		orders = append(orders, fakeOrder{at: at, point: point})
		day := bjtime.Of(at)
		w := want[day]
		w.OrderCount++
		w.GrossDiamonds += point
		w.NetDiamonds += point
		want[day] = w
	}
	// 一整天在 11:59:59 处切开：前一段到 11:59:58.999，后一段从 11:59:59.000 开始。
	add(bj("2026-11-03", 0, 0, 0), 1) // 区间的第一秒
	add(bj("2026-11-03", 8, 0, 0), 2)
	add(bj("2026-11-03", 23, 59, 59), 4)  // 日界前的最后一秒
	add(bj("2026-11-04", 0, 0, 0), 8)     // 日界后的第一秒
	add(bj("2026-11-04", 11, 59, 58), 16) // 切分点前一秒
	add(bj("2026-11-04", 11, 59, 59), 32) // 正好在切分点上
	add(bj("2026-11-04", 20, 0, 0), 64)
	add(bj("2026-11-05", 23, 59, 59), 128) // 区间的最后一秒
	h.f.set(func(f *fakeNetEase) {
		f.orders = orders
		f.orderCap = 2 // 网易一次最多给 2 条
	})

	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-03", "2026-11-05")
	if err != nil {
		t.Fatal(err)
	}
	expectTotals(t, got, want)

	// 没被截断的那些时段首尾相接，正好铺满整个区间：不重叠、不遗漏（两端都含，精确到毫秒）。
	var leaves []orderWindow
	for _, w := range h.f.orderWindows() {
		if !w.truncated {
			leaves = append(leaves, w)
		}
	}
	sort.Slice(leaves, func(i, j int) bool { return leaves[i].begin.Before(leaves[j].begin) })
	if !leaves[0].begin.Equal(bjtime.Day("2026-11-03").Start()) || !leaves[len(leaves)-1].end.Equal(bjtime.Day("2026-11-05").End()) {
		t.Fatalf("应覆盖整个区间：%v ~ %v", leaves[0].begin, leaves[len(leaves)-1].end)
	}
	for i := 1; i < len(leaves); i++ {
		if !leaves[i].begin.Equal(leaves[i-1].end.Add(time.Millisecond)) {
			t.Fatalf("第 %d 段和前一段没接上：%v → %v", i, leaves[i-1].end, leaves[i].begin)
		}
	}
	if len(h.f.orderWindows()) < 5 {
		t.Fatalf("应拆开重拉：%d 次", len(h.f.orderWindows()))
	}
}

func TestDailyTotalsGivesUpWhenAlwaysTruncated(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	at := bj("2026-11-04", 12, 0, 0)
	h.f.set(func(f *fakeNetEase) {
		f.orders = []fakeOrder{{at: at, point: 1}, {at: at, point: 2}, {at: at, point: 3}}
		f.orderCap = 2
	})
	_, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-04", "2026-11-04")
	if codeOf(t, err) != "netease_orders_incomplete" || statusOf(t, err) != http.StatusBadGateway || !strings.Contains(err.Error(), "不足一分钟") {
		t.Fatalf("%v", err)
	}
	if n := len(h.f.orderWindows()); n > 40 {
		t.Fatalf("拆分应很快停下：%d 次请求", n)
	}
	for _, w := range h.f.orderWindows() {
		if w.end.Sub(w.begin) < 20*time.Second {
			t.Fatalf("拆得太细：%v", w.end.Sub(w.begin))
		}
	}

	// 请求次数也有上限
	h.f.reset()
	h.m.MaxOrderRequests = 3
	h.f.set(func(f *fakeNetEase) {
		f.orders = nil
		for i := range 10 {
			f.orders = append(f.orders, fakeOrder{at: bj("2026-11-04", i, 0, 0), point: 1})
		}
		f.orderCap = 1
	})
	_, err = h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-04", "2026-11-04")
	if codeOf(t, err) != "netease_orders_incomplete" || !strings.Contains(err.Error(), "3 次请求") || len(h.f.orderWindows()) != 3 {
		t.Fatalf("%v（%d 次请求）", err, len(h.f.orderWindows()))
	}
}

func TestDailyTotalsRejectsUndatedOrders(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	h.f.set(func(f *fakeNetEase) {
		f.orders = []fakeOrder{
			{at: bj("2026-11-04", 10, 0, 0), point: 100},
			{at: bj("2026-11-04", 11, 0, 0), ship: "garbage", point: 70},
			{at: bj("2026-11-04", 12, 0, 0), ship: "garbage", point: 999, pointType: "绿宝石"}, // 不算流水的不管
		}
	})
	_, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-04", "2026-11-04")
	if codeOf(t, err) != "netease_orders_incomplete" || err.Error() != "1 条付费订单的发货时间无法解析" {
		t.Fatalf("发货时间解析不了的订单不能悄悄丢掉：%v", err)
	}
	if errors.Is(err, flow.ErrAccountUnavailable) {
		t.Fatal("这不是账号的问题")
	}
	if s := h.stored(id); s.state != StateOK || s.lastError != "" {
		t.Fatalf("一件作品的数据问题不记到账号上：%+v", s)
	}
}

func TestDailyTotalsDropsDaysOutsideTheRange(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	h.f.set(func(f *fakeNetEase) {
		f.orders = []fakeOrder{
			{at: bj("2026-11-04", 10, 0, 0), point: 100},
			// 网易按时段筛出了它，发货时间却在区间外
			{at: bj("2026-11-04", 11, 0, 0), ship: "2026-11-10T10:00:00+08:00", point: 5},
			{at: bj("2026-11-04", 12, 0, 0), ship: "2026-11-03T23:59:59+08:00", point: 6},
		}
	})
	// 发货时间不在所查的那一段里：网易按什么筛的和发货时间对不上，这次的结果不能用（第四轮起；以前悄悄丢掉这几笔）。
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-04", "2026-11-04")
	if codeOf(t, err) != "netease_orders_incomplete" || got != nil || !strings.Contains(err.Error(), "发货时间是 2026-11-10 10:00:00") {
		t.Fatalf("%v %v", got, err)
	}
}

func TestDailyTotalsSplitsHugeReplies(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	h.f.set(func(f *fakeNetEase) {
		f.orders = []fakeOrder{
			{at: bj("2026-11-03", 10, 0, 0), point: 1},
			{at: bj("2026-11-04", 10, 0, 0), point: 2},
			{at: bj("2026-11-05", 10, 0, 0), point: 4},
		}
		f.hugeOver = 36 * time.Hour // 超过一天半的时段，回复就超过 32 MiB
	})
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-03", "2026-11-05")
	if err != nil {
		t.Fatal(err)
	}
	expectTotals(t, got, map[bjtime.Day]flow.Totals{
		"2026-11-03": {OrderCount: 1, GrossDiamonds: 1, NetDiamonds: 1},
		"2026-11-04": {OrderCount: 1, GrossDiamonds: 2, NetDiamonds: 2},
		"2026-11-05": {OrderCount: 1, GrossDiamonds: 4, NetDiamonds: 4},
	})
	huge := 0
	for _, w := range h.f.orderWindows() {
		if w.huge {
			huge++
		}
	}
	if huge != 2 || len(h.f.orderWindows()) != 5 {
		t.Fatalf("回复太大时按日界拆开：%+v", h.f.orderWindows())
	}
	if s := h.stored(id); s.state != StateOK || s.lastError != "" || s.lastErrorAt.Valid {
		t.Fatalf("回复太大是这次拉取自己的事，从头到尾不记到账号上：%+v", s)
	}
}

// isTooLarge 认的是 netease 的哨兵错误，不管它被包了几层；只是文字相同的别的错误不算。
func TestIsTooLargeUsesTheSentinel(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"call 包好的结果", errNetease(fmt.Errorf("连接网易开发者平台失败：%w", netease.ErrResponseTooLarge)), true},
		{"多包一层", fmt.Errorf("拉取流水：%w", errNeteasePrefixed("前缀：", netease.ErrResponseTooLarge)), true},
		{"哨兵本身", netease.ErrResponseTooLarge, true},
		{"只是文字相同", errNetease(errors.New("回复太大")), false},
		{"别的网易错误", errNetease(errors.New("网易开发者平台请求失败（HTTP 502）")), false},
		{"账号不可用", errUnavailable("网易账号已停用"), false},
		{"没有错误", nil, false},
	} {
		if got := isTooLarge(tc.err); got != tc.want {
			t.Errorf("%s：%v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDailyTotalsRejectsBadInput(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	cases := []struct {
		platform, item string
		from, to       bjtime.Day
		code           string
	}{
		{"java", testItemID, "2026-11-04", "2026-11-04", "bad_platform"},
		{"pe", "12a", "2026-11-04", "2026-11-04", "bad_item_id"},
		{"pe", "", "2026-11-04", "2026-11-04", "bad_item_id"},
		{"pe", "../1", "2026-11-04", "2026-11-04", "bad_item_id"},
		{"pe", testItemID, "2026-13-01", "2026-11-04", "bad_date"},
		{"pe", testItemID, "2026-11-04", "", "bad_date"},
		{"pe", testItemID, "2026-11-05", "2026-11-04", "bad_date"},
	}
	for _, c := range cases {
		if _, err := h.m.DailyTotals(h.ctx, id, c.platform, c.item, c.from, c.to); codeOf(t, err) != c.code {
			t.Errorf("%+v：%v", c, err)
		}
	}
	if len(h.f.allCalls()) != 0 {
		t.Fatalf("参数不对时不调网易：%v", h.f.names())
	}
	if s := h.stored(id); s.state != StateOK || s.lastError != "" {
		t.Fatalf("%+v", s)
	}
}

func TestSplitWindow(t *testing.T) {
	// 跨日：在中间那个日界分
	start, end := bjtime.Day("2026-11-01").Start(), bjtime.Day("2026-11-04").End()
	leftEnd, rightStart, ok := splitWindow(start, end)
	if !ok || !rightStart.Equal(bjtime.Day("2026-11-03").Start()) || !leftEnd.Equal(bjtime.Day("2026-11-02").End()) {
		t.Fatalf("%v %v %v", leftEnd, rightStart, ok)
	}
	// 一天之内：在整秒处分，前一段到 .999
	start, end = bjtime.Day("2026-11-01").Start(), bjtime.Day("2026-11-01").End()
	leftEnd, rightStart, ok = splitWindow(start, end)
	if !ok || !rightStart.Equal(bj("2026-11-01", 11, 59, 59)) || !leftEnd.Equal(rightStart.Add(-time.Millisecond)) {
		t.Fatalf("%v %v %v", leftEnd, rightStart, ok)
	}
	// 不足一分钟不再拆
	if _, _, ok := splitWindow(start, start.Add(59*time.Second+999*time.Millisecond)); ok {
		t.Fatal("不足一分钟不该再拆")
	}
	if _, _, ok := splitWindow(start, start.Add(time.Minute)); !ok {
		t.Fatal("一分钟还可以拆")
	}
}
