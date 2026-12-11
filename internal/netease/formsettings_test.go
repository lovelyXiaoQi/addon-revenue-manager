package netease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// realOptionConsts 是照 2026-12-09 真机报告第三节编的 mc_consts 里资料表单要的几样（原值：公开配置）。
const realOptionConsts = `{"channel":{},
"sub_type":{"pc":{"3":[{"id":15,"need_mod_id":true,"title":"工具类"}]},
 "pe":{"1":[{"file_type":"zip","fp_type":"zip_package","id":1,"mod_version":true,"title":"闯关解密"}],
  "2":[{"file_type":"zip","fp_type":"zip_package","id":6,"mod_version":true,"title":"玩法拓展"},
   {"file_type":"zip","fp_type":"zip_package","id":7,"mod_version":true,"title":"原创道具"},
   {"file_type":"zip","fp_type":"zip_package","id":8,"mod_version":true,"title":"生物改造"},
   {"file_type":"zip","fp_type":"zip_package","id":9,"mod_version":true,"title":"其他功能"},
   {"id":19,"is_effect":true,"mod_version":true,"title":"特效粒子","vip_only":true},
   {"id":20,"mod_version":true,"title":"特色生物","vip_only":true},
   {"file_type":"zip","fp_type":"zip_package","id":22,"mod_version":true,"title":"一键生成"},
   {"file_type":"zip","fp_type":"zip_package","id":24,"mod_version":true,"title":"YSM/CSM"}],
  "5":[],"7":[]}},
"mod_second_type":{"2":[{"id":201,"title":"武器装备"},{"id":208,"title":"大型玩法"},{"id":202,"title":"物品道具"},
 {"id":203,"title":"更多生物"},{"id":205,"title":"辅助工具"},{"id":206,"title":"建筑与家具"},{"id":207,"title":"视觉美化"},
 {"id":204,"title":"方块与群系"},{"id":209,"title":"服主管理工具"}]},
"label_type":{"1":[{"id":102,"title":"解谜"},{"id":101,"title":"生存"},{"id":103,"title":"战斗"},{"id":104,"title":"射击"},
 {"id":105,"title":"拟真"},{"id":106,"title":"建造"},{"id":107,"title":"红石"},{"id":108,"title":"扮演"}],
 "2":[{"id":201,"title":"古代"},{"id":202,"title":"现代"},{"id":203,"title":"科幻"},{"id":204,"title":"奇幻"},{"id":205,"title":"仙侠"},
 {"id":206,"title":"惊悚"},{"id":207,"title":"搞怪"},{"id":208,"title":"流行"},{"id":209,"title":"原生"}]},
"item_tag_limit":3,
"mod_version":["1.7","1.8","2.7","2.10","3.9","3.10"],
"price_type":[{"id":"diamond","min":10,"step":10,"title":"钻石"},{"id":"free","max":0,"min":0,"step":10,"title":"免费"},
 {"id":"gift","max":0,"min":0,"step":10,"title":"承接礼包"}]}`

// 真机形状的资料表单选项：次类别按主类别分组、带 vip_only；二级类别、推荐标签、版本照原样的先后；定价方式三种。
func TestParseFormOptionsRealShape(t *testing.T) {
	cfg, err := ParseFormConfig(json.RawMessage(realOptionConsts))
	if err != nil {
		t.Fatal(err)
	}
	sub := cfg.SubTypes["2"]
	if len(sub) != 8 || sub[0] != (FormOption{ID: 6, Title: "玩法拓展"}) || sub[4] != (FormOption{ID: 19, Title: "特效粒子", VIPOnly: true}) ||
		!sub[5].VIPOnly || sub[7].ID != 24 {
		t.Fatalf("次类别：%+v", sub)
	}
	if len(cfg.SubTypes["1"]) != 1 || cfg.SubTypes["5"] == nil || len(cfg.SubTypes["5"]) != 0 {
		t.Fatalf("别的主类别：%+v", cfg.SubTypes)
	}
	second := cfg.ModSecondTypes["2"]
	if len(second) != 9 || second[0].ID != 201 || second[1].ID != 208 || second[8] != (FormOption{ID: 209, Title: "服主管理工具"}) {
		t.Fatalf("二级类别：%+v", second)
	}
	if len(cfg.LabelTypes["1"]) != 8 || cfg.LabelTypes["1"][0].ID != 102 || len(cfg.LabelTypes["2"]) != 9 {
		t.Fatalf("推荐标签：%+v", cfg.LabelTypes)
	}
	if cfg.ItemTagLimit != 3 || !slices.Equal(cfg.ModVersions, []string{"1.7", "1.8", "2.7", "2.10", "3.9", "3.10"}) {
		t.Fatalf("%d %v", cfg.ItemTagLimit, cfg.ModVersions)
	}
	if len(cfg.PriceTypes) != 3 || cfg.PriceTypes[0] != (FormPriceType{ID: "diamond", Title: "钻石"}) || cfg.PriceTypes[2].ID != "gift" {
		t.Fatalf("定价方式：%+v", cfg.PriceTypes)
	}
	if cfg.OptionsSkipped != 0 {
		t.Fatalf("跳过 %d", cfg.OptionsSkipped)
	}
}

// 宽容：选项的键不在、类型不对时是空的（不算格式错误）；坏的项跳过并计数；一组最多 64 项，版本不能有空白。
func TestParseFormOptionsTolerant(t *testing.T) {
	cfg, err := ParseFormConfig(json.RawMessage(`{"channel":{},"sub_type":[],"label_type":"x","item_tag_limit":"三","mod_version":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.SubTypes) != 0 || len(cfg.LabelTypes) != 0 || cfg.ItemTagLimit != 0 || len(cfg.ModVersions) != 0 || cfg.PriceTypes == nil {
		t.Fatalf("%+v", cfg)
	}
	var many []string
	for i := 0; i < 70; i++ {
		many = append(many, fmt.Sprintf(`{"id":%d,"title":"项"}`, 1000+i))
	}
	cfg, err = ParseFormConfig(json.RawMessage(`{"channel":{},
		"mod_second_type":{"2":[` + strings.Join(many, ",") + `],"3":"不是数组"},
		"label_type":{"1":[{"id":-1},{"id":1000000},{"id":"101","title":{"x":1}},{"id":101},"不是对象",{"title":"没有编号"}]},
		"mod_version":["2.7","2 .7","",1,"2.7","` + strings.Repeat("9", 40) + `"],
		"price_type":[{"id":"free"},{"id":1},{"id":"free"},{"title":"没有编号"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(cfg.ModSecondTypes["2"]); n != MaxFormOptionsPerGroup || cfg.ModSecondTypes["2"][0].ID != 1000 {
		t.Fatalf("一组最多 64 项：%d", n)
	}
	if l := cfg.LabelTypes["1"]; len(l) != 1 || l[0] != (FormOption{ID: 101}) {
		t.Fatalf("推荐标签：%+v", l)
	}
	if !slices.Equal(cfg.ModVersions, []string{"2.7"}) || len(cfg.PriceTypes) != 1 {
		t.Fatalf("%v %+v", cfg.ModVersions, cfg.PriceTypes)
	}
	// 70−64 + "3" 组 1 + 推荐标签 4（−1、太大、重复的 101、不是对象、没有编号：其中第二个 101 是重复）+ 版本 5 + 定价 3。
	if cfg.OptionsSkipped != 6+1+5+5+3 {
		t.Fatalf("跳过 %d", cfg.OptionsSkipped)
	}
}

// 定价设置：item_price_rank 是 JSON 字符串（真机）或数组都认；下标就是档位，坏的项位置留着、标成不能用；最多 64 项。
// 字符串解不开、解开不是数组、没有这个键、setting 不是对象时是格式错误。
func TestParsePriceSetting(t *testing.T) {
	real := `{"name":"item_price_setting","setting":{"new_price_rank_switch":"1","item_price_rank":` +
		`"[{\"price\": 300, \"can_use_discount\": 0, \"min_discount\": 100, \"min_diamond\": 300, \"contribution_class\": -1}, ` +
		`{\"price\": 600, \"can_use_discount\": 1, \"min_discount\": 60, \"min_diamond\": 360, \"contribution_class\": -1}, ` +
		`{\"price\": 1300, \"can_use_discount\": 1, \"min_discount\": 60, \"min_diamond\": 780, \"contribution_class\": -1}]"}}`
	p, err := ParsePriceSetting(json.RawMessage(real))
	if err != nil {
		t.Fatal(err)
	}
	if !p.RankSwitch || len(p.Ranks) != 3 || p.Ranks[0] != (PriceRank{Rank: 0, Price: 300, MinDiscount: 100, MinDiamond: 300, Valid: true}) ||
		p.AdjustTip != "" ||
		p.Ranks[2] != (PriceRank{Rank: 2, Price: 1300, CanUseDiscount: true, MinDiscount: 60, MinDiamond: 780, Valid: true}) ||
		string(p.Raw) != real {
		t.Fatalf("%+v", p)
	}
	// b114：adjust_price_tip（网易写给作者看的快速改价规矩，HTML）原样记下；不是字符串时空串。
	if p, err := ParsePriceSetting(json.RawMessage(`{"setting":{"item_price_rank":[{"price":300}],"adjust_price_tip":"<p>只能修改上架临近价格档位</p>"}}`)); err != nil ||
		p.AdjustTip != "<p>只能修改上架临近价格档位</p>" {
		t.Fatalf("改价规矩：%v %+v", err, p)
	}
	if p, err := ParsePriceSetting(json.RawMessage(`{"setting":{"item_price_rank":[{"price":300}],"adjust_price_tip":{"a":1}}}`)); err != nil || p.AdjustTip != "" {
		t.Fatalf("改价规矩不是字符串：%v %+v", err, p)
	}
	p, err = ParsePriceSetting(json.RawMessage(`{"setting":{"item_price_rank":[{"price":300},"坏的",{"price":-1},{"price":"600"}]}}`))
	if err != nil || len(p.Ranks) != 4 || !p.Ranks[0].Valid || p.Ranks[1].Valid || p.Ranks[2].Valid || !p.Ranks[3].Valid ||
		p.Ranks[3].Price != 600 || p.Skipped != 2 || p.RankSwitch {
		t.Fatalf("坏的项留位置：%+v %v", p, err)
	}
	var many []string
	for i := 0; i < 70; i++ {
		many = append(many, fmt.Sprintf(`{"price":%d}`, i*100))
	}
	p, err = ParsePriceSetting(json.RawMessage(`{"setting":{"item_price_rank":[` + strings.Join(many, ",") + `]}}`))
	if err != nil || len(p.Ranks) != MaxPriceRanks || p.Skipped != 6 {
		t.Fatalf("最多 64 项：%d %v", len(p.Ranks), err)
	}
	for _, bad := range []string{`{"setting":{"item_price_rank":"[{坏的"}}`, `{"setting":{"item_price_rank":"{}"}}`,
		`{"setting":{"item_price_rank":"3"}}`, `{"setting":{}}`, `{"setting":"x"}`, `{}`, `[]`, `{"setting":{"item_price_rank":null}}`} {
		if _, err := ParsePriceSetting(json.RawMessage(bad)); err == nil {
			t.Errorf("%s 应是格式错误", bad)
		}
	}
}

// 默认标签表：去掉首尾空白，空的、带空白的、太长的（超过 20 个字，同资料里的模组标签）、重复的、不是字符串的跳过并计数；最多
// 5000 个；tag_list 不是数组是格式错误。
func TestParseItemTags(t *testing.T) {
	tags, err := ParseItemTags(json.RawMessage(`{"tag_list":["生存"," 极限真实","皮肤 ","  ","生存","极限 真实",1,"` +
		strings.Repeat("长", 21) + `","` + strings.Repeat("长", 20) + `"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tags.Tags, []string{"生存", "极限真实", "皮肤", strings.Repeat("长", 20)}) || tags.Skipped != 5 || MaxItemTagRunes != 20 {
		t.Fatalf("%v %d", tags.Tags, tags.Skipped)
	}
	var many []string
	for i := 0; i < MaxItemTags+3; i++ {
		many = append(many, fmt.Sprintf(`"t%d"`, i))
	}
	if tags, err = ParseItemTags(json.RawMessage(`{"tag_list":[` + strings.Join(many, ",") + `]}`)); err != nil ||
		len(tags.Tags) != MaxItemTags || tags.Skipped != 3 {
		t.Fatalf("最多 5000 个：%d %v", len(tags.Tags), err)
	}
	for _, bad := range []string{`{}`, `{"tag_list":"x"}`, `[]`, `{"tag_list":null}`} {
		if _, err := ParseItemTags(json.RawMessage(bad)); err == nil {
			t.Errorf("%s 应是格式错误", bad)
		}
	}
}

// 两样配置读的是 setting/common/?name=item_price_setting 和带尾斜杠的 item-tag/，只发 GET；回复太大报错。
func TestFormSettingsRequests(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	ctx, s := context.Background(), loggedIn(t)
	f.on("/setting/common/", reply(`{"status":"ok","data":{"setting":{"item_price_rank":"[{\"price\": 300}]"}}}`))
	f.on("/item-tag/", reply(`{"status":"ok","data":{"tag_list":["生存"]}}`))
	p, err := c.PriceSetting(ctx, s)
	if err != nil || len(p.Ranks) != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	tags, err := c.ItemTags(ctx, s)
	if err != nil || len(tags.Tags) != 1 {
		t.Fatalf("%+v %v", tags, err)
	}
	if calls := f.find("/setting/common/"); len(calls) != 1 || calls[0].Method != http.MethodGet || calls[0].Query != "name=item_price_setting" {
		t.Fatalf("%v", f.names())
	}
	if calls := f.find("/item-tag/"); len(calls) != 1 || calls[0].Method != http.MethodGet {
		t.Fatalf("%v", f.names())
	}
	f.on("/item-tag/", reply(`{"status":"ok","data":{"tag_list":["`+strings.Repeat("a", 1<<20)+`"]}}`))
	if _, err := c.ItemTags(ctx, s); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("回复太大：%v", err)
	}
}

// 作品详情：GET items/categories/{段}/{作品ID}（不带尾斜杠），原文照给；作品 ID 对不上、不是对象、超过 1 MiB 时报错。
func TestItemDetail(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	ctx, s := context.Background(), loggedIn(t)
	const id = "4656000000000008486"
	f.on("/items/categories/pe/"+id, reply(`{"status":"ok","data":{"item_id":"`+id+`","pri_type":2}}`))
	data, err := c.ItemDetail(ctx, s, PlatformPE, id)
	if err != nil || string(data) != `{"item_id":"`+id+`","pri_type":2}` {
		t.Fatalf("%s %v", data, err)
	}
	if calls := f.find("/items/categories/pe/" + id); len(calls) != 1 || calls[0].Method != http.MethodGet || calls[0].Query != "" {
		t.Fatalf("%v", f.names())
	}
	f.on("/items/categories/comp/"+id, reply(`{"status":"ok","data":{"item_id":"4656000000000008487"}}`))
	if _, err := c.ItemDetail(ctx, s, PlatformPC, id); err == nil {
		t.Fatal("作品 ID 对不上应报错")
	}
	f.on("/items/categories/pe/"+id, reply(`{"status":"ok","data":[]}`))
	if _, err := c.ItemDetail(ctx, s, PlatformPE, id); err == nil {
		t.Fatal("不是对象应报错")
	}
	f.on("/items/categories/pe/"+id, reply(`{"status":"ok","data":{"info":"`+strings.Repeat("a", MaxItemDetailBytes)+`"}}`))
	if _, err := c.ItemDetail(ctx, s, PlatformPE, id); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("超过 1 MiB：%v", err)
	}
	if _, err := c.ItemDetail(ctx, s, PlatformPE, "../x"); err == nil {
		t.Fatal("作品 ID 格式不对应报错")
	}
}
