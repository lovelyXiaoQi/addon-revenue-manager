package catalog

import (
	"context"
	"testing"
	"time"
)

// 完整的作品列表（MirrorListings）记下"最近一次拿到完整列表"的时刻，按账号、平台各记各的，只往后走（时钟回拨不倒退）；
// 不完整的（MirrorPartial）不记。计算分成前按它判断结算期结束之后拿到过没有（ledger）。
func TestCompleteListTimes(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	a := addAccount(t, conn, "账号 1")
	b := addAccount(t, conn, "账号 2")
	now := time.Unix(1_800_000_000, 0)
	s.Now = func() time.Time { return now }
	items := []RemoteItem{{ItemID: "4600000000000000001", Name: "甲", Status: "online"}}

	if _, err := s.MirrorPartial(ctx, a, PlatformPE, items); err != nil {
		t.Fatal(err)
	}
	got, err := CompleteListTimes(ctx, conn)
	if err != nil || len(got) != 0 {
		t.Fatalf("不完整的列表不记：%v %v", got, err)
	}
	if _, err := s.MirrorListings(ctx, a, PlatformPE, items); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MirrorListings(ctx, b, PlatformPC, nil); err != nil { // 空的完整列表也是完整的
		t.Fatal(err)
	}
	now = now.Add(-time.Hour) // 时钟回拨
	if _, err := s.MirrorListings(ctx, a, PlatformPE, items); err != nil {
		t.Fatal(err)
	}
	got, err = CompleteListTimes(ctx, conn)
	if err != nil || len(got) != 2 || got[AccountPlatform{a, PlatformPE}] != 1_800_000_000 ||
		got[AccountPlatform{b, PlatformPC}] != 1_800_000_000 || got[AccountPlatform{a, PlatformPC}] != 0 {
		t.Fatalf("%v %v", got, err)
	}
	now = now.Add(2 * time.Hour)
	if _, err := s.MirrorListings(ctx, a, PlatformPE, items); err != nil {
		t.Fatal(err)
	}
	if got, _ = CompleteListTimes(ctx, conn); got[AccountPlatform{a, PlatformPE}] != 1_800_003_600 {
		t.Fatalf("%v", got)
	}
}
