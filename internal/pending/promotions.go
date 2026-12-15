package pending

import (
	"context"
	"time"

	"arris/internal/db"
	"arris/internal/netease"
	"arris/internal/promotions"
)

// 推广位里停下来等人回来处理的几类（b175）。哪些算、截止是什么，判断都在 internal/promotions 的 PendingAttention（和推广位页面
// 同一套），这里只转成待处理事项。总览的待处理（internal/api 的 GET /api/overview/todos）和侧栏「推广位」的角标（这几类的 count
// 之和）用的是这同一份。只算启用中的网易账号。
const (
	// KindPromotionConfirm：等待二次确认，截止（ValidUntil）之前要人确认或取消；要紧。
	KindPromotionConfirm = "promotion_confirm"
	// KindPromotionConfirmExpired：二次确认已过期（ValidUntil 是过了的那个截止），确认不了了，这一笔还占着这个开发者，要取消（或
	// 回查）之后才能继续申请；要紧。
	KindPromotionConfirmExpired = "promotion_confirm_expired"
	// KindPromotionUnknown：结果不明，不知道网易受理没有；要紧。
	KindPromotionUnknown = "promotion_unknown"
	// KindPromotionRetry：排期时段的申请确定没发出过，时段结束（ValidUntil）之前还能重试。
	KindPromotionRetry = "promotion_retry"
	// KindPromotionToModify：网易的申请记录要求更正（记录页的"待更正"）。推广位页面完整读到网易的申请记录时记进库
	// （promotions.Store.NoteCorrections），这里读库。
	KindPromotionToModify = "promotion_to_modify"
)

// PromotionKinds 是这几类，按总览里的先后（要紧的在前）。
var PromotionKinds = []string{KindPromotionConfirm, KindPromotionConfirmExpired, KindPromotionUnknown, KindPromotionRetry,
	KindPromotionToModify}

// Promotions 返回推广位里停下来等人的几类（有的才给），按 PromotionKinds 的先后；每类里截止早的在前（没有截止的按时刻）。
// now 是此刻。
func Promotions(ctx context.Context, q db.Querier, now time.Time) ([]Group, error) {
	a, err := promotions.PendingAttention(ctx, q, now)
	if err != nil {
		return nil, err
	}
	byKind := map[string][]Entry{}
	local := func(kind string, list []promotions.Waiting, urgent bool) {
		for _, w := range list {
			e := Entry{PromotionID: w.ID, AccountID: w.AccountID, AccountLabel: w.AccountLabel, ComponentID: w.ComponentID,
				ComponentName: w.Name, ItemID: w.ItemID, Platform: string(netease.PlatformPE), StartTime: w.Start, At: w.Updated,
				ValidUntil: w.Deadline, ReleaseAt: w.ReleaseAt, ApplicationID: w.RemoteID, Urgent: urgent}
			if w.Conflict {
				e.Code = "receipt_conflict"
			}
			byKind[kind] = append(byKind[kind], e)
		}
	}
	local(KindPromotionConfirm, a.Confirm, true)
	local(KindPromotionConfirmExpired, a.ConfirmExpired, true)
	local(KindPromotionUnknown, a.Unknown, true)
	local(KindPromotionRetry, a.Retry, false)
	for _, r := range a.ToModify {
		byKind[KindPromotionToModify] = append(byKind[KindPromotionToModify], Entry{AccountID: r.AccountID, AccountLabel: r.AccountLabel,
			ComponentID: r.ComponentID, ComponentName: r.Name, ItemID: r.ItemID, Platform: string(r.Platform), StartTime: r.Start,
			At: r.Applied, ApplicationID: r.ID})
	}
	var out []Group
	for _, k := range PromotionKinds {
		if list := byKind[k]; len(list) > 0 {
			out = append(out, Group{Kind: k, Entries: list})
		}
	}
	return out, nil
}

// PromotionCount 是侧栏「推广位」角标的数：这几类的件数之和（同总览里这几类的 count 相加）。
func PromotionCount(groups []Group) int {
	n := 0
	for _, g := range groups {
		switch g.Kind {
		case KindPromotionConfirm, KindPromotionConfirmExpired, KindPromotionUnknown, KindPromotionRetry, KindPromotionToModify:
			n += len(g.Entries)
		}
	}
	return n
}
