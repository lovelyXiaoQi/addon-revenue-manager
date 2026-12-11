package qqcmd

import (
	"context"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/reviews"
	"arris/internal/works"
)

// 作品状态（第二版）：只说状态，不贴审核意见原文（群里人人看得到），不写作品 ID。权限是 items.view，看到的是全部组件（同网页的
// 组件列表 GET /api/components）。

// worksLabels 是网易作品状态的叫法，照抄网页组件页的那张表（web/src/pages/components/component-model.ts 的 STATUS），顺序也是。
// 网页改了叫法这里跟着改（reply_text_test.go 对照网页源文件）。
var worksLabels = map[string]string{
	"online":            "已上架",
	"reviewing":         "审核中",
	"preparing":         "审核准备中",
	"reject":            "审核未通过",
	"accept":            "审核通过，待上架",
	"appoint_online":    "定时上架",
	"self_test":         "自测中",
	"self_test_prepare": "自测准备中",
	"online_preparing":  "上架准备中",
	"init":              "未提审",
	"offline":           "已下架",
	"system_offline":    "系统下架",
}

var worksOrder = []string{"online", "reviewing", "preparing", "reject", "accept", "appoint_online", "self_test", "self_test_prepare",
	"online_preparing", "init", "offline", "system_offline"}

// 不是网易状态的三种（同网页 platformStatus）：平台在网易上删掉了的、网易作品列表里看不到的、没读到状态的。
const (
	worksDeleted = "deleted"
	worksMissing = "missing"
	worksUnknown = "unknown"
)

var worksExtraLabels = map[string]string{worksDeleted: "作品已在网易删除", worksMissing: "网易上找不到", worksUnknown: "状态未知"}

// worksWords 是"作品状态 <状态词>"认的说法（网页的叫法和常见说法）→ 状态。
var worksWords = map[string]string{
	"已上架": "online", "上架": "online", "在架": "online",
	"审核中": "reviewing", "在审核": "reviewing", "在审": "reviewing", "审核": "reviewing",
	"审核准备中": "preparing",
	"审核未通过": "reject", "未通过": "reject", "不通过": "reject", "驳回": "reject", "被驳回": "reject", "未过审": "reject", "没过审": "reject",
	"审核通过，待上架": "accept", "审核通过": "accept", "已过审": "accept", "过审": "accept", "待上架": "accept",
	"定时上架": "appoint_online",
	"自测中":  "self_test", "自测": "self_test",
	"自测准备中": "self_test_prepare",
	"上架准备中": "online_preparing",
	"未提审":   "init", "待提交审核": "init",
	"已下架": "offline", "下架": "offline",
	"系统下架": "system_offline",
}

// worksStatusWord 认一个状态词（也认状态原文 online、reviewing……）；不是状态词时 ok 为假（当组件名）。
func worksStatusWord(s string) (string, bool) {
	w := strings.ToLower(foldSpanText(s))
	if _, ok := worksLabels[w]; ok {
		return w, true
	}
	if st, ok := worksWords[w]; ok {
		return st, true
	}
	return "", false
}

// worksLabel 是一种状态的叫法；不认识的网易原文原样（去控制字符、截短）。
func worksLabel(key string) string {
	if l, ok := worksLabels[key]; ok {
		return l
	}
	if l, ok := worksExtraLabels[key]; ok {
		return l
	}
	return external(key)
}

// platformName 是平台的叫法（同网页）。
func platformName(p string) string {
	switch p {
	case "pe":
		return "手机版"
	case "pc":
		return "电脑版"
	}
	return external(p)
}

// platformKey 是一个平台此刻的状态（同网页 platformStatus 的先后）：平台在网易上删掉了的、网易列表里看不到的、没读到的，
// 其余是网易给的原文。
func platformKey(l catalog.Listing, deleted map[int64]int64) string {
	switch _, gone := deleted[l.ID]; {
	case gone:
		return worksDeleted
	case l.MissingSince != nil:
		return worksMissing
	case l.Status == "":
		return worksUnknown
	}
	return l.Status
}

// 作品状态的上限：总体里审核中、未通过各列几个组件名；按状态列几个。
const (
	worksListBrief = 5
	worksListFull  = 10
)

// worksTail：未通过时只说意见在平台哪一页看（意见原文不进群）。
const worksTail = "意见在平台网页组件详情的「发布」里看"

// worksReply 回答作品状态：不带参数是各状态的组件个数（只列不为 0 的；一个组件在某个状态有平台就算一个），审核中、未通过再列
// 组件名（各最多 worksListBrief 个）；带状态词是这一状态的组件（最多 worksListFull 个，带总数）；带组件是它每个平台的状态和
// 确知的时刻（见 worksOf；重名照组件流水的短选项）。
func (s *Service) worksReply(ctx context.Context, cmd Command, today bjtime.Day) (ran, error) {
	comps, err := s.deps.Catalog.ListComponents(ctx)
	if err != nil {
		return ran{}, err
	}
	deleted, err := works.DeletedOps(ctx, s.deps.DB)
	if err != nil {
		return ran{}, err
	}
	if cmd.Component != "" {
		matched := match(comps, cmd.Component)
		switch {
		case len(matched) == 0:
			return reply(TextNoWorks, OutcomeNoVisible), nil
		case len(matched) > 1:
			return ambiguous(matched, "作品状态"), nil
		}
		text, err := s.worksOf(ctx, matched[0], deleted, today)
		if err != nil {
			return ran{}, err
		}
		return ran{reply: text, outcome: OutcomeOK, component: matched[0].ID}, nil
	}
	// 每种状态有哪些组件（一个组件在这个状态有平台就算一个；不是全部平台都在这个状态的，名字后面写是哪个平台）。
	type entry struct {
		c        catalog.Component
		platform string // 不是全部平台都在这个状态时：在这个状态的那个平台
	}
	byKey := map[string][]entry{}
	for _, c := range comps {
		keys := map[string][]string{}
		var order []string
		for _, l := range c.Platforms {
			k := platformKey(l, deleted)
			if _, ok := keys[k]; !ok {
				order = append(order, k)
			}
			keys[k] = append(keys[k], l.Platform)
		}
		for _, k := range order {
			e := entry{c: c}
			if len(keys[k]) < len(c.Platforms) && len(keys[k]) == 1 {
				e.platform = keys[k][0]
			}
			byKey[k] = append(byKey[k], e)
		}
	}
	// 按状态列名字时，回复里写出来一样的名字（重名，或截短后一样）后面加「#编号」区分（发「作品状态 #编号」问得到）。
	shown := map[string]int{}
	for _, c := range comps {
		shown[strings.ToLower(componentName(c))]++
	}
	name := func(e entry) string {
		n := componentName(e.c)
		if shown[strings.ToLower(n)] > 1 {
			n += " #" + strconv.FormatInt(e.c.ID, 10)
		}
		if e.platform != "" {
			n += "（" + platformName(e.platform) + "）"
		}
		return n
	}
	if cmd.Status != "" {
		list := byKey[cmd.Status]
		head := "作品状态 " + worksLabel(cmd.Status)
		if len(list) == 0 {
			return reply(head+sep+"无", OutcomeOK), nil
		}
		names := make([]string, 0, worksListFull)
		for _, e := range list[:min(len(list), worksListFull)] {
			names = append(names, name(e))
		}
		text := head + sep + strconv.Itoa(len(list)) + " 个" + sep + strings.Join(names, listSep)
		if len(list) > worksListFull && !strings.HasSuffix(text, "…") { // 最后一个名字截短过时已经以"…"结尾，不再接一个
			text += "…"
		}
		return reply(text, OutcomeOK), nil
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	rank := func(k string) int {
		if i := slices.Index(worksOrder, k); i >= 0 {
			return i
		}
		switch k {
		case worksMissing:
			return len(worksOrder)
		case worksDeleted:
			return len(worksOrder) + 1
		case worksUnknown:
			return len(worksOrder) + 2
		}
		return len(worksOrder) + 3
	}
	sort.Slice(keys, func(i, j int) bool {
		if ri, rj := rank(keys[i]), rank(keys[j]); ri != rj {
			return ri < rj
		}
		return keys[i] < keys[j]
	})
	if len(keys) == 0 {
		return reply("作品状态"+sep+"无组件", OutcomeOK), nil
	}
	counts := make([]string, 0, len(keys))
	for _, k := range keys {
		counts = append(counts, worksLabel(k)+" "+strconv.Itoa(len(byKey[k])))
	}
	lines := []string{"作品状态" + sep + strings.Join(counts, listSep)}
	for _, k := range []string{"reviewing", "reject"} {
		list := byKey[k]
		if len(list) == 0 {
			continue
		}
		names := make([]string, 0, worksListBrief)
		for _, e := range list[:min(len(list), worksListBrief)] {
			names = append(names, name(e))
		}
		line := worksLabel(k) + "：" + strings.Join(names, "、")
		if len(list) > worksListBrief {
			line += " 等 " + strconv.Itoa(len(list)) + " 个"
		}
		lines = append(lines, line)
	}
	return reply(strings.Join(lines, "\n"), OutcomeOK), nil
}

// worksOf 是一个组件的作品状态：每个平台一行，写状态，再写确知的时刻——审核中、审核准备中写最近一轮的提审时刻；审核未通过、
// 审核通过待上架写最近一轮的结果和时刻；已上架写网易给的上架日期；别的状态不写时刻。不用 listings.status_at：0037 给升级前就有
// 的行回填的是升级那一刻，老作品会显示成刚变成这个状态。未通过的只说意见在平台哪一页看（意见原文不进群）。
func (s *Service) worksOf(ctx context.Context, c catalog.Component, deleted map[int64]int64, today bjtime.Day) (string, error) {
	lines := []string{componentName(c) + sep + "作品状态"}
	if len(c.Platforms) == 0 {
		return lines[0] + sep + "无平台", nil
	}
	for _, l := range c.Platforms {
		key := platformKey(l, deleted)
		parts := []string{platformName(l.Platform), worksLabel(key)}
		switch key {
		case "reviewing", "preparing", "reject", "accept":
			round, err := reviews.Latest(ctx, s.deps.DB, l.ID)
			if err != nil {
				return "", err
			}
			if key == "reviewing" || key == "preparing" {
				// 提审时刻：最近一轮的（推断出来的那一轮记的是反馈的时刻，不是提审时刻，不用），没有时用作品列表上的。
				submitted := l.ApplyReviewTime
				if round != nil && !round.Inferred && round.ApplyReviewTime != "" {
					submitted = round.ApplyReviewTime
				}
				if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(submitted)); err == nil {
					parts = append(parts, "提审 "+stampText(t.Unix(), today))
				}
				break
			}
			if round != nil && round.Status != "" {
				when := round.LastSeenAt
				if round.OpAt != nil {
					when = *round.OpAt
				}
				parts = append(parts, "最近一轮 "+worksLabel(round.Status)+" "+stampText(when, today))
			}
			if key == "reject" {
				parts = append(parts, worksTail)
			}
		case "online":
			if d := onlineDay(l.OnlineTime); d != "" {
				parts = append(parts, "上架 "+string(d))
			}
		}
		lines = append(lines, strings.Join(parts, sep))
	}
	return strings.Join(lines, nl), nil
}

// onlineDay 是网易给的上架时间（原文：如 "2026-01-02 10:00:00"、带时区的写法、Unix 秒或毫秒）的北京日期；没给、认不出时空串。
func onlineDay(raw string) bjtime.Day {
	s := strings.TrimSpace(raw)
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return bjtime.Of(t)
	}
	if len(s) >= 10 && (len(s) == 10 || s[10] == ' ') {
		if d, err := bjtime.Parse(s[:10]); err == nil && d >= "2000-01-01" {
			return d
		}
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
		if n > 1e12 {
			n /= 1000 // 毫秒
		}
		if d := bjtime.Of(time.Unix(n, 0)); d >= "2000-01-01" {
			return d
		}
	}
	return ""
}

// stampText 是回复里的一个时刻：今年的写 MM-DD hh:mm，别的年份写全年份。
func stampText(unix int64, today bjtime.Day) string {
	t := time.Unix(unix, 0).In(bjtime.Zone)
	if strconv.Itoa(t.Year()) == string(today[:4]) {
		return t.Format("01-02 15:04")
	}
	return t.Format("2006-01-02 15:04")
}
