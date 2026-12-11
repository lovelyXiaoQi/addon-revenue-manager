package works

// r14 评审（评 79ca06e）对挂到主包的几条（b94）。

import (
	"strings"
	"testing"
)

// Z1：以前挂过的副包按主包查——别的作品挂到同一个主包时写之前在列表里的副包、和挂成了的那件自己，此刻不在主包名单里的都算 lost。
func TestLostSlavesByMaster(t *testing.T) {
	e := attachEnv(t)
	extra := "4600000000000000077"
	e.exec(`INSERT INTO work_operations (listing_id, account_id, platform, item_id, kind, state, master_item_id, list_before, related_before,
		created_at, updated_at) VALUES (2, 1, 'pe', ?, 'attach_master', 'done', ?, ?, ?, 0, 0)`, item2, masterID,
		`[{"item_id":"`+extra+`","item_name":"以前的副包"}]`, `{"master":{"in_list":true},"items":{"`+extra+`":{"in_list":true,"status":"online"}}}`)
	p, _ := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindAttachMaster, MasterItemID: masterID})
	ids := []string{}
	for _, l := range p.Lost {
		ids = append(ids, l.ItemID)
	}
	if strings.Join(ids, ",") != extra+","+item2 || !hasBlocker(p.Blockers, "master_lost_slaves") {
		t.Fatalf("预览：%v %+v", ids, p.Blockers)
	}
	v := e.attach()
	e.run()
	if v = e.get(1, v.ID); v.State != StateFailed || v.ErrorCode != "master_lost_slaves" || e.ne.writeCount() != 0 {
		t.Fatalf("%+v", v)
	}
}

// Z2：名单里不在这个账号列表里、但平台记着是别的网易账号的作品——不当残留：写完不见了照 missing（slaves_missing），标出账号。
func TestResidueFromOtherAccountIsMissing(t *testing.T) {
	e := attachEnv(t)
	e.exec(`INSERT INTO netease_accounts (id, label, session_state, is_active, sort_order, created_at, updated_at) VALUES (2, '账号 2', 'ok', 1, 1, 0, 0)`)
	e.exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (9, 2, ?, '别的账号的', 0, 0)`, slaveIDs[5])
	e.exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at) VALUES (9, 9, 2, 'pe', ?, 'online', 0, 0)`, slaveIDs[5])
	p, _ := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindAttachMaster, MasterItemID: masterID})
	if p.Master.Slaves[5].InList || p.Master.Slaves[5].OtherAccount != "账号 2" {
		t.Fatalf("预览：%+v", p.Master.Slaves[5])
	}
	h := e.hook()
	h.afterWrite = func() { e.setMasterList(append(without(slaveIDs, slaveIDs[5]), item1)...) }
	v := e.attach()
	e.run()
	if v = e.get(1, v.ID); v.State != StateUnknown || v.ErrorCode != "slaves_missing" || len(v.Missing) != 1 || v.Missing[0].OtherAccount != "账号 2" ||
		len(v.ResidueDropped) != 0 {
		t.Fatalf("%+v", v)
	}
}

// Z3、复原、版本号：已经定成生效、还在等少了的副包回来的操作再核对，不拿写之前的状态比；结果不明的操作核对时少了的都回来了、
// 变化也没了 → error_code 复原（not_reflected）；只有主包的 item_version 变了 → related_changed，每项 minor、操作 version_only。
func TestAttachCheckR14(t *testing.T) {
	e := attachEnv(t)
	h := e.hook()
	h.afterWrite = func() { e.setMasterList(append(without(slaveIDs, slaveIDs[0]), item1)...) }
	v := e.attach()
	e.run()
	h.afterWrite = nil
	if v = e.get(1, v.ID); v.ErrorCode != "slaves_missing" {
		t.Fatalf("%+v", v)
	}
	// 补回之后核对：少了的回来了 → error_code 复原。
	e.setMasterList(append(append([]string{}, slaveIDs...), item1)...)
	if v, _ = e.s.Check(e.ctx, e.op, 1, v.ID); v.ErrorCode != "not_reflected" || len(v.Missing) != 0 {
		t.Fatalf("复原：%+v", v)
	}
	// 再少一件、定成生效（带 missing_acknowledged）；之后主包状态变了，再核对不报 related_changed。
	e.setMasterList(append(without(slaveIDs, slaveIDs[1]), item1)...)
	v, _ = e.s.Check(e.ctx, e.op, 1, v.ID)
	if v, err := e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionDone, MissingAcknowledged: true}); err != nil || v.State != StateDone {
		t.Fatalf("定结论：%v %+v", err, v)
	}
	e.ne.set(masterID, "reviewing", "")
	if v, _ = e.s.Check(e.ctx, e.op, 1, v.ID); len(v.RelatedChanged) != 0 || len(v.Check.RelatedChanged) != 0 || len(v.Missing) != 1 {
		t.Fatalf("定成生效之后的核对：%+v", v)
	}
	// 只有主包的 item_version 变了。
	e2 := attachEnv(t)
	h2 := e2.hook()
	h2.afterWrite = func() {
		e2.ne.mu.Lock()
		e2.ne.detail[masterID] = strings.Replace(masterDetail("master", slaveListJSON(append(append([]string{}, slaveIDs...), item1)...)),
			`"item_id":"`+masterID+`"`, `"item_id":"`+masterID+`","item_version":"1.3"`, 1)
		e2.ne.mu.Unlock()
	}
	e2.ne.detail[masterID] = strings.Replace(e2.ne.detail[masterID], `"item_id":"`+masterID+`"`, `"item_id":"`+masterID+`","item_version":"1.2"`, 1)
	w := e2.attach()
	e2.run()
	if w = e2.get(1, w.ID); w.ErrorCode != "related_changed" || !w.RelatedChangedVersionOnly || len(w.RelatedChanged) != 1 || !w.RelatedChanged[0].Minor {
		t.Fatalf("版本号：%+v", w)
	}
}

// 评审三：挂到主包核对看不出来（unclear）、missing 不空时，人工定结论（confirmed_on_netease_web）同样要带 missing_acknowledged。
func TestUnclearWithMissingNeedsAck(t *testing.T) {
	e := attachEnv(t)
	h := e.hook()
	e.ne.failNext("ignore")
	h.afterWrite = func() {
		e.setMasterList(append(without(slaveIDs, slaveIDs[0]), item1)...) // 名单里有它、少一件，但这件自己还是 off → 看不出来
	}
	v := e.attach()
	e.run()
	h.afterWrite = nil
	e.clock.Advance(ResolveWait)
	v, err := e.s.Check(e.ctx, e.op, 1, v.ID)
	if err != nil || v.Check.Outcome != OutcomeUnclear || len(v.Missing) != 1 {
		t.Fatalf("核对：%v %+v", err, v.Check)
	}
	_, err = e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionDone, ConfirmedOnNeteaseWeb: true})
	wantCode(t, err, "missing_unacknowledged")
	if v, err = e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionDone, ConfirmedOnNeteaseWeb: true, MissingAcknowledged: true}); err != nil ||
		v.State != StateDone {
		t.Fatalf("%v %+v", err, v)
	}
}
