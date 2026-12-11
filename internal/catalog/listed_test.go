package catalog

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"arris/internal/bjtime"
)

// cp 由码点拼出字符串（源文件里不直接写看不见的空白字符）。
func cp(codes ...rune) string { return string(codes) }

// 从未上架、免费的 Go 判断和 SQL 表达式逐个值对照：同一份数据两边说的必须一样（NULL 在 Go 这边是空串，同 listingColumns）。
func TestNeverListedAndFreeMatchSQL(t *testing.T) {
	_, conn := newStore(t)
	ctx := context.Background()
	str := func(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }
	null := sql.NullString{}
	onlineTimes := []sql.NullString{null, str(""), str(" "), str(cp(9, 13, 10)), str(cp(0x3000)), str(cp(0xa0, 0x20, 0xfeff)),
		str(cp(0x2028, 0x205f)), str(cp(0x85)), str(cp(0x200b)), str("0"), str(" x "), str("2026-01-02 10:00:00"), str("1767225600")}
	statuses := []sql.NullString{null, str(""), str("online"), str("Online"), str(" online"), str("init"), str("reviewing"),
		str("accept"), str("offline"), str("appoint_online")}
	query := `SELECT ` + NeverListedSQL("l") + ` FROM (SELECT ? AS online_time, ? AS status, ? AS ever_listed) l`
	for _, ot := range onlineTimes {
		for _, st := range statuses {
			for _, ever := range []bool{false, true} {
				var got bool
				if err := conn.QueryRowContext(ctx, query, ot, st, ever).Scan(&got); err != nil {
					t.Fatal(err)
				}
				want := NeverListedWith(ever, st.String, ot.String)
				if listing := (Listing{EverListed: ever, Status: st.String, OnlineTime: ot.String}); got != want || listing.NeverListed() != want {
					t.Errorf("online_time %q（有值 %v）、status %q（有值 %v）、曾经上架 %v：SQL %v，Go %v", ot.String, ot.Valid, st.String,
						st.Valid, ever, got, want)
				}
				if ever && want {
					t.Errorf("曾经上架过的不能算从未上架：%q %q", ot.String, st.String)
				}
			}
		}
	}
	freeQuery := `SELECT ` + FreeSQL("x") + ` FROM (SELECT ? AS price_type) x`
	for _, pt := range []sql.NullString{null, str(""), str("free"), str("Free"), str(" free"), str("diamond"), str("free ")} {
		var got bool
		if err := conn.QueryRowContext(ctx, freeQuery, pt).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if want := Free(pt.String); got != want {
			t.Errorf("price_type %q（有值 %v）：SQL %v，Go %v", pt.String, pt.Valid, got, want)
		}
	}
}

// 规则本身：online_time 空（含全是空白）并且状态不是 online 才算从未上架；有一个平台上过架，组件就不算从未上架。
func TestNeverListedRule(t *testing.T) {
	cases := []struct {
		status, onlineTime string
		want               bool
	}{
		{"init", "", true},
		{"reviewing", "  " + cp(0x3000), true},
		{"accept", "", true},
		{"reject", "", true},
		{"self_test", "", true},
		{"", "", true},
		{"online", "", false},                       // 状态说已上架：上过架
		{"offline", "2026-01-02 10:00:00", false},   // 下架了，但上过架
		{"reviewing", "2026-01-02 10:00:00", false}, // 上过架的作品提交了更新
		{"ONLINE", "", true},                        // 状态原文区分大小写，同前端
		{"init", "0", false},                        // 不是空白：照规则算上过架（拿不准的不当成从未上架，见报告）
	}
	for _, c := range cases {
		if got := NeverListed(c.status, c.onlineTime); got != c.want {
			t.Errorf("NeverListed(%q, %q) = %v", c.status, c.onlineTime, got)
		}
		if got := (Listing{Status: c.status, OnlineTime: c.onlineTime}).NeverListed(); got != c.want {
			t.Errorf("Listing{%q, %q}.NeverListed() = %v", c.status, c.onlineTime, got)
		}
	}
	never := Listing{Status: "init"}
	listed := Listing{Status: "online", OnlineTime: "2026-01-02 10:00:00"}
	if (Component{}).NeverListed() {
		t.Error("一个平台都没有的组件不算从未上架")
	}
	if !(Component{Platforms: []Listing{never}}).NeverListed() || !(Component{Platforms: []Listing{never, never}}).NeverListed() {
		t.Error("每个平台都从未上架：组件从未上架")
	}
	if (Component{Platforms: []Listing{never, listed}}).NeverListed() {
		t.Error("有一个平台上过架：组件不算从未上架")
	}
	if !(Listing{PriceType: "free"}).Free() || (Listing{PriceType: "diamond"}).Free() || (Listing{}).Free() {
		t.Error("免费：price_type 是 free")
	}
}

// 读回来的组件、平台带着判断要用的字段：镜像进来的网易状态和上架时间原文。
func TestNeverListedFromMirror(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	acct := addAccount(t, conn, "账号 1")
	items := []RemoteItem{
		{ItemID: itemGear, Name: "齿轮工坊", Status: "online", PriceType: "diamond", OnlineTime: "2026-01-02 10:00:00"},
		{ItemID: itemLib, Name: "核心前置库", Status: "reviewing", PriceType: "free"},
	}
	if _, err := s.MirrorListings(ctx, acct, PlatformPE, items); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListComponents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range list {
		got[c.Name] = fmt.Sprintf("%v/%v/%v", c.NeverListed(), c.Platforms[0].NeverListed(), c.Platforms[0].Free())
	}
	if got["齿轮工坊"] != "false/false/false" || got["核心前置库"] != "true/true/true" {
		t.Fatalf("%v", got)
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM listings l WHERE ` + NeverListedSQL("l")).Scan(&n); err != nil || n != 1 {
		t.Fatalf("SQL 数出从未上架的 %d 个：%v", n, err)
	}
}

func TestSQLAliasMustBeIdentifier(t *testing.T) {
	for _, bad := range []string{"", "l.x", "l; DROP TABLE listings", "1l", "l "} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("别名 %q 应该 panic", bad)
				}
			}()
			NeverListedSQL(bad)
		}()
	}
}

// 上架时间原文换成北京日期：文字的按北京时间读（没写时区），数字的按秒、毫秒；认不出来的不给。
func TestOnlineDay(t *testing.T) {
	cases := []struct {
		raw  string
		want bjtime.Day // 空 = 认不出来
	}{
		{"2026-01-02 10:00:00", "2026-01-02"},
		{"2026-01-02 23:59:59", "2026-01-02"}, // 按北京时间读：不会因为服务器在 UTC 就挪到下一天
		{" 2026-01-02 00:00:00 ", "2026-01-02"},
		{"2026-01-02 10:00", "2026-01-02"},
		{"2026-01-02", "2026-01-02"},
		{"2026-01-02T10:00:00", "2026-01-02"},
		{"2026-01-01T20:00:00Z", "2026-01-02"},      // 写了 UTC：北京时间是次日 04:00
		{"2026-01-02T01:00:00+08:00", "2026-01-02"}, // 写了时区就按它
		{"1767225600", "2026-01-01"},                // 秒：2026-01-01 00:00 UTC = 北京 08:00
		{"1767196800", "2026-01-01"},                // 秒：北京 2026-01-01 00:00
		{"1767196799", "2025-12-31"},
		{"1767225600000", "2026-01-01"}, // 毫秒
		{"", ""},
		{cp(0x3000), ""},
		{"0", ""},
		{"176722560", ""},   // 9 位：不知道是什么
		{"17672256000", ""}, // 11 位
		{"1999-12-31 10:00:00", ""},
		{"2026/01/02 10:00:00", ""},
		{"2026-13-02", ""},
		{"明天", ""},
	}
	for _, c := range cases {
		got, ok := OnlineDay(c.raw)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("OnlineDay(%q) = %q, %v；期望 %q", c.raw, got, ok, c.want)
		}
	}
}
