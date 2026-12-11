package reviews

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"arris/internal/db/dbtest"
	"arris/internal/netease"
)

func setup(t *testing.T) *sql.DB {
	t.Helper()
	conn := dbtest.New(t)
	for _, q := range []string{
		`INSERT INTO netease_accounts (id, label, created_at, updated_at) VALUES (1, '账号 1', 0, 0)`,
		`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '4600000000000000001', '齿轮工坊', 0, 0)`,
		`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, apply_review_time, first_seen_at, last_seen_at)
			VALUES (5, 1, 1, 'pe', '4600000000000000001', 'reviewing', '2026-12-08T18:12:47.203000+00:00', 0, 0)`,
	} {
		if _, err := conn.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return conn
}

func note(op time.Time, html string, code int64) netease.ReviewNote {
	return netease.ReviewNote{HTML: html, OpTimeRaw: op.UTC().Format(time.RFC3339Nano), OpTime: op, OpTimeOK: true, PackErrorCode: code}
}

// 同一轮（同一个 apply_review_time）里审核中 → 驳回只有一行、结果跟着变、留着第一次和最后一次看到的时刻；新的一轮新开一行；
// 反馈的 op_time 早于这一轮的提审时刻（上一轮的）不拿来充数；从未提审（404）只记读过、网易说没有；意见原文只给有权限的。
func TestRecordRounds(t *testing.T) {
	conn := setup(t)
	ctx := context.Background()
	round1 := "2026-12-08T18:12:47.203000+00:00"
	at1, _ := time.Parse(time.RFC3339Nano, round1)
	rec := func(status, apply string, now int64, notes ...netease.ReviewNote) {
		t.Helper()
		if err := Record(ctx, conn, Observation{ListingID: 5, Status: status, ApplyReviewTime: apply, Notes: notes, Source: SourceRefresh, Now: now}); err != nil {
			t.Fatal(err)
		}
	}
	rec("reviewing", round1, 100, note(at1.Add(11*time.Second), "", 0))
	rec("reject", round1, 200, note(at1.Add(20*time.Second), "<p>图标<b>不清晰</b></p><script>x()</script><p>请修改</p>", 41))
	v, err := Get(ctx, conn, 5, true)
	if err != nil || v.Latest == nil || len(v.Previous) != 0 || v.Latest.Status != "reject" || v.Latest.FirstSeenAt != 100 || v.Latest.LastSeenAt != 200 ||
		v.Latest.PackErrorCode == nil || *v.Latest.PackErrorCode != 41 || v.Latest.Feedback == nil || *v.Latest.Feedback != "图标不清晰\n请修改" ||
		v.FetchOutcome != OutcomeOK || v.FetchedAt == nil || *v.FetchedAt != 200 || v.Latest.StatusLabel == "" {
		t.Fatalf("同一轮：%v %+v %+v", err, v, v.Latest)
	}
	// 新的一轮：刚提审，反馈还是上一轮的（op_time 早于提审时刻）——只记状态。
	round2 := "2026-12-09T02:00:00.000000+00:00"
	rec("reviewing", round2, 300, note(at1.Add(20*time.Second), "<p>旧的</p>", 41))
	v, _ = Get(ctx, conn, 5, true)
	if v.Latest.ApplyReviewTime != round2 || v.Latest.HasFeedback || v.Latest.PackErrorCode != nil || len(v.Previous) != 1 ||
		v.Previous[0].ApplyReviewTime != round1 {
		t.Fatalf("新的一轮：%+v %+v", v.Latest, v.Previous)
	}
	// 没权限的：知道有意见、看不到原文。
	v, _ = Get(ctx, conn, 5, false)
	if v.Previous[0].Feedback != nil || !v.Previous[0].FeedbackHidden || !v.Previous[0].HasFeedback || v.CanViewFeedback {
		t.Fatalf("没权限：%+v", v.Previous[0])
	}
	// 从未提审（404）：只记读过、网易说没有。
	if err := Record(ctx, conn, Observation{ListingID: 5, NotFound: true, Source: SourceRefresh, Now: 400}); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = conn.QueryRow(`SELECT COUNT(*) FROM review_rounds`).Scan(&n)
	if v, _ = Get(ctx, conn, 5, true); n != 2 || v.FetchOutcome != OutcomeNone || *v.FetchedAt != 400 {
		t.Fatalf("404：%d %+v", n, v)
	}
	if _, err := Get(ctx, conn, 99, true); err != ErrNotFound {
		t.Fatalf("没有这件：%v", err)
	}
	if b, _ := Latest(ctx, conn, 5); b == nil || b.ApplyReviewTime != round2 || b.HasFeedback {
		t.Fatalf("摘要：%+v", b)
	}
}

// 安排读：以最后一次写为准，晚的留着（b117）；到点了的列出来；读完清掉。读的时刻和结果不动安排。
func TestScheduleDue(t *testing.T) {
	conn := setup(t)
	ctx := context.Background()
	if err := Schedule(ctx, conn, 5, 200); err != nil {
		t.Fatal(err)
	}
	_ = Schedule(ctx, conn, 5, 300)
	if ids, _ := Due(ctx, conn, 299, 5); len(ids) != 0 {
		t.Fatalf("没到点（换成了晚的那次）：%v", ids)
	}
	_ = Record(ctx, conn, Observation{ListingID: 5, Failed: true, Source: SourceRefresh, Now: 150})
	if ids, _ := Due(ctx, conn, 300, 5); len(ids) != 1 || ids[0] != 5 {
		t.Fatalf("到点：%v", ids)
	}
	_ = Done(ctx, conn, 5, 300)
	if ids, _ := Due(ctx, conn, 1000, 5); len(ids) != 0 {
		t.Fatalf("读完：%v", ids)
	}
}

func TestPlainText(t *testing.T) {
	for in, want := range map[string]string{
		"<p>第一段</p><p>第二段 &lt;b&gt;</p>":       "第一段\n第二段 <b>",
		"纯文字\t带  空白":                           "纯文字 带 空白",
		"<style>p{}</style><div>正文</div><br/>": "正文",
		"a‮b": "ab",
	} {
		if got := PlainText(in, 0); got != want {
			t.Errorf("%q → %q，want %q", in, got, want)
		}
	}
	if got := PlainText(strings.Repeat("长", 10), 3); got != "长长长…" {
		t.Errorf("截断：%q", got)
	}
}

// b117：已经排了一次（早已到点、还没读掉），之后又写了一次：换成新排的、更晚的那次——不会在写完的同一轮里被前一次排下的提前读掉。
func TestScheduleKeepsLater(t *testing.T) {
	conn := setup(t)
	ctx := context.Background()
	_ = Schedule(ctx, conn, 5, 160) // 第一次写（要排队确认那次）排下的
	_ = Schedule(ctx, conn, 5, 400) // 3 分钟后确认、再发那次排下的
	if ids, _ := Due(ctx, conn, 399, 5); len(ids) != 0 {
		t.Fatalf("早已到点的那次被换成了更晚的：%v", ids)
	}
	if ids, _ := Due(ctx, conn, 400, 5); len(ids) != 1 {
		t.Fatalf("最后一次写之后一分钟：%v", ids)
	}
}

// b117：先排 t+60、再排 t+30（更早）：不动，还是 t+60。
func TestScheduleEarlierIgnored(t *testing.T) {
	conn := setup(t)
	ctx := context.Background()
	_ = Schedule(ctx, conn, 5, 1060)
	_ = Schedule(ctx, conn, 5, 1030)
	if ids, _ := Due(ctx, conn, 1059, 5); len(ids) != 0 {
		t.Fatalf("更早的不该换进来：%v", ids)
	}
	if ids, _ := Due(ctx, conn, 1060, 5); len(ids) != 1 {
		t.Fatalf("t+60：%v", ids)
	}
}

// b119：读掉之后只清读掉的那一次——读的过程中同一件作品又排了更晚的一次（查到点时是 100，读的时候排了 400）：400 那次留着。
func TestDoneKeepsLaterSchedule(t *testing.T) {
	conn := setup(t)
	ctx := context.Background()
	_ = Schedule(ctx, conn, 5, 100)
	if ids, _ := Due(ctx, conn, 100, 5); len(ids) != 1 {
		t.Fatalf("到点：%v", ids)
	}
	_ = Schedule(ctx, conn, 5, 400) // 读的过程中又写了一次
	_ = Done(ctx, conn, 5, 100)
	if ids, _ := Due(ctx, conn, 400, 5); len(ids) != 1 {
		t.Fatalf("更晚的那次被清掉了：%v", ids)
	}
	_ = Done(ctx, conn, 5, 400)
	if ids, _ := Due(ctx, conn, 1000, 5); len(ids) != 0 {
		t.Fatalf("读掉之后清掉：%v", ids)
	}
}
