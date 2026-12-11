package netease

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// ───────────────────────── 有序 JSON 对象 ─────────────────────────

// field 是有序 JSON 对象里的一项。
type field struct {
	key   string
	value any
}

// object 是按字段顺序编码的 JSON 对象。
//
// 网易登录页按固定顺序拼参数，服务端在不在意顺序无从得知，照抄最稳；
// 而 Go 的 map 编码时会按键排序，所以自己拼。
type object []field

// MarshalJSON 输出紧凑、不转义 HTML 字符和非 ASCII 字符的 JSON，与登录页
// 发的一致（相当于 Python 的 json.dumps(..., separators=(",", ":"), ensure_ascii=False)）。
//
// 注意：不要用 json.Marshal 编码 object——它会对 MarshalJSON 的输出再做一次 HTML 转义。
func (o object) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	if err := o.encode(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (o object) encode(buf *bytes.Buffer) error {
	buf.WriteByte('{')
	for i, f := range o {
		if i > 0 {
			buf.WriteByte(',')
		}
		if err := encodeValue(buf, f.key); err != nil {
			return err
		}
		buf.WriteByte(':')
		if err := encodeValue(buf, f.value); err != nil {
			return err
		}
	}
	buf.WriteByte('}')
	return nil
}

func encodeValue(buf *bytes.Buffer, v any) error {
	if o, ok := v.(object); ok {
		return o.encode(buf)
	}
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	buf.Truncate(buf.Len() - 1) // Encode 会在末尾多写一个换行
	return nil
}

// with 返回把 key 设成 value 的对象：已有同名字段时原位替换，否则追加在末尾。
func (o object) with(key string, value any) object {
	for i := range o {
		if o[i].key == key {
			o[i].value = value
			return o
		}
	}
	return append(o, field{key, value})
}

func (o object) has(key string) bool {
	for _, f := range o {
		if f.key == key {
			return true
		}
	}
	return false
}

// ───────────────────────── “字符串或数字” ─────────────────────────

type flexKind uint8

const (
	flexMissing flexKind = iota // 回复里没有这个字段
	flexNull
	flexString
	flexNumber
	flexBool
	flexOther // 对象或数组
)

// flex 是网易回复里“可能是字符串、也可能是数字”的标量字段（ret 有时是 "201"、有时是 201）。
//
// 数字保留原文，不经过 float64：作品 ID 是 19 位数字，超过 2^53，转成 float64 会丢精度。
// 字段缺失和值为 null 分得开：有的字段“缺了整批失败、null 则照常”，解码时要照此判断。
type flex struct {
	kind flexKind
	text string // 字符串的内容；数字、布尔值的原文
}

func (f *flex) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return errors.New("netease: 空的 JSON 值")
	}
	switch b[0] {
	case 'n':
		*f = flex{kind: flexNull}
	case '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flex{kind: flexString, text: s}
	case 't', 'f':
		*f = flex{kind: flexBool, text: string(b)}
	case '{', '[':
		*f = flex{kind: flexOther}
	default:
		*f = flex{kind: flexNumber, text: string(b)}
	}
	return nil
}

// present 报告字段是否出现在回复里（值为 null 也算出现）。
func (f flex) present() bool { return f.kind != flexMissing }

// str 返回字符串的内容或数字、布尔值的原文；缺失、null、对象和数组都返回空串。
func (f flex) str() string {
	switch f.kind {
	case flexString, flexNumber, flexBool:
		return f.text
	}
	return ""
}

// integer 把字符串或数字解析成整数；小数部分全是 0 的（如 "5.0"）也算整数，
// 其他小数、科学计数法、超出 int64 的都算失败。
func (f flex) integer() (int64, bool) {
	if f.kind != flexString && f.kind != flexNumber {
		return 0, false
	}
	return parseInteger(f.text)
}

// intOr0 是宽松版：解析不了就当 0（只用于展示信息和 ret 这类“没有就是 0”的字段）。
func (f flex) intOr0() int64 {
	n, _ := f.integer()
	return n
}

// scalar 取一个文字字段：字符串原样，数字取原文；缺失和 null 是空串。真假值、对象、数组说明回复的格式和
// 我们以为的不一样，ok 为假（调用方报错，而不是把它当成空的）。
func (f flex) scalar() (text string, ok bool) {
	switch f.kind {
	case flexMissing, flexNull:
		return "", true
	case flexString, flexNumber:
		return f.text, true
	}
	return "", false
}

// boolean 取一个真假值字段：true/false，或者写成 "true"/"false"、1/0、"1"/"0"（mcdev_income 也这样认）。
// 缺失和 null 算假；别的写法 ok 为假。
func (f flex) boolean() (value, ok bool) {
	switch f.kind {
	case flexMissing, flexNull:
		return false, true
	case flexBool:
		return f.text == "true", true
	case flexNumber, flexString:
		switch strings.ToLower(strings.TrimSpace(f.text)) {
		case "true", "1":
			return true, true
		case "false", "0":
			return false, true
		}
	}
	return false, false
}

// optionalCount 取一个可以不给的非负整数（count 之类）：缺失和 null 时 has 为假；给了却不是非负整数时 ok 为假。
func (f flex) optionalCount() (n int64, has, ok bool) {
	if f.kind == flexMissing || f.kind == flexNull {
		return 0, false, true
	}
	n, isInt := f.integer()
	if !isInt || n < 0 {
		return 0, false, false
	}
	return n, true, true
}

// truthy 按网页脚本的习惯判断真假：true、非 0 的数、"true"/"1"/"yes"。
func (f flex) truthy() bool {
	switch f.kind {
	case flexBool:
		return f.text == "true"
	case flexNumber:
		n, ok := parseInteger(f.text)
		if ok {
			return n != 0
		}
		v, err := strconv.ParseFloat(f.text, 64)
		return err == nil && v != 0
	case flexString:
		switch strings.ToLower(strings.TrimSpace(f.text)) {
		case "true", "1", "yes":
			return true
		}
	}
	return false
}

func parseInteger(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, true
	}
	if i := strings.IndexByte(s, '.'); i > 0 && i < len(s)-1 && strings.Trim(s[i+1:], "0") == "" {
		if n, err := strconv.ParseInt(s[:i], 10, 64); err == nil {
			return n, true
		}
	}
	return 0, false
}

// isJSONObject 报告 b 是不是以 { 开头的 JSON（只看第一个非空白字符，完整性交给解码）。
func isJSONObject(b []byte) bool {
	b = bytes.TrimSpace(b)
	return len(b) > 0 && b[0] == '{'
}

// isJSONNull 报告一个原样保留的字段是缺失还是 null。
func isJSONNull(b json.RawMessage) bool {
	b = bytes.TrimSpace(b)
	return len(b) == 0 || string(b) == "null"
}

// truncateRunes 按字符（不是字节）截断，用于把网易给的文字放进错误信息。
func truncateRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}
