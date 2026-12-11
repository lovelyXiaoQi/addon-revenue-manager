package notify

import (
	"context"
	"testing"
	"time"

	"arris/internal/catalog"
	"arris/internal/netease"
	"arris/internal/reviews"
)

// b106：通知取驳回原因时顺带把读到的反馈存进作品的审核历史（来源 notify，按这件作品此刻平台记的 apply_review_time 记一轮）；通知本身
// 照旧（带原因、发一条）。取不到（出错）时不存。
func TestReviewReasonKeptInHistory(t *testing.T) {
	e, r := inboxEnv(t)
	e.svc.ReasonTimeout = 50 * time.Millisecond
	acct := e.addAccount("账号 1")
	const id = "4600000000000001001"
	e.addComponent(acct, id, "作品0", "reviewing", catalog.PlatformPE)
	e.eval()
	at := time.Date(2027, 1, 15, 15, 30, 0, 0, time.UTC)
	r.set(func(f *fakeReader) {
		f.feedback[id] = func(context.Context) ([]netease.ReviewNote, error) {
			return []netease.ReviewNote{{HTML: "<p>图标不清晰</p>", OpTime: at, OpTimeOK: true, OpTimeRaw: at.Format(time.RFC3339), PackErrorCode: 41}}, nil
		}
	})
	e.addComponent(acct, id, "作品0", "reject", catalog.PlatformPE)
	e.eval()
	e.svc.fillReasons(e.ctx)
	e.eval()
	e.wantKinds("review_rejected×1")
	listing := int64(e.count(`SELECT id FROM listings WHERE item_id = ?`, id))
	v, err := reviews.Get(e.ctx, e.conn, listing, true)
	if err != nil || v.Latest == nil || v.Latest.Source != reviews.SourceNotify || v.Latest.Status != "reject" || v.Latest.Feedback == nil ||
		*v.Latest.Feedback != "图标不清晰" || v.Latest.PackErrorCode == nil || *v.Latest.PackErrorCode != 41 {
		t.Fatalf("历史：%v %+v", err, v)
	}
}
