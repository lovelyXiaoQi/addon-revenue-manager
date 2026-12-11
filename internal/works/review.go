package works

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"arris/internal/accounts"
	"arris/internal/apperr"
	"arris/internal/netease"
	"arris/internal/reviews"
)

// 作品的审核状态与审核意见（b106，internal/reviews 存历史）。作品操作这边做两件事：
//
//   - 人点的刷新（RefreshReview，works.operate，不要身份确认——只读网易）：读一次作品列表（走账号的队列，镜像进上架项）和这件
//     作品的审核反馈，按此刻的 apply_review_time 存进历史，回最新的。每件作品每分钟最多 RefreshLimit 次。两次读都按前台排。
//   - 提审、撤回提审、自测、取消自测真的写到了网易之后安排一次读反馈（ReviewReadDelay 之后，Run 里到点读；不拖住写的结果）。没有
//     人在等：两次读都按后台排（r20 R4）。哪些出口排（b117）：写完 done、写出去了但结果不明（unknown：write_unknown、not_reflected、
//     queue_again、服务在发的时候停了的 interrupted——都可能已经写成）排；网易回要排队确认（queue_confirm：什么都没写成）、网易拒绝
//     （rejected）、没发出去 / 没登录（failed）不排。同一件作品以最后一次写为准（reviews.Schedule 留更晚的）。
//
// 读反馈复用账号管理器的 ReviewFeedback（通知取驳回原因的同一条路）。从未提审的作品网易回 404：如实记"网易说没有"。

const (
	// RefreshLimit、RefreshWindow：每件作品 RefreshWindow 里最多刷新几次。
	RefreshLimit  = 2
	RefreshWindow = time.Minute
	// ReviewReadDelay：作品操作写完之后隔多久读一次审核反馈（机审几秒到十几秒出结果）。
	ReviewReadDelay = time.Minute
	// maxDueReviews：后台一轮最多读几件安排好的反馈。
	maxDueReviews = 5
)

// FeedbackReader 读作品的审核反馈（accounts.Manager.ReviewFeedback）。
type FeedbackReader interface {
	ReviewFeedback(ctx context.Context, accountID int64, platform, itemID string) ([]netease.ReviewNote, error)
}

// reviewKinds 是写完之后要安排读一次反馈的操作。
var reviewKinds = map[string]bool{KindApplyReview: true, KindCancelReview: true, KindSelfTest: true, KindCancelSelfTest: true}

// notFound：网易回 404（从未提审的作品读反馈）。
func notFound(err error) bool {
	var ae *netease.APIError
	return errors.As(err, &ae) && ae.HTTPStatus == http.StatusNotFound
}

// refreshAllowed 按作品限速：RefreshWindow 里已经刷新了 RefreshLimit 次时返回还要等多久。
func (s *Store) refreshAllowed(listingID int64) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refreshes == nil {
		s.refreshes = map[int64][]int64{}
	}
	now := s.now()
	from := now - int64(RefreshWindow/time.Second)
	kept := s.refreshes[listingID][:0]
	for _, at := range s.refreshes[listingID] {
		if at > from {
			kept = append(kept, at)
		}
	}
	if len(kept) >= RefreshLimit {
		s.refreshes[listingID] = kept
		return time.Duration(kept[0]-from) * time.Second
	}
	s.refreshes[listingID] = append(kept, now)
	return 0
}

// readReview 读一次这件作品的列表状态和审核反馈，存进历史（source）。读反馈出错（不是 404）时记"没读成"、返回错误。人点的刷新
// 两次读都按前台排，别的（到点自动读）都按调用方的（后台）。
func (s *Store) readReview(ctx context.Context, l *listingRow, source string) error {
	if source == reviews.SourceRefresh {
		ctx = accounts.Foreground(ctx)
	}
	list, err := s.readListAs(ctx, l.accountID, l.platform)
	if err != nil {
		_ = reviews.Record(context.WithoutCancel(ctx), s.DB, reviews.Observation{ListingID: l.id, Failed: true, Source: source, Now: s.now()})
		return err
	}
	status, apply := l.status, l.reviewTime
	if it, ok := list.items[l.itemID]; ok {
		status, apply = it.Status, it.ApplyReviewTime
		if apply == "" {
			apply = l.reviewTime // 这一次没给提审时刻：用平台记的（镜像时也不冲掉）
		}
	}
	rctx, cancel := context.WithTimeout(ctx, ListTimeout)
	notes, err := s.Feedback.ReviewFeedback(rctx, l.accountID, l.platform, l.itemID)
	cancel()
	o := reviews.Observation{ListingID: l.id, Status: status, ApplyReviewTime: apply, Notes: notes, Source: source, Now: s.now()}
	switch {
	case err != nil && notFound(err):
		o.NotFound = true
	case err != nil:
		o.Failed = true
	}
	if rerr := reviews.Record(context.WithoutCancel(ctx), s.DB, o); rerr != nil {
		return rerr
	}
	if o.Failed {
		return err
	}
	return nil
}

// RefreshReview 人点的刷新：读一次网易（前台），存进历史，回最新的（意见原文照给——只有 works.operate 能刷新）。403、404、409
// sender_unavailable（服务没接上网易）、429 review_refresh_too_often（带 Retry-After）、读网易的错误（409 netease_unavailable、
// 502 netease_error）。网易说从未提审时照常回答（fetch_outcome none）。
func (s *Store) RefreshReview(ctx context.Context, a Actor, listingID int64) (*reviews.View, error) {
	if !a.Operate {
		return nil, apperr.Forbidden()
	}
	l, err := loadListing(ctx, s.DB, listingID)
	if err != nil {
		return nil, err
	}
	if s.Writer == nil || s.Feedback == nil {
		return nil, apperr.New(http.StatusConflict, "sender_unavailable", "服务没有接上网易")
	}
	if wait := s.refreshAllowed(listingID); wait > 0 {
		return nil, &RetryError{After: wait, app: apperr.New(http.StatusTooManyRequests, "review_refresh_too_often",
			fmt.Sprintf("这件作品 %d 秒内最多刷新 %d 次：过一会儿再刷新", int(RefreshWindow/time.Second), RefreshLimit))}
	}
	if err := s.readReview(ctx, l, reviews.SourceRefresh); err != nil {
		return nil, readErr(err)
	}
	s.changed()
	return reviews.Get(ctx, s.DB, listingID, true)
}

// scheduleReview 在提审、撤回提审、自测、取消自测写到网易之后安排一次读反馈（ReviewReadDelay 之后；哪些出口调见文件开头）。
func (s *Store) scheduleReview(ctx context.Context, o *opRow) {
	if !reviewKinds[o.kind] || s.Feedback == nil {
		return
	}
	if err := reviews.Schedule(context.WithoutCancel(ctx), s.DB, o.listingID, s.now()+int64(ReviewReadDelay/time.Second)); err != nil {
		s.logger().Warn("作品操作：安排读审核反馈失败", "operation", o.id, "error", err.Error())
	}
}

// readDueReviews 读到点了的审核反馈（Run 里，做完排着的操作之后）。读不成的只记"没读成"、不再重试（下次操作、刷新、通知会再读）。
func (s *Store) readDueReviews(ctx context.Context) {
	if s.Feedback == nil || s.Writer == nil {
		return
	}
	now := s.now()
	ids, err := reviews.Due(ctx, s.DB, now, maxDueReviews)
	if err != nil {
		s.logger().Warn("作品操作：查到点的审核反馈失败", "error", err.Error())
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		if l, err := loadListing(ctx, s.DB, id); err == nil {
			if err := s.readReview(ctx, l, reviews.SourceOperation); err != nil && ctx.Err() == nil {
				s.logger().Warn("作品操作：读审核反馈失败", "listing", id, "error", err.Error())
			}
		}
		if ctx.Err() != nil {
			return // 服务退出：留着，下次接着读
		}
		_ = reviews.Done(context.WithoutCancel(ctx), s.DB, id, now) // 只清读掉的那一次：读的过程中排了更晚的留着（b119）
	}
}
