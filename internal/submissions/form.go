package submissions

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"arris/internal/apperr"
)

// 资料（form）整份存成一个 JSON 对象，键沿用网易作品资料里的名字；不认识的键原样保留（以后加字段不用迁移）。保存时只查
// 平台认识的键的类型和形状（不对的 400，代号一键一个），值合不合规（在不在网易的选项里、定价对不对）在提交审批时查（Blockers）：
//
//   - item_name        作品名，字符串，去掉首尾空白，≤ MaxTitleRunes 个字，不能有控制字符；同步到 submissions.title；
//   - info             详情 HTML，保存时过滤（sanitize.go），过滤后 ≤ MaxInfoRunes 个字；提交审批时要有可见文字；
//   - update_summary   更新纪要，≤ MaxUpdateSummaryRunes 个字，不能有任何空白字符（网易客户端的规则：有空白就拒绝，不替人删）；
//   - review_note      提审时给网易的审核备注，≤ MaxReviewNoteRunes 个字（2.5 用）；
//   - pri_type         主类别，整数（新建手机版作品的草稿默认 2：add-ons）；sub_type 次类别、mod_second_type 模组类别，整数；
//   - mod_version      modAPI 版本，字符串（"2.7"）；
//   - label_type_list  推荐标签，整数数组，最多 MaxLabels 个；
//   - tags             模组标签，[{name, source}]，最多 MaxTags 个；name 1–MaxTagRunes 个字、没有空白和控制字符；source 由服务端
//     定（见 formEnv.tagSource），请求里带的只在没法判断时用；
//   - price_type       定价方式，字符串（free / diamond）；price 价格、price_rank 档位（定价设置里档位数组的下标），整数；
//   - discount         钻石定价的限时折扣，[{begin_at, end_at, discount, vip_discount}]，最多 MaxDiscountSegments 段（见
//     discount.go）；
//   - is_original      是否原创，真假值（为假时要授权证明，见 rules.go 的 proof）；
//   - sync_pc、pc_item_name、pc_sub_type、pc_tags、pc_brief、pc_info：同步生成电脑版（见 pc.go）；
//   - 别的键原样留着。
//
// 修改是按键合并：请求里带了的键换成新值，值为 null 的键删掉，没带的键不动。存进库的是规整过的 JSON（键按字典序、
// 没有多余的空白、整数写成十进制、标签写成 {"name","source"}），算摘要、比"改没改"用的就是这段文字。
//
// FormSchema 是这一版的格式：2 认上面全部的键；1 是只认前四个键的上一版——它的草稿照样能读能存（缺的键就是没填），存一次
// 就记成 2。
const FormSchema = 2

// 资料里平台认识的键（名字同网易作品资料）。
const (
	FieldItemName      = "item_name"
	FieldInfo          = "info"
	FieldUpdateSummary = "update_summary"
	FieldReviewNote    = "review_note"
	FieldPriType       = "pri_type"
	FieldSubType       = "sub_type"
	FieldModSecondType = "mod_second_type"
	FieldModVersion    = "mod_version"
	FieldLabels        = "label_type_list"
	FieldTags          = "tags"
	FieldPriceType     = "price_type"
	FieldPrice         = "price"
	FieldPriceRank     = "price_rank"
	FieldDiscount      = "discount"
	FieldIsOriginal    = "is_original"
)

// 资料里新键的形状上限。
const (
	MaxLabels       = 16      // label_type_list 最多几个
	MaxTags         = 20      // tags 最多几个
	MaxTagRunes     = 20      // 一个标签最多几个字
	maxFormID       = 999999  // 类别、模组类别、推荐标签的编号 0–999999
	maxModVersion   = 32      // mod_version 最多几个字
	maxPriceType    = 32      // price_type 最多几个字
	maxPrice        = 1 << 30 // price 0–2^30
	maxPriceRankAbs = 1000    // price_rank −1000–1000（参考实现里免费是 −4）
)

// Tag 是资料里的一个模组标签。
type Tag struct {
	Name   string `json:"name"`
	Source int64  `json:"source"`
}

// Form 是一份资料：键到 JSON 值的原文。
type Form map[string]json.RawMessage

func parseForm(text string) (Form, error) {
	f := Form{}
	if err := json.Unmarshal([]byte(text), &f); err != nil {
		return nil, err
	}
	if f == nil {
		f = Form{}
	}
	return f, nil
}

// encode 是存进库的写法：键按字典序（encoding/json 对 map 就是这样）、值压成紧凑的一行、不转义 <>&。
func (f Form) encode() (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if f == nil {
		f = Form{}
	}
	if err := enc.Encode(f); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func (f Form) clone() Form {
	out := make(Form, len(f))
	for k, v := range f {
		out[k] = v
	}
	return out
}

// str 取一个字符串键；没有、是 null、不是字符串时为空串。
func (f Form) str(key string) string {
	raw, ok := f[key]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// integer 取一个整数键；没有、不是整数时 ok 为假。
func (f Form) integer(key string) (int64, bool) {
	raw, ok := f[key]
	if !ok {
		return 0, false
	}
	return jsonInt(raw)
}

// ints 取一个整数数组键；没有、形状不对时 ok 为假。
func (f Form) ints(key string) ([]int64, bool) {
	raw, ok := f[key]
	if !ok {
		return nil, false
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return nil, false
	}
	out := make([]int64, 0, len(list))
	for _, v := range list {
		n, ok := jsonInt(v)
		if !ok {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// tags 取 tags；没有、形状不对时 ok 为假。
func (f Form) tags() ([]Tag, bool) {
	raw, ok := f[FieldTags]
	if !ok {
		return nil, false
	}
	var out []Tag
	if json.Unmarshal(raw, &out) != nil {
		return nil, false
	}
	return out, true
}

// setStr 写一个字符串键：不转义 <>&（详情是 HTML，存进库、给前端都是原样的好读）。
func (f Form) setStr(key, value string) { f[key] = encodeString(value) }

func encodeString(value string) json.RawMessage {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(value)
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// jsonInt 认一个 JSON 整数（不认小数、科学计数法、字符串）。
func jsonInt(raw json.RawMessage) (int64, bool) {
	s := string(bytes.TrimSpace(raw))
	if s == "" || strings.ContainsAny(s, ".eE\"") {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

// sameValue：两个键的值一样（都没有也算一样）。存进库的值都是规整过的写法，比原文就行。
func sameValue(a, b json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b))
}

func formDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// changeDigest 是"资料改没改"（no_change）比的摘要：只算平台认识的键（fieldLabels 里的；评审 L3：补一个不认识的键不算改了）。
// 存进库的值都是规整过的写法，按键排好的同一种编码，同样的资料摘要一样。
// 电脑版这一组的键在不适用的资料里（pcOff）也按不认识的算。
func changeDigest(f Form, platform string) string {
	off := pcOff(platform, f)
	known := Form{}
	for k, v := range f {
		if _, ok := fieldLabels[k]; ok && !(off && addonsKey(k)) {
			known[k] = v
		}
	}
	text, _ := known.encode()
	return formDigest(text)
}

func errForm(code, format string, args ...any) error {
	return apperr.BadRequest(code, fmt.Sprintf(format, args...))
}

// mergeForm 把 patch 合并进 cur（cur 不改，返回新的一份）：值为 null 的键删掉，别的换成新值。
func mergeForm(cur Form, patch map[string]json.RawMessage) Form {
	out := make(Form, len(cur)+len(patch))
	for k, v := range cur {
		out[k] = v
	}
	for k, v := range patch {
		if isNull(v) {
			delete(out, k)
			continue
		}
		out[k] = append(json.RawMessage(nil), v...)
	}
	return out
}

func isNull(v json.RawMessage) bool {
	return len(bytes.TrimSpace(v)) == 0 || string(bytes.TrimSpace(v)) == "null"
}

// formEnv 是规整资料时要的上下文。
type formEnv struct {
	images     map[int64]bool   // 这份提交现有的详情插图（info 里 arris-file: 的引用只认这些）
	baseImages map[string]bool  // 这份提交的网易现状正文里出现过的图片地址（info 里的外部地址只认这些，见 base.go）
	baseTags   map[string]int64 // 网易现状里的模组标签：名字 → source（原有的标签 source 照旧）
	tagTable   map[string]bool  // 网易的默认标签表；nil：还没读到
	platform   string           // 这份提交的平台（pe / pc）；空：不按平台区分（只有测试这么用）
	pcOff      bool             // normalizeForm 按 platform 和资料的主类别算的：电脑版这一组按不认识的键处理（pc.go 的 pcOff）
}

// tagSource 是一个标签的 source：网易现状里原有的照旧；新加的在默认标签表里的给 1、不在的给 0（真机上只见过 1，0 是不是
// "自定义"没有验证过，2.3 核实）；默认标签表还没读到时用请求里带的，没带给 0。
func (e formEnv) tagSource(name string, given *int64) int64 {
	if src, ok := e.baseTags[name]; ok {
		return src
	}
	if e.tagTable != nil {
		if e.tagTable[name] {
			return 1
		}
		return 0
	}
	if given != nil {
		return *given
	}
	return 0
}

// fieldLabels 是平台认识的键的中文说法（错误信息用）。
var fieldLabels = map[string]string{
	FieldItemName: "作品名", FieldInfo: "详情", FieldUpdateSummary: "更新纪要", FieldReviewNote: "审核备注", FieldPriType: "主类别",
	FieldSubType: "次类别", FieldModSecondType: "模组类别", FieldModVersion: "modAPI 版本", FieldLabels: "推荐标签",
	FieldTags: "模组标签", FieldPriceType: "定价方式", FieldPrice: "价格", FieldPriceRank: "定价档位", FieldDiscount: "折扣",
	FieldIsOriginal: "是否原创", FieldSyncPC: "同步生成电脑版", FieldPCItemName: "电脑版名称", FieldPCSubType: "电脑版次类别", FieldPCTags: "电脑版标签",
	FieldPCBrief: "电脑版简介", FieldPCInfo: "电脑版介绍", FieldDLCType: "主包 / 副包", FieldDLCMaster: "主包", FieldPrerequisites: "前置组件",
}

// normalizeKey 检查、规整一个平台认识的键（item_name、info 之外的；那两个要连带作品名、插图，在 normalizeForm 里），返回存进
// 库的写法。不认识的键原样返回。
func normalizeKey(key string, raw json.RawMessage, env formEnv) (json.RawMessage, error) {
	if env.pcOff && addonsKey(key) {
		return raw, nil
	}
	if v, ok, err := normalizeDLCKey(key, raw); ok {
		return v, err
	}
	if v, ok, err := normalizePCKey(key, raw); ok {
		return v, err
	}
	code := "bad_" + key
	label := fieldLabels[key]
	str := func(maxRunes int, noSpace bool) (json.RawMessage, error) {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil, errForm(code, "%s要是文字", label)
		}
		if hasControl(s) || (noSpace && strings.IndexFunc(s, unicode.IsSpace) >= 0) {
			return nil, errForm(code, "%s里不能有空白或控制字符", label)
		}
		if s == "" || utf8.RuneCountInString(s) > maxRunes {
			return nil, errForm(code, "%s要是 1–%d 个字", label, maxRunes)
		}
		return encodeString(s), nil
	}
	integer := func(lo, hi int64) (json.RawMessage, error) {
		n, ok := jsonInt(raw)
		if !ok || n < lo || n > hi {
			return nil, errForm(code, "%s要是整数（%d–%d）", label, lo, hi)
		}
		return json.RawMessage(strconv.FormatInt(n, 10)), nil
	}
	switch key {
	case FieldUpdateSummary:
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil, errForm(code, "%s要是文字", label)
		}
		if strings.IndexFunc(s, unicode.IsSpace) >= 0 {
			return nil, errForm(code, "更新纪要不能有空白字符（空格、换行、制表符）")
		}
		if hasControl(s) || hasBidi(s) {
			return nil, errForm(code, "更新纪要里不能有控制字符、双向文字格式符")
		}
		if utf8.RuneCountInString(s) > MaxUpdateSummaryRunes {
			return nil, errForm(code, "更新纪要不能超过 %d 个字", MaxUpdateSummaryRunes)
		}
		return encodeString(s), nil
	case FieldReviewNote:
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil, errForm(code, "%s要是文字", label)
		}
		if utf8.RuneCountInString(s) > MaxReviewNoteRunes {
			return nil, errForm(code, "审核备注不能超过 %d 个字", MaxReviewNoteRunes)
		}
		return encodeString(s), nil
	case FieldPriType, FieldSubType, FieldModSecondType:
		return integer(0, maxFormID)
	case FieldModVersion:
		return str(maxModVersion, true)
	case FieldPriceType:
		return str(maxPriceType, true)
	case FieldPrice:
		return integer(0, maxPrice)
	case FieldPriceRank:
		return integer(-maxPriceRankAbs, maxPriceRankAbs)
	case FieldDiscount:
		return normalizeDiscount(raw)
	case FieldIsOriginal:
		var b bool
		if json.Unmarshal(raw, &b) != nil {
			return nil, errForm(code, "%s要是真假值", label)
		}
		return json.RawMessage(strconv.FormatBool(b)), nil
	case FieldLabels:
		var list []json.RawMessage
		if json.Unmarshal(raw, &list) != nil || len(list) > MaxLabels {
			return nil, errForm(code, "推荐标签要是整数数组，最多 %d 个", MaxLabels)
		}
		parts := make([]string, 0, len(list))
		for _, v := range list {
			n, ok := jsonInt(v)
			if !ok || n < 0 || n > maxFormID {
				return nil, errForm(code, "推荐标签要是整数数组（每个 0–%d）", maxFormID)
			}
			parts = append(parts, strconv.FormatInt(n, 10))
		}
		return json.RawMessage("[" + strings.Join(parts, ",") + "]"), nil
	case FieldTags:
		var list []json.RawMessage
		if json.Unmarshal(raw, &list) != nil || len(list) > MaxTags {
			return nil, errForm(code, "模组标签要是 [{name, source}] 的数组，最多 %d 个", MaxTags)
		}
		out := make([]Tag, 0, len(list))
		for _, v := range list {
			var t struct {
				Name   *string         `json:"name"`
				Source json.RawMessage `json:"source"`
			}
			if !bytes.HasPrefix(bytes.TrimSpace(v), []byte("{")) || json.Unmarshal(v, &t) != nil || t.Name == nil {
				return nil, errForm(code, "模组标签的每一项要是 {name, source}")
			}
			name := *t.Name
			if name == "" || utf8.RuneCountInString(name) > MaxTagRunes || hasControl(name) || strings.IndexFunc(name, unicode.IsSpace) >= 0 {
				return nil, errForm(code, "模组标签要是 1–%d 个字，不能有空白和控制字符", MaxTagRunes)
			}
			var given *int64
			if len(t.Source) > 0 && !isNull(t.Source) {
				n, ok := jsonInt(t.Source)
				if !ok || n < -maxFormID || n > maxFormID {
					return nil, errForm(code, "模组标签的 source 要是整数")
				}
				given = &n
			}
			out = append(out, Tag{Name: name, Source: env.tagSource(name, given)})
		}
		b, _ := json.Marshal(out)
		return b, nil
	}
	return raw, nil
}

// normalizeForm 检查平台认识的键、过滤详情，返回规整后的资料、作品名和存进库的文字。
func normalizeForm(f Form, env formEnv) (Form, string, string, error) {
	out := make(Form, len(f))
	keys := make([]string, 0, len(f))
	for k, v := range f {
		if !utf8.ValidString(k) || k == "" || len(k) > 200 {
			return nil, "", "", errForm("bad_form", "资料里有不合规的键")
		}
		out[k] = v
		keys = append(keys, k)
	}
	sort.Strings(keys) // 错误先报哪个键：固定的先后
	env.pcOff = pcOff(env.platform, f)
	var name string
	for _, k := range keys {
		raw := out[k]
		switch k {
		case FieldItemName:
			var s string
			if json.Unmarshal(raw, &s) != nil {
				return nil, "", "", errForm("bad_form", "作品名要是文字")
			}
			s = strings.TrimSpace(s)
			if hasControl(s) || hasBidi(s) {
				return nil, "", "", errForm("bad_item_name", "作品名里不能有控制字符、双向文字格式符")
			}
			if utf8.RuneCountInString(s) > MaxTitleRunes {
				return nil, "", "", errForm("bad_item_name", "作品名不能超过 %d 个字", MaxTitleRunes)
			}
			name = s
			out.setStr(FieldItemName, s)
		case FieldInfo, FieldPCInfo: // 电脑版介绍过同一个过滤器（插图同样只认这份提交的详情插图、网易现状里原有的图）
			if k == FieldPCInfo && env.pcOff {
				continue // 不适用时按不认识的键原样保留（out 里已经有了）
			}
			label, code := "详情", "bad_info"
			if k == FieldPCInfo {
				label, code = "电脑版介绍", "bad_pc_info"
			}
			var s string
			if json.Unmarshal(raw, &s) != nil {
				return nil, "", "", errForm("bad_form", "%s要是文字", label)
			}
			res := sanitizeInfo(s, env.images, env.baseImages)
			if res.Invalid {
				return nil, "", "", errForm(code, "%s的 HTML 嵌套太深（超过 512 层）", label)
			}
			if utf8.RuneCountInString(res.HTML) > MaxInfoRunes {
				return nil, "", "", errForm(code, "%s不能超过 %d 个字（过滤后的 HTML）", label, MaxInfoRunes)
			}
			out.setStr(k, res.HTML)
		default:
			v, err := normalizeKey(k, raw, env)
			if err != nil {
				return nil, "", "", err
			}
			out[k] = v
		}
	}
	stored, err := out.encode()
	if err != nil {
		return nil, "", "", errForm("bad_form", "资料不是合规的 JSON")
	}
	if len(stored) > MaxFormBytes {
		return nil, "", "", apperr.New(http.StatusRequestEntityTooLarge, "form_too_large",
			fmt.Sprintf("资料太大（%d KiB 以内）", MaxFormBytes>>10))
	}
	return out, name, stored, nil
}

// hasControl：有控制字符（换行、制表也算）。
func hasControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || r == utf8.RuneError }) >= 0
}

// hasBidi：有双向文字的嵌入、覆盖、隔离格式符（U+202A–202E、U+2066–2069）——显示出来的字序会和实际的不一样（评审 r9 提示）。
// 名称、简介、更新纪要不收。
func hasBidi(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 }) >= 0
}

// normalizeNewlines 把 \r\n、\r 换成 \n（纯文本键；Windows 上的文本、粘贴进来的）。
func normalizeNewlines(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// infoVisible：资料里的详情有可见文字（插图不算，过滤时认不认插图不影响结果）。
func infoVisible(f Form) bool {
	return sanitizeInfo(f.str(FieldInfo), nil, nil).Visible
}

// stripImage 从详情、电脑版介绍里去掉对文件 id 的引用（删详情插图时；同一个事务，评审 r9 L4）；remaining 是删完还在的详情
// 插图，baseImages 同 formEnv，pcOff 时电脑版介绍按不认识的键不动。返回改过的资料和存进库的文字，没有引用时 changed 为假。
func stripImage(f Form, remaining map[int64]bool, baseImages map[string]bool, pcOff bool) (Form, string, bool, error) {
	keys := []string{FieldInfo, FieldPCInfo}
	if pcOff {
		keys = keys[:1]
	}
	var out Form
	for _, k := range keys {
		info := f.str(k)
		if info == "" {
			continue
		}
		res := sanitizeInfo(info, remaining, baseImages)
		if res.Invalid || res.HTML == info {
			continue
		}
		if out == nil {
			out = f.clone()
		}
		out.setStr(k, res.HTML)
	}
	if out == nil {
		return f, "", false, nil
	}
	text, err := out.encode()
	if err != nil {
		return nil, "", false, err
	}
	return out, text, true, nil
}
