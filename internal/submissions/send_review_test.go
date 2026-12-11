package submissions

// r10 评审（发往网易）的修复（b78）：评审的复现改成断言正确的行为，另加列表延迟、作品名被规整、重读现状、核对字节、更新的核对、
// 详情插图地址这些情形。

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"arris/internal/catalog"
	"arris/internal/netease"
)

func (se *sendEnv) hide(ids ...string) {
	se.ne.mu.Lock()
	defer se.ne.mu.Unlock()
	se.ne.hidden = map[string]bool{}
	for _, id := range ids {
		se.ne.hidden[id] = true
	}
}

func (se *sendEnv) createdItems() []string {
	se.ne.mu.Lock()
	defer se.ne.mu.Unlock()
	var out []string
	for _, id := range se.ne.order {
		if strings.HasPrefix(id, "469900") {
			out = append(out, id)
		}
	}
	return out
}

func (se *sendEnv) sendColumn(id int64, col string) string {
	se.t.Helper()
	var v string
	if err := se.conn.QueryRow(`SELECT COALESCE(`+col+`, '') FROM submission_sends WHERE submission_id = ?`, id).Scan(&v); err != nil {
		se.t.Fatal(err)
	}
	return v
}

// H1：网易其实建成了（回 502），核对时作品列表还没出现它（列表延迟好几轮）：等够时间、两次有效核对之后放行再发；真的写之前再查
// 一遍——这时列表里出现了它，不写，回到结果不明，核对结果里列出它（同名、建立时刻晚于第一次写），只能算成功选中它。网易上只有
// 一件；基线还是第一次写之前的。
func TestRetryAfterListLagNoDuplicate(t *testing.T) {
	se := newSendEnv(t)
	se.ne.now = func() time.Time { return se.clock.Now().Add(2 * time.Second) }
	v := se.approvedNew(newOpts{free: true})
	se.ne.failWrites("applied502")
	se.mustSend(v.ID, false)
	se.run()
	created := se.createdItems()
	if len(created) != 1 {
		t.Fatalf("建了 %v", created)
	}
	before := se.sendColumn(v.ID, "items_before")
	se.hide(created...)
	v = se.get(se.op, v.ID)
	v, err := se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	if err != nil || len(v.Send.Check.Found) != 0 || v.Send.Check.CanRetry {
		t.Fatalf("列表还没出现：%+v %v", v.Send.Check, err)
	}
	se.clock.Advance(RetryWaitNew)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	se.clock.Advance(RetryCheckGap)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	if !v.Send.Retry.Allowed {
		t.Fatalf("两次有效核对：%+v", v.Send.Retry)
	}
	v, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", true)
	if err != nil {
		t.Fatal(err)
	}
	se.hide() // 写之前列表里出现了
	v, _ = se.s.Commit(se.ctx, se.op, v.ID, v.Revision)
	se.run()
	v = se.get(se.op, v.ID)
	if v.State != StateUnknown || v.Send.ErrorCode != "new_items_found" || se.ne.writeCount() != 1 || len(se.createdItems()) != 1 {
		t.Fatalf("写之前再查：%s %+v，写了 %d 次，建了 %v", v.State, v.Send, se.ne.writeCount(), se.createdItems())
	}
	if c := v.Send.Check; c == nil || c.Outcome != CheckFound || len(c.Found) != 1 || c.Found[0].ItemID != created[0] || !c.Found[0].SameName ||
		!c.Found[0].AfterWrite || c.Found[0].CreateTime == "" || v.Send.Retry.Blocked != "found_on_netease" || v.Send.Retry.Allowed || v.Can.SendRetry {
		t.Fatalf("核对结果：%+v %+v", v.Send.Check, v.Send.Retry)
	}
	if got := se.sendColumn(v.ID, "items_before"); got != before || strings.Contains(got, created[0]) {
		t.Fatalf("基线被改了：%s → %s", before, got)
	}
	_, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", true)
	wantCode(t, err, "found_on_netease")
	if v, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, created[0], false); err != nil || v.State != StateSent ||
		v.Send.ItemID != created[0] {
		t.Fatalf("算成功：%v %+v", err, v.Send)
	}
}

// H1：再发的那次写之前，列表里出现了不在基线里、不同名的作品（同一个账号在网页上建了别的）：同样不写，交给人看。
func TestRetryBlockedByUnrelatedNewWork(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	se.ne.failWrites("502")
	se.mustSend(v.ID, false)
	se.run()
	se.clock.Advance(RetryWaitNew)
	v = se.get(se.op, v.ID)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	se.clock.Advance(RetryCheckGap)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	v, err := se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", true)
	if err != nil {
		t.Fatal(err)
	}
	se.ne.putItem("4600000000000000777", `{"item_id":"4600000000000000777","item_name":"网页上建的别的","status":"init"}`)
	v, _ = se.s.Commit(se.ctx, se.op, v.ID, v.Revision)
	se.run()
	v = se.get(se.op, v.ID)
	if v.State != StateUnknown || v.Send.ErrorCode != "new_items_found" || se.ne.writeCount() != 1 || len(v.Send.Check.Found) != 1 ||
		v.Send.Check.Found[0].SameName {
		t.Fatalf("%s %+v %+v", v.State, v.Send, v.Send.Check)
	}
}

// H1：网易回了 ok、作品编号已经落库，进程在收尾之前被杀：重启后结果不明；核对直接给出落库的编号（不读列表），只能算成功；
// 再发 409 item_created；发送前检查也挡 item_created。
func TestKnownItemIDNotRetryable(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	se.mustSend(v.ID, false)
	se.run()
	v = se.get(se.op, v.ID)
	itemID := v.Send.ItemID
	se.exec(`UPDATE submissions SET state = 'sending', ended_at = NULL WHERE id = ?`, v.ID)
	se.exec(`UPDATE submission_sends SET phase = 'writing', result = NULL, finished_at = NULL WHERE submission_id = ?`, v.ID)
	se.restart()
	se.run()
	se.hide(se.createdItems()...)
	v = se.get(se.op, v.ID)
	v, err := se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	if err != nil || v.State != StateUnknown || v.Send.Check.Outcome != CheckCreated || len(v.Send.Check.Found) != 1 ||
		v.Send.Check.Found[0].ItemID != itemID || !v.Send.Check.Found[0].Recorded || v.Send.Check.CanRetry || !v.Send.Check.CanMarkSent ||
		v.Send.Retry.Blocked != "item_created" {
		t.Fatalf("核对：%s %+v %+v %v", v.State, v.Send.Check, v.Send.Retry, err)
	}
	se.clock.Advance(time.Hour)
	_, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", true)
	wantCode(t, err, "item_created")
	_, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, "4600000000000000099", false)
	wantCode(t, err, "bad_item_id")
	if v, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, "", false); err != nil || v.State != StateSent || v.Send.ItemID != itemID ||
		se.ne.writeCount() != 1 {
		t.Fatalf("算成功：%v %+v", err, v.Send)
	}
	// 编号已落库、状态被弄回已批准（不该出现）：发送前检查挡住。
	se.exec(`UPDATE submissions SET state = 'approved', ended_at = NULL WHERE id = ?`, v.ID)
	err = se.s.CheckSendAction(se.ctx, se.op, v.ID, se.get(se.op, v.ID).Revision, SendActionSend)
	var be *SendBlockedError
	if !errors.As(err, &be) || !slices.Contains(be.Codes, "item_created") {
		t.Fatalf("发送前检查：%v", err)
	}
}

// M1：回复带了作品编号又要排队确认：先落库、按建成处理（sent），不再发新建；没带编号的进等确认排队（当结果不明）。
func TestNeedCheckApplyWithItemID(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	se.mustSend(v.ID, true)
	se.run()
	se.exec(`UPDATE submission_sends SET phase = 'writing' WHERE submission_id = ?`, v.ID)
	sub, _ := load(se.ctx, se.conn, v.ID)
	se.s.writeOK(se.ctx, sub, &netease.WriteResult{Outcome: netease.WriteOK, Status: "ok",
		Data: json.RawMessage(`{"item_id":4699000000000077777,"need_check_apply":true,"queue_length":41}`)})
	v = se.get(se.op, v.ID)
	if v.State != StateSent || v.Send.ItemID != "4699000000000077777" || se.ne.writeCount() != 0 || v.Can.SendConfirmQueue {
		t.Fatalf("%s %+v", v.State, v.Send)
	}
	var detail string
	_ = se.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = ? AND target = ?`, ActionSent, itoa(v.ID)).Scan(&detail)
	if !strings.Contains(detail, `"need_check_apply":true`) {
		t.Fatalf("审计：%s", detail)
	}
}

// 回执的 body：带 < > &、中文、反斜杠、\u 转义、U+2028、首尾空格的原文，存进库、取出、拼进正文，网易解开正文拿到的字符串和原文
// 逐字节相同（r10 的复现，原样留作回归）。
func TestReceiptBodyByteExact(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	files, _ := filesOf(se.ctx, se.conn, v.ID)
	need := sendFiles(&v.Submission, files[v.ID])
	weird := []string{
		`{"url": "https://x19.fp.ps.netease.com/file/a?x=1&y=<2>", "mime": "image/png", "fsize": 10, "md5": "ab"}`,
		`{"url": "https://pfp.ps.netease.com/file/中文\路径", "note": "中文", "mime": "application/zip", "fsize": 3, "md5": "cd"}`,
		"{\"url\": \"https://fp.ps.netease.com/file/b\", \"sep\": \"\u2028 \u2029\", \"esc\": \"\\u0041\", \"mime\": \"image/png\", \"fsize\": 1, \"md5\": \"ef\"}",
		` {"url": "https://fp.ps.netease.com/file/c", "mime": "image/png", "fsize": 1, "md5": "gh"} `,
	}
	orig := map[string]bool{}
	for i, f := range need {
		body := weird[i%len(weird)]
		orig[body] = true
		if err := se.s.saveReceipt(se.ctx, v.ID, f, netease.Receipt{Body: body, FileType: f.FileType, Sign: "SIG", URL: "https://x19.fp.ps.netease.com/file/z"}); err != nil {
			t.Fatal(err)
		}
	}
	rec, _ := loadReceipts(se.ctx, se.conn, v.ID)
	in, err := se.s.bodyInput(se.ctx, &v.Submission, need, rec[v.ID], false, false)
	if err != nil {
		t.Fatal(err)
	}
	out, err := se.s.buildBody(in)
	if err != nil {
		t.Fatal(err)
	}
	var walk func(x any)
	got := []string{}
	walk = func(x any) {
		switch y := x.(type) {
		case map[string]any:
			if b, ok := y["body"].(string); ok && y["sign"] != nil {
				got = append(got, b)
				return
			}
			for _, e := range y {
				walk(e)
			}
		case []any:
			for _, e := range y {
				walk(e)
			}
		}
	}
	var m any
	if err := json.Unmarshal(out.Body, &m); err != nil {
		t.Fatal(err)
	}
	walk(m)
	if len(got) != len(need) {
		t.Fatalf("正文里 %d 个回执，要 %d 个", len(got), len(need))
	}
	for _, g := range got {
		if !orig[g] {
			t.Errorf("解开后对不上原文：%q", g)
		}
	}
	if !strings.Contains(string(out.Body), `&y=<2>`) {
		t.Fatal("& < > 被转义了")
	}
}

// M3：草稿里预填了 info（没动），网页上有人改了 info，提交人重读现状——资料里的 info 跟着新现状走；审批、发送时 info 不算这份
// 提交改的键，发出去的是网页上的新介绍；预览没有 drifted。
func TestRefreshedSnapshotKeepsWebEdit(t *testing.T) {
	se := newSendEnv(t)
	se.ne.putItem(item1, detailFor(item1))
	se.manualBases = true
	sub := se.newDraft(se.owner, KindUpdate, 1)
	se.runBases()
	se.mustSave(se.owner, sub.ID, rawPatch(FieldUpdateSummary, `"只改了更新纪要"`))
	se.ne.putItem(item1, strings.Replace(detailFor(item1), `<p>原来的介绍</p>`, `<p>网页上刚改的介绍</p>`, 1))
	se.clock.Advance(time.Hour)
	if _, err := se.s.RefreshBase(se.ctx, se.owner, sub.ID); err != nil {
		t.Fatal(err)
	}
	se.runBases()
	if cur := se.get(se.owner, sub.ID); cur.Form.str(FieldInfo) != "<p>网页上刚改的介绍</p>" || len(cur.Blockers) != 0 {
		t.Fatalf("重读之后：%s %v", cur.Form[FieldInfo], cur.Blockers)
	}
	se.exec(`UPDATE submissions SET state = 'approved', revision = revision + 1 WHERE id = ?`, sub.ID)
	v := se.get(se.op, sub.ID)
	p, _ := se.s.Preview(se.ctx, se.op, v.ID)
	if !slices.Equal(p.ChangedKeys, []string{"update_summary"}) || len(p.Drifted) != 0 {
		t.Fatalf("预览：%v %+v", p.ChangedKeys, p.Drifted)
	}
	se.mustSend(v.ID, false)
	se.run()
	var m map[string]json.RawMessage
	_ = json.Unmarshal(se.ne.lastWrite().body, &m)
	if string(m["info"]) != `"<p>网页上刚改的介绍</p>"` {
		t.Fatalf("发出去的 info：%s", m["info"])
	}
}

// M3：用户改过的键重读之后保留（网页上也改了它：预览的 drifted 标出会盖掉）；没改过的跟着走；前置与主副包这几个键同样（主包换了
// 跟着走，发的时候 dlc_info 原样带回，不读主包）。
func TestRefreshKeepsUserEditsAndFollowsOthers(t *testing.T) {
	withDLCWrite(t) // 已是副包的作品：开关关着时不让更新（r11 P4，见 TestDLCRoundtripBlocked）
	se := newSendEnv(t)
	se.dlcWorks()
	se.ne.putItem(item1, slaveDetail(item1, masterItem))
	se.manualBases = true
	sub := se.newDraft(se.owner, KindUpdate, 1)
	se.runBases()
	se.mustSave(se.owner, sub.ID, rawPatch(FieldInfo, `"<p>我写的介绍</p>"`, FieldUpdateSummary, `"改了介绍"`))
	other := "4600000000000000051"
	web := strings.Replace(slaveDetail(item1, other), `<p>原来的介绍</p>`, `<p>网页上的介绍</p>`, 1)
	se.ne.putItem(item1, strings.Replace(web, `"mod_version":"2.7"`, `"mod_version":"3.9"`, 1))
	se.clock.Advance(time.Hour)
	if _, err := se.s.RefreshBase(se.ctx, se.owner, sub.ID); err != nil {
		t.Fatal(err)
	}
	se.runBases()
	cur := se.get(se.owner, sub.ID)
	if cur.Form.str(FieldInfo) != "<p>我写的介绍</p>" || cur.Form.str(FieldModVersion) != "3.9" || cur.Form.str(FieldDLCMaster) != other {
		t.Fatalf("重读之后：%s", cur.Form)
	}
	se.exec(`UPDATE submissions SET state = 'approved', revision = revision + 1 WHERE id = ?`, sub.ID)
	v := se.get(se.op, sub.ID)
	p, _ := se.s.Preview(se.ctx, se.op, v.ID)
	if !slices.Equal(p.ChangedKeys, []string{"info", "update_summary"}) ||
		!slices.ContainsFunc(p.Drifted, func(d DriftKey) bool { return d.Key == FieldInfo && d.Overwritten }) {
		t.Fatalf("预览：%v %+v", p.ChangedKeys, p.Drifted)
	}
	se.ne.mu.Lock()
	reads := se.ne.reads
	se.ne.mu.Unlock()
	se.mustSend(v.ID, false)
	se.run()
	if v = se.get(se.op, v.ID); v.State != StateSent {
		t.Fatalf("%s %+v", v.State, v.Send)
	}
	var m map[string]json.RawMessage
	_ = json.Unmarshal(se.ne.lastWrite().body, &m)
	if string(m["info"]) != `"<p>我写的介绍</p>"` || string(m["mod_version"]) != `"3.9"` || !strings.Contains(string(m["dlc_info"]), other) {
		t.Fatalf("发出去的：%s %s %s", m["info"], m["mod_version"], m["dlc_info"])
	}
	se.ne.mu.Lock()
	defer se.ne.mu.Unlock()
	if got := se.ne.reads - reads; got != 3 { // 传完文件读一次、写之前读一次、收尾读一次；没读主包
		t.Fatalf("读了 %d 次详情", got)
	}
}

// M3：草稿里要求了重读、还没读到就提交审批了（读到时不能改资料）——资料不跟着走，但"改了哪些键"按预填所依据的现状算：发出去
// 的 info 是网页上的新值，预览的 drifted 标出它（不会被盖掉）。
func TestRefreshLandingAfterSubmit(t *testing.T) {
	se := newSendEnv(t)
	se.ne.putItem(item1, detailFor(item1))
	se.manualBases = true
	sub := se.newDraft(se.owner, KindUpdate, 1)
	se.runBases()
	v := se.mustSave(se.owner, sub.ID, rawPatch(FieldUpdateSummary, `"只改了更新纪要"`))
	se.ne.putItem(item1, strings.Replace(detailFor(item1), `<p>原来的介绍</p>`, `<p>网页上刚改的介绍</p>`, 1))
	se.clock.Advance(time.Hour)
	if _, err := se.s.RefreshBase(se.ctx, se.owner, sub.ID); err != nil {
		t.Fatal(err)
	}
	v = se.get(se.owner, sub.ID)
	if _, err := se.s.Submit(se.ctx, se.owner, sub.ID, v.Revision); err != nil {
		t.Fatal(err)
	}
	se.runBases()
	if cur := se.get(se.owner, sub.ID); cur.Form.str(FieldInfo) != "<p>原来的介绍</p>" || cur.State != StatePending {
		t.Fatalf("提交审批之后读到的不动资料：%s %s", cur.State, cur.Form[FieldInfo])
	}
	se.exec(`UPDATE submissions SET state = 'approved', revision = revision + 1 WHERE id = ?`, sub.ID)
	v = se.get(se.op, sub.ID)
	p, _ := se.s.Preview(se.ctx, se.op, v.ID)
	if !slices.Equal(p.ChangedKeys, []string{"update_summary"}) ||
		!slices.ContainsFunc(p.Drifted, func(d DriftKey) bool { return d.Key == FieldInfo && !d.Overwritten }) {
		t.Fatalf("预览：%v %+v", p.ChangedKeys, p.Drifted)
	}
	se.mustSend(v.ID, false)
	se.run()
	var m map[string]json.RawMessage
	_ = json.Unmarshal(se.ne.lastWrite().body, &m)
	if string(m["info"]) != `"<p>网页上刚改的介绍</p>"` {
		t.Fatalf("发出去的 info：%s", m["info"])
	}
}

// 写之后新出现的作品：不在基线里的、建立时刻晚于第一次写的都列出；作品名规整过（全角半角、空白、大小写、实体）再比同名，同名的
// 排前面，再按建立时刻从新到旧。
func TestNewWorksAndNames(t *testing.T) {
	for a, b := range map[string]string{" 青铜重工：奇思联动 ": "青铜重工：奇思联动", "ＡＢＣ　齿轮": "abc 齿轮", "A&amp;B": "a&b", "a\t\nb": "a b"} {
		if normName(a) != normName(b) {
			t.Errorf("%q 和 %q 应当同名", a, b)
		}
	}
	first := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC).Unix()
	works := []catalog.RemoteItem{
		{ItemID: "4600000000000000001", Name: "青铜重工：奇思联动", CreateTime: "2025-01-01T00:00:00.000000+00:00"}, // 基线里的旧同名
		{ItemID: "4600000000000000002", Name: "别的", CreateTime: "2026-12-09T10:05:00.000000+00:00"},
		{ItemID: "4600000000000000003", Name: "　青铜重工：奇思联动 ", CreateTime: "2026-12-09T10:01:00.000000+00:00"},
		{ItemID: "4600000000000000004", Name: "基线里但建得晚", CreateTime: "2026-12-09 18:02:00"}, // 北京时间
		{ItemID: "4600000000000000005", Name: "没有时刻"},
	}
	got := newWorks(works, []string{"4600000000000000001", "4600000000000000004"}, first, "青铜重工：奇思联动")
	var ids []string
	for _, it := range got {
		ids = append(ids, it.ItemID[len(it.ItemID)-1:])
	}
	if strings.Join(ids, ",") != "3,2,4,5" || !got[0].SameName || !got[0].AfterWrite || got[3].AfterWrite || !got[2].AfterWrite {
		t.Fatalf("%+v", got)
	}
	if all, same := workIDs(works, "ＡＢＣ"); len(all) != 5 || len(same) != 0 {
		t.Fatalf("%v %v", all, same)
	}
}

// L2：传之前再核一次文件（和入库时不一样了不传，file_changed）；资源包回执里的 md5 和传出去的对不上算没传成（换凭证重传，3 次
// 都不对 upload_failed，不存回执）。
func TestUploadVerifiesBytes(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	se.mustSend(v.ID, true)
	truncateFile(t, se.env, v.Files[0].Path, 3) // 批准之后、传之前文件被换了
	se.run()
	if v = se.get(se.op, v.ID); v.State != StateFailed || v.Send.ErrorCode != "file_changed" || len(se.ne.uploaded()) != 0 {
		t.Fatalf("文件变了：%s %+v", v.State, v.Send)
	}
	se2 := newSendEnv(t)
	v2 := se2.approvedNew(newOpts{free: true})
	se2.ne.badMD5 = map[string]bool{"zip": true}
	se2.mustSend(v2.ID, true)
	se2.run()
	rec, _ := loadReceipts(se2.ctx, se2.conn, v2.ID)
	if v2 = se2.get(se2.op, v2.ID); v2.State != StateFailed || v2.Send.ErrorCode != "upload_failed" || !strings.Contains(v2.Send.Reason, "md5") ||
		len(se2.ne.uploaded()) != maxUploadAttempts || len(rec[v2.ID]) != 0 {
		t.Fatalf("md5 对不上：%s %+v，传了 %d 次", v2.State, v2.Send, len(se2.ne.uploaded()))
	}
}

// 真机（2026-12-09）：公开主机的图片回执里的 md5、fsize 不是传出去的那些字节的（文件服务器重新处理过图片）——图片、视频封面、
// 详情插图、授权证明、视频不拿 md5 判成败，fsize 不一样也不算失败：回执照常存下，接着写作品。资源包照旧比 md5。
func TestUploadNonPackageIgnoresMD5(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true, video: true, proof: true, detail: true})
	se.ne.badMD5 = map[string]bool{"image": true, "video": true}
	se.ne.badFSize = map[string]bool{"image": true, "video": true}
	se.ne.fileHosts = map[string]string{"video": "vod.example.126.net"} // 视频回执的地址不在白名单的主机上：不算失败
	se.mustSend(v.ID, false)
	se.run()
	rec, _ := loadReceipts(se.ctx, se.conn, v.ID)
	if v = se.get(se.op, v.ID); v.State != StateSent || len(rec[v.ID]) != len(v.Files) || len(se.ne.uploaded()) != len(v.Files) {
		t.Fatalf("图片、视频的 md5 不同：%s %+v，传了 %d 次，回执 %d 个", v.State, v.Send, len(se.ne.uploaded()), len(rec[v.ID]))
	}
	hosts := 0
	for _, r := range rec[v.ID] {
		if r.FSize <= 0 {
			t.Fatalf("回执的 fsize：%+v", r)
		}
		if strings.HasPrefix(r.URL, "https://vod.example.126.net/") {
			hosts++
		}
	}
	if hosts != 1 {
		t.Fatalf("视频的回执：%d", hosts)
	}
}

// 回执的检查：资源包以外的没有地址、地址不是 https、fsize 不是正数 → 这一次不算、换凭证重传（3 次都这样 upload_failed）；
// 详情插图的地址不在白名单 → 不重传、失败，别的文件不在白名单不算失败。资源包只比 md5（大小写不论，回执里没有 md5 不比）。
func TestUploadReceiptShape(t *testing.T) {
	sf := sendFile{File: File{Name: "3.png", Role: RoleImage}, FileType: "image"}
	for body, want := range map[string]string{
		`{"url": "", "fsize": 10, "md5": "0"}`:                                    "回执里没有地址",
		`{"url": "http://x19.fp.ps.netease.com/file/1", "fsize": 9}`:              "回执里的地址不是 https",
		`{"url": "https://x19.fp.ps.netease.com/file/1", "fsize": 0, "md5": "0"}`: "回执里的 fsize 不是正数",
		`{"url": "https://x19.fp.ps.netease.com/file/1", "fsize": 9, "md5": "0"}`: "",
		`{"url": "https://v.example.126.net/file/1", "fsize": 9}`:                 "", // 主机不在白名单：宣传图不算失败
	} {
		rec, _ := netease.ReceiptOf(body, "image", "s")
		if retry, fatal := checkReceipt(sf, rec, body, "1"); retry != want || fatal != "" {
			t.Errorf("%s：%q %q", body, retry, fatal)
		}
	}
	rec, _ := netease.ReceiptOf(`{"url": "https://cdn.example.com/1", "fsize": 9}`, "image", "s")
	detail := sendFile{File: File{Name: "d.png", Role: RoleDetailImage}, FileType: "image"}
	if retry, fatal := checkReceipt(detail, rec, "{}", "1"); retry != "" || !strings.Contains(fatal, "详情插图「d.png」") || !strings.Contains(fatal, "白名单") {
		t.Errorf("详情插图的白名单：%q %q", retry, fatal)
	}
	if h := receiptHost("https://V.Example.126.net:443/a/b?c=1"); h != "v.example.126.net" {
		t.Errorf("主机：%q", h)
	}
	zip := sendFile{File: File{Name: "a.zip", Role: RolePackage}, FileType: "zip_package"}
	for body, want := range map[string]string{
		`{"url": "", "fsize": 0, "md5": "abc"}`: "",
		`{"url": "", "fsize": 0}`:               "资源包的回执里没有 md5", // r12 R4
		`{"url": "", "fsize": 0, "md5": "abd"}`: "回执里的 md5 和传出去的对不上",
	} {
		rec, _ := netease.ReceiptOf(body, "zip_package", "s")
		if retry, fatal := checkReceipt(zip, rec, body, "ABC"); retry != want || fatal != "" {
			t.Errorf("资源包 %s：%q %q", body, retry, fatal)
		}
	}
}

// 传文件失败（upload_failed）之后再发一次：从已有的回执接着传，已经传成的资源包不再传。
func TestResendAfterUploadFailedKeepsReceipts(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	se.ne.mu.Lock()
	for n := 2; n < 2+maxUploadAttempts; n++ {
		se.ne.uploadFails[n] = "503" // 资源包传成，第一张图传 3 次都 503
	}
	se.ne.mu.Unlock()
	se.mustSend(v.ID, true)
	se.run()
	rec, _ := loadReceipts(se.ctx, se.conn, v.ID)
	if v = se.get(se.op, v.ID); v.State != StateFailed || v.Send.ErrorCode != "upload_failed" || len(rec[v.ID]) != 1 {
		t.Fatalf("第一次：%s %+v，回执 %d 个", v.State, v.Send, len(rec[v.ID]))
	}
	before := se.ne.uploaded()
	se.mustSend(v.ID, true)
	se.run()
	after := se.ne.uploaded()[len(before):]
	rec, _ = loadReceipts(se.ctx, se.conn, v.ID)
	if st, ph := se.phase(v.ID); st != StateSending || ph != PhaseAwaitingCommit || len(after) != len(v.Files)-1 || len(rec[v.ID]) != len(v.Files) {
		t.Fatalf("再发：%s %s，这次传了 %d 个、回执 %d 个", st, ph, len(after), len(rec[v.ID]))
	}
	for _, u := range after {
		if strings.HasSuffix(u.name, ".zip") {
			t.Fatalf("资源包又传了一次：%+v", u)
		}
	}
}

// L4：详情插图换成的地址只认 https、x19.fp.ps.netease.com 或 *.netease.com；回执里的地址不对按上传失败（不存回执）。别的文件
// （宣传图、视频、封面、授权证明）的回执地址在别的主机上不算失败（交给网易的是回执本身）。
func TestDetailImageURLWhitelist(t *testing.T) {
	for u, ok := range map[string]bool{"https://x19.fp.ps.netease.com/file/a.png": true, "https://fp.ps.netease.com/x": true,
		"http://x19.fp.ps.netease.com/a": false, "https://netease.com.evil.example/a": false, "https://evil.example/a.netease.com": false,
		"https://x19.fp.ps.netease.com:8443/a": false, "https://u@x19.fp.ps.netease.com/a": false, `https://x19.fp.ps.netease.com/a"onerror=x`: false,
		"https://.netease.com/a": false} {
		if detailImageURLOK(u) != ok {
			t.Errorf("%s：want %v", u, ok)
		}
	}
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true, detail: true})
	se.ne.fileURL = "https://cdn.example.com/x.png"
	se.mustSend(v.ID, true)
	se.run()
	rec, _ := loadReceipts(se.ctx, se.conn, v.ID)
	if v = se.get(se.op, v.ID); v.State != StateFailed || v.Send.ErrorCode != "upload_failed" || !strings.Contains(v.Send.Reason, "详情插图") ||
		!strings.Contains(v.Send.Reason, "白名单") {
		t.Fatalf("%s %+v", v.State, v.Send)
	}
	images := 0
	for _, f := range v.Files {
		_, ok := rec[v.ID][f.ID]
		switch {
		case f.Role == RoleDetailImage && ok:
			t.Fatalf("详情插图的回执存了")
		case f.Role == RoleImage && ok:
			images++ // 宣传图的地址在别的主机上：照常存下
		}
	}
	if images == 0 {
		t.Fatal("宣传图的回执一个都没存")
	}
}

// L3：更新的核对——版本涨了、值都在：生效了，只能算成功；版本没变、值都没生效：等够 10 分钟、那之后核对过、带确认字段才能再发；
// 版本涨了但值对不上（部分生效）：只能算成功。
func TestUpdateCheckOutcomes(t *testing.T) {
	unknown := func(fail string) (*sendEnv, *View) {
		se := newSendEnv(t)
		v := se.approvedUpdate()
		se.ne.failWrites(fail)
		se.mustSend(v.ID, false)
		se.run()
		return se, se.get(se.op, v.ID)
	}
	se, v := unknown("applied502")
	v, err := se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	if err != nil || v.Send.Check.Outcome != CheckApplied || v.Send.Check.CanRetry || v.Send.Retry.Blocked != "update_applied" || v.Send.Check.Compared != 2 {
		t.Fatalf("生效了：%+v %+v %v", v.Send.Check, v.Send.Retry, err)
	}
	se.clock.Advance(time.Hour)
	_, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", true)
	wantCode(t, err, "update_applied")
	if v, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, "", false); err != nil || v.State != StateSent {
		t.Fatalf("算成功：%v", err)
	}

	se, v = unknown("502")
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	if v.Send.Check.Outcome != CheckNotApplied || v.Send.Retry.Blocked != "retry_too_soon" || len(v.Send.Check.Diffs) != 2 {
		t.Fatalf("没生效：%+v %+v", v.Send.Check, v.Send.Retry)
	}
	se.clock.Advance(RetryWaitUpdate)
	_, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", true)
	wantCode(t, err, "checks_required") // 核对是在等够时间之前做的
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	_, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", false)
	wantCode(t, err, "confirmation_required")
	if v, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", true); err != nil || v.Send.Phase != PhaseAwaitingCommit {
		t.Fatalf("再发：%v", err)
	}

	se, v = unknown("502")
	se.ne.mu.Lock()
	se.ne.items[item1] = strings.Replace(se.ne.items[item1], `"item_version":"1.2"`, `"item_version":"1.3"`, 1)
	se.ne.mu.Unlock()
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	se.clock.Advance(time.Hour)
	if v = se.get(se.op, v.ID); v.Send.Check.Outcome != CheckPartial || v.Send.Retry.Blocked != "update_partial" || v.Send.Retry.Allowed || v.Can.SendRetry {
		t.Fatalf("部分生效：%+v %+v", v.Send.Check, v.Send.Retry)
	}
}

// 提示：新建只有封面、没有视频时封面不传；网易回复截短不切在字的中间；预览给出实际发出的正文（签名打码）；发起人的账号删了
// 时 started_by_deleted 为真。
func TestSendReviewHints(t *testing.T) {
	se := newSendEnv(t)
	draft := se.newDraft(se.owner, KindNew, 0)
	se.mustUpload(se.owner, draft.ID, RolePackage, nil, "a.zip", zipBytes(t, map[string]string{"manifest.json": "{}"}))
	se.mustUpload(se.owner, draft.ID, RoleVideoCover, nil, "c.png", pngBytes(t, VideoCoverWidth, VideoCoverHeight))
	files, _ := filesOf(se.ctx, se.conn, draft.ID)
	if got := sendFiles(&draft.Submission, files[draft.ID]); len(got) != 1 || got[0].Role != RolePackage {
		t.Fatalf("没有视频的封面也要传：%+v", got)
	}
	se.exec(`UPDATE submissions SET state = 'cancelled', ended_at = 1 WHERE id = ?`, draft.ID)
	v := se.approvedNew(newOpts{free: true})
	if truncUTF8("中文", 4) != "中" || truncUTF8("ab", 4) != "ab" {
		t.Fatal("截短")
	}
	p, _ := se.s.Preview(se.ctx, se.op, v.ID)
	if string(p.SentBody) != "null" {
		t.Fatalf("没写过：%s", p.SentBody)
	}
	se.mustSend(v.ID, false)
	se.run()
	v = se.get(se.op, v.ID)
	if v.State != StateSent || v.Send.StartedByDeleted || v.Send.StartedBy == nil {
		t.Fatalf("%s %+v", v.State, v.Send)
	}
	p, _ = se.s.Preview(se.ctx, se.op, v.ID)
	sign := se.ne.uploaded()[0].sign
	if !strings.Contains(string(p.SentBody), `"sign":"<签名>"`) || strings.Contains(string(p.SentBody), sign) ||
		!strings.Contains(string(p.SentBody), `"item_name":"青铜重工：奇思联动"`) {
		t.Fatalf("发出去的正文：%s", p.SentBody)
	}
	se.exec(`UPDATE submission_sends SET started_by = NULL WHERE submission_id = ?`, v.ID)
	if v = se.get(se.op, v.ID); !v.Send.StartedByDeleted || v.Send.StartedBy != nil {
		t.Fatalf("账号删了：%+v", v.Send)
	}
}

// 2.5 的作品操作和发送共用"这个账号在写"：同一个账号有作品操作排着、在发时，发送 409 send_busy。
func TestSendBusyWithWorkOperation(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	se.exec(`INSERT INTO work_operations (listing_id, account_id, platform, item_id, kind, state, created_at, updated_at)
		VALUES (3, 1, 'pe', '4600000000000000003', 'apply_review', 'writing', 0, 0)`)
	_, err := se.s.Send(se.ctx, se.op, v.ID, v.Revision, true)
	wantCode(t, err, "send_busy")
	se.exec(`UPDATE work_operations SET state = 'done'`)
	se.mustSend(v.ID, true)
}
