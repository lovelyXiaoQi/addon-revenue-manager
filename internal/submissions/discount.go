package submissions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"arris/internal/bjtime"
)

// 钻石定价的限时折扣：资料的 discount 键。
//
// 网易作品详情里 discount 是数组（多数作品 0 个），一个元素 {begin_at, end_at, discount, vip_discount, is_activity_discount}：
// begin_at 是北京日期那天的 0 点、end_at 是那天的 23:59:59（Unix 秒）；discount 60 是六折，折后价 = 价格 × discount ÷ 100 向下
// 取整（定价设置的 combine_discount_instruction）。is_activity_discount 不为 0 的是平台活动的折扣：不进资料、不让改，现状里另记
// （BaseView.ActivityDiscounts），往网易传时原样带回（store.go 包说明的 2.4 一节）。
//
// 资料里存的是 [{begin_at, end_at, discount, vip_discount}]（按 begin_at、end_at、discount、vip_discount 排好；vip_discount 没带时
// 等于 discount；is_activity_discount 不让客户端填，往网易传时服务端补 0），最多 MaxDiscountSegments 段；空数组是"不打折"。
// 保存时只查形状（400 bad_discount），值在提交审批时查（Blockers 的 discount，见 discountProblems）。
//
// 参考实现（MCDevManager：WorkDetailViewModel.kt 的 canEditDiscount、addDiscount、updateDiscountPercent、buildDiscountJson，
// PriceInfoForm.kt 的 DiscountItem）：只有钻石、档位 ≥ 1 能设（这里按定价设置每档的 can_use_discount）；折扣夹在 60–99（这里下限
// 按每档的 min_discount）；段数不限；起始日期的选择器最早是今天、最晚是结束日期，结束日期最早是起始日期，没有最长多久；
// vip_discount 总是等于 discount；is_activity_discount 填 0；新建的正文（WorkCreateDTO）里没有 discount，只有更新的正文带。

const (
	// MaxDiscount 是折扣的最大值（百分数；100 是不打折）。最小值看所选档位的 min_discount。
	MaxDiscount = 99
	// MaxDiscountSegments 是资料里最多几段折扣（参考实现不限；这是平台定的形状上限）。
	MaxDiscountSegments = 10
	// DiscountUTCOffset 是折扣起止按的时区（秒）：北京时间（bjtime.Zone）。
	DiscountUTCOffset = 8 * 3600
	// maxDiscountTime：begin_at、end_at 的形状上限（Unix 秒，约 2514 年）。
	maxDiscountTime = 1 << 34
	daySeconds      = 24 * 3600
)

// Discount 是资料里的一段折扣。
type Discount struct {
	BeginAt     int64 `json:"begin_at"`
	EndAt       int64 `json:"end_at"`
	Discount    int64 `json:"discount"`
	VipDiscount int64 `json:"vip_discount"`
}

// BaseDiscount 是网易现状里的一段平台活动的折扣（只读显示）。
type BaseDiscount struct {
	BeginAt            int64 `json:"begin_at" doc:"Unix 秒"`
	EndAt              int64 `json:"end_at" doc:"Unix 秒"`
	Discount           int64 `json:"discount" doc:"百分数：60 是六折"`
	VipDiscount        int64 `json:"vip_discount"`
	IsActivityDiscount int64 `json:"is_activity_discount" doc:"网易给的原值（不为 0）"`
}

// DiscountLimits 是 options.discount：折扣的全局限制（每档的 can_use_discount、min_discount、min_diamond 在 price_ranks 里）。
type DiscountLimits struct {
	Max          int   `json:"max" doc:"折扣最大值（百分数）：99。最小值是所选档位的 min_discount；折后价 = price × discount ÷ 100 向下取整，不能低于该档的 min_diamond"`
	MaxSegments  int   `json:"max_segments" doc:"最多几段"`
	UTCOffset    int   `json:"utc_offset" doc:"起止按哪个时区的日界（秒）：28800，北京时间。begin_at 是那天 0 点、end_at 是那天 23:59:59"`
	TodayBeginAt int64 `json:"today_begin_at" doc:"服务端此刻北京日期今天 0 点（Unix 秒）：新加的一段 begin_at 不能早于它（网易上已有的那段改折扣、结束日期时开始日照旧），end_at 不能早于它"`
}

// discountLimits 是此刻的 options.discount。
func discountLimits(now int64) DiscountLimits {
	return DiscountLimits{Max: MaxDiscount, MaxSegments: MaxDiscountSegments, UTCOffset: DiscountUTCOffset, TodayBeginAt: dayBegin(now)}
}

// dayBegin 是 t 所在的北京日期那天 0 点（Unix 秒）。
func dayBegin(t int64) int64 { return bjtime.Of(time.Unix(t, 0)).Start().Unix() }

// isDayBegin、isDayEnd：t 正好是北京日期的 0 点、23:59:59。
func isDayBegin(t int64) bool { return dayBegin(t) == t }
func isDayEnd(t int64) bool   { return dayBegin(t+1) == t+1 }

// discountField 取折扣一段里的一个整数（形状检查用：只认 JSON 整数；loose 时也认写成字符串的整数，读网易现状用）。
func discountField(m map[string]json.RawMessage, key string, lo, hi int64, loose bool) (int64, bool, bool) {
	raw, ok := m[key]
	if !ok || isNull(raw) {
		return 0, false, true
	}
	n, ok := jsonInt(raw)
	if !ok && loose {
		n, ok = looseInt(raw)
	}
	if !ok || n < lo || n > hi {
		return 0, true, false
	}
	return n, true, true
}

// parseDiscountSegment 认一段折扣：begin_at、end_at、discount 必须有，vip_discount 没有时等于 discount。extra 是另外认的键
// （读网易现状时的 is_activity_discount），别的键 strict 时不认。返回这一段和 extra 那个键的值（没有时 0）。
func parseDiscountSegment(raw json.RawMessage, strict, loose bool, extra string) (Discount, int64, bool) {
	var m map[string]json.RawMessage
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) || json.Unmarshal(raw, &m) != nil {
		return Discount{}, 0, false
	}
	if strict {
		for k := range m {
			switch k {
			case "begin_at", "end_at", "discount", "vip_discount":
			default:
				return Discount{}, 0, false
			}
		}
	}
	var d Discount
	var has, ok bool
	if d.BeginAt, has, ok = discountField(m, "begin_at", 0, maxDiscountTime, loose); !has || !ok {
		return Discount{}, 0, false
	}
	if d.EndAt, has, ok = discountField(m, "end_at", 0, maxDiscountTime, loose); !has || !ok {
		return Discount{}, 0, false
	}
	if d.Discount, has, ok = discountField(m, "discount", 0, 100, loose); !has || !ok {
		return Discount{}, 0, false
	}
	if d.VipDiscount, has, ok = discountField(m, "vip_discount", 0, 100, loose); !ok {
		return Discount{}, 0, false
	} else if !has {
		d.VipDiscount = d.Discount
	}
	var x int64
	if extra != "" {
		if raw, found := m[extra]; found && !isNull(raw) {
			if n, ok := looseInt(raw); ok {
				x = n
			} else if b, ok := looseBool(raw); ok && b {
				x = 1
			}
		}
	}
	return d, x, true
}

// encodeDiscounts 是资料里 discount 的写法：按 begin_at、end_at、discount、vip_discount 排好。
func encodeDiscounts(list []Discount) json.RawMessage {
	sorted := slices.Clone(list)
	slices.SortFunc(sorted, func(a, b Discount) int {
		for _, c := range [][2]int64{{a.BeginAt, b.BeginAt}, {a.EndAt, b.EndAt}, {a.Discount, b.Discount}, {a.VipDiscount, b.VipDiscount}} {
			if c[0] != c[1] {
				if c[0] < c[1] {
					return -1
				}
				return 1
			}
		}
		return 0
	})
	if sorted == nil {
		sorted = []Discount{}
	}
	b, _ := json.Marshal(sorted)
	return b
}

// normalizeDiscount 查 discount 的形状（400 bad_discount），返回存进库的写法。
func normalizeDiscount(raw json.RawMessage) (json.RawMessage, error) {
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil || list == nil && !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) || len(list) > MaxDiscountSegments {
		return nil, errForm("bad_discount", "折扣要是 [{begin_at, end_at, discount, vip_discount}] 的数组，最多 %d 段", MaxDiscountSegments)
	}
	out := make([]Discount, 0, len(list))
	for _, e := range list {
		d, _, ok := parseDiscountSegment(e, true, false, "")
		if !ok {
			return nil, errForm("bad_discount", "折扣的每一段要是 {begin_at, end_at, discount, vip_discount}：起止是 Unix 秒（0–%d），折扣是 0–100 的整数",
				int64(maxDiscountTime))
		}
		out = append(out, d)
	}
	return encodeDiscounts(out), nil
}

// discounts 取资料里的 discount（存进库的写法）；没有、形状不对时 ok 为假。
func (f Form) discounts() ([]Discount, bool) {
	raw, ok := f[FieldDiscount]
	if !ok {
		return nil, false
	}
	var out []Discount
	if json.Unmarshal(raw, &out) != nil {
		return nil, false
	}
	return out, true
}

// baseDiscounts 从网易作品详情的 discount 里取出资料的那些段（不含平台活动的）和平台活动的那些段；有取不出的段、超过
// MaxDiscountSegments 段时 cut 为真（取不出的那段不进资料）。
func baseDiscounts(raw json.RawMessage) (own []Discount, activity []BaseDiscount, cut bool, ok bool) {
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil || list == nil && !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
		return nil, nil, false, false
	}
	own, activity = []Discount{}, []BaseDiscount{}
	for _, e := range list {
		d, act, good := parseDiscountSegment(e, false, true, "is_activity_discount")
		switch {
		case !good:
			cut = true
		case act != 0:
			if len(activity) < MaxDiscountSegments {
				activity = append(activity, BaseDiscount{BeginAt: d.BeginAt, EndAt: d.EndAt, Discount: d.Discount, VipDiscount: d.VipDiscount,
					IsActivityDiscount: act})
			}
		case len(own) >= MaxDiscountSegments:
			cut = true
		default:
			own = append(own, d)
		}
	}
	return own, activity, cut, true
}

// discountProblems 是资料里的折扣不对的地方（没有时为空），每条一句短话（前面接"折扣："）。只在 rules.options 不为空时查
// （formProblems）；update 只在资料里有、并且和现状不一样时查。
//
//   - 定价：资料里的，更新没带的照网易现状（更新不能改定价，见 price_locked）。只有钻石、所选档位 can_use_discount 时能设：免费、
//     别的定价方式、不能打折的档（更新的档位不在配置里也算）带了折扣挡；新建作品定价本身不对、没选定价方式时不查（price 挡着）；
//   - 每一段：discount 在 [该档的 min_discount, MaxDiscount]，折后价 price × discount ÷ 100 向下取整不低于该档的 min_diamond；
//     vip_discount 等于 discount（参考实现总是这样填，没有单独的规则）；begin_at、end_at 正好是北京日期的 0 点、23:59:59，
//     begin_at ≤ end_at；end_at 不早于今天，begin_at 不早于今天（参考实现的日期选择器）——网易上已有、原样没动的那一段不查，
//     开始日和网易上已有的某一段相同的（改那一段的折扣或结束日期）开始日可以在过去；
//   - 各段互不重叠（网易上已有的两段之间不查）。和平台活动的折扣重不重叠不查（没有依据）。
func discountProblems(f Form, r checkRules, update bool, o *FormOptions) []string {
	list, ok := f.discounts()
	if !ok || len(list) == 0 {
		return nil
	}
	price := Form{}
	for _, k := range []string{FieldPriceType, FieldPrice, FieldPriceRank} {
		if v, ok := f[k]; ok {
			price[k] = v
		} else if v, ok := r.base[k]; ok && update {
			price[k] = v
		}
	}
	switch price.str(FieldPriceType) {
	case "":
		return nil
	case "diamond":
	case "free":
		return []string{"免费不能打折"}
	default:
		return []string{"只有钻石定价能打折"}
	}
	if !update && priceProblem(f, o) != "" {
		return nil
	}
	var tier *PriceRankOption
	if rank, ok := price.integer(FieldPriceRank); ok {
		for i := range o.PriceRanks {
			if int64(o.PriceRanks[i].Rank) == rank {
				tier = &o.PriceRanks[i]
			}
		}
	}
	if tier == nil {
		if update {
			return []string{"这一档不能打折"}
		}
		return nil
	}
	if !tier.CanUseDiscount {
		return []string{"这一档不能打折"}
	}
	amount := tier.Price
	if p, ok := price.integer(FieldPrice); ok {
		amount = p
	}
	var base []Discount
	if update {
		base, _ = r.base.discounts()
	}
	onBase := func(d Discount) bool { return slices.Contains(base, d) }
	startedOnBase := func(d Discount) bool {
		return slices.ContainsFunc(base, func(b Discount) bool { return b.BeginAt == d.BeginAt })
	}
	today := dayBegin(r.now)
	var msgs []string
	note := func(m string) {
		if !slices.Contains(msgs, m) {
			msgs = append(msgs, m)
		}
	}
	valid := make([]bool, len(list))
	for i, d := range list {
		if onBase(d) {
			valid[i] = true
			continue
		}
		switch {
		case d.Discount < tier.MinDiscount:
			note(fmt.Sprintf("最低 %d", tier.MinDiscount))
		case d.Discount > MaxDiscount:
			note(fmt.Sprintf("最高 %d", MaxDiscount))
		case amount*d.Discount/100 < tier.MinDiamond:
			note(fmt.Sprintf("折后最低 %d 钻石", tier.MinDiamond))
		}
		if d.VipDiscount != d.Discount {
			note("会员折扣要与折扣相同")
		}
		switch {
		case !isDayBegin(d.BeginAt) || !isDayEnd(d.EndAt):
			note("起止不是整天（北京时间）")
		case d.BeginAt > d.EndAt:
			note("开始晚于结束")
		default:
			valid[i] = true
			if d.EndAt < today {
				note("已经结束")
			} else if d.BeginAt < today && !startedOnBase(d) {
				note("开始早于今天")
			}
		}
	}
	for i := range list {
		for j := i + 1; j < len(list); j++ {
			a, b := list[i], list[j]
			if !valid[i] || !valid[j] || onBase(a) && onBase(b) {
				continue
			}
			if a.BeginAt <= b.EndAt && b.BeginAt <= a.EndAt {
				note("时间重叠")
			}
		}
	}
	return msgs
}

// discountText 是 detail 里"不符"那一段的一项："折扣：最低 60""折扣：时间重叠，已经结束"。
func discountText(msgs []string) string { return "折扣：" + strings.Join(msgs, "，") }
