package works

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"arris/internal/netease"
)

// 挂到主包（b85）的测试：主包名下 6 件副包（4 件在架、1 件 init、1 件已删的残留——不在作品列表里、读详情 404），这件作品 init、
// 不设。

const masterID = "4600000000000000050"

var slaveIDs = []string{"4600000000000000061", "4600000000000000062", "4600000000000000063", "4600000000000000064",
	"4600000000000000065", "4600000000000000066"}

func slaveListJSON(ids ...string) string {
	var parts []string
	for i, id := range ids {
		parts = append(parts, `{"item_id": "`+id+`", "item_name": "副包`+itoa(int64(i+1))+`"}`) // 带空格：原文要原样带回
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// itemsJoined 是名单各项原文用逗号接起来（发出去的写法：每一项原文不动，项与项之间没有空格）。
func itemsJoined(ids ...string) string {
	var parts []string
	for i, id := range ids {
		parts = append(parts, `{"item_id": "`+id+`", "item_name": "副包`+itoa(int64(i+1))+`"}`)
	}
	return strings.Join(parts, ",")
}

func masterDetail(dlcType, list string) string {
	return `{"item_id":"` + masterID + `","item_name":"青铜重工","status":"online","dlc_info":{"dlc_switch":true,"dlc_type":"` + dlcType +
		`","master":{"item_id":"` + masterID + `","item_name":"青铜重工"},"slave_list":` + list + `},"online_dlc_id":"` + masterID + `"}`
}

func selfDetail() string {
	return `{"item_id":"` + item1 + `","item_name":"齿轮工坊","info":"<p>介绍</p>","mystery_key":{"keep":[1,2]},"status":"init",
		"create_time":"2026-12-09T00:00:00.000000+00:00","pri_type":2,"item_version":"0.1",
		"dlc_info":{"dlc_switch":false,"dlc_type":"off","master":null,"slave_list":null},"pri_effect_type":null,"sub_effect_type":"",
		"prerequisite_items":[]}`
}

// attachEnv 是挂到主包要的：主包在平台的作品列表里（在架、add-ons，是候选），网易上主包、6 件副包、这件作品。
func attachEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (3, 1, ?, '青铜重工', 0, 0)`, masterID)
	e.exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, pri_type, first_seen_at, last_seen_at)
		VALUES (3, 3, 1, 'pe', ?, 'online', 2, 0, 0)`, masterID)
	e.ne.set(masterID, netease.ItemStatusOnline, "")
	for i, id := range slaveIDs {
		switch i {
		case 4:
			e.ne.set(id, netease.ItemStatusInit, "")
		case 5:
			e.ne.items[id] = &fakeItem{hidden: true} // 已删作品的残留：列表里没有，详情 404
		default:
			e.ne.set(id, netease.ItemStatusOnline, "")
		}
	}
	e.ne.detail[masterID] = masterDetail("master", slaveListJSON(slaveIDs...))
	e.ne.detail[item1] = selfDetail()
	return e
}

func (e *env) attach() *OperationView {
	e.t.Helper()
	v, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindAttachMaster, MasterItemID: masterID, ListDigest: slaveDigest(slaveIDs...)})
	if err != nil {
		e.t.Fatalf("发起：%v", err)
	}
	return v
}

// slaveDigest 是这些编号组成的名单的摘要（同预览的 list_digest）。
func slaveDigest(ids ...string) string {
	refs := make([]SlaveRef, 0, len(ids))
	for _, id := range ids {
		refs = append(refs, SlaveRef{ItemID: id})
	}
	return listDigest(refs)
}

func (e *env) masterList() []string {
	e.t.Helper()
	var d struct {
		DLC struct {
			SlaveList []struct {
				ItemID string `json:"item_id"`
			} `json:"slave_list"`
		} `json:"dlc_info"`
	}
	e.ne.mu.Lock()
	_ = json.Unmarshal([]byte(e.ne.detail[masterID]), &d)
	e.ne.mu.Unlock()
	var out []string
	for _, s := range d.DLC.SlaveList {
		out = append(out, s.ItemID)
	}
	return out
}

// 预览会读网易（作品列表、主包、这件作品）：给出主包此刻的名单（6 项，残留那项"列表里没有"）、要发的 dlc_info（6 项原文、先后
// 不变，末尾自己）、POST …/update；没写。
func TestAttachPreview(t *testing.T) {
	e := attachEnv(t)
	p, err := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindAttachMaster, MasterItemID: masterID})
	if err != nil || len(p.Blockers) != 0 || p.Method != "POST" || p.Path != "items/categories/pe/"+item1+"/update" || string(p.Body) != "null" ||
		!slices.Equal(p.Reads, []string{"作品列表", "这件作品的详情", "主包的详情"}) || p.Master == nil || p.Master.Count != 6 ||
		p.ListDigest != slaveDigest(slaveIDs...) || len(p.Lost) != 0 ||
		p.Master.Name != "青铜重工" || p.Master.Status != "online" || len(p.Unverified) != 3 || p.OtherKeys == "" {
		t.Fatalf("预览：%+v %v", p, err)
	}
	if s := p.Master.Slaves; s[5].InList || s[5].Status != "" || !s[4].InList || s[4].Status != "init" || s[0].ItemID != slaveIDs[0] {
		t.Fatalf("名单：%+v", s)
	}
	want := `{"dlc_switch":true,"dlc_type":"slave","master":{"item_id":"` + masterID + `","item_name":"青铜重工"},"slave_list":[` +
		itemsJoined(slaveIDs...) + `,{"item_id":"` + item1 + `","item_name":"齿轮工坊"}]}`
	if string(p.DLCInfo) != want {
		t.Fatalf("dlc_info：\n%s\n%s", p.DLCInfo, want)
	}
	if e.ne.writeCount() != 0 {
		t.Fatal("预览写了")
	}
}

// 挂上：写一次整份往返的更新——名单是 6 项原样（先后不变、原文的空格也在）加自己；别的键照最新详情（只读的去掉、为空的效果类型
// 去掉、不认识的照旧），末尾 is_check_apply: false；写完读主包和这件，原有的都在、自己挂上了 → done；list_before 记下 6 项；
// 平台确认过的主包 / 副包（dlc）给出来。
func TestAttachMasterDone(t *testing.T) {
	e := attachEnv(t)
	v := e.attach()
	if v.State != StatePending || v.Kind != KindAttachMaster || v.MasterItemID != masterID || v.Method != "POST" {
		t.Fatalf("发起：%+v", v)
	}
	e.run()
	v = e.get(1, v.ID)
	if v.State != StateDone || e.ne.writeCount() != 1 || len(v.ListBefore) != 6 || v.ListBefore[5].ItemID != slaveIDs[5] || len(v.Missing) != 0 ||
		v.MasterName != "青铜重工" || v.StatusBefore != "init" {
		t.Fatalf("挂上：%+v", v)
	}
	w := e.ne.writes[0]
	raw := string(w.raw)
	if w.op != "update" || w.itemID != item1 || !strings.Contains(raw, `"slave_list":[`+itemsJoined(slaveIDs...)+`,{"item_id":"`+item1+`","item_name":"齿轮工坊"}]}`) ||
		!strings.HasSuffix(raw, `"is_check_apply":false}`) || !strings.Contains(raw, `"mystery_key":{"keep":[1,2]}`) {
		t.Fatalf("正文：%s", raw)
	}
	for _, k := range []string{"item_id", "status", "create_time", "pri_effect_type", "sub_effect_type"} {
		if _, ok := w.body[k]; ok {
			t.Errorf("带了 %s", k)
		}
	}
	if !slices.Equal(e.masterList(), append(slices.Clone(slaveIDs), item1)) {
		t.Fatalf("主包的名单：%v", e.masterList())
	}
	w2, _ := e.s.List(e.ctx, e.op, 1, 0, 0)
	if w2.Dlc == nil || w2.Dlc.MasterItemID != masterID || w2.Dlc.OperationID != v.ID {
		t.Fatalf("dlc：%+v", w2.Dlc)
	}
	if got := e.actions(v.ID); !slices.Equal(got, []string{"started", "result"}) {
		t.Fatalf("审计：%v", got)
	}
}

// 写之前的几次读任何一条不满足就不发：主包读不到、形状不对、还不是主包、没上架、作品列表不完整、这件不是 init、已经是别人的
// 副包；已经挂在这个主包下的：不发，直接算挂上了。
func TestAttachMasterNotSent(t *testing.T) {
	cases := map[string]struct {
		prep func(e *env)
		code string
	}{
		"主包读不到":     {func(e *env) { delete(e.ne.detail, masterID) }, "master_read_failed"},
		"名单不是数组":    {func(e *env) { e.ne.detail[masterID] = masterDetail("master", `{"a":1}`) }, "master_shape_unknown"},
		"名单是 null":  {func(e *env) { e.ne.detail[masterID] = masterDetail("master", `null`) }, "master_shape_unknown"},
		"名单项没编号":    {func(e *env) { e.ne.detail[masterID] = masterDetail("master", `[{"item_name":"x"}]`) }, "master_shape_unknown"},
		"还不是主包":     {func(e *env) { e.ne.detail[masterID] = masterDetail("off", `null`) }, "master_not_master"},
		"主包没上架":     {func(e *env) { e.ne.set(masterID, netease.ItemStatusInit, "") }, "master_not_online"},
		"列表不完整":     {func(e *env) { e.ne.incomplete = true }, "list_incomplete"},
		"这件不是 init": {func(e *env) { e.ne.set(item1, netease.ItemStatusOnline, "") }, "status_not_allowed"},
		"已是别人的副包": {func(e *env) {
			e.ne.detail[item1] = strings.Replace(selfDetail(), `"dlc_type":"off","master":null`, `"dlc_type":"slave","master":{"item_id":"4600000000000000099"}`, 1)
		}, "already_slave"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := attachEnv(t)
			v := e.attach()
			c.prep(e)
			e.run()
			if v = e.get(1, v.ID); v.State != StateFailed || v.ErrorCode != c.code || e.ne.writeCount() != 0 {
				t.Fatalf("%s %s %s，写了 %d 次", v.State, v.ErrorCode, v.Reason, e.ne.writeCount())
			}
			p, _ := e.s.Preview(e.ctx, e.op, 1, StartInput{Kind: KindAttachMaster, MasterItemID: masterID})
			if !slices.ContainsFunc(p.Blockers, func(b Blocker) bool { return b.Code == c.code }) {
				t.Fatalf("预览：%+v", p.Blockers)
			}
		})
	}
	e := attachEnv(t)
	e.ne.detail[item1] = strings.Replace(selfDetail(), `"dlc_type":"off","master":null`, `"dlc_type":"slave","master":{"item_id":"`+masterID+`"}`, 1)
	v := e.attach()
	e.run()
	if v = e.get(1, v.ID); v.State != StateDone || v.ErrorCode != "already_attached" || e.ne.writeCount() != 0 {
		t.Fatalf("已经挂上了：%+v", v)
	}
}

// 网易接受了，但主包原有的少了一项：结果不明（slaves_missing），不见的那一项写明、发通知（一次），list_before 留着；不自动补救。
func TestAttachSlavesMissing(t *testing.T) {
	e := attachEnv(t)
	var alerts []SlavesMissing
	e.s.Alert = func(_ context.Context, a SlavesMissing) error {
		alerts = append(alerts, a)
		return nil
	}
	e.ne.failNext("drop_one")
	v := e.attach()
	e.run()
	v = e.get(1, v.ID)
	if v.State != StateUnknown || v.ErrorCode != "slaves_missing" || len(v.Missing) != 1 || v.Missing[0].ItemID != slaveIDs[0] ||
		len(v.ListBefore) != 6 || e.ne.writeCount() != 1 || !strings.Contains(v.Reason, slaveIDs[0]) {
		t.Fatalf("少了：%+v", v)
	}
	if len(alerts) != 1 || alerts[0].MasterItemID != masterID || len(alerts[0].Missing) != 1 || alerts[0].AccountLabel != "账号 1" {
		t.Fatalf("通知：%+v", alerts)
	}
	if !v.Missing[0].InList || v.Missing[0].Status != "online" || !strings.Contains(v.Reason, "写之前是「已上架」") {
		t.Fatalf("少了的要带写之前的状态：%+v", v.Missing)
	}
	// 核对：自己挂上了（effective），不见的照样列出。
	v, err := e.s.Check(e.ctx, e.op, 1, v.ID)
	if err != nil || v.Check.Outcome != OutcomeEffective || len(v.Check.Missing) != 1 || len(alerts) != 1 {
		t.Fatalf("核对：%v %+v", err, v.Check)
	}
	// r12 M1：少了副包时定结论要人明说知道（409 missing_unacknowledged，reasons 是少了的编号）。
	_, err = e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionDone})
	var me *MissingError
	if !errors.As(err, &me) || !slices.Equal(me.ErrorReasons(), []string{slaveIDs[0]}) {
		t.Fatalf("没带 missing_acknowledged：%v", err)
	}
	wantCode(t, err, "missing_unacknowledged")
	if v, err = e.s.Resolve(e.ctx, e.op, 1, v.ID, ResolveInput{Decision: DecisionDone, MissingAcknowledged: true}); err != nil || v.State != StateDone ||
		len(v.ListBefore) != 6 || len(v.Missing) != 1 || v.ResolvedFrom != "slaves_missing" || v.ErrorCode != "" || v.Reason != "人工定结论：生效了" ||
		v.ResolvedByName == nil || !v.Can.Check {
		t.Fatalf("定结论：%v %+v", err, v)
	}
	w, _ := e.s.List(e.ctx, e.op, 1, 0, 0)
	if w.Dlc == nil || !w.Dlc.HasMissing || len(w.Dlc.Missing) != 1 {
		t.Fatalf("dlc：%+v", w.Dlc)
	}
	var detail string
	_ = e.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = ? AND target = ?`, ActionResolved, itoa(v.ID)).Scan(&detail)
	if !strings.Contains(detail, `"missing_acknowledged":true`) || !strings.Contains(detail, `"missing_count":1`) ||
		!strings.Contains(detail, `"item_id":"`+slaveIDs[0][15:]+`"`) {
		t.Fatalf("审计：%s", detail)
	}
	// 在网页上补回之后再核对（定成生效之后、少了的还没回来时还能核对）：missing 清空，dlc 不再标缺失。
	e.ne.detail[masterID] = masterDetail("master", slaveListJSON(append(append([]string{}, slaveIDs...), item1)...))
	if v, err = e.s.Check(e.ctx, e.op, 1, v.ID); err != nil || len(v.Missing) != 0 || v.State != StateDone || v.Can.Check {
		t.Fatalf("补回之后：%v %+v", err, v)
	}
	if w, _ = e.s.List(e.ctx, e.op, 1, 0, 0); w.Dlc == nil || w.Dlc.HasMissing {
		t.Fatalf("补回之后的 dlc：%+v", w.Dlc)
	}
}

// 网易明确拒绝（「关联主包未上架」）：rejected，原文照存；再读主包，名单没变。
func TestAttachRejected(t *testing.T) {
	e := attachEnv(t)
	e.ne.failNext("unlisted")
	v := e.attach()
	e.run()
	v = e.get(1, v.ID)
	if v.State != StateRejected || v.NeteaseStatus != "fail" || v.NeteaseMsg != "关联主包未上架" || len(v.Missing) != 0 ||
		!slices.Equal(e.masterList(), slaveIDs) {
		t.Fatalf("被拒：%+v %v", v, e.masterList())
	}
}

// 超时：结果不明、没有第二个请求；核对的三种结果——没生效（还是 off、名单里没有它）、生效了（照单收下了）、看不出来（这件说是
// 副包、主包名单里却没有它）。
func TestAttachUnknownCheck(t *testing.T) {
	check := func(script string, tweak func(e *env)) *OperationView {
		t.Helper()
		e := attachEnv(t)
		e.ne.failNext(script)
		v := e.attach()
		e.run()
		e.run()
		if v = e.get(1, v.ID); v.State != StateUnknown || v.ErrorCode != "write_unknown" || e.ne.writeCount() != 1 {
			t.Fatalf("结果不明：%+v", v)
		}
		if tweak != nil {
			tweak(e)
		}
		v, err := e.s.Check(e.ctx, e.op, 1, v.ID)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := check("timeout", nil); v.Check.Outcome != OutcomeNotEffective || len(v.Check.Missing) != 0 {
		t.Fatalf("没生效：%+v", v.Check)
	}
	if v := check("applied_unknown", nil); v.Check.Outcome != OutcomeEffective || !v.Can.ResolveDone {
		t.Fatalf("生效了：%+v", v.Check)
	}
	if v := check("timeout", func(e *env) {
		e.ne.detail[item1] = strings.Replace(selfDetail(), `"dlc_type":"off","master":null`, `"dlc_type":"slave","master":{"item_id":"`+masterID+`"}`, 1)
	}); v.Check.Outcome != OutcomeUnclear {
		t.Fatalf("看不出来：%+v", v.Check)
	}
}

// 发起时的检查：主包要给（或者从提交的资料里取）、是 19 位编号、不是自己、在候选里；这件要是 init；撤回提审这些种类不带主包。
func TestAttachStartChecks(t *testing.T) {
	e := attachEnv(t)
	for _, in := range []StartInput{{Kind: KindAttachMaster}, {Kind: KindAttachMaster, MasterItemID: "12"},
		{Kind: KindAttachMaster, MasterItemID: item1}, {Kind: KindApplyReview, MasterItemID: masterID}} {
		_, err := e.s.Start(e.ctx, e.op, 1, in)
		wantCode(t, err, "bad_master")
	}
	dg := slaveDigest(slaveIDs...)
	_, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindAttachMaster, MasterItemID: item2, ListDigest: dg})
	wantBlocked(t, err, "master_not_candidate")
	_, err = e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindAttachMaster, MasterItemID: masterID, Note: "x"})
	wantCode(t, err, "bad_note")
	// 没带预览给的名单摘要（r12 M4）：400。
	for _, bad := range []string{"", "ABC", strings.Repeat("G", 64)} {
		_, err = e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindAttachMaster, MasterItemID: masterID, ListDigest: bad})
		wantCode(t, err, "bad_list_digest")
	}
	e.exec(`UPDATE listings SET status = 'reviewing' WHERE id = 1`)
	_, err = e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindAttachMaster, MasterItemID: masterID, ListDigest: dg})
	wantBlocked(t, err, "status_not_allowed")
	e.exec(`UPDATE listings SET status = 'init', pri_type = 9 WHERE id = 1`)
	_, err = e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindAttachMaster, MasterItemID: masterID, ListDigest: dg})
	wantBlocked(t, err, "not_supported")
	e.exec(`UPDATE listings SET pri_type = NULL WHERE id = 1`)
	// 从已传到网易的提交资料里取主包。
	e.exec(`INSERT INTO submissions (id, kind, account_id, platform, title, form, initial_form_digest, state, revision, created_by, created_at, updated_at, ended_at)
		VALUES (9, 'new', 1, 'pe', 't', json_object('dlc_type', 'slave', 'dlc_master', ?), ?, 'sent', 3, 1, 0, 0, 1)`, masterID, strings.Repeat("0", 64))
	e.exec(`INSERT INTO submission_sends (submission_id, started_at, updated_at, item_id, listing_id) VALUES (9, 0, 0, ?, 1)`, item1)
	sub := int64(9)
	v, err := e.s.Start(e.ctx, e.op, 1, StartInput{Kind: KindAttachMaster, SubmissionID: &sub, ListDigest: dg})
	if err != nil || v.MasterItemID != masterID || v.SubmissionID == nil {
		t.Fatalf("从提交取主包：%v %+v", err, v)
	}
}
