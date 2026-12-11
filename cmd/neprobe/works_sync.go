package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"arris/internal/netease"
)

// ───── 同步生成电脑版的真实形状（--works --works-sync，0.8.2，只发 GET）─────
//
// 负责人要做"是否同步生成 PC 模组"：协议上是手机版作品的 sync_pc_flag + sync_item_info（参考实现里的写法），新建时怎么带没有
// 实证。先把只读看得到的看清：手机版里 sync_pc_flag 为真的 add-ons 作品最多 2 件（在架的优先）的详情里和同步有关的字段、
// sync_item_info 的形状；它在电脑版那边对应的那件；表单配置里电脑版这一侧。请求：两个段的列表 2 个、手机版详情 ≤ 2、
// 电脑版详情 ≤ 2、表单配置 1，一共 ≤ 7 个。作品 ID 打码，文字只报长度，公开配置照写。

const worksSyncSamples = 2

// syncFlagKeys 是手机版详情、列表行里和同步有关的键（值照写，relate_item_id 打码）。
var syncFlagKeys = []string{"sync_pc_flag", "is_sync", "relate_item_id", "can_synchronize_pc", "can_update_pc", "can_synchronize_pc_old"}

// sync_item_info 里报值的键（枚举、数字、真假）和只报长度的键（文字）。
var (
	syncValueKeys = map[string]bool{"category": true, "pri_type": true, "sub_type": true, "include_map": true, "available_scope": true,
		"game_host": true, "weak_offline": true, "tag": true, "label_type_list": true}
	syncTextKeys = map[string]bool{"item_name": true, "brief": true, "requirement": true, "info": true, "weak_offline_reason": true}
)

// valueText 是一个值的原文（照写的那些；太长截断）：作品 ID 样子的数字串打码。
func (r *worksRun) valueText(raw json.RawMessage) string {
	if id := orderID(raw); isDigits(id) && len(id) >= 12 {
		return maskID(id)
	}
	return r.red.show(truncateText(string(raw), 300))
}

func (r *worksRun) syncSection(ctx context.Context, w *textWriter) {
	w.line(0, "十一、同步生成电脑版（--works-sync：只读）")
	pe, pc := r.lists[netease.PlatformPE], r.lists[netease.PlatformPC]
	if pe == nil {
		w.line(1, "手机版的作品列表没拿到，这一节不做。")
		return
	}
	var picks []map[string]json.RawMessage
	for _, online := range []bool{true, false} {
		for _, row := range pe.Rows {
			if len(picks) >= worksSyncSamples {
				break
			}
			if r.cellText(row, "pri_type") == "2" && string(row["sync_pc_flag"]) == "true" &&
				(r.cellText(row, "status") == netease.ItemStatusOnline) == online {
				picks = append(picks, row)
			}
		}
	}
	w.line(1, fmt.Sprintf("手机版列表里 pri_type 2、sync_pc_flag 为 true 的：挑了 %d 件（在架的优先，最多 %d 件）。", len(picks), worksSyncSamples))
	for i, row := range picks {
		id := orderID(row["item_id"])
		w.line(1, fmt.Sprintf("%d. 手机版作品 %s（列表里 status %s）", i+1, maskID(id), r.cellText(row, "status")))
		for _, k := range syncFlagKeys {
			if v, ok := row[k]; ok {
				w.line(3, fmt.Sprintf("列表行 %s：%s（%s）", k, r.valueText(v), jsonType(v)))
			}
		}
		raw, err := r.detail(ctx, netease.PlatformPE, id)
		if err != nil {
			w.line(2, "详情没拿到："+r.errText(err))
			continue
		}
		d, ok := jsonObject(raw)
		if !ok {
			w.line(2, "详情不是对象")
			continue
		}
		for _, k := range syncFlagKeys {
			if v, ok := d[k]; ok {
				w.line(3, fmt.Sprintf("详情 %s：%s（%s）", k, r.valueText(v), jsonType(v)))
			} else {
				w.line(3, "详情里没有 "+k)
			}
		}
		r.syncItemInfo(w, d["sync_item_info"])
		r.syncCounterpart(ctx, w, pc, id, d)
	}
	w.blank()
	r.syncConsts(ctx, w)
}

// syncItemInfo 写 sync_item_info 的形状。
func (r *worksRun) syncItemInfo(w *textWriter, raw json.RawMessage) {
	if raw == nil {
		w.line(3, "详情里没有 sync_item_info")
		return
	}
	o, ok := jsonObject(raw)
	if !ok {
		w.line(3, "sync_item_info："+jsonType(raw)+" "+r.valueText(raw))
		return
	}
	keys := sortedKeys(keysOf(o))
	w.line(3, fmt.Sprintf("sync_item_info：对象，%d 个键", len(keys)))
	for _, k := range keys {
		v := o[k]
		t := jsonType(v)
		switch {
		case k == "item_id" || k == "relate_item_id":
			w.line(4, fmt.Sprintf("%s：%s（%s）", k, r.valueText(v), t))
		case syncValueKeys[k]:
			w.line(4, fmt.Sprintf("%s：%s（%s）", k, r.valueText(v), t))
		case syncTextKeys[k]:
			w.line(4, fmt.Sprintf("%s：%s", k, lengthText(v)))
		case k == "channel":
			var list []map[string]json.RawMessage
			if json.Unmarshal(v, &list) != nil {
				w.line(4, "channel："+t)
				continue
			}
			w.line(4, fmt.Sprintf("channel：数组 %d 个", len(list)))
			for j, c := range list {
				w.line(5, fmt.Sprintf("第 %d 个：键 %s；channel_id %s、version %s、channel_required %s；channel_url %s", j+1,
					strings.Join(sortedKeys(keysOf(c)), "、"), r.valueText(c["channel_id"]), r.valueText(c["version"]),
					r.valueText(c["channel_required"]), r.addressText(c["channel_url"])))
			}
		default:
			w.line(4, fmt.Sprintf("%s：%s", k, t))
		}
	}
}

// lengthText 是文字类的键：只报类型和长度（数组报个数）。
func lengthText(raw json.RawMessage) string {
	switch jsonType(raw) {
	case "字符串":
		var s string
		_ = json.Unmarshal(raw, &s)
		return fmt.Sprintf("字符串（%d 字）", utf8.RuneCountInString(s))
	case "数组":
		var list []json.RawMessage
		_ = json.Unmarshal(raw, &list)
		return fmt.Sprintf("数组 %d 个", len(list))
	}
	return jsonType(raw)
}

// syncCounterpart 找手机版这件在电脑版那边对应的作品（电脑版列表行的 relate_item_id 指向它，或手机版的 relate_item_id、
// sync_item_info.item_id 指向电脑版那件），写列表行和详情里和同步有关的键，其余只报键名。
func (r *worksRun) syncCounterpart(ctx context.Context, w *textWriter, pc *netease.RawItemList, peID string, d map[string]json.RawMessage) {
	if pc == nil {
		w.line(3, "电脑版的作品列表没拿到，不找对应的那件。")
		return
	}
	want := map[string]bool{}
	for _, v := range []json.RawMessage{d["relate_item_id"]} {
		if id := orderID(v); isDigits(id) {
			want[id] = true
		}
	}
	if o, ok := jsonObject(d["sync_item_info"]); ok {
		if id := orderID(o["item_id"]); isDigits(id) {
			want[id] = true
		}
	}
	var row map[string]json.RawMessage
	how := ""
	for _, c := range pc.Rows {
		cid := orderID(c["item_id"])
		switch {
		case orderID(c["relate_item_id"]) == peID:
			row, how = c, "电脑版列表行的 relate_item_id 指向这件手机版作品"
		case want[cid] && row == nil:
			row, how = c, "手机版详情的 relate_item_id 或 sync_item_info.item_id 指向它"
		}
	}
	if row == nil {
		w.line(3, "电脑版列表里没找到对应的那件。")
		return
	}
	cid := orderID(row["item_id"])
	w.line(3, fmt.Sprintf("电脑版对应的作品 %s（%s）", maskID(cid), how))
	syncKeys := []string{"sync_pc_flag", "relate_item_id", "status", "item_real_status", "item_version"}
	show := func(where string, o map[string]json.RawMessage) {
		var parts []string
		for _, k := range syncKeys {
			if v, ok := o[k]; ok {
				parts = append(parts, k+" "+r.valueText(v))
			}
		}
		w.line(4, where+"："+strings.Join(parts, "、"))
		var rest []string
		for k := range o {
			if !contains(syncKeys, k) {
				rest = append(rest, k)
			}
		}
		sort.Strings(rest)
		w.line(4, fmt.Sprintf("%s的其余键（%d 个，只列名字）：%s", where, len(rest), strings.Join(rest, "、")))
	}
	show("列表行", row)
	raw, err := r.detail(ctx, netease.PlatformPC, cid)
	if err != nil {
		w.line(4, "详情没拿到："+r.errText(err))
		return
	}
	if o, ok := jsonObject(raw); ok {
		show("详情", o)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// syncConsts 写表单配置里电脑版这一侧（公开配置，完整写）：channel.comp、tag.comp、sub_type.pc、pri_type、available_scope、
// charge_type.pc，以及任何键名里带 sync 的设置（两层以内）。
func (r *worksRun) syncConsts(ctx context.Context, w *textWriter) {
	w.line(1, "表单配置（items/mc_consts/）里电脑版这一侧（公开配置，照写）：")
	fmt.Fprintln(r.a.stderr, "  读取表单配置……")
	raw, err := r.c.McConstsRaw(ctx, r.s, true)
	if err != nil {
		w.line(2, "没拿到："+r.errText(err))
		return
	}
	c, ok := jsonObject(raw)
	if !ok {
		w.line(2, "不是对象")
		return
	}
	sub := func(key, inner string) (json.RawMessage, bool) {
		o, ok := jsonObject(c[key])
		if !ok {
			return nil, false
		}
		v, ok := o[inner]
		return v, ok
	}
	for _, it := range []struct{ name, key, inner string }{{"channel.comp", "channel", "comp"}, {"tag.comp", "tag", "comp"},
		{"sub_type.pc", "sub_type", "pc"}, {"charge_type.pc", "charge_type", "pc"}} {
		v, ok := sub(it.key, it.inner)
		if !ok {
			w.line(2, it.name+"：没有")
			continue
		}
		r.publicList(w, it.name, v)
	}
	for _, k := range []string{"pri_type", "available_scope"} {
		if v, ok := c[k]; ok {
			r.publicList(w, k, v)
		} else {
			w.line(2, k+"：没有")
		}
	}
	var syncs []string
	for k, v := range c {
		if strings.Contains(k, "sync") {
			syncs = append(syncs, k+"："+truncateText(string(v), 600))
		}
		if o, ok := jsonObject(v); ok {
			for k2, v2 := range o {
				if strings.Contains(k2, "sync") {
					syncs = append(syncs, k+"."+k2+"："+truncateText(string(v2), 600))
				}
			}
		}
	}
	sort.Strings(syncs)
	if len(syncs) == 0 {
		w.line(2, "键名里带 sync 的：没有")
	}
	for _, s := range syncs {
		w.line(2, "带 sync 的 "+s)
	}
}

// publicList 写一段公开配置：数组每项一行，对象按键一行，别的原样一行。
func (r *worksRun) publicList(w *textWriter, name string, v json.RawMessage) {
	switch jsonType(v) {
	case "数组":
		var list []json.RawMessage
		_ = json.Unmarshal(v, &list)
		w.line(2, fmt.Sprintf("%s：数组 %d 项", name, len(list)))
		for _, e := range list {
			w.line(3, truncateText(string(e), 400))
		}
	case "对象":
		o, _ := jsonObject(v)
		w.line(2, fmt.Sprintf("%s：对象，%d 个键", name, len(o)))
		for _, k := range sortedKeys(keysOf(o)) {
			w.line(3, k+"："+truncateText(string(o[k]), 600))
		}
	default:
		w.line(2, name+"："+truncateText(string(v), 400))
	}
}
