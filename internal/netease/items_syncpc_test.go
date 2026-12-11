package netease

import (
	"context"
	"reflect"
	"testing"
)

// 作品列表的 sync_pc_flag、can_synchronize_pc（评审 r9 L3：详情里没有后者）：真假值的几种写法都认；没有、null、认不出的写法为 nil。
func TestListItemsSyncPCFlags(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("/items/categories/pe/", reply(`{"status":"ok","data":{"count":6,"item":[
		{"item_id":"4668510487232159001","item_name":"已同步","sync_pc_flag":true,"can_synchronize_pc":true},
		{"item_id":"4668510487232159002","item_name":"不让同步","sync_pc_flag":false,"can_synchronize_pc":false},
		{"item_id":"4668510487232159003","item_name":"数字","sync_pc_flag":1,"can_synchronize_pc":"0"},
		{"item_id":"4668510487232159004","item_name":"没有"},
		{"item_id":"4668510487232159005","item_name":"null","sync_pc_flag":null,"can_synchronize_pc":null},
		{"item_id":"4668510487232159006","item_name":"认不出","sync_pc_flag":"yes","can_synchronize_pc":{}}
	]}}`))
	items, err := listItems(c, context.Background(), loggedIn(t), PlatformPE)
	if err != nil {
		t.Fatal(err)
	}
	show := func(b *bool) string {
		switch {
		case b == nil:
			return "-"
		case *b:
			return "1"
		}
		return "0"
	}
	var got []string
	for _, it := range items {
		got = append(got, it.Name+":"+show(it.SyncPC)+show(it.CanSyncPC))
	}
	want := []string{"已同步:11", "不让同步:00", "数字:10", "没有:--", "null:--", "认不出:--"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}
