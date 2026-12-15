package api

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"

	"arris/internal/netease"
	"arris/internal/promotions"
)

// interleavedSource 是推广位页面读网易时的替身：第一次读进来后停住，等测试放行才返回（读到的是更旧的状态）；之后的读马上返回。
type interleavedSource struct {
	AccountService
	calls            atomic.Int32
	entered, release chan struct{}
}

func (s *interleavedSource) ReadPromotions(_ context.Context, _ int64) (*promotions.Snapshot, error) {
	id := "app-new"
	if s.calls.Add(1) == 1 {
		close(s.entered)
		<-s.release
		id = "app-old"
	}
	return &promotions.Snapshot{ResourcePosition: true, WeeklyLimit: promotions.WeeklyLimit, Weeks: []promotions.Week{}, Items: []netease.PromotionItem{},
		Applications: []netease.PromotionApplication{{ID: id, Platform: netease.PlatformPE, ItemID: promoItem, Name: "作品", Start: 1797782400,
			Applied: 1797000000, Status: promotions.StatusToModify}}}, nil
}

// 同一账号两次读网易交错完成：先开始的那次停在读网易上，后开始的那次先读完、记下了待更正和缓存；先开始的那次后读完，读到的是
// 更旧的状态，不能把它们换掉。两次请求各自照样拿到自己读到的。
func TestPromotionReadsKeepNewestStart(t *testing.T) {
	h := promotionHarness(t)
	src := &interleavedSource{AccountService: h.srv.deps.Accounts, entered: make(chan struct{}), release: make(chan struct{})}
	h.srv.deps.Accounts = src
	h.makeRole("view", "promotions.view")
	viewer := h.loggedIn(h.makeUser("viewer", userOpts{roles: []string{"view"}}))
	first := make(chan *response, 1)
	go func() { first <- viewer.get("/api/promotions/91") }()
	<-src.entered
	var later promotionView
	viewer.get("/api/promotions/91").wantStatus(http.StatusOK).decode(&later)
	if len(later.Applications) != 1 || later.Applications[0].ID != "app-new" {
		t.Fatal(later.Applications)
	}
	close(src.release)
	var earlier promotionView
	(<-first).wantStatus(http.StatusOK).decode(&earlier)
	if len(earlier.Applications) != 1 || earlier.Applications[0].ID != "app-old" {
		t.Fatal("先开始的那次照样拿到自己读到的", earlier.Applications)
	}
	if h.count(`SELECT COUNT(*) FROM promotion_corrections WHERE account_id=91`) != 1 ||
		h.count(`SELECT COUNT(*) FROM promotion_corrections WHERE account_id=91 AND application_id='app-new'`) != 1 {
		t.Fatal("待更正应留下后开始那次读到的")
	}
	var cached promotionView
	viewer.get("/api/promotions/91?prefer_recent=true").wantStatus(http.StatusOK).decode(&cached)
	if src.calls.Load() != 2 || len(cached.Applications) != 1 || cached.Applications[0].ID != "app-new" {
		t.Fatal("缓存应留下后开始那次读到的", src.calls.Load(), cached.Applications)
	}
}

// 排号的规矩：开始得早的不覆盖已经写下的；读失败的不占位置，不挡开始得更早、后来读成功的那次。
func TestPromotionReadOrderSettle(t *testing.T) {
	var o promotionReadOrder
	a, b, c := o.take(1), o.take(1), o.take(1)
	other := o.take(2)
	var wrote []uint64
	note := func(n uint64) func() { return func() { wrote = append(wrote, n) } }
	if !o.settle(1, c, false, note(c)) || !o.settle(1, b, true, note(b)) || o.settle(1, a, true, note(a)) || !o.settle(2, other, true, note(other)) {
		t.Fatal(wrote)
	}
	if len(wrote) != 3 || wrote[0] != c || wrote[1] != b || wrote[2] != other {
		t.Fatal(wrote)
	}
}
