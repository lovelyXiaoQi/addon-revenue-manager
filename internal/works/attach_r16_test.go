package works

// r16 评审（评 80ca006，"评审六"）对挂到主包的一条（b99）。复现搬自 r16 的探针（TestR16LostAckNagsForever），断言改成正确的行为。

import (
	"strings"
	"testing"
)

// V1：作品 1 挂上时少了一件、人带 missing_acknowledged 定成生效（那只是知道少了，不算放行）；作品 2 挂到这个主包——列出那一件、
// 挡（master_lost_slaves），带 lost_acknowledged 发起，记下放行的那一件；作品 3 再挂——那一件照旧列出、标放行过，不挡，不带
// lost_acknowledged 也发；之后又少了一件新的——只为新少的挡，说明里点明另有放行过的。
func TestLostAckRemembered(t *testing.T) {
	e := attachEnv(t)
	e.alerts()
	const item3 = "4600000000000000003"
	e.exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (4, 1, ?, '第三件', 0, 0)`, item3)
	e.exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, pri_type, first_seen_at, last_seen_at)
		VALUES (4, 4, 1, 'pe', ?, 'init', 2, 0, 0)`, item3)
	e.ne.set(item3, "init", "")
	e.ne.set(item2, "init", "")
	e.ne.detail[item2] = strings.ReplaceAll(selfDetail(), item1, item2)
	e.ne.detail[item3] = strings.ReplaceAll(selfDetail(), item1, item3)
	h := e.hook()
	h.afterWrite = func() { e.setMasterList(append(without(slaveIDs, slaveIDs[0]), item1)...) } // 作品 1 挂上时少了一件
	v := e.attach()
	e.run()
	h.afterWrite = nil
	v, _ = e.s.Check(e.ctx, e.op, 1, v.ID)
	if _, err := e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionDone, MissingAcknowledged: true}); err != nil {
		t.Fatal(err)
	}
	preview := func(listing int64) *Preview {
		t.Helper()
		p, err := e.s.Preview(e.ctx, e.op, listing, StartInput{Kind: KindAttachMaster, MasterItemID: masterID})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	attach := func(listing int64, p *Preview, ack bool) *OperationView {
		t.Helper()
		w, err := e.s.Start(e.ctx, e.op, listing, StartInput{Kind: KindAttachMaster, MasterItemID: masterID, ListDigest: p.ListDigest, LostAcknowledged: ack})
		if err != nil {
			t.Fatal(err)
		}
		e.run()
		return e.get(listing, w.ID)
	}
	// 作品 2：定结论时的 missing_acknowledged 不算放行。
	p := preview(2)
	if len(p.Lost) != 1 || p.Lost[0].ItemID != slaveIDs[0] || p.Lost[0].Acknowledged || !hasBlocker(p.Blockers, "master_lost_slaves") {
		t.Fatalf("作品 2 的预览：%+v %+v", p.Lost, p.Blockers)
	}
	if w := attach(2, p, false); w.State != StateFailed || w.ErrorCode != "master_lost_slaves" {
		t.Fatalf("作品 2 没放行：%+v", w)
	}
	w := attach(2, p, true)
	if w.State != StateDone || !w.LostAcknowledged {
		t.Fatalf("作品 2 放行：%+v", w)
	}
	var acked string
	_ = e.conn.QueryRow(`SELECT COALESCE(lost_acked, '') FROM work_operations WHERE id = ?`, w.ID).Scan(&acked)
	if acked != `["`+slaveIDs[0]+`"]` {
		t.Fatalf("记下放行的：%q", acked)
	}
	// 作品 3：同一件放行过——列出、标放行过，不挡。
	p = preview(4)
	if len(p.Lost) != 1 || p.Lost[0].ItemID != slaveIDs[0] || !p.Lost[0].Acknowledged || hasBlocker(p.Blockers, "master_lost_slaves") {
		t.Fatalf("作品 3 的预览：%+v %+v", p.Lost, p.Blockers)
	}
	// 又少了一件新的（不是这一次写弄的）：只为新少的挡。
	e.setMasterList(without(e.masterList(), slaveIDs[1])...)
	p = preview(4)
	b := blockerOf(p.Blockers, "master_lost_slaves")
	if len(p.Lost) != 2 || b == nil || !strings.Contains(b.Detail, slaveIDs[1]) || strings.Contains(b.Detail, slaveIDs[0]) ||
		!strings.Contains(b.Detail, "另有 1 件以前放行过") {
		t.Fatalf("又少了一件：%+v %+v", p.Lost, p.Blockers)
	}
	if w := attach(4, p, false); w.State != StateFailed || w.ErrorCode != "master_lost_slaves" || !strings.Contains(w.Reason, slaveIDs[1]) {
		t.Fatalf("作品 3 没放行：%+v", w)
	}
	// 补回新少的那件：放行过的那件不再挡，不带 lost_acknowledged 也发。
	e.setMasterList(append(e.masterList(), slaveIDs[1])...)
	p = preview(4)
	if hasBlocker(p.Blockers, "master_lost_slaves") {
		t.Fatalf("补回之后：%+v", p.Blockers)
	}
	if w := attach(4, p, false); w.State != StateDone || w.LostAcknowledged {
		t.Fatalf("作品 3：%+v", w)
	}
}

func blockerOf(list []Blocker, code string) *Blocker {
	for i := range list {
		if list[i].Code == code {
			return &list[i]
		}
	}
	return nil
}
