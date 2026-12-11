package pending

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"testing"
	"time"

	"arris/internal/db/dbtest"
)

// b97：发往网易、作品操作里停下来等人的几类（Stops）。只读库：库里直接摆好各种状态，看挑出来的、挑不出来的。

type stopsEnv struct {
	t    *testing.T
	conn *sql.DB
	now  time.Time
}

func (e *stopsEnv) exec(q string, args ...any) {
	e.t.Helper()
	if _, err := e.conn.Exec(q, args...); err != nil {
		e.t.Fatalf("%s：%v", q, err)
	}
}

func (e *stopsEnv) ago(d time.Duration) int64 { return e.now.Add(-d).Unix() }

// listing 建一个组件和它的手机版上架项（编号同组件），状态 status、看到这个状态的时刻 statusAt。
func (e *stopsEnv) listing(id, account int64, status string, statusAt int64) {
	e.t.Helper()
	item := "46000000000000000" + string(rune('0'+id/10)) + string(rune('0'+id%10))
	e.exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (?, ?, ?, ?, 0, 0)`, id, account, item,
		"作品"+string(rune('A'+id-1)))
	e.exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, status_at, first_seen_at, last_seen_at)
		VALUES (?, ?, ?, 'pe', ?, ?, ?, 0, ?)`, id, id, account, item, status, statusAt, e.now.Unix())
}

func (e *stopsEnv) itemOf(listing int64) string {
	var item string
	_ = e.conn.QueryRow(`SELECT item_id FROM listings WHERE id = ?`, listing).Scan(&item)
	return item
}

// sub 建一份提交（新建；listing 不为 0 时是更新那个上架项）。
func (e *stopsEnv) sub(id int64, state string, listing int64, updated int64, ended *int64, form string) {
	e.t.Helper()
	kind := "new"
	var l any
	if listing != 0 {
		kind, l = "update", listing
	}
	if form == "" {
		form = "{}"
	}
	e.exec(`INSERT INTO submissions (id, kind, account_id, platform, listing_id, title, form, initial_form_digest, state, created_at, updated_at,
		ended_at) VALUES (?, ?, 1, 'pe', ?, ?, ?, ?, ?, 0, ?, ?)`, id, kind, l, "提交作品"+string(rune('0'+id)), form, strings.Repeat("0", 64),
		state, updated, ended)
}

func (e *stopsEnv) send(sub int64, phase, result, code string, listing int64, errs string) {
	e.t.Helper()
	var p, r, c, l, x any
	if phase != "" {
		p = phase
	}
	if result != "" {
		r = result
	}
	if code != "" {
		c = code
	}
	if listing != 0 {
		l = listing
	}
	if errs != "" {
		x = errs
	}
	e.exec(`INSERT INTO submission_sends (submission_id, phase, started_at, updated_at, result, error_code, listing_id, netease_errors)
		VALUES (?, ?, 0, 0, ?, ?, ?, ?)`, sub, p, r, c, l, x)
}

func (e *stopsEnv) op(id, listing int64, kind, state, code string, extra string, args ...any) {
	e.t.Helper()
	var c any
	if code != "" {
		c = code
	}
	cols, vals := "", ""
	if extra != "" {
		parts := strings.SplitN(extra, "=", 2)
		cols, vals = ", "+parts[0], ", "+parts[1]
	}
	e.exec(`INSERT INTO work_operations (id, listing_id, account_id, platform, item_id, kind, state, error_code, created_at, updated_at`+cols+`)
		VALUES (?, ?, (SELECT account_id FROM listings WHERE id = ?), 'pe', ?, ?, ?, ?, ?, ?`+vals+`)`,
		append([]any{id, listing, listing, e.itemOf(listing), kind, state, c, e.ago(time.Hour), e.ago(time.Hour)}, args...)...)
}

func TestStops(t *testing.T) {
	e := &stopsEnv{t: t, conn: dbtest.New(t), now: time.Unix(1_800_000_000, 0)}
	e.exec(`INSERT INTO netease_accounts (id, label, is_active, sort_order, created_at, updated_at) VALUES (1, '账号 1', 1, 0, 0, 0),
		(2, '停用的', 0, 1, 0, 0)`)
	ended := func(d time.Duration) *int64 { v := e.ago(d); return &v }

	// 发往网易：已批准 25 小时、23 小时；传完等确认（回执 100 分钟前：20 分钟后过期，要紧）、还在传；失败（网易拒绝）、结果不明、排队。
	e.sub(1, "approved", 0, e.ago(25*time.Hour), nil, "")
	e.sub(2, "approved", 0, e.ago(23*time.Hour), nil, "")
	e.sub(3, "sending", 0, e.ago(2*time.Hour), nil, "")
	e.send(3, "awaiting_commit", "", "", 0, "")
	e.exec(`INSERT INTO submission_files (id, submission_id, role, name, size, sha256, content_type, path, uploaded_at)
		VALUES (31, 3, 'package', 'a.zip', 10, ?, 'application/zip', 'x', 0)`, strings.Repeat("a", 64))
	e.exec(`INSERT INTO submission_receipts (file_id, submission_id, sha256, file_type, secure, body, sign, uploaded_at)
		VALUES (31, 3, ?, 'zip', 0, '{}', 's', ?)`, strings.Repeat("a", 64), e.ago(100*time.Minute))
	e.sub(4, "sending", 0, e.ago(time.Minute), nil, "")
	e.send(4, "uploading", "", "", 0, "")
	e.sub(5, "failed", 0, e.ago(3*time.Hour), nil, "")
	e.send(5, "", "rejected", "netease_rejected", 0, `{"item_name":["名字不合规"],"bad key!":["x"],"price":{"0":["y"]},"4600000000000000061":["z"],"0":["w"]}`)
	e.sub(6, "unknown", 0, e.ago(4*time.Hour), nil, "")
	e.send(6, "", "unknown", "netease_unknown", 0, "")
	e.sub(7, "confirm_queue", 0, e.ago(5*time.Hour), nil, "")
	e.send(7, "", "queued", "need_check_apply", 0, "")

	// 账号名下未了结的新建：两条没了结、一条了结了。
	for i, at := range []int64{e.ago(50 * time.Minute), e.ago(100 * time.Minute), e.ago(time.Hour)} {
		e.exec(`INSERT INTO uncertain_creates (id, account_id, submission_id, item_name, items_before, uncertain_at, marks, created_at)
			VALUES (?, 1, NULL, ?, '[]', ?, '{}', 0)`, i+1, []string{"新建甲", "新建乙", "新建丙"}[i], at)
	}
	e.exec(`UPDATE uncertain_creates SET resolved_at = 1, resolution = 'not_created' WHERE id = 3`)

	// 作品操作：结果不明、排队。副包缺失：最近一次做成的挂到主包少了一件（列出）；以前少过、最近一次没少（不列）。
	e.listing(1, 1, "init", 0)
	e.listing(2, 1, "reviewing", 0)
	e.op(1, 1, "attach_master", "unknown", "related_changed", "related_changed=?", `[{"item_id":"4600000000000000050","key":"item_version","before":"1","after":"2","minor":true}]`)
	e.op(2, 2, "apply_review", "queue_confirm", "", "")
	e.listing(3, 1, "online", 0)
	e.op(3, 3, "attach_master", "done", "", "master_item_id, missing, master_name=?, ?, ?", "4600000000000000050", `[{"item_id":"4600000000000000061"}]`, "主包")
	e.listing(4, 1, "online", 0)
	e.op(4, 4, "attach_master", "done", "", "master_item_id, missing=?, ?", "4600000000000000050", `[{"item_id":"4600000000000000061"}]`)
	e.op(5, 4, "attach_master", "done", "", "master_item_id, missing=?, ?", "4600000000000000050", `[]`)

	// 传到网易还没提审：25 小时前传的（资料要求挂到主包、平台没挂：标出）；提审做成了的、23 小时前传的、平台删掉了的不列。
	for _, l := range []int64{5, 6, 7, 8} {
		e.listing(l, 1, "init", 0)
	}
	e.sub(8, "sent", 0, 0, ended(25*time.Hour), `{"dlc_type":"slave","dlc_master":"4600000000000000050"}`)
	e.send(8, "", "ok", "", 5, "")
	e.sub(9, "sent", 0, 0, ended(25*time.Hour), "")
	e.send(9, "", "ok", "", 6, "")
	e.op(6, 6, "apply_review", "done", "", "")
	e.sub(10, "sent", 0, 0, ended(23*time.Hour), "")
	e.send(10, "", "ok", "", 7, "")
	e.sub(11, "sent", 0, 0, ended(25*time.Hour), "")
	e.send(11, "", "ok", "", 8, "")
	e.op(7, 8, "delete", "done", "", "")

	// 审核通过还没上架：25 小时前看到的（列）；平台预约了、时刻没到（不列）；预约之后又取消了（列）；23 小时前看到的、停用账号的（不列）。
	e.listing(9, 1, "accept", e.ago(25*time.Hour))
	e.listing(10, 1, "accept", e.ago(25*time.Hour))
	e.op(8, 10, "appoint_online", "done", "", "appoint_time=?", "2027-01-20 10:00:00")
	e.listing(11, 1, "accept", e.ago(25*time.Hour))
	e.op(9, 11, "appoint_online", "done", "", "appoint_time=?", "2027-01-20 10:00:00")
	e.op(10, 11, "cancel_appoint", "done", "", "")
	e.listing(12, 1, "accept", e.ago(23*time.Hour))
	e.listing(13, 2, "accept", e.ago(25*time.Hour))
	e.listing(16, 1, "accept", e.ago(25*time.Hour))
	e.exec(`UPDATE listings SET status_at = NULL WHERE id = 16`) // 第一次看到时就是审核通过的（r17 P1）：不列
	e.listing(15, 1, "accept", e.ago(25*time.Hour))
	e.exec(`UPDATE listings SET appoint_online_time = '2027-01-20 10:00:00' WHERE id = 15`) // 网页上预约的（b103）：不列
	e.listing(14, 1, "accept", e.ago(25*time.Hour))
	e.op(11, 14, "appoint_online", "done", "", "appoint_time=?", "2027-01-15 07:00:00") // 预约的时刻已经过了（北京时间）

	groups, err := Stops(context.Background(), e.conn, e.now)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Group{}
	var kinds []string
	for _, g := range groups {
		got[g.Kind] = g
		kinds = append(kinds, g.Kind)
	}
	if strings.Join(kinds, ",") != "send_unknown,uncertain_creates,work_op_unknown,dlc_missing,send_awaiting_commit,send_failed,"+
		"send_confirm_queue,work_op_confirm_queue,send_approved_idle,sent_not_applied,accepted_not_online" {
		t.Fatalf("种类：%v", kinds)
	}
	one := func(kind string) Entry {
		t.Helper()
		g := got[kind]
		if len(g.Entries) != 1 {
			t.Fatalf("%s：%+v", kind, g.Entries)
		}
		return g.Entries[0]
	}
	if x := one(KindSendApprovedIdle); x.SubmissionID != 1 || x.Urgent || x.At != e.ago(25*time.Hour) {
		t.Fatalf("已批准：%+v", x)
	}
	if x := one(KindSendAwaitingCommit); x.SubmissionID != 3 || !x.Urgent || x.ReceiptsOldestAt != e.ago(100*time.Minute) ||
		x.ValidUntil != e.ago(100*time.Minute)+7200 {
		t.Fatalf("等确认：%+v", x)
	}
	if x := one(KindSendFailed); x.SubmissionID != 5 || x.Code != "netease_rejected" || strings.Join(x.Fields, ",") != "item_name,price" || x.Urgent {
		t.Fatalf("失败：%+v", x)
	}
	if x := one(KindSendUnknown); x.SubmissionID != 6 || !x.Urgent || x.Code != "netease_unknown" || x.Title != "提交作品6" {
		t.Fatalf("结果不明：%+v", x)
	}
	if x := one(KindSendConfirmQueue); x.SubmissionID != 7 || x.Urgent {
		t.Fatalf("排队：%+v", x)
	}
	if x := one(KindUncertainCreates); x.AccountID != 1 || x.AccountLabel != "账号 1" || x.Count != 2 || x.At != e.ago(100*time.Minute) ||
		x.Title != "新建乙" || !x.Urgent || len(x.UncertainCreateIDs) != 2 || x.UncertainCreateIDs[0] != 2 || x.UncertainCreateIDs[1] != 1 {
		t.Fatalf("未了结的新建：%+v", x)
	}
	if x := one(KindWorkOpUnknown); x.OperationID != 1 || x.ListingID != 1 || x.ComponentID != 1 || x.Code != "related_changed" || !x.RelatedChangedVersionOnly ||
		x.OpKind != "attach_master" || !x.Urgent || x.ComponentName != "作品A" {
		t.Fatalf("作品操作结果不明：%+v", x)
	}
	if x := one(KindWorkOpConfirmQueue); x.OperationID != 2 || x.Urgent {
		t.Fatalf("作品操作排队：%+v", x)
	}
	if x := one(KindDLCMissing); x.ListingID != 3 || x.OperationID != 3 || x.Count != 1 || x.MasterName != "主包" || !x.Urgent {
		t.Fatalf("副包缺失：%+v", x)
	}
	if x := one(KindSentNotApplied); x.ListingID != 5 || x.SubmissionID != 8 || !x.MasterNotAttached || x.At != e.ago(25*time.Hour) {
		t.Fatalf("还没提审：%+v", x)
	}
	acc := got[KindAcceptedNotOnline].Entries
	if len(acc) != 3 || acc[0].ListingID != 9 || acc[1].ListingID != 11 || acc[2].ListingID != 14 {
		t.Fatalf("审核通过还没上架：%+v", acc)
	}
	if g := got[KindSendAwaitingCommit]; !g.Urgent() || g.Since() != e.ago(2*time.Hour) {
		t.Fatalf("一类的要紧、最早：%v %d", g.Urgent(), g.Since())
	}

	// 挂过主包了：还没提审照列，不再标"主包未挂"；回执还有 40 分钟才不要紧；提审正在排着的不列。
	e.op(12, 5, "attach_master", "done", "", "master_item_id=?", "4600000000000000050")
	e.exec(`UPDATE submission_receipts SET uploaded_at = ? WHERE file_id = 31`, e.ago(80*time.Minute))
	groups, _ = Stops(context.Background(), e.conn, e.now)
	for _, g := range groups {
		got[g.Kind] = g
	}
	if x := one(KindSentNotApplied); x.MasterNotAttached {
		t.Fatalf("挂过之后：%+v", x)
	}
	if x := one(KindSendAwaitingCommit); x.Urgent {
		t.Fatalf("还有 40 分钟：%+v", x)
	}
	e.op(13, 5, "apply_review", "pending", "", "")
	groups, _ = Stops(context.Background(), e.conn, e.now)
	for _, g := range groups {
		if g.Kind == KindSentNotApplied {
			t.Fatalf("提审排着：%+v", g.Entries)
		}
	}
}

// b106：审核驳回未处理——平台看到它变成驳回超过 24 小时、之后没有新的提审 / 自测（失败、被拒的不算）、也没有新的更新提交（撤销的
// 不算）；带组件的负责人。升级前就驳回的（status_at 空着）、不到 24 小时的不列。
func TestReviewRejectedIdle(t *testing.T) {
	e := &stopsEnv{t: t, conn: dbtest.New(t), now: time.Unix(1_800_000_000, 0)}
	e.exec(`INSERT INTO netease_accounts (id, label, is_active, sort_order, created_at, updated_at) VALUES (1, '账号 1', 1, 0, 0, 0)`)
	e.exec(`INSERT INTO members (id, name, created_at, updated_at) VALUES (7, '负责人', 0, 0)`)
	for _, l := range []int64{1, 2, 3, 4, 5, 6, 7} {
		e.listing(l, 1, "reject", e.ago(25*time.Hour))
	}
	e.exec(`UPDATE components SET owner_member_id = 7 WHERE id = 1`)
	e.op(1, 2, "apply_review", "pending", "", "")                 // 又提审了（排着）
	e.op(2, 3, "apply_review", "failed", "", "")                  // 提审没发出去：不算
	e.op(3, 4, "self_test", "done", "", "")                       // 自测做成了
	e.sub(1, "draft", 5, e.ago(time.Hour), nil, "")               // 新的更新提交（草稿也算有人在处理）
	e.sub(2, "cancelled", 6, e.ago(time.Hour), ptr(int64(1)), "") // 撤销了的不算
	e.exec(`UPDATE submissions SET created_at = ? WHERE id IN (1, 2)`, e.ago(time.Hour))
	e.exec(`UPDATE listings SET status_at = NULL WHERE id = 7`) // 升级前就驳回的
	e.listing(8, 1, "reject", e.ago(23*time.Hour))
	groups, err := Stops(context.Background(), e.conn, e.now)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	var owner int64
	for _, g := range groups {
		if g.Kind == KindReviewRejectedIdle {
			for _, x := range g.Entries {
				got = append(got, itoa(x.ListingID))
				if x.ListingID == 1 {
					owner = x.OwnerMemberID
				}
			}
		}
	}
	if strings.Join(got, ",") != "1,3,6" || owner != 7 {
		t.Fatalf("审核驳回未处理：%v，负责人 %d", got, owner)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// r20 R3（b115）：看到驳回的时刻用最近一轮驳回的（审核历史里最新一轮是驳回的：反馈的 op_at，认不出时第一次看到这一轮的时刻）和
// status_at 里晚的——网页上再提审、又被驳回的，状态一直是驳回、status_at 不变，计时从最近这一轮算，那次再提审之前的提审不算处理过。
func TestReviewRejectedIdleLatestRound(t *testing.T) {
	e := &stopsEnv{t: t, conn: dbtest.New(t), now: time.Unix(1_800_000_000, 0)}
	e.exec(`INSERT INTO netease_accounts (id, label, is_active, sort_order, created_at, updated_at) VALUES (1, '账号 1', 1, 0, 0, 0)`)
	round := func(listing int64, key string, opAt any, first int64) {
		e.t.Helper()
		e.exec(`INSERT INTO review_rounds (listing_id, apply_review_time, status, op_at, feedback, source, first_seen_at, last_seen_at)
			VALUES (?, ?, 'reject', ?, '意见', 'notify', ?, ?)`, listing, key, opAt, first, e.now.Unix())
	}
	for _, l := range []int64{1, 2, 3, 4, 5} {
		e.listing(l, 1, "reject", e.ago(48*time.Hour))
	}
	round(1, "a", e.ago(2*time.Hour), e.ago(2*time.Hour))   // 两小时前又驳回了一轮：不到 24 小时
	round(2, "a", e.ago(30*time.Hour), e.ago(30*time.Hour)) // 最近一轮 30 小时前
	round(3, "a", nil, e.ago(26*time.Hour))                 // op_at 认不出：第一次看到这一轮的时刻
	round(4, "a", e.ago(30*time.Hour), e.ago(30*time.Hour)) // 那一轮之前（status_at 之后）的提审不算处理过
	e.op(1, 4, "apply_review", "done", "", "")
	e.exec(`UPDATE work_operations SET created_at = ? WHERE id = 1`, e.ago(40*time.Hour))
	round(5, "old", e.ago(60*time.Hour), e.ago(60*time.Hour)) // 历史里只有 status_at 之前的一轮：照 status_at
	groups, err := Stops(context.Background(), e.conn, e.now)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, g := range groups {
		if g.Kind == KindReviewRejectedIdle {
			for _, x := range g.Entries {
				got = append(got, itoa(x.ListingID)+"@"+itoa((e.now.Unix()-x.At)/3600))
			}
		}
	}
	if strings.Join(got, ",") != "5@48,2@30,4@30,3@26" {
		t.Fatalf("审核驳回未处理：%v", got)
	}
}
