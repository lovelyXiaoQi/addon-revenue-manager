package submissions

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"arris/internal/db"
)

// 前置组件与主包 / 副包（b77；手机版 add-ons 的提交）。真机的形状（neprobe 0.8.4 --works-dlc，2026-12-09）：
//
//   - 详情的 dlc_info：不设是 {dlc_switch: false, dlc_type: "off", master: null, slave_list: null}；副包是 {dlc_switch: true,
//     dlc_type: "slave", master: {item_id, item_name}, slave_list: [{item_id, item_name}…]}——副包的 slave_list 是这个主包名下
//     全部副包（含它自己）；另有顶层的 online_dlc_id（主包的作品编号）。主包自己那一侧没见过（推测 dlc_type "master"）。
//   - 详情的 prerequisite_items：[{item_id, item_name}]（真机有前置的都是恰好 1 个）；详情里没有 prerequisite_item_ids（只是写入的键）。
//   - 前置组件是 pri_type 9 的作品（"前置模组"：免费、没有宣传图和标签）。
//
// 资料的键：
//   - dlc_type               主包 / 副包："off" 不设（没有这个键也是）、"slave" 副包；"master" 只从网易现状预填、只读（主包那一侧
//     这一版不让设、不让改——要改副包名单就去改各个副包指向谁）。
//   - dlc_master             副包指向的主包：作品编号（字符串）。
//   - prerequisite_item_ids  前置组件：作品编号的数组（贴着网易写入时的键名），最多 MaxPrerequisites 个。
//
// 候选从平台定时读的作品列表来（listings，不为了选候选去请求网易）：前置是同一个网易账号的手机版、pri_type 9、在架的；主包是同一个
// 账号的手机版、pri_type 2、在架的、不是这件作品自己。已经是别人副包的作品能不能当主包不知道，先不拦。
// 手机版 add-ons 以外的提交里这三个键按不认识的键处理（同电脑版那一组，见 pcOff）。

const (
	FieldDLCType       = "dlc_type"
	FieldDLCMaster     = "dlc_master"
	FieldPrerequisites = "prerequisite_item_ids"

	DLCOff    = "off"
	DLCSlave  = "slave"
	DLCMaster = "master"

	// MaxPrerequisites 是前置组件最多几个：真机上有前置的都是恰好 1 个，参考实现（MCDevManager）也是单选。
	MaxPrerequisites = 1
	// PrerequisitePriType 是前置模组的主类别（不在表单配置里，账号的 prerequisite_switch 为真时网页自己加上）。
	PrerequisitePriType = 9
	// maxPrerequisiteShape 是 prerequisite_item_ids 形状上的上限（值的上限是 MaxPrerequisites）。
	maxPrerequisiteShape = 20
	// maxBaseWorks 是现状里副包名单、前置组件最多取几个。
	maxBaseWorks = 50
)

// dlcKey：前置与主副包这一组的键。
func dlcKey(k string) bool {
	return k == FieldDLCType || k == FieldDLCMaster || k == FieldPrerequisites
}

// addonsKey：只对手机版 add-ons 有意义的键（电脑版那一组、前置与主副包这一组）：不适用的提交里按不认识的键处理（pcOff）。
func addonsKey(k string) bool { return pcKey(k) || dlcKey(k) }

// validWorkID：作品编号的写法（19 位数字）。
func validWorkID(s string) bool { return len(s) == 19 && strings.Trim(s, "0123456789") == "" }

// normalizeDLCKey 检查、规整这一组的键；不是这一组的 ok 为假。
func normalizeDLCKey(key string, raw json.RawMessage) (json.RawMessage, bool, error) {
	code := "bad_" + key
	switch key {
	case FieldDLCType:
		var s string
		if json.Unmarshal(raw, &s) != nil || s != DLCOff && s != DLCSlave && s != DLCMaster {
			return nil, true, errForm(code, `主包 / 副包要是 "off"（不设）或 "slave"（副包）`)
		}
		return encodeString(s), true, nil
	case FieldDLCMaster:
		var s string
		if json.Unmarshal(raw, &s) != nil || !validWorkID(strings.TrimSpace(s)) {
			return nil, true, errForm(code, "主包要是作品编号（19 位数字的字符串）")
		}
		return encodeString(strings.TrimSpace(s)), true, nil
	case FieldPrerequisites:
		var list []string
		if json.Unmarshal(raw, &list) != nil || len(list) > maxPrerequisiteShape {
			return nil, true, errForm(code, "前置组件要是作品编号（字符串）的数组，最多 %d 个", maxPrerequisiteShape)
		}
		out := make([]string, 0, len(list))
		for _, s := range list {
			s = strings.TrimSpace(s)
			if !validWorkID(s) {
				return nil, true, errForm(code, "前置组件要是作品编号（19 位数字的字符串）的数组")
			}
			if !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
		b, _ := json.Marshal(out)
		return b, true, nil
	}
	return nil, false, nil
}

// prerequisites 取资料里的前置组件；没有、形状不对时 ok 为假。
func (f Form) prerequisites() ([]string, bool) {
	raw, ok := f[FieldPrerequisites]
	if !ok {
		return nil, false
	}
	var out []string
	if json.Unmarshal(raw, &out) != nil {
		return nil, false
	}
	return out, true
}

// dlcType 是资料里的主包 / 副包（没有这个键是 off）。
func (f Form) dlcType() string {
	if t := f.str(FieldDLCType); t != "" {
		return t
	}
	return DLCOff
}

// ───────────────────────── 候选 ─────────────────────────

// WorkOption 是一件能选的作品（前置组件、主包）。
type WorkOption struct {
	ItemID    string `json:"item_id" doc:"作品编号"`
	Name      string `json:"name" doc:"作品名（网易作品列表里的，平台的组件名）"`
	Status    string `json:"status" doc:"网易上的状态（这一版只给在架的：online）"`
	ListingID int64  `json:"listing_id"`
}

// workCandidates 是一个网易账号能选的前置组件（手机版、pri_type 9、在架）和主包（手机版、pri_type 2、在架），出自平台定时读的
// 作品列表（listings.pri_type 从 0026 起记；还没读到过的不算）。按名字、编号排。
func workCandidates(ctx context.Context, q db.Querier, accountID int64) (prereqs, masters []WorkOption, err error) {
	rows, err := q.QueryContext(ctx, `SELECT l.item_id, COALESCE(c.name, ''), COALESCE(l.status, ''), l.id, l.pri_type
		FROM listings l JOIN components c ON c.id = l.component_id
		WHERE l.account_id = ? AND l.platform = 'pe' AND l.missing_since IS NULL AND l.status = 'online' AND l.pri_type IN (?, ?)
		ORDER BY c.name, l.item_id`, accountID, AddonsPriType, PrerequisitePriType)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	prereqs, masters = []WorkOption{}, []WorkOption{}
	for rows.Next() {
		var o WorkOption
		var pri int64
		if err := rows.Scan(&o.ItemID, &o.Name, &o.Status, &o.ListingID, &pri); err != nil {
			return nil, nil, err
		}
		if pri == PrerequisitePriType {
			prereqs = append(prereqs, o)
		} else {
			masters = append(masters, o)
		}
	}
	return prereqs, masters, rows.Err()
}

// WorkCandidates 是 workCandidates 的导出版：作品操作"挂到主包"（internal/works）用同一份主包候选。
func WorkCandidates(ctx context.Context, q db.Querier, accountID int64) (prereqs, masters []WorkOption, err error) {
	return workCandidates(ctx, q, accountID)
}

// withoutItem 是去掉作品 id 的候选（主包不能是自己）。
func withoutItem(list []WorkOption, id string) []WorkOption {
	if id == "" {
		return list
	}
	return slices.DeleteFunc(slices.Clone(list), func(o WorkOption) bool { return o.ItemID == id })
}

// dlcRules 是核对这一组要的（ruleBuilder 给出）：ready 为假时（还没读候选）只查不用候选的那几条。
type dlcRules struct {
	ready            bool
	prereqs, masters map[string]bool
}

func dlcRulesOf(prereqs, masters []WorkOption) dlcRules {
	r := dlcRules{ready: true, prereqs: map[string]bool{}, masters: map[string]bool{}}
	for _, o := range prereqs {
		r.prereqs[o.ItemID] = true
	}
	for _, o := range masters {
		r.masters[o.ItemID] = true
	}
	return r
}

// dlcProblems 是这一组的问题（只对手机版 add-ons；Blockers 的 dlc_type、dlc_master、prerequisite_item_ids，排在资料的那几条之后、
// 电脑版那一组之前）。更新只查改过的键（和网易现状一样的不查：网易上本来就是这样的，也许候选已经下架了）。
//
//   - dlc_type：设成主包（主包那一侧这一版不让设）；网易上是主包、这次改成了别的；
//   - dlc_master：副包没指明主包（未填）、主包是这件作品自己、不在候选里（不符）；
//   - prerequisite_item_ids：超过 MaxPrerequisites 个、是这件作品自己、不在候选里（不符）。
func dlcProblems(sub *Submission, r checkRules) []problem {
	if !supported(sub) {
		return nil
	}
	var out []problem
	add := func(code string, section int, items ...string) {
		out = append(out, problem{code: code, section: section, items: items})
	}
	f := sub.Form
	update := sub.Kind == KindUpdate
	need := func(k string) bool {
		v, ok := f[k]
		if !ok {
			return false
		}
		return !update || r.base == nil || !sameValue(v, r.base[k])
	}
	t := f.dlcType()
	baseType := ""
	if update && r.facts != nil {
		baseType = r.facts.str(FieldDLCType)
	}
	switch {
	case baseType == DLCMaster && t != DLCMaster:
		add("dlc_type", sectionNote, "这件是主包：主包那一侧这一版不能在这里改（改副包名单去改各个副包指向谁）")
	case t == DLCMaster && baseType != DLCMaster:
		add("dlc_type", sectionNote, "主包那一侧这一版不能在这里设：要做主包，让各个副包指向它")
	}
	if t == DLCSlave {
		m := f.str(FieldDLCMaster)
		switch {
		case m == "":
			add("dlc_master", sectionMissing, fieldLabels[FieldDLCMaster])
		case update && m == sub.ItemID:
			add("dlc_master", sectionNote, "主包不能是这件作品自己")
		case r.dlc.ready && (need(FieldDLCMaster) || need(FieldDLCType)) && !r.dlc.masters[m]:
			add("dlc_master", sectionMismatch, fieldLabels[FieldDLCMaster])
		}
	}
	if ids, ok := f.prerequisites(); ok && need(FieldPrerequisites) {
		switch {
		case len(ids) > MaxPrerequisites:
			add("prerequisite_item_ids", sectionNote, fmt.Sprintf("前置组件最多 %d 个", MaxPrerequisites))
		case update && slices.Contains(ids, sub.ItemID):
			add("prerequisite_item_ids", sectionNote, "前置组件不能是这件作品自己")
		case r.dlc.ready && slices.ContainsFunc(ids, func(id string) bool { return !r.dlc.prereqs[id] }):
			add("prerequisite_item_ids", sectionMismatch, fieldLabels[FieldPrerequisites])
		}
	}
	return out
}

// ───────────────────────── 网易现状 ─────────────────────────

// BaseWork 是现状里提到的一件作品（主包、副包、前置组件）。
type BaseWork struct {
	ItemID   string `json:"item_id"`
	ItemName string `json:"item_name" doc:"网易给的作品名（截到 60 字）"`
}

// BaseDLC 是现状里的主包 / 副包（只读显示）。
type BaseDLC struct {
	Type        string     `json:"type" doc:"dlc_type 原文：off、slave、master（别的原样）"`
	Switch      bool       `json:"switch" doc:"dlc_switch"`
	Master      *BaseWork  `json:"master" doc:"副包指向的主包；没有时 null"`
	Slaves      []BaseWork `json:"slaves" doc:"slave_list：这个主包名下全部副包（副包的详情里也有，含它自己）；没有时空数组"`
	OnlineDLCID string     `json:"online_dlc_id" doc:"顶层的 online_dlc_id（主包的作品编号）；没有时空串"`
}

// baseWorks 取 [{item_id, item_name}] 的数组（作品编号不对的跳过，最多 maxBaseWorks 个）。
func baseWorks(raw json.RawMessage) ([]BaseWork, bool) {
	var list []map[string]json.RawMessage
	if json.Unmarshal(raw, &list) != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, false
	}
	out := []BaseWork{}
	for _, e := range list {
		if len(out) >= maxBaseWorks {
			break
		}
		if w, ok := baseWork(e); ok {
			out = append(out, w)
		}
	}
	return out, true
}

func baseWork(o map[string]json.RawMessage) (BaseWork, bool) {
	var id, name string
	if json.Unmarshal(o["item_id"], &id) != nil || !validWorkID(id) {
		return BaseWork{}, false
	}
	_ = json.Unmarshal(o["item_name"], &name)
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > MaxTitleRunes || hasControl(name) {
		name = shortText(strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, name), MaxTitleRunes)
	}
	return BaseWork{ItemID: id, ItemName: name}, true
}

// extractDLC 从手机版作品的详情里取这一组：dlc_info 的 dlc_type → 资料的 dlc_type（off、slave、master 之外的不填）、master.item_id
// → dlc_master；prerequisite_items 的编号 → prerequisite_item_ids；名字、副包名单、online_dlc_id 记进 extra（只读显示）。
func extractDLC(d map[string]json.RawMessage, out *baseSnapshot) {
	if o, ok := jsonObjectOf(d["dlc_info"]); ok {
		dlc := &BaseDLC{Slaves: []BaseWork{}}
		_ = json.Unmarshal(o["dlc_type"], &dlc.Type)
		dlc.Switch, _ = looseBool(o["dlc_switch"])
		if dlc.Type == DLCOff || dlc.Type == DLCSlave || dlc.Type == DLCMaster {
			out.form.setStr(FieldDLCType, dlc.Type)
		}
		if m, ok := jsonObjectOf(o["master"]); ok {
			if w, ok := baseWork(m); ok {
				dlc.Master = &w
				if dlc.Type == DLCSlave {
					out.form.setStr(FieldDLCMaster, w.ItemID)
				}
			}
		}
		if list, ok := baseWorks(o["slave_list"]); ok {
			dlc.Slaves = list
		}
		var online string
		if json.Unmarshal(d["online_dlc_id"], &online) == nil && validWorkID(online) {
			dlc.OnlineDLCID = online
		}
		out.extra.DLC = dlc
	}
	if list, ok := baseWorks(d["prerequisite_items"]); ok {
		out.extra.Prerequisites = list
		ids := make([]string, 0, len(list))
		for _, w := range list[:min(len(list), maxPrerequisiteShape)] {
			ids = append(ids, w.ItemID)
		}
		b, _ := json.Marshal(ids)
		out.form[FieldPrerequisites] = b
	}
}

func jsonObjectOf(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	var o map[string]json.RawMessage
	if !bytesObject(raw) || json.Unmarshal(raw, &o) != nil {
		return nil, false
	}
	return o, true
}

// ───────────────────────── 发送 ─────────────────────────

func ptrWorks(w *BaseWork) []BaseWork {
	if w == nil {
		return nil
	}
	return []BaseWork{*w}
}

// dlcMasterInfo 是发送设成副包的提交时读到的主包的现状（存在 submission_sends.dlc_master_detail；每次发送清空，只用这一次
// 发送里读到的）。
type dlcMasterInfo struct {
	ItemID    string          `json:"item_id"`
	ItemName  string          `json:"item_name"`
	SlaveList json.RawMessage `json:"slave_list"` // 数组（每项是带作品编号的对象）或 null
	// DLCType 是主包自己的 dlc_type（它本身是别人的副包时是 slave：不拦，列进未核实）。
	DLCType string `json:"dlc_type,omitempty"`
}

// slaves 是主包现有的副包名单（slave_list 是 null 时为空）。
func (m *dlcMasterInfo) slaves() []map[string]json.RawMessage {
	var out []map[string]json.RawMessage
	_ = json.Unmarshal(m.SlaveList, &out)
	return out
}

// masterError 是主包的现状不能用（读失败、形状没见过）：不写作品，这次发送记成失败（code 是 master_read_failed 或
// master_shape_unknown）。
type masterError struct{ code, reason string }

func (e *masterError) Error() string { return e.reason }

// masterInfoOf 从主包的详情原文里取名字、副包名单，核对形状：dlc_info 要是对象，slave_list 要是数组（每项是带 19 位作品编号的
// 对象）或 null；别的写法没见过，不用（master_shape_unknown，原文片段截短、长数字打码进 reason）。
func masterInfoOf(id string, raw json.RawMessage) (*dlcMasterInfo, error) {
	shape := func(what string, part json.RawMessage) error {
		return &masterError{"master_shape_unknown", "主包的详情里" + what + "，形状没见过（没写作品）：" + snippet(part)}
	}
	d, ok := jsonObjectOf(raw)
	if !ok {
		return nil, shape("不是 JSON 对象", raw)
	}
	m := &dlcMasterInfo{ItemID: id, SlaveList: json.RawMessage("null")}
	_ = json.Unmarshal(d["item_name"], &m.ItemName)
	o, ok := jsonObjectOf(d["dlc_info"])
	if !ok {
		return nil, shape(" dlc_info 不是对象", d["dlc_info"])
	}
	_ = json.Unmarshal(o["dlc_type"], &m.DLCType)
	sl := bytes.TrimSpace(o["slave_list"])
	if len(sl) == 0 || string(sl) == "null" {
		// r10 复查 N2：主包自己的详情里名单是 null 或没有这个键，不能当成"名下没有副包"（主包那一侧的形状没见过，真机上不设的
		// 作品都是 null）——发出空名单可能冲掉主包现有的副包关系。不写。
		return nil, shape(" slave_list 是 null 或没有这个键（主包那一侧的名单没见过，不当成空名单）", o["slave_list"])
	}
	var list []json.RawMessage
	if json.Unmarshal(sl, &list) != nil {
		return nil, shape(" slave_list 既不是数组也不是 null", sl)
	}
	for _, e := range list {
		obj, ok := jsonObjectOf(e)
		if !ok || replyItemID(obj["item_id"]) == "" {
			return nil, shape(" slave_list 里有一项不是带作品编号的对象", e)
		}
	}
	m.SlaveList = json.RawMessage(sl)
	return m, nil
}

// dlcWriteVerified：主包 / 副包随发送写出（新建的 dlc_info、更新里改了的 dlc_type / dlc_master）。这一版关着（r10 复查 N2）：
// slave_list 写入时是什么意思、主包那一侧的形状都没在真机上核实过，主包名下有在卖的副包，冲掉不能接受。关着时设成副包的新建
// 照"不设"发（不带 dlc_info，W1 核实过能过）、更新里主包 / 副包的改动不发（dlc_info 照"没改"的那条路），都给提示
// dlc_not_sent，建成后由人在网易的网页上挂；也不读主包。等测试作品在真机上试出写法再打开（是常量的用法：只有测试改它）。
var dlcWriteVerified = false

// dlcRequested：资料要求了这一版不随发送写出的主包 / 副包（新建设成副包；更新改了 dlc_type / dlc_master，basis 是比"改没改"的
// 依据）。开关打开时恒为假。
func dlcRequested(sub *Submission, basis Form) bool {
	if dlcWriteVerified || !supported(sub) {
		return false
	}
	f := sub.Form
	if sub.Kind == KindNew {
		return f.dlcType() == DLCSlave
	}
	for _, k := range []string{FieldDLCType, FieldDLCMaster} {
		if v, ok := f[k]; ok && !sameValue(v, basis[k]) {
			return true
		}
	}
	return false
}

// needsMaster：发送这份提交要知道主包的现状（开关打开、设成副包、并且是新建或这次改了主包 / 副包）。
func needsMaster(sub *Submission, snapshot Form) bool {
	f := sub.Form
	if !dlcWriteVerified || f.dlcType() != DLCSlave || f.str(FieldDLCMaster) == "" {
		return false
	}
	if sub.Kind == KindNew {
		return true
	}
	return !sameValue(f[FieldDLCType], snapshot[FieldDLCType]) || !sameValue(f[FieldDLCMaster], snapshot[FieldDLCMaster])
}

// masterPlaceholder 是预览里主包的现状还没读到（或给预览用的那次读失败）时副包名单的位置。
const masterPlaceholder = "<主包的现状没读到：写之前读主包的最新详情，用它现有的副包名单；读不到不写>"

// slaveDLC 是设成副包时的 dlc_info：{dlc_switch: true, dlc_type: "slave", master: {item_id, item_name}, slave_list: 主包现有的副包
// 名单（去掉自己）加上自己}——新建时自己还没有编号，不含自己。主包的 slave_list 是 null 时从空的开始。真的发的时候主包的现状
// 一定是这一次发送里读到的（读不到不写，见 commitSend）；预览里没读到写占位。
func (in *bodyInput) slaveDLC(selfID, selfName string) map[string]any {
	m := in.sub.Form.str(FieldDLCMaster)
	name := in.works[m]
	var list []any
	switch {
	case in.master != nil:
		if in.master.ItemName != "" {
			name = in.master.ItemName
		}
		for _, e := range in.master.slaves() {
			if replyItemID(e["item_id"]) != selfID {
				list = append(list, e)
			}
		}
	case in.preview:
		list = append(list, masterPlaceholder)
	}
	if selfID != "" {
		list = append(list, map[string]any{"item_id": selfID, "item_name": selfName})
	}
	if list == nil {
		list = []any{}
	}
	return map[string]any{"dlc_switch": true, "dlc_type": DLCSlave, "master": map[string]any{"item_id": m, "item_name": name}, "slave_list": list}
}

// prerequisiteItems 是资料里的前置组件在正文里的写法：prerequisite_items [{item_id, item_name}]（名字取候选、现状里的）。
func (in *bodyInput) prerequisiteItems(ids []string) []any {
	out := []any{}
	for _, id := range ids {
		out = append(out, map[string]any{"item_id": id, "item_name": in.works[id]})
	}
	return out
}

// dlcUnverified 是这一组没有实证的写法（正文里用到时列出；kept：更新时 dlc_info 照最新详情原样带回了）。
func (in *bodyInput) dlcUnverified(m map[string]any, kept bool) []Unverified {
	var out []Unverified
	if d, ok := m["dlc_info"].(map[string]any); ok {
		if d["dlc_type"] == DLCSlave {
			count := "发之前记下主包现有副包的个数"
			if in.master != nil {
				count = fmt.Sprintf("发之前主包名下有 %d 个副包", len(in.master.slaves()))
			}
			how := `副包：{dlc_switch: true, dlc_type: "slave", master: {item_id, item_name}, slave_list: 主包现有的副包名单（这一次发送里读主包的最新详情，去掉自己）加上自己}；新建时自己还没有编号，不含自己；写之前读不到主包的详情、或者形状没见过，不写`
			if in.master == nil {
				how += "；主包的现状还没读到（或给预览用的那次读失败了），正文里的副包名单是占位"
			}
			out = append(out, Unverified{Key: "dlc_info", How: how,
				Basis: "真机副包的详情读回来是这个形状、slave_list 是主包名下全部副包（含自己）（neprobe 0.8.4 第十二节）；mcdev_income resource_workflow.dart L250-258（slave：原有的名单去掉自己再加上自己）；MCDevManager 只发 dlc_switch、dlc_type（WorkDetailViewModel.kt L1502-1509）；slave_list 是不是\"主包名下副包的全量名单\"没核实",
				Check: count + "，发完读主包的详情核对个数没少；读这件和主包的详情：dlc_type slave、master 指向主包、online_dlc_id；主包和兄弟副包的 slave_list 里有没有这件；被拒时看 errors 里的 dlc_info"})
			if in.master != nil && in.master.DLCType == DLCSlave {
				out = append(out, Unverified{Key: "dlc_info.master", How: "选的主包本身是别的主包的副包：照样发，不拦",
					Basis: "没见过副包当主包的作品；网易认不认这种两层的不知道",
					Check: "被拒时看 errors；通过时读主包的详情，看它的 dlc_type 和 slave_list"})
			}
		} else {
			out = append(out, Unverified{Key: "dlc_info", How: `从副包改成不设：dlc_switch false、dlc_type "off"，master、slave_list 照最新详情原样带回（null 会被拒）`,
				Basis: "mcdev_income 改的是详情里原有的 dlc_info（resource_workflow.dart L247-258）；W1：master、slave_list 为 null 原样发回被拒",
				Check: "读这件的详情：dlc_type off；主包的 slave_list 里还有没有它"})
		}
	}
	if _, ok := m["prerequisite_item_ids"]; ok {
		out = append(out, Unverified{Key: "prerequisite_items、prerequisite_item_ids",
			How:   "前置组件两个键都带：prerequisite_items [{item_id, item_name}]（名字取平台作品列表里的）、prerequisite_item_ids [item_id]",
			Basis: "真机详情里只有 prerequisite_items（有前置的 6 件都是 1 个）；MCDevManager WorkDetailViewModel.kt L1425-1435、L1470-1472 两个都发；mcdev_income resource_workflow.dart L243-245 由 prerequisite_items 推出 prerequisite_item_ids",
			Check: "读详情的 prerequisite_items：编号、个数对上；被拒时看 errors 里的这两个键"})
	}
	if kept {
		out = append(out, Unverified{Key: "dlc_info", How: "网易上已经是副包（或主包）、这次没改：dlc_info 照最新详情原样带回",
			Basis: "W1 只核实过不设的（master、slave_list 为 null）原样带回被拒、去掉能过；副包的 master、slave_list 不是 null",
			Check: "更新成功后读详情：dlc_type、master、slave_list 没变"})
	}
	return out
}

// snapshotForm 是更新类提交比"改了哪些键"的依据（资料的写法，base.go 的 basisForm）；没有时空的。
func (s *Store) snapshotForm(ctx context.Context, id int64) Form {
	var form, prefilled sql.NullString
	if err := s.DB.QueryRowContext(ctx, `SELECT form, prefilled FROM submission_bases WHERE submission_id = ?`, id).Scan(&form, &prefilled); err != nil ||
		!form.Valid {
		return Form{}
	}
	f, err := parseForm(form.String)
	if err != nil {
		return Form{}
	}
	return basisForm(f, prefilled)
}

// readMaster 读主包的最新详情（读请求，走账号的队列和限速），核对形状，把名字、副包名单记进 submission_sends.dlc_master_detail
// （预览照它写）。读失败、形状没见过时返回 *masterError（不记）：写之前那一次由调用方据此不写；给预览用的那一次只记日志。
func (s *Store) readMaster(ctx context.Context, sub *Submission) (*dlcMasterInfo, error) {
	id := sub.Form.str(FieldDLCMaster)
	if s.Bases == nil || !validWorkID(id) {
		return nil, &masterError{"master_read_failed", "读主包的现状失败（没写作品）：服务没有接上网易，或者主包的编号不对"}
	}
	raw, err := s.Bases.ReadItemDetail(ctx, sub.AccountID, "pe", id)
	if err != nil {
		return nil, &masterError{"master_read_failed", "读主包的现状失败（没写作品，可以原样再发）：" + err.Error()}
	}
	m, err := masterInfoOf(id, raw)
	if err != nil {
		return nil, err
	}
	text, _ := json.Marshal(m)
	_, _ = s.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE submission_sends SET dlc_master_detail = ? WHERE submission_id = ?`,
		string(text), sub.ID)
	return m, nil
}
