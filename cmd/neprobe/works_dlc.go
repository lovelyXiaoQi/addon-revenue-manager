package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"arris/internal/netease"
)

// ───── 前置组件与主包 / 副包的真实形状（--works --works-dlc，0.8.4，只发 GET）─────
//
// 负责人要给作品设"模组前置"和"主包 / 副包"（b77）：协议上是手机版作品的 prerequisite_items / prerequisite_item_ids 和
// dlc_info（核实项 R11），两份参考实现写法不同、都没有真机实证。先把只读看得到的看清：手机版作品列表里最近建的
// add-ons（pri_type 2）最多 10 件、前置模组（pri_type 9）最多 2 件的详情里这两样的完整形状，两种候选搜索的回复形状，pri_type 9
// 和 add-ons 在详情里的差别。请求：手机版作品列表 1、详情 ≤ 12、搜索 2，一共 ≤ 15 个。作品 ID 打码，作品名只报长度。

const (
	worksDLCAddons  = 10   // 最近建的 add-ons 最多几件
	worksDLCPrereqs = 2    // pri_type 9 最多几件
	worksDLCQuery   = "前置" // 候选搜索的查询词（不敏感的常见词）
)

// dlcKeyParts：键名里带这些的都报（列表行、详情的顶层）。
var dlcKeyParts = []string{"dlc", "prerequisite", "master", "slave", "depend", "require"}

func dlcKey(k string) bool {
	for _, p := range dlcKeyParts {
		if strings.Contains(strings.ToLower(k), p) {
			return true
		}
	}
	return false
}

// dlcPick 是挑出来的一件：列表行和怎么挑的。
type dlcPick struct {
	row map[string]json.RawMessage
	id  string
}

// pickRecent 按建立时间从新到旧挑 priType 的作品最多 n 件：列表行有 create_time 时按它，没有时按列表的先后倒着来（列表按
// create_time 升序请求的）。how 说怎么挑的。
func (r *worksRun) pickRecent(rows []map[string]json.RawMessage, priType string, n int) (picks []dlcPick, how string) {
	type cand struct {
		row     map[string]json.RawMessage
		created string
		index   int
	}
	var cands []cand
	withTime := 0
	for i, row := range rows {
		if r.cellText(row, "pri_type") != priType {
			continue
		}
		c := cand{row: row, index: i}
		if t := orderID(row["create_time"]); t != "" {
			c.created = t
			withTime++
		}
		cands = append(cands, c)
	}
	if withTime == len(cands) && len(cands) > 0 {
		sort.SliceStable(cands, func(i, j int) bool { return cands[i].created > cands[j].created })
		how = "按列表行的 create_time 从新到旧"
	} else {
		sort.SliceStable(cands, func(i, j int) bool { return cands[i].index > cands[j].index })
		how = "列表行没有（或不全有）create_time，按列表的先后倒着取（列表是按 create_time 升序要的）"
	}
	for _, c := range cands[:min(n, len(cands))] {
		picks = append(picks, dlcPick{row: c.row, id: orderID(c.row["item_id"])})
	}
	return picks, how
}

func (r *worksRun) dlcSection(ctx context.Context, w *textWriter) {
	w.line(0, "十二、前置组件与主包 / 副包（--works-dlc：只读）")
	pe := r.lists[netease.PlatformPE]
	if pe == nil {
		w.line(1, "手机版的作品列表没拿到，这一节不做。")
		return
	}
	hasPri := 0
	for _, row := range pe.Rows {
		if _, ok := row["pri_type"]; ok {
			hasPri++
		}
	}
	w.line(1, fmt.Sprintf("手机版列表 %d 件，其中列表行带 pri_type 的 %d 件；pri_type 的分布：%s。", len(pe.Rows), hasPri,
		countsText(r.columnCounts(pe.Rows, "pri_type"), 12)))
	addons, how := r.pickRecent(pe.Rows, "2", worksDLCAddons)
	prereqs, how9 := r.pickRecent(pe.Rows, "9", worksDLCPrereqs)
	if hasPri == 0 {
		w.line(1, "列表行里没有 pri_type：挑不出 add-ons 和前置模组，只看候选搜索。")
	}
	w.line(1, fmt.Sprintf("add-ons（pri_type 2）挑了 %d 件（最多 %d 件，%s）；前置模组（pri_type 9）挑了 %d 件（最多 %d 件，%s）。",
		len(addons), worksDLCAddons, how, len(prereqs), worksDLCPrereqs, how9))
	types := map[string]int{}
	withPrereq := 0
	keySets := map[string]map[string]bool{"2": {}, "9": {}}
	var nineFacts []string
	n := 0
	for _, group := range []struct {
		pri   string
		label string
		picks []dlcPick
	}{{"2", "add-ons", addons}, {"9", "前置模组", prereqs}} {
		for _, p := range group.picks {
			n++
			row := p.row
			w.line(1, fmt.Sprintf("%d. %s作品 %s（列表里 status %s、pri_type %s、create_time %s）", n, group.label, maskID(p.id),
				r.cellText(row, "status"), r.cellText(row, "pri_type"), r.cellText(row, "create_time")))
			for _, k := range sortedKeys(keysOf(row)) {
				if dlcKey(k) {
					w.line(3, "列表行 "+k+"："+r.shapeText(k, row[k]))
				}
			}
			raw, err := r.detail(ctx, netease.PlatformPE, p.id)
			if err != nil {
				w.line(2, "详情没拿到："+r.errText(err))
				continue
			}
			d, ok := jsonObject(raw)
			if !ok {
				w.line(2, "详情不是对象")
				continue
			}
			for k := range d {
				keySets[group.pri][k] = true
			}
			types[r.dlcInfo(w, d["dlc_info"])]++
			if r.prereqs(w, d) {
				withPrereq++
			}
			for _, k := range sortedKeys(keysOf(d)) {
				if dlcKey(k) && k != "dlc_info" && k != "prerequisite_items" && k != "prerequisite_item_ids" {
					w.line(3, "详情 "+k+"："+r.shapeText(k, d[k]))
				}
			}
			if group.pri == "9" {
				nineFacts = append(nineFacts, fmt.Sprintf("%s：price_type %s、price %s、price_rank %s、channel %s、video_info_list %s、tags %s、"+
					"label_type_list %s、sub_type %s、mod_second_type %s、mod_version %s", maskID(p.id), r.cellText(d, "price_type"),
					r.cellText(d, "price"), r.cellText(d, "price_rank"), countText(d["channel"]), countText(d["video_info_list"]),
					countText(d["tags"]), countText(d["label_type_list"]), r.cellText(d, "sub_type"), r.cellText(d, "mod_second_type"),
					r.cellText(d, "mod_version")))
			}
		}
	}
	w.blank()
	w.line(1, fmt.Sprintf("汇总（读到详情的 %d 件）：dlc_type %s；有前置（prerequisite_items 或 prerequisite_item_ids 不是空的）的 %d 件。",
		sumCounts(types), countsText(types, 8), withPrereq))
	if len(prereqs) > 0 {
		w.blank()
		w.line(1, "前置模组（pri_type 9）和 add-ons（pri_type 2）的详情：")
		only := func(a, b map[string]bool) []string {
			var out []string
			for k := range a {
				if !b[k] {
					out = append(out, k)
				}
			}
			sort.Strings(out)
			return out
		}
		w.line(2, "只在前置模组的样本里有的键："+listOr(only(keySets["9"], keySets["2"])))
		w.line(2, "只在 add-ons 的样本里有的键："+listOr(only(keySets["2"], keySets["9"])))
		for _, s := range nineFacts {
			w.line(2, s)
		}
	}
	w.blank()
	r.dlcSearch(ctx, w, "前置组件的候选", url.Values{"pri_type": {"9"}, "item_name": {worksDLCQuery}})
	r.dlcSearch(ctx, w, "主包的候选", url.Values{"item_name": {worksDLCQuery}, "mc_status": {"1"}})
}

// columnCounts 是一列各取值的件数。
func (r *worksRun) columnCounts(rows []map[string]json.RawMessage, k string) map[string]int {
	out := map[string]int{}
	for _, row := range rows {
		out[r.cellText(row, k)]++
	}
	return out
}

func sumCounts(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

// countText 是数组的个数（不是数组时写类型；没有写（缺））。
func countText(raw json.RawMessage) string {
	if raw == nil {
		return "（缺）"
	}
	var list []json.RawMessage
	if jsonType(raw) == "数组" && json.Unmarshal(raw, &list) == nil {
		return fmt.Sprintf("%d 个", len(list))
	}
	return jsonType(raw)
}

// dlcInfo 写 dlc_info 的完整形状，返回 dlc_type 的取值（汇总用）。
func (r *worksRun) dlcInfo(w *textWriter, raw json.RawMessage) string {
	if raw == nil {
		w.line(3, "详情里没有 dlc_info")
		return "（没有 dlc_info）"
	}
	o, ok := jsonObject(raw)
	if !ok {
		w.line(3, "dlc_info："+r.shapeText("dlc_info", raw))
		return "（dlc_info 不是对象）"
	}
	var keys []string
	for _, k := range sortedKeys(keysOf(o)) {
		keys = append(keys, k+"（"+jsonType(o[k])+"）")
	}
	w.line(3, "dlc_info：对象，键 "+strings.Join(keys, "、"))
	typ := "（缺）"
	if v, ok := o["dlc_type"]; ok {
		typ = r.shapeText("dlc_type", v)
	}
	w.line(4, "dlc_switch："+r.shapeText("dlc_switch", o["dlc_switch"])+"；dlc_type："+typ)
	for _, k := range []string{"master", "slave_list"} {
		v, ok := o[k]
		if !ok {
			w.line(4, k+"：没有这个键")
			continue
		}
		w.line(4, k+"："+r.shapeText(k, v))
		if jsonType(v) == "数组" {
			var list []json.RawMessage
			_ = json.Unmarshal(v, &list)
			for i, e := range list[:min(len(list), 20)] {
				w.line(5, fmt.Sprintf("第 %d 个：%s", i+1, r.shapeText(k, e)))
			}
		}
	}
	for _, k := range sortedKeys(keysOf(o)) {
		if k != "dlc_switch" && k != "dlc_type" && k != "master" && k != "slave_list" {
			w.line(4, "另有 "+k+"："+r.shapeText(k, o[k]))
		}
	}
	return typ
}

// prereqs 写 prerequisite_items、prerequisite_item_ids 的形状，返回有没有前置。
func (r *worksRun) prereqs(w *textWriter, d map[string]json.RawMessage) bool {
	has := false
	for _, k := range []string{"prerequisite_items", "prerequisite_item_ids"} {
		v, ok := d[k]
		if !ok {
			w.line(3, "详情里没有 "+k)
			continue
		}
		w.line(3, k+"："+r.shapeText(k, v))
		var list []json.RawMessage
		if jsonType(v) == "数组" && json.Unmarshal(v, &list) == nil {
			has = has || len(list) > 0
			for i, e := range list[:min(len(list), 20)] {
				w.line(4, fmt.Sprintf("第 %d 个：%s", i+1, r.shapeText(k, e)))
			}
		}
	}
	return has
}

// shapeText 是一个值的形状：null、真假、数字照写（像作品 ID 的打码）；字符串只写长度（像作品 ID 的打码，小写的短代号照写）；
// 对象写每个键（item_name 这类文字只报长度，item_id 打码，再往里只写类型）；数组写个数和元素的形状（对象数组写键的并集）。
func (r *worksRun) shapeText(key string, raw json.RawMessage) string {
	switch t := jsonType(raw); t {
	case "null", "真假":
		return string(raw)
	case "数字":
		if id := orderID(raw); len(id) >= 12 {
			return maskID(id) + "（数字）"
		}
		return string(raw) + "（数字）"
	case "字符串":
		var s string
		_ = json.Unmarshal(raw, &s)
		switch {
		case isDigits(s) && len(s) >= 12:
			return maskID(s) + "（字符串）"
		case enumCode.MatchString(s) && key != "item_name":
			return fmt.Sprintf("%q（字符串）", s)
		}
		return fmt.Sprintf("字符串（%d 字）", utf8.RuneCountInString(s))
	case "对象":
		o, _ := jsonObject(raw)
		var parts []string
		for _, k := range sortedKeys(keysOf(o)) {
			parts = append(parts, k+" "+r.leafText(k, o[k]))
		}
		return fmt.Sprintf("对象，%d 个键：%s", len(o), strings.Join(parts, "、"))
	case "数组":
		var list []json.RawMessage
		_ = json.Unmarshal(raw, &list)
		if len(list) == 0 {
			return "数组 0 个"
		}
		kinds := map[string]int{}
		objKeys := map[string]bool{}
		for _, e := range list {
			kinds[jsonType(e)]++
			if o, ok := jsonObject(e); ok {
				for k := range o {
					objKeys[k] = true
				}
			}
		}
		s := fmt.Sprintf("数组 %d 个（元素：%s）", len(list), countsText(kinds, 6))
		if len(objKeys) > 0 {
			s += "；对象的键：" + strings.Join(sortedKeys(objKeys), "、")
		}
		return s
	default:
		return t
	}
}

// leafText 是对象里一个键的值：标量同 shapeText，对象、数组只写类型和个数。
func (r *worksRun) leafText(key string, raw json.RawMessage) string {
	switch jsonType(raw) {
	case "对象":
		o, _ := jsonObject(raw)
		return fmt.Sprintf("（对象，%d 个键：%s）", len(o), strings.Join(sortedKeys(keysOf(o)), "、"))
	case "数组":
		return "（" + countText(raw) + "）"
	}
	return r.shapeText(key, raw)
}

// dlcSearch 发一次候选搜索（手机版作品列表接口带查询参数，不带分页参数），只报回复的形状。
func (r *worksRun) dlcSearch(ctx context.Context, w *textWriter, label string, q url.Values) {
	shown := strings.ReplaceAll(q.Encode(), url.QueryEscape(worksDLCQuery), worksDLCQuery)
	w.line(1, fmt.Sprintf("%s：GET items/categories/pe/?%s（不带 start、span）", label, shown))
	fmt.Fprintf(r.a.stderr, "  搜索%s……\n", label)
	raw, err := r.c.ItemSearchRaw(ctx, r.s, netease.PlatformPE, q)
	if err != nil {
		w.line(2, "没拿到："+r.errText(err))
		return
	}
	r.red.walk(raw, "", 0)
	o, ok := jsonObject(raw)
	if !ok {
		w.line(2, "data："+r.shapeText("data", raw))
		return
	}
	var keys []string
	for _, k := range sortedKeys(keysOf(o)) {
		keys = append(keys, k+"（"+jsonType(o[k])+"）")
	}
	w.line(2, "data 的键："+strings.Join(keys, "、"))
	if v, ok := o["count"]; ok {
		w.line(2, "count："+r.shapeText("count", v))
	}
	for _, k := range sortedKeys(keysOf(o)) {
		if k == "count" {
			continue
		}
		var list []map[string]json.RawMessage
		if jsonType(o[k]) != "数组" || json.Unmarshal(o[k], &list) != nil {
			if jsonType(o[k]) != "数组" {
				w.line(2, k+"："+r.shapeText(k, o[k]))
			}
			continue
		}
		w.line(2, fmt.Sprintf("%s：数组 %d 条", k, len(list)))
		if len(list) == 0 {
			continue
		}
		union := map[string]bool{}
		for _, row := range list {
			for kk := range row {
				union[kk] = true
			}
		}
		w.line(3, "每条的键（并集）："+strings.Join(sortedKeys(union), "、"))
		for _, col := range []string{"pri_type", "status", "item_real_status", "mc_status"} {
			if union[col] {
				w.line(3, col+" 的分布："+countsText(r.columnCounts(list, col), 10))
			}
		}
		for _, kk := range sortedKeys(union) {
			if dlcKey(kk) {
				w.line(3, "第 1 条的 "+kk+"："+r.shapeText(kk, list[0][kk]))
			}
		}
	}
}

// readPE 只读手机版的作品列表（一个请求；同 readLists 里手机版的那一半）。
func (r *worksRun) readPE(ctx context.Context, w *textWriter) {
	p := netease.PlatformPE
	fmt.Fprintf(r.a.stderr, "  读取%s的作品列表……\n", platformText(p))
	list, err := r.c.ItemListRaw(ctx, r.s, p)
	if err != nil {
		w.line(0, fmt.Sprintf("%s的作品列表没拿到：%s。", platformText(p), r.errText(err)))
		return
	}
	for _, row := range list.Rows {
		r.red.walkObject(row)
	}
	r.lists[p] = list
	s := fmt.Sprintf("%s的作品列表：%d 件", platformText(p), len(list.Rows))
	switch {
	case !list.CountKnown:
		s += "（网易没给总数）"
	case int64(len(list.Rows)) != list.Count:
		s += fmt.Sprintf("（网易说 %d 件；只发了一次请求，没翻页）", list.Count)
	}
	w.line(0, s+"。")
}

// ───── 指定作品的主包 / 副包形状（--works --works-dlc 作品ID[,…] [--follow]，0.8.5，只发 GET）─────
//
// 给主会话读真主包和它的副包（只读，不改任何东西）：手机版作品列表 1 个请求，再读指定的几件的详情；--follow 时顺着它们的
// dlc_info.master、slave_list、online_dlc_id 提到的作品再读，一共不超过 worksDLCTargetRequests 个请求。每件写 dlc_info 各键的
// 类型与取值（dlc_type、dlc_switch 照写；master、slave_list 里的作品编号只留前后 4 位、名字只写字数）、slave_list 的个数、
// online_dlc_id、列表行的 status / pri_type、prerequisite_items 的个数；最后比各件的名单是否逐项一致。

const (
	worksDLCTargetRequests = 12                         // 一共最多几个请求（含作品列表）
	worksDLCTargetMax      = worksDLCTargetRequests - 1 // 最多指定几件
)

// dlcTarget 是读到的一件。
type dlcTarget struct {
	id     string
	why    string // 指定的 / 顺着哪件读的
	d      map[string]json.RawMessage
	err    error
	list   []string // slave_list 的编号
	isList bool     // slave_list 是数组
}

func (r *worksRun) dlcTargets(ctx context.Context, w *textWriter) {
	follow := "不顺着名单再读"
	if r.opt.follow {
		follow = "顺着主包、副包名单、online_dlc_id 再读（--follow）"
	}
	w.line(0, fmt.Sprintf("这次只读指定作品的主包 / 副包形状（--works-dlc 作品ID）：手机版的作品列表 1 个请求，指定的 %d 件的详情，%s；一共不超过 %d 个请求，全是 GET。",
		len(r.opt.ids), follow, worksDLCTargetRequests))
	r.readPE(ctx, w)
	rows := map[string]map[string]json.RawMessage{}
	if pe := r.lists[netease.PlatformPE]; pe != nil {
		for _, row := range pe.Rows {
			rows[orderID(row["item_id"])] = row
		}
	}
	w.blank()
	var queue []dlcTarget
	seen := map[string]bool{}
	for _, id := range r.opt.ids {
		if !seen[id] {
			seen[id] = true
			queue = append(queue, dlcTarget{id: id, why: "指定的"})
		}
	}
	var done []dlcTarget
	budget := worksDLCTargetRequests - 1
	skipped := 0
	for len(queue) > 0 {
		t := queue[0]
		queue = queue[1:]
		if len(done) >= budget {
			skipped++
			continue
		}
		raw, err := r.detail(ctx, netease.PlatformPE, t.id)
		t.err = err
		if err == nil {
			if d, ok := jsonObject(raw); ok {
				t.d = d
			} else {
				t.err = fmt.Errorf("详情不是对象")
			}
		}
		if t.d != nil {
			v := dlcOf(t.d)
			t.list, t.isList = v.list, jsonType(v.listRaw) == "数组"
			if r.opt.follow {
				more := append([]string{v.master, itemIDOf(v.online)}, v.list...)
				for _, id := range more {
					if id != "" && isDigits(id) && !seen[id] {
						seen[id] = true
						queue = append(queue, dlcTarget{id: id, why: "顺着 " + maskID(t.id) + " 读的"})
					}
				}
			}
		}
		done = append(done, t)
	}
	for i, t := range done {
		w.line(0, fmt.Sprintf("%d. 作品 %s（%s）", i+1, maskID(t.id), t.why))
		if row := rows[t.id]; row != nil {
			w.line(1, fmt.Sprintf("列表行：status %s、pri_type %s", r.cellText(row, "status"), r.cellText(row, "pri_type")))
		} else {
			w.line(1, "列表行：这个账号的手机版作品列表里没有它")
		}
		if t.err != nil {
			w.line(1, "详情没拿到："+r.errText(t.err))
			continue
		}
		r.dlcInfo(w, t.d["dlc_info"])
		if v, ok := t.d["online_dlc_id"]; ok {
			w.line(1, "online_dlc_id："+r.shapeText("online_dlc_id", v))
		} else {
			w.line(1, "online_dlc_id：没有这个键")
		}
		w.line(1, "prerequisite_items："+countText(t.d["prerequisite_items"]))
		w.line(1, "dlc_info.slave_list 的个数："+listCount(t))
	}
	if skipped > 0 {
		w.line(0, fmt.Sprintf("还有 %d 件（顺着名单找到的）没读：到了 %d 个请求的上限。", skipped, worksDLCTargetRequests))
	}
	w.blank()
	r.dlcListsAgree(w, done)
}

func listCount(t dlcTarget) string {
	if !t.isList {
		return "不是数组"
	}
	return fmt.Sprintf("%d 件", len(t.list))
}

// dlcListsAgree 比读到的各件的 slave_list：成员、先后是否逐项一致；不一致的写出差在哪（编号只留前后 4 位）。
func (r *worksRun) dlcListsAgree(w *textWriter, done []dlcTarget) {
	var lists []dlcTarget
	for _, t := range done {
		if t.d != nil && t.isList && len(t.list) > 0 {
			lists = append(lists, t)
		}
	}
	w.line(0, "名单是否一致（slave_list 不是空数组的几件）：")
	if len(lists) < 2 {
		w.line(1, fmt.Sprintf("只有 %d 件有名单，没得比。", len(lists)))
		return
	}
	base := lists[0]
	for _, t := range lists[1:] {
		switch {
		case slices.Equal(t.list, base.list):
			w.line(1, fmt.Sprintf("%s 和 %s：逐项一致（%d 件，先后也一样）", maskID(t.id), maskID(base.id), len(t.list)))
		case sameMembers(t.list, base.list):
			w.line(1, fmt.Sprintf("%s 和 %s：成员一样（%d 件），先后不同", maskID(t.id), maskID(base.id), len(t.list)))
		default:
			var onlyA, onlyB []string
			for _, id := range t.list {
				if !slices.Contains(base.list, id) {
					onlyA = append(onlyA, maskID(id))
				}
			}
			for _, id := range base.list {
				if !slices.Contains(t.list, id) {
					onlyB = append(onlyB, maskID(id))
				}
			}
			w.line(1, fmt.Sprintf("%s 和 %s：不一样（%d 件对 %d 件）；只在前者的：%s；只在后者的：%s", maskID(t.id), maskID(base.id), len(t.list),
				len(base.list), listOr(onlyA), listOr(onlyB)))
		}
	}
}
