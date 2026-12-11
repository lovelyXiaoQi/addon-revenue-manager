package qqbot

import (
	"bytes"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Field 是 JSON 里的一个位置：路径、类型和长度（字符串是字数，数组是元素数，对象是键数）。
// 只有结构，不含取值；外部给的键名只保留 ASCII 标识符，别的写成 ?。
type Field struct {
	Path string
	Type string // string / int / number / bool / null / object / array
	Len  int
}

const (
	maxFieldDepth = 6
	maxFields     = 200
)

// Fields 列出 raw 的结构（按路径排序；数组的元素合在 path[] 下面）。解不开时返回一项 Type 为 invalid。
func Fields(raw json.RawMessage) []Field {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return []Field{{Path: ".", Type: "invalid"}}
	}
	seen := map[string]int{}
	var out []Field
	var walk func(path string, v any, depth int)
	walk = func(path string, v any, depth int) {
		if len(out) >= maxFields {
			return
		}
		f := Field{Path: path, Type: valueType(v)}
		switch x := v.(type) {
		case string:
			f.Len = utf8.RuneCountInString(x)
		case []any:
			f.Len = len(x)
		case map[string]any:
			f.Len = len(x)
		}
		key := f.Path + "\x00" + f.Type
		if i, ok := seen[key]; ok {
			out[i].Len = max(out[i].Len, f.Len)
		} else {
			seen[key] = len(out)
			out = append(out, f)
		}
		if depth >= maxFieldDepth {
			return
		}
		switch x := v.(type) {
		case []any:
			for _, e := range x {
				walk(path+"[]", e, depth+1)
			}
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				walk(joinPath(path, safeKey(k)), x[k], depth+1)
			}
		}
	}
	walk(".", v, 0)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func joinPath(path, key string) string {
	if path == "." {
		return key
	}
	return path + "." + key
}

func safeKey(k string) string {
	if validKey(k) {
		return k
	}
	return "?"
}

func valueType(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return "bool"
	case string:
		return "string"
	case json.Number:
		if strings.ContainsAny(string(x), ".eE") {
			return "number"
		}
		return "int"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "?"
}

// shapeOf 是控制帧 d 的形态：只有顶层类型和元素、键的个数（不写键名——键名是对方给的文字）。缺失时为空。
func shapeOf(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return "invalid"
	}
	switch x := v.(type) {
	case []any:
		return "array(" + strconv.Itoa(len(x)) + ")"
	case map[string]any:
		return "object(" + strconv.Itoa(len(x)) + " 个键)"
	}
	return valueType(v)
}

// FormatFields 把结构写成一行：路径:类型，用逗号隔开（不含长度）。
func FormatFields(fs []Field) string {
	parts := make([]string, 0, len(fs))
	for _, f := range fs {
		parts = append(parts, f.Path+":"+f.Type)
	}
	return strings.Join(parts, ", ")
}
