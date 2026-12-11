package netease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// realFormConfig 是照 2026-12-09 真机报告（data/neprobe-works-20261209-104915.txt 第三节）编的表单配置：channel 的六组原样
// （公开配置），另带几个别的顶层键（不解析，原文留着）。
const realFormConfig = `{"item_tag_limit":3,"price_type":[{"id":"diamond","min":10,"step":10,"title":"钻石"}],
"special_channel":{"pe":{"13":[5],"14":[5],"15":[5],"16":[5],"18":[5,7],"21":[5]}},
"channel":{
"comp":[{"height":90,"id":7,"title":"好友动态","version":1,"vip_only":false,"width":160},
 {"height":300,"id":9,"title":"首页-轮播图","version":1,"vip_only":false,"width":1082},
 {"height":54,"id":10,"title":"首页-排行榜","version":1,"vip_only":false,"width":96},
 {"height":160,"id":11,"title":"好友推荐/分类/搜索封面","version":1,"vip_only":false,"width":140},
 {"height":160,"id":12,"title":"首页-近期推荐","version":1,"vip_only":false,"width":140},
 {"height":225,"id":14,"title":"详情页-轮播图","version":1,"vip_only":false,"width":400},
 {"height":135,"id":29,"title":"咨询首页-推荐组件","version":1,"vip_only":false,"width":240},
 {"height":225,"id":1001,"title":"轮播图1","version":1,"width":400},{"height":225,"id":1002,"title":"轮播图2","version":1,"width":400},
 {"height":225,"id":1003,"title":"轮播图3","version":1,"width":400},{"height":225,"id":1004,"title":"轮播图4","version":1,"width":400},
 {"height":225,"id":1005,"title":"轮播图5","version":1,"width":400}],
"multi":[{"height":90,"id":17,"title":"好友动态","version":1,"vip_only":false,"width":160}],
"pe":[{"height":558,"id":3,"required":1,"title":"迭代ICON","version":2,"vip_only":false,"width":992},
 {"height":1000,"id":5,"required":1,"title":"组件ICON","version":3,"vip_only":false,"width":1000},
 {"height":580,"id":6,"required":1,"title":"pos机","version":1,"vip_only":false,"width":900},
 {"height":200,"id":7,"required":0,"title":"封面图","version":1,"vip_only":true,"width":200},
 {"height":558,"id":1001,"title":"轮播图1","version":1,"width":992},{"height":558,"id":1002,"title":"轮播图2","version":1,"width":992},
 {"height":558,"id":1003,"title":"轮播图3","version":1,"width":992}],
"pe_multi":[{"height":558,"id":3,"required":1,"title":"迭代ICON","version":2,"vip_only":false,"width":992}],
"resource_component":[{"height":325,"id":1,"title":"轮播图-1(封面)","version":1,"width":576}],
"single":[{"height":90,"id":17,"title":"好友动态","version":1,"vip_only":false,"width":160}]}}`

func TestParseFormConfigRealShape(t *testing.T) {
	cfg, err := ParseFormConfig(json.RawMessage(realFormConfig))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Skipped != 0 || len(cfg.Channels) != 6 || string(cfg.Raw) != realFormConfig {
		t.Fatalf("%d %d", cfg.Skipped, len(cfg.Channels))
	}
	pe := cfg.Channels["pe"]
	want := []FormSlot{
		{ID: 3, Title: "迭代ICON", Width: 992, Height: 558, Version: 2, Required: true},
		{ID: 5, Title: "组件ICON", Width: 1000, Height: 1000, Version: 3, Required: true},
		{ID: 6, Title: "pos机", Width: 900, Height: 580, Version: 1, Required: true},
		{ID: 7, Title: "封面图", Width: 200, Height: 200, Version: 1, VIPOnly: true},
		{ID: 1001, Title: "轮播图1", Width: 992, Height: 558, Version: 1},
		{ID: 1002, Title: "轮播图2", Width: 992, Height: 558, Version: 1},
		{ID: 1003, Title: "轮播图3", Width: 992, Height: 558, Version: 1},
	}
	if len(pe) != len(want) {
		t.Fatalf("%+v", pe)
	}
	for i := range want {
		if pe[i] != want[i] {
			t.Errorf("pe[%d] = %+v，want %+v", i, pe[i], want[i])
		}
	}
	comp := cfg.Channels["comp"]
	if len(comp) != 12 || comp[0] != (FormSlot{ID: 7, Title: "好友动态", Width: 160, Height: 90, Version: 1}) ||
		comp[11] != (FormSlot{ID: 1005, Title: "轮播图5", Width: 400, Height: 225, Version: 1}) {
		t.Fatalf("%+v", comp)
	}
}

// 宽容：坏的图位跳过并计数，不认识的分组照收，值不是数组的分组跳过；channel 不在、不是对象才算格式错误。
func TestParseFormConfigTolerant(t *testing.T) {
	cfg, err := ParseFormConfig(json.RawMessage(`{"channel":{
		"pe":[{"id":3,"title":"迭代ICON","width":992,"height":558},
			{"id":4,"title":"缺高","width":10},
			{"id":5,"title":"宽是零","width":0,"height":10},
			{"id":6,"title":"宽是小数","width":1.5,"height":10},
			{"id":"8","title":"编号和宽高是字符串","width":"20","height":"30","vip_only":"1"},
			{"title":"没有编号","width":10,"height":10},
			{"id":-1,"title":"编号是负数","width":10,"height":10},
			{"id":3,"title":"编号重复","width":1,"height":1},
			"不是对象",
			{"id":9,"title":{"x":1},"width":10,"height":10,"version":"v2"}],
		"new_group":[{"id":1,"title":"新的分组","width":10,"height":20,"required":true}],
		"not_array":{"id":1},
		"empty":[]}}`))
	if err != nil {
		t.Fatal(err)
	}
	pe := cfg.Channels["pe"]
	if cfg.Skipped != 7 || len(pe) != 3 || pe[0].ID != 3 || pe[1] != (FormSlot{ID: 8, Title: "编号和宽高是字符串", Width: 20, Height: 30, VIPOnly: true}) ||
		pe[2] != (FormSlot{ID: 9, Width: 10, Height: 10}) {
		t.Fatalf("%d %+v", cfg.Skipped, pe)
	}
	if g := cfg.Channels["new_group"]; len(g) != 1 || !g[0].Required {
		t.Fatalf("%+v", g)
	}
	if _, has := cfg.Channels["not_array"]; has {
		t.Fatal("值不是数组的分组跳过")
	}
	if g, has := cfg.Channels["empty"]; !has || len(g) != 0 {
		t.Fatal("空的分组照收")
	}
	for _, data := range []string{`{}`, `{"channel":null}`, `{"channel":[]}`, `{"channel":"x"}`, `[]`, `null`} {
		if _, err := ParseFormConfig(json.RawMessage(data)); err == nil {
			t.Errorf("%s 应是格式错误", data)
		}
	}
}

// 复查 N5：解析时就挡住坏数据的个数和长度——编号 0–99999、宽高 1–8192，超出的跳过并计数；一组最多 64 个（按编号留小的）；
// 名字截到 60 个字、控制字符换成空格；分组最多 32 个，pe、comp 总是先解析。
func TestParseFormConfigLimits(t *testing.T) {
	var pe []string
	for i := 0; i < 100; i++ {
		pe = append(pe, fmt.Sprintf(`{"id":%d,"title":"轮播图","width":992,"height":558}`, 2000-i)) // 倒着写：留编号小的
	}
	pe = append(pe,
		`{"id":100000,"title":"编号太大","width":10,"height":10}`,
		`{"id":99999,"title":"`+strings.Repeat("长", 70)+`","width":8192,"height":1}`,
		`{"id":7,"title":"宽太大","width":8193,"height":10}`,
		`{"id":8,"title":"换行\n和\t制表","width":10,"height":10}`)
	groups := []string{`"pe":[` + strings.Join(pe, ",") + `]`, `"comp":[{"id":1,"title":"x","width":1,"height":1}]`}
	for i := 0; i < 40; i++ {
		groups = append(groups, fmt.Sprintf(`"a%02d":[{"id":1,"title":"x","width":1,"height":1}]`, i))
	}
	cfg, err := ParseFormConfig(json.RawMessage(`{"channel":{` + strings.Join(groups, ",") + `}}`))
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.Channels["pe"]
	if len(got) != MaxFormSlotsPerGroup || got[0].ID != 8 || got[0].Title != "换行 和 制表" || got[1].ID != 1901 ||
		got[len(got)-1].ID != 1901+MaxFormSlotsPerGroup-2 {
		t.Fatalf("pe：%d 个，%+v … %+v", len(got), got[:2], got[len(got)-1])
	}
	// 跳过的：编号太大 1、宽太大 1，超过 64 个的 100 + 2 − 64 = 38（含 99999 那个）。
	if cfg.Skipped != 2+(100+2-MaxFormSlotsPerGroup) {
		t.Fatalf("跳过 %d", cfg.Skipped)
	}
	if len(cfg.Channels) != MaxFormGroups || cfg.SkippedGroups != 42-MaxFormGroups || len(cfg.Channels["comp"]) != 1 {
		t.Fatalf("分组 %d 个，跳过 %d 个", len(cfg.Channels), cfg.SkippedGroups)
	}
	if _, ok := cfg.Channels["a29"]; !ok {
		t.Fatal("pe、comp 之后按名字排：a00–a29")
	}
	if _, ok := cfg.Channels["a30"]; ok {
		t.Fatal("第 33 个分组不解析")
	}
	// 名字截到 60 个字（编号 99999、宽高 8192×1 都在范围里）。
	one, _ := ParseFormConfig(json.RawMessage(`{"channel":{"pe":[{"id":99999,"title":"` + strings.Repeat("长", 70) + `","width":8192,"height":1}]}}`))
	if sl := one.Channels["pe"]; len(sl) != 1 || sl[0].Title != strings.Repeat("长", MaxFormSlotTitle) || sl[0].Width != 8192 {
		t.Fatalf("%+v", sl)
	}
}

// 读的是带尾斜杠的 items/mc_consts/，只发 GET；回复太大报错。
func TestFormConfigRequest(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	ctx, s := context.Background(), loggedIn(t)
	f.on("/items/mc_consts/", reply(`{"status":"ok","data":`+realFormConfig+`}`))
	cfg, err := c.FormConfig(ctx, s)
	if err != nil || len(cfg.Channels["pe"]) != 7 {
		t.Fatalf("%+v %v", cfg, err)
	}
	calls := f.find("/items/mc_consts/")
	if len(calls) != 1 || calls[0].Method != http.MethodGet || calls[0].Query != "" {
		t.Fatalf("%v", f.names())
	}
	f.on("/items/mc_consts/", reply(`{"status":"ok","data":{"channel":{},"x":"`+strings.Repeat("a", 2<<20)+`"}}`))
	if _, err := c.FormConfig(ctx, s); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("回复太大：%v", err)
	}
	f.on("/items/mc_consts/", reply(`{"status":"ok","data":{"price_type":[]}}`))
	if _, err := c.FormConfig(ctx, s); err == nil {
		t.Fatal("没有 channel 应报格式错误")
	}
}
