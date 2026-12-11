package netease

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// 本文件是探测（Diagnose）用的 JSON 检查工具：只从网易的回复里取出类型、数量、枚举取值和格式，
// 原文（Cookie、买家 ID、订单号、作品名、昵称……）一律不出这个包。

// JSON 值的类型，报告里直接用这些中文。
const (
	kindString = "字符串"
	kindNumber = "数字"
	kindBool   = "真假值"
	kindNull   = "null"
	kindObject = "对象"
	kindArray  = "数组"
)

func jsonKind(raw json.RawMessage) string {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 {
		return ""
	}
	switch b[0] {
	case '"':
		return kindString
	case 't', 'f':
		return kindBool
	case 'n':
		return kindNull
	case '{':
		return kindObject
	case '[':
		return kindArray
	}
	return kindNumber
}

// ValueCount 是一个取值（或类型、格式）和它出现的次数。
type ValueCount struct {
	Value string
	Count int
}

// counter 按出现先后记下取值，输出时按次数从多到少排（次数相同的保持先后）。
type counter struct {
	n     map[string]int
	order []string
}

func (c *counter) add(v string) {
	if c.n == nil {
		c.n = map[string]int{}
	}
	if _, ok := c.n[v]; !ok {
		c.order = append(c.order, v)
	}
	c.n[v]++
}

func (c *counter) total() int {
	sum := 0
	for _, k := range c.n {
		sum += k
	}
	return sum
}

func (c *counter) list() []ValueCount {
	out := make([]ValueCount, 0, len(c.order))
	for _, v := range c.order {
		out = append(out, ValueCount{v, c.n[v]})
	}
	slices.SortStableFunc(out, func(a, b ValueCount) int { return b.Count - a.Count })
	return out
}

// maxEnumValues：一个字段的不同取值超过这么多，就不像枚举了，报告只给种数。
const maxEnumValues = 15

// enumList 是 counter.list 的报告版：取值太多时只留前 maxEnumValues 个，其余合成一项。
func (c *counter) enumList() []ValueCount {
	list := c.list()
	if len(list) <= maxEnumValues {
		return list
	}
	rest := 0
	for _, v := range list[maxEnumValues:] {
		rest += v.Count
	}
	return append(list[:maxEnumValues:maxEnumValues],
		ValueCount{fmt.Sprintf("（其余 %d 种取值，不像枚举，不列出）", len(list)-maxEnumValues), rest})
}

// FieldType 是回复里一个字段在各条记录里的 JSON 类型。
type FieldType struct {
	Name    string
	Kinds   []ValueCount // 类型（字符串、数字……）→ 条数
	Missing int          // 没有这个字段的条数
}

// oddFieldName 代替看着不像字段名的键（太长、全是数字、含编号或奇怪字符）：键本身可能就是 ID。
const oddFieldName = "（不像字段名的键）"

func safeFieldName(k string) string {
	if k == "" || len(k) > 48 {
		return oddFieldName
	}
	letters, run := false, 0
	for i := 0; i < len(k); i++ {
		b := k[i]
		switch {
		case '0' <= b && b <= '9':
			if run++; run >= 6 {
				return oddFieldName
			}
		case 'a' <= b && b <= 'z', 'A' <= b && b <= 'Z', b == '_':
			letters, run = true, 0
		default:
			return oddFieldName
		}
	}
	if !letters {
		return oddFieldName
	}
	return k
}

// surveyFields 统计一组 JSON 对象里每个字段的类型，按字段名排序。
func surveyFields(objs []map[string]json.RawMessage) []FieldType {
	kinds := map[string]*counter{}
	var names []string
	for _, o := range objs {
		keys := make([]string, 0, len(o))
		for k := range o {
			keys = append(keys, k)
		}
		slices.Sort(keys) // map 的遍历顺序不定；同一条里合并的怪键只按第一个算
		seen := map[string]bool{}
		for _, k := range keys {
			name := safeFieldName(k)
			if seen[name] {
				continue
			}
			seen[name] = true
			c := kinds[name]
			if c == nil {
				c = &counter{}
				kinds[name] = c
				names = append(names, name)
			}
			c.add(jsonKind(o[k]))
		}
	}
	slices.Sort(names)
	out := make([]FieldType, 0, len(names))
	for _, n := range names {
		c := kinds[n]
		out = append(out, FieldType{Name: n, Kinds: c.list(), Missing: len(objs) - c.total()})
	}
	return out
}

// fieldKinds 找出 surveyFields 结果里某个字段的类型分布。
func fieldKinds(fields []FieldType, name string) []ValueCount {
	for _, f := range fields {
		if f.Name == name {
			return f.Kinds
		}
	}
	return nil
}

// objectOf 解出一个 JSON 对象，字段原样保留。
func objectOf(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	if !isJSONObject(raw) {
		return nil, false
	}
	var o map[string]json.RawMessage
	if json.Unmarshal(raw, &o) != nil {
		return nil, false
	}
	return o, true
}

// objectsIn 解出一个 JSON 数组里的对象；不是数组时 ok 为假，不是对象的元素跳过（bad 记个数）。
func objectsIn(raw json.RawMessage) (objs []map[string]json.RawMessage, bad int, ok bool) {
	var list []json.RawMessage
	if isJSONNull(raw) || json.Unmarshal(raw, &list) != nil {
		return nil, 0, false
	}
	for _, item := range list {
		if o, isObj := objectOf(item); isObj {
			objs = append(objs, o)
		} else {
			bad++
		}
	}
	return objs, bad, true
}

func flexOf(raw json.RawMessage) flex {
	var f flex
	if len(bytes.TrimSpace(raw)) == 0 || json.Unmarshal(raw, &f) != nil {
		return flex{}
	}
	return f
}

// enumValue 把一个枚举性质的字段值写成报告里的样子：字符串带引号，数字、真假值原样，
// 另有 null、（缺失）。看着不像枚举的（太长、像编号、像邮箱）不显示原文。
func enumValue(raw json.RawMessage, present bool) string {
	if !present {
		return "（缺失）"
	}
	f := flexOf(raw)
	switch f.kind {
	case flexNull:
		return "null"
	case flexBool:
		return f.text
	case flexNumber:
		if !safeEnumText(f.text) {
			return "（不像枚举的数字，不显示）"
		}
		return f.text
	case flexString:
		if !safeEnumText(f.text) {
			return "（不像枚举的文字，不显示）"
		}
		return `"` + f.text + `"`
	case flexOther:
		return "（" + jsonKind(raw) + "）"
	}
	return "（无法解析）"
}

func safeEnumText(s string) bool {
	if utf8.RuneCountInString(s) > 24 {
		return false
	}
	run := 0
	for _, r := range s {
		if unicode.IsControl(r) || r == '@' || r == '<' || r == '>' {
			return false
		}
		if '0' <= r && r <= '9' {
			if run++; run >= 7 {
				return false
			}
		} else {
			run = 0
		}
	}
	return true
}

// isDigits 报告 s 是不是非空的纯数字。
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// maskItemID 只留作品 ID 的前 4 位和后 4 位。太短的、不是纯数字的整个不显示。
func maskItemID(id string) string {
	switch {
	case !isDigits(id):
		return "（格式不对的 ID）"
	case len(id) < 12:
		return fmt.Sprintf("（%d 位的 ID）", len(id))
	}
	return id[:4] + "…" + id[len(id)-4:]
}

// idSurvey 统计作品 ID 的写法：字符串还是数字、几位、前两位是什么。
type idSurvey struct {
	kinds, lengths, prefixes counter
	bad                      int // 缺失、为空或不是纯数字
}

// add 记下一条的 item_id，返回去掉空白后的 ID（不合格时为空串）。
func (s *idSurvey) add(raw json.RawMessage, present bool) string {
	if !present {
		s.kinds.add("（缺失）")
		s.bad++
		return ""
	}
	f := flexOf(raw)
	s.kinds.add(jsonKind(raw))
	id := strings.TrimSpace(f.str())
	if (f.kind != flexString && f.kind != flexNumber) || !isDigits(id) {
		s.bad++
		return ""
	}
	s.lengths.add(fmt.Sprintf("%d 位", len(id)))
	s.prefixes.add(id[:min(2, len(id))])
	return id
}

// timeShape 把 ship_time 这类时间写成格式：数字一律换成 #，只留分隔符和时区，
// 例如 "2026-11-04T00:01:39+08:00" → "####-##-##T##:##:##+08:00"。不报具体时间。
func timeShape(raw json.RawMessage, present bool) string {
	if !present {
		return "（缺失）"
	}
	f := flexOf(raw)
	switch f.kind {
	case flexNull:
		return "null"
	case flexNumber:
		digits := 0
		for i := 0; i < len(f.text); i++ {
			if '0' <= f.text[i] && f.text[i] <= '9' {
				digits++
			}
		}
		return fmt.Sprintf("数字（%d 位）", digits)
	case flexString:
	default:
		return "（" + jsonKind(raw) + "）"
	}
	s := f.text
	if s == "" {
		return `""`
	}
	if utf8.RuneCountInString(s) > 40 {
		return "（过长的文字）"
	}
	tz := ""
	if i := timeZoneSuffix(s); i >= 0 {
		s, tz = s[:i], s[i:]
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case '0' <= r && r <= '9':
			b.WriteByte('#')
		case strings.ContainsRune("-:./ T,", r):
			b.WriteRune(r)
		default:
			return "（含其他字符的文字）"
		}
	}
	return b.String() + tz
}

// timeZoneSuffix 找时间文字末尾的时区（Z、±hh、±hhmm、±hh:mm）的起点；没有返回 -1。
// 只在前面已经有时分（含冒号）时才算，免得把纯日期 "2026-11-04" 的 "-04" 当成时区。
func timeZoneSuffix(s string) int {
	if strings.HasSuffix(s, "Z") && strings.Contains(s, ":") {
		return len(s) - 1
	}
	for _, n := range []int{6, 5, 3} { // ±hh:mm、±hhmm、±hh
		if len(s) <= n {
			continue
		}
		i := len(s) - n
		tail := s[i:]
		if tail[0] != '+' && tail[0] != '-' {
			continue
		}
		body := strings.Replace(tail[1:], ":", "", 1)
		if !isDigits(body) || (n == 6 && tail[3] != ':') || (n != 6 && strings.Contains(tail, ":")) {
			continue
		}
		if strings.Contains(s[:i], ":") {
			return i
		}
	}
	return -1
}

// ───────────────────────── 安全网 ─────────────────────────

// secretSet 记下探测途中见过的敏感原文（Cookie 的值、昵称、作品名、买家 ID、订单号、票据……）。
// 报告本来就只由类型、数量、枚举取值组成；收尾时再用它把报告里所有文字过一遍，万一哪里漏了也替换掉。
// allowed 里是报告有意显示的取值（枚举、字段名），即使和某个敏感值碰巧相同也不替换。
type secretSet struct {
	vals    map[string]bool
	allowed map[string]bool
}

// add 记下一个敏感值。太短的不记：替换它们只会误伤报告里的普通文字，而且它们本来就不会被显示。
func (s *secretSet) add(v string) {
	v = strings.TrimSpace(v)
	if len(v) < 6 || utf8.RuneCountInString(v) < 4 {
		return
	}
	if s.vals == nil {
		s.vals = map[string]bool{}
	}
	s.vals[v] = true
}

func (s *secretSet) allow(v string) {
	if s.allowed == nil {
		s.allowed = map[string]bool{}
	}
	s.allowed[strings.Trim(v, `"`)] = true
	s.allowed[v] = true
}

// addLeaves 把一段 JSON 里所有字符串（numbers 为真时连同数字）的原文都记为敏感值，最多深入 6 层。
// 用于整段都可能含个人信息的回复（如账号信息）。
func (s *secretSet) addLeaves(raw json.RawMessage, numbers bool) {
	s.walk(raw, numbers, 0)
}

func (s *secretSet) walk(raw json.RawMessage, numbers bool, depth int) {
	if depth > 6 {
		return
	}
	switch jsonKind(raw) {
	case kindString:
		s.add(flexOf(raw).str())
	case kindNumber:
		if numbers {
			s.add(flexOf(raw).str())
		}
	case kindObject:
		o, _ := objectOf(raw)
		for _, v := range o {
			s.walk(v, numbers, depth+1)
		}
	case kindArray:
		var list []json.RawMessage
		if json.Unmarshal(raw, &list) == nil {
			for _, v := range list {
				s.walk(v, numbers, depth+1)
			}
		}
	}
}

// addField 把一个字段的原文（字符串或数字）记为敏感值。
func (s *secretSet) addField(o map[string]json.RawMessage, key string) {
	if raw, ok := o[key]; ok {
		switch jsonKind(raw) {
		case kindString, kindNumber:
			s.add(flexOf(raw).str())
		}
	}
}

// replacer 返回把敏感值替换成 *** 的 Replacer；没有要替换的时返回 nil。长的优先，免得被短的拆开。
func (s *secretSet) replacer() *strings.Replacer {
	var list []string
	for v := range s.vals {
		if !s.allowed[v] {
			list = append(list, v)
		}
	}
	if len(list) == 0 {
		return nil
	}
	slices.SortFunc(list, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	pairs := make([]string, 0, 2*len(list))
	for _, v := range list {
		pairs = append(pairs, v, "***")
	}
	return strings.NewReplacer(pairs...)
}

// scrubStrings 把 v（指针、结构体、切片）里所有导出的字符串过一遍 Replacer，返回改动了几处。
func scrubStrings(v reflect.Value, r *strings.Replacer) int {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return 0
		}
		return scrubStrings(v.Elem(), r)
	case reflect.Struct:
		n := 0
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				n += scrubStrings(v.Field(i), r)
			}
		}
		return n
	case reflect.Slice, reflect.Array:
		n := 0
		for i := range v.Len() {
			n += scrubStrings(v.Index(i), r)
		}
		return n
	case reflect.String:
		if !v.CanSet() {
			return 0
		}
		if s := r.Replace(v.String()); s != v.String() {
			v.SetString(s)
			return 1
		}
	}
	return 0
}
