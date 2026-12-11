package catalog

import "testing"

// b97：listings.status_at 是平台亲眼看到状态变成现在这个的时刻——状态变了才换成那一次的时刻，不变不动（总览的"审核通过多久还没
// 上架"按它算）。r17 P1：第一次见到时不记（不知道是什么时候变成这个状态的），空着的状态不变也一直空着。
func TestListingStatusAt(t *testing.T) {
	s, conn := newStore(t)
	acct := addAccount(t, conn, "账号 1")
	statusAt := func() int64 {
		t.Helper()
		var v *int64
		if err := conn.QueryRow(`SELECT status_at FROM listings WHERE item_id = ?`, itemGear).Scan(&v); err != nil {
			t.Fatal(err)
		}
		if v == nil {
			return -1
		}
		return *v
	}
	at(s, 1000)
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "reviewing"})
	if v := statusAt(); v != -1 {
		t.Fatalf("第一次：%d", v)
	}
	at(s, 2000)
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "reviewing"})
	if v := statusAt(); v != -1 {
		t.Fatalf("没变：%d", v)
	}
	at(s, 3000)
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "accept"})
	if v := statusAt(); v != 3000 {
		t.Fatalf("变了：%d", v)
	}
	at(s, 4000)
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "accept"})
	if v := statusAt(); v != 3000 {
		t.Fatalf("又没变：%d", v)
	}
	// 升级前就有的行（status_at 空着）：状态不变就一直空着。
	if _, err := conn.Exec(`UPDATE listings SET status_at = NULL`); err != nil {
		t.Fatal(err)
	}
	at(s, 5000)
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "accept"})
	if v := statusAt(); v != -1 {
		t.Fatalf("空着的：%d", v)
	}
}

// b103：listings.appoint_online_time 照这一次读到的列表写（网易上实际的预约时刻），没有的、空的记成 NULL。
func TestListingAppointOnlineTime(t *testing.T) {
	s, conn := newStore(t)
	acct := addAccount(t, conn, "账号 1")
	appoint := func() string {
		t.Helper()
		var v *string
		if err := conn.QueryRow(`SELECT appoint_online_time FROM listings WHERE item_id = ?`, itemGear).Scan(&v); err != nil {
			t.Fatal(err)
		}
		if v == nil {
			return "-"
		}
		return *v
	}
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "accept", AppointOnlineTime: "2027-02-01 10:00:00"})
	if v := appoint(); v != "2027-02-01 10:00:00" {
		t.Fatalf("第一次：%s", v)
	}
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "accept", AppointOnlineTime: " 2027-02-02 10:00:00 "})
	if v := appoint(); v != "2027-02-02 10:00:00" {
		t.Fatalf("改了：%s", v)
	}
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "accept"})
	if v := appoint(); v != "-" {
		t.Fatalf("取消了：%s", v)
	}
}
