package works

// b106：作品的审核状态与审核意见——刷新、作品操作写完之后安排的读、作品操作列表里的摘要。

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"arris/internal/accounts"
	"arris/internal/flow"
	"arris/internal/netease"
	"arris/internal/reviews"
)

// fakeFeedback 是假的审核反馈：按作品给出，没给的回 404（从未提审）。
type fakeFeedback struct {
	mu    sync.Mutex
	notes map[string][]netease.ReviewNote
	err   error
	calls int
	fg    []bool // 每次读是不是按前台排
}

func (f *fakeFeedback) ReviewFeedback(ctx context.Context, _ int64, _, itemID string) ([]netease.ReviewNote, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.fg = append(f.fg, accounts.IsForeground(ctx))
	if f.err != nil {
		return nil, f.err
	}
	n, ok := f.notes[itemID]
	if !ok {
		return nil, &netease.APIError{HTTPStatus: http.StatusNotFound, Message: "网易开发者平台请求失败（HTTP 404）"}
	}
	return n, nil
}

func (f *fakeFeedback) set(itemID string, notes ...netease.ReviewNote) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notes[itemID] = notes
}

func reviewEnv(t *testing.T) (*env, *fakeFeedback) {
	t.Helper()
	e := newEnv(t)
	f := &fakeFeedback{notes: map[string][]netease.ReviewNote{}}
	e.s.Feedback = f
	return e, f
}

// 刷新：要 works.operate；从未提审（404）照常回答（fetch_outcome none、没有轮次）；读到了按此刻的 apply_review_time 记一轮；每件作品
// 每分钟最多 2 次（429 review_refresh_too_often，带 Retry-After），过了一分钟又能刷新；读网易出错如实返回、记"没读成"。
func TestRefreshReview(t *testing.T) {
	e, f := reviewEnv(t)
	_, err := e.s.RefreshReview(e.ctx, Actor{UserID: 1}, 1)
	wantCode(t, err, "forbidden")
	v, err := e.s.RefreshReview(e.ctx, e.op, 1)
	if err != nil || v.FetchOutcome != reviews.OutcomeNone || v.Latest != nil || f.calls != 1 {
		t.Fatalf("从未提审：%v %+v", err, v)
	}
	at := e.clock.Now().Add(-time.Minute)
	e.ne.set(item1, netease.ItemStatusReject, at.Add(-10*time.Second).UTC().Format("2006-01-02T15:04:05.000000+00:00"))
	f.set(item1, netease.ReviewNote{Text: "图标不清晰", OpTime: at, OpTimeOK: true, OpTimeRaw: at.UTC().Format(time.RFC3339), PackErrorCode: 41})
	v, err = e.s.RefreshReview(e.ctx, e.op, 1)
	if err != nil || v.Latest == nil || v.Latest.Status != netease.ItemStatusReject || v.Latest.Feedback == nil || *v.Latest.Feedback != "图标不清晰" ||
		v.Latest.Source != reviews.SourceRefresh || v.Status != netease.ItemStatusReject {
		t.Fatalf("读到了：%v %+v", err, v)
	}
	_, err = e.s.RefreshReview(e.ctx, e.op, 1)
	wantCode(t, err, "review_refresh_too_often")
	var re *RetryError
	if !asRetry(err, &re) || re.RetryAfterSeconds() < 1 {
		t.Fatalf("Retry-After：%v", err)
	}
	e.clock.Advance(RefreshWindow)
	f.err = &netease.APIError{HTTPStatus: http.StatusBadGateway, Message: "网易开发者平台请求失败（HTTP 502）"}
	_, err = e.s.RefreshReview(e.ctx, e.op, 1)
	wantCode(t, err, "netease_error")
	if v, _ := reviews.Get(e.ctx, e.conn, 1, true); v.FetchOutcome != reviews.OutcomeFailed || v.Latest == nil {
		t.Fatalf("没读成：%+v", v)
	}
	e.s.Feedback = nil
	_, err = e.s.RefreshReview(e.ctx, e.op, 1)
	wantCode(t, err, "sender_unavailable")
}

// 提审写到网易之后安排一次读反馈：到点之前不读，到点了后台（Run）读一次、记一轮（来源 operation）、清掉安排；作品操作列表带最近一轮
// 的摘要。没写到网易的（没登录）不安排。
func TestReviewReadAfterApply(t *testing.T) {
	e, f := reviewEnv(t)
	v := e.start(1, KindApplyReview, "")
	e.run()
	if v = e.get(1, v.ID); v.State != StateDone {
		t.Fatalf("提审：%+v", v)
	}
	if f.calls != 0 {
		t.Fatalf("不该马上读：%d", f.calls)
	}
	at := e.clock.Now()
	f.set(item1, netease.ReviewNote{OpTime: at.Add(11 * time.Second), OpTimeOK: true, OpTimeRaw: "x"})
	e.clock.Advance(ReviewReadDelay)
	e.run()
	if f.calls != 1 {
		t.Fatalf("到点读一次：%d", f.calls)
	}
	e.run()
	if f.calls != 1 {
		t.Fatalf("读完不再读：%d", f.calls)
	}
	wv, _ := e.s.List(e.ctx, e.op, 1, 0, 0)
	if wv.Review == nil || wv.Review.Status != netease.ItemStatusReviewing || wv.Review.HasFeedback {
		t.Fatalf("摘要：%+v", wv.Review)
	}
	g, _ := reviews.Get(e.ctx, e.conn, 1, true)
	if g.Latest == nil || g.Latest.Source != reviews.SourceOperation {
		t.Fatalf("来源：%+v", g.Latest)
	}

	e2, f2 := reviewEnv(t)
	e2.ne.script = []string{"no_login"}
	e2.start(1, KindApplyReview, "")
	e2.run()
	e2.clock.Advance(ReviewReadDelay)
	e2.run()
	if f2.calls != 0 {
		t.Fatalf("没写到网易也读了：%d", f2.calls)
	}
}

func asRetry(err error, out **RetryError) bool { return errors.As(err, out) }

// prioNE 记下读作品列表时是不是按前台排。
type prioNE struct {
	*fakeNE
	mu sync.Mutex
	fg []bool
}

func (p *prioNE) ListItems(ctx context.Context, a int64, platform string) (flow.ItemList, error) {
	p.mu.Lock()
	p.fg = append(p.fg, accounts.IsForeground(ctx))
	p.mu.Unlock()
	return p.fakeNE.ListItems(ctx, a, platform)
}

// r20 R4（b115）：人点的刷新读列表、读反馈都按前台排；到点自动读的那次两次读都按后台排。
func TestReviewReadPriority(t *testing.T) {
	e, f := reviewEnv(t)
	p := &prioNE{fakeNE: e.ne}
	e.s.Writer = p
	f.set(item1, netease.ReviewNote{Text: "图标不清晰"})
	if _, err := e.s.RefreshReview(e.ctx, e.op, 1); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(p.fg, f.fg) != "[true] [true]" {
		t.Fatalf("刷新：列表 %v、反馈 %v", p.fg, f.fg)
	}
	e.start(1, KindApplyReview, "")
	e.run()
	p.fg, f.fg = nil, nil
	e.clock.Advance(ReviewReadDelay)
	e.run()
	if fmt.Sprint(p.fg, f.fg) != "[false] [false]" {
		t.Fatalf("到点读：列表 %v、反馈 %v", p.fg, f.fg)
	}
}
