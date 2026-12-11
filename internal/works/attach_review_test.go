package works

// r12 评审（评 640cadd）的复现（b89 搬进仓库，断言改成修好之后的行为）。

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/netease"
)

// hookNE 在假网易外面包一层：写之后、读某件详情之前各插一手（模拟网易那边或网页上的人在这些时刻改了东西）。
type hookNE struct {
	*fakeNE
	afterWrite func()
	beforeRead func(itemID string)
}

func (h *hookNE) WriteItem(ctx context.Context, a int64, itemID string, body []byte) (*netease.WriteResult, error) {
	res, err := h.fakeNE.WriteItem(ctx, a, itemID, body)
	if h.afterWrite != nil {
		h.afterWrite()
	}
	return res, err
}

func (h *hookNE) OperateWork(ctx context.Context, a int64, itemID, op string, body []byte) (*netease.WriteResult, error) {
	res, err := h.fakeNE.OperateWork(ctx, a, itemID, op, body)
	if h.afterWrite != nil {
		h.afterWrite()
	}
	return res, err
}

func (h *hookNE) ReadItemDetail(ctx context.Context, a int64, p, itemID string) (json.RawMessage, error) {
	if h.beforeRead != nil {
		h.beforeRead(itemID)
	}
	return h.fakeNE.ReadItemDetail(ctx, a, p, itemID)
}

func (e *env) hook() *hookNE {
	h := &hookNE{fakeNE: e.ne}
	e.s.Writer = h
	return h
}

// setMasterList 把网易上主包的名单换成 ids（照 masterDetail 的写法）。
func (e *env) setMasterList(ids ...string) {
	e.ne.mu.Lock()
	defer e.ne.mu.Unlock()
	e.ne.detail[masterID] = masterDetail("master", slaveListJSON(ids...))
}

func (e *env) alerts() *[]SlavesMissing {
	var mu sync.Mutex
	out := &[]SlavesMissing{}
	e.s.Alert = func(_ context.Context, a SlavesMissing) error {
		mu.Lock()
		defer mu.Unlock()
		*out = append(*out, a)
		return nil
	}
	return out
}

func without(ids []string, drop string) []string {
	return slices.DeleteFunc(slices.Clone(ids), func(s string) bool { return s == drop })
}

func (e *env) attachWith(in StartInput) *OperationView {
	e.t.Helper()
	in.Kind, in.MasterItemID = KindAttachMaster, masterID
	v, err := e.s.Start(e.ctx, e.op, 1, in)
	if err != nil {
		e.t.Fatalf("发起：%v", err)
	}
	return v
}

// M1（原 TestR12NotDoneCementsLoss）：写之后少了一件（这件自己也没挂上）→ 定成没生效要带 missing_acknowledged；再发起时以前在名单
// 里、在作品列表里的那件此刻不在了 → 不发（master_lost_slaves，列出来）；发起时带 lost_acknowledged 才放行。
func TestNotDoneThenLostSlavesBlocked(t *testing.T) {
	e := attachEnv(t)
	h := e.hook()
	e.ne.failNext("ignore")
	h.afterWrite = func() { e.setMasterList(without(slaveIDs, slaveIDs[0])...) }
	v := e.attach()
	e.run()
	h.afterWrite = nil
	if v = e.get(1, v.ID); v.State != StateUnknown || v.ErrorCode != "slaves_missing" {
		t.Fatalf("写完：%+v", v)
	}
	e.clock.Advance(ResolveWait)
	v, err := e.s.Check(e.ctx, e.op, 1, v.ID)
	if err != nil || v.Check.Outcome != OutcomeNotEffective || len(v.Check.Missing) != 1 {
		t.Fatalf("核对：%v %+v", err, v.Check)
	}
	_, err = e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionNotDone})
	wantCode(t, err, "missing_unacknowledged")
	if v, err = e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionNotDone, MissingAcknowledged: true}); err != nil || v.State != StateNotDone {
		t.Fatalf("定成没生效：%v %+v", err, v)
	}
	// 再发起：预览里列出以前在、现在不在的；不放行就不发。
	p, _ := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindAttachMaster, MasterItemID: masterID})
	if len(p.Lost) != 1 || p.Lost[0].ItemID != slaveIDs[0] || !slices.ContainsFunc(p.Blockers, func(b Blocker) bool { return b.Code == "master_lost_slaves" }) {
		t.Fatalf("预览：%+v %+v", p.Lost, p.Blockers)
	}
	w := e.attachWith(StartInput{ListDigest: p.ListDigest})
	e.run()
	if w = e.get(1, w.ID); w.State != StateFailed || w.ErrorCode != "master_lost_slaves" || !strings.Contains(w.Reason, slaveIDs[0]) || e.ne.writeCount() != 1 {
		t.Fatalf("没放行：%+v", w)
	}
	w = e.attachWith(StartInput{ListDigest: p.ListDigest, LostAcknowledged: true})
	e.run()
	if w = e.get(1, w.ID); w.State != StateDone || !w.LostAcknowledged || e.ne.writeCount() != 2 {
		t.Fatalf("放行之后：%+v", w)
	}
}

// M4（原 TestR12EmptyMasterList、TestR12MasterPointerAndName）：主包的名单是空数组、dlc_info.master 指向别的作品、名字取不到
// 都不写（master_shape_unknown）；名字优先用 dlc_info.master.item_name，空时用顶层 item_name。
func TestMasterShapeTightened(t *testing.T) {
	for name, c := range map[string]struct {
		detail string
		want   string // 空 = 发出去，master.item_name 是这个
		named  string
	}{
		"空名单": {detail: masterDetail("master", "[]"), want: "master_shape_unknown"},
		"指向别人": {detail: `{"item_id":"` + masterID + `","item_name":"青铜重工","status":"online","dlc_info":{"dlc_switch":true,"dlc_type":"master",` +
			`"master":{"item_id":"4600000000000000999","item_name":"别的"},"slave_list":` + slaveListJSON(slaveIDs...) + `}}`, want: "master_shape_unknown"},
		"名字都空": {detail: `{"item_id":"` + masterID + `","status":"online","dlc_info":{"dlc_switch":true,"dlc_type":"master",` +
			`"master":{"item_id":"` + masterID + `","item_name":""},"slave_list":` + slaveListJSON(slaveIDs...) + `}}`, want: "master_shape_unknown"},
		"只有顶层名字": {detail: `{"item_id":"` + masterID + `","item_name":"顶层的名字","status":"online","dlc_info":{"dlc_switch":true,"dlc_type":"master",` +
			`"master":{"item_id":"` + masterID + `"},"slave_list":` + slaveListJSON(slaveIDs...) + `}}`, named: "顶层的名字"},
		"两处不一样": {detail: `{"item_id":"` + masterID + `","item_name":"顶层的名字","status":"online","dlc_info":{"dlc_switch":true,"dlc_type":"master",` +
			`"master":{"item_id":"` + masterID + `","item_name":"网易的写法"},"slave_list":` + slaveListJSON(slaveIDs...) + `}}`, named: "网易的写法"},
	} {
		t.Run(name, func(t *testing.T) {
			e := attachEnv(t)
			e.ne.detail[masterID] = c.detail
			dg := slaveDigest(slaveIDs...)
			if c.want != "" {
				dg = slaveDigest()
			}
			v := e.attachWith(StartInput{ListDigest: dg})
			e.run()
			v = e.get(1, v.ID)
			if c.want != "" {
				if v.State != StateFailed || v.ErrorCode != c.want || e.ne.writeCount() != 0 {
					t.Fatalf("%+v", v)
				}
				return
			}
			var b struct {
				DLC struct {
					Master struct {
						Name string `json:"item_name"`
					} `json:"master"`
				} `json:"dlc_info"`
			}
			_ = json.Unmarshal(e.ne.writes[0].raw, &b)
			if v.State != StateDone || b.DLC.Master.Name != c.named || v.MasterName != c.named {
				t.Fatalf("%+v %s", v, b.DLC.Master.Name)
			}
		})
	}
}

// L1（原 TestR12RejectedRereadFails）：网易拒绝、之后再读主包失败 → 结果不明（rejected_unverified），网易的原文留着，可以核对。
func TestRejectedRereadFailsIsUnknown(t *testing.T) {
	e := attachEnv(t)
	h := e.hook()
	e.ne.failNext("unlisted")
	h.afterWrite = func() {
		e.ne.mu.Lock()
		delete(e.ne.detail, masterID)
		e.ne.mu.Unlock()
	}
	v := e.attach()
	e.run()
	if v = e.get(1, v.ID); v.State != StateUnknown || v.ErrorCode != "rejected_unverified" || v.NeteaseMsg == "" || !v.Can.Check {
		t.Fatalf("%+v", v)
	}
	h.afterWrite = nil
	e.ne.detail[masterID] = masterDetail("master", slaveListJSON(slaveIDs...))
	if v, err := e.s.Check(e.ctx, e.op, 1, v.ID); err != nil || v.Check.Outcome != OutcomeNotEffective || len(v.Check.Missing) != 0 {
		t.Fatalf("核对：%v %+v", err, v)
	}
}

// M2（原 TestR12MasterStatusChangeIgnored）：写之后主包的状态、item_version 变了 → 结果不明（related_changed），变了的件和前后值
// 记在操作里，发一条通知。核对时同样比。
func TestMasterStatusChangeReported(t *testing.T) {
	e := attachEnv(t)
	var rel []RelatedChanged
	e.s.AlertRelated = func(_ context.Context, a RelatedChanged) error { rel = append(rel, a); return nil }
	h := e.hook()
	h.afterWrite = func() {
		e.ne.set(masterID, netease.ItemStatusReviewing, "")
		e.ne.mu.Lock()
		e.ne.detail[masterID] = strings.Replace(e.ne.detail[masterID], `"item_id":"`+masterID+`"`, `"item_id":"`+masterID+`","item_version":"9.9"`, 1)
		e.ne.mu.Unlock()
	}
	v := e.attach()
	e.run()
	v = e.get(1, v.ID)
	keys := []string{}
	for _, c := range v.RelatedChanged {
		keys = append(keys, c.Role+"."+c.Key+":"+c.Before+"→"+c.After)
	}
	if v.State != StateUnknown || v.ErrorCode != "related_changed" || !slices.Contains(keys, "master.status:online→reviewing") || len(rel) != 1 {
		t.Fatalf("%+v %v %d", v, keys, len(rel))
	}
	if v, err := e.s.Check(e.ctx, e.op, 1, v.ID); err != nil || len(v.Check.RelatedChanged) == 0 || v.ErrorCode != "related_changed" || len(rel) != 1 {
		t.Fatalf("核对：%v %+v", err, v)
	}
}

// M4 / L2（原 TestR12WindowAddedSlaveLost）：读这件作品的详情时网页上的人给主包加了一件副包——主包最后读，名单里有它；但和预览时人
// 看过的名单对不上（list_digest）→ 不发（list_changed），要人重新预览。
func TestListChangedSincePreview(t *testing.T) {
	e := attachEnv(t)
	h := e.hook()
	extra := "4600000000000000070"
	h.beforeRead = func(id string) {
		if id == item1 {
			e.setMasterList(append(slices.Clone(slaveIDs), extra)...)
		}
	}
	v := e.attach()
	e.run()
	if v = e.get(1, v.ID); v.State != StateFailed || v.ErrorCode != "list_changed" || e.ne.writeCount() != 0 {
		t.Fatalf("%+v", v)
	}
	// 重新预览拿新的摘要：照常发，名单里有加进来的那件。
	h.beforeRead = nil
	p, _ := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindAttachMaster, MasterItemID: masterID})
	w := e.attachWith(StartInput{ListDigest: p.ListDigest})
	e.run()
	if w = e.get(1, w.ID); w.State != StateDone || len(w.ListBefore) != 7 {
		t.Fatalf("重新预览之后：%+v", w)
	}
}

// M3（原 TestR12ResidueDroppedLooksLikeLoss）：网易接受、把自己放最前、清掉已删作品的残留 → 照常生效（done），残留记在
// residue_dropped 给人看，不发通知；名单的先后变了也照样 done（原 TestR12ReorderedStillDone）。
func TestResidueDroppedIsDone(t *testing.T) {
	e := attachEnv(t)
	al := e.alerts()
	h := e.hook()
	h.afterWrite = func() { e.setMasterList(append([]string{item1}, without(slaveIDs, slaveIDs[5])...)...) }
	v := e.attach()
	e.run()
	v = e.get(1, v.ID)
	if v.State != StateDone || len(v.Missing) != 0 || len(v.ResidueDropped) != 1 || v.ResidueDropped[0].ItemID != slaveIDs[5] ||
		v.ResidueDropped[0].InList || len(*al) != 0 || !strings.Contains(v.Reason, "残留") {
		t.Fatalf("%+v %d", v, len(*al))
	}
	if v.ListBefore[5].InList || !v.ListBefore[0].InList || v.ListBefore[0].Status != "online" {
		t.Fatalf("list_before：%+v", v.ListBefore)
	}
}

// 原 TestR12RestartMidPlanRereads：读到一半服务退出 → 留在 pending、没写；这期间主包的名单变了，下一轮重新读——和预览时的名单
// 对不上，不发（list_changed）。
func TestRestartMidPlanListChanged(t *testing.T) {
	e := attachEnv(t)
	h := e.hook()
	ctx, cancel := context.WithCancel(context.Background())
	h.beforeRead = func(id string) {
		if id == item1 {
			cancel()
		}
	}
	v := e.attach()
	if _, err := e.s.Run(ctx); err != nil && ctx.Err() == nil {
		t.Fatal(err)
	}
	h.beforeRead = nil
	if st := e.get(1, v.ID).State; st != StatePending {
		t.Fatalf("取消后：%s", st)
	}
	e.setMasterList(slaveIDs[:3]...)
	e.clock.Advance(5 * time.Minute)
	e.run()
	if v = e.get(1, v.ID); v.State != StateFailed || v.ErrorCode != "list_changed" || e.ne.writeCount() != 0 {
		t.Fatalf("再跑：%+v", v)
	}
}

// L4：挂到主包的正文和 2.4 的更新共用"整份往返的底"：只读的键、is_check_apply、为空的效果类型去掉，sync_item_info 里值为 null
// 的键去掉，别的照原来的先后。
func TestAttachBodySharesRoundTripBase(t *testing.T) {
	detail := json.RawMessage(`{"item_id":"` + item1 + `","item_name":"齿轮工坊","sync_item_info":{"item_id":"x","game_host":null,"brief":"b"},` +
		`"pri_effect_type":null,"is_check_apply":true,"dlc_info":{"dlc_type":"off"},"info":"<p>i</p>"}`)
	b, err := attachBody(detail, []byte(`{"dlc_type":"slave"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"item_name":"齿轮工坊","sync_item_info":{"item_id":"x","brief":"b"},"dlc_info":{"dlc_type":"slave"},"info":"<p>i</p>","is_check_apply":false}`
	if string(b) != want {
		t.Fatalf("\n得到 %s\n想要 %s", b, want)
	}
}

// 挂到主包发起时主包的名字先从候选（平台的作品列表）填上，排着没发、读主包之前就停下的也有名字。
func TestAttachMasterNameAtStart(t *testing.T) {
	e := attachEnv(t)
	v := e.attach()
	if v.State != StatePending || v.MasterName != "青铜重工" || v.ListDigest != slaveDigest(slaveIDs...) {
		t.Fatalf("%+v", v)
	}
	e.clock.Advance(StaleAfter)
	e.run()
	if v = e.get(1, v.ID); v.ErrorCode != "stale_pending" || v.MasterName != "青铜重工" {
		t.Fatalf("过期之后：%+v", v)
	}
}
