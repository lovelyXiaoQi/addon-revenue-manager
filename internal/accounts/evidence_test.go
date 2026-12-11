package accounts

import (
	"fmt"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
)

// 订单和作品列表的回复自相矛盾时不当成成功。

// 订单回复的证据对不上、数值异常：整次失败，什么都不交。（修之前：总数 0 带一条明细、同一个订单号出现两次、发货时间不在
// 所查的那一天、两笔各 2^62 钻，都当成功汇总了，最后一种净额回绕成负数。）同一个订单号两次、内容也一样的，现在按真机
// 实测当成网易把一条订单连出了两行（count 按行算），算一条、成功，见 TestRepeatedRowsCountOnce；内容不一样的照旧失败。
func TestOrderEvidenceMustAddUp(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	order := func(oid, point, day string) string {
		idField := ""
		if oid != "" {
			idField = fmt.Sprintf(`"app_orderid":"%s",`, oid)
		}
		return fmt.Sprintf(`{%s"point_type":"付费钻石","refund_status":null,"point":%s,"ship_time":"%s 12:00:00"}`, idField, point, day)
	}
	d := bjtime.Day("2026-11-03")
	one := order("same", "25", string(d))
	for _, tc := range []struct {
		name, orders string
		count        int64
		code         string
	}{
		{"总数 0 却带了明细", one, 0, "netease_orders_incomplete"},
		{"同一个订单号两次、内容不一样", one + "," + order("same", "26", string(d)), 2, "netease_orders_incomplete"},
		{"发货时间在所查的那天之外", order("out", "25", "2026-11-04"), 1, "netease_orders_incomplete"},
		{"没有订单号", order("", "25", string(d)), 1, "netease_orders_incomplete"},
		{"过去的一天给的比总数多", one + "," + order("other", "25", string(d)), 1, "netease_orders_incomplete"},
		{"钻石数大得不合理", order("h1", "4611686018427387904", string(d)) + "," + order("h2", "4611686018427387904", string(d)), 2,
			"netease_orders_invalid"},
		{"钻石数是负数", order("neg", "-5", string(d)), 1, "netease_orders_invalid"},
	} {
		h.f.scriptAPI(path, apiReply{body: fmt.Sprintf(`{"status":"ok","data":{"count":%d,"orders":[%s]}}`, tc.count, tc.orders)})
		got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d)
		if codeOf(t, err) != tc.code || got != nil {
			t.Errorf("%s：%v %v", tc.name, got, err)
		}
	}
	h.f.scriptAPI(path, apiReply{body: `{"status":"ok","data":{"count":2,"orders":[` + one + "," + order("b", "75", string(d)) + `]}}`})
	if got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d); err != nil || got[d].OrderCount != 2 || got[d].NetDiamonds != 100 {
		t.Fatalf("对得上的照常：%v %v", got, err)
	}
}

// 拆开重拉时，两段各给了同一笔订单 X：失败。（修之前两段各算一笔，凑够了总数，X 被算了两次、真正缺的那笔没人发现。）
// 现在两段的行数之和和整段的 count 比，后一段给的 X 发货时间不在它所查的那一段里，先就作废了——两段不重叠，行数才能相加。
func TestSplitDuplicateCannotMaskOmission(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	x := `{"app_orderid":"X","point":10,"point_type":"付费钻石","refund_status":null,"ship_time":"2026-11-03 14:00:00"}`
	mk := func(n int, row string) apiReply {
		return apiReply{body: fmt.Sprintf(`{"status":"ok","data":{"count":%d,"orders":[%s]}}`, n, row)}
	}
	h.f.scriptAPI(path, mk(2, x), mk(1, x), mk(1, x))
	if got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-03", "2026-11-04"); codeOf(t, err) != "netease_orders_incomplete" {
		t.Fatalf("%v %v", got, err)
	}
}

// 作品列表里同一件出现两次凑够了总数：不算完整，另一件不会因此被记成消失。（修之前连续两次这样的列表就把 B 记成消失、
// 停拉。）
func TestDuplicateListRowsDoNotVanishOthers(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	cat := catalog.New(h.conn)
	ts := time.Unix(1_900_000_000, 0)
	cat.Now = func() time.Time { return ts }
	for i, d := range []string{
		`{"count":2,"item":[{"item_id":"1","status":"online"},{"item_id":"2","status":"online"}]}`,
		`{"count":2,"item":[{"item_id":"1","status":"online"},{"item_id":"1","status":"online"}]}`,
		`{"count":2,"item":[{"item_id":"1","status":"online"},{"item_id":"1","status":"online"}]}`,
	} {
		h.f.scriptAPI("/items/categories/pe/", apiReply{body: `{"status":"ok","data":` + d + "}"})
		l, err := h.m.ListItems(h.ctx, id, "pe")
		if err != nil || l.Complete != (i == 0) {
			t.Fatalf("第 %d 次：%+v %v", i, l, err)
		}
		mirror := cat.MirrorPartial
		if l.Complete {
			mirror = cat.MirrorListings
		}
		if r, err := mirror(h.ctx, id, "pe", l.Items); err != nil || r.Missing != 0 {
			t.Fatalf("第 %d 次：%+v %v", i, r, err)
		}
		ts = ts.Add(time.Hour)
	}
}
