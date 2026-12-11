package catalog

import (
	"context"
	"database/sql"
	"math/rand"
	"sync"
	"testing"
	"time"

	"arris/internal/bjtime"
)

// 上架的历史只信亲眼看见的；连续缺席按每个上架项自己记。

// 随机的状态、上架时间（含各种空白、NUL、全角字符）和"曾经上架过"：Go 和 SQL 的从未上架判断逐个值一样。
func TestNeverListedMatchesSQLOnRandomValues(t *testing.T) {
	_, conn := newStore(t)
	rng := rand.New(rand.NewSource(42))
	vals := []any{nil, "", "0", "\t\n" + cp(0x3000), cp(0xfeff), cp(0x85), "free", "online", "ONLINE", " offline", "1700000000",
		"2026-11-15 23:12:10", "\x00", " \x00 "}
	runes := []rune(blank + "online\x00" + cp(0x85) + "错")
	for range 40 {
		w := make([]rune, rng.Intn(8))
		for i := range w {
			w[i] = runes[rng.Intn(len(runes))]
		}
		vals = append(vals, string(w))
	}
	q := "SELECT " + NeverListedSQL("l") + " FROM (SELECT ? AS online_time, ? AS status, ? AS ever_listed) l"
	for _, v := range vals {
		for _, s := range vals {
			for _, ever := range []bool{false, true} {
				var got bool
				var ot, st sql.NullString
				ot.Scan(v)
				st.Scan(s)
				if err := conn.QueryRow(q, v, s, ever).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != NeverListedWith(ever, st.String, ot.String) {
					t.Fatalf("%q %q %v：SQL %v", ot.String, st.String, ever, got)
				}
			}
		}
	}
}

// 时区偏移超出 ±14 小时、不是整分钟的不认（Go 的解析会接受 -24:00，算出来的日子晚了两天，会把该拉的日子豁免掉）；
// 晚于今天的上架日不采信。（修之前 -24:00 得 2026-11-03。）
func TestOnlineDayRejectsBadOffsetsAndFuture(t *testing.T) {
	for raw, want := range map[string]bjtime.Day{
		"2026-11-01T23:00:00-24:00": "",
		"2026-11-01T23:00:00+15:00": "",
		"2026-11-01T23:00:00-14:00": "2026-11-02",
		"2026-11-01T23:00:00+14:00": "2026-11-01",
		"2026-11-01T23:00:00Z":      "2026-11-02",
	} {
		if got, ok := OnlineDay(raw); got != want || ok != (want != "") {
			t.Errorf("OnlineDay(%q) = %q, %v", raw, got, ok)
		}
	}
	if _, ok := OnlineDayAsOf("2099-12-01", "2026-12-08"); ok {
		t.Error("将来的上架日不该采信")
	}
	if got, ok := OnlineDayAsOf("2026-12-08 23:00:00", "2026-12-08"); !ok || got != "2026-12-08" {
		t.Errorf("今天的照常：%q %v", got, ok)
	}
}

// 见过一次上架（online 或有上架时间）就永久记着"曾经上架过"：网易之后把时间清空、改成下架，也不再算从未上架；
// 第一次见到就已经上架的不记"看见转变的那一天"。（修之前清空时间之后又算从未上架。）
func TestEverListedNeverReverts(t *testing.T) {
	s, conn := newStore(t)
	acct := addAccount(t, conn, "账号 1")
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "online", OnlineTime: "2026-01-01 10:00:00"})
	at(s, 1_800_000_600)
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "offline"})
	l := platformOf(t, componentByItem(t, s, acct, itemGear), PlatformPE)
	if !l.EverListed || l.NeverListed() || l.ListedSeenDay != "" {
		t.Fatalf("%+v", l)
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM listings l WHERE ` + NeverListedSQL("l")).Scan(&n); err != nil || n != 0 {
		t.Fatalf("SQL 也不算从未上架：%d %v", n, err)
	}
}

// 亲眼看见从"从未上架"变成上架：记下那一天（北京日期），只记第一次；之后下架、清空时间、再上架都不改它。
func TestListedSeenDayRecordsTheTransition(t *testing.T) {
	s, conn := newStore(t)
	acct := addAccount(t, conn, "账号 1")
	day := func(d string, hour int) {
		s.Now = func() time.Time { return bjtime.MustParse(d).Start().Add(time.Duration(hour) * time.Hour) }
	}
	day("2026-11-08", 10)
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "reviewing"})
	if l := platformOf(t, componentByItem(t, s, acct, itemGear), PlatformPE); !l.NeverListed() || l.ListedSeenDay != "" {
		t.Fatalf("还没上架：%+v", l)
	}
	day("2026-11-10", 1) // 北京时间凌晨 1 点：UTC 还是前一天
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "online", OnlineTime: "2026-11-09 20:00:00"})
	day("2026-11-20", 10)
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "offline"})
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "online", OnlineTime: "2026-11-20 09:00:00"})
	if l := platformOf(t, componentByItem(t, s, acct, itemGear), PlatformPE); l.NeverListed() || l.ListedSeenDay != "2026-11-10" {
		t.Fatalf("%+v", l)
	}
}

// 连续缺席按每个上架项自己数：同一秒来两次完整的空列表、时钟回拨，都按次数算；真的见到（不完整的列表里也算）就清零。
// （修之前按"上一次完整列表的时刻"比：同一秒的两次只算一次；回拨后一次缺席就记消失。）
func TestAbsencesAreCountedPerListing(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	acct := addAccount(t, conn, "账号 1")
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "online"})
	gear := func() Listing { return platformOf(t, componentByItem(t, s, acct, itemGear), PlatformPE) }

	// 同一秒、并发的两次完整空列表：第二次就记消失。
	var wg sync.WaitGroup
	results := make(chan MirrorResult, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := s.MirrorListings(ctx, acct, PlatformPE, nil)
			if err != nil {
				t.Error(err)
			}
			results <- r
		}()
	}
	wg.Wait()
	close(results)
	unseen, missing := 0, 0
	for r := range results {
		unseen += r.Unseen
		missing += r.Missing
	}
	// 同一秒两次（r15 F1）：第二次离第一次不到 10 分钟，不算第二次缺席——两次都只是"没看到"，不记消失。
	if unseen != 2 || missing != 0 || gear().MissingSince != nil {
		t.Fatalf("同一秒两次：%d %d %+v", unseen, missing, gear())
	}
	at(s, 1_800_000_000+int64(absenceGap/time.Second))
	if r, err := s.MirrorListings(ctx, acct, PlatformPE, nil); err != nil || r.Missing != 1 || gear().MissingSince == nil {
		t.Fatalf("隔 10 分钟再一次：%+v %v %+v", r, err, gear())
	}

	// 重新出现（不完整的列表里）：清零。时钟回拨一小时后再来一次完整的空列表：只算一次缺席。
	mirrorPartial := func(items ...RemoteItem) {
		t.Helper()
		if _, err := s.MirrorPartial(ctx, acct, PlatformPE, items); err != nil {
			t.Fatal(err)
		}
	}
	mirrorPartial(RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "online"})
	if l := gear(); l.MissingSince != nil || l.AbsentCount != 0 {
		t.Fatalf("见到了：%+v", l)
	}
	at(s, 1_800_000_000-3600)
	if r := mirror(t, s, acct, PlatformPE); r.Unseen != 1 || r.Missing != 0 {
		t.Fatalf("回拨后第一次缺席：%+v", r)
	}
	mirrorPartial(RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "online"})
	if r := mirror(t, s, acct, PlatformPE); r.Unseen != 1 || r.Missing != 0 {
		t.Fatalf("中间见到过，从头数：%+v", r)
	}
	at(s, 1_800_000_000+60)
	if r := mirror(t, s, acct, PlatformPE); r.Missing != 1 {
		t.Fatalf("连续第二次：%+v", r)
	}
	if l := gear(); l.MissingSince == nil || *l.MissingSince != 1_800_000_060 {
		t.Fatalf("消失时间记成这一次：%+v", l)
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM settings`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("不再写设置：%d %v", n, err)
	}
}
