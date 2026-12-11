package catalog

import (
	"context"
	"strings"
	"testing"
)

// 提审时间（apply_review_time）：镜像时原文写进去、带出来；网易这一次没给（空串）时保留之前记下的；超过 64 个字节的当作没给。
func TestMirrorApplyReviewTime(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	acct := addAccount(t, conn, "账号 1")
	const a, b = "2026-12-08T18:12:47.203000+00:00", "2026-12-09T03:00:00.000001+00:00"
	get := func() string {
		t.Helper()
		list, err := s.ListComponents(ctx)
		if err != nil || len(list) != 1 || len(list[0].Platforms) != 1 {
			t.Fatalf("%+v %v", list, err)
		}
		l, err := s.GetListing(ctx, list[0].Platforms[0].ID)
		if err != nil || l.ApplyReviewTime != list[0].Platforms[0].ApplyReviewTime {
			t.Fatalf("两处带出来的不一样：%+v %v", l, err)
		}
		return l.ApplyReviewTime
	}
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "reject"})
	if got := get(); got != "" {
		t.Fatalf("第一次没给：%q", got)
	}
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "reject", ApplyReviewTime: a})
	if got := get(); got != a {
		t.Fatalf("%q", got)
	}
	for _, missing := range []string{"", "   ", strings.Repeat("9", 65)} {
		mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "reject", ApplyReviewTime: missing})
		if got := get(); got != a {
			t.Fatalf("没给（%q）时冲掉了记下的：%q", missing, got)
		}
	}
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "reject", ApplyReviewTime: b})
	if got := get(); got != b {
		t.Fatalf("%q", got)
	}
	// 新出现的作品第一次就带着提审时间
	mirror(t, s, acct, PlatformPC, RemoteItem{ItemID: itemPCOnly, Name: "只在电脑版", Status: "reviewing", ApplyReviewTime: a})
	var stored string
	if err := conn.QueryRow(`SELECT apply_review_time FROM listings WHERE item_id = ?`, itemPCOnly).Scan(&stored); err != nil || stored != a {
		t.Fatalf("%q %v", stored, err)
	}
}
