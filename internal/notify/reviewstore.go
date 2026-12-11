package notify

import (
	"context"
	"strconv"

	"arris/internal/netease"
	"arris/internal/reviews"
)

// keepReview 把通知取到的审核反馈顺带存进作品的审核历史（internal/reviews，b106）：按这件作品此刻平台记的状态、apply_review_time
// 记一笔。存不了只记一行日志（不含意见原文），不影响通知的去重和发送。
func (s *Service) keepReview(ctx context.Context, it Item, notes []netease.ReviewNote) {
	ctx = context.WithoutCancel(ctx)
	id, status, apply, ok, err := reviews.ListingOf(ctx, s.DB, it.AccountID, it.Platform, it.ItemID)
	if err == nil && ok {
		err = reviews.Record(ctx, s.DB, reviews.Observation{ListingID: id, Status: status, ApplyReviewTime: apply, Notes: notes,
			Source: reviews.SourceNotify, Now: s.now().Unix()})
	}
	if err != nil {
		s.logs.error(s.log(), "review-store:"+strconv.FormatInt(it.AccountID, 10), "通知：取到的审核反馈没存进审核历史", err)
	}
}
