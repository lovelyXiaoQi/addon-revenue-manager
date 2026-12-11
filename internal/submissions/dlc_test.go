package submissions

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// 前置与主副包的测试用的作品：账号 1 上一件在架的主包候选（add-ons）、一件在架的前置模组、一件没在架的前置模组；listing 1
// （item1）也是在架的 add-ons。
const (
	masterItem  = "4600000000000000050"
	prereqItem  = "4600000000000000060"
	offlineItem = "4600000000000000070"
)

func (e *env) dlcWorks() {
	e.t.Helper()
	e.exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES
		(10, 1, ?, '青铜重工 · 主包', 0, 0), (11, 1, ?, '青铜重工前置', 0, 0), (12, 1, ?, '下架的前置', 0, 0)`, masterItem, prereqItem, offlineItem)
	e.exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, pri_type, first_seen_at, last_seen_at) VALUES
		(10, 10, 1, 'pe', ?, 'online', 2, 0, 0), (11, 11, 1, 'pe', ?, 'online', 9, 0, 0), (12, 12, 1, 'pe', ?, 'init', 9, 0, 0)`,
		masterItem, prereqItem, offlineItem)
	e.exec(`UPDATE listings SET pri_type = 2 WHERE id = 1`)
}

func dlcCodes(blockers []string) []string {
	var out []string
	for _, b := range blockers {
		if b == "dlc_type" || b == "dlc_master" || b == "prerequisite_item_ids" {
			out = append(out, b)
		}
	}
	return out
}

// 资料的键：保存时只查形状（各自的 bad_<键>），作品编号是 19 位数字的字符串，前置组件去重；候选是同一个账号在架的前置模组和
// add-ons（主包不含自己）；提交审批前的检查：副包没指明主包、主包和前置不在候选里、前置超过上限、设成主包。电脑版的提交里这
// 三个键按不认识的键原样留着。
func TestDLCFormOptionsAndBlockers(t *testing.T) {
	e := newEnv(t)
	e.dlcWorks()
	e.s.Forms = &fakeOptions{o: readyOptions()}
	sub := e.newDraft(e.owner, KindNew, 0)
	for k, raw := range map[string]string{FieldDLCType: `"main"`, FieldDLCMaster: `4600000000000000050`, FieldPrerequisites: `["123"]`} {
		_, err := e.save(e.owner, sub.ID, rawPatch(k, raw))
		wantCode(t, err, "bad_"+k)
	}
	v := e.mustSave(e.owner, sub.ID, rawPatch(FieldDLCType, `"slave"`, FieldPrerequisites, `["`+prereqItem+`", " `+prereqItem+`"]`))
	if string(v.Form[FieldPrerequisites]) != `["`+prereqItem+`"]` || !slices.Equal(dlcCodes(v.Blockers), []string{"dlc_master"}) ||
		v.BlockerDetails["dlc_master"] != "未填：主包" {
		t.Fatalf("%s %v %v", v.Form[FieldPrerequisites], v.Blockers, v.BlockerDetails)
	}
	o, err := e.s.OptionsFor(e.ctx, &v.Submission)
	if err != nil || len(o.Prerequisites) != 1 || o.Prerequisites[0].ItemID != prereqItem || o.Prerequisites[0].Name != "青铜重工前置" ||
		len(o.DLCMasters) != 2 || o.PrerequisiteLimit != 1 {
		t.Fatalf("选项：%+v %+v %v", o.Prerequisites, o.DLCMasters, err)
	}
	v = e.mustSave(e.owner, sub.ID, rawPatch(FieldDLCMaster, `"4600000000000000003"`, FieldPrerequisites, `["`+offlineItem+`"]`))
	if !slices.Equal(dlcCodes(v.Blockers), []string{"dlc_master", "prerequisite_item_ids"}) || v.BlockerDetails["dlc_master"] != "不符：主包" ||
		v.BlockerDetails["prerequisite_item_ids"] != "不符：前置组件" {
		t.Fatalf("不在候选里：%v %v", v.Blockers, v.BlockerDetails)
	}
	v = e.mustSave(e.owner, sub.ID, rawPatch(FieldDLCMaster, `"`+masterItem+`"`, FieldPrerequisites, `["`+prereqItem+`","`+masterItem+`"]`))
	if !slices.Equal(dlcCodes(v.Blockers), []string{"prerequisite_item_ids"}) || v.BlockerDetails["prerequisite_item_ids"] != "前置组件最多 1 个" {
		t.Fatalf("超过上限：%v %v", v.Blockers, v.BlockerDetails)
	}
	v = e.mustSave(e.owner, sub.ID, rawPatch(FieldPrerequisites, `["`+prereqItem+`"]`))
	if len(dlcCodes(v.Blockers)) != 0 {
		t.Fatalf("都在候选里：%v", v.Blockers)
	}
	v = e.mustSave(e.owner, sub.ID, rawPatch(FieldDLCType, `"master"`))
	if !slices.Equal(dlcCodes(v.Blockers), []string{"dlc_type"}) {
		t.Fatalf("设成主包：%v", v.Blockers)
	}
	v = e.mustSave(e.owner, sub.ID, rawPatch(FieldDLCType, `"off"`))
	if len(dlcCodes(v.Blockers)) != 0 {
		t.Fatalf("不设：%v", v.Blockers)
	}
	// 电脑版的提交：按不认识的键原样留着、不查。
	pc, err := e.s.Create(e.ctx, e.owner, CreateInput{Kind: KindNew, AccountID: 1, Platform: "pc"})
	if err != nil {
		t.Fatal(err)
	}
	v = e.mustSave(e.owner, pc.ID, rawPatch(FieldDLCType, `"main"`, FieldPrerequisites, `"x"`))
	if string(v.Form[FieldDLCType]) != `"main"` || len(dlcCodes(v.Blockers)) != 0 {
		t.Fatalf("电脑版的提交：%s %v", v.Form, v.Blockers)
	}
}

// slaveDetail 是照真机形状编的一件副包的详情（dlc_info 的 master 指向主包，slave_list 是主包名下全部副包、含它自己；顶层有
// online_dlc_id；前置组件 1 个）。
func slaveDetail(itemID, master string, siblings ...string) string {
	list := []string{`{"item_id":"` + itemID + `","item_name":"这件"}`}
	for _, s := range siblings {
		list = append(list, `{"item_id":"`+s+`","item_name":"兄弟"}`)
	}
	return strings.Replace(detailFor(itemID), `"dlc_info":{"dlc_switch":false,"dlc_type":"off","master":null,"slave_list":null}`,
		`"dlc_info":{"dlc_switch":true,"dlc_type":"slave","master":{"item_id":"`+master+`","item_name":"青铜重工 · 主包"},`+
			`"slave_list":[`+strings.Join(list, ",")+`]},"online_dlc_id":"`+master+`","prerequisite_items":[{"item_id":"`+prereqItem+`","item_name":"青铜重工前置"}]`, 1)
}

// 更新：从网易现状预填（副包、主包、前置），现状里给出名字和副包名单；只查改过的键（主包下架了、没改也不挡）；网易上是主包的
// 改不了。
func TestDLCPrefillAndUpdateChecks(t *testing.T) {
	se := newSendEnv(t)
	se.dlcWorks()
	se.ne.putItem(item1, slaveDetail(item1, masterItem, "4600000000000000081"))
	se.manualBases = true
	sub := se.newDraft(se.owner, KindUpdate, 1)
	se.runBases()
	v := se.get(se.owner, sub.ID)
	if v.Form.str(FieldDLCType) != DLCSlave || v.Form.str(FieldDLCMaster) != masterItem || string(v.Form[FieldPrerequisites]) != `["`+prereqItem+`"]` {
		t.Fatalf("预填：%s", v.Form)
	}
	b := se.base(sub.ID)
	if b.DLC == nil || b.DLC.Type != DLCSlave || !b.DLC.Switch || b.DLC.Master == nil || b.DLC.Master.ItemName != "青铜重工 · 主包" ||
		len(b.DLC.Slaves) != 2 || b.DLC.OnlineDLCID != masterItem || len(b.Prerequisites) != 1 {
		t.Fatalf("现状：%+v %+v", b.DLC, b.Prerequisites)
	}
	// 主包下架了：没改就不挡；改成一件不在候选里的才挡。
	se.exec(`UPDATE listings SET status = 'init' WHERE id = 10`)
	if v = se.get(se.owner, sub.ID); len(dlcCodes(v.Blockers)) != 0 {
		t.Fatalf("没改：%v", v.Blockers)
	}
	v = se.mustSave(se.owner, sub.ID, rawPatch(FieldDLCMaster, `"`+item1+`"`))
	if !slices.Equal(dlcCodes(v.Blockers), []string{"dlc_master"}) || v.BlockerDetails["dlc_master"] != "主包不能是这件作品自己" {
		t.Fatalf("指向自己：%v %v", v.Blockers, v.BlockerDetails)
	}
	// 网易上是主包的：改不了。
	se.exec(`UPDATE submission_bases SET form = json_set(form, '$.dlc_type', 'master') WHERE submission_id = ?`, sub.ID)
	v = se.mustSave(se.owner, sub.ID, rawPatch(FieldDLCType, `"off"`, FieldDLCMaster, `null`))
	if !slices.Equal(dlcCodes(v.Blockers), []string{"dlc_type"}) {
		t.Fatalf("主包改成别的：%v", v.Blockers)
	}
}

// 发送新建的副包、带前置：dlc_info 是 {dlc_switch: true, dlc_type: "slave", master: {item_id, item_name}, slave_list: 主包现有的
// 副包名单}（新建时自己没有编号，不含自己），前置两个键都带；主包的现状在传完文件时读一次（预览照它写）、写之前再读一次；
// 预览和发出去的逐项一致；没读到之前预览里是占位。
func TestDLCSendNew(t *testing.T) {
	withDLCWrite(t)
	se := newSendEnv(t)
	se.dlcWorks()
	se.ne.putItem(masterItem, `{"item_id":"`+masterItem+`","item_name":"青铜重工 · 云端花园 · 星光灯塔 · 札记","dlc_info":{"dlc_switch":true,"dlc_type":"master",`+
		`"master":null,"slave_list":[{"item_id":"4600000000000000081","item_name":"副包甲"},{"item_id":"4600000000000000082","item_name":"副包乙"}]}}`)
	v := se.approvedNew(newOpts{free: true})
	se.exec(`UPDATE submissions SET form = json_set(form, '$.dlc_type', 'slave', '$.dlc_master', ?, '$.prerequisite_item_ids', json(?)) WHERE id = ?`,
		masterItem, `["`+prereqItem+`"]`, v.ID)
	p, err := se.s.Preview(se.ctx, se.op, v.ID)
	if err != nil || !strings.Contains(string(p.Body), masterPlaceholder) {
		t.Fatalf("预览：%s %v", p.Body, err)
	}
	var keys []string
	for _, u := range p.Unverified {
		keys = append(keys, u.Key)
	}
	if !slices.Contains(keys, "dlc_info") || !slices.Contains(keys, "prerequisite_items、prerequisite_item_ids") {
		t.Fatalf("未核实：%v", keys)
	}
	se.mustSend(v.ID, true)
	se.run()
	p, _ = se.s.Preview(se.ctx, se.op, v.ID)
	v = se.get(se.op, v.ID)
	if _, err := se.s.Commit(se.ctx, se.op, v.ID, v.Revision); err != nil {
		t.Fatal(err)
	}
	se.run()
	if v = se.get(se.op, v.ID); v.State != StateSent {
		t.Fatalf("%s %+v", v.State, v.Send)
	}
	sent := se.ne.lastWrite().body
	if got, want := canon(t, se.maskReceipts(v.ID, sent)), canon(t, p.Body); got != want {
		t.Fatalf("预览和发出去的不一样：\n发出：%s\n预览：%s", got, want)
	}
	var m map[string]json.RawMessage
	_ = json.Unmarshal(sent, &m)
	wantDLC := `{"dlc_switch":true,"dlc_type":"slave","master":{"item_id":"` + masterItem + `","item_name":"青铜重工 · 云端花园 · 星光灯塔 · 札记"},` +
		`"slave_list":[{"item_id":"4600000000000000081","item_name":"副包甲"},{"item_id":"4600000000000000082","item_name":"副包乙"}]}`
	if canon(t, m["dlc_info"]) != canon(t, []byte(wantDLC)) {
		t.Fatalf("dlc_info：%s", m["dlc_info"])
	}
	if string(m["prerequisite_item_ids"]) != `["`+prereqItem+`"]` ||
		canon(t, m["prerequisite_items"]) != canon(t, []byte(`[{"item_id":"`+prereqItem+`","item_name":"青铜重工前置"}]`)) {
		t.Fatalf("前置：%s %s", m["prerequisite_item_ids"], m["prerequisite_items"])
	}
	// 不设主副包、没有前置的新建：照旧不带这几个键。
	v2 := se.approvedNew(newOpts{free: true})
	se.mustSend(v2.ID, false)
	se.run()
	if v2 = se.get(se.op, v2.ID); v2.State != StateSent {
		t.Fatalf("%s %+v", v2.State, v2.Send)
	}
	m = nil
	_ = json.Unmarshal(se.ne.lastWrite().body, &m)
	for _, k := range []string{"dlc_info", "prerequisite_items", "prerequisite_item_ids"} {
		if _, ok := m[k]; ok {
			t.Fatalf("不设也带了 %s", k)
		}
	}
}

// withDLCWrite 打开"主包 / 副包随发送写出"（这一版默认关着，见 dlcWriteVerified）：测完关回去。
func withDLCWrite(t *testing.T) {
	t.Helper()
	dlcWriteVerified = true
	t.Cleanup(func() { dlcWriteVerified = false })
}

// （开关打开时）选的主包本身是别人的副包：不拦，未核实里多一条；dlc_info 的 check 里带着主包现有副包的个数；主包的 slave_list
// 是 null 时不写（见 TestDLCMasterShape）。
func TestDLCMasterIsSlaveUnverified(t *testing.T) {
	withDLCWrite(t)
	keys := func(t2, list string) ([]string, []Unverified) {
		m, err := masterInfoOf(masterItem, json.RawMessage(`{"item_name":"主包","dlc_info":{"dlc_type":"`+t2+`","slave_list":`+list+`}}`))
		if err != nil {
			t.Fatal(err)
		}
		in := &bodyInput{sub: &Submission{Form: Form{FieldDLCType: encodeString(DLCSlave), FieldDLCMaster: encodeString(masterItem)}},
			works: map[string]string{}, master: m}
		var out []string
		us := in.dlcUnverified(map[string]any{"dlc_info": in.slaveDLC("", "")}, false)
		for _, u := range us {
			out = append(out, u.Key)
		}
		return out, us
	}
	one := `[{"item_id":"4600000000000000081","item_name":"甲"}]`
	if got, _ := keys(DLCSlave, one); !slices.Equal(got, []string{"dlc_info", "dlc_info.master"}) {
		t.Fatalf("主包是副包：%v", got)
	}
	got, us := keys(DLCMaster, one)
	if !slices.Equal(got, []string{"dlc_info"}) || !strings.Contains(us[0].Check, "发之前主包名下有 1 个副包") || !strings.Contains(us[0].Check, "核对个数没少") {
		t.Fatalf("主包：%v %+v", got, us)
	}

}

// 主包的现状：dlc_info 不是对象、slave_list 既不是数组也不是 null、名单里有一项不是带编号的对象——形状没见过；原文片段截短、
// 长数字打码。slave_list 是 null 或没有这个键：不当成空名单（r10 复查 N2，主包那一侧的名单没见过）。
func TestDLCMasterShape(t *testing.T) {
	for _, raw := range []string{`{"item_name":"x"}`, `{"dlc_info":"slave"}`, `{"dlc_info":{"slave_list":{"item_id":"4600000000000000081"}}}`,
		`{"dlc_info":{"slave_list":["4600000000000000081"]}}`, `{"dlc_info":{"slave_list":[{"item_name":"没编号"}]}}`, `[1]`,
		`{"dlc_info":{"slave_list":null}}`, `{"dlc_info":{"dlc_type":"off","slave_list":null}}`, `{"dlc_info":{}}`} {
		_, err := masterInfoOf(masterItem, json.RawMessage(raw))
		var me *masterError
		if !errors.As(err, &me) || me.code != "master_shape_unknown" || strings.Contains(me.reason, "4600000000000000081") {
			t.Fatalf("%s：%v", raw, err)
		}
	}
	for _, raw := range []string{`{"dlc_info":{"slave_list":[]}}`, `{"dlc_info":{"slave_list":[{"item_id":4600000000000000081}]}}`} {
		if _, err := masterInfoOf(masterItem, json.RawMessage(raw)); err != nil {
			t.Fatalf("%s：%v", raw, err)
		}
	}
}

// masterWithSlaves 是一件主包的详情：名下有 n 个副包。
func masterWithSlaves(n int, extra ...string) string {
	var list []string
	for i := range n {
		list = append(list, fmt.Sprintf(`{"item_id":"46000000000000001%02d","item_name":"副包%d"}`, i, i))
	}
	list = append(list, extra...)
	return `{"item_id":"` + masterItem + `","item_name":"主包","dlc_info":{"dlc_switch":true,"dlc_type":"master","master":null,"slave_list":[` +
		strings.Join(list, ",") + `]}}`
}

// 写之前读主包必须成功、而且是这一次发送里读到的（b78）：读不到时没有写请求、这次发送失败（master_read_failed，能原样再发）；
// 上一次发送留下的名单不会被用上；形状没见过的不写（master_shape_unknown）。主包名下有 6 个副包时：新建发出去的 slave_list 是
// 这 6 个，更新是这 6 个加自己。
func TestDLCMasterMustBeReadBeforeWrite(t *testing.T) {
	withDLCWrite(t)
	se := newSendEnv(t)
	se.dlcWorks()
	se.ne.putItem(masterItem, masterWithSlaves(6))
	v := se.approvedNew(newOpts{free: true})
	se.exec(`UPDATE submissions SET form = json_set(form, '$.dlc_type', 'slave', '$.dlc_master', ?) WHERE id = ?`, masterItem, v.ID)
	// 传完文件时读到了（6 个），停在待确认；之后主包读不到了：确认之后不写，失败、能再发。
	se.mustSend(v.ID, true)
	se.run()
	if p, _ := se.s.Preview(se.ctx, se.op, v.ID); strings.Count(string(p.Body), `"item_name":"副包`) != 6 {
		t.Fatalf("预览照读到的名单：%s", p.Body)
	}
	se.ne.mu.Lock()
	saved := se.ne.items[masterItem]
	delete(se.ne.items, masterItem)
	se.ne.mu.Unlock()
	v = se.get(se.op, v.ID)
	if _, err := se.s.Commit(se.ctx, se.op, v.ID, v.Revision); err != nil {
		t.Fatal(err)
	}
	se.run()
	v = se.get(se.op, v.ID)
	if v.State != StateFailed || v.Send.ErrorCode != "master_read_failed" || se.ne.writeCount() != 0 || !v.Can.Send {
		t.Fatalf("读不到主包：%s %+v，写了 %d 次", v.State, v.Send, se.ne.writeCount())
	}
	// 再发：上一次的名单清掉了；传完文件时读不到（预览写明没读到），写之前还是读不到——照样不写。
	se.mustSend(v.ID, true)
	se.run()
	if p, _ := se.s.Preview(se.ctx, se.op, v.ID); !strings.Contains(string(p.Body), masterPlaceholder) {
		t.Fatalf("没读到时预览写占位：%s", p.Body)
	}
	v = se.get(se.op, v.ID)
	_, _ = se.s.Commit(se.ctx, se.op, v.ID, v.Revision)
	se.run()
	if v = se.get(se.op, v.ID); v.State != StateFailed || v.Send.ErrorCode != "master_read_failed" || se.ne.writeCount() != 0 {
		t.Fatalf("旧名单被用上了：%s %+v", v.State, v.Send)
	}
	// 形状没见过：不写。
	se.ne.putItem(masterItem, `{"item_id":"`+masterItem+`","dlc_info":{"dlc_type":"master","slave_list":{"4600000000000000100":"副包"}}}`)
	se.mustSend(v.ID, false)
	se.run()
	if v = se.get(se.op, v.ID); v.State != StateFailed || v.Send.ErrorCode != "master_shape_unknown" || se.ne.writeCount() != 0 ||
		strings.Contains(v.Send.Reason, "4600000000000000100") {
		t.Fatalf("形状没见过：%s %+v", v.State, v.Send)
	}
	// 读得到了：新建发出去的是这 6 个。
	se.ne.putItem(masterItem, saved)
	se.mustSend(v.ID, false)
	se.run()
	if v = se.get(se.op, v.ID); v.State != StateSent || se.ne.writeCount() != 1 {
		t.Fatalf("%s %+v", v.State, v.Send)
	}
	var m map[string]json.RawMessage
	_ = json.Unmarshal(se.ne.lastWrite().body, &m)
	var dlc struct {
		SlaveList []map[string]string `json:"slave_list"`
	}
	_ = json.Unmarshal(m["dlc_info"], &dlc)
	if len(dlc.SlaveList) != 6 || dlc.SlaveList[0]["item_id"] != "4600000000000000100" {
		t.Fatalf("新建：%s", m["dlc_info"])
	}
	// 更新（不设 → 副包）：6 个加自己（主包的名单里原来就有自己的旧名字时去掉再加）。
	se.ne.putItem(masterItem, masterWithSlaves(6, `{"item_id":"`+item1+`","item_name":"旧名字"}`))
	se.ne.putItem(item1, detailFor(item1))
	se.manualBases = true
	sub := se.newDraft(se.owner, KindUpdate, 1)
	se.runBases()
	se.mustSave(se.owner, sub.ID, rawPatch(FieldDLCType, `"slave"`, FieldDLCMaster, `"`+masterItem+`"`, FieldUpdateSummary, `"挂到主包下"`))
	se.exec(`UPDATE submissions SET state = 'approved', revision = revision + 1 WHERE id = ?`, sub.ID)
	se.mustSend(sub.ID, false)
	se.run()
	if v = se.get(se.op, sub.ID); v.State != StateSent {
		t.Fatalf("更新：%s %+v", v.State, v.Send)
	}
	m = nil
	_ = json.Unmarshal(se.ne.lastWrite().body, &m)
	dlc.SlaveList = nil
	_ = json.Unmarshal(m["dlc_info"], &dlc)
	if len(dlc.SlaveList) != 7 || dlc.SlaveList[6]["item_id"] != item1 || dlc.SlaveList[6]["item_name"] != "齿轮工坊" {
		t.Fatalf("更新：%s", m["dlc_info"])
	}
}

// 发送更新：网易上已是副包、没改——dlc_info 原样带回（不去掉）；从不设改成副包——拼新的，副包名单是主包现有的去掉自己再加上
// 自己；从副包改成不设——开关关掉、master 和 slave_list 照最新的带回；前置改了两个键都换。严格的假网易照单收下。
func TestDLCSendUpdate(t *testing.T) {
	withDLCWrite(t)
	se := newSendEnv(t)
	se.dlcWorks()
	se.ne.putItem(masterItem, `{"item_id":"`+masterItem+`","item_name":"主包","dlc_info":{"dlc_switch":true,"dlc_type":"master","master":null,`+
		`"slave_list":[{"item_id":"4600000000000000081","item_name":"副包甲"},{"item_id":"`+item1+`","item_name":"旧名字"}]}}`)
	send := func(detail string, p map[string]json.RawMessage) map[string]json.RawMessage {
		t.Helper()
		se.ne.putItem(item1, detail)
		se.manualBases = true
		sub := se.newDraft(se.owner, KindUpdate, 1)
		se.runBases()
		p[FieldUpdateSummary] = json.RawMessage(`"改了"`)
		se.mustSave(se.owner, sub.ID, p)
		se.exec(`UPDATE submissions SET state = 'approved', revision = revision + 1 WHERE id = ?`, sub.ID)
		se.mustSend(sub.ID, false)
		se.run()
		v := se.get(se.op, sub.ID)
		if v.State != StateSent {
			t.Fatalf("%s %+v", v.State, v.Send)
		}
		var m map[string]json.RawMessage
		_ = json.Unmarshal(se.ne.lastWrite().body, &m)
		se.clock.Advance(BaseReuseWithin * 2)
		return m
	}
	// 已是副包、没改：原样带回。
	m := send(slaveDetail(item1, masterItem, "4600000000000000081"), map[string]json.RawMessage{})
	if !strings.Contains(string(m["dlc_info"]), `"dlc_type":"slave"`) || !strings.Contains(string(m["dlc_info"]), "4600000000000000081") {
		t.Fatalf("没改：%s", m["dlc_info"])
	}
	if _, ok := m["prerequisite_item_ids"]; ok {
		t.Fatal("前置没改也带了 prerequisite_item_ids")
	}
	// 不设 → 副包：名单是主包现有的去掉自己、再加上自己（名字用资料里的作品名）；前置改了。
	m = send(detailFor(item1), rawPatch(FieldDLCType, `"slave"`, FieldDLCMaster, `"`+masterItem+`"`, FieldPrerequisites, `["`+prereqItem+`"]`))
	wantDLC := `{"dlc_switch":true,"dlc_type":"slave","master":{"item_id":"` + masterItem + `","item_name":"主包"},"slave_list":[` +
		`{"item_id":"4600000000000000081","item_name":"副包甲"},{"item_id":"` + item1 + `","item_name":"齿轮工坊"}]}`
	if canon(t, m["dlc_info"]) != canon(t, []byte(wantDLC)) || string(m["prerequisite_item_ids"]) != `["`+prereqItem+`"]` {
		t.Fatalf("改成副包：%s %s", m["dlc_info"], m["prerequisite_item_ids"])
	}
	// 副包 → 不设：开关关掉，master、slave_list 照最新的带回（null 会被拒）。
	m = send(slaveDetail(item1, masterItem), rawPatch(FieldDLCType, `"off"`, FieldDLCMaster, `null`))
	var d map[string]json.RawMessage
	_ = json.Unmarshal(m["dlc_info"], &d)
	if string(d["dlc_switch"]) != "false" || string(d["dlc_type"]) != `"off"` || !strings.Contains(string(d["master"]), masterItem) {
		t.Fatalf("改成不设：%s", m["dlc_info"])
	}
}
