package netease

import (
	"context"
	"net/http"
	"testing"
)

// 给探测工具用的只读函数：路径、方法、原样返回。
func TestProbeRawReads(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	ctx, s := context.Background(), loggedIn(t)
	f.on("/items/categories/comp/", reply(`{"status":"ok","data":{"count":2,"item":[{"item_id":"1","status":"reject","x":{"y":1}},{"item_id":"2"}]}}`))
	list, err := c.ItemListRaw(ctx, s, PlatformPC)
	if err != nil || !list.CountKnown || list.Count != 2 || len(list.Rows) != 2 || string(list.Rows[0]["x"]) != `{"y":1}` {
		t.Fatalf("%+v %v", list, err)
	}
	if call := f.find("/items/categories/comp/")[0]; call.Method != http.MethodGet || call.Query != "start=0&span=114514&sort=create_time&order=ASC" {
		t.Fatalf("%+v", call)
	}
	f.on("/items/categories/pe/", reply(`{"status":"ok","data":{"count":0,"item":null}}`))
	if list, err := c.ItemListRaw(ctx, s, PlatformPE); err != nil || len(list.Rows) != 0 {
		t.Fatalf("%+v %v", list, err)
	}
	f.on("/items/categories/pe/", reply(`{"status":"ok","data":{"count":1,"item":["x"]}}`))
	if _, err := c.ItemListRaw(ctx, s, PlatformPE); err == nil {
		t.Fatal("行不是对象应报格式错误")
	}

	f.on("/items/categories/pe/123", reply(`{"status":"ok","data":{"item_id":"123","res":[{"res_url":"res_url"}]}}`))
	detail, err := c.ItemDetailRaw(ctx, s, PlatformPE, "123")
	if err != nil || string(detail) != `{"item_id":"123","res":[{"res_url":"res_url"}]}` {
		t.Fatalf("%s %v", detail, err)
	}
	f.on("/items/categories/comp/123/feedback", reply(`{"status":"ok","data":[{"feedback":"","op_time":""}]}`))
	fb, err := c.ItemFeedbackRaw(ctx, s, PlatformPC, "123")
	if err != nil || string(fb) != `[{"feedback":"","op_time":""}]` {
		t.Fatalf("%s %v", fb, err)
	}
	for _, call := range f.allCalls() {
		if call.Method != http.MethodGet {
			t.Fatalf("只发 GET：%+v", call)
		}
	}
	if _, err := c.ItemDetailRaw(ctx, s, PlatformPE, "12/../x"); err == nil {
		t.Fatal("作品 ID 不是数字不发请求")
	}
	if _, err := c.ItemFeedbackRaw(ctx, s, Platform("java"), "123"); err == nil {
		t.Fatal("平台不对不发请求")
	}
}

// 表单配置、设置、账号信息、标签、上传凭证：路径和查询串，只发 GET。
func TestProbeRawConfigReads(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	ctx, s := context.Background(), loggedIn(t)
	f.on("/items/mc_consts", reply(`{"status":"ok","data":{"channel":{}}}`))
	f.on("/items/mc_consts/", reply(`{"status":"ok","data":{"channel":[]}}`))
	if d, err := c.McConstsRaw(ctx, s, false); err != nil || string(d) != `{"channel":{}}` {
		t.Fatalf("%s %v", d, err)
	}
	if d, err := c.McConstsRaw(ctx, s, true); err != nil || string(d) != `{"channel":[]}` {
		t.Fatalf("%s %v", d, err)
	}
	f.on("/setting/common/", reply(`{"status":"ok","data":{"new_price_rank_switch":1}}`))
	if d, err := c.SettingRaw(ctx, s, "item_price_setting"); err != nil || string(d) != `{"new_price_rank_switch":1}` {
		t.Fatalf("%s %v", d, err)
	}
	if call := f.find("/setting/common/")[0]; call.Query != "name=item_price_setting" {
		t.Fatalf("%+v", call)
	}
	f.on("/users/me", reply(`{"status":"ok","data":{"use_price_rank":true}}`))
	if d, err := c.UserInfoRaw(ctx, s); err != nil || string(d) != `{"use_price_rank":true}` {
		t.Fatalf("%s %v", d, err)
	}
	f.on("/item-tag/", reply(`{"status":"ok","data":{"tag_list":[]}}`))
	if d, err := c.ItemTagRaw(ctx, s); err != nil || string(d) != `{"tag_list":[]}` {
		t.Fatalf("%s %v", d, err)
	}
	f.on("/filepicker/file_token", reply(`{"status":"ok","data":{"token":"Policy x:e30="}}`))
	if d, err := c.FileTokenRaw(ctx, s, "zip_package", true); err != nil || string(d) != `{"token":"Policy x:e30="}` {
		t.Fatalf("%s %v", d, err)
	}
	if call := f.find("/filepicker/file_token")[0]; call.Query != "file_type=zip_package&secure=true" {
		t.Fatalf("%+v", call)
	}
	for _, call := range f.allCalls() {
		if call.Method != http.MethodGet {
			t.Fatalf("只发 GET：%+v", call)
		}
	}
	n := len(f.allCalls())
	if _, err := c.SettingRaw(ctx, s, "a&b=1"); err == nil {
		t.Fatal("设置名不对不发请求")
	}
	if _, err := c.FileTokenRaw(ctx, s, "image&secure=false", true); err == nil {
		t.Fatal("file_type 不对不发请求")
	}
	if len(f.allCalls()) != n {
		t.Fatal("参数不对不该发请求")
	}
}

// 收益的几个只读接口：路径、查询串，只发 GET；平台不对不发请求。
func TestProbeRawIncomeReads(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	ctx, s := context.Background(), loggedIn(t)
	f.on("/incomes", reply(`{"status":"ok","data":{"count":0,"incomes":[]}}`))
	f.on("/incomes/", reply(`{"status":"ok","data":{"count":1,"incomes":[]}}`))
	if d, err := c.IncomesRaw(ctx, s, "pc", false); err != nil || string(d) != `{"count":0,"incomes":[]}` {
		t.Fatalf("%s %v", d, err)
	}
	if d, err := c.IncomesRaw(ctx, s, "pe", true); err != nil || string(d) != `{"count":1,"incomes":[]}` {
		t.Fatalf("%s %v", d, err)
	}
	if call := f.find("/incomes")[0]; call.Query != "platform=pc&start=0&span=1000" {
		t.Fatalf("%+v", call)
	}
	f.on("/incentive_fund/detail", reply(`{"status":"ok","data":{"count":0}}`))
	if _, err := c.IncentiveFundRaw(ctx, s, "pe", false); err != nil {
		t.Fatal(err)
	}
	f.on("/goods/pe/summary", reply(`{"status":"ok","data":{"count":0}}`))
	if _, err := c.GoodsSummaryRaw(ctx, s, false); err != nil {
		t.Fatal(err)
	}
	f.on("/data_analysis/overview/", reply(`{"status":"ok","data":{}}`))
	if _, err := c.OverviewRaw(ctx, s, true); err != nil {
		t.Fatal(err)
	}
	for _, call := range f.allCalls() {
		if call.Method != http.MethodGet {
			t.Fatalf("只发 GET：%+v", call)
		}
	}
	n := len(f.allCalls())
	if _, err := c.IncomesRaw(ctx, s, "comp", false); err == nil {
		t.Fatal("结算单的平台只认 pe、pc")
	}
	if _, err := c.IncentiveFundRaw(ctx, s, "x&y", false); err == nil || len(f.allCalls()) != n {
		t.Fatal("平台不对不发请求")
	}
}
