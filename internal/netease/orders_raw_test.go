package netease

import (
	"encoding/json"
	"testing"
)

// decodeRawOrders：每一条原样留着（本包没解析的键也在），总数的规矩同 decodeOrders；不是订单列表的样子报格式错误。
func TestDecodeRawOrders(t *testing.T) {
	got, err := decodeRawOrders(json.RawMessage(`{"count":"2","total_diamonds":160,"total_points":"x","orders":[
		{"app_orderid":"A1","point":60,"point_type":"付费钻石","pay_channel":1,"extra":{"k":"v"}},
		{"app_orderid":12345,"point_type":"绿宝石"}
	]}`))
	if err != nil || !got.CountKnown || got.Count != 2 || len(got.Rows) != 2 || string(got.Rows[0]["pay_channel"]) != "1" ||
		string(got.Rows[0]["extra"]) != `{"k":"v"}` || string(got.Rows[1]["app_orderid"]) != "12345" ||
		string(got.TotalDiamonds) != "160" || string(got.TotalPoints) != `"x"` {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := decodeRawOrders(json.RawMessage(`{"count":0,"orders":null}`)); err != nil || !got.CountKnown || len(got.Rows) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := decodeRawOrders(json.RawMessage(`{"orders":[]}`)); err != nil || got.CountKnown || got.TotalDiamonds != nil || got.TotalPoints != nil {
		t.Fatalf("没给总数：%+v %v", got, err)
	}
	for _, bad := range []string{`[]`, `{"count":1,"orders":null}`, `{"count":1,"orders":[1]}`, `{"count":1,"orders":{}}`} {
		if _, err := decodeRawOrders(json.RawMessage(bad)); err == nil {
			t.Errorf("%s 应该报格式错误", bad)
		}
	}
}
