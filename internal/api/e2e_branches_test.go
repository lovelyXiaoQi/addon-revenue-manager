package api

// b116 支线：各一条短测试，证明关键的保险还在（对着同一个假网易，见 e2e_netease_test.go、e2e_env_test.go）。

import (
	"context"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/notify"
)

// approvedNew 是成员用令牌建好、提交审批、管理员批准了的一份新建作品的提交（资源包按 tag 各不相同）。
func (e *e2eEnv) approvedNew(name, tag string) submissionView {
	e.t.Helper()
	s := e.step("准备：" + name + " 批准了")
	v := e.draftNew(s, e.tok, name, e2eZip(e.t, tag))
	sub := fmt.Sprintf("/api/submissions/%d", v.ID)
	e.tok.post(sub+"/submit", map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&v)
	e.bc.reauth(e.boss)
	e.bc.post(sub+"/approve", map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&v)
	s.check(v.State == "approved", "approved", v.State)
	return v
}

// send 发往网易（不停在待确认），让后台跑完一轮，回详情。
func (e *e2eEnv) send(v submissionView) submissionView {
	e.t.Helper()
	sub := fmt.Sprintf("/api/submissions/%d", v.ID)
	e.oc.reauth(e.op)
	e.oc.post(sub+"/send", map[string]any{"revision": v.Revision, "pause_before_commit": false}).wantStatus(http.StatusOK)
	e.runSends()
	e.oc.get(sub).wantStatus(http.StatusOK).decode(&v)
	return v
}

func (e *e2eEnv) subView(id int64) submissionView {
	e.t.Helper()
	var v submissionView
	e.oc.get(fmt.Sprintf("/api/submissions/%d", id)).wantStatus(http.StatusOK).decode(&v)
	return v
}

func (e *e2eEnv) sendCheck(id int64) submissionView {
	e.t.Helper()
	v := e.subView(id)
	e.oc.post(fmt.Sprintf("/api/submissions/%d/send/check", id), map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&v)
	return v
}

func (e *e2eEnv) resolve(id int64, body map[string]any) *response {
	e.t.Helper()
	v := e.subView(id)
	body["revision"] = v.Revision
	e.oc.reauth(e.op)
	return e.oc.post(fmt.Sprintf("/api/submissions/%d/send/resolve", id), body)
}

// 新建写作品断线（拿不到回复）→ 结果不明；没核对不能再发；等够 30 分钟、两次有效核对之前不能再发；网易其实建成了（列表里晚一会儿
// 才出现）→ 核对认出（same）→ 不能再发、不能选别的，只能算成功并选中它。
func TestE2ECreateUnknownThenFound(t *testing.T) {
	e := newE2E(t)
	v := e.approvedNew("断线那件", "断线")
	var created string
	// 网易收下、建成了，但回复没送到（断开连接）；建成的作品晚一会儿才出现在列表里。
	e.ne.hook("POST items/categories/pe/upload", func(r *e2eReq, _ string) (int, string, bool) {
		status, body := e.ne.createLocked(r)
		created = fmt.Sprint(e.ne.nextID - 1)
		e.ne.hidden[created] = true
		return status, body, true
	})
	e.ne.abort("POST items/categories/pe/upload")
	s := e.step("写作品拿不到回复：结果不明")
	v = e.send(v)
	s.check(v.State == "unknown" && v.Send.Result == "unknown" && v.Send.ItemID == "", "unknown、没有作品编号", v.Send)
	s.check(e.ne.item(created) != nil, "网易那边其实建成了", created)

	s = e.step("没核对：不能再发")
	e.resolve(v.ID, map[string]any{"decision": "retry", "confirmed_not_on_netease": true}).wantError(http.StatusConflict, "check_required")

	s = e.step("刚核对（没看到新作品，但没等够 30 分钟）：retry_too_soon")
	v = e.sendCheck(v.ID)
	s.check(v.Send.Check != nil && len(v.Send.Check.Found) == 0 && v.Send.Retry != nil && v.Send.Retry.CleanChecks == 0, "没发现新作品、不算有效核对", v.Send.Check)
	r := e.resolve(v.ID, map[string]any{"decision": "retry", "confirmed_not_on_netease": true})
	s.check(r.status == http.StatusConflict && codeOf(r) == "retry_too_soon" && r.header.Get("Retry-After") != "", "409 retry_too_soon、带 Retry-After", string(r.body))

	s = e.step("等够 30 分钟、一次有效核对：还要两次")
	e.clock.Advance(31 * time.Minute)
	e.relogin()
	v = e.sendCheck(v.ID)
	s.check(v.Send.Retry.CleanChecks == 1 && v.Send.Retry.ChecksNeeded == 2 && v.Send.Retry.Blocked == "checks_required", "一次有效核对、checks_required", v.Send.Retry)
	e.resolve(v.ID, map[string]any{"decision": "retry", "confirmed_not_on_netease": true}).wantError(http.StatusConflict, "checks_required")

	s = e.step("建成的作品出现在列表里：核对认出（same），不能再发、只能选它")
	e.ne.with(func(f *e2eNetEase) { delete(f.hidden, created) })
	if next := v.Send.Retry.NextCheckAt; next > e.clock.Now().Unix() {
		e.clock.Advance(time.Duration(next-e.clock.Now().Unix()+1) * time.Second)
		e.relogin()
	}
	v = e.sendCheck(v.ID)
	s.check(len(v.Send.Check.Found) == 1 && v.Send.Check.Found[0].ItemID == created && v.Send.Check.Found[0].Match == "same", "认出了那件（same）", v.Send.Check.Found)
	s.check(v.Send.Retry.Blocked == "found_on_netease" && !v.Send.Retry.Allowed, "found_on_netease", v.Send.Retry)
	e.resolve(v.ID, map[string]any{"decision": "retry", "confirmed_not_on_netease": true}).wantError(http.StatusConflict, "found_on_netease")
	e.resolve(v.ID, map[string]any{"decision": "sent", "item_id": e2eMaster}).wantError(http.StatusBadRequest, "bad_item_id")
	var done submissionView
	e.resolve(v.ID, map[string]any{"decision": "sent"}).wantStatus(http.StatusOK).decode(&done)
	s.check(done.State == "sent" && done.Send.ItemID == created && done.Send.ListingID != nil && done.ComponentID != nil, "sent、选中认出来的那件、挂上上架项", done)
	s.check(len(e.ne.writes(0)) == 1, "网易只收到过一次新建", paths(e.ne.writes(0)))
}

// 新建被网易明确拒绝（授权证明发成回执对象时真机的回复形状）→ failed、回执作废 → 再发重传全部文件、建成。
func TestE2ECreateRejectedThenResend(t *testing.T) {
	e := newE2E(t)
	v := e.approvedNew("被拒那件", "被拒")
	e.ne.hook("POST items/categories/pe/upload", func(*e2eReq, string) (int, string, bool) {
		return http.StatusOK, `{"status":"params error","msg":"","errors":{"corp_proof_image":["URL格式错误"]}}`, true
	})
	s := e.step("网易明确拒绝：failed、原文照记")
	mark := e.ne.mark()
	v = e.send(v)
	s.check(v.State == "failed" && v.Send.Result == "rejected" && v.Send.NeteaseStatus == "params error" &&
		strings.Contains(string(v.Send.NeteaseErrors), "URL格式错误"), "failed、rejected、params error、errors 原文", v.Send)
	s.check(e.count(`SELECT COUNT(*) FROM submission_receipts WHERE submission_id = ?`, v.ID) == 0, "回执作废了",
		e.count(`SELECT COUNT(*) FROM submission_receipts WHERE submission_id = ?`, v.ID))
	first := 0
	for _, r := range e.ne.since(mark) {
		if r.File {
			first++
		}
	}
	s = e.step("再发：重传全部文件、建成")
	e.ne.hook("POST items/categories/pe/upload", nil)
	mark = e.ne.mark()
	v = e.send(v)
	again := 0
	for _, r := range e.ne.since(mark) {
		if r.File {
			again++
		}
	}
	s.check(first == 8 && again == 8, "两次都传 8 个文件", []int{first, again})
	s.check(v.State == "sent" && v.Send.ItemID != "", "sent", v.Send)
}

// 待确认停了 2 小时：回执过期，确认被 receipts_stale 挡（不要身份确认就回答）、收成 failed；再发重传全部、建成。
func TestE2EReceiptsStale(t *testing.T) {
	e := newE2E(t)
	v := e.approvedNew("停了两小时那件", "两小时")
	sub := fmt.Sprintf("/api/submissions/%d", v.ID)
	e.oc.reauth(e.op)
	e.oc.post(sub+"/send", map[string]any{"revision": v.Revision, "pause_before_commit": true}).wantStatus(http.StatusOK)
	e.runSends()
	v = e.subView(v.ID)
	s := e.step("待确认、2 小时后确认：receipts_stale")
	s.check(v.Send.Phase == "awaiting_commit" && v.Send.ReceiptsValidUntil != nil, "awaiting_commit", v.Send)
	e.clock.Advance(time.Duration(*v.Send.ReceiptsValidUntil-e.clock.Now().Unix()+60) * time.Second)
	e.relogin()
	mark := e.ne.mark()
	e.oc.post(sub+"/send/commit", map[string]any{"revision": v.Revision}).wantError(http.StatusConflict, "receipts_stale")
	v = e.subView(v.ID)
	s.check(v.State == "failed" && v.Send.ErrorCode == "receipts_stale" && len(e.ne.writes(mark)) == 0, "failed receipts_stale、没写", v.Send)
	s = e.step("再发：重传全部、建成")
	v = e.send(v)
	files := 0
	for _, r := range e.ne.since(mark) {
		if r.File {
			files++
		}
	}
	s.check(files == 8 && v.State == "sent", "重传 8 个文件、sent", []any{files, v.State})
}

// 挂到主包之后原有的一件在架副包被网易去掉了：unknown slaves_missing、发通知（正文里的作品编号只留后 4 位）；核对之后定结论要
// 勾"知道少了"（missing_acknowledged）。
func TestE2EAttachSlavesMissing(t *testing.T) {
	e := newE2E(t)
	v := e.send(e.approvedNew("要挂的那件", "挂主包"))
	listing := *v.Send.ListingID
	// 网易收下更新，但把副包甲从名单里拿掉了（这件作品自己挂上了）。
	e.ne.hook("POST items/categories/pe/{id}/update", func(r *e2eReq, id string) (int, string, bool) {
		status, body := e.ne.updateLocked(r, id)
		md := e.ne.items[e2eMaster]["dlc_info"].(map[string]any)
		list := md["slave_list"].([]any)
		md["slave_list"] = slices.DeleteFunc(slices.Clone(list), func(x any) bool { return x.(map[string]any)["item_id"] == e2eSlaveA })
		e.ne.items[e2eSlaveA]["dlc_info"] = map[string]any{"dlc_switch": false, "dlc_type": "off", "master": nil, "slave_list": nil}
		return status, body, true
	})
	s := e.step("挂到主包：副包甲少了")
	p := e.opPreview(listing, map[string]any{"kind": "attach_master", "master_item_id": e2eMaster})
	op := e.opStart(listing, map[string]any{"kind": "attach_master", "master_item_id": e2eMaster, "list_digest": p.ListDigest})
	e.runWorks()
	op = e.opGet(listing, op.ID)
	s.check(op.State == "unknown" && op.ErrorCode == "slaves_missing" && len(op.Missing) == 1 && op.Missing[0].ItemID == e2eSlaveA,
		"unknown slaves_missing、少了副包甲", op)
	s = e.step("通知：一条，正文里的作品编号只留后 4 位")
	s.check(e.notifications(notify.KindDLCSlavesMissing) == 1, "dlc_slaves_missing 一条", e.notifications(notify.KindDLCSlavesMissing))
	page, err := e.notes.Notifications(e.ctx, notify.ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var text string
	var rec notify.Record
	for _, r := range page.Items {
		if r.Kind == notify.KindDLCSlavesMissing {
			text, rec = strings.Join(r.Message.Lines, "\n"), r
		}
	}
	s.check(strings.Contains(text, "…"+e2eSlaveA[15:]) && !strings.Contains(text, e2eSlaveA) && !strings.Contains(text, e2eMaster),
		"副包甲写成 …"+e2eSlaveA[15:]+"、没有整串编号", text)
	qq := notify.QQText(rec.Notification)
	s.check(!strings.Contains(qq, e2eSlaveA) && strings.Contains(qq, "…"+e2eSlaveA[15:]), "QQ 群里的文字同样只留后 4 位", qq)

	s = e.step("核对、定结论：不勾\"知道少了\"不行")
	e.oc.post(fmt.Sprintf("/api/works/%d/operations/%d/check", listing, op.ID), nil).wantStatus(http.StatusOK).decode(&op)
	s.check(op.Check != nil && op.Check.Outcome == "effective" && len(op.Check.Missing) == 1, "核对：生效了、还少副包甲", op.Check)
	e.oc.reauth(e.op)
	resolve := fmt.Sprintf("/api/works/%d/operations/%d/resolve", listing, op.ID)
	e.oc.post(resolve, map[string]any{"decision": "done"}).wantError(http.StatusConflict, "missing_unacknowledged")
	e.oc.post(resolve, map[string]any{"decision": "done", "missing_acknowledged": true}).wantStatus(http.StatusOK).decode(&op)
	s.check(op.State == "done" && op.Resolution == "done", "定成 done", op)
	wv := e.workView(listing)
	s.check(wv.Dlc != nil && wv.Dlc.HasMissing && wv.Dlc.MasterItemID == e2eMaster, "作品的 dlc 记着主包、has_missing", wv.Dlc)
}

// queuedOn 是此刻排在账号的锁后面等着的调用有几个（看 goroutine 的调用栈；只用来等"已经排上了"，不靠时间）。
func queuedOn() int {
	buf := make([]byte, 1<<22)
	n := runtime.Stack(buf, true)
	return strings.Count(string(buf[:n]), "arris/internal/accounts.(*accountState).await(")
}

func waitQueued(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for queuedOn() < want {
		if time.Now().After(deadline) {
			t.Fatalf("等了 10 秒还没有 %d 个调用排在账号后面（现在 %d 个）", want, queuedOn())
		}
		runtime.Gosched()
	}
}

// 同一个账号的定时拉取（调度器拉流水的 DailyTotals，后台）正占着账号时，先排上一个后台的读（作品列表），再点发送（要上传凭证，
// 前台）：拉取放开账号以后先轮到发送，后台的读排在它后面——用假网易收到请求的先后断言。
func TestE2EForegroundFirst(t *testing.T) {
	e := newE2E(t)
	v := e.approvedNew("前台优先那件", "前台")
	release := make(chan struct{})
	e.ne.with(func(f *e2eNetEase) { f.gate["GET items/categories/pe/{id}/incomes/"] = release })
	mark := e.ne.mark()
	ctx := context.Background()
	today := bjtime.Of(e.clock.Now())
	pulled := make(chan error, 1)
	go func() {
		_, err := e.mgr.DailyTotals(ctx, e.acc, "pe", e2eMaster, today, today)
		pulled <- err
	}()
	s := e.step("拉取的订单请求到了网易、占着账号")
	if got := <-e.ne.arrived; got != "GET items/categories/pe/{id}/incomes/" {
		s.fail("先到的应是订单请求：%s", got)
	}
	listed := make(chan error, 1)
	go func() {
		_, err := e.mgr.ListItems(ctx, e.acc, "pe")
		listed <- err
	}()
	waitQueued(t, 1)
	s = e.step("点发送（前台），排在后台的读后面")
	sub := fmt.Sprintf("/api/submissions/%d", v.ID)
	e.oc.reauth(e.op)
	e.oc.post(sub+"/send", map[string]any{"revision": v.Revision, "pause_before_commit": true}).wantStatus(http.StatusOK)
	if _, err := e.subs.RunSends(ctx); err != nil {
		t.Fatal(err)
	}
	waitQueued(t, 2)
	close(release)
	if err := <-pulled; err != nil {
		t.Fatalf("拉取：%v", err)
	}
	if err := <-listed; err != nil {
		t.Fatalf("读作品列表：%v", err)
	}
	e.subs.WaitSends()
	got := paths(e.ne.since(mark))
	s = e.step("请求的先后：订单 → 上传凭证（前台）→ 作品列表（后台）")
	token := slices.Index(got, "GET filepicker/file_token")
	list := slices.Index(got, "GET items/categories/pe/")
	s.check(len(got) > 2 && got[0] == "GET items/categories/pe/{id}/incomes/" && token == 1 && list > token, "订单、上传凭证、之后才是作品列表", got)
	v = e.subView(v.ID)
	s.check(v.Send.Phase == "awaiting_commit" && v.Send.FilesDone == 8, "照常传完、待确认", v.Send)
}

// 提审要排队确认时，"写完一分钟后读一次审核反馈"在确认后那次真的提审之后一分钟读（b117）：网易回 need_check_apply 那一次什么都
// 没写成，不排读；确认后再发写成了才排，reviews.Schedule 以最后一次写为准（留更晚的）。所以写完的同一轮里不读，一分钟后读到这一轮
// 的结果。（b116 时的现状：第一次就排了一次读，3 分钟后确认时早已到点，确认后的写再排时只留最早的，随即在同一轮里紧跟着写读掉了。）
func TestE2EReviewReadAfterQueuedApply(t *testing.T) {
	e := newE2E(t)
	v := e.send(e.approvedNew("排队提审那件", "排队提审"))
	listing, id := *v.Send.ListingID, v.Send.ItemID
	op := e.opStart(listing, map[string]any{"kind": "apply_review"})
	e.runWorks()
	e.clock.Advance(3 * time.Minute)
	e.oc.reauth(e.op)
	e.oc.post(fmt.Sprintf("/api/works/%d/operations/%d/confirm-queue", listing, op.ID), nil).wantStatus(http.StatusOK)
	mark := e.ne.mark()
	e.runWorks()
	s := e.step("确认后那次提审：同一轮里不读反馈")
	s.check(!slices.Contains(paths(e.ne.since(mark)), "GET items/categories/pe/{id}/feedback"), "写完紧跟着不读反馈", paths(e.ne.since(mark)))
	applied, _ := time.Parse(time.RFC3339Nano, e.ne.item(id)["apply_review_time"].(string))
	e.ne.setFeedback(id, e2eFeedback{OpTime: applied.Add(9 * time.Second), Rich: "<p>机审驳回</p>", PackCode: 41})
	e.ne.set(id, "status", "reject")
	e.clock.Advance(time.Minute + time.Second)
	mark = e.ne.mark()
	e.runWorks()
	s = e.step("一分钟后：读到这一轮的驳回")
	s.check(slices.Contains(paths(e.ne.since(mark)), "GET items/categories/pe/{id}/feedback"), "读了反馈", paths(e.ne.since(mark)))
	rv := e.review(e.oc, listing)
	s.check(rv.Latest != nil && rv.Latest.Status == "reject" && rv.Latest.HasFeedback, "这一轮驳回、有意见", rv.Latest)
}

// b119：一分钟内先提审、再撤回提审（两次都写到了网易）：读审核反馈发生在最后一次写（撤回）之后一分钟——第一次写之后一分钟到了也
// 不读。reviews.Schedule 改回"留更早的"时这一条红。
func TestE2EReviewReadAfterLastWrite(t *testing.T) {
	e := newE2E(t)
	e.ne.with(func(f *e2eNetEase) { f.queueFirst = false }) // 这一条不看排队确认
	v := e.send(e.approvedNew("先提审再撤回那件", "提审撤回"))
	listing := *v.Send.ListingID
	s := e.step("提审（写到网易）")
	op := e.opStart(listing, map[string]any{"kind": "apply_review"})
	e.runWorks()
	op = e.opGet(listing, op.ID)
	s.check(op.State == "done" && op.WrittenAt != nil, "提审 done", op)
	first := *op.WrittenAt
	s = e.step("不到一分钟撤回提审（又写了一次）")
	cancel := e.opStart(listing, map[string]any{"kind": "cancel_review"})
	e.runWorks()
	cancel = e.opGet(listing, cancel.ID)
	s.check(cancel.State == "done" && cancel.WrittenAt != nil && *cancel.WrittenAt-first < 60, "撤回 done、离提审不到一分钟", cancel)
	last := *cancel.WrittenAt
	s = e.step("第一次写之后一分钟：还不读")
	e.clock.Advance(time.Duration(first+61-e.clock.Now().Unix()) * time.Second)
	s.check(e.clock.Now().Unix() < last+60, "此刻还没到最后一次写之后一分钟", e.clock.Now().Unix()-last)
	mark := e.ne.mark()
	e.runWorks()
	s.check(!slices.Contains(paths(e.ne.since(mark)), "GET items/categories/pe/{id}/feedback"), "不读反馈", paths(e.ne.since(mark)))
	s = e.step("最后一次写之后一分钟：读")
	e.clock.Advance(time.Duration(last+61-e.clock.Now().Unix()) * time.Second)
	mark = e.ne.mark()
	e.runWorks()
	s.check(slices.Contains(paths(e.ne.since(mark)), "GET items/categories/pe/{id}/feedback"), "读了反馈", paths(e.ne.since(mark)))
}
