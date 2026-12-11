package notify

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// b97：发往网易、作品操作停下来等人的几种通知（判断同总览的待处理事项，pending.Stops）。发往网易结果不明、发送失败（网易明确拒绝的
// 带网易指出的字段名，不带网易的文案）、文件传完等确认超过 1 小时、网易账号名下出现未了结的新建、作品操作结果不明：每件只发一次；
// 离开这个状态就删掉，再回来算新的一次。前四种归「上传审批」，作品操作归「系统问题」。
func TestSendAndWorkStopNotifications(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	e.channel("群")
	acct := e.addAccount("账号 1")
	now := e.clock.Now()
	ago := func(d time.Duration) int64 { return now.Add(-d).Unix() }
	newSub := func(id int64, state string, updated int64) {
		t.Helper()
		e.exec(`INSERT INTO submissions (id, kind, account_id, platform, title, form, initial_form_digest, state, created_at, updated_at)
			VALUES (?, 'new', ?, 'pe', ?, '{}', ?, ?, 0, ?)`, id, acct, "作品"+strconv.FormatInt(id, 10), strings.Repeat("0", 64), state, updated)
	}
	newSub(1, "unknown", ago(time.Hour))
	e.exec(`INSERT INTO submission_sends (submission_id, started_at, updated_at, result, error_code) VALUES (1, 0, 0, 'unknown', 'netease_unknown')`)
	newSub(2, "failed", ago(time.Hour))
	e.exec(`INSERT INTO submission_sends (submission_id, started_at, updated_at, result, error_code, netease_msg, netease_errors)
		VALUES (2, 0, 0, 'rejected', 'netease_rejected', '网易的原文说明', '{"item_name":["网易的原文文案"],"4600000000000000061":["x"]}')`)
	newSub(3, "sending", ago(time.Hour))
	e.exec(`INSERT INTO submission_sends (submission_id, phase, started_at, updated_at) VALUES (3, 'awaiting_commit', 0, 0)`)
	e.exec(`INSERT INTO submission_files (id, submission_id, role, name, size, sha256, content_type, path, uploaded_at)
		VALUES (31, 3, 'package', 'a.zip', 10, ?, 'application/zip', 'x', 0)`, strings.Repeat("a", 64))
	e.exec(`INSERT INTO submission_receipts (file_id, submission_id, sha256, file_type, secure, body, sign, uploaded_at)
		VALUES (31, 3, ?, 'zip', 0, '{}', 's', ?)`, strings.Repeat("a", 64), ago(30*time.Minute))
	e.exec(`INSERT INTO uncertain_creates (account_id, item_name, items_before, uncertain_at, marks, created_at)
		VALUES (?, '新建的那件', '[]', ?, '{}', 0)`, acct, ago(2*time.Hour))
	comp := e.addComponent(acct, "4600000000000000001", "齿轮工坊", "online", "pe")
	listing := e.listingID(comp, "pe")
	e.exec(`INSERT INTO work_operations (id, listing_id, account_id, platform, item_id, kind, state, error_code, created_at, updated_at)
		VALUES (8, ?, ?, 'pe', '4600000000000000001', 'attach_master', 'unknown', 'slaves_missing', 0, ?)`, listing, acct, ago(3*time.Hour))

	e.eval()
	e.evalAfter(2 * time.Minute)
	e.wantKinds("send_unknown×1 uncertain_create_open×1 work_op_unknown×1 send_failed×1")
	byKind := map[string]Notification{}
	for _, n := range e.notes() {
		byKind[n.Kind] = n
	}
	for kind, want := range map[string]string{
		KindSendUnknown: "发往网易结果不明\n「作品1」（账号 1）：结果不明（01-15 15:00）\n\nhttps://arris.example.com/uploads/1\n",
		KindSendFailed:  "发往网易失败\n「作品2」（账号 1）：发送失败（netease_rejected），网易指出的字段：item_name\n\nhttps://arris.example.com/uploads/2\n",
		KindUncertainCreateOpen: "网易账号名下有未了结的新建\n账号 1：未了结的新建 1 条，最早「新建的那件」（01-15 14:00）\n\nhttps://arris.example.com/uploads?uncertain_account=" +
			strconv.FormatInt(acct, 10) + "\n",
		KindWorkOpUnknown: "作品操作结果不明\n齿轮工坊（手机版，账号 1）：挂到主包（作品操作 #8）结果不明，主包名下原有的副包少了（01-15 13:00）\n\n" +
			"https://arris.example.com/components/" + strconv.FormatInt(comp, 10) + "?tab=release#work-op-8\n",
	} {
		if got := rendered(byKind[kind]); got != want {
			t.Errorf("%s：%q\nwant %q", kind, got, want)
		}
	}
	if byKind[KindSendFailed].Category != CategorySubmission || byKind[KindUncertainCreateOpen].Category != CategorySubmission ||
		byKind[KindWorkOpUnknown].Category != CategorySystem {
		t.Fatalf("类别：%+v", byKind)
	}
	for _, n := range e.notes() {
		if text := rendered(n) + QQText(n); strings.Contains(text, "网易的原文") || strings.Contains(text, "4600000000000000001") {
			t.Fatalf("带了网易的原文或作品编号：%q", text)
		}
	}
	// b110：作品操作的种类以 op_kind 为准（旧名 operation 照旧给）。
	if it := byKind[KindWorkOpUnknown].Items[0]; it.OpKind != "attach_master" || it.Operation != "attach_master" || it.OperationID != 8 {
		t.Fatalf("作品操作的那一件：%+v", it)
	}

	// 文件传完等确认：最早的回执传完满 1 小时才发，只发一次（带回执的有效时刻）。
	e.evalAfter(31 * time.Minute)
	e.evalAfter(2 * time.Minute)
	e.wantKinds("send_unknown×1 uncertain_create_open×1 work_op_unknown×1 send_failed×1 send_commit_waiting×1")
	if got := rendered(e.last()); got != "文件已传完，待确认\n「作品3」（账号 1）：文件已传完，待确认，回执 01-15 17:30 前有效\n\nhttps://arris.example.com/uploads/3\n" {
		t.Fatalf("等确认：%q", got)
	}
	e.evalAfter(time.Hour)
	e.wantKinds("send_unknown×1 uncertain_create_open×1 work_op_unknown×1 send_failed×1 send_commit_waiting×1")

	// 离开结果不明（核对后再发，在写）再回来：算新的一次。还没发出去就离开的（一闪而过）不发。
	e.exec(`UPDATE submissions SET state = 'sending' WHERE id = 1`)
	e.exec(`UPDATE submission_sends SET phase = 'writing' WHERE submission_id = 1`)
	e.evalAfter(time.Minute)
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions WHERE key = 'send_unknown:1'`); n != 0 {
		t.Fatalf("离开之后还记着：%d", n)
	}
	e.exec(`UPDATE submissions SET state = 'unknown' WHERE id = 1`)
	e.exec(`UPDATE submission_sends SET phase = NULL WHERE submission_id = 1`)
	e.eval()
	e.evalAfter(2 * time.Minute)
	e.wantKinds("send_unknown×1 uncertain_create_open×1 work_op_unknown×1 send_failed×1 send_commit_waiting×1 send_unknown×1")

	// 了结之后名下没有了，再出现一条：又发一次。
	e.exec(`UPDATE uncertain_creates SET resolved_at = 1, resolution = 'not_created'`)
	e.evalAfter(time.Minute)
	e.exec(`INSERT INTO uncertain_creates (account_id, item_name, items_before, uncertain_at, marks, created_at)
		VALUES (?, '又一件', '[]', ?, '{}', 0)`, acct, e.clock.Now().Unix())
	e.eval()
	e.evalAfter(2 * time.Minute)
	if got := e.kinds(); !strings.HasSuffix(got, "send_unknown×1 uncertain_create_open×1") {
		t.Fatalf("又出现：%s", got)
	}
}

// r17 P2：代号、字段名要字母或下划线开头；纯数字的（作品编号、下标）不写。
func TestCodeTextNeedsLetterFirst(t *testing.T) {
	for in, want := range map[string]string{"item_name": "item_name", "_x1": "_x1", "price2": "price2", "4600000000000000061": "", "0": "",
		"1abc": "", "a-b": "", "": "", strings.Repeat("a", 49): ""} {
		if got := codeText(in); got != want {
			t.Errorf("codeText(%q) = %q, want %q", in, got, want)
		}
	}
}

// b110：外发消息里的链接和页面对齐——未了结的新建链到上传页的那个入口（同一个账号时带 uncertain_account）；作品操作那几种（结果
// 不明、挂到主包之后副包少了 / 主包或副包变了）链到组件的发布标签，同一次操作时带锚点；发往网易的几种链到那份提交。
func TestStopNotificationLinks(t *testing.T) {
	op := func(kind string, items ...Item) string {
		return Render(Notification{Kind: kind, Items: items}, "https://x").Link
	}
	for _, c := range []struct {
		got, want string
	}{
		{op(KindUncertainCreateOpen, Item{AccountID: 3}), "https://x/uploads?uncertain_account=3"},
		{op(KindUncertainCreateOpen, Item{AccountID: 3}, Item{AccountID: 4}), "https://x/uploads"},
		{op(KindWorkOpUnknown, Item{ComponentID: 7, OperationID: 12}), "https://x/components/7?tab=release#work-op-12"},
		{op(KindWorkOpUnknown, Item{ComponentID: 7, OperationID: 12}, Item{ComponentID: 7, OperationID: 13}), "https://x/components/7?tab=release"},
		{op(KindWorkOpUnknown, Item{ComponentID: 7, OperationID: 12}, Item{ComponentID: 8, OperationID: 13}), "https://x/components"},
		{op(KindDLCSlavesMissing, Item{ComponentID: 7, OperationID: 12}), "https://x/components/7?tab=release#work-op-12"},
		{op(KindDLCRelatedChanged, Item{ComponentID: 7, OperationID: 12}), "https://x/components/7?tab=release#work-op-12"},
		{op(KindSendUnknown, Item{SubmissionID: 5}), "https://x/uploads/5"},
		{op(KindSendFailed, Item{SubmissionID: 5}), "https://x/uploads/5"},
		{op(KindSendCommitWaiting, Item{SubmissionID: 5}), "https://x/uploads/5"},
	} {
		if c.got != c.want {
			t.Errorf("%s，want %s", c.got, c.want)
		}
	}
}
