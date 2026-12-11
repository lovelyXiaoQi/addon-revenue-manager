package accounts

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"arris/internal/bjtime"
)

// 订单的身份是订单号加付费类型：一笔订单用几种钻石付时，网易按付费类型各给一行（真机实测：运营免费钻石 500 加付费钻石
// 100；count 按行算）。同一身份内容不一致、同一订单号不同付费类型之间北京日期或退款不一致，都整次作废
// （netease_orders_incomplete），说明里写清楚差在哪——一共几个，最多举两个例子，各写出哪几项不同、各自的值；不写订单号。
// 同一身份内容相同的几行（真机实测：10-31 那天每个 2 行、只有作品名不同）算一条，网易的 count 按行算，完整不完整拿行数
// 和 count 比。

func dupRow(id, pointType string, point int, refund string, day bjtime.Day, clock string) string {
	return fmt.Sprintf(`{"app_orderid":"%s","point_type":"%s","point":%d,"refund_status":"%s","ship_time":"%s %s"}`,
		id, pointType, point, refund, day, clock)
}

const freeDiamonds = "运营免费钻石"

// 实测的形态：同一订单号两行，运营免费钻石 500 加付费钻石 100，网易说的总数等于行数。拉取成功，这一天只算付费钻石那一行：
// 订单数 1、净钻石 100；再加一单普通的付费订单。
func TestMixedPaymentOrderCountsOnce(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("A", "c1")
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	d := bjtime.Day("2026-11-05")
	h.f.scriptAPI(path, ordersReply(3,
		dupRow("ORDER-SECRET-1", freeDiamonds, 500, "", d, "10:00:00"),
		dupRow("ORDER-SECRET-1", "付费钻石", 100, "", d, "10:00:00"),
		dupRow("ORDER-SECRET-2", "付费钻石", 200, "", d, "11:00:00")))
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d)
	if err != nil || len(got) != 1 || got[d].OrderCount != 2 || got[d].GrossDiamonds != 300 || got[d].NetDiamonds != 300 ||
		got[d].RefundCount != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	// 只有混合支付那一笔：订单数 1（不是 2，也不是 0）、净钻石 100。
	h.f.scriptAPI(path, ordersReply(2,
		dupRow("ORDER-SECRET-1", "付费钻石", 100, "", d, "10:00:00"),
		dupRow("ORDER-SECRET-1", freeDiamonds, 500, "", d, "10:00:00")))
	got, err = h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d)
	if err != nil || got[d].OrderCount != 1 || got[d].NetDiamonds != 100 {
		t.Fatalf("%+v %v", got, err)
	}
	// 总数按行：说 1 条（不重复的订单号数）却给了两行、整段在过去——给的行数比总数多，照旧作废（count 不是订单号数）。
	h.f.scriptAPI(path, ordersReply(1,
		dupRow("ORDER-SECRET-1", "付费钻石", 100, "", d, "10:00:00"),
		dupRow("ORDER-SECRET-1", freeDiamonds, 500, "", d, "10:00:00")))
	if _, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d); codeOf(t, err) != "netease_orders_incomplete" ||
		!strings.Contains(err.Error(), "有 1 条订单，却给了 2 条") {
		t.Fatalf("%v", err)
	}
}

// 混合支付的一笔整笔退款：两行都是已退款。只有付费钻石那一行算：订单数 1、退款单数 1、总钻石 100、退款钻石 100、净钻石 0。
func TestRefundedMixedPaymentOrder(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("A", "c1")
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	d := bjtime.Day("2026-11-05")
	h.f.scriptAPI(path, ordersReply(2,
		dupRow("ORDER-SECRET-1", freeDiamonds, 500, "已退款", d, "10:00:00"),
		dupRow("ORDER-SECRET-1", "付费钻石", 100, "已退款", d, "10:00:00")))
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d)
	if err != nil || got[d].OrderCount != 1 || got[d].RefundCount != 1 || got[d].GrossDiamonds != 100 || got[d].RefundDiamonds != 100 ||
		got[d].NetDiamonds != 0 {
		t.Fatalf("%+v %v", got, err)
	}
}

// 同一身份（同一订单号、同一付费类型）内容不一致：退款状态、北京日期、钻石数各一个，同一身份出现三次也只算一个；说明里是
// "共 3 个"，只举前两个。同一订单号不同付费类型（运营免费钻石 60 加付费钻石 0）各是各的，不算不一致。
func TestConflictingOrdersSayWhatDiffers(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("A", "c1")
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	d := bjtime.Day("2026-11-05")
	rows := []string{
		dupRow("ORDER-SECRET-1", "付费钻石", 60, "", d, "10:00:00"),
		dupRow("ORDER-SECRET-1", freeDiamonds, 0, "", d, "10:00:00"),
		dupRow("ORDER-SECRET-2", "付费钻石", 30, "", d, "11:00:00"),
		dupRow("ORDER-SECRET-2", "付费钻石", 30, "已退款", d, "11:00:00"),
		dupRow("ORDER-SECRET-2", "付费钻石", 30, "已退款", d, "11:00:00"),
		dupRow("ORDER-SECRET-3", "付费钻石", 30, "", d, "23:59:59"),
		dupRow("ORDER-SECRET-3", "付费钻石", 30, "", d.AddDays(1), "00:00:01"),
		dupRow("ORDER-SECRET-4", "付费钻石", 10, "", d, "12:00:00"),
		dupRow("ORDER-SECRET-4", "付费钻石", 10, "", d, "12:00:00"),
		dupRow("ORDER-SECRET-5", "付费钻石", 60, "", d, "13:00:00"),
		dupRow("ORDER-SECRET-5", "付费钻石", 30, "", d, "13:00:00"),
	}
	h.f.scriptAPI(path, ordersReply(6, rows...))
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d.AddDays(1))
	want := "网易给的 2026-11-05 00:00:00 到 2026-11-06 23:59:59 的订单里有同一订单号、同一付费类型、内容不一致的（共 3 个）。" +
		"例：退款状态 （空） / 已退款；北京日期 2026-11-05 / 2026-11-06"
	if codeOf(t, err) != "netease_orders_incomplete" || got != nil || err.Error() != want {
		t.Fatalf("%v %v", got, err)
	}
	if strings.Contains(err.Error(), "ORDER-SECRET") {
		t.Fatal("说明里不能有订单号")
	}
}

// 同一订单号不同付费类型之间北京日期或退款不一致（实测没见过，防着以后的形态）：作废，说明写出是哪两种付费类型、哪一项。
// 两种都有时一起写。
func TestMixedPaymentPartsMustAgree(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("A", "c1")
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	d := bjtime.Day("2026-11-05")
	h.f.scriptAPI(path, ordersReply(4,
		dupRow("ORDER-SECRET-1", freeDiamonds, 500, "", d, "23:59:59"),
		dupRow("ORDER-SECRET-1", "付费钻石", 100, "", d.AddDays(1), "00:00:01"),
		dupRow("ORDER-SECRET-2", freeDiamonds, 100, "已退款", d, "10:00:00"),
		dupRow("ORDER-SECRET-2", "付费钻石", 200, "", d, "10:00:00")))
	_, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d.AddDays(1))
	want := "网易给的 2026-11-05 00:00:00 到 2026-11-06 23:59:59 的订单里有同一订单号的不同付费类型之间北京日期或退款不一致的" +
		"（共 2 个订单号）。例：运营免费钻石 / 付费钻石 两行，北京日期 2026-11-05 / 2026-11-06；运营免费钻石 / 付费钻石 两行，退款状态 已退款 / （空）"
	if codeOf(t, err) != "netease_orders_incomplete" || err.Error() != want {
		t.Fatalf("%v", err)
	}
	h.f.scriptAPI(path, ordersReply(3,
		dupRow("ORDER-SECRET-1", freeDiamonds, 500, "已退款", d, "10:00:00"),
		dupRow("ORDER-SECRET-1", "付费钻石", 100, "", d, "10:00:00"),
		dupRow("ORDER-SECRET-1", "付费钻石", 90, "", d, "10:00:00")))
	_, err = h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d)
	want = "网易给的 2026-11-05 00:00:00 到 2026-11-05 23:59:59 的订单里有同一订单号、同一付费类型、内容不一致的（共 1 个）。例：钻石数 100 / 90。" +
		"网易给的 2026-11-05 00:00:00 到 2026-11-05 23:59:59 的订单里有同一订单号的不同付费类型之间北京日期或退款不一致的（共 1 个订单号）。" +
		"例：运营免费钻石 / 付费钻石 两行，退款状态 已退款 / （空）"
	if codeOf(t, err) != "netease_orders_incomplete" || err.Error() != want || strings.Contains(err.Error(), "ORDER-SECRET") {
		t.Fatalf("%v", err)
	}
}

// 拆窗合并那条路：整段截断，拆成两天各自没问题，右半并进左半时同一身份归到了两个北京日期。说明里是整段的时间。
func TestConflictingOrdersAcrossSplitHalves(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("A", "c1")
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	d := bjtime.Day("2026-11-05")
	h.f.scriptAPI(path,
		ordersReply(3, dupRow("ORDER-SECRET-1", "付费钻石", 30, "", d, "23:59:59")),
		ordersReply(1, dupRow("ORDER-SECRET-1", "付费钻石", 30, "", d, "23:59:59")),
		ordersReply(2, dupRow("ORDER-SECRET-1", "付费钻石", 30, "", d.AddDays(1), "00:00:01"),
			dupRow("ORDER-SECRET-2", "付费钻石", 20, "", d.AddDays(1), "08:00:00")))
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d.AddDays(1))
	want := "网易给的 2026-11-05 00:00:00 到 2026-11-06 23:59:59 的订单里有同一订单号、同一付费类型、内容不一致的（共 1 个）。" +
		"例：北京日期 2026-11-05 / 2026-11-06"
	if codeOf(t, err) != "netease_orders_incomplete" || got != nil || err.Error() != want || strings.Contains(err.Error(), "ORDER-SECRET") {
		t.Fatalf("%v %v", got, err)
	}
}

// 拆窗：混合支付的两行落在同一半，总数按行核对——整段说 4 条、只给了 1 条，拆成两天：一天 3 行（混合支付两行加一单），
// 一天 1 行，合起来 4 行，对得上；那一天订单数 2、净钻石 300。拆开前给过的（订单号，付费类型）拆开后
// 少了（只剩同一订单号的另一种付费类型）要报错。
func TestMixedPaymentAcrossSplit(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("A", "c1")
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	d := bjtime.Day("2026-11-05")
	free := dupRow("ORDER-SECRET-1", freeDiamonds, 500, "", d, "10:00:00")
	paid := dupRow("ORDER-SECRET-1", "付费钻石", 100, "", d, "10:00:00")
	h.f.scriptAPI(path,
		ordersReply(4, free),
		ordersReply(3, free, paid, dupRow("ORDER-SECRET-2", "付费钻石", 200, "", d, "11:00:00")),
		ordersReply(1, dupRow("ORDER-SECRET-3", "付费钻石", 50, "", d.AddDays(1), "09:00:00")))
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d.AddDays(1))
	if err != nil || got[d].OrderCount != 2 || got[d].NetDiamonds != 300 || got[d.AddDays(1)].OrderCount != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	h.f.scriptAPI(path,
		ordersReply(3, free),
		ordersReply(2, paid, dupRow("ORDER-SECRET-2", "付费钻石", 200, "", d, "11:00:00")),
		ordersReply(1, dupRow("ORDER-SECRET-3", "付费钻石", 50, "", d.AddDays(1), "09:00:00")))
	if _, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d.AddDays(1)); codeOf(t, err) != "netease_orders_incomplete" ||
		!strings.Contains(err.Error(), "少了拆开之前给过的") {
		t.Fatalf("%v", err)
	}
}

// withLogs 让 Manager 的日志写进一块缓冲，返回它。
func (h *harness) withLogs() *logBuffer {
	logs := &logBuffer{}
	h.m.Log = slog.New(slog.NewTextHandler(logs, nil))
	return logs
}

// wantFoldedLog 要求日志正好一行 INFO，并掉 n 行、日期是 days，没有订单号。
func wantFoldedLog(t *testing.T, logs string, n int, days string) {
	t.Helper()
	if strings.Count(logs, "\n") != 1 || !strings.Contains(logs, "level=INFO") || !strings.Contains(logs, fmt.Sprintf("folded_rows=%d ", n)) ||
		!strings.Contains(logs, "days="+days) || !strings.Contains(logs, "item="+testItemID) || !strings.Contains(logs, "platform=pe") {
		t.Fatalf("日志应是一行 INFO，并掉 %d 行、日期 %s：\n%s", n, days, logs)
	}
	if strings.Contains(logs, "ORDER-SECRET") {
		t.Fatalf("日志里不能有订单号：\n%s", logs)
	}
}

// 真机的形态：10-31 那天同一笔订单出了两行，四项（北京日期、付费类型、钻石数、退不退款）都相同，只有作品名不同（平台不读
// 作品名）；网易的 count 是行数 5。拉取成功，那一笔只算一次：订单数 3（重复的一笔、一单普通的、一笔混合支付）、总钻石
// 350；记一行 INFO，并掉 1 行、日期 2026-10-31，不写订单号。改之前按不重复的身份（4 个）和 count 比，整次作废。
// 同一身份内容不同的照旧作废，见 TestConflictingOrdersSayWhatDiffers。
func TestRepeatedRowsCountOnce(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("A", "c1")
	logs := h.withLogs()
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	d := bjtime.Day("2026-10-31")
	h.f.scriptAPI(path, ordersReply(5,
		dupRow("ORDER-SECRET-1", "付费钻石", 100, "", d, "10:00:00"),
		`{"app_orderid":"ORDER-SECRET-1","point_type":"付费钻石","point":100,"refund_status":"","ship_time":"2026-10-31 10:00:00","product_name":"另一个名字"}`,
		dupRow("ORDER-SECRET-2", "付费钻石", 200, "", d, "11:00:00"),
		dupRow("ORDER-SECRET-3", freeDiamonds, 500, "", d, "12:00:00"),
		dupRow("ORDER-SECRET-3", "付费钻石", 50, "", d, "12:00:00")))
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d)
	if err != nil || len(got) != 1 || got[d].OrderCount != 3 || got[d].GrossDiamonds != 350 || got[d].NetDiamonds != 350 {
		t.Fatalf("%+v %v", got, err)
	}
	wantFoldedLog(t, logs.String(), 1, "2026-10-31")
}

// 同样的形态，重复的那一笔已退款：两行都是已退款，退款也只算一次（退款单数 1、退款钻石 100）。
func TestRepeatedRefundedRowsCountOnce(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("A", "c1")
	logs := h.withLogs()
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	d := bjtime.Day("2026-10-31")
	h.f.scriptAPI(path, ordersReply(5,
		dupRow("ORDER-SECRET-1", "付费钻石", 100, "已退款", d, "10:00:00"),
		dupRow("ORDER-SECRET-1", "付费钻石", 100, "已退款", d, "10:00:00"),
		dupRow("ORDER-SECRET-2", "付费钻石", 200, "", d, "11:00:00"),
		dupRow("ORDER-SECRET-3", freeDiamonds, 500, "", d, "12:00:00"),
		dupRow("ORDER-SECRET-3", "付费钻石", 50, "", d, "12:00:00")))
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d)
	if err != nil || got[d].OrderCount != 3 || got[d].RefundCount != 1 || got[d].GrossDiamonds != 350 ||
		got[d].RefundDiamonds != 100 || got[d].NetDiamonds != 250 {
		t.Fatalf("%+v %v", got, err)
	}
	wantFoldedLog(t, logs.String(), 1, "2026-10-31")
}

// 给的行数比总数多、整段在过去：作废，哪怕不重复的身份数正好等于总数（改之前按身份数比，能过）。含当前时刻的那一段可以。
func TestMoreRowsThanCountInThePast(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("A", "c1")
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	d := bjtime.Day("2026-10-31")
	h.f.scriptAPI(path, ordersReply(2,
		dupRow("ORDER-SECRET-1", "付费钻石", 100, "", d, "10:00:00"),
		dupRow("ORDER-SECRET-1", "付费钻石", 100, "", d, "10:00:00"),
		dupRow("ORDER-SECRET-2", "付费钻石", 200, "", d, "11:00:00")))
	if got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d); codeOf(t, err) != "netease_orders_incomplete" || got != nil ||
		err.Error() != "网易说 2026-10-31 00:00:00 到 2026-10-31 23:59:59 有 2 条订单，却给了 3 条" {
		t.Fatalf("%v %v", got, err)
	}
	now := bjtime.Day("2026-11-20") // 时钟在 2026-11-20
	h.f.scriptAPI(path, ordersReply(2,
		dupRow("ORDER-SECRET-1", "付费钻石", 100, "", now, "10:00:00"),
		dupRow("ORDER-SECRET-1", "付费钻石", 100, "", now, "10:00:00"),
		dupRow("ORDER-SECRET-2", "付费钻石", 200, "", now, "11:00:00")))
	if got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, now, now); err != nil || got[now].OrderCount != 2 || got[now].NetDiamonds != 300 {
		t.Fatalf("含当前时刻：%+v %v", got, err)
	}
}

// 截断了拆开重拉：整段说 6 条、只给了 4 行（其中一对重复）；前一天 3 行（一对重复加一单），后一天 3 行。两半的行数之和
// 6 等于整段的 count，成功，订单数 5；日志只数最后用上的两半里并掉的（1 行），不数截断了的整段那次。
func TestSplitComparesRowsWithParentCount(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("A", "c1")
	logs := h.withLogs()
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	d := bjtime.Day("2026-10-31")
	e := d.AddDays(1)
	dup := dupRow("ORDER-SECRET-1", "付费钻石", 100, "", d, "10:00:00")
	two := dupRow("ORDER-SECRET-2", "付费钻石", 200, "", d, "11:00:00")
	right := []string{dupRow("ORDER-SECRET-3", "付费钻石", 10, "", e, "09:00:00"), dupRow("ORDER-SECRET-4", "付费钻石", 20, "", e, "10:00:00"),
		dupRow("ORDER-SECRET-5", "付费钻石", 30, "", e, "11:00:00")}
	h.f.scriptAPI(path, ordersReply(6, dup, dup, two, right[0]), ordersReply(3, dup, dup, two), ordersReply(3, right...))
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, e)
	if err != nil || got[d].OrderCount+got[e].OrderCount != 5 || got[d].NetDiamonds != 300 || got[e].NetDiamonds != 60 {
		t.Fatalf("%+v %v", got, err)
	}
	wantFoldedLog(t, logs.String(), 1, "2026-10-31")

	// 两半的行数之和比整段的 count 少：作废（按身份数也少，照旧）。
	h.f.scriptAPI(path, ordersReply(6, dup, dup, two, right[0]), ordersReply(3, dup, dup, two), ordersReply(2, right[:2]...))
	if got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, e); codeOf(t, err) != "netease_orders_incomplete" || got != nil ||
		!strings.Contains(err.Error(), "有 6 条订单，拆开以后一共只给了 5 条") {
		t.Fatalf("少了：%v %v", got, err)
	}
	// 两半的行数之和比整段的 count 多、整段在过去：作废——不重复的身份数（5）正好等于整段的 count，改之前能过。
	h.f.scriptAPI(path, ordersReply(5, dup, dup, two, right[0]), ordersReply(3, dup, dup, two), ordersReply(3, right...))
	if got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, e); codeOf(t, err) != "netease_orders_incomplete" || got != nil ||
		!strings.Contains(err.Error(), "有 5 条订单，拆开以后一共给了 6 条") {
		t.Fatalf("多了：%v %v", got, err)
	}
	// 同样多出来，但整段含当前时刻（时钟在 2026-11-20）：算作两次请求之间有了新订单，成功。
	n, m := bjtime.Day("2026-11-19"), bjtime.Day("2026-11-20")
	nDup := dupRow("ORDER-SECRET-1", "付费钻石", 100, "", n, "10:00:00")
	h.f.scriptAPI(path, ordersReply(3, nDup, nDup), ordersReply(2, nDup, nDup),
		ordersReply(2, dupRow("ORDER-SECRET-2", "付费钻石", 200, "", m, "09:00:00"), dupRow("ORDER-SECRET-3", "付费钻石", 10, "", m, "10:00:00")))
	if got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, n, m); err != nil || got[n].OrderCount != 1 || got[m].OrderCount != 2 {
		t.Fatalf("含当前时刻：%+v %v", got, err)
	}
}

// 没有重复的行：不记日志。
func TestNoFoldedRowsNoLog(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("A", "c1")
	logs := h.withLogs()
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	d := bjtime.Day("2026-11-05")
	h.f.scriptAPI(path, ordersReply(3,
		dupRow("ORDER-SECRET-1", freeDiamonds, 500, "", d, "10:00:00"),
		dupRow("ORDER-SECRET-1", "付费钻石", 100, "", d, "10:00:00"),
		dupRow("ORDER-SECRET-2", "付费钻石", 200, "", d, "11:00:00")))
	if _, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d); err != nil {
		t.Fatal(err)
	}
	if s := logs.String(); s != "" {
		t.Fatalf("没有并掉的行，不该记日志：\n%s", s)
	}
}

// 日志里的日期：排好序，超过 5 天只写前 5 天加"等 N 天"；行数是各天之和。
func TestFoldedLogListsFirstDays(t *testing.T) {
	h := newHarness(t)
	logs := h.withLogs()
	folded := map[string]int{}
	for i := range 7 {
		folded[string(bjtime.Day("2026-10-31").AddDays(6-i))] = i + 1
	}
	h.m.logFolded(1, "pe", testItemID, "2026-10-01", "2026-11-30", folded)
	want := `days="2026-10-31、2026-11-01、2026-11-02、2026-11-03、2026-11-04 等 7 天"`
	if s := logs.String(); !strings.Contains(s, want) || !strings.Contains(s, "folded_rows=28 ") {
		t.Fatalf("%s", s)
	}
}

// 写进说明的原文：空的写"（空）"，换行换成空格，太长的截到 24 个字。
func TestRawTextForConflicts(t *testing.T) {
	for in, want := range map[string]string{
		"":                      "（空）",
		"  ":                    "（空）",
		"付费\n钻石":                "付费 钻石",
		strings.Repeat("长", 30): strings.Repeat("长", 24) + "…",
	} {
		if got := rawText(in); got != want {
			t.Errorf("%q：%q", in, got)
		}
	}
}
