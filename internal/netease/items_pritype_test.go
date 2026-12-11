package netease

import (
	"context"
	"reflect"
	"testing"
)

// 作品列表的 pri_type（b77：前置组件、主包的候选按它挑）：非负整数照记（数字或数字字符串）；没有、null、负数、认不出的为 nil。
func TestListItemsPriType(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("/items/categories/pe/", reply(`{"status":"ok","data":{"count":5,"item":[
		{"item_id":"4668510487232159001","item_name":"组件","pri_type":2},
		{"item_id":"4668510487232159002","item_name":"前置","pri_type":"9"},
		{"item_id":"4668510487232159003","item_name":"没有"},
		{"item_id":"4668510487232159004","item_name":"null","pri_type":null},
		{"item_id":"4668510487232159005","item_name":"负数","pri_type":-1}
	]}}`))
	items, err := listItems(c, context.Background(), loggedIn(t), PlatformPE)
	if err != nil {
		t.Fatal(err)
	}
	var got []any
	for _, it := range items {
		if it.PriType == nil {
			got = append(got, nil)
		} else {
			got = append(got, *it.PriType)
		}
	}
	if want := []any{int64(2), int64(9), nil, nil, nil}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}
