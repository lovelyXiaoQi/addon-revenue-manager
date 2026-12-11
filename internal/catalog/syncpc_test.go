package catalog

import (
	"testing"
)

// 作品列表里的 sync_pc_flag、can_synchronize_pc 记在上架项上（0024，评审 r9 L3）：新建时写上；之后某一次没给（nil）不清掉
// 之前记下的；给了新值就换。
func TestListingSyncPCFlags(t *testing.T) {
	s, conn := newStore(t)
	acct := addAccount(t, conn, "账号")
	yes, no := true, false
	read := func() string {
		t.Helper()
		var out string
		if err := conn.QueryRow(`SELECT COALESCE(sync_pc_flag, -1) || ',' || COALESCE(can_sync_pc, -1) FROM listings
			WHERE account_id = ? AND platform = 'pe' AND item_id = ?`, acct, itemGear).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	ensure(t, s, acct, PlatformPE, itemGear, "齿轮工坊")
	if got := read(); got != "-1,-1" {
		t.Fatalf("没给过：%s", got)
	}
	ensureItem(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", SyncPC: &no, CanSyncPC: &yes})
	if got := read(); got != "0,1" {
		t.Fatalf("给了：%s", got)
	}
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
	if got := read(); got != "0,1" {
		t.Fatalf("这一次没给，应保留之前的：%s", got)
	}
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", SyncPC: &yes, CanSyncPC: &no})
	if got := read(); got != "1,0" {
		t.Fatalf("换成新值：%s", got)
	}
	ensureItem(t, s, acct, PlatformPC, RemoteItem{ItemID: itemGearPC, RelateItemID: itemGear, Name: "齿轮工坊", SyncPC: &yes})
	var pc string
	if err := conn.QueryRow(`SELECT COALESCE(sync_pc_flag, -1) || ',' || COALESCE(can_sync_pc, -1) FROM listings WHERE item_id = ?`,
		itemGearPC).Scan(&pc); err != nil || pc != "1,-1" {
		t.Fatalf("新建的电脑版：%s %v", pc, err)
	}
}
