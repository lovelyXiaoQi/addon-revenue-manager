package main

import (
	"testing"

	"arris/internal/notify"
	"arris/internal/works"
)

// b110：挂到主包之后的两种通知带上挂的那件作品所在的组件和那次操作（链接到组件的发布标签、那次操作）。
func TestDLCItemsCarryLinkFields(t *testing.T) {
	a := slavesMissingItem(works.SlavesMissing{OperationID: 12, AccountID: 1, ComponentID: 7, ItemID: "4600000000000000001", MasterItemID: "4600000000000000050",
		Missing: []works.SlaveEntry{{ItemID: "4600000000000000061", ItemName: "副包", InList: true, Status: "online"}}})
	b := relatedChangedItem(works.RelatedChanged{OperationID: 13, AccountID: 1, ComponentID: 7, ItemID: "4600000000000000001",
		Changed: []works.RelatedChange{{ItemID: "4600000000000000050", Key: "status", Before: "online", After: "reviewing"}}})
	if a.ComponentID != 7 || a.OperationID != 12 || a.OpKind != works.KindAttachMaster || b.ComponentID != 7 || b.OperationID != 13 {
		t.Fatalf("%+v %+v", a, b)
	}
	if l := notify.Render(notify.Notification{Kind: notify.KindDLCSlavesMissing, Items: []notify.Item{a}}, "https://x").Link; l != "https://x/components/7?tab=release#work-op-12" {
		t.Fatalf("链接：%s", l)
	}
}
