package catalog

import "testing"

// 作品列表里的 pri_type 记在上架项上（0026，b77）：新建时写上；某一次没给（nil）不清掉之前的；给了新值就换。
func TestListingPriType(t *testing.T) {
	s, conn := newStore(t)
	acct := addAccount(t, conn, "账号")
	two, nine := int64(2), int64(9)
	read := func() int64 {
		t.Helper()
		var n int64
		if err := conn.QueryRow(`SELECT COALESCE(pri_type, -1) FROM listings WHERE account_id = ? AND item_id = ?`, acct, itemGear).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ensureItem(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", PriType: &two})
	if read() != 2 {
		t.Fatal(read())
	}
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
	if read() != 2 {
		t.Fatal("这一次没给，应保留之前的")
	}
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", PriType: &nine})
	if read() != 9 {
		t.Fatal(read())
	}
}
