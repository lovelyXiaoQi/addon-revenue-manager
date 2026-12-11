package netease

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// 作品表单的配置（mc_consts）：网易给所有开发者的公开配置——类别、次类别、宣传图图位、定价范围、版本、标签……
// 网页的作品表单照它画。这里只解析宣传图图位（channel），别的原文留着以后用。
//
// 2026-12-09 实测（脱敏报告 data/neprobe-works-20261209-104915.txt 第三节）：
//
//   - 要带尾斜杠：GET items/mc_consts/；不带的回 308；
//   - channel 是对象，键是分组：pe、pe_multi、comp、multi、single、resource_component；每组是数组，元素形如
//     {"id":3,"title":"迭代ICON","width":992,"height":558,"version":2,"vip_only":false,"required":1}；
//     vip_only、required 不是每个都有（轮播图 1001–1003 两个都没有），required 只在 pe、pe_multi 两组出现（1 / 0）；
//   - 手机版（channel.pe）：3 迭代ICON 992×558、5 组件ICON 1000×1000、6 pos机 900×580、7 封面图 200×200（仅 VIP）、
//     1001–1003 轮播图 992×558；电脑版（channel.comp）12 个；
//   - special_channel：{"pe":{"13":[5],…}}，某些次类别只用其中几个图位（这里不解析）。
//   - 整份几十 KB。

// FormSlot 是表单配置里的一个宣传图图位。
type FormSlot struct {
	ID      int
	Title   string
	Width   int
	Height  int
	Version int  // 图位规格的版本（同步出来的电脑版作品提交时要带当前的）；没有或不是整数时 0
	VIPOnly bool // vip_only 为真（true、1、"1"）：只有 VIP 开发者能用
	// Required 是 required 为真（1、true）：真机只有 pe、pe_multi 两组带这个键（迭代ICON、组件ICON、pos机 是 1，封面图是 0）。
	// 平台拿它当新建作品的必填图位（internal/submissions 的 Blockers）。
	Required bool
}

// FormConfig 是一次读到的表单配置。
type FormConfig struct {
	Raw json.RawMessage // 回复的 data 原文（整份）
	// Channels 是各分组的图位（键是 channel 下的分组名：pe、comp、pe_multi……），每组按编号排。值不是数组的分组不在里面。
	Channels map[string][]FormSlot
	// Skipped 是跳过的图位个数：不是对象、编号不在 0–MaxFormSlotID、宽高不在 1–MaxFormSlotSide、同一组里编号重复的，以及
	// 一组里超过 MaxFormSlotsPerGroup 个的（按编号留小的）。
	Skipped int
	// SkippedGroups 是超过 MaxFormGroups 个、没解析的分组个数（pe、comp 总是先解析）。
	SkippedGroups int

	// 资料表单的选项（parseFormOptions；只解析手机版 add-ons 用得上的几样，别的留在 Raw 里）。宽容：键不在、类型不对时是空的，
	// 不算格式错误；坏的项跳过并计入 OptionsSkipped。真机（2026-12-09）：sub_type.pe["2"] 8 项（19、20 是 vip_only）、
	// mod_second_type["2"] 9 项（201–209）、label_type "1" 8 项（101–108）和 "2" 9 项（201–209）、item_tag_limit 3、
	// mod_version 43 个字符串、price_type diamond / free / gift。
	SubTypes       map[string][]FormOption // sub_type.pe：键是主类别（pri_type 的字符串），每组按原样的先后
	ModSecondTypes map[string][]FormOption // mod_second_type：键是主类别（真机只有 "2"）
	LabelTypes     map[string][]FormOption // label_type：键是组（"1" 玩法、"2" 主题）
	ItemTagLimit   int                     // item_tag_limit：推荐标签合计最多几个；没有、不是正整数时 0
	ModVersions    []string                // mod_version：modAPI 版本，原样的先后
	PriceTypes     []FormPriceType         // price_type：定价方式，原样的先后
	// 电脑版一侧（同步生成电脑版要用；真机 2026-12-09：sub_type.pc["3"] 是功能组件的次类别，tag.comp 86 项）。图位在
	// Channels["comp"]。
	PCSubTypes     map[string][]FormOption // sub_type.pc：键是电脑版的主类别
	PCTags         []FormOption            // tag.comp，原样的先后，最多 MaxFormPCTags 项
	OptionsSkipped int
}

// MaxFormPCTags 是电脑版标签（tag.comp）最多解析几项（真机 86 项）。
const MaxFormPCTags = 256

// FormOption 是表单配置里的一个可选项（次类别、二级类别、推荐标签）。
type FormOption struct {
	ID      int
	Title   string
	VIPOnly bool // vip_only 为真：只有 VIP 开发者能选
}

// FormPriceType 是一种定价方式（price_type 的一项）。
type FormPriceType struct {
	ID    string // diamond、free、gift……
	Title string
}

// 资料表单选项的上限（同图位：解析时就挡）。
const (
	MaxFormOptionsPerGroup = 64     // 一组最多几项
	MaxFormOptionID        = 999999 // 选项编号 0–999999
	MaxFormModVersions     = 200    // mod_version 最多几个
	MaxFormModVersionRunes = 32     // 一个 mod_version 最多几个字
	MaxFormPriceTypes      = 16     // price_type 最多几种
)

// 表单配置的上限（复查 N5：回复整份 ≤ 2 MiB，但里面的个数、长度原来没有上限，全部进详情的 slots、进错误说明）。解析时就挡，
// 存进库、交给提交单的都是挡过的。真机：6 组，每组最多 12 个图位，名字最长 11 个字，编号最大 1005，宽高最大 1082。
const (
	MaxFormGroups        = 32    // 解析几个分组
	MaxFormSlotsPerGroup = 64    // 一组最多几个图位
	MaxFormSlotTitle     = 60    // 图位名字最多几个字（超了截断）
	MaxFormSlotID        = 99999 // 图位编号 0–99999（同 submissions 的 maxSlotNumber、库里的 CHECK）
	MaxFormSlotSide      = 8192  // 图位的宽、高 1–8192（同 submissions 的 MaxImageSide：比这大的图本来也传不上）
)

// formGroupsFirst 是先解析的分组：平台用的两组（手机版 pe、电脑版 comp），分组太多时也不会被挤掉。
var formGroupsFirst = []string{"pe", "comp"}

// formConfigLimit 是表单配置回复的大小上限（真机几十 KB）。
const formConfigLimit = 2 << 20

// FormConfig 读作品表单的配置：GET items/mc_consts/（带尾斜杠，见上）。给平台用：解析出宣传图图位（见 ParseFormConfig），
// 原文一起交回去存着。回复超过 2 MiB 时报错（错误链里有 ErrResponseTooLarge）；channel 不在或不是对象时报格式错误。
func (c *Client) FormConfig(ctx context.Context, s *Session) (*FormConfig, error) {
	data, err := c.apiGetLimit(ctx, s, "items/mc_consts/", "", formConfigLimit)
	if err != nil {
		return nil, err
	}
	return ParseFormConfig(data)
}

// ParseFormConfig 从表单配置的 data 原文里解析出宣传图图位。宽容：值不是数组的分组跳过；图位不是对象、编号不在
// 0–MaxFormSlotID、宽或高不在 1–MaxFormSlotSide、同一组里编号重复（留第一个）的跳过并计数（Skipped），一组超过
// MaxFormSlotsPerGroup 个的按编号留小的、多的计数，名字截到 MaxFormSlotTitle 个字；分组超过 MaxFormGroups 个的不解析
// （SkippedGroups：pe、comp 先解析，别的按名字排）；别的照常；title 不是文字的当空串。
// data 不是对象、channel 不在或不是对象才算格式错误——那样多半是接口变了，不能当成"没有图位"。
func ParseFormConfig(data json.RawMessage) (*FormConfig, error) {
	var d struct {
		Channel json.RawMessage `json:"channel"`
	}
	if !isJSONObject(data) || json.Unmarshal(data, &d) != nil || !isJSONObject(d.Channel) {
		return nil, formatError("表单配置")
	}
	var groups map[string]json.RawMessage
	if err := json.Unmarshal(d.Channel, &groups); err != nil {
		return nil, formatError("表单配置")
	}
	out := &FormConfig{Raw: data, Channels: map[string][]FormSlot{}}
	parseFormOptions(data, out)
	for i, name := range formGroupOrder(groups, formGroupsFirst) {
		if i >= MaxFormGroups {
			out.SkippedGroups++
			continue
		}
		var list []json.RawMessage
		if raw := groups[name]; jsonKind(raw) != kindArray || json.Unmarshal(raw, &list) != nil {
			continue
		}
		slots := []FormSlot{}
		seen := map[int]bool{}
		for _, e := range list {
			sl, ok := parseFormSlot(e)
			if !ok || seen[sl.ID] {
				out.Skipped++
				continue
			}
			seen[sl.ID] = true
			slots = append(slots, sl)
		}
		slices.SortFunc(slots, func(a, b FormSlot) int { return a.ID - b.ID })
		if len(slots) > MaxFormSlotsPerGroup {
			out.Skipped += len(slots) - MaxFormSlotsPerGroup
			slots = slots[:MaxFormSlotsPerGroup:MaxFormSlotsPerGroup]
		}
		out.Channels[name] = slots
	}
	return out, nil
}

// formGroupOrder 是解析分组的先后：first 里有的先，别的按名字排。
func formGroupOrder(groups map[string]json.RawMessage, first []string) []string {
	names := make([]string, 0, len(groups))
	for name := range groups {
		if !slices.Contains(first, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var head []string
	for _, name := range first {
		if _, ok := groups[name]; ok {
			head = append(head, name)
		}
	}
	return append(head, names...)
}

// formOptionGroupsFirst 是选项先解析的分组：主类别 2（add-ons）、推荐标签的两组。
var formOptionGroupsFirst = []string{"2", "1"}

// parseFormOptions 解析资料表单的选项（见 FormConfig 的字段说明），写进 out。
func parseFormOptions(data json.RawMessage, out *FormConfig) {
	var d struct {
		SubType       json.RawMessage `json:"sub_type"`
		Tag           json.RawMessage `json:"tag"`
		ModSecondType json.RawMessage `json:"mod_second_type"`
		LabelType     json.RawMessage `json:"label_type"`
		ItemTagLimit  flex            `json:"item_tag_limit"`
		ModVersion    json.RawMessage `json:"mod_version"`
		PriceType     json.RawMessage `json:"price_type"`
	}
	out.SubTypes, out.ModSecondTypes, out.LabelTypes = map[string][]FormOption{}, map[string][]FormOption{}, map[string][]FormOption{}
	out.ModVersions, out.PriceTypes = []string{}, []FormPriceType{}
	if json.Unmarshal(data, &d) != nil {
		return
	}
	var sub struct {
		PE json.RawMessage `json:"pe"`
		PC json.RawMessage `json:"pc"`
	}
	out.PCSubTypes, out.PCTags = map[string][]FormOption{}, []FormOption{}
	if isJSONObject(d.SubType) && json.Unmarshal(d.SubType, &sub) == nil {
		out.SubTypes = parseOptionGroups(sub.PE, &out.OptionsSkipped)
		out.PCSubTypes = parseOptionGroups(sub.PC, &out.OptionsSkipped)
	}
	var tag struct {
		Comp json.RawMessage `json:"comp"`
	}
	if isJSONObject(d.Tag) && json.Unmarshal(d.Tag, &tag) == nil && jsonKind(tag.Comp) == kindArray {
		var list []json.RawMessage
		_ = json.Unmarshal(tag.Comp, &list)
		seen := map[int]bool{}
		for _, raw := range list {
			var w struct {
				ID    flex `json:"id"`
				Title flex `json:"title"`
			}
			n, ok := int64(0), false
			if isJSONObject(raw) && json.Unmarshal(raw, &w) == nil {
				n, ok = w.ID.integer()
			}
			if !ok || n < 0 || n > MaxFormOptionID || seen[int(n)] || len(out.PCTags) >= MaxFormPCTags {
				out.OptionsSkipped++
				continue
			}
			seen[int(n)] = true
			title, _ := w.Title.scalar()
			out.PCTags = append(out.PCTags, FormOption{ID: int(n), Title: slotTitle(title)})
		}
	}
	out.ModSecondTypes = parseOptionGroups(d.ModSecondType, &out.OptionsSkipped)
	out.LabelTypes = parseOptionGroups(d.LabelType, &out.OptionsSkipped)
	if n, ok := d.ItemTagLimit.integer(); ok && n > 0 && n <= MaxFormOptionsPerGroup {
		out.ItemTagLimit = int(n)
	}
	var versions []json.RawMessage
	if jsonKind(d.ModVersion) == kindArray && json.Unmarshal(d.ModVersion, &versions) == nil {
		seen := map[string]bool{}
		for _, raw := range versions {
			var v string
			if json.Unmarshal(raw, &v) != nil || len(out.ModVersions) >= MaxFormModVersions || !plainOption(v, MaxFormModVersionRunes) ||
				seen[v] {
				out.OptionsSkipped++
				continue
			}
			seen[v] = true
			out.ModVersions = append(out.ModVersions, v)
		}
	}
	var prices []json.RawMessage
	if jsonKind(d.PriceType) == kindArray && json.Unmarshal(d.PriceType, &prices) == nil {
		seen := map[string]bool{}
		for _, raw := range prices {
			var w struct {
				ID    flex `json:"id"`
				Title flex `json:"title"`
			}
			if !isJSONObject(raw) || json.Unmarshal(raw, &w) != nil || w.ID.kind != flexString ||
				!plainOption(w.ID.text, MaxFormModVersionRunes) || seen[w.ID.text] || len(out.PriceTypes) >= MaxFormPriceTypes {
				out.OptionsSkipped++
				continue
			}
			seen[w.ID.text] = true
			title, _ := w.Title.scalar()
			out.PriceTypes = append(out.PriceTypes, FormPriceType{ID: w.ID.text, Title: slotTitle(title)})
		}
	}
}

// parseOptionGroups 解析 {组: [{id, title, vip_only?}, …]}：不是对象时为空；组超过 MaxFormGroups 个的不解析（"2"、"1" 先），
// 值不是数组的组跳过；一组里不是对象、编号不在 0–MaxFormOptionID、编号重复（留第一个）的项跳过，超过
// MaxFormOptionsPerGroup 个的不要（按原样的先后留前面的），都计入 skipped。
func parseOptionGroups(raw json.RawMessage, skipped *int) map[string][]FormOption {
	out := map[string][]FormOption{}
	var groups map[string]json.RawMessage
	if !isJSONObject(raw) || json.Unmarshal(raw, &groups) != nil {
		return out
	}
	for i, name := range formGroupOrder(groups, formOptionGroupsFirst) {
		var list []json.RawMessage
		if i >= MaxFormGroups || jsonKind(groups[name]) != kindArray || json.Unmarshal(groups[name], &list) != nil {
			*skipped++
			continue
		}
		items := []FormOption{}
		seen := map[int]bool{}
		for _, e := range list {
			var w struct {
				ID      flex `json:"id"`
				Title   flex `json:"title"`
				VIPOnly flex `json:"vip_only"`
			}
			if !isJSONObject(e) || json.Unmarshal(e, &w) != nil {
				*skipped++
				continue
			}
			id, ok := w.ID.integer()
			if !ok || id < 0 || id > MaxFormOptionID || seen[int(id)] || len(items) >= MaxFormOptionsPerGroup {
				*skipped++
				continue
			}
			seen[int(id)] = true
			title, _ := w.Title.scalar()
			items = append(items, FormOption{ID: int(id), Title: slotTitle(title), VIPOnly: w.VIPOnly.truthy()})
		}
		out[name] = items
	}
	return out
}

// plainOption：一个当作选项值的字符串——1–maxRunes 个字，没有空白和控制字符。
func plainOption(s string, maxRunes int) bool {
	if s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > maxRunes {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return r <= 0x20 || r == 0x7f || unicode.IsSpace(r) || unicode.IsControl(r) })
}

type wireFormSlot struct {
	ID       flex `json:"id"`
	Title    flex `json:"title"`
	Width    flex `json:"width"`
	Height   flex `json:"height"`
	Version  flex `json:"version"`
	VIPOnly  flex `json:"vip_only"`
	Required flex `json:"required"`
}

func parseFormSlot(raw json.RawMessage) (FormSlot, bool) {
	var w wireFormSlot
	if !isJSONObject(raw) || json.Unmarshal(raw, &w) != nil {
		return FormSlot{}, false
	}
	id, ok := w.ID.integer()
	if !ok || id < 0 || id > MaxFormSlotID {
		return FormSlot{}, false
	}
	width, wok := w.Width.integer()
	height, hok := w.Height.integer()
	if !wok || !hok || width < 1 || height < 1 || width > MaxFormSlotSide || height > MaxFormSlotSide {
		return FormSlot{}, false
	}
	title, _ := w.Title.scalar()
	version, _ := w.Version.integer()
	if version < 0 || version > 1<<31-1 {
		version = 0
	}
	return FormSlot{ID: int(id), Title: slotTitle(title), Width: int(width), Height: int(height), Version: int(version),
		VIPOnly: w.VIPOnly.truthy(), Required: w.Required.truthy()}, true
}

// slotTitle 整理图位名字：控制字符换成空格、去掉首尾空白，最多 MaxFormSlotTitle 个字（它会进详情和错误说明）。
func slotTitle(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			return ' '
		}
		return r
	}, s))
	if utf8.RuneCountInString(s) > MaxFormSlotTitle {
		s = strings.TrimSpace(string([]rune(s)[:MaxFormSlotTitle]))
	}
	return s
}
