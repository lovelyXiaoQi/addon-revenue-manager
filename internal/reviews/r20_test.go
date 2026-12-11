package reviews

// r20 R1（b115）：同一轮的意见不被盖掉。复现搬自 r20 的探针（TestR20StaleRoundOverwrite），断言改成正确的行为。

import (
	"context"
	"testing"
	"time"

	"arris/internal/netease"
)

// 通知那条路按平台记的（还没刷新的）apply_review_time 记：这一轮已经有了意见，又来一条不同的、更晚的 → 推断的新一轮（标识是那条反馈的
// op_time 原文），上一轮的意见不动；同一条再来一次不多开行；之后按真正的提审时刻读到同一条反馈 → 那一行换成真正的提审时刻、不再是推断的；
// 再按旧的提审时刻读到它也记到那一行。更早的、认不出先后的不同意见不改那一行。
func TestR20StaleRoundKept(t *testing.T) {
	conn := setup(t)
	ctx := context.Background()
	round1 := "2026-12-08T18:12:47.203000+00:00"
	at1, _ := time.Parse(time.RFC3339Nano, round1)
	at2 := at1.Add(10 * time.Minute) // 第二轮的提审时刻（列表还没镜像进来）
	rec := func(apply string, now int64, n netease.ReviewNote) {
		t.Helper()
		if err := Record(ctx, conn, Observation{ListingID: 5, Status: "reject", ApplyReviewTime: apply, Source: SourceNotify, Now: now,
			Notes: []netease.ReviewNote{n}}); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		var n int
		_ = conn.QueryRow(`SELECT COUNT(*) FROM review_rounds`).Scan(&n)
		return n
	}
	first := note(at1.Add(20*time.Second), "<p>第一轮：图标不清晰</p>", 41)
	second := note(at2.Add(15*time.Second), "<p>第二轮：介绍里有外链</p>", 41)
	rec(round1, 100, first)
	rec(round1, 200, second)
	v, _ := Get(ctx, conn, 5, true)
	if count() != 2 || v.Latest == nil || !v.Latest.Inferred || v.Latest.ApplyReviewTime != second.OpTimeRaw || *v.Latest.Feedback != "第二轮：介绍里有外链" ||
		len(v.Previous) != 1 || v.Previous[0].Inferred || v.Previous[0].ApplyReviewTime != round1 || *v.Previous[0].Feedback != "第一轮：图标不清晰" {
		t.Fatalf("推断的一轮：%d %+v %+v", count(), v.Latest, v.Previous)
	}
	if b, _ := Latest(ctx, conn, 5); b == nil || !b.Inferred {
		t.Fatalf("摘要：%+v", b)
	}
	rec(round1, 300, second)
	if count() != 2 {
		t.Fatalf("同一条再来一次：%d 行", count())
	}
	// 更早的、op_time 认不出的不同意见：不改第一轮的意见。
	rec(round1, 310, note(at1.Add(5*time.Second), "<p>更早的</p>", 41))
	rec(round1, 320, netease.ReviewNote{HTML: "<p>没有时刻</p>"})
	if v, _ = Get(ctx, conn, 5, true); count() != 2 || *v.Previous[0].Feedback != "第一轮：图标不清晰" {
		t.Fatalf("更早的：%d %+v", count(), v.Previous)
	}
	// 读到了第二轮真正的提审时刻：推断的那一行换过来。
	round2 := at2.UTC().Format("2006-01-02T15:04:05.000000+00:00")
	rec(round2, 400, second)
	v, _ = Get(ctx, conn, 5, true)
	if count() != 2 || v.Latest.Inferred || v.Latest.ApplyReviewTime != round2 || *v.Latest.Feedback != "第二轮：介绍里有外链" || v.Latest.LastSeenAt != 400 ||
		v.Latest.FirstSeenAt != 200 {
		t.Fatalf("认出提审时刻：%d %+v", count(), v.Latest)
	}
	// 再按旧的提审时刻读到第二轮的反馈：记到第二轮那一行。
	rec(round1, 500, second)
	if v, _ = Get(ctx, conn, 5, true); count() != 2 || v.Latest.LastSeenAt != 500 || *v.Previous[0].Feedback != "第一轮：图标不清晰" {
		t.Fatalf("旧的提审时刻：%d %+v %+v", count(), v.Latest, v.Previous)
	}
	// 同一轮里意见从空变成有照旧（审核中 → 驳回），意见相同、时刻更晚的照旧记在这一行。
	round3 := at2.Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000000+00:00")
	at3 := at2.Add(time.Hour)
	rec(round3, 600, note(at3.Add(5*time.Second), "", 0))
	rec(round3, 610, note(at3.Add(9*time.Second), "<p>第三轮</p>", 0))
	rec(round3, 620, note(at3.Add(30*time.Second), "<p>第三轮</p>", 0))
	if v, _ = Get(ctx, conn, 5, true); count() != 3 || v.Latest.ApplyReviewTime != round3 || v.Latest.Inferred || *v.Latest.Feedback != "第三轮" {
		t.Fatalf("第三轮：%d %+v", count(), v.Latest)
	}
}
