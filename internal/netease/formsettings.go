package netease

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// 资料表单除 mc_consts 之外要的两样公开配置，和更新作品时读的作品详情。都只发 GET。
//
// 2026-12-09 实测（脱敏报告 data/neprobe-works-20261209-114006.txt 第四、六节）：
//
//   - GET setting/common/?name=item_price_setting：data 是 {name, setting}，setting 里 21 个键；setting.item_price_rank 是一段
//     JSON 字符串，解开是 11 项的数组，每项 {price, can_use_discount, min_discount, min_diamond, contribution_class}；
//     作品的 price_rank 就是这个数组的下标（在架那件 price 300、price_rank 0，数组第 0 项 price 300）。数组不是按价格排的
//     （300、600、1000、2000、5000、10000、20000、1300、1600、3000、4000）。new_price_rank_switch 是 "1"。
//   - GET item-tag/（要带尾斜杠）：data 是 {tag_list}，746 个字符串，最长 10 个字，有 3 个带首尾空白（其中一个全是空白）。

// FormSettings 是资料表单要的三样公开配置，后台一次读齐（internal/accounts 的 ReadFormConfig）。
type FormSettings struct {
	Consts *FormConfig   // items/mc_consts/
	Price  *PriceSetting // setting/common/?name=item_price_setting
	Tags   *ItemTags     // item-tag/
}

// PriceRank 是一个定价档位（item_price_rank 的一项）。
type PriceRank struct {
	Rank           int   // 在原数组里的下标：作品的 price_rank
	Price          int64 // 钻石
	CanUseDiscount bool
	MinDiscount    int64
	MinDiamond     int64
	// Valid：这一项能用（是对象、price 是非负整数）。不能用的项位置留着（下标就是档位，不能挪），只是不给选。
	Valid bool
}

// PriceSetting 是定价设置。
type PriceSetting struct {
	Raw   json.RawMessage // 回复的 data 原文
	Ranks []PriceRank     // 按原数组的下标；最多 MaxPriceRanks 项
	// RankSwitch 是 new_price_rank_switch 为真（"1"）：网易按档位定价。只记下，平台不按它分支（真机是 "1"）。
	RankSwitch bool
	// AdjustTip 是 adjust_price_tip 的原文（网易写给作者看的快速改价规矩，HTML；不是字符串时空串）。作品操作的改价预览给人看（b114）。
	AdjustTip string
	Skipped   int // 不能用的项、超过 MaxPriceRanks 的项
}

// ItemTags 是默认标签表。
type ItemTags struct {
	Raw     json.RawMessage // 回复的 data 原文
	Tags    []string        // 去掉首尾空白、去重之后的，原样的先后
	Skipped int             // 不是字符串、空的、太长、带空白或控制字符、重复的、超过 MaxItemTags 个的
}

// 两样配置和作品详情的上限。
const (
	priceSettingLimit = 256 << 10 // 定价设置的回复（真机约 5 KB）
	itemTagsLimit     = 1 << 20   // 默认标签表的回复（真机约 10 KB）
	MaxPriceRanks     = 64        // 定价档位最多几项
	MaxItemTags       = 5000      // 默认标签最多几个
	MaxItemTagRunes   = 20        // 一个默认标签最多几个字：同资料里模组标签的上限（submissions.MaxTagRunes，评审 P1）
	// MaxItemDetailBytes 是作品详情 data 的上限（超了算读失败）。真机手机版一件几 KB 到几十 KB（正文最长的也只有几千字）。
	MaxItemDetailBytes = 1 << 20
)

// PriceSetting 读定价设置：GET setting/common/?name=item_price_setting。解析见 ParsePriceSetting。
func (c *Client) PriceSetting(ctx context.Context, s *Session) (*PriceSetting, error) {
	data, err := c.apiGetLimit(ctx, s, "setting/common/", "name=item_price_setting", priceSettingLimit)
	if err != nil {
		return nil, err
	}
	return ParsePriceSetting(data)
}

// ParsePriceSetting 从定价设置的 data 原文里解析出档位。setting.item_price_rank 是 JSON 字符串（真机）或直接是数组都认；
// data 不是对象、setting 不是对象、item_price_rank 不在、字符串解不开、解开不是数组时报格式错误（那样多半是接口变了，不能
// 当成"没有档位"）。数组里的项：不是对象、price 不是非负整数的记成不能用（位置留着）；超过 MaxPriceRanks 项的不要。
func ParsePriceSetting(data json.RawMessage) (*PriceSetting, error) {
	var d struct {
		Setting json.RawMessage `json:"setting"`
	}
	if !isJSONObject(data) || json.Unmarshal(data, &d) != nil || !isJSONObject(d.Setting) {
		return nil, formatError("定价设置")
	}
	var st struct {
		ItemPriceRank json.RawMessage `json:"item_price_rank"`
		RankSwitch    flex            `json:"new_price_rank_switch"`
		AdjustTip     flex            `json:"adjust_price_tip"`
	}
	if json.Unmarshal(d.Setting, &st) != nil || isJSONNull(st.ItemPriceRank) {
		return nil, formatError("定价设置")
	}
	ranks := st.ItemPriceRank
	if jsonKind(ranks) == kindString {
		var text string
		if json.Unmarshal(ranks, &text) != nil {
			return nil, formatError("定价设置")
		}
		ranks = json.RawMessage(text)
	}
	var list []json.RawMessage
	if jsonKind(ranks) != kindArray || json.Unmarshal(ranks, &list) != nil {
		return nil, formatError("定价设置的档位")
	}
	out := &PriceSetting{Raw: data, Ranks: []PriceRank{}, RankSwitch: st.RankSwitch.truthy()}
	if st.AdjustTip.kind == flexString {
		out.AdjustTip = st.AdjustTip.text
	}
	for i, raw := range list {
		if i >= MaxPriceRanks {
			out.Skipped += len(list) - MaxPriceRanks
			break
		}
		r := PriceRank{Rank: i}
		var w struct {
			Price          flex `json:"price"`
			CanUseDiscount flex `json:"can_use_discount"`
			MinDiscount    flex `json:"min_discount"`
			MinDiamond     flex `json:"min_diamond"`
		}
		if isJSONObject(raw) && json.Unmarshal(raw, &w) == nil {
			if p, ok := w.Price.integer(); ok && p >= 0 && p <= 1<<31-1 {
				r.Price, r.Valid = p, true
				r.CanUseDiscount = w.CanUseDiscount.truthy()
				r.MinDiscount = w.MinDiscount.intOr0()
				r.MinDiamond = w.MinDiamond.intOr0()
			}
		}
		if !r.Valid {
			out.Skipped++
		}
		out.Ranks = append(out.Ranks, r)
	}
	return out, nil
}

// ItemTags 读默认标签表：GET item-tag/（要带尾斜杠）。解析见 ParseItemTags。
func (c *Client) ItemTags(ctx context.Context, s *Session) (*ItemTags, error) {
	data, err := c.apiGetLimit(ctx, s, "item-tag/", "", itemTagsLimit)
	if err != nil {
		return nil, err
	}
	return ParseItemTags(data)
}

// ParseItemTags 从默认标签表的 data 原文里解析出标签：去掉首尾空白，空的、超过 MaxItemTagRunes 个字的、中间带空白或控制字符
// 的（资料里的标签不许有空白）、重复的跳过并计数，最多留 MaxItemTags 个。data 不是对象、tag_list 不是数组时报格式错误。
func ParseItemTags(data json.RawMessage) (*ItemTags, error) {
	var d struct {
		TagList json.RawMessage `json:"tag_list"`
	}
	var list []json.RawMessage
	if !isJSONObject(data) || json.Unmarshal(data, &d) != nil || jsonKind(d.TagList) != kindArray || json.Unmarshal(d.TagList, &list) != nil {
		return nil, formatError("默认标签表")
	}
	out := &ItemTags{Raw: data, Tags: []string{}}
	seen := map[string]bool{}
	for _, raw := range list {
		var tag string
		if json.Unmarshal(raw, &tag) != nil {
			out.Skipped++
			continue
		}
		tag = strings.TrimSpace(tag)
		if len(out.Tags) >= MaxItemTags || !plainOption(tag, MaxItemTagRunes) || seen[tag] {
			out.Skipped++
			continue
		}
		seen[tag] = true
		out.Tags = append(out.Tags, tag)
	}
	return out, nil
}

// ItemDetail 读一个作品的详情：GET items/categories/{段}/{作品ID}（不带尾斜杠），返回 data 原文（作品对象，真机手机版 150 多个
// 键）。给平台存"网易上的现状"用：不解析字段（字段的取法在 internal/submissions 的 base.go），只认 data 是对象、带着的
// item_id 和要的一样。data 超过 MaxItemDetailBytes 时报错（错误链里有 ErrResponseTooLarge）。
func (c *Client) ItemDetail(ctx context.Context, s *Session, p Platform, itemID string) (json.RawMessage, error) {
	path, err := itemPath(p, itemID, "")
	if err != nil {
		return nil, err
	}
	data, err := c.apiGetLimit(ctx, s, path, "", MaxItemDetailBytes+64<<10)
	if err != nil {
		return nil, err
	}
	if len(data) > MaxItemDetailBytes {
		return nil, &APIError{HTTPStatus: 200, Message: fmt.Sprintf("网易返回的作品详情超过 %d KiB", MaxItemDetailBytes>>10),
			err: ErrResponseTooLarge}
	}
	var d struct {
		ItemID flex `json:"item_id"`
	}
	if !isJSONObject(data) || json.Unmarshal(data, &d) != nil {
		return nil, formatError("作品详情")
	}
	if id, _ := d.ItemID.scalar(); d.ItemID.present() && strings.TrimSpace(id) != itemID {
		return nil, formatError("作品详情（作品 ID 对不上）")
	}
	return data, nil
}
