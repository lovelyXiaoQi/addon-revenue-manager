package submissions

// r10 复查（d257519）的修复（b83）：评审的四个复现（N1～N4）改成断言正确的行为，另加平台自己认新作品、放弃、账号名下未了结的
// 新建、主包 / 副包不随发送写出这几样。

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func (se *sendEnv) lossy(ids ...string) {
	se.ne.mu.Lock()
	defer se.ne.mu.Unlock()
	se.ne.lossy = map[string]bool{}
	for _, id := range ids {
		se.ne.lossy[id] = true
	}
}

func (se *sendEnv) openCreates() []string {
	se.t.Helper()
	rows, err := se.conn.Query(`SELECT COALESCE(submission_id, 0) || ':' || COALESCE(resolution, 'open') || ':' || COALESCE(matched_item_id, '')
		FROM uncertain_creates ORDER BY id`)
	if err != nil {
		se.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		out = append(out, s)
	}
	return out
}

// N1：网易其实建成了（回 502），而作品列表每次都"不完整"（网易说有 N 件、只给 N−1 件，缺的正是这一件）：核对不算有效
// （list_incomplete、clean_checks 不加），再发被挡；写之前再查遇到不完整也不写。网易上只有一件。
func TestIncompleteListNoDuplicate(t *testing.T) {
	se := newSendEnv(t)
	se.ne.now = func() time.Time { return se.clock.Now().Add(2 * time.Second) }
	v := se.approvedNew(newOpts{free: true})
	se.ne.failWrites("applied502")
	se.mustSend(v.ID, false)
	se.run()
	first := se.createdItems()
	se.lossy(first...)
	v = se.get(se.op, v.ID)
	se.clock.Advance(RetryWaitNew)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	se.clock.Advance(RetryCheckGap)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	if c := v.Send.Check; !c.ListIncomplete || !strings.Contains(c.ListProblem, "不完整") || v.Send.Retry.CleanChecks != 0 ||
		v.Send.Retry.Blocked != "list_incomplete" || v.Can.SendRetry {
		t.Fatalf("不完整的核对：%+v %+v", c, v.Send.Retry)
	}
	_, err := se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", true)
	wantCode(t, err, "list_incomplete")
	// 就算闯过了核对（库里直接塞两次有效核对），写之前再查遇到不完整也不写。
	se.exec(`UPDATE submission_sends SET check_result = NULL, clean_checks = ? WHERE submission_id = ?`,
		`[`+itoa(se.clock.Now().Unix()-int64(RetryCheckGap/time.Second))+`,`+itoa(se.clock.Now().Unix())+`]`, v.ID)
	se.exec(`UPDATE submissions SET state = 'sending', revision = revision + 1 WHERE id = ?`, v.ID)
	se.exec(`UPDATE submission_sends SET phase = 'committing' WHERE submission_id = ?`, v.ID)
	se.run()
	if v = se.get(se.op, v.ID); v.State != StateUnknown || v.Send.ErrorCode != "list_incomplete" || se.ne.writeCount() != 1 || len(se.createdItems()) != 1 {
		t.Fatalf("写之前再查：%s %+v，写了 %d 次", v.State, v.Send, se.ne.writeCount())
	}
	// 第一次写（记基线）时不完整：不记、不写，失败、能再发。
	se2 := newSendEnv(t)
	se2.ne.putItem("4600000000000000777", `{"item_id":"4600000000000000777","item_name":"别的","status":"online"}`)
	se2.lossy("4600000000000000777")
	w := se2.approvedNew(newOpts{free: true})
	se2.mustSend(w.ID, false)
	se2.run()
	if w = se2.get(se2.op, w.ID); w.State != StateFailed || w.Send.ErrorCode != "list_incomplete" || se2.ne.writeCount() != 0 || !w.Can.Send ||
		se2.sendColumn(w.ID, "items_before") != "" {
		t.Fatalf("记基线时不完整：%s %+v", w.State, w.Send)
	}
}

// N3：等确认排队不能取消（can.send_cancel 为假、接口 409），也就没有"取消 → 30 分钟后直接发送"这条路。
func TestCancelQueueRefused(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	se.ne.failWrites("need_check")
	se.mustSend(v.ID, false)
	se.run()
	v = se.get(se.op, v.ID)
	if v.State != StateConfirmQueue || v.Can.SendCancel {
		t.Fatalf("%s %+v", v.State, v.Can)
	}
	_, err := se.s.CancelSend(se.ctx, se.op, v.ID, v.Revision)
	wantCode(t, err, "bad_state")
	if got := se.openCreates(); !slices.Equal(got, []string{itoa(v.ID) + ":open:"}) {
		t.Fatalf("账号名下未了结的新建：%v", got)
	}
}

// N4 + r11 P2：等确认排队的那份不能撤销；放弃之后另起一份同名的提交——它写之前拿账号名下未了结的新建再查：列表里有认不出是不是
// 那次建成的新作品就不写（第一次写：失败、能再发，send.uncertain_create_id 指着那一条）；认出来就是那次建成的：不了结那一条、
// 不放行这一份——这一份记成结果不明（uncertain_create_found），再发被挡；定成"另一件作品"要带确认字段、身份确认，之后那一条了结
// （matched）、这一份回到待确认照常发。
func TestAccountUncertainCreate(t *testing.T) {
	withMatchVerified(t, false, false) // 两个前提都关着时的规则（b94 起默认打开，见 TestMatchDefaultOn）
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	se.ne.failWrites("need_check")
	se.mustSend(v.ID, false)
	se.run()
	v = se.get(se.op, v.ID)
	_, err := se.s.Cancel(se.ctx, se.boss, v.ID, v.Revision, "排队了，先撤掉重发", true)
	wantCode(t, err, "bad_state")
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	if v, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveAbandon, "", true); err != nil || v.State != StateCancelled {
		t.Fatalf("放弃：%v", err)
	}
	if got := se.openCreates(); !slices.Equal(got, []string{itoa(v.ID) + ":open:"}) {
		t.Fatalf("放弃不了结：%v", got)
	}
	var createID int64
	_ = se.conn.QueryRow(`SELECT id FROM uncertain_creates`).Scan(&createID)
	// 列表里冒出一件同名、没有资源包也没有图的：认不出 → 另起的那份不写。
	ghost := "4699000000000088888"
	se.ne.putItem(ghost, `{"item_id":"`+ghost+`","item_name":"青铜重工：奇思联动","status":"init"}`)
	w := se.approvedNew(newOpts{free: true})
	se.mustSend(w.ID, false)
	se.run()
	if w = se.get(se.op, w.ID); w.State != StateFailed || w.Send.ErrorCode != "uncertain_create_unresolved" || se.ne.writeCount() != 1 ||
		!strings.Contains(w.Send.Reason, ghost) || w.Send.UncertainCreateID == nil || *w.Send.UncertainCreateID != createID {
		t.Fatalf("认不出：%s %+v，写了 %d 次", w.State, w.Send, se.ne.writeCount())
	}
	// 资源包的 md5、图的地址都不同：这一版不凭"不同"排除（r11 P1），照样挡着。
	se.ne.putItem(ghost, `{"item_id":"`+ghost+`","item_name":"青铜重工：奇思联动","status":"init","res":[{"res_info":{"res_md5":"ffffffffffffffffffffffffffffffff"}}],
		"channel":[{"channel_id":3,"channel_url":"https://x19.fp.ps.netease.com/file/other"}]}`)
	se.mustSend(w.ID, false)
	se.run()
	if w = se.get(se.op, w.ID); w.State != StateFailed || w.Send.ErrorCode != "uncertain_create_unresolved" || se.ne.writeCount() != 1 {
		t.Fatalf("不同也不排除：%s %+v", w.State, w.Send)
	}
	// 再冒出一件，图的地址和那份（被放弃的）回执一样：认出来就是那次建成的。那份传的资源包和这一份不一样（改记录里的指纹模拟）。
	se.exec(`UPDATE uncertain_creates SET marks = json_set(marks, '$.package_md5', json('["ffffffffffffffffffffffffffff0000"]')) WHERE id = ?`, createID)
	rec, _ := loadReceipts(se.ctx, se.conn, v.ID)
	var url string
	for _, r := range rec[v.ID] {
		if r.FileType == "image" && r.URL != "" {
			url = r.URL
		}
	}
	twin := "4699000000000077777"
	se.ne.putItem(twin, `{"item_id":"`+twin+`","item_name":"改了名","status":"init","channel":[{"channel_id":3,"channel_url":"`+url+`"}]}`)
	se.mustSend(w.ID, false)
	se.run()
	w = se.get(se.op, w.ID)
	c := w.Send.Check
	if w.State != StateUnknown || w.Send.ErrorCode != "uncertain_create_found" || se.ne.writeCount() != 1 || w.Send.Writes != 0 || c == nil ||
		c.Outcome != CheckMatched || c.UncertainCreate == nil || c.UncertainCreate.ID != createID || c.UncertainCreate.SameWork ||
		!slices.ContainsFunc(c.Found, func(it CheckItem) bool { return it.ItemID == twin && it.Match == MatchSame }) ||
		w.Send.Retry.Blocked != "uncertain_create_found" || !w.Can.SendDifferentWork || w.Can.SendRetry || *w.Send.UncertainCreateID != createID {
		t.Fatalf("认出来是它：%s %+v %+v %+v", w.State, w.Send, c, w.Can)
	}
	if got := se.openCreates(); !slices.Equal(got, []string{itoa(v.ID) + ":open:"}) {
		t.Fatalf("不该自动了结：%v", got)
	}
	_, err = se.s.Resolve(se.ctx, se.op, w.ID, w.Revision, ResolveRetry, "", true)
	wantCode(t, err, "uncertain_create_found")
	_, err = se.s.Resolve(se.ctx, se.op, w.ID, w.Revision, ResolveDifferentWork, "", false)
	wantCode(t, err, "confirmation_required")
	_, err = se.s.Resolve(se.ctx, se.op, w.ID, w.Revision, ResolveDifferentWork, ghost, true)
	wantCode(t, err, "bad_item_id")
	if w, err = se.s.Resolve(se.ctx, se.op, w.ID, w.Revision, ResolveDifferentWork, "", true); err != nil || w.State != StateSending ||
		w.Send.Phase != PhaseAwaitingCommit || w.Send.UncertainCreateID != nil || w.Send.Check != nil {
		t.Fatalf("另一件作品：%v %s %+v", err, w.State, w.Send)
	}
	if got := se.openCreates(); !slices.Equal(got, []string{itoa(v.ID) + ":matched:" + twin}) {
		t.Fatalf("了结：%v", got)
	}
	var by int64
	_ = se.conn.QueryRow(`SELECT COALESCE(resolved_by, 0) FROM uncertain_creates WHERE id = ?`, createID).Scan(&by)
	var detail string
	_ = se.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = ? AND target = ? ORDER BY id DESC LIMIT 1`, ActionSendResolved, itoa(w.ID)).Scan(&detail)
	if by != se.op.UserID || !strings.Contains(detail, `"different_work"`) || !strings.Contains(detail, twin) {
		t.Fatalf("了结的人、审计：%d %s", by, detail)
	}
	if w, err = se.s.Commit(se.ctx, se.op, w.ID, w.Revision); err != nil {
		t.Fatal(err)
	}
	se.run()
	if w = se.get(se.op, w.ID); w.State != StateSent || se.ne.writeCount() != 2 {
		t.Fatalf("定成另一件作品之后：%s %+v", w.State, w.Send)
	}
}

// r11 P2：认出来那次建成的、这一份的资源包和那次的一样——同一件作品：不能定成另一件作品（409 same_work），只能算成功并选中它；
// 那次新建的提交还没定结论时先由它定（409 uncertain_create_open）。选中之后这一份 sent、作品编号是认出来的那件，那一条了结。
func TestUncertainCreateSameWork(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true, pkg: "同一个包"})
	se.ne.failWrites("need_check")
	se.mustSend(v.ID, false)
	se.run()
	rec, _ := loadReceipts(se.ctx, se.conn, v.ID)
	var url string
	for _, r := range rec[v.ID] {
		if r.FileType == "image" && r.URL != "" {
			url = r.URL
		}
	}
	twin := "4699000000000066666"
	se.ne.putItem(twin, `{"item_id":"`+twin+`","item_name":"青铜重工：奇思联动","status":"init","channel":[{"channel_id":3,"channel_url":"`+url+`"}]}`)
	y := se.approvedNew(newOpts{free: true, pkg: "同一个包"})
	se.mustSend(y.ID, false)
	se.run()
	y = se.get(se.op, y.ID)
	if y.State != StateUnknown || y.Send.ErrorCode != "uncertain_create_found" || !y.Send.Check.UncertainCreate.SameWork || y.Can.SendDifferentWork {
		t.Fatalf("同一件：%s %+v %+v", y.State, y.Send.Check, y.Can)
	}
	_, err := se.s.Resolve(se.ctx, se.op, y.ID, y.Revision, ResolveDifferentWork, "", true)
	wantCode(t, err, "same_work")
	_, err = se.s.Resolve(se.ctx, se.op, y.ID, y.Revision, ResolveSent, "", false)
	wantCode(t, err, "uncertain_create_open")
	wantCode(t, se.s.CheckResolve(se.ctx, se.op, y.ID, y.Revision, ResolveSent, "", false), "uncertain_create_open")
	v = se.get(se.op, v.ID)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	if v, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveAbandon, "", true); err != nil {
		t.Fatal(err)
	}
	// 再核对一次（只读）：照样认得出。
	if y, err = se.s.Check(se.ctx, se.op, y.ID, y.Revision); err != nil || y.Send.Check.Outcome != CheckMatched || y.Send.Check.UncertainCreate == nil {
		t.Fatalf("核对：%v %+v", err, y.Send.Check)
	}
	if y, err = se.s.Resolve(se.ctx, se.op, y.ID, y.Revision, ResolveSent, "", false); err != nil || y.State != StateSent || y.Send.ItemID != twin ||
		se.ne.writeCount() != 1 {
		t.Fatalf("选中它：%v %s %+v", err, y.State, y.Send)
	}
	if got := se.openCreates(); !slices.Equal(got, []string{itoa(v.ID) + ":matched:" + twin}) {
		t.Fatalf("了结：%v", got)
	}
}

// 平台自己认（解"不相干的新作品把提交卡死"）：两个前提都核实了的时候，结果不明之后同一个账号在网页上建了一件不相干的作品——读它的
// 详情，资源包的 md5 不同、图的地址也没有一张相同：认出来不是它，不挡；等够时间、两次有效核对之后照常再发。认过的记下，不再读。
func TestUnrelatedNewWorkRecognized(t *testing.T) {
	withMatchVerified(t, true, true) // 两个前提都核实了之后的规则（这一版默认关着，见 TestDifferentNotConcluded）
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	se.ne.failWrites("502")
	se.mustSend(v.ID, false)
	se.run()
	other := "4600000000000000555"
	se.ne.putItem(other, `{"item_id":"`+other+`","item_name":"网页上建的别的","status":"init","res":[{"res_info":{"res_md5":"0123456789abcdef0123456789abcdef"}}],
		"channel":[{"channel_id":5,"channel_url":"https://x19.fp.ps.netease.com/file/elsewhere"}]}`)
	v = se.get(se.op, v.ID)
	se.clock.Advance(RetryWaitNew)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	if c := v.Send.Check; c.Outcome != CheckNone || len(c.Found) != 1 || c.Found[0].Match != MatchDifferent || !strings.Contains(c.Found[0].MatchReason, "md5 不同") ||
		v.Send.Retry.CleanChecks != 1 {
		t.Fatalf("认出来不是：%+v %+v", c, v.Send.Retry)
	}
	se.ne.mu.Lock()
	reads := se.ne.reads
	se.ne.mu.Unlock()
	se.clock.Advance(RetryCheckGap)
	v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	se.ne.mu.Lock()
	if se.ne.reads != reads {
		t.Errorf("认过的又读了一次详情")
	}
	se.ne.mu.Unlock()
	if v, err := se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", true); err != nil {
		t.Fatalf("再发：%v %+v", err, v)
	}
	v = se.get(se.op, v.ID)
	v, _ = se.s.Commit(se.ctx, se.op, v.ID, v.Revision)
	se.run()
	if v = se.get(se.op, v.ID); v.State != StateSent || se.ne.writeCount() != 2 {
		t.Fatalf("再发之后：%s %+v", v.State, v.Send)
	}
	if got := se.openCreates(); len(got) != 1 || !strings.HasPrefix(got[0], itoa(v.ID)+":sent:") {
		t.Fatalf("算成功之后了结：%v", got)
	}
	// 没有可比的（详情里没有包也没有图）：仍然挡着。
	se2 := newSendEnv(t)
	w := se2.approvedNew(newOpts{free: true})
	se2.ne.failWrites("502")
	se2.mustSend(w.ID, false)
	se2.run()
	se2.ne.putItem(other, `{"item_id":"`+other+`","item_name":"什么都没有","status":"init"}`)
	w = se2.get(se2.op, w.ID)
	w, _ = se2.s.Check(se2.ctx, se2.op, w.ID, w.Revision)
	if c := w.Send.Check; c.Outcome != CheckFound || c.Found[0].Match != MatchUnknown || w.Send.Retry.Blocked != "found_on_netease" {
		t.Fatalf("没有可比的：%+v %+v", c, w.Send.Retry)
	}
	_, err := se2.s.Resolve(se2.ctx, se2.op, w.ID, w.Revision, ResolveSent, other, false)
	if err != nil {
		t.Fatalf("认不出的可以人选：%v", err)
	}
}

// N2：主包 / 副包这一版不随发送写出（开关默认关）：设成副包的新建不带 dlc_info、不读主包，预览和发送给提示 dlc_not_sent，
// send.dlc_not_sent 为真；前置照发。开关打开时主包的 slave_list 是 null：不写（master_shape_unknown）。
func TestDLCNotSentByDefault(t *testing.T) {
	se := newSendEnv(t)
	se.dlcWorks()
	se.ne.putItem(masterItem, masterWithSlaves(6))
	v := se.approvedNew(newOpts{free: true})
	se.exec(`UPDATE submissions SET form = json_set(form, '$.dlc_type', 'slave', '$.dlc_master', ?, '$.prerequisite_item_ids', json(?)) WHERE id = ?`,
		masterItem, `["`+prereqItem+`"]`, v.ID)
	p, err := se.s.Preview(se.ctx, se.op, v.ID)
	if err != nil || !slices.Contains(p.Warnings, "dlc_not_sent") || !strings.Contains(p.WarningDetails["dlc_not_sent"], "在作品操作里「挂到主包」") ||
		strings.Contains(string(p.Body), "dlc_info") || !strings.Contains(string(p.Body), "prerequisite_item_ids") {
		t.Fatalf("预览：%+v %v", p, err)
	}
	se.ne.mu.Lock()
	reads := se.ne.reads
	se.ne.mu.Unlock()
	se.mustSend(v.ID, false)
	se.run()
	v = se.get(se.op, v.ID)
	var m map[string]json.RawMessage
	_ = json.Unmarshal(se.ne.lastWrite().body, &m)
	if v.State != StateSent || m["dlc_info"] != nil || m["prerequisite_item_ids"] == nil || !v.Send.DLCNotSent {
		t.Fatalf("发送：%s %+v %s", v.State, v.Send, se.ne.lastWrite().body)
	}
	se.ne.mu.Lock()
	if got := se.ne.reads - reads; got != 1 { // 只有收尾读新作品的详情，没读主包
		t.Errorf("读了 %d 次详情", got)
	}
	se.ne.mu.Unlock()

	// 开关打开时：主包的 slave_list 是 null（主包那一侧的形状没见过）——不写。
	withDLCWrite(t)
	se2 := newSendEnv(t)
	se2.dlcWorks()
	se2.ne.putItem(masterItem, `{"item_id":"`+masterItem+`","item_name":"主包","dlc_info":{"dlc_switch":false,"dlc_type":"off","master":null,"slave_list":null}}`)
	w := se2.approvedNew(newOpts{free: true})
	se2.exec(`UPDATE submissions SET form = json_set(form, '$.dlc_type', 'slave', '$.dlc_master', ?) WHERE id = ?`, masterItem, w.ID)
	se2.mustSend(w.ID, false)
	se2.run()
	if w = se2.get(se2.op, w.ID); w.State != StateFailed || w.Send.ErrorCode != "master_shape_unknown" || se2.ne.writeCount() != 0 || w.Send.DLCNotSent {
		t.Fatalf("主包的名单是 null：%s %+v", w.State, w.Send)
	}
}

// N2：更新里改了主包 / 副包（开关关着）：这两个键的改动不发（dlc_info 照"没改"的路：网易上不设的去掉），提示 dlc_not_sent；
// 别的改动照发。
func TestDLCNotSentUpdate(t *testing.T) {
	se := newSendEnv(t)
	se.dlcWorks()
	se.ne.putItem(item1, detailFor(item1))
	se.manualBases = true
	sub := se.newDraft(se.owner, KindUpdate, 1)
	se.runBases()
	se.mustSave(se.owner, sub.ID, rawPatch(FieldDLCType, `"slave"`, FieldDLCMaster, `"`+masterItem+`"`, FieldInfo, `"<p>新的</p>"`,
		FieldUpdateSummary, `"挂主包"`))
	se.exec(`UPDATE submissions SET state = 'approved', revision = revision + 1 WHERE id = ?`, sub.ID)
	p, _ := se.s.Preview(se.ctx, se.op, sub.ID)
	if !slices.Contains(p.Warnings, "dlc_not_sent") || slices.Contains(p.ChangedKeys, "dlc_info") {
		t.Fatalf("预览：%+v", p)
	}
	se.mustSend(sub.ID, false)
	se.run()
	v := se.get(se.op, sub.ID)
	var m map[string]json.RawMessage
	_ = json.Unmarshal(se.ne.lastWrite().body, &m)
	if v.State != StateSent || m["dlc_info"] != nil || string(m["info"]) != `"<p>新的</p>"` || !v.Send.DLCNotSent {
		t.Fatalf("发送：%s %+v %s", v.State, v.Send, m["dlc_info"])
	}
}
