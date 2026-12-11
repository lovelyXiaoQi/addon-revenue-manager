package netease

import (
	"testing"
	"time"

	"arris/internal/bjtime"
)

func TestParseShipTime(t *testing.T) {
	utc := func(y int, mo time.Month, d, h, mi, s, ns int) time.Time {
		return time.Date(y, mo, d, h, mi, s, ns, time.UTC)
	}
	good := map[string]time.Time{
		"2026-11-04T00:01:39+08:00":        utc(2026, 11, 3, 16, 1, 39, 0),
		"2026-11-03T16:30:00+00:00":        utc(2026, 11, 3, 16, 30, 0, 0),
		"2026-11-03T16:30:00Z":             utc(2026, 11, 3, 16, 30, 0, 0),
		"2026-11-04 00:01:39":              utc(2026, 11, 3, 16, 1, 39, 0), // 不带时区按北京时间
		"2026-11-04T00:01:39":              utc(2026, 11, 3, 16, 1, 39, 0),
		"2026-11-04T00:01:39.123456":       utc(2026, 11, 3, 16, 1, 39, 123456000),
		"2026-11-04 00:01:39.5+0800":       utc(2026, 11, 3, 16, 1, 39, 500000000),
		"2026-11-04T00:01:39.123-01:00":    utc(2026, 11, 4, 1, 1, 39, 123000000),
		"2026-11-04T00:01+08":              utc(2026, 11, 3, 16, 1, 0, 0),
		"2026-11-04T00:01":                 utc(2026, 11, 3, 16, 1, 0, 0),
		"2026-11-04":                       utc(2026, 11, 3, 16, 0, 0, 0),
		"  2026-11-04T00:01:39Z  ":         utc(2026, 11, 4, 0, 1, 39, 0),
		"2026-11-04T00:01:39.999999999+08": utc(2026, 11, 3, 16, 1, 39, 999999999),
	}
	for in, want := range good {
		got, ok := parseShipTime(in)
		if !ok || !got.Equal(want) {
			t.Errorf("%q: got %v %v, want %v", in, got, ok, want)
		}
	}
	for _, in := range []string{
		"", "not a time", "2026-13-01", "2026-11-31", "2026-11-04T25:00:00", "1700000000", "2026/11/04",
		"2026-11-04T00:01:39+08:00 extra", "26-11-04", "2026-11-04T", "2026-11-04X00:01:39",
	} {
		if _, ok := parseShipTime(in); ok {
			t.Errorf("%q 不该能解析", in)
		}
	}
}

func TestAggregateDaily(t *testing.T) {
	orders, err := decodeOrders([]byte(`{"count":8,"orders":[
		{"point":100,"point_type":"付费钻石","refund_status":"","ship_time":"2026-11-03T15:59:59.999Z"},
		{"point":200,"point_type":"付费钻石","refund_status":"","ship_time":"2026-11-03T16:00:00Z"},
		{"point":50,"point_type":"付费钻石","refund_status":"已退款","ship_time":"2026-11-04 12:00:00"},
		{"point":30,"point_type":"付费钻石","refund_status":"退款中","ship_time":"2026-11-04T23:59:59+08:00"},
		{"point":999,"point_type":"绿宝石","refund_status":"","ship_time":"2026-11-04 10:00:00"},
		{"point":70,"point_type":"付费钻石","refund_status":null,"ship_time":"garbage"},
		{"point":10,"point_type":"付费钻石","refund_status":"已退款"},
		{"point":5,"point_type":"付费钻石","refund_status":"退款失败","ship_time":"2026-11-05T00:00:00+08:00"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	byDay, undated := AggregateDaily(orders.Orders)
	want := map[bjtime.Day]DayTotals{
		// 23:59:59.999 北京时间还算前一天
		"2026-11-03": {OrderCount: 1, RefundCount: 0, GrossDiamonds: 100, RefundDiamonds: 0, NetDiamonds: 100},
		// 00:00 北京时间是新的一天；退款中和已退款都算退款；不是付费钻石的不算
		"2026-11-04": {OrderCount: 3, RefundCount: 2, GrossDiamonds: 280, RefundDiamonds: 80, NetDiamonds: 200},
		// 其他退款状态不算退款
		"2026-11-05": {OrderCount: 1, RefundCount: 0, GrossDiamonds: 5, RefundDiamonds: 0, NetDiamonds: 5},
	}
	if len(byDay) != len(want) {
		t.Fatalf("got %v", byDay)
	}
	for day, w := range want {
		if byDay[day] != w {
			t.Errorf("%s: got %+v, want %+v", day, byDay[day], w)
		}
	}
	// 时间解析不了（或没有）的计入总数，不进日表
	if undated != (DayTotals{OrderCount: 2, RefundCount: 1, GrossDiamonds: 80, RefundDiamonds: 10, NetDiamonds: 70}) {
		t.Fatalf("undated: %+v", undated)
	}

	byDay, undated = AggregateDaily(nil)
	if byDay == nil || len(byDay) != 0 || undated != (DayTotals{}) {
		t.Fatal("空输入")
	}
}
