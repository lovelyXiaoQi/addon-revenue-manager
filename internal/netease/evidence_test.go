package netease

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"

	"arris/internal/bjtime"
)

// 网易回复的证据自相矛盾或越界时不当成完整、正确的结果。

// 作品列表：同一件重复出现凑总数、后面的页没给总数、总数比作品少、作品 ID 不是能拉订单的写法（真假值、字母）：都不完整。
// （修之前这四种都算完整。）
func TestListEvidenceContradictions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		data    []string
		items   int
		problem string
	}{
		{"重复的行凑数", []string{`{"count":2,"item":[{"item_id":"1"},{"item_id":"1"}]}`}, 1, "网易说有 2 件，只拿到 1 件"},
		{"后面的页没给总数", []string{`{"count":2,"item":[{"item_id":"1"}]}`, `{"item":[{"item_id":"2"}]}`}, 2, "有的页网易没有给作品总数"},
		{"总数比作品少", []string{`{"count":0,"item":[{"item_id":"1"}]}`}, 1, "网易说有 0 件，拿到了 1 件"},
		{"真假值当作品 ID", []string{`{"count":2,"item":[{"item_id":"1"},{"item_id":true}]}`}, 1, "有 1 行没有能用的作品 ID"},
		{"字母当作品 ID", []string{`{"count":2,"item":[{"item_id":"1"},{"item_id":"abc"}]}`}, 1, "有 1 行没有能用的作品 ID"},
	} {
		f, c, _ := newFakeNetEase(t)
		var replies []answer
		for _, d := range tc.data {
			replies = append(replies, reply(`{"status":"ok","data":`+d+"}"))
		}
		f.on("/items/categories/pe/", replies...)
		l, err := c.ListItems(context.Background(), loggedIn(t), PlatformPE)
		if err != nil || l.Complete || len(l.Items) != tc.items || l.Problem != tc.problem {
			t.Errorf("%s：%+v %v", tc.name, l, err)
		}
	}
}

// 订单号（app_orderid，字符串或数字）照原文取出来；没有时为空串。
func TestOrderIDIsParsed(t *testing.T) {
	o, err := decodeOrders(json.RawMessage(`{"count":3,"orders":[
		{"app_orderid":"a-1","point":1,"point_type":"付费钻石","refund_status":null},
		{"app_orderid":4668510487232153601,"point":1,"point_type":"付费钻石","refund_status":null},
		{"point":1,"point_type":"付费钻石","refund_status":null}]}`))
	if err != nil || o.Orders[0].OrderID != "a-1" || o.Orders[1].OrderID != "4668510487232153601" || o.Orders[2].OrderID != "" {
		t.Fatalf("%+v %v", o, err)
	}
}

// 按天汇总：钻石数是负数、超过上限，或合计越界，报错不给结果。（修之前三笔 MaxInt64、MaxInt64、3 回绕成正数 1。）
func TestAggregateDailyCheckedRefusesBadValues(t *testing.T) {
	at := bjtime.MustParse("2026-11-01").Start().Add(time.Hour)
	paid := func(points ...int64) []Order {
		var out []Order
		for _, p := range points {
			out = append(out, Order{PointType: PointTypePaid, ShipTime: at, ShipTimeOK: true, Point: p})
		}
		return out
	}
	for _, orders := range [][]Order{paid(math.MaxInt64, math.MaxInt64, 3), paid(-1), paid(MaxOrderPoint + 1)} {
		if _, _, err := AggregateDailyChecked(orders); err == nil {
			t.Errorf("%+v 应报错", orders)
		}
	}
	many := make([]Order, 0, 10)
	for range 10 {
		many = append(many, paid(MaxOrderPoint)...)
	}
	byDay, _, err := AggregateDailyChecked(many)
	if err != nil || byDay["2026-11-01"].NetDiamonds != 10*MaxOrderPoint || byDay["2026-11-01"].OrderCount != 10 {
		t.Fatalf("%v %v", byDay, err)
	}
}

// users/me 的 user_id 取出来（字符串或数字原文）；没给时为空串。
func TestUserInfoCarriesUserID(t *testing.T) {
	for body, want := range map[string]string{
		`{"status":"ok","data":{"user_id":"12345","nickname":"甲"}}`: "12345",
		`{"status":"ok","data":{"user_id":12345,"nickname":"甲"}}`:   "12345",
		`{"status":"ok","data":{"nickname":"甲"}}`:                   "",
	} {
		f, c, _ := newFakeNetEase(t)
		f.on("/users/me", reply(body))
		info, err := c.UserInfo(context.Background(), loggedIn(t))
		if err != nil || info.UserID != want || info.Nickname != "甲" {
			t.Errorf("%s：%+v %v", body, info, err)
		}
	}
}
