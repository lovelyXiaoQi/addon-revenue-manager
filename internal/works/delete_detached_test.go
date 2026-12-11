package works

// r18 D1（b107）：经平台挂过主包的作品，在网易的网页上摘掉之后能删。复现搬自 r18 的探针（TestR18DeleteAfterDetachOnWeb），断言改成
// 正确的行为。

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"arris/internal/netease"
)

// attachedEnv：作品 1 经平台挂到了主包（done）。
func attachedEnv(t *testing.T) *env {
	t.Helper()
	e := attachEnv(t)
	e.alerts()
	p, err := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindAttachMaster, MasterItemID: masterID})
	if err != nil {
		t.Fatal(err)
	}
	v, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindAttachMaster, MasterItemID: masterID, ListDigest: p.ListDigest})
	if err != nil {
		t.Fatal(err)
	}
	e.run()
	if v = e.get(1, v.ID); v.State != StateDone {
		t.Fatalf("挂到主包：%s %s", v.State, v.ErrorCode)
	}
	return e
}

// 网页上摘掉了（这件的详情 dlc off、主包名单里没有它）：发起删除不再按"平台挂过"挡；预览读这件和主包，放行，给出判断（work.detached，
// not_in_list），但不改平台记的（b115：预览没有写的副作用）；后台真发删除、确认能删时才标成已摘（dlc 为 null，already_attached 不再挡；
// 审计 works.operation_detached）；删除照常发出去、done。
func TestDeleteAfterDetachOnWeb(t *testing.T) {
	e := attachedEnv(t)
	if wv, _ := e.s.List(e.ctx, e.op, 1, 0, 0); wv.Dlc == nil || wv.Can.AttachMaster {
		t.Fatalf("挂上之后：%+v", wv.Dlc)
	}
	e.setMasterList(slaveIDs...)
	e.ne.detail[item1] = initDetail(item1, "齿轮工坊", "")
	wv, _ := e.s.List(e.ctx, e.op, 1, 0, 0)
	if !wv.Can.Delete {
		t.Fatalf("发起删除不该按平台挂过挡：%+v", wv.Can.Blockers[KindDelete])
	}
	p, err := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindDelete})
	if err != nil || len(p.Blockers) != 0 || !strings.Contains(strings.Join(p.Reads, "、"), "主包的详情") || p.Work.Detached == nil ||
		p.Work.Detached.How != "not_in_list" || p.Work.Detached.MasterItemID != masterID {
		t.Fatalf("预览删除：%v %+v", err, p)
	}
	audits := func() int {
		var n int
		_ = e.conn.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = ?`, ActionDetached).Scan(&n)
		return n
	}
	if wv, _ = e.s.List(e.ctx, e.op, 1, 0, 0); wv.Dlc == nil || audits() != 0 {
		t.Fatalf("预览不该改平台记的：%+v 审计 %d", wv.Dlc, audits())
	}
	v, err := e.startDel("齿轮工坊")
	if err != nil {
		t.Fatal(err)
	}
	e.run()
	if v = e.get(1, v.ID); v.State != StateDone {
		t.Fatalf("删除：%s %s %q", v.State, v.ErrorCode, v.Reason)
	}
	if wv, _ = e.s.List(e.ctx, e.op, 1, 0, 0); wv.Dlc != nil || hasBlocker(wv.Can.Blockers[KindAttachMaster], "already_attached") || audits() != 1 {
		t.Fatalf("真删之后标成已摘：%+v %+v 审计 %d", wv.Dlc, wv.Can.Blockers[KindAttachMaster], audits())
	}
}

// 没摘干净的照旧不删（is_slave，说明里写读到的）：这件的详情还是副包；详情已经 off 但主包名单里还有它；主包读不到。平台记的"挂过"
// 不动。
func TestDeleteStillAttachedBlocked(t *testing.T) {
	for name, c := range map[string]struct {
		setup func(e *env)
		want  string
	}{
		"详情还是副包": {func(e *env) {
			e.ne.detail[item1] = strings.Replace(initDetail(item1, "齿轮工坊", ""), `"dlc_type":"off","master":null`,
				`"dlc_type":"slave","master":{"item_id":"`+masterID+`"}`, 1)
		}, "这件是副包"},
		"主包名单里还有它": {func(e *env) {
			e.ne.detail[item1] = initDetail(item1, "齿轮工坊", "")
		}, "主包「"},
		"主包读不到": {func(e *env) {
			e.ne.detail[item1] = initDetail(item1, "齿轮工坊", "")
			delete(e.ne.detail, masterID)
		}, "读主包的详情失败"},
		// b115：读回来的主包详情不是那一件（item_id 对不上）按读不到处理。
		"主包详情不是那一件": {func(e *env) {
			e.ne.detail[item1] = initDetail(item1, "齿轮工坊", "")
			e.ne.detail[masterID] = strings.Replace(masterDetail("master", slaveListJSON(slaveIDs...)), `{"item_id":"`+masterID, `{"item_id":"4600000000000000051`, 1)
		}, "读回来的主包详情不是那一件"},
		// b115：主包 404 但还在作品列表里、这件的 dlc_type 不是 off：都照旧不删。
		"主包 404、还在作品列表里": {func(e *env) {
			e.ne.detail[item1] = initDetail(item1, "齿轮工坊", "")
			e.s.Writer = &goneNE{fakeNE: e.ne, gone: map[string]bool{masterID: true}}
		}, "主包还在本账号的作品列表里"},
		"主包 404、这件的 dlc_type 空着": {func(e *env) {
			e.ne.detail[item1] = strings.Replace(initDetail(item1, "齿轮工坊", ""), `"dlc_type":"off"`, `"dlc_type":""`, 1)
			e.s.Writer = &goneNE{fakeNE: e.ne, gone: map[string]bool{masterID: true}}
			e.ne.items[masterID].hidden = true
		}, "读主包的详情失败"},
	} {
		e := attachedEnv(t)
		c.setup(e)
		v, err := e.startDel("齿轮工坊")
		if err != nil {
			t.Fatalf("%s 发起：%v", name, err)
		}
		e.run()
		if v = e.get(1, v.ID); v.State != StateFailed || v.ErrorCode != "is_slave" || !strings.Contains(v.Reason, c.want) ||
			e.ne.writeCount() != 1 {
			t.Errorf("%s：%s %s %q 写 %d 次", name, v.State, v.ErrorCode, v.Reason, e.ne.writeCount())
		}
		if wv, _ := e.s.List(e.ctx, e.op, 1, 0, 0); wv.Dlc == nil {
			t.Errorf("%s：不该标成已摘", name)
		}
	}
}

// goneNE：gone 里的作品读详情回 404（在网易上删了）。
type goneNE struct {
	*fakeNE
	mu   sync.Mutex
	gone map[string]bool
}

func (g *goneNE) ReadItemDetail(ctx context.Context, a int64, p, itemID string) (json.RawMessage, error) {
	g.mu.Lock()
	gone := g.gone[itemID]
	g.mu.Unlock()
	if gone {
		return nil, &netease.APIError{HTTPStatus: http.StatusNotFound, Message: "网易开发者平台请求失败（HTTP 404）"}
	}
	return g.fakeNE.ReadItemDetail(ctx, a, p, itemID)
}

// b115：主包在网易上删了之后（这件的详情 dlc_type off、主包不在本账号完整的作品列表里、读主包的详情 404）当作已摘、放行：预览给出判断
// （master_gone）、不改平台记的；后台真删时标成已摘、审计。列表不完整时照旧不删。
func TestDeleteAfterMasterDeleted(t *testing.T) {
	e := attachedEnv(t)
	e.ne.detail[item1] = initDetail(item1, "齿轮工坊", "")
	e.s.Writer = &goneNE{fakeNE: e.ne, gone: map[string]bool{masterID: true}}
	e.ne.mu.Lock()
	e.ne.items[masterID].hidden = true
	e.ne.mu.Unlock()
	p, err := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindDelete})
	if err != nil || len(p.Blockers) != 0 || p.Work.Detached == nil || p.Work.Detached.How != "master_gone" {
		t.Fatalf("预览删除：%v %+v %+v", err, p.Blockers, p.Work)
	}
	if wv, _ := e.s.List(e.ctx, e.op, 1, 0, 0); wv.Dlc == nil {
		t.Fatal("预览不该改平台记的")
	}
	e.ne.incomplete = true
	v, err := e.startDel("齿轮工坊")
	if err != nil {
		t.Fatal(err)
	}
	e.run()
	if v = e.get(1, v.ID); v.State != StateFailed || v.ErrorCode != "list_incomplete" {
		t.Fatalf("列表不完整：%s %s %q", v.State, v.ErrorCode, v.Reason)
	}
	e.ne.incomplete = false
	if v, err = e.startDel("齿轮工坊"); err != nil {
		t.Fatal(err)
	}
	e.run()
	if v = e.get(1, v.ID); v.State != StateDone {
		t.Fatalf("删除：%s %s %q", v.State, v.ErrorCode, v.Reason)
	}
	var how string
	_ = e.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = ?`, ActionDetached).Scan(&how)
	if wv, _ := e.s.List(e.ctx, e.op, 1, 0, 0); wv.Dlc != nil || !strings.Contains(how, "master_gone") {
		t.Fatalf("真删之后：%+v %s", wv.Dlc, how)
	}
}
