package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"arris/internal/netease"
)

// ───── 主包 / 副包的写法（0.8.5，b84）─────
//
// 平台要把一件新作品设成某个主包的副包，写法（dlc_info）没在真机核实过，而要挂的那个真主包名下有在卖的副包——写错了可能把它们的
// 关系冲掉。负责人的决定：先用测试作品试清楚。这里的步骤只碰状态文件里登记的测试作品（main 是 0.8.0 建的那一件，master 是测试
// 主包，slave2 是第二件测试副包），dlc_info 里的主包只能是登记的测试主包（netease.CheckProbeDLC 写死的检查，对不上的一个字节
// 都不发）。
//
//   - dlc-attach --work main|slave2 --shape no-list|full|self-only：整份往返更新，dlc_info 换成副包——
//     no-list：{dlc_switch: true, dlc_type: "slave", master: {item_id, item_name}}；
//     full：另带 slave_list = 测试主包此刻的名单（先读它的详情；null 时按空数组）去掉自己再加上自己（mcdev_income 的写法）；
//     self-only：slave_list 只有自己。
//   - dlc-keep --work … --mode keep|drop：对已经是测试主包副包的那件只改详情里一句话，dlc_info 原样带回（keep）或去掉（drop）。
//   - dlc-detach --work … --shape asis|null|drop-lists：改回不设，dlc_switch false、dlc_type "off"，master 与 slave_list 原样带回 /
//     置 null / 去掉这两个键。
//   - create --work slave2 --with-dlc [--shape …]：新建的正文里直接带副包的 dlc_info（新建时自己还没有编号：full 只带测试主包
//     现有的名单、不加自己——平台的发送就这样拼；self-only 是自己那一项、item_id 为空串）。
//   - status --all：登记的几件都读一遍。
//
// 每一步发完都读测试主包和登记的每件测试副包的详情，把各自的 dlc_info、online_dlc_id 写进报告，并明说"测试主包名下原来的副包
// 还在不在"。被网易拒绝也是答案：status、msg、errors 的原文照写。

var (
	attachShapes = []string{"no-list", "full", "self-only"}
	detachShapes = []string{"asis", "null", "drop-lists"}
	keepModes    = []string{"keep", "drop"}
)

// checkDLCOptions 查 --work、--shape、--mode、--with-dlc、--all 和步骤配不配；create --with-dlc 没给 --shape 时按 no-list。
func checkDLCOptions(step *writeStep, opt *writeOptions) string {
	if !slices.Contains(workRoles, opt.work) {
		return "--work 只能是 main、master、slave2。"
	}
	dlcStep := step.name == "dlc-attach" || step.name == "dlc-keep" || step.name == "dlc-detach"
	switch {
	case step.name == "files" && opt.work != roleMain:
		return "files 只传文件服务器、不碰作品，不用 --work。"
	case dlcStep && opt.work == roleMaster:
		return step.name + " 是对副包做的：--work 只能是 main 或 slave2（测试主包自己不挂到别人名下）。"
	case opt.withDLC && (step.name != "create" || opt.work != roleSlave2):
		return "--with-dlc 只用于 create --work slave2。"
	case opt.all && step.name != "status":
		return "--all 只用于 status。"
	case opt.mode != "" && step.name != "dlc-keep":
		return "--mode 只用于 dlc-keep。"
	case step.name == "dlc-keep" && !slices.Contains(keepModes, opt.mode):
		return "dlc-keep 要 --mode keep（dlc_info 原样带回）或 --mode drop（去掉这个键）。"
	case step.name == "dlc-attach" && !slices.Contains(attachShapes, opt.shape):
		return "dlc-attach 要 --shape no-list、full 或 self-only。"
	case step.name == "dlc-detach" && !slices.Contains(detachShapes, opt.shape):
		return "dlc-detach 要 --shape asis、null 或 drop-lists。"
	case step.name == "create" && opt.withDLC && opt.shape == "":
		opt.shape = "no-list"
	case step.name == "create" && opt.withDLC && !slices.Contains(attachShapes, opt.shape):
		return "create --with-dlc 的 --shape 只能是 no-list、full 或 self-only。"
	case opt.shape != "" && !dlcStep && !(step.name == "create" && opt.withDLC):
		return "--shape 只用于 dlc-attach、dlc-detach、create --with-dlc。"
	}
	return ""
}

// dlcGuard 是这次运行的写请求里主包 / 副包能指向谁：登记的测试主包、登记的全部测试作品（netease.CheckProbeDLC 查）。
func (x *writeRun) dlcGuard() netease.ProbeDLCGuard {
	g := netease.ProbeDLCGuard{}
	for _, role := range workRoles {
		w := x.st.work(role, false)
		if w == nil || w.Item != itemCreated {
			continue
		}
		g.Works = append(g.Works, w.ItemID)
		if role == roleMaster {
			g.Master = w.ItemID
		}
	}
	return g
}

// dlcStepGuard：要动的那件（--work）和测试主包都建成了。
func dlcStepGuard(st *writeState, opt writeOptions) string {
	if r := workReady(st, opt.work); r != "" {
		return r
	}
	if r := workReady(st, roleMaster); r != "" {
		return "要先有测试主包：" + r
	}
	return ""
}

// 请求数：读要动的那件 1、读测试主包 1、写 1、发完读测试主包和登记的别的测试作品（最多 3）。
const dlcStepRequests = 6

// ───── 读 ─────

// readWork 读角色 role 那件测试作品的详情（对象）。base 为真时它是整份往返的底（记进 x.detailRaw）。请求的结果行写 dlc 的情况。
func (x *writeRun) readWork(ctx context.Context, role, note string, base bool) (map[string]json.RawMessage, json.RawMessage, bool) {
	w := x.st.work(role, false)
	path, shown := workPath(x.st, role, "")
	data, ok := x.read(ctx, "读", path, shown, "", note, func() (json.RawMessage, error) {
		return x.c.ItemDetailRaw(ctx, x.s, netease.PlatformPE, w.ItemID)
	})
	if !ok || x.dry {
		return nil, nil, ok
	}
	var m map[string]json.RawMessage
	if jsonType(data) != "对象" || json.Unmarshal(data, &m) != nil {
		x.stop = roleLabel(role) + "的详情不是对象"
		return nil, nil, false
	}
	if id, has := m["item_id"]; has && itemIDOf(id) != w.ItemID {
		x.stop = roleLabel(role) + "的详情里的作品 ID 和状态文件里的对不上"
		return nil, nil, false
	}
	r := x.reqs[len(x.reqs)-1]
	r.result = append(r.result, rowLine(m), x.dlcLine(m))
	if base {
		x.detailRaw = data
	}
	return m, data, true
}

// dlcView 是详情里主包 / 副包的样子。
type dlcView struct {
	has       bool            // 详情里有 dlc_info
	obj       bool            // 是对象
	switchRaw json.RawMessage // dlc_switch 原文
	typ       string          // dlc_type
	master    string          // master.item_id（没有时空）
	masterRaw json.RawMessage
	list      []string // slave_list 里的 item_id，原来的先后
	listRaw   json.RawMessage
	online    json.RawMessage // 顶层 online_dlc_id 原文（没有这个键时 nil）
	extra     []string        // dlc_info 里另有的键
}

func dlcOf(m map[string]json.RawMessage) dlcView {
	v := dlcView{online: m["online_dlc_id"]}
	raw, ok := m["dlc_info"]
	if !ok {
		return v
	}
	v.has = true
	var o map[string]json.RawMessage
	if json.Unmarshal(raw, &o) != nil || o == nil {
		return v
	}
	v.obj = true
	v.switchRaw, v.masterRaw, v.listRaw = o["dlc_switch"], o["master"], o["slave_list"]
	_ = json.Unmarshal(o["dlc_type"], &v.typ)
	var master map[string]json.RawMessage
	if json.Unmarshal(o["master"], &master) == nil {
		v.master = itemIDOf(master["item_id"])
	}
	var list []map[string]json.RawMessage
	if json.Unmarshal(o["slave_list"], &list) == nil {
		for _, e := range list {
			v.list = append(v.list, itemIDOf(e["item_id"]))
		}
	}
	for k := range o {
		if k != "dlc_switch" && k != "dlc_type" && k != "master" && k != "slave_list" {
			v.extra = append(v.extra, k)
		}
	}
	slices.Sort(v.extra)
	return v
}

// who 是一个作品编号在报告里的写法：登记的测试作品写角色和打码的编号，别的写"不是登记的测试作品"和打码的编号。
func (x *writeRun) who(id string) string {
	switch {
	case id == "":
		return "（空编号）"
	case x.st.roleOf(id) != "":
		return roleLabel(x.st.roleOf(id)) + "（" + maskID(id) + "）"
	}
	return "不是登记的测试作品（" + maskID(id) + "）"
}

func (x *writeRun) whoList(ids []string) string {
	var parts []string
	for _, id := range ids {
		parts = append(parts, x.who(id))
	}
	return strings.Join(parts, "、")
}

// dlcLine 是一件作品的 dlc_info、online_dlc_id 的一句话（编号写角色和打码的，名字只写字数）。
func (x *writeRun) dlcLine(m map[string]json.RawMessage) string {
	v := dlcOf(m)
	var parts []string
	switch {
	case !v.has:
		parts = append(parts, "没有 dlc_info")
	case !v.obj:
		parts = append(parts, "dlc_info 是"+jsonType(m["dlc_info"]))
	default:
		parts = append(parts, fmt.Sprintf("dlc_switch=%s、dlc_type=%q", rawOr(v.switchRaw), v.typ))
		switch {
		case v.masterRaw == nil:
			parts = append(parts, "master 没有这个键")
		case v.master != "":
			parts = append(parts, "master="+x.who(v.master)+masterKeys(v.masterRaw))
		case jsonType(v.masterRaw) == "null":
			parts = append(parts, "master=null")
		default:
			parts = append(parts, "master 是"+jsonType(v.masterRaw)+"："+truncateText(string(v.masterRaw), 40))
		}
		switch {
		case v.listRaw == nil:
			parts = append(parts, "slave_list 没有这个键")
		case jsonType(v.listRaw) == "数组":
			parts = append(parts, fmt.Sprintf("slave_list %d 件：%s", len(v.list), x.whoList(v.list)))
		case jsonType(v.listRaw) == "null":
			parts = append(parts, "slave_list=null")
		default:
			parts = append(parts, "slave_list 是"+jsonType(v.listRaw))
		}
		if len(v.extra) > 0 {
			parts = append(parts, "dlc_info 另有的键："+strings.Join(v.extra, "、"))
		}
	}
	switch {
	case v.online == nil:
		parts = append(parts, "没有 online_dlc_id")
	case jsonType(v.online) == "null":
		parts = append(parts, "online_dlc_id=null")
	default:
		parts = append(parts, "online_dlc_id="+x.who(itemIDOf(v.online))+"（"+jsonType(v.online)+"）")
	}
	return "主包 / 副包：" + strings.Join(parts, "；")
}

func rawOr(raw json.RawMessage) string {
	if raw == nil {
		return "（缺）"
	}
	return string(raw)
}

// masterKeys 是 master 对象的键（item_id、item_name 以外另有的写出来；item_name 只写字数）。
func masterKeys(raw json.RawMessage) string {
	var o map[string]json.RawMessage
	if json.Unmarshal(raw, &o) != nil {
		return ""
	}
	var extra []string
	for k := range o {
		if k != "item_id" && k != "item_name" {
			extra = append(extra, k)
		}
	}
	slices.Sort(extra)
	s := ""
	var name string
	if json.Unmarshal(o["item_name"], &name) == nil {
		s = fmt.Sprintf("，名字 %d 字", utf8.RuneCountInString(name))
	}
	if len(extra) > 0 {
		s += "，另有键 " + strings.Join(extra, "、")
	}
	return s
}

// ───── dlc_info 的写法 ─────

// slaveDLC 是副包的 dlc_info（shape 见文件开头）。masterList 是测试主包此刻的 slave_list 原文（full 用；null、缺按空数组）；
// selfID 为空串时是新建（自己还没有编号）：full 只带主包现有的名单、不加自己（平台的发送就这样拼，internal/submissions 的
// slaveDLC），self-only 是 [{item_id: "", item_name}]。
func slaveDLC(shape, masterID, masterName, selfID, selfName string, masterList json.RawMessage) (map[string]any, error) {
	dlc := map[string]any{"dlc_switch": true, "dlc_type": "slave", "master": map[string]any{"item_id": masterID, "item_name": masterName}}
	self := map[string]any{"item_id": selfID, "item_name": selfName}
	switch shape {
	case "self-only":
		dlc["slave_list"] = []any{self}
	case "full":
		var list []map[string]json.RawMessage
		if l := bytes.TrimSpace(masterList); len(l) > 0 && string(l) != "null" {
			if err := json.Unmarshal(l, &list); err != nil {
				return nil, fmt.Errorf("测试主包的 slave_list 认不出（%s）", jsonType(masterList))
			}
		}
		out := []any{}
		for _, e := range list {
			if selfID == "" || itemIDOf(e["item_id"]) != selfID {
				out = append(out, e)
			}
		}
		if selfID != "" {
			out = append(out, self)
		}
		dlc["slave_list"] = out
	}
	return dlc, nil
}

// slaveDLCShow 是报告、演练里的写法（编号打码；full 的名单写成"读到的"）。
func (x *writeRun) slaveDLCShow(shape, selfID, selfName string, masterN int) string {
	master := x.st.work(roleMaster, false)
	self := fmt.Sprintf(`{"item_id": %q, "item_name": %q}`, maskID(selfID), selfName)
	if selfID == "" {
		self = fmt.Sprintf(`{"item_id": "", "item_name": %q}`, selfName)
	}
	s := fmt.Sprintf(`dlc_info → {"dlc_switch": true, "dlc_type": "slave", "master": {"item_id": %q, "item_name": %q}`, maskID(master.ItemID), master.TestName)
	switch shape {
	case "self-only":
		s += `, "slave_list": [` + self + `]`
	case "full":
		if selfID == "" {
			s += fmt.Sprintf(`, "slave_list": <第 %d 个请求读到的测试主包的 slave_list（null 时按空数组），新建的自己没有编号、不加>`, masterN)
		} else {
			s += fmt.Sprintf(`, "slave_list": <第 %d 个请求读到的测试主包的 slave_list（null 时按空数组）去掉自己，再在末尾加上 %s>`, masterN, self)
		}
	}
	return s + "}（编号这里只写前后 4 位，发的是全的）"
}

// ───── 发完之后读几件 ─────

// readAfter 读测试主包和登记的别的测试作品（不含主包），把"原来的副包还在不在"写进结果。target 是这次动的那件（新建时是新的那件），
// before 是动之前读到的测试主包的详情（没读时 nil），have 是发完已经读过的（不再读）。
func (x *writeRun) readAfter(ctx context.Context, target string, before map[string]json.RawMessage, have map[string]map[string]json.RawMessage) {
	after, _, ok := x.readWork(ctx, roleMaster, "发完读测试主包", false)
	if !ok {
		return
	}
	views := map[string]dlcView{}
	if !x.dry {
		views[roleMaster] = dlcOf(after)
	}
	for _, role := range []string{roleMain, roleSlave2} {
		if w := x.st.work(role, false); w == nil || w.Item != itemCreated {
			continue
		}
		if m, ok := have[role]; ok {
			if !x.dry {
				views[role] = dlcOf(m)
			}
			continue
		}
		m, _, ok := x.readWork(ctx, role, "发完读"+roleLabel(role), false)
		if !ok {
			return
		}
		if !x.dry {
			views[role] = dlcOf(m)
		}
	}
	if x.dry {
		return
	}
	x.compareLists(target, before, views)
}

// compareLists 写出测试主包的名单前后、原来的副包还在不在、各件说自己挂在谁名下、各件的名单和测试主包的是否逐项一致。
func (x *writeRun) compareLists(target string, before map[string]json.RawMessage, views map[string]dlcView) {
	m := views[roleMaster]
	targetID := ""
	if w := x.st.work(target, false); w != nil {
		targetID = w.ItemID
	}
	if before != nil {
		b := dlcOf(before)
		x.note("测试主包的 slave_list：之前 %s；之后 %s", listText(x, b), listText(x, m))
		var old []string
		for _, id := range b.list {
			if id != targetID {
				old = append(old, id)
			}
		}
		switch {
		case len(old) == 0:
			x.note("测试主包名下原来（不算这次动的这件）没有别的副包：这一步看不出会不会冲掉别人")
		default:
			var gone []string
			for _, id := range old {
				if !slices.Contains(m.list, id) {
					gone = append(gone, x.who(id))
				}
			}
			if len(gone) == 0 {
				x.note("测试主包名下原来的副包（不算这次动的这件）%d 件：都还在", len(old))
			} else {
				x.note("测试主包名下原来的副包（不算这次动的这件）%d 件：不见了 %s", len(old), strings.Join(gone, "、"))
			}
		}
	} else {
		x.note("测试主包的 slave_list：之后 %s", listText(x, m))
	}
	if targetID != "" {
		x.note("这次动的%s现在在不在测试主包的名单里：%v", roleLabel(target), slices.Contains(m.list, targetID))
	}
	for _, role := range []string{roleMain, roleSlave2} {
		v, ok := views[role]
		if !ok {
			continue
		}
		masterID := x.st.work(roleMaster, false).ItemID
		state := fmt.Sprintf("dlc_type=%q", v.typ)
		switch {
		case v.master == masterID:
			state += "，挂在测试主包名下"
		case v.master != "":
			state += "，挂在" + x.who(v.master) + "名下"
		default:
			state += "，没有主包"
		}
		if jsonType(v.listRaw) == "数组" {
			switch {
			case slices.Equal(v.list, m.list):
				state += "；它的 slave_list 和测试主包的逐项一致"
			case sameMembers(v.list, m.list):
				state += "；它的 slave_list 和测试主包的成员一样、先后不同"
			default:
				state += "；它的 slave_list 和测试主包的不一样（它的：" + x.whoList(v.list) + "）"
			}
		}
		x.note("%s：%s", roleLabel(role), state)
	}
}

func listText(x *writeRun, v dlcView) string {
	switch {
	case !v.obj:
		return "（没有 dlc_info）"
	case v.listRaw == nil:
		return "（没有 slave_list 这个键）"
	case jsonType(v.listRaw) != "数组":
		return jsonType(v.listRaw)
	case len(v.list) == 0:
		return "空数组"
	}
	return fmt.Sprintf("%d 件：%s", len(v.list), x.whoList(v.list))
}

func sameMembers(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

// ours 核对读到的详情像不像这个工具建的那一件（防状态文件被手改成别的作品）：名字和状态文件里登记的一样、是"接口测试……请忽略"
// 的写法，状态是 init（测试作品从不上架）。对不上时返回原因。
func (x *writeRun) ours(role string, m map[string]json.RawMessage) string {
	w := x.st.work(role, false)
	name := textOf(m["item_name"])
	status := textOf(m["status"])
	switch {
	case !strings.HasPrefix(name, "接口测试") || !strings.Contains(name, "请忽略") || name != w.TestName:
		return roleLabel(role) + "的名字和状态文件里登记的对不上（不像这个工具建的作品），没发"
	case status != netease.ItemStatusInit:
		return fmt.Sprintf("%s的状态是 %q、不是 init（测试作品从不上架），没发", roleLabel(role), status)
	}
	return ""
}

// checkOurs 在真跑时核对几件读到的详情（role → 详情），有一件不像就停下。
func (x *writeRun) checkOurs(works map[string]map[string]json.RawMessage) bool {
	if x.dry {
		return true
	}
	for _, role := range workRoles {
		if m, ok := works[role]; ok {
			if why := x.ours(role, m); why != "" {
				x.stop = why
				return false
			}
		}
	}
	return true
}

// isSlaveOfTestMaster：详情说它是测试主包的副包。
func (x *writeRun) isSlaveOfTestMaster(m map[string]json.RawMessage) bool {
	v := dlcOf(m)
	return v.typ == "slave" && v.master != "" && v.master == x.st.work(roleMaster, false).ItemID
}

// ───── 步骤 ─────

func runDLCAttach(ctx context.Context, x *writeRun) {
	target, _, ok := x.readWork(ctx, x.role, "读"+roleLabel(x.role)+"的最新详情（整份往返的底）", true)
	if !ok {
		return
	}
	detailN, raw := len(x.reqs), x.detailRaw
	before, _, ok := x.readWork(ctx, roleMaster, "读测试主包此刻的详情（它的名单；full 的底）", false)
	if !ok {
		return
	}
	masterN := len(x.reqs)
	if !x.checkOurs(map[string]map[string]json.RawMessage{x.role: target, roleMaster: before}) {
		return
	}
	if !x.dry && x.isSlaveOfTestMaster(target) {
		x.note("%s已经是测试主包的副包：照样发（看重复挂一次会怎样）", roleLabel(x.role))
	}
	master := x.st.work(roleMaster, false)
	show := x.updateShow(detailN, x.slaveDLCShow(x.opt.shape, x.w.ItemID, x.w.TestName, masterN))
	path, shown := x.itemPath("/update")
	res := x.send(ctx, "POST", path, shown, show, "设成测试主包的副包（"+x.opt.shape+"）", func() ([]byte, error) {
		var list json.RawMessage
		if o, ok := jsonObject(before["dlc_info"]); ok {
			list = o["slave_list"]
		}
		dlc, err := slaveDLC(x.opt.shape, master.ItemID, cmpOr(textOf(before["item_name"]), master.TestName), x.w.ItemID,
			cmpOr(textOf(target["item_name"]), x.w.TestName), list)
		if err != nil {
			return nil, err
		}
		x.noteSent(dlc)
		return x.updateBody(raw, map[string]any{"dlc_info": dlc})
	})
	if res == nil {
		return
	}
	x.readAfter(ctx, x.role, before, nil)
}

func runDLCKeep(ctx context.Context, x *writeRun) {
	target, _, ok := x.readWork(ctx, x.role, "读"+roleLabel(x.role)+"的最新详情（整份往返的底）", true)
	if !ok {
		return
	}
	detailN, raw := len(x.reqs), x.detailRaw
	if !x.dry && !x.isSlaveOfTestMaster(target) {
		x.stop = roleLabel(x.role) + "现在不是测试主包的副包（先 dlc-attach" + workFlag(x.role) + "），没发"
		return
	}
	before, _, ok := x.readWork(ctx, roleMaster, "读测试主包此刻的详情（对照用）", false)
	if !ok || !x.checkOurs(map[string]map[string]json.RawMessage{x.role: target, roleMaster: before}) {
		return
	}
	info := writeInfoKeep
	change := "dlc_info → 读到的原样带回（放在正文末尾）"
	if x.opt.mode == "drop" {
		info, change = writeInfoDrop, "dlc_info：去掉这个键（默认就去掉）"
	}
	show := x.updateShow(detailN, "info → "+fmt.Sprintf("%q", info), change)
	path, shown := x.itemPath("/update")
	res := x.send(ctx, "POST", path, shown, show, "副包只改详情里一句话（dlc_info "+x.opt.mode+"）", func() ([]byte, error) {
		changes := map[string]any{"info": info}
		if x.opt.mode == "keep" {
			changes["dlc_info"] = target["dlc_info"]
			x.noteSent(target["dlc_info"])
		}
		return x.updateBody(raw, changes)
	})
	if res == nil {
		return
	}
	x.readAfter(ctx, x.role, before, nil)
}

func runDLCDetach(ctx context.Context, x *writeRun) {
	target, _, ok := x.readWork(ctx, x.role, "读"+roleLabel(x.role)+"的最新详情（整份往返的底）", true)
	if !ok {
		return
	}
	detailN, raw := len(x.reqs), x.detailRaw
	if !x.dry && !x.isSlaveOfTestMaster(target) {
		x.stop = roleLabel(x.role) + "现在不是测试主包的副包，没发"
		return
	}
	before, _, ok := x.readWork(ctx, roleMaster, "读测试主包此刻的详情（对照用）", false)
	if !ok || !x.checkOurs(map[string]map[string]json.RawMessage{x.role: target, roleMaster: before}) {
		return
	}
	shows := map[string]string{
		"asis":       `dlc_info → {"dlc_switch": false, "dlc_type": "off", "master": <读到的原样>, "slave_list": <读到的原样>}`,
		"null":       `dlc_info → {"dlc_switch": false, "dlc_type": "off", "master": null, "slave_list": null}`,
		"drop-lists": `dlc_info → {"dlc_switch": false, "dlc_type": "off"}（不带 master、slave_list）`,
	}
	show := x.updateShow(detailN, fmt.Sprintf("%s（读到的在第 %d 个请求）", shows[x.opt.shape], detailN))
	path, shown := x.itemPath("/update")
	res := x.send(ctx, "POST", path, shown, show, "改回不设（"+x.opt.shape+"）", func() ([]byte, error) {
		dlc := map[string]any{"dlc_switch": false, "dlc_type": "off"}
		o, _ := jsonObject(target["dlc_info"])
		switch x.opt.shape {
		case "asis":
			dlc["master"], dlc["slave_list"] = rawOrNull(o["master"]), rawOrNull(o["slave_list"])
		case "null":
			dlc["master"], dlc["slave_list"] = nil, nil
		}
		x.noteSent(dlc)
		return x.updateBody(raw, map[string]any{"dlc_info": dlc})
	})
	if res == nil {
		return
	}
	x.readAfter(ctx, x.role, before, nil)
}

func rawOrNull(raw json.RawMessage) any {
	if raw == nil {
		return nil
	}
	return raw
}

func textOf(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return strings.TrimSpace(s)
}

// noteSent 把真的发出去的 dlc_info 写进最后一个请求的结果（编号写角色和打码的，名字只写字数）。只在真跑时调。
func (x *writeRun) noteSent(dlc any) {
	raw, err := encodeJSON(dlc)
	if err != nil {
		return
	}
	m := map[string]json.RawMessage{"dlc_info": raw}
	line := strings.TrimPrefix(x.dlcLine(m), "主包 / 副包：")
	line = strings.TrimSuffix(line, "；没有 online_dlc_id")
	r := x.reqs[len(x.reqs)-1]
	r.result = append(r.result, "实际发出的 dlc_info："+line)
}

// runStatusAll 是 status --all：列表 1 个请求，登记的每件（建成了的）各读一次详情。
func runStatusAll(ctx context.Context, x *writeRun) {
	roles, ids := x.st.created()
	data, ok := x.read(ctx, "读", "items/categories/pe/", "items/categories/pe/", listQueryShown, "登记的测试作品在列表里的那几行",
		func() (json.RawMessage, error) {
			list, err := x.c.ItemListRaw(ctx, x.s, netease.PlatformPE)
			if err != nil {
				return nil, err
			}
			rows := map[string]any{}
			for _, row := range list.Rows {
				if r := x.st.roleOf(itemIDOf(row["item_id"])); r != "" {
					rows[r] = row
				}
			}
			return json.Marshal(rows)
		})
	if !ok {
		return
	}
	if !x.dry {
		var rows map[string]map[string]json.RawMessage
		_ = json.Unmarshal(data, &rows)
		r := x.reqs[len(x.reqs)-1]
		for _, role := range roles {
			if row := rows[role]; row != nil {
				r.result = append(r.result, roleLabel(role)+"："+rowLine(row))
			} else {
				r.result = append(r.result, roleLabel(role)+"：列表里没有（"+maskID(ids[role])+"）")
			}
		}
	}
	views := map[string]dlcView{}
	for _, role := range roles {
		m, _, ok := x.readWork(ctx, role, roleLabel(role)+"的详情", false)
		if !ok {
			return
		}
		if !x.dry {
			views[role] = dlcOf(m)
		}
	}
	if !x.dry && views[roleMaster].obj {
		x.compareLists("", nil, views)
	}
	if x.opt.confirm == "status" && x.st.Blocked != nil {
		x.note("主会话确认：解除上一次 %s 的\"结果不明\"", x.st.Blocked.Step)
		x.st.Blocked = nil
	}
}

// masterBeforeDelete 是删测试主包之前的核对：它名下还有测试副包挂着时停下（不自动处理）。返回能不能删。
func (x *writeRun) masterBeforeDelete(ctx context.Context) bool {
	m, _, ok := x.readWork(ctx, roleMaster, "删之前看测试主包名下还有没有副包", false)
	if !ok || x.dry {
		return ok
	}
	if v := dlcOf(m); len(v.list) > 0 {
		x.stop = fmt.Sprintf("测试主包名下还挂着 %d 件：%s。没删", len(v.list), x.whoList(v.list))
		x.next = "先把它们 dlc-detach（--work main / slave2），或者主会话决定就这样删（看看副包会怎样）再说；工具不自动处理。"
		return false
	}
	return true
}
