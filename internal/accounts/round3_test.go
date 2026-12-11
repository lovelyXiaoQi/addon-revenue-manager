package accounts

import (
	"fmt"
	"strings"
	"testing"
)

// 订单数的证据对不上时整次失败，不把"不知道"存成"没有订单"。

// 整段说有 2 单（只给了一条 90 钻），拆开的两段都说 0 单：对不上，失败。（修之前返回空结果、没有错误。）
func TestSplitMustAccountForParentCount(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	mk := func(n int, orders string) apiReply {
		return apiReply{body: fmt.Sprintf(`{"status":"ok","data":{"count":%d,"orders":[%s]}}`, n, orders)}
	}
	order := `{"app_orderid":"o1","point_type":"付费钻石","refund_status":null,"point":90,"ship_time":"2026-11-03 14:00:00"}`
	h.f.scriptAPI(path, mk(2, order), mk(0, ""), mk(0, ""))
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-03", "2026-11-04")
	if codeOf(t, err) != "netease_orders_incomplete" || got != nil ||
		!strings.Contains(err.Error(), "有 2 条订单，拆开以后一共只给了 0 条") {
		t.Fatalf("%v %v", got, err)
	}
	// 拆开以后比整段多：那一段整个在过去（时钟在 11-20）的不行——过去的订单不会变多。
	two := `{"app_orderid":"o2","point_type":"付费钻石","refund_status":null,"point":10,"ship_time":"2026-11-04 09:00:00"}`
	three := `{"app_orderid":"o3","point_type":"付费钻石","refund_status":null,"point":10,"ship_time":"2026-11-04 10:00:00"}`
	h.f.scriptAPI(path, mk(2, order), mk(1, order), mk(2, two+","+three))
	if got, err = h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-03", "2026-11-04"); codeOf(t, err) != "netease_orders_incomplete" ||
		!strings.Contains(err.Error(), "有 2 条订单，拆开以后一共给了 3 条") {
		t.Fatalf("过去的一段：%v %v", got, err)
	}
	// 含当前时刻的那一段可以（两次请求之间又有了新订单）。
	early := `{"app_orderid":"o1","point_type":"付费钻石","refund_status":null,"point":90,"ship_time":"2026-11-19 14:00:00"}`
	late1 := `{"app_orderid":"o2","point_type":"付费钻石","refund_status":null,"point":10,"ship_time":"2026-11-20 09:00:00"}`
	late2 := `{"app_orderid":"o3","point_type":"付费钻石","refund_status":null,"point":10,"ship_time":"2026-11-20 10:00:00"}`
	h.f.scriptAPI(path, mk(2, early), mk(1, early), mk(2, late1+","+late2))
	got, err = h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-19", "2026-11-20")
	if err != nil || got["2026-11-19"].NetDiamonds != 90 || got["2026-11-20"].OrderCount != 2 {
		t.Fatalf("%v %v", got, err)
	}
}

// 回复里没有总数、总数不是整数、是负数：分不清有没有订单，失败。（修之前当成 0 条、成功。）
func TestUnknownOrderCountFails(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	for _, data := range []string{`{"orders":[]}`, `{"count":"bad","orders":[]}`, `{"count":-1,"orders":[]}`} {
		h.f.scriptAPI(path, apiReply{body: `{"status":"ok","data":` + data + `}`})
		got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-03", "2026-11-03")
		if codeOf(t, err) != "netease_orders_incomplete" || got != nil || !strings.Contains(err.Error(), "网易未给出") {
			t.Errorf("%s：%v %v", data, got, err)
		}
	}
	h.f.scriptAPI(path, apiReply{body: `{"status":"ok","data":{"count":0,"orders":[]}}`})
	if got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-03", "2026-11-03"); err != nil || len(got) != 0 {
		t.Fatalf("明确为零：%v %v", got, err)
	}
}
