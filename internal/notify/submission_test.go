package notify

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"arris/internal/db"
	"arris/internal/submissions"
)

// submissionEvent 在一个事务里记一件上传审批的事（和提交单一样）。
func (e *env) submissionEvent(ev submissions.Event) {
	e.t.Helper()
	err := db.Tx(e.ctx, e.conn, func(tx *sql.Tx) error { return e.svc.SubmissionEvent(e.ctx, tx, ev) })
	if err != nil {
		e.t.Fatal(err)
	}
}

// 上传审批（平台内的审批）：提交审批发"新的待审批提交"，批准、退回各发一件，退回带意见的前 100 个字；离开待审批时还没发出去的
// "待审批"撤掉。链接到 /uploads/<编号>；类别 submission，新建渠道默认订。
func TestSubmissionNotifications(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	e.channel("群")
	base := submissions.Event{SubmissionID: 7, SubmissionKind: "update", Title: "齿轮工坊 2", ComponentName: "齿轮工坊", AccountID: 1,
		AccountLabel: "账号 1", Platform: "pe", Submitter: "小明"}
	ev := base
	ev.Kind = submissions.EventSubmitted
	e.submissionEvent(ev)
	e.evalAfter(2 * time.Minute)
	e.wantKinds("submission_pending×1")
	n := e.last()
	if n.Category != CategorySubmission {
		t.Fatalf("类别：%s", n.Category)
	}
	if got := rendered(n); got != "新的待审批提交\n「齿轮工坊」（小明提交）：待审批\n\nhttps://arris.example.com/uploads/7\n" {
		t.Fatalf("排版：%q", got)
	}

	// 退回：带意见的前 100 个字；新建作品没有组件名时写作品名。
	ev = base
	ev.Kind, ev.ComponentName, ev.Note = submissions.EventReturned, "", strings.Repeat("意", 130)
	e.submissionEvent(ev)
	e.evalAfter(31 * time.Minute)
	e.wantKinds("submission_pending×1 submission_returned×1")
	text := QQText(e.last())
	if !strings.Contains(text, "「齿轮工坊 2」（小明提交）：已退回。意见："+strings.Repeat("意", 100)+"…") ||
		strings.Contains(text, strings.Repeat("意", 101)) {
		t.Fatalf("QQ：%s", text)
	}

	// 提交审批之后马上撤回（还没发出去）：不发。
	ev = base
	ev.SubmissionID, ev.Kind = 8, submissions.EventSubmitted
	e.submissionEvent(ev)
	ev.Kind = submissions.EventClosed
	e.submissionEvent(ev)
	e.evalAfter(time.Hour)
	e.wantKinds("submission_pending×1 submission_returned×1")
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions WHERE kind LIKE 'submission_%'`); n != 0 {
		t.Fatalf("状态表里还剩 %d 件", n)
	}

	// 两份提交一起批准：合成一条，链到列表。
	for _, id := range []int64{9, 10} {
		ev = base
		ev.SubmissionID, ev.Kind = id, submissions.EventApproved
		e.submissionEvent(ev)
	}
	e.evalAfter(2 * time.Minute)
	e.wantKinds("submission_pending×1 submission_returned×1 submission_approved×2")
	if got := rendered(e.last()); !strings.Contains(got, "提交已批准（共 2 件）") || !strings.HasSuffix(got, "/uploads\n") ||
		!strings.Contains(got, "：已批准") {
		t.Fatalf("合并：%q", got)
	}

	// 默认订：新建渠道不指定类别时订上传审批。
	found := false
	for _, c := range DefaultCategories() {
		found = found || c == CategorySubmission
	}
	if !found {
		t.Fatal("上传审批应默认订")
	}
}

// QQ 里只写组件名或作品名、提交人、结果；外部文字里有疑似金额的那一段整段不写。
func TestSubmissionQQTextDropsAmounts(t *testing.T) {
	text := QQText(Notification{Kind: KindSubmissionReturned, Items: []Item{{SubmissionID: 3, ComponentName: "齿轮工坊",
		Submitter: "小明", Note: "分成 30 元太少"}}})
	if strings.Contains(text, "元") || !strings.Contains(text, "「齿轮工坊」（小明提交）：已退回") || strings.Contains(text, "意见") {
		t.Fatalf("%s", text)
	}
}
