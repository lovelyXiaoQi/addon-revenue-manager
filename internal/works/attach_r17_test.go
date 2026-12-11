package works

// r17 评审（评 97618e6，"评审七"）对挂到主包的一条（b103）。复现搬自 r17 的探针，断言改成正确的行为。

import (
	"strings"
	"testing"
)

// r17 V2（原 TestR17AckedSlaveLostAgainNotBlocked）：放行过的副包后来在网页上补回来了（之后某一次挂到主包写之前的名单里有它），
// 又一次不见了——这一次要重新挡（放行只对"放行之后一直不在"的有效）；预览里列出、不标放行过，不带放行就不发；带了才发。
func TestAckedSlaveLostAgainBlocked(t *testing.T) {
	e := attachEnv(t)
	e.alerts()
	add := func(lid int64, item string) {
		e.exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (?, 1, ?, ?, 0, 0)`, lid, item, "作品"+item[len(item)-1:])
		e.exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, pri_type, first_seen_at, last_seen_at)
			VALUES (?, ?, 1, 'pe', ?, 'init', 2, 0, 0)`, lid, lid, item)
		e.ne.set(item, "init", "")
		e.ne.detail[item] = strings.ReplaceAll(selfDetail(), item1, item)
	}
	const item3, item4 = "4600000000000000003", "4600000000000000004"
	add(4, item3)
	add(5, item4)
	e.ne.set(item2, "init", "")
	e.ne.detail[item2] = strings.ReplaceAll(selfDetail(), item1, item2)
	s61 := slaveIDs[0]
	attach := func(lid int64, ack bool) *OperationView {
		t.Helper()
		p, err := e.s.Preview(e.ctx, e.op, lid, StartInput{Kind: KindAttachMaster, MasterItemID: masterID})
		if err != nil {
			t.Fatal(err)
		}
		v, err := e.s.Start(e.ctx, e.op, lid, StartInput{Kind: KindAttachMaster, MasterItemID: masterID, ListDigest: p.ListDigest, LostAcknowledged: ack})
		if err != nil {
			t.Fatal(err)
		}
		e.run()
		return e.get(lid, v.ID)
	}
	// 作品 1 挂上时少了 61：人带 missing_acknowledged 定成生效。
	h := e.hook()
	h.afterWrite = func() { e.setMasterList(append(without(slaveIDs, s61), item1)...) }
	v := attach(1, false)
	h.afterWrite = nil
	v, _ = e.s.Check(e.ctx, e.op, 1, v.ID)
	if _, err := e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionDone, MissingAcknowledged: true}); err != nil {
		t.Fatal(err)
	}
	// 作品 2：61 不在了，带 lost_acknowledged 放行（记进 lost_acked）。
	if w := attach(2, true); w.State != StateDone {
		t.Fatalf("作品 2：%+v", w)
	}
	// 负责人在网页上把 61 补回来了：主包名单又有 61。作品 3 挂上，写之前名单里有 61。
	e.setMasterList(append(append([]string{}, slaveIDs...), item1, item2)...)
	if w := attach(4, false); w.State != StateDone {
		t.Fatalf("作品 3：%s %s", w.State, w.ErrorCode)
	}
	// 之后 61 又一次不见了（网页上有人误删、或者别的写把它冲掉了）。作品 4 挂上：
	e.setMasterList(append(without(slaveIDs, s61), item1, item2, item3)...)
	p, _ := e.s.Preview(e.ctx, e.op, 5, StartInput{Kind: KindAttachMaster, MasterItemID: masterID})
	if len(p.Lost) != 1 || p.Lost[0].ItemID != s61 || p.Lost[0].Acknowledged || !hasBlocker(p.Blockers, "master_lost_slaves") {
		t.Fatalf("作品 4 的预览：%+v %+v", p.Lost, p.Blockers)
	}
	if w := attach(5, false); w.State != StateFailed || w.ErrorCode != "master_lost_slaves" {
		t.Fatalf("作品 4 不带放行：%s %q", w.State, w.ErrorCode)
	}
	if w := attach(5, true); w.State != StateDone {
		t.Fatalf("作品 4 带放行：%s %q", w.State, w.ErrorCode)
	}
}
