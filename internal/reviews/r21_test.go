package reviews

// r21（b117）：平台从没看到上一轮的结果（那一行只有审核中、没有意见）时，按过期的提审时刻读到新一轮的意见——先照"从空变成有"记进
// 上一轮那一行；之后按新一轮真正的提审时刻读到同一条反馈时，新一轮新开一行，上一轮那一行的意见清回空（同一条反馈只属于不早于它的
// 那一轮）。复现搬自 r21 的探针（TestR21InferredRounds 情形 3），断言改成正确的行为。

import (
	"context"
	"testing"
	"time"

	"arris/internal/netease"
)

func TestR21EarlierRoundCleared(t *testing.T) {
	conn := setup(t)
	ctx := context.Background()
	round1 := "2026-12-08T18:12:47.203000+00:00"
	at1, _ := time.Parse(time.RFC3339Nano, round1)
	round2 := at1.Add(9 * time.Minute).UTC().Format("2006-01-02T15:04:05.000000+00:00")
	rec := func(status, apply string, now int64, n netease.ReviewNote) {
		t.Helper()
		if err := Record(ctx, conn, Observation{ListingID: 5, Status: status, ApplyReviewTime: apply, Source: SourceNotify, Now: now,
			Notes: []netease.ReviewNote{n}}); err != nil {
			t.Fatal(err)
		}
	}
	rec("reviewing", round1, 100, note(at1.Add(5*time.Second), "", 0))
	second := note(at1.Add(10*time.Minute), "<p>第二轮：介绍里有外链</p>", 41)
	rec("reject", round1, 200, second) // 过期的提审时刻：先挂在第一轮
	v, _ := Get(ctx, conn, 5, true)
	if v.Latest == nil || v.Latest.ApplyReviewTime != round1 || v.Latest.Feedback == nil {
		t.Fatalf("挂在第一轮：%+v", v.Latest)
	}
	rec("reject", round2, 300, second) // 读到第二轮真正的提审时刻
	v, _ = Get(ctx, conn, 5, true)
	if v.Latest == nil || v.Latest.ApplyReviewTime != round2 || v.Latest.Feedback == nil || *v.Latest.Feedback != "第二轮：介绍里有外链" ||
		len(v.Previous) != 1 || v.Previous[0].ApplyReviewTime != round1 || v.Previous[0].HasFeedback || v.Previous[0].OpTime != "" ||
		v.Previous[0].PackErrorCode != nil {
		t.Fatalf("第二轮新开一行、第一轮的意见清回空：%+v %+v", v.Latest, v.Previous)
	}
	// 再按过期的第一轮读到同一条：记到第二轮那一行，第一轮仍是空的。
	rec("reject", round1, 400, second)
	v, _ = Get(ctx, conn, 5, true)
	if v.Latest.ApplyReviewTime != round2 || v.Latest.LastSeenAt != 400 || len(v.Previous) != 1 || v.Previous[0].HasFeedback {
		t.Fatalf("再按第一轮读：%+v %+v", v.Latest, v.Previous)
	}
}

// b119（r22 复查情形 2）：第一轮那一行（只看到过审核中）按过期的提审时刻记下了第二轮的意见 A；之后按第二轮真正的提审时刻读到同一个
// op_time、但这次意见、打包错误码是空的——A 搬到第二轮那一行，第一轮清回空，意见不丢。读到的不空时用读到的。
func TestR22MoveKeepsFeedback(t *testing.T) {
	ctx := context.Background()
	round1 := "2026-12-08T18:12:47.203000+00:00"
	at1, _ := time.Parse(time.RFC3339Nano, round1)
	round2 := at1.Add(9 * time.Minute).UTC().Format("2006-01-02T15:04:05.000000+00:00")
	op := at1.Add(10 * time.Minute)
	for name, c := range map[string]struct {
		later    netease.ReviewNote
		feedback string
		code     int64
	}{
		"这次读到的是空的：用原来记的": {note(op, "", 0), "第二轮：A", 41},
		"这次读到的不空：用读到的":   {note(op, "<p>第二轮：B</p>", 43), "第二轮：B", 43},
	} {
		conn := setup(t)
		rec := func(status, apply string, now int64, n netease.ReviewNote) {
			t.Helper()
			if err := Record(ctx, conn, Observation{ListingID: 5, Status: status, ApplyReviewTime: apply, Source: SourceNotify, Now: now,
				Notes: []netease.ReviewNote{n}}); err != nil {
				t.Fatal(err)
			}
		}
		rec("reviewing", round1, 100, note(at1.Add(5*time.Second), "", 0))
		rec("reject", round1, 200, note(op, "<p>第二轮：A</p>", 41))
		rec("reject", round2, 300, c.later)
		v, _ := Get(ctx, conn, 5, true)
		if v.Latest == nil || v.Latest.ApplyReviewTime != round2 || v.Latest.Feedback == nil || *v.Latest.Feedback != c.feedback ||
			v.Latest.PackErrorCode == nil || *v.Latest.PackErrorCode != c.code || len(v.Previous) != 1 || v.Previous[0].HasFeedback {
			t.Fatalf("%s：%+v %+v", name, v.Latest, v.Previous)
		}
	}
}
