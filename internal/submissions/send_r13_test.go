package submissions

// r13 评审（复查四，评 2d570a9）的修复（b94）：账号名下未了结的新建那一套（N1～N5）。复现搬自 r13 的探针，断言改成正确的行为。

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func (se *sendEnv) imageURLOf(id int64) string {
	se.t.Helper()
	rec, _ := loadReceipts(se.ctx, se.conn, id)
	for _, r := range rec[id] {
		if r.FileType == "image" && r.URL != "" {
			return r.URL
		}
	}
	se.t.Fatal("没有图片回执")
	return ""
}

// N1（原 TestR13SameWorkDuplicateAfterOriginalResolved）：A 的新建要求排队（其实建成了 twin）；同一个包的 B 写之前认出 twin——
// 人先在 A 上算成功并选中 twin（那一条随 A 了结），B 再核对不是 none：matched、found 是 twin、claimed，不能算成功、不能再发
// （same_work_claimed），只能放弃；B 再发往网易（重新发送）也被挡：这个包已经由 A 建成了作品（package_already_created）。
func TestSameWorkClaimedAfterOriginalResolved(t *testing.T) {
	se := newSendEnv(t)
	a := se.approvedNew(newOpts{free: true, pkg: "同一个包"})
	se.ne.failWrites("need_check")
	se.mustSend(a.ID, false)
	se.run()
	twin := "4699000000000066666"
	se.ne.putItem(twin, `{"item_id":"`+twin+`","item_name":"青铜重工：奇思联动","status":"init","channel":[{"channel_id":3,"channel_url":"`+
		se.imageURLOf(a.ID)+`"}]}`)
	b := se.approvedNew(newOpts{free: true, pkg: "同一个包"})
	se.mustSend(b.ID, false)
	se.run()
	a = se.get(se.op, a.ID)
	a, _ = se.s.Check(se.ctx, se.op, a.ID, a.Revision)
	if _, err := se.s.Resolve(se.ctx, se.op, a.ID, a.Revision, ResolveSent, twin, false); err != nil {
		t.Fatalf("A 算成功：%v", err)
	}
	b = se.get(se.op, b.ID)
	b, err := se.s.Check(se.ctx, se.op, b.ID, b.Revision)
	if err != nil {
		t.Fatal(err)
	}
	c := b.Send.Check
	if c.Outcome != CheckMatched || len(c.Found) != 1 || c.Found[0].ItemID != twin || !c.UncertainCreate.Claimed || c.CanMarkSent ||
		b.Send.Retry.Blocked != "same_work_claimed" || b.Can.SendRetry || b.Can.SendDifferentWork {
		t.Fatalf("B 核对：%+v %+v", c, b.Send.Retry)
	}
	// b103：一句话说清（不套括号、不重复开头）。
	if want := "这个资源包已经由提交 #" + itoa(a.ID) + " 建成了作品 …6666：只能放弃"; b.Send.Retry.Reason != want {
		t.Fatalf("说明：%q want %q", b.Send.Retry.Reason, want)
	}
	for _, d := range []string{ResolveSent, ResolveDifferentWork} {
		_, err = se.s.Resolve(se.ctx, se.op, b.ID, b.Revision, d, "", true)
		wantCode(t, err, "same_work_claimed")
	}
	_, err = se.s.Resolve(se.ctx, se.op, b.ID, b.Revision, ResolveRetry, "", true)
	wantCode(t, err, "same_work_claimed")
	if b, err = se.s.Resolve(se.ctx, se.op, b.ID, b.Revision, ResolveAbandon, "", true); err != nil || b.State != StateCancelled {
		t.Fatalf("放弃：%v", err)
	}
	if se.ne.writeCount() != 1 {
		t.Fatalf("写了 %d 次", se.ne.writeCount())
	}
}

// N1 更通用的一道：同账号已经传到网易（sent）的新建用过同一个资源包——发送前检查、预览按 SHA-256 挡（package_already_created），
// 带 confirmed_same_package 才放行（审计记下）；写之前再按资源包回执的 md5 比一次（人放行过的照写）。
func TestPackageAlreadyCreated(t *testing.T) {
	se := newSendEnv(t)
	a := se.approvedNew(newOpts{free: true, pkg: "同一个包"})
	se.mustSend(a.ID, false)
	se.run()
	if a = se.get(se.op, a.ID); a.State != StateSent {
		t.Fatalf("A：%s", a.State)
	}
	b := se.approvedNew(newOpts{free: true, pkg: "同一个包"})
	p, _ := se.s.Preview(se.ctx, se.op, b.ID)
	if !slices.Contains(p.Blockers, "package_already_created") || !strings.Contains(p.BlockerDetails["package_already_created"], "在发送的确认框里勾选") ||
		strings.Contains(p.BlockerDetails["package_already_created"], "confirmed_") {
		t.Fatalf("预览：%v", p.Blockers)
	}
	wantCode(t, se.s.CheckSend(se.ctx, se.op, b.ID, b.Revision, SendOptions{}), "send_blocked")
	if err := se.s.CheckSend(se.ctx, se.op, b.ID, b.Revision, SendOptions{ConfirmedSamePackage: true}); err != nil {
		t.Fatalf("带确认：%v", err)
	}
	if _, err := se.s.SendWith(se.ctx, se.op, b.ID, b.Revision, SendOptions{ConfirmedSamePackage: true}); err != nil {
		t.Fatal(err)
	}
	se.run()
	if b = se.get(se.op, b.ID); b.State != StateSent || se.ne.writeCount() != 2 {
		t.Fatalf("放行之后：%s %+v", b.State, b.Send)
	}
	var detail string
	_ = se.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = ? AND target = ? ORDER BY id DESC LIMIT 1`, ActionSendStarted, itoa(b.ID)).Scan(&detail)
	if !strings.Contains(detail, `"confirmed_same_package":true`) {
		t.Fatalf("审计：%s", detail)
	}
	// 写之前那一道（按回执的 md5）：发送前检查被绕过的（库里直接把状态改到待确认）照样不写。
	c := se.approvedNew(newOpts{free: true, pkg: "同一个包"})
	if _, err := se.s.SendWith(se.ctx, se.op, c.ID, c.Revision, SendOptions{Pause: true, ConfirmedSamePackage: true}); err != nil {
		t.Fatal(err)
	}
	se.run()
	se.exec(`UPDATE submission_sends SET same_package_ok = 0 WHERE submission_id = ?`, c.ID)
	c = se.get(se.op, c.ID)
	if _, err := se.s.Commit(se.ctx, se.op, c.ID, c.Revision); err != nil {
		t.Fatal(err)
	}
	se.run()
	if c = se.get(se.op, c.ID); c.State != StateFailed || c.Send.ErrorCode != "package_already_created" || se.ne.writeCount() != 2 {
		t.Fatalf("写之前：%s %+v", c.State, c.Send)
	}
}

// N2、N3、N4（原 TestR13MatchedBypassesNotCreatedGates、TestR13NotCreatedIgnoresSame、TestR13NotCreatedClockFromFirstWrite）：
// 选中一件认不出、也不同名的作品要同"没建成"的门槛（满 24 小时、列表完整、confirmed_same_work）；认出来是 same 的：没建成被挡
// （same_found），只能选中它；24 小时从那份提交最后一次写算。
func TestManualResolveGatesR13(t *testing.T) {
	se := newSendEnv(t)
	v, id := uncertainAccount(t, se)
	other := "4600000000000000446"
	se.ne.putItem(other, `{"item_id":"`+other+`","item_name":"不相干的","status":"online"}`)
	in := UncertainResolveInput{Decision: DecisionMatched, ItemID: other}
	_, err := se.s.ResolveUncertain(se.ctx, se.op, v.AccountID, id, in)
	wantCode(t, err, "confirmation_required")
	in.ConfirmedSameWork = true
	_, err = se.s.ResolveUncertain(se.ctx, se.op, v.AccountID, id, in)
	wantCode(t, err, "resolve_too_soon")
	// 24 小时从最后一次写算：把那份提交最后一次写挪到 20 小时之后。
	se.exec(`UPDATE submission_sends SET last_write_at = last_write_at + 20 * 3600 WHERE submission_id = ?`, v.ID)
	list, _ := se.s.UncertainCreates(se.ctx, se.op, v.AccountID)
	if it := list.Items[0]; it.LastWriteAt != it.FirstWriteAt+20*3600 || it.ResolvableAt != it.LastWriteAt+int64(UncertainWait/time.Second) {
		t.Fatalf("口径：%+v", it)
	}
	se.clock.Advance(UncertainWait)
	_, err = se.s.ResolveUncertain(se.ctx, se.op, v.AccountID, id, in)
	wantCode(t, err, "resolve_too_soon")
	se.clock.Advance(20 * time.Hour)
	// 认出来是 same 的（地址和回执一样）：没建成被挡。
	twin := "4600000000000000447"
	se.ne.putItem(twin, `{"item_id":"`+twin+`","item_name":"改了名","status":"init","channel":[{"channel_id":3,"channel_url":"`+se.imageURLOf(v.ID)+`"}]}`)
	_, err = se.s.ResolveUncertain(se.ctx, se.op, v.AccountID, id, UncertainResolveInput{Decision: DecisionNotCreated, ConfirmedNotOnNetease: true})
	wantCode(t, err, "same_found")
	// b115：same 说"认出了那次建成的作品"，不说"很可能"。
	if !strings.Contains(err.Error(), "认出了那次建成的作品") || strings.Contains(err.Error(), "可能") {
		t.Fatalf("说法：%v", err)
	}
	list, _ = se.s.UncertainCreates(se.ctx, se.op, v.AccountID)
	if !hasCode(list.Items[0].Blockers.NotCreated, "same_found") {
		t.Fatalf("blockers：%+v", list.Items[0].Blockers)
	}
	// 选中认出来的那件不用确认字段。
	got, err := se.s.ResolveUncertain(se.ctx, se.op, v.AccountID, id, UncertainResolveInput{Decision: DecisionMatched, ItemID: twin})
	if err != nil || got.MatchedItemID != twin {
		t.Fatalf("选中 same：%v %+v", err, got)
	}
}

func hasCode(list []Blocker, code string) bool {
	return slices.ContainsFunc(list, func(b Blocker) bool { return b.Code == code })
}

// N5：different_work 选的那件和这一份同名（又认出来是同一件）——不放行（same_name_as_found），要另建先改名。
func TestDifferentWorkSameName(t *testing.T) {
	withMatchVerified(t, false, false)
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	se.ne.failWrites("need_check")
	se.mustSend(v.ID, false)
	se.run()
	v = se.get(se.op, v.ID)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	if _, err := se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveAbandon, "", true); err != nil {
		t.Fatal(err)
	}
	twin := "4699000000000077777"
	se.ne.putItem(twin, `{"item_id":"`+twin+`","item_name":"青铜重工：奇思联动","status":"init","channel":[{"channel_id":3,"channel_url":"`+se.imageURLOf(v.ID)+`"}]}`)
	w := se.approvedNew(newOpts{free: true})
	se.mustSend(w.ID, false)
	se.run()
	w = se.get(se.op, w.ID)
	if w.Send.ErrorCode != "uncertain_create_found" || !strings.Contains(w.Send.Reason, "认出了那次建成的作品") || strings.Contains(w.Send.Reason, "很可能") {
		t.Fatalf("%+v", w.Send)
	}
	_, err := se.s.Resolve(se.ctx, se.op, w.ID, w.Revision, ResolveDifferentWork, "", true)
	wantCode(t, err, "same_name_as_found")
}
