package netease

import (
	"context"
	"encoding/json"
	"testing"
)

// 网易给的证据不够时，不当成完整的结果。

// H7：作品列表证据不足——翻页途中总数变了、没给总数、有的行没有作品 ID——一律按不完整交出（调用方只增改、不标消失）。
// （修之前这三种都是 Complete，调用方据此把别的作品标成消失、之后不再拉它们的流水。）
func TestListItemsEvidenceMustBeComplete(t *testing.T) {
	const path = "/items/categories/pe/"
	cases := []struct {
		replies []string
		items   int
		problem string
	}{
		{[]string{`{"count":3,"item":[{"item_id":"1"}]}`, `{"count":0,"item":null}`}, 1, "翻页途中网易给的作品总数变了（3 → 0）"},
		{[]string{`{"count":3,"item":[{"item_id":"1"}]}`, `{"count":2,"item":[{"item_id":"2"},{"item_id":"3"}]}`}, 3,
			"翻页途中网易给的作品总数变了（3 → 2）"},
		{[]string{`{"item":[{"item_id":"1"}]}`}, 1, "网易没有给作品总数"},
		{[]string{`{"count":-1,"item":[{"item_id":"1"}]}`}, 1, "网易没有给作品总数"},
		{[]string{`{"count":2,"item":[{"item_id":"1"},{"item_id":""}]}`}, 1, "有 1 行没有能用的作品 ID"},
	}
	for _, tc := range cases {
		f, c, _ := newFakeNetEase(t)
		var answers []answer
		for _, r := range tc.replies {
			answers = append(answers, reply(`{"status":"ok","data":`+r+`}`))
		}
		f.on(path, answers...)
		list, err := c.ListItems(context.Background(), loggedIn(t), PlatformPE)
		if err != nil || list.Complete || len(list.Items) != tc.items || list.Problem != tc.problem {
			t.Errorf("%v：%+v, %v", tc.replies, list, err)
		}
	}
	// 证据齐全的照旧是完整的：总数前后一致（字符串、数字都行）、每行都认得出、数目够。
	f, c, _ := newFakeNetEase(t)
	f.on(path, reply(`{"status":"ok","data":{"count":"2","item":[{"item_id":"1"}]}}`),
		reply(`{"status":"ok","data":{"count":2,"item":[{"item_id":"2"}]}}`))
	if list, err := c.ListItems(context.Background(), loggedIn(t), PlatformPE); err != nil || !list.Complete || list.Problem != "" {
		t.Fatalf("完整的：%+v, %v", list, err)
	}
}

// H5：订单列表的总数要分清"明确为零"和"不知道"：没给、不是整数、负数都是不知道（CountKnown 为假）。
// （修之前这三种都按 0 条、没截断处理，没有订单的日子被存成拉全了的 0。）
func TestOrderCountKnown(t *testing.T) {
	for _, body := range []string{`{"orders":[]}`, `{"count":"bad","orders":[]}`, `{"count":-1,"orders":[]}`, `{"count":null,"orders":[]}`} {
		o, err := decodeOrders(json.RawMessage(body))
		if err != nil || o.CountKnown {
			t.Errorf("%s：%+v, %v", body, o, err)
		}
	}
	for _, body := range []string{`{"count":0,"orders":[]}`, `{"count":"0","orders":null}`, `{"count":0}`} {
		o, err := decodeOrders(json.RawMessage(body))
		if err != nil || !o.CountKnown || o.Count != 0 || o.Truncated() {
			t.Errorf("%s：%+v, %v", body, o, err)
		}
	}
}
