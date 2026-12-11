package api

import (
	"bytes"
	"encoding/json"
	"reflect"

	"github.com/danielgtaylor/huma/v2"
)

// Nullable 是修改请求里"可以清空"的字段，能区分三种情况：
//
//   - 没传：Set 为假（不改）；
//   - 传了 null：Set 为真、Value 为 nil（清空，例如解绑成员）；
//   - 传了值：Set 为真、Value 指向它。
//
// 只用在请求体里，字段的 json 标签要带 omitempty（不传不算缺参数），T 用标量类型（整数、字符串、布尔）。
// 数组和不能清空的字段不需要它：用指针（*[]int64、*string），nil 就是没传；传 null 也当没传。
//
//	type body struct {
//		MemberID Nullable[int64] `json:"member_id,omitempty"`
//	}
type Nullable[T any] struct {
	Set   bool
	Value *T
}

// UnmarshalJSON 只在请求里有这个键时被调用（值为 null 时也会），所以调用了就说明"传了"。
func (n *Nullable[T]) UnmarshalJSON(data []byte) error {
	n.Set = true
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		n.Value = nil
		return nil
	}
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	n.Value = &v
	return nil
}

// MarshalJSON 输出值或 null（只为测试和日志方便；响应里不用这个类型）。
func (n Nullable[T]) MarshalJSON() ([]byte, error) {
	if n.Value == nil {
		return []byte("null"), nil
	}
	return json.Marshal(*n.Value)
}

// Schema 告诉 Huma（参数校验和 OpenAPI 文档）：这个字段是 T 或 null。
func (Nullable[T]) Schema(r huma.Registry) *huma.Schema {
	s := *r.Schema(reflect.TypeFor[T](), false, "")
	s.Nullable = true
	return &s
}
