package accounts

import (
	"errors"
	"testing"

	"arris/internal/flow"
)

// scriptFormSettings 让假网易给三样配置：一个手机版图位、一个定价档位、两个默认标签。
func (h *harness) scriptFormSettings() {
	h.f.scriptAPI("/items/mc_consts/", apiReply{body: `{"status":"ok","data":{"channel":{"pe":[{"id":3,"title":"迭代ICON","width":992,"height":558}]}}}`})
	h.f.scriptAPI("/setting/common/", apiReply{body: `{"status":"ok","data":{"name":"item_price_setting","setting":{"item_price_rank":"[{\"price\": 300}]"}}}`})
	h.f.scriptAPI("/item-tag/", apiReply{body: `{"status":"ok","data":{"tag_list":["生存","武器"]}}`})
}

// 读表单配置：三样在一次调用里依次读（items/mc_consts/、setting/common/?name=item_price_setting、item-tag/），解析出图位、档位、
// 标签；任何一样出错整次报错、账号的状态不变；账号停用时不调网易。
func TestReadFormConfig(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	h.scriptFormSettings()
	got, err := h.m.ReadFormConfig(h.ctx, id)
	if err != nil || len(got.Consts.Channels["pe"]) != 1 || got.Consts.Channels["pe"][0].Width != 992 || len(got.Price.Ranks) != 1 ||
		got.Price.Ranks[0].Price != 300 || len(got.Tags.Tags) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if n := len(h.f.find("/items/mc_consts/")); n != 1 {
		t.Fatalf("%v", h.f.names())
	}
	if calls := h.f.find("/setting/common/"); len(calls) != 1 || calls[0].query != "name=item_price_setting" {
		t.Fatalf("%+v", calls)
	}
	if n := len(h.f.find("/item-tag/")); n != 1 {
		t.Fatalf("%v", h.f.names())
	}

	// 网易给的配置没有 channel：报错，账号的状态不变。
	h.f.scriptAPI("/items/mc_consts/", apiReply{body: `{"status":"ok","data":{"price_type":[]}}`})
	if _, err := h.m.ReadFormConfig(h.ctx, id); err == nil || codeOf(t, err) != "netease_error" {
		t.Fatalf("%v", err)
	}
	if s := h.stored(id); s.state != StateOK || s.lastError != "" {
		t.Fatalf("状态：%+v", s)
	}
	// 定价设置的档位解不开：整次报错。
	h.scriptFormSettings()
	h.f.scriptAPI("/setting/common/", apiReply{body: `{"status":"ok","data":{"setting":{"item_price_rank":"[坏的"}}}`})
	if _, err := h.m.ReadFormConfig(h.ctx, id); err == nil || codeOf(t, err) != "netease_error" {
		t.Fatalf("%v", err)
	}

	// 账号停用：不调网易。
	if _, err := h.conn.Exec(`UPDATE netease_accounts SET is_active = 0 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	before := len(h.f.allCalls())
	if _, err := h.m.ReadFormConfig(h.ctx, id); !errors.Is(err, flow.ErrAccountUnavailable) {
		t.Fatalf("%v", err)
	}
	if len(h.f.allCalls()) != before {
		t.Fatal("停用的账号不该调网易")
	}
}

// 读作品详情：GET items/categories/{段}/{作品ID}，原文照给；作品 ID 对不上、网易回错误时报错；平台不对 400。
func TestReadItemDetail(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	const item = "4600000000000000001"
	h.f.scriptAPI("/items/categories/pe/"+item, apiReply{body: `{"status":"ok","data":{"item_id":"` + item + `","pri_type":2}}`})
	data, err := h.m.ReadItemDetail(h.ctx, id, "pe", item)
	if err != nil || string(data) != `{"item_id":"`+item+`","pri_type":2}` {
		t.Fatalf("%s %v", data, err)
	}
	h.f.scriptAPI("/items/categories/pe/"+item, apiReply{body: `{"status":"ok","data":{"item_id":"4600000000000000002"}}`})
	if _, err := h.m.ReadItemDetail(h.ctx, id, "pe", item); err == nil || codeOf(t, err) != "netease_error" {
		t.Fatalf("作品 ID 对不上：%v", err)
	}
	h.f.scriptAPI("/items/categories/comp/"+item, apiReply{body: `{"status":"item_not_exist","msg":"作品不存在"}`})
	if _, err := h.m.ReadItemDetail(h.ctx, id, "pc", item); err == nil || codeOf(t, err) != "netease_error" {
		t.Fatalf("网易回错误：%v", err)
	}
	if _, err := h.m.ReadItemDetail(h.ctx, id, "xx", item); err == nil || codeOf(t, err) != "bad_platform" {
		t.Fatalf("平台不对：%v", err)
	}
	if s := h.stored(id); s.state != StateOK || s.lastError != "" {
		t.Fatalf("状态：%+v", s)
	}
}
