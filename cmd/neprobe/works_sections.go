package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"arris/internal/netease"
)

// --works 的第一到第八节和"给二期的结论"（第十节在 works.go）。

// ───── 第一节：作品列表里的字段（R9、R2、R3）─────

// worksListFields 是第一节逐个数的列表字段。
var worksListFields = []string{"repeat_apply_review_time", "appoint_online_time", "first_online_time", "first_accept_time", "apply_review_time",
	"online_time", "remindable", "can_update_pc", "can_synchronize_pc", "urgent_status", "queue_position"}

// worksCoolRefs 是冷却线索里拿 repeat_apply_review_time 去减的时间。
var worksCoolRefs = []string{"online_time", "apply_review_time", "first_online_time", "update_time", "create_time"}

// coolFinding 是一个段的冷却线索：repeat_apply_review_time 认得出的件数，和"全部件数都是同一个差"的那几条。
type coolFinding struct {
	have  int
	rules []string
}

func (r *worksRun) listFields(_ context.Context, w *textWriter) {
	w.line(0, "一、作品列表里的字段（R9、R2、R3；用上面两个列表，不多发请求）")
	for _, p := range worksSegments {
		list := r.lists[p]
		if list == nil {
			w.line(1, platformText(p)+"：列表没拿到，这一段没法看。")
			continue
		}
		w.line(1, fmt.Sprintf("%s（%d 件）：", platformText(p), len(list.Rows)))
		r.crossCounts(w, list.Rows)
		r.fieldStats(w, list.Rows)
		r.cool[p] = r.cooldown(w, list.Rows)
		r.firstOnline(w, list.Rows)
	}
}

// cellText 是一行里一个字段在计数里的写法：没有这个字段写（缺）。
func (r *worksRun) cellText(row map[string]json.RawMessage, k string) string {
	raw, ok := row[k]
	if !ok {
		return "（缺）"
	}
	return r.bareText(raw)
}

func (r *worksRun) crossCounts(w *textWriter, rows []map[string]json.RawMessage) {
	counts := map[string]int{}
	for _, row := range rows {
		counts[r.cellText(row, "status")+" × "+r.cellText(row, "item_real_status")+" × "+r.cellText(row, "sync_pc_flag")]++
	}
	w.line(2, "status × item_real_status × sync_pc_flag：")
	for _, k := range sortedByCount(counts) {
		w.line(3, fmt.Sprintf("%s：%d 件", k, counts[k]))
	}
}

func (r *worksRun) fieldStats(w *textWriter, rows []map[string]json.RawMessage) {
	totals := map[string]int{}
	for _, row := range rows {
		totals[r.cellText(row, "status")]++
	}
	order := sortedByCount(totals)
	w.line(2, "字段（有几件、类型、时间的写法（数字换成 #）或取值；“按 status”是有这个字段的件数 / 这种 status 的件数）：")
	for _, f := range worksListFields {
		have, types, forms := map[string]int{}, map[string]int{}, map[string]int{}
		n := 0
		isTime := worksTimeKey.MatchString(f)
		for _, row := range rows {
			raw, ok := row[f]
			if !ok {
				continue
			}
			n++
			have[r.cellText(row, "status")]++
			types[jsonType(raw)]++
			switch {
			case !isTime:
				forms[r.bareText(raw)]++
			case jsonType(raw) == "字符串":
				var s string
				_ = json.Unmarshal(raw, &s)
				forms[timeShape(s)]++
			case jsonType(raw) == "数字":
				forms["数字"]++
			}
		}
		if n == 0 {
			w.line(3, f+"：没有一件有")
			continue
		}
		s := fmt.Sprintf("%s：有 %d 件（%s）", f, n, countsText(types, 6))
		if len(forms) > 0 {
			label := "取值"
			if isTime {
				label = "写法"
			}
			s += "；" + label + " " + countsText(forms, 8)
		}
		var per []string
		for _, st := range order {
			per = append(per, fmt.Sprintf("%s %d/%d", st, have[st], totals[st]))
		}
		w.line(3, s+"；按 status："+strings.Join(per, "、"))
	}
}

// cooldown 写冷却线索：有 repeat_apply_review_time 的每件，它减各个时间的差（小时）的分布、和现在的先后、和 status 的关系。
// 只有全部件数的差都一样时才写成结论，不然写"看不出规律"。
func (r *worksRun) cooldown(w *textWriter, rows []map[string]json.RawMessage) *coolFinding {
	type cr struct {
		status string
		at     time.Time
		row    map[string]json.RawMessage
	}
	var have []cr
	withField := 0
	for _, row := range rows {
		raw, ok := row["repeat_apply_review_time"]
		if !ok {
			continue
		}
		withField++
		if at, ok := parseTimeValue(raw); ok {
			have = append(have, cr{r.cellText(row, "status"), at, row})
		}
	}
	f := &coolFinding{have: len(have)}
	if withField == 0 {
		w.line(2, "冷却线索：这一段没有作品有 repeat_apply_review_time。")
		return f
	}
	w.line(2, fmt.Sprintf("冷却线索（repeat_apply_review_time 减各个时间，以小时计）：有这个字段的 %d 件，其中认得出时间的 %d 件。", withField, len(have)))
	if len(have) == 0 {
		return f
	}
	for _, ref := range worksCoolRefs {
		groups := map[string]int{}
		lo, hi := math.Inf(1), math.Inf(-1)
		n := 0
		for _, c := range have {
			raw, ok := c.row[ref]
			if !ok {
				continue
			}
			rt, ok := parseTimeValue(raw)
			if !ok {
				continue
			}
			h := c.at.Sub(rt).Hours()
			n++
			groups[hoursText(h)]++
			lo, hi = math.Min(lo, h), math.Max(hi, h)
		}
		if n == 0 {
			w.line(3, fmt.Sprintf("减 %s：没有一件两个都有。", ref))
			continue
		}
		keys := sortedByCount(groups)
		slices.SortStableFunc(keys, func(a, b string) int { // 件数一样的按小时数从小到大
			x, _ := strconv.ParseFloat(a, 64)
			y, _ := strconv.ParseFloat(b, 64)
			return cmp.Or(cmp.Compare(groups[b], groups[a]), cmp.Compare(x, y))
		})
		var parts []string
		for _, k := range keys[:min(len(keys), 8)] {
			parts = append(parts, fmt.Sprintf("%s 小时×%d", k, groups[k]))
		}
		if len(keys) > 8 {
			parts = append(parts, fmt.Sprintf("另有 %d 种", len(keys)-8))
		}
		w.line(3, fmt.Sprintf("减 %s（%d 件两个都有）：%s；最小 %s、最大 %s 小时", ref, n, strings.Join(parts, "、"), hoursText(lo), hoursText(hi)))
		if len(keys) == 1 && n == len(have) && n >= 2 {
			f.rules = append(f.rules, fmt.Sprintf("%d 件里 %d 件都是 %s 加 %s 小时", n, n, ref, keys[0]))
		}
	}
	now := r.a.now()
	later := map[string]int{}
	count := map[string]int{}
	total := 0
	for _, c := range have {
		count[c.status]++
		if c.at.After(now) {
			later[c.status]++
			total++
		}
	}
	w.line(3, fmt.Sprintf("和现在（北京时间 %s）比：晚于现在的 %d 件，不晚于现在的 %d 件。", bjText(now), total, len(have)-total))
	var per []string
	for _, st := range sortedByCount(count) {
		per = append(per, fmt.Sprintf("%s %d 件（晚于现在的 %d）", st, count[st], later[st]))
	}
	w.line(3, "按 status："+strings.Join(per, "、"))
	if len(f.rules) > 0 {
		w.line(3, "结论："+strings.Join(f.rules, "；")+"。")
	} else {
		w.line(3, "结论：看不出规律（分布见上）。")
	}
	return f
}

// hoursText 是小时数，一位小数。
func hoursText(h float64) string {
	s := strconv.FormatFloat(h, 'f', 1, 64)
	if s == "-0.0" {
		return "0.0"
	}
	return s
}

func (r *worksRun) firstOnline(w *textWriter, rows []map[string]json.RawMessage) {
	var same, earlier, later, onlyOnline, onlyFirst, neither int
	for _, row := range rows {
		ft, fok := parseTimeValue(row["first_online_time"])
		ot, ook := parseTimeValue(row["online_time"])
		switch {
		case fok && ook:
			switch {
			case ft.Equal(ot):
				same++
			case ft.Before(ot):
				earlier++
			default:
				later++
			}
		case fok:
			onlyFirst++
		case ook:
			onlyOnline++
		default:
			neither++
		}
	}
	w.line(2, fmt.Sprintf("first_online_time 和 online_time：两个都认得出 %d 件（相同 %d、first 更早 %d、first 更晚 %d）；只有 online_time 认得出 %d 件；"+
		"只有 first_online_time 认得出 %d 件；两个都没有（缺、null 或认不出）%d 件。", same+earlier+later, same, earlier, later, onlyOnline, onlyFirst, neither))
}

// ───── 第二节：作品详情（R1）─────

// worksDetailValueKeys 是第二节逐件写出类型和取值的键。
var worksDetailValueKeys = []string{"tags", "tag", "label_type_list", "mc_version", "mod_version", "price_type", "price", "price_rank", "item_version",
	"pri_type", "sub_type", "mod_second_type", "charge_type", "sync_pc_flag", "relate_item_id", "intercept_fields", "change_log", "ori_weak_offline",
	"weak_offline"}

// worksSample 是第二节的一件样本。
type worksSample struct {
	worksItem
	pos     int // 在这一段列表里的位置
	reasons []string
	obj     map[string]json.RawMessage
	wrap    string
	err     string
}

// pickSamples 挑第二节的样本：指定了作品就是指定的；不然每段每种 status 各 1 件（列表里先出现的），再加从未上架的、同步出来的
// 电脑版、独立的电脑版各 1 件（挑到的样本里已经有这样的就不另加），最多 maxDetails 件。
func (r *worksRun) pickSamples() []*worksSample {
	var out []*worksSample
	index := map[string]*worksSample{}
	add := func(p netease.Platform, pos int, row map[string]json.RawMessage, reason string) {
		id := orderID(row["item_id"])
		if !isDigits(id) {
			return
		}
		key := string(p) + "/" + id
		if s := index[key]; s != nil {
			s.reasons = append(s.reasons, reason)
			return
		}
		if len(out) >= r.opt.maxDetails {
			return
		}
		s := &worksSample{worksItem: worksItem{platform: p, id: id, row: row}, pos: pos, reasons: []string{reason}}
		out = append(out, s)
		index[key] = s
	}
	if len(r.opt.ids) > 0 {
		for _, id := range r.opt.ids {
			for _, p := range worksSegments {
				if list := r.lists[p]; list != nil {
					for i, row := range list.Rows {
						if orderID(row["item_id"]) == id {
							add(p, i, row, "指定的")
						}
					}
				}
			}
		}
	} else {
		covered := func(match func(netease.Platform, map[string]json.RawMessage) bool) bool {
			for _, s := range out {
				if match(s.platform, s.row) {
					return true
				}
			}
			return false
		}
		category := func(reason string, match func(netease.Platform, map[string]json.RawMessage) bool) {
			if covered(match) {
				for _, s := range out {
					if match(s.platform, s.row) {
						s.reasons = append(s.reasons, reason)
						return
					}
				}
			}
			for _, p := range worksSegments {
				if list := r.lists[p]; list != nil {
					for i, row := range list.Rows {
						if match(p, row) {
							add(p, i, row, reason)
							return
						}
					}
				}
			}
		}
		for _, p := range worksSegments {
			list := r.lists[p]
			if list == nil {
				continue
			}
			seen := map[string]bool{}
			for i, row := range list.Rows {
				st := r.cellText(row, "status")
				if !seen[st] {
					seen[st] = true
					add(p, i, row, "status "+st+" 的第一件")
				}
			}
		}
		category("从未上架", func(_ netease.Platform, row map[string]json.RawMessage) bool {
			return r.cellText(row, "item_real_status") == "99"
		})
		category("同步出来的电脑版", func(p netease.Platform, row map[string]json.RawMessage) bool {
			return p == netease.PlatformPC && r.cellText(row, "sync_pc_flag") == "true"
		})
		category("独立的电脑版", func(p netease.Platform, row map[string]json.RawMessage) bool {
			return p == netease.PlatformPC && r.cellText(row, "sync_pc_flag") != "true"
		})
	}
	slices.SortStableFunc(out, func(a, b *worksSample) int {
		return cmp.Or(cmp.Compare(slices.Index(worksSegments, a.platform), slices.Index(worksSegments, b.platform)), cmp.Compare(a.pos, b.pos))
	})
	return out
}

func (r *worksRun) detailSamples(ctx context.Context, w *textWriter) {
	w.line(0, "二、作品详情（R1；GET items/categories/{段}/{作品ID}）")
	samples := r.pickSamples()
	if len(samples) == 0 {
		w.line(1, "没有可查的作品。")
		return
	}
	if len(r.opt.ids) > 0 {
		w.line(1, fmt.Sprintf("样本：指定的作品在两个段列表里的 %d 行（最多 %d 件，--works-max 可调）。", len(samples), r.opt.maxDetails))
	} else {
		w.line(1, fmt.Sprintf("样本：每段每种 status 各 1 件，加从未上架的、同步出来的电脑版、独立的电脑版各 1 件，一共 %d 件（最多 %d 件，--works-max 可调）。",
			len(samples), r.opt.maxDetails))
	}
	r.showSamples(ctx, w, samples)
}

// showSamples 取样本的详情并按段写出来。
func (r *worksRun) showSamples(ctx context.Context, w *textWriter, samples []*worksSample) {
	for _, s := range samples {
		data, err := r.detail(ctx, s.platform, s.id)
		if err != nil {
			s.err = r.errText(err)
			continue
		}
		obj, wrap, ok := detailObject(data)
		if !ok {
			s.err = "data 不是对象（" + jsonType(data) + "）"
			continue
		}
		s.obj, s.wrap = obj, wrap
	}
	for _, p := range worksSegments {
		var seg []*worksSample
		for _, s := range samples {
			if s.platform == p {
				seg = append(seg, s)
			}
		}
		if len(seg) == 0 {
			continue
		}
		r.segmentDetails(w, p, seg)
	}
}

func (r *worksRun) segmentDetails(w *textWriter, p netease.Platform, seg []*worksSample) {
	w.line(1, fmt.Sprintf("%s（样本 %d 件）：", platformText(p), len(seg)))
	// 这一段拿到了详情的样本：都有的键、出现过的键。
	var got []*worksSample
	for _, s := range seg {
		if s.obj != nil {
			got = append(got, s)
		}
	}
	union := map[string]bool{}
	common := map[string]int{}
	types := map[string]map[string]bool{}
	for _, s := range got {
		for k, v := range s.obj {
			union[k] = true
			common[k]++
			if types[k] == nil {
				types[k] = map[string]bool{}
			}
			types[k][jsonType(v)] = true
		}
	}
	r.detailKeys[p] = union
	var shared []string
	for _, k := range sortedKeys(union) {
		if common[k] == len(got) {
			t := sortedKeys(types[k])
			if len(t) == 1 {
				shared = append(shared, k+"（"+t[0]+"）")
			} else {
				shared = append(shared, k+"（"+strings.Join(t, "/")+"）")
			}
		}
	}
	if len(got) > 0 {
		w.line(2, fmt.Sprintf("这一段样本都有的顶层键（%d 个；类型不一的用 / 分开）：%s", len(shared), strings.Join(shared, "、")))
	}
	for i, s := range seg {
		w.line(2, fmt.Sprintf("%d. 作品 %s（列表里 status %s、item_real_status %s、sync_pc_flag %s；挑它：%s）", i+1, maskID(s.id),
			r.cellText(s.row, "status"), r.cellText(s.row, "item_real_status"), r.cellText(s.row, "sync_pc_flag"), strings.Join(s.reasons, "、")))
		if s.obj == nil {
			w.line(3, "详情没拿到："+s.err+"。")
			continue
		}
		r.sampleDetail(w, s, union, common, len(got))
	}
}

func (r *worksRun) sampleDetail(w *textWriter, s *worksSample, union map[string]bool, common map[string]int, n int) {
	if s.wrap != "" {
		w.line(3, "data 里又包了一层 "+s.wrap+"，下面说的是里面那层。")
	}
	var extra, missing []string
	for _, k := range sortedKeys(union) {
		v, has := s.obj[k]
		switch {
		case has && common[k] < n:
			extra = append(extra, k+"（"+jsonType(v)+"）")
		case !has:
			missing = append(missing, k)
		}
	}
	if n > 1 {
		w.line(3, fmt.Sprintf("顶层键 %d 个；别的样本不全有、这件有的：%s；同段别的样本有、这件没有的：%s", len(s.obj), listOr(extra), listOr(missing)))
	} else {
		w.line(3, fmt.Sprintf("顶层键 %d 个（这一段只有这一件，见上）", len(s.obj)))
	}
	var times []string
	for _, k := range sortedKeys(keysOf(s.obj)) {
		if !worksTimeKey.MatchString(k) {
			continue
		}
		v := s.obj[k]
		switch jsonType(v) {
		case "字符串":
			var str string
			_ = json.Unmarshal(v, &str)
			if str == "" {
				times = append(times, k+" 空串")
			} else {
				times = append(times, k+" "+timeShape(str))
			}
		default:
			times = append(times, k+" "+jsonType(v))
		}
	}
	w.line(3, "时间字段的写法（数字换成 #）："+listOr(times))
	var absent []string
	for _, k := range []string{"res", "channel", "video_info_list"} {
		if _, has := s.obj[k]; !has {
			absent = append(absent, k)
			continue
		}
		w.line(3, k+"："+r.arrayInfo(s.obj, k))
	}
	for _, k := range worksDetailValueKeys {
		if _, has := s.obj[k]; !has {
			absent = append(absent, k)
			continue
		}
		w.line(3, k+"："+r.detailValue(s.obj, k))
	}
	if len(absent) > 0 {
		w.line(3, "没有这个字段的："+strings.Join(absent, "、"))
	}
	var both, diff []string
	for _, k := range sortedKeys(keysOf(s.obj)) {
		if lv, ok := s.row[k]; ok {
			both = append(both, k)
			if canonical(lv) != canonical(s.obj[k]) {
				diff = append(diff, k)
			}
		}
	}
	if len(diff) == 0 {
		w.line(3, fmt.Sprintf("和列表里同名的字段（%d 个）都一样。", len(both)))
	} else {
		w.line(3, fmt.Sprintf("和列表里同名的字段（%d 个）不一样的：%s", len(both), strings.Join(diff, "、")))
	}
	if s.platform == netease.PlatformPE {
		r.formFields(w, s.obj)
	}
}

// arrayInfo 写 res、channel、video_info_list 这类数组：几个元素、元素的键、地址的主机（只写主机），res_url 是不是占位串。
func (r *worksRun) arrayInfo(obj map[string]json.RawMessage, k string) string {
	raw, ok := obj[k]
	if !ok {
		return "没有这个字段"
	}
	if jsonType(raw) != "数组" {
		return r.shapeOf(raw)
	}
	var list []json.RawMessage
	_ = json.Unmarshal(raw, &list)
	keys := map[string]bool{}
	hosts := map[string]map[string]int{}
	placeholder, real, notObj := 0, 0, 0
	for _, e := range list {
		var o map[string]json.RawMessage
		if jsonType(e) != "对象" || json.Unmarshal(e, &o) != nil {
			notObj++
			continue
		}
		for ek, ev := range o {
			keys[ek] = true
			for _, h := range urlHosts(ev) {
				if hosts[ek] == nil {
					hosts[ek] = map[string]int{}
				}
				hosts[ek][r.red.show(h)]++
			}
		}
		if v, has := o["res_url"]; has {
			var str string
			if json.Unmarshal(v, &str) == nil && str == "res_url" {
				placeholder++
			} else {
				real++
			}
		}
	}
	s := fmt.Sprintf("数组 %d 个", len(list))
	if len(keys) > 0 {
		s += "；元素的键：" + strings.Join(sortedKeys(keys), "、")
	}
	if notObj > 0 {
		s += fmt.Sprintf("；不是对象的元素 %d 个", notObj)
	}
	if placeholder+real > 0 {
		s += fmt.Sprintf("；res_url 是占位串 \"res_url\" 的 %d 个、别的 %d 个", placeholder, real)
	}
	for _, hk := range sortedKeys(keysOfHosts(hosts)) {
		s += "；" + hk + " 的主机：" + countsText(hosts[hk], 4)
	}
	return s
}

func keysOfHosts(m map[string]map[string]int) map[string]bool {
	out := map[string]bool{}
	for k := range m {
		out[k] = true
	}
	return out
}

// urlHosts 取一个取值里的地址的主机：字符串是 http(s) 地址时取它的主机，对象时看它的 url 键。
func urlHosts(raw json.RawMessage) []string {
	switch jsonType(raw) {
	case "字符串":
		var s string
		_ = json.Unmarshal(raw, &s)
		if h := hostOf(s); h != "" {
			return []string{h}
		}
	case "对象":
		var o map[string]json.RawMessage
		if json.Unmarshal(raw, &o) == nil {
			if v, ok := o["url"]; ok && jsonType(v) == "字符串" {
				return urlHosts(v)
			}
		}
	}
	return nil
}

// hostOf 是 http(s) 地址的主机；不是地址时空串。
func hostOf(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return u.Host
}

// detailValue 写第二节逐件列的一个键：枚举、数字、真假照写；自由文本、名称、地址只写类型和长度；relate_item_id 只写有没有。
func (r *worksRun) detailValue(obj map[string]json.RawMessage, k string) string {
	raw, ok := obj[k]
	if !ok {
		return "没有这个字段"
	}
	switch k {
	case "relate_item_id":
		switch jsonType(raw) {
		case "字符串":
			var s string
			_ = json.Unmarshal(raw, &s)
			if strings.TrimSpace(s) == "" {
				return "空串"
			}
			return "有（字符串）"
		case "数字":
			return "有（数字）"
		}
		return jsonType(raw)
	case "change_log":
		if jsonType(raw) == "数组" {
			var list []json.RawMessage
			_ = json.Unmarshal(raw, &list)
			keys := map[string]bool{}
			for _, e := range list {
				var o map[string]json.RawMessage
				if json.Unmarshal(e, &o) == nil {
					for ek := range o {
						keys[ek] = true
					}
				}
			}
			s := fmt.Sprintf("数组 %d 条", len(list))
			if len(keys) > 0 {
				s += "；元素的键：" + strings.Join(sortedKeys(keys), "、")
			}
			return s
		}
	}
	return r.shapeOf(raw)
}

// shapeOf 写一个不公开的取值：数字、真假、null 照写；字符串是版本号、代号这样的短串时照写，别的只写长度；数组写几个、元素
// 是什么（短的标量元素照写）；对象写键。
func (r *worksRun) shapeOf(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	switch jsonType(raw) {
	case "null", "真假":
		return string(raw)
	case "数字":
		if len(raw) > 20 {
			return fmt.Sprintf("数字（%d 位）", len(raw))
		}
		return r.red.show(string(raw))
	case "字符串":
		return r.shortString(raw)
	case "数组":
		var list []json.RawMessage
		_ = json.Unmarshal(raw, &list)
		if len(list) == 0 {
			return "数组（0 个）"
		}
		kinds := map[string]bool{}
		keys := map[string]bool{}
		var values []string
		for _, e := range list {
			kinds[jsonType(e)] = true
			switch jsonType(e) {
			case "对象":
				var o map[string]json.RawMessage
				if json.Unmarshal(e, &o) == nil {
					for k := range o {
						keys[k] = true
					}
				}
			case "数组":
			default:
				values = append(values, r.shapeOf(e))
			}
		}
		s := fmt.Sprintf("数组（%d 个，%s）", len(list), strings.Join(sortedKeys(kinds), "、"))
		if len(keys) > 0 {
			s += "；元素的键：" + strings.Join(sortedKeys(keys), "、")
		}
		if len(values) == len(list) && len(values) <= 12 {
			s += "：[" + strings.Join(values, ", ") + "]"
		}
		return s
	case "对象":
		var o map[string]json.RawMessage
		_ = json.Unmarshal(raw, &o)
		keys := sortedKeys(keysOf(o))
		if len(keys) > 30 {
			return fmt.Sprintf("对象（%d 个键）", len(keys))
		}
		return "对象，键：" + listOr(keys)
	}
	return jsonType(raw)
}

// shortString 写一个字符串：空串、短的代号或版本号照写（加引号），别的只写长度。
func (r *worksRun) shortString(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	switch {
	case s == "":
		return "空串"
	case utf8.RuneCountInString(s) <= 32 && worksSafeText.MatchString(s) && !idLike(s) && !longDigits.MatchString(s):
		return `"` + r.red.show(s) + `"`
	}
	return fmt.Sprintf("字符串（%d 字）", utf8.RuneCountInString(s))
}

// ───── 第三节：表单配置（R4）─────

// worksConstKeys 是第三节照写原值的 mc_consts 键（公开配置）。
var worksConstKeys = []string{"pri_type", "sub_type", "mod_second_type", "channel", "special_channel", "price_type", "item_tag_limit", "label_type",
	"mod_version", "mc_version", "available_scope", "charge_type", "tag"}

func (r *worksRun) mcConsts(ctx context.Context, w *textWriter) {
	w.line(0, "三、表单配置（R4；GET items/mc_consts，再试一次带尾斜杠的 items/mc_consts/；网易给所有开发者的公开配置，照写）")
	fmt.Fprintln(r.a.stderr, "  读取表单配置……")
	var a json.RawMessage
	errA := errors.New("这次没试（--works-form 只读带尾斜杠的）")
	if !r.opt.form {
		a, errA = r.c.McConstsRaw(ctx, r.s, false)
	}
	b, errB := r.c.McConstsRaw(ctx, r.s, true)
	result := func(err error) string {
		if err == nil {
			return "成功"
		}
		return "没成功（" + r.errText(err) + "）"
	}
	head := "不带尾斜杠：" + result(errA) + "；带尾斜杠：" + result(errB)
	if r.opt.form {
		head = "带尾斜杠：" + result(errB)
	}
	if errA == nil && errB == nil {
		if canonical(a) == canonical(b) {
			head += "；两种给的 data 一样"
		} else {
			head += "；两种给的 data 不一样（下面用不带尾斜杠的）"
		}
	}
	w.line(1, head+"。")
	data := a
	if errA != nil {
		data = b
	}
	if errA != nil && errB != nil {
		w.line(1, "两种写法都没拿到，这一节没法看。")
		return
	}
	obj, ok := jsonObject(data)
	if !ok {
		w.line(1, "data 不是对象（"+jsonType(data)+"）。")
		return
	}
	r.consts = obj
	w.line(1, fmt.Sprintf("顶层键（%d 个）：%s", len(obj), strings.Join(sortedKeys(keysOf(obj)), "、")))
	for _, k := range worksConstKeys {
		if raw, has := obj[k]; has {
			dumpPublic(w, 1, k, raw, 0, 0)
		} else {
			w.line(1, k+"：没有这个键")
		}
	}
	var others []string
	for _, k := range sortedKeys(keysOf(obj)) {
		if !slices.Contains(worksConstKeys, k) {
			others = append(others, k+"（"+jsonType(obj[k])+"）")
		}
	}
	w.line(1, "别的顶层键（只写键名和类型）："+listOr(others))
	r.fpTypes = collectStrings(data, "fp_type")
	w.line(1, "出现过的全部 fp_type："+listOr(r.fpTypes))
}

// dumpPublic 照写一段公开配置：短的写成一行 JSON；长的对象逐个键往下写，长的对象数组一个元素一行。limit 大于 0 时超过
// limit 个字的字符串换成"…（N 字）"、太长的行截断、数组最多写 80 项；limit 不大于 0 时完整写，值是一段 JSON（对象或数组）
// 的字符串另外解开、按结构再写一遍。
func dumpPublic(w *textWriter, indent int, name string, raw json.RawMessage, limit, depth int) {
	one := compactPublic(raw, limit)
	cut := func(s string, n int) string {
		if limit <= 0 {
			return s
		}
		return truncateRunes(s, n)
	}
	if inner, ok := embeddedJSON(raw); ok && limit <= 0 {
		w.line(indent, name+"："+one)
		dumpPublic(w, indent+1, name+"（这段字符串是 JSON，解开）", inner, limit, 0) // 解开的按结构从头展开
		return
	}
	if utf8.RuneCountInString(one) <= 160 || depth >= 3 {
		w.line(indent, name+"："+cut(one, 1200))
		return
	}
	switch jsonType(raw) {
	case "对象":
		var o map[string]json.RawMessage
		_ = json.Unmarshal(raw, &o)
		w.line(indent, fmt.Sprintf("%s：对象，%d 个键", name, len(o)))
		for _, k := range sortedKeys(keysOf(o)) {
			dumpPublic(w, indent+1, k, o[k], limit, depth+1)
		}
	case "数组":
		var list []json.RawMessage
		_ = json.Unmarshal(raw, &list)
		w.line(indent, fmt.Sprintf("%s：数组 %d 项", name, len(list)))
		for i, e := range list {
			if i == 80 && limit > 0 {
				w.line(indent+1, fmt.Sprintf("……另有 %d 项", len(list)-80))
				break
			}
			w.line(indent+1, cut(compactPublic(e, limit), 600))
		}
	default:
		w.line(indent, name+"："+cut(one, 1200))
	}
}

// embeddedJSON：raw 是一个字符串、内容是一段 JSON 对象或数组时，返回解开的那段。
func embeddedJSON(raw json.RawMessage) (json.RawMessage, bool) {
	if jsonType(raw) != "字符串" {
		return nil, false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return nil, false
	}
	s = strings.TrimSpace(s)
	if s == "" || (s[0] != '{' && s[0] != '[') || !json.Valid([]byte(s)) {
		return nil, false
	}
	return json.RawMessage(s), true
}

// compactPublic 把一段 JSON 写成一行（键按名字排），超过 limit 个字的字符串换成"…（N 字）"。
func compactPublic(raw json.RawMessage, limit int) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return canonical(raw)
	}
	var shorten func(any) any
	shorten = func(v any) any {
		switch t := v.(type) {
		case string:
			if n := utf8.RuneCountInString(t); limit > 0 && n > limit {
				return fmt.Sprintf("…（%d 字）", n)
			}
		case []any:
			for i := range t {
				t[i] = shorten(t[i])
			}
		case map[string]any:
			for k := range t {
				t[k] = shorten(t[k])
			}
		}
		return v
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(shorten(v)) != nil {
		return canonical(raw)
	}
	return strings.TrimSpace(b.String())
}

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + fmt.Sprintf("…（共 %d 字）", len(r))
	}
	return s
}

// collectStrings 收集一段 JSON 里所有叫 key 的键的取值（字符串、数字），去重、按名字排。
func collectStrings(raw json.RawMessage, key string) []string {
	seen := map[string]bool{}
	var walk func(json.RawMessage, int)
	walk = func(raw json.RawMessage, depth int) {
		if depth > 10 {
			return
		}
		switch jsonType(raw) {
		case "对象":
			var o map[string]json.RawMessage
			if json.Unmarshal(raw, &o) != nil {
				return
			}
			for k, v := range o {
				if k == key {
					switch jsonType(v) {
					case "字符串":
						var s string
						_ = json.Unmarshal(v, &s)
						if s != "" {
							seen[s] = true
						}
					case "数字":
						seen[string(v)] = true
					}
				}
				walk(v, depth+1)
			}
		case "数组":
			var list []json.RawMessage
			if json.Unmarshal(raw, &list) == nil {
				for _, v := range list {
					walk(v, depth+1)
				}
			}
		}
	}
	walk(raw, 0)
	return sortedKeys(seen)
}

// ───── 第四节：设置（R5）─────

var worksSettingNames = []string{"item_price_setting", "async_wait_queue_setting"}

func (r *worksRun) settingsSection(ctx context.Context, w *textWriter) {
	w.line(0, "四、设置（R5；GET setting/common/?name=…；公开配置，照写）")
	for _, name := range worksSettingNames {
		fmt.Fprintf(r.a.stderr, "  读取设置 %s……\n", name)
		data, err := r.c.SettingRaw(ctx, r.s, name)
		if err != nil {
			w.line(1, name+"：没拿到（"+r.errText(err)+"）。")
			continue
		}
		r.settings[name] = data
		if o, ok := jsonObject(data); ok {
			var top []string
			for _, k := range sortedKeys(keysOf(o)) {
				top = append(top, k+"（"+jsonType(o[k])+"）")
			}
			w.line(1, fmt.Sprintf("%s：对象，键 %d 个：%s", name, len(top), listOr(top)))
			for _, k := range sortedKeys(keysOf(o)) {
				dumpPublic(w, 2, k, o[k], 0, 1)
			}
			continue
		}
		dumpPublic(w, 1, name, data, 0, 0)
	}
}

// ───── 第五节：账号的权限字段（R6）─────

var worksPermKeys = []string{"prerequisite_switch", "use_price_rank", "can_office_channel", "can_set_conflict_notify", "remain_urgent_count",
	"exempt_review_weak_offline_remain"}

func (r *worksRun) account(ctx context.Context, w *textWriter) {
	w.line(0, "五、账号的权限字段（R6；GET users/me）")
	fmt.Fprintln(r.a.stderr, "  读取账号信息……")
	data, err := r.c.UserInfoRaw(ctx, r.s)
	if err != nil {
		w.line(1, "没拿到："+r.errText(err)+"。")
		return
	}
	r.red.walk(data, "", 0)
	obj, ok := jsonObject(data)
	if !ok {
		w.line(1, "data 不是对象（"+jsonType(data)+"）。")
		return
	}
	r.me = obj
	for _, k := range worksPermKeys {
		raw, has := obj[k]
		switch {
		case !has:
			w.line(1, k+"：没有这个字段")
		case jsonType(raw) == "真假" || jsonType(raw) == "数字" || jsonType(raw) == "null":
			w.line(1, fmt.Sprintf("%s：%s %s", k, jsonType(raw), r.red.show(string(bytes.TrimSpace(raw)))))
		case jsonType(raw) == "字符串":
			w.line(1, fmt.Sprintf("%s：字符串（%d 字）", k, valueLen(raw)))
		default:
			w.line(1, k+"："+jsonType(raw))
		}
	}
	var others []string
	for _, k := range sortedKeys(keysOf(obj)) {
		if !slices.Contains(worksPermKeys, k) {
			others = append(others, k+"（"+jsonType(obj[k])+"）")
		}
	}
	w.line(1, fmt.Sprintf("别的键（只写键名和类型，%d 个）：%s", len(others), listOr(others)))
}

// ───── 第六节：标签（R8）─────

func (r *worksRun) itemTags(ctx context.Context, w *textWriter) {
	w.line(0, "六、标签（R8；GET item-tag/；网易给的默认标签表，公开配置，照写）")
	fmt.Fprintln(r.a.stderr, "  读取标签……")
	data, err := r.c.ItemTagRaw(ctx, r.s)
	if err != nil {
		w.line(1, "没拿到："+r.errText(err)+"。")
		return
	}
	obj, ok := jsonObject(data)
	if !ok {
		w.line(1, "data 是"+jsonType(data)+"：")
		dumpPublic(w, 2, "data", data, 0, 0)
		return
	}
	var top []string
	for _, k := range sortedKeys(keysOf(obj)) {
		top = append(top, k+"（"+jsonType(obj[k])+"）")
	}
	w.line(1, "data 是对象，键："+listOr(top))
	raw, has := obj["tag_list"]
	if !has {
		w.line(1, "tag_list：没有这个键")
		return
	}
	w.line(1, "tag_list："+elementsShape(raw))
	dumpPublic(w, 2, "tag_list", raw, 0, 0)
}

// elementsShape 写一个数组的形状：几条、元素的类型、对象元素的键和各键的类型。
func elementsShape(raw json.RawMessage) string {
	if jsonType(raw) != "数组" {
		return jsonType(raw)
	}
	var list []json.RawMessage
	_ = json.Unmarshal(raw, &list)
	kinds := map[string]bool{}
	keys := map[string]map[string]bool{}
	for _, e := range list {
		kinds[jsonType(e)] = true
		var o map[string]json.RawMessage
		if jsonType(e) == "对象" && json.Unmarshal(e, &o) == nil {
			for k, v := range o {
				if keys[k] == nil {
					keys[k] = map[string]bool{}
				}
				keys[k][jsonType(v)] = true
			}
		}
	}
	s := fmt.Sprintf("%d 条", len(list))
	if len(kinds) > 0 {
		s += "，元素是" + strings.Join(sortedKeys(kinds), "、")
	}
	if len(keys) > 0 {
		var parts []string
		for _, k := range sortedKeys(keysOfSets(keys)) {
			parts = append(parts, k+"（"+strings.Join(sortedKeys(keys[k]), "/")+"）")
		}
		s += "；元素的键：" + strings.Join(parts, "、")
	}
	return s
}

func keysOfSets(m map[string]map[string]bool) map[string]bool {
	out := map[string]bool{}
	for k := range m {
		out[k] = true
	}
	return out
}

// ───── 第七节：电脑版的审核反馈（R10）─────

func (r *worksRun) pcFeedback(ctx context.Context, w *textWriter) {
	w.line(0, "七、电脑版的审核反馈（R10；GET items/categories/comp/{作品ID}/feedback；只写形状）")
	list := r.lists[netease.PlatformPC]
	if list == nil {
		w.line(1, "电脑版的列表没拿到，这一节没法看。")
		return
	}
	var rejected []map[string]json.RawMessage
	for _, row := range list.Rows {
		if r.cellText(row, "status") == netease.ItemStatusReject && isDigits(orderID(row["item_id"])) {
			rejected = append(rejected, row)
		}
	}
	if len(rejected) == 0 {
		w.line(1, "没有被驳回的电脑版作品。")
		return
	}
	id := orderID(rejected[0]["item_id"])
	data, err := r.feedbackRaw(ctx, netease.PlatformPC, id)
	if err != nil {
		w.line(1, fmt.Sprintf("被驳回的电脑版作品 %d 件，取第 1 件（作品 %s）的反馈：没拿到（%s）。", len(rejected), maskID(id), r.errText(err)))
		return
	}
	entries, shape, ok := feedbackShape(data)
	if !ok {
		w.line(1, fmt.Sprintf("被驳回的电脑版作品 %d 件，取第 1 件（作品 %s）的反馈：%s，认不出是哪种写法。", len(rejected), maskID(id), shape))
		return
	}
	w.line(1, fmt.Sprintf("被驳回的电脑版作品 %d 件，取第 1 件（作品 %s）的反馈：%s，%d 条。", len(rejected), maskID(id), shape, len(entries)))
	for i, e := range entries {
		var o map[string]json.RawMessage
		if jsonType(e) != "对象" || json.Unmarshal(e, &o) != nil {
			w.line(2, fmt.Sprintf("第 %d 条：%s", i+1, jsonType(e)))
			continue
		}
		var parts []string
		for _, k := range sortedKeys(keysOf(o)) {
			if jsonType(o[k]) == "字符串" {
				parts = append(parts, fmt.Sprintf("%s（字符串，%d 字）", k, valueLen(o[k])))
			} else {
				parts = append(parts, k+"（"+jsonType(o[k])+"）")
			}
		}
		w.line(2, fmt.Sprintf("第 %d 条：%s", i+1, listOr(parts)))
	}
}

// ───── 第八节：上传凭证（R7）─────

// tokenFinding 是一次要凭证的结果（给结论用）。
type tokenFinding struct {
	fileType string
	secure   bool
	ok       bool // 拿到了凭证
	policy   bool // 以 "Policy " 开头
	host     string
}

var worksTokenTimeKey = regexp.MustCompile(`(?i)((^|_)(time|date|timestamp)($|_)|_at$|expire|deadline|ttl)`)

func (r *worksRun) fileTokens(ctx context.Context, w *textWriter) {
	w.line(0, "八、上传凭证（R7；GET filepicker/file_token；加了 --file-token 才做）")
	if !r.opt.fileToken {
		w.line(1, "没加 --file-token，这一节没做（一个凭证都没要）。")
		return
	}
	types := []string{"image", "video", "zip_package"}
	extra := 0
	for _, t := range r.fpTypes {
		if extra == 3 {
			break
		}
		if !slices.Contains(types, t) && regexp.MustCompile(`^[a-z0-9_]{1,32}$`).MatchString(t) {
			types = append(types, t)
			extra++
		}
	}
	w.line(1, "这一步让网易签发上传凭证，不传文件、不改任何作品。file_type 取 "+strings.Join(types, "、")+"（后面几个来自第三节的 fp_type），secure 各取 true、false；"+
		"凭证全文和签名不写。")
	for _, t := range types {
		for _, secure := range []bool{true, false} {
			fmt.Fprintf(r.a.stderr, "  要上传凭证 file_type=%s secure=%t……\n", t, secure)
			label := fmt.Sprintf("file_type=%s、secure=%t", t, secure)
			data, err := r.c.FileTokenRaw(ctx, r.s, t, secure)
			if err != nil {
				w.line(1, label+"：没拿到（"+r.errText(err)+"）。")
				r.tokens = append(r.tokens, tokenFinding{fileType: t, secure: secure})
				continue
			}
			r.tokenText(w, label, t, secure, data)
		}
	}
}

func (r *worksRun) tokenText(w *textWriter, label, fileType string, secure bool, data json.RawMessage) {
	f := tokenFinding{fileType: fileType, secure: secure}
	defer func() { r.tokens = append(r.tokens, f) }()
	var token, shape string
	switch jsonType(data) {
	case "字符串":
		_ = json.Unmarshal(data, &token)
		shape = "data 是字符串"
	case "对象":
		o, _ := jsonObject(data)
		var top []string
		for _, k := range sortedKeys(keysOf(o)) {
			top = append(top, k+"（"+jsonType(o[k])+"）")
			if jsonType(o[k]) == "字符串" {
				var s string
				_ = json.Unmarshal(o[k], &s)
				r.red.secret(s)
			}
		}
		shape = "data 是对象，键：" + listOr(top)
		if v, ok := o["token"]; ok && jsonType(v) == "字符串" {
			_ = json.Unmarshal(v, &token)
		}
	default:
		shape = "data 是" + jsonType(data)
	}
	r.red.secret(token)
	if token == "" {
		w.line(1, label+"："+shape+"；没找到凭证。")
		return
	}
	f.ok = true
	parts := []string{shape}
	rest, policy := strings.CutPrefix(token, "Policy ")
	f.policy = policy
	if policy {
		parts = append(parts, `以 "Policy " 开头`)
	} else {
		parts = append(parts, `不以 "Policy " 开头`)
	}
	i := strings.LastIndex(rest, ":")
	if i < 0 {
		w.line(1, label+"："+strings.Join(append(parts, "没有冒号，分不出签名和内容"), "；")+"。")
		return
	}
	sig, b64 := rest[:i], rest[i+1:]
	r.red.secret(sig)
	r.red.secret(b64)
	parts = append(parts, fmt.Sprintf("冒号前的签名 %d 个字符", len(sig)))
	dec, how := decodeBase64(b64)
	switch {
	case dec == nil:
		parts = append(parts, "冒号后那段解不开 base64")
	case jsonType(dec) != "对象" || !json.Valid(dec):
		parts = append(parts, "冒号后那段 base64（"+how+"）解得开，但不是 JSON 对象")
	default:
		r.red.walk(dec, "", 0)
		o, _ := jsonObject(dec)
		var keys []string
		for _, k := range sortedKeys(keysOf(o)) {
			keys = append(keys, k+"（"+jsonType(o[k])+"）")
		}
		parts = append(parts, "冒号后那段 base64（"+how+"）解得开、是 JSON，键："+listOr(keys))
		if v, ok := o["url"]; ok && jsonType(v) == "字符串" {
			var s string
			_ = json.Unmarshal(v, &s)
			if u, err := url.Parse(s); err == nil && u.Host != "" {
				f.host = r.red.show(u.Host)
				parts = append(parts, "url 的主机 "+f.host+"、路径 "+r.red.show(u.Path))
			} else {
				parts = append(parts, "url 认不出是地址")
			}
		}
		var times []string
		for _, k := range sortedKeys(keysOf(o)) {
			if worksTokenTimeKey.MatchString(k) {
				times = append(times, k+" "+r.timeText(o[k]))
			}
		}
		if len(times) > 0 {
			parts = append(parts, "像时间或有效期的键："+strings.Join(times, "、"))
		}
		// 大小与类型的限制：不是秘密，照写（uid、url 的查询串、签名照旧不写）。
		var limits []string
		for _, k := range worksTokenLimitKeys {
			if v, ok := o[k]; ok {
				limits = append(limits, k+" "+r.publicValue(v))
			}
		}
		if len(limits) > 0 {
			parts = append(parts, "限制："+strings.Join(limits, "、"))
		}
	}
	w.line(1, label+"："+strings.Join(parts, "；")+"。")
}

// worksTokenLimitKeys 是上传凭证那段 JSON 里照写取值的键：大小、类型、个数的限制和上传的方式。
var worksTokenLimitKeys = []string{"fsizeLimit", "mimeLimit", "uploadLimit", "method", "https", "rmMeta"}

// publicValue 照写一个不是秘密的取值（一行 JSON，长的截断），里面的文字和数字都放行（复查时不当原文换掉）。
func (r *worksRun) publicValue(raw json.RawMessage) string {
	var show func(json.RawMessage, int)
	show = func(raw json.RawMessage, depth int) {
		if depth > 6 {
			return
		}
		switch jsonType(raw) {
		case "字符串":
			var s string
			if json.Unmarshal(raw, &s) == nil {
				r.red.show(s)
			}
		case "数字":
			r.red.show(string(bytes.TrimSpace(raw)))
		case "数组":
			var list []json.RawMessage
			if json.Unmarshal(raw, &list) == nil {
				for _, v := range list {
					show(v, depth+1)
				}
			}
		case "对象":
			var o map[string]json.RawMessage
			if json.Unmarshal(raw, &o) == nil {
				for _, v := range o {
					show(v, depth+1)
				}
			}
		}
	}
	show(raw, 0)
	return truncateRunes(compactPublic(raw, 200), 400)
}

// tokenTypes 是 --file-token-only 时读一次表单配置（带尾斜杠的写法），只取资源包的 fp_type 给第八节用。
func (r *worksRun) tokenTypes(ctx context.Context, w *textWriter) {
	fmt.Fprintln(r.a.stderr, "  读取表单配置……")
	data, err := r.c.McConstsRaw(ctx, r.s, true)
	if err != nil {
		w.line(0, "表单配置没拿到（"+r.errText(err)+"），第八节只要 image、video、zip_package 三种的凭证。")
		return
	}
	r.fpTypes = collectStrings(data, "fp_type")
	w.line(0, "表单配置里出现过的 fp_type："+listOr(r.fpTypes)+"。")
}

// decodeBase64 依次试标准、不补齐、网址安全、网址安全不补齐四种写法；how 是解开的那种。
func decodeBase64(s string) (out []byte, how string) {
	for _, e := range []struct {
		name string
		enc  *base64.Encoding
	}{{"标准写法", base64.StdEncoding}, {"不补齐的写法", base64.RawStdEncoding}, {"网址安全的写法", base64.URLEncoding}, {"网址安全、不补齐的写法", base64.RawURLEncoding}} {
		if b, err := e.enc.DecodeString(strings.TrimSpace(s)); err == nil {
			return bytes.TrimSpace(b), e.name
		}
	}
	return nil, ""
}

// ───── 给二期的结论 ─────

func (r *worksRun) conclusions(w *textWriter) {
	w.line(0, "给二期的结论（能下结论的写一句，不能的写“未定”）")
	w.line(1, "1. 冷却字段："+r.coolConclusion())
	w.line(1, "2. 详情两个段的差别："+r.detailConclusion())
	w.line(1, "3. 资源包的 fp_type："+r.fpConclusion())
	w.line(1, "4. 图位清单："+r.channelConclusion())
	w.line(1, "5. 定价是不是档位制："+r.priceConclusion())
	w.line(1, "6. 上传凭证："+r.tokenConclusion())
}

func (r *worksRun) coolConclusion() string {
	var rules, unclear []string
	have := 0
	for _, p := range worksSegments {
		f := r.cool[p]
		if f == nil || f.have == 0 {
			continue
		}
		have += f.have
		if len(f.rules) > 0 {
			rules = append(rules, platformText(p)+" "+strings.Join(f.rules, "，"))
		} else {
			unclear = append(unclear, platformText(p))
		}
	}
	switch {
	case have == 0:
		return "未定（两个段的列表里都没有认得出时间的 repeat_apply_review_time）。"
	case len(unclear) > 0:
		s := "未定（repeat_apply_review_time 和各个时间的差，" + strings.Join(unclear, "、") + "看不出规律，分布见第一节"
		if len(rules) > 0 {
			s += "；" + strings.Join(rules, "；")
		}
		return s + "）。"
	}
	return "repeat_apply_review_time 和别的时间的差：" + strings.Join(rules, "；") + "（只说明这次的数据对得上，含义仍要真机写一次核实）。"
}

func (r *worksRun) detailConclusion() string {
	pe, pc := r.detailKeys[netease.PlatformPE], r.detailKeys[netease.PlatformPC]
	switch {
	case len(pe) == 0 && len(pc) == 0:
		return "未定（两个段的详情都没拿到）。"
	case len(pe) == 0:
		return "未定（手机版的详情没拿到）。"
	case len(pc) == 0:
		return "未定（电脑版的详情没拿到）。"
	}
	var onlyPE, onlyPC []string
	for _, k := range sortedKeys(pe) {
		if !pc[k] {
			onlyPE = append(onlyPE, k)
		}
	}
	for _, k := range sortedKeys(pc) {
		if !pe[k] {
			onlyPC = append(onlyPC, k)
		}
	}
	return fmt.Sprintf("只在手机版样本里出现的键 %d 个：%s；只在电脑版样本里出现的键 %d 个：%s（按这次的样本，见第二节）。", len(onlyPE), listOr(onlyPE),
		len(onlyPC), listOr(onlyPC))
}

func (r *worksRun) fpConclusion() string {
	if r.consts == nil {
		return "未定（mc_consts 没拿到）。"
	}
	if sub, ok := jsonObject(r.consts["sub_type"]); ok {
		var parts []string
		for _, k := range sortedKeys(keysOf(sub)) {
			if v := collectStrings(sub[k], "fp_type"); len(v) > 0 {
				parts = append(parts, fmt.Sprintf("sub_type.%s 里 %s", k, strings.Join(v, "、")))
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "；") + "。"
		}
	}
	if len(r.fpTypes) > 0 {
		return "mc_consts 里出现过 " + strings.Join(r.fpTypes, "、") + "（sub_type 不是按段分的对象，归不到段上）。"
	}
	return "未定（mc_consts 里没有 fp_type）。"
}

func (r *worksRun) channelConclusion() string {
	if r.consts == nil {
		return "未定（mc_consts 没拿到）。"
	}
	ch, ok := jsonObject(r.consts["channel"])
	if !ok {
		return "未定（mc_consts.channel 不是按段分的对象，见第三节）。"
	}
	var parts []string
	for _, seg := range sortedKeys(keysOf(ch)) {
		if jsonType(ch[seg]) != "数组" {
			parts = append(parts, seg+" 是"+jsonType(ch[seg]))
			continue
		}
		var list []json.RawMessage
		_ = json.Unmarshal(ch[seg], &list)
		var slots []string
		required := 0
		for _, e := range list {
			o, ok := jsonObject(e)
			if !ok {
				continue
			}
			slot := plain(o["id"]) + " " + plain(o["title"]) + " " + plain(o["width"]) + "×" + plain(o["height"])
			if plain(o["required"]) == "true" {
				slot += " 必填"
				required++
			}
			if plain(o["vip_only"]) == "true" {
				slot += " 仅 VIP"
			}
			slots = append(slots, slot)
		}
		parts = append(parts, fmt.Sprintf("%s %d 个（必填 %d 个）：%s", seg, len(list), required, strings.Join(slots, "；")))
	}
	if len(parts) == 0 {
		return "未定（mc_consts.channel 是空的）。"
	}
	return strings.Join(parts, "。") + "。"
}

// plain 是公开配置里一个标量的写法：字符串去掉引号，缺了写 ?。
func plain(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "?"
	}
	if jsonType(raw) == "字符串" {
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	}
	return canonical(raw)
}

func (r *worksRun) priceConclusion() string {
	setting, ok := jsonObject(r.settings["item_price_setting"])
	if !ok {
		return "未定（item_price_setting 没拿到或不是对象）。"
	}
	if inner, ok := jsonObject(setting["setting"]); ok { // 真机：设置在回复的 setting 对象里
		setting = inner
	}
	sw, hasSwitch := setting["new_price_rank_switch"]
	ranks, hasRanks := setting["item_price_rank"]
	use := "users/me 没拿到"
	useOn := false
	if r.me != nil {
		if v, has := r.me["use_price_rank"]; has {
			use = "users/me.use_price_rank=" + canonical(v)
			useOn = plain(v) == "true"
		} else {
			use = "users/me 里没有 use_price_rank"
		}
	}
	facts := []string{}
	switchOn := false
	if hasSwitch {
		facts = append(facts, "new_price_rank_switch="+canonical(sw))
		v := plain(sw)
		switchOn = v != "0" && v != "false" && v != "null" && v != ""
	} else {
		facts = append(facts, "item_price_setting 里没有 new_price_rank_switch")
	}
	rankCount := 0
	if hasRanks {
		parsed := ranks
		if inner, ok := embeddedJSON(ranks); ok { // 真机：一段 JSON 字符串
			parsed = inner
		}
		switch jsonType(parsed) {
		case "数组":
			var list []json.RawMessage
			_ = json.Unmarshal(parsed, &list)
			rankCount = len(list)
		case "对象":
			o, _ := jsonObject(parsed)
			rankCount = len(o)
		}
		facts = append(facts, "item_price_rank="+truncateRunes(compactPublic(ranks, 40), 300))
	} else {
		facts = append(facts, "没有 item_price_rank")
	}
	facts = append(facts, use)
	switch {
	case hasSwitch && switchOn && rankCount > 0:
		return "是档位制（" + strings.Join(facts, "；") + "）。"
	case hasSwitch && !switchOn && !useOn:
		return "看起来不是档位制，按 mc_consts.price_type 的范围定价（" + strings.Join(facts, "；") + "）。"
	}
	return "未定（" + strings.Join(facts, "；") + "）。"
}

func (r *worksRun) tokenConclusion() string {
	if !r.opt.fileToken {
		return "未定（这次没加 --file-token，没要凭证）。"
	}
	got, policy := 0, 0
	hosts := map[bool]map[string]bool{true: {}, false: {}}
	for _, t := range r.tokens {
		if !t.ok {
			continue
		}
		got++
		if t.policy {
			policy++
		}
		if t.host != "" {
			hosts[t.secure][t.host] = true
		}
	}
	if got == 0 {
		return fmt.Sprintf("未定（要了 %d 次，一个凭证也没拿到）。", len(r.tokens))
	}
	return fmt.Sprintf("要了 %d 次，拿到 %d 个，以 Policy 开头的 %d 个；url 的主机：secure=true 时 %s，secure=false 时 %s。", len(r.tokens), got, policy,
		listOr(sortedKeys(hosts[true])), listOr(sortedKeys(hosts[false])))
}

// ───── 公用 ─────

// timeShape 把时间写法里的数字换成 #（看时区、小数位用），最长 40 个字。
func timeShape(s string) string {
	if strings.TrimSpace(s) == "" {
		return "空串"
	}
	out := []rune(strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return '#'
		}
		return r
	}, s))
	if len(out) > 40 {
		return string(out[:40]) + "…"
	}
	return string(out)
}

// parseTimeValue 认一个时间取值：字符串按 shipTime（不带时区的按北京时间），数字按秒或毫秒的时间戳。
func parseTimeValue(raw json.RawMessage) (time.Time, bool) {
	raw = bytes.TrimSpace(raw)
	switch jsonType(raw) {
	case "字符串":
		return shipTime(raw)
	case "数字":
		if n, ok := jsonInt(raw); ok {
			switch {
			case n >= 1e9 && n < 1e10:
				return time.Unix(n, 0), true
			case n >= 1e12 && n < 1e13:
				return time.UnixMilli(n), true
			}
		}
	}
	return time.Time{}, false
}

func jsonObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	var o map[string]json.RawMessage
	if jsonType(raw) != "对象" || json.Unmarshal(raw, &o) != nil {
		return nil, false
	}
	return o, true
}

// countsText 写"取值×件数"，按件数排，最多 limit 种，多的写"等 N 种"。
func countsText(m map[string]int, limit int) string {
	keys := sortedByCount(m)
	var parts []string
	for _, k := range keys[:min(len(keys), limit)] {
		parts = append(parts, fmt.Sprintf("%s×%d", k, m[k]))
	}
	s := strings.Join(parts, "、")
	if len(keys) > limit {
		s += fmt.Sprintf(" 等 %d 种", len(keys))
	}
	return s
}

func listOr(items []string) string {
	if len(items) == 0 {
		return "无"
	}
	return strings.Join(items, "、")
}
