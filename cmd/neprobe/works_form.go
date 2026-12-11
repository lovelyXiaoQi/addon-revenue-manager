package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"arris/internal/netease"
)

// 给下一块"资料表单"取真实形状用：第二节手机版样本详情里和作品表单有关的字段（formFields），以及 --works-form（只做这几样
// 要的请求：两个列表、表单配置、两项设置、默认标签、手机版 add-ons 作品的详情最多 3 件）。
//
// 写法的规矩：枚举、数字、真假、公开配置里的编号照写；作品名、正文、简介、更新说明这些自由文本只写类型和长度；地址只写主机，
// 不写路径和查询串；编号不写。

// worksFormRawKeys 是照写原值的表单字段（枚举、数字、真假、公开配置里的编号）。
var worksFormRawKeys = []string{"pri_type", "sub_type", "mod_second_type", "mod_version", "mc_version", "label_type_list", "price_type", "price",
	"price_rank", "other_channel_price", "channel_price_rank", "is_original", "charge_type", "sync_pc_flag", "is_sync", "force_encrypt", "searchable",
	"version_compatible_enable", "item_update_push", "pure", "available_scope", "weak_offline", "item_version", "online_platform"}

// worksFormShapeKeys 是只写形状的表单字段（自由文本、图、视频）。
var worksFormShapeKeys = []string{"item_name", "brief", "update_summary", "current_change_log", "charge_desc", "banner_pic", "pre_review_video"}

// worksFormCountKeys 是只写条数和元素的键的（前置、依赖）。
var worksFormCountKeys = []string{"prerequisite_item_ids", "prerequisite_items", "requirement"}

// formFields 写一个手机版样本详情里和作品表单有关的字段。
func (r *worksRun) formFields(w *textWriter, obj map[string]json.RawMessage) {
	w.line(3, "表单字段（给资料表单用；枚举、数字、真假、公开配置里的编号照写，自由文本只写类型和长度，地址只写主机）：")
	var absent []string
	have := func(k string) (json.RawMessage, bool) {
		raw, ok := obj[k]
		if !ok {
			absent = append(absent, k)
		}
		return raw, ok
	}
	for _, k := range worksFormRawKeys {
		if raw, ok := have(k); ok {
			w.line(4, k+"："+r.publicValue(raw))
		}
	}
	if raw, ok := have("discount"); ok {
		w.line(4, "discount："+r.discountShape(raw))
	}
	if raw, ok := have("dlc_info"); ok {
		w.line(4, "dlc_info："+keyTypes(raw))
	}
	for _, k := range worksFormCountKeys {
		if raw, ok := have(k); ok {
			w.line(4, k+"："+elementsShape(raw))
		}
	}
	for _, k := range worksFormShapeKeys {
		if raw, ok := have(k); ok {
			w.line(4, k+"："+r.privateShape(raw))
		}
	}
	if raw, ok := have("info"); ok {
		w.line(4, "info："+r.infoShape(raw))
	}
	if raw, ok := have("tags"); ok {
		w.line(4, "tags："+r.tagsShape(raw))
	}
	if raw, ok := have("corp_proof_image"); ok {
		w.line(4, "corp_proof_image："+r.privateShape(raw))
	}
	if raw, ok := have("sync_item_info"); ok {
		w.line(4, "sync_item_info："+keyTypes(raw))
	}
	for _, k := range []string{"channel", "video_info_list", "res"} {
		raw, ok := have(k)
		if !ok {
			continue
		}
		var list []json.RawMessage
		if jsonType(raw) != "数组" || json.Unmarshal(raw, &list) != nil {
			w.line(4, k+"："+r.privateShape(raw))
			continue
		}
		w.line(4, fmt.Sprintf("%s：%d 个", k, len(list)))
		for i, e := range list {
			o, ok := jsonObject(e)
			if !ok {
				w.line(5, fmt.Sprintf("第 %d 个：%s", i+1, jsonType(e)))
				continue
			}
			var text string
			switch k {
			case "channel":
				text = r.channelItem(o)
			case "video_info_list":
				text = r.videoItem(o)
			default:
				text = r.resItem(o)
			}
			w.line(5, fmt.Sprintf("第 %d 个：%s", i+1, text))
		}
	}
	if len(absent) > 0 {
		w.line(4, "没有这个字段的："+strings.Join(absent, "、"))
	}
}

// keyTypes 写对象的键和各键的类型（数组写条数和元素的键）；不写值。
func keyTypes(raw json.RawMessage) string {
	switch jsonType(raw) {
	case "对象":
		o, _ := jsonObject(raw)
		var parts []string
		for _, k := range sortedKeys(keysOf(o)) {
			parts = append(parts, k+"（"+jsonType(o[k])+"）")
		}
		return "对象，键：" + listOr(parts)
	case "数组":
		return "数组 " + elementsShape(raw)
	}
	return jsonType(raw)
}

// privateShape 写一个不公开的取值的形状：字符串写长度（是 http 地址时另写主机），数组写条数和元素的键，对象写键和类型
// （有 url 键时另写主机）；数字、真假、null 照写。
func (r *worksRun) privateShape(raw json.RawMessage) string {
	switch jsonType(raw) {
	case "字符串":
		var s string
		_ = json.Unmarshal(raw, &s)
		out := fmt.Sprintf("字符串（%d 字）", utf8.RuneCountInString(s))
		if h := hostOf(s); h != "" {
			out += "，主机 " + r.red.show(h)
		}
		return out
	case "对象":
		out := keyTypes(raw)
		if hs := urlHosts(raw); len(hs) > 0 {
			out += "；主机 " + r.red.show(hs[0])
		}
		return out
	case "数组":
		return "数组 " + elementsShape(raw)
	case "数字", "真假", "null":
		return r.red.show(string(raw))
	}
	return jsonType(raw)
}

// discountShape 写 discount：数组的每个元素写键和类型，数值、真假照写，文字只写长度。
func (r *worksRun) discountShape(raw json.RawMessage) string {
	var list []json.RawMessage
	if jsonType(raw) != "数组" || json.Unmarshal(raw, &list) != nil {
		return r.privateShape(raw)
	}
	parts := []string{fmt.Sprintf("数组 %d 个", len(list))}
	for i, e := range list {
		o, ok := jsonObject(e)
		if !ok {
			parts = append(parts, fmt.Sprintf("第 %d 个：%s", i+1, jsonType(e)))
			continue
		}
		var kv []string
		for _, k := range sortedKeys(keysOf(o)) {
			switch v := o[k]; jsonType(v) {
			case "数字", "真假", "null":
				kv = append(kv, k+" "+r.red.show(string(v)))
			case "字符串":
				kv = append(kv, fmt.Sprintf("%s（字符串，%d 字）", k, valueLen(v)))
			default:
				kv = append(kv, k+"（"+jsonType(v)+"）")
			}
		}
		parts = append(parts, fmt.Sprintf("第 %d 个：%s", i+1, listOr(kv)))
	}
	return strings.Join(parts, "；")
}

var (
	htmlTag = regexp.MustCompile(`<\s*([a-zA-Z][a-zA-Z0-9-]*)`)
	htmlImg = regexp.MustCompile(`(?i)<\s*img\b`)
	htmlSrc = regexp.MustCompile(`(?i)\bsrc\s*=\s*["']([^"']*)["']`)
)

// infoShape 写详情（HTML）：长度、<img 的个数、src 的主机（不是 http 地址的另数）、出现了哪些标签名和各自个数。
func (r *worksRun) infoShape(raw json.RawMessage) string {
	if jsonType(raw) != "字符串" {
		return r.privateShape(raw)
	}
	var s string
	_ = json.Unmarshal(raw, &s)
	out := fmt.Sprintf("字符串（%d 字）；<img %d 个", utf8.RuneCountInString(s), len(htmlImg.FindAllString(s, -1)))
	hosts := map[string]int{}
	for _, m := range htmlSrc.FindAllStringSubmatch(s, -1) {
		if h := hostOf(m[1]); h != "" {
			hosts[r.red.show(h)]++
		} else {
			hosts["不是 http 地址"]++
		}
	}
	if len(hosts) > 0 {
		out += "；src 的主机：" + countsText(hosts, 10)
	}
	tags := map[string]int{}
	for _, m := range htmlTag.FindAllStringSubmatch(s, -1) {
		name := strings.ToLower(m[1])
		if len(name) <= 16 {
			tags[r.red.show(name)]++
		}
	}
	if len(tags) > 0 {
		out += "；标签：" + countsText(tags, 30)
	}
	return out
}

// tagsShape 写 tags：条数、每项的键，source 照写，name 只写长度。
func (r *worksRun) tagsShape(raw json.RawMessage) string {
	var list []json.RawMessage
	if jsonType(raw) != "数组" || json.Unmarshal(raw, &list) != nil {
		return r.privateShape(raw)
	}
	keys := map[string]bool{}
	sources := map[string]int{}
	var lens []string
	for _, e := range list {
		o, ok := jsonObject(e)
		if !ok {
			continue
		}
		for k := range o {
			keys[k] = true
		}
		if v, ok := o["source"]; ok {
			sources[r.publicValue(v)]++
		}
		if v, ok := o["name"]; ok {
			if jsonType(v) == "字符串" {
				lens = append(lens, strconv.Itoa(valueLen(v)))
			} else {
				lens = append(lens, jsonType(v))
			}
		}
	}
	out := fmt.Sprintf("数组 %d 条", len(list))
	if len(keys) > 0 {
		out += "；每项的键：" + strings.Join(sortedKeys(keys), "、")
	}
	if len(sources) > 0 {
		out += "；source：" + countsText(sources, 10)
	}
	if len(lens) > 0 {
		out += "；name 的长度：" + strings.Join(lens, "、")
	}
	return out
}

// addressText 写一个地址取值：字符串还是对象、主机。
func (r *worksRun) addressText(raw json.RawMessage) string {
	switch jsonType(raw) {
	case "字符串":
		var s string
		_ = json.Unmarshal(raw, &s)
		if h := hostOf(s); h != "" {
			return "字符串（主机 " + r.red.show(h) + "）"
		}
		return fmt.Sprintf("字符串（%d 字，不是 http 地址）", utf8.RuneCountInString(s))
	case "对象":
		o, _ := jsonObject(raw)
		out := "对象（键：" + strings.Join(sortedKeys(keysOf(o)), "、")
		if hs := urlHosts(raw); len(hs) > 0 {
			out += "；主机 " + r.red.show(hs[0])
		}
		return out + "）"
	}
	return jsonType(raw)
}

// channelItem 写一个图位：channel_id、version 照写，channel_url 只写是字符串还是对象、主机。
func (r *worksRun) channelItem(o map[string]json.RawMessage) string {
	var parts []string
	for _, k := range sortedKeys(keysOf(o)) {
		switch k {
		case "channel_id", "version":
			parts = append(parts, k+" "+r.publicValue(o[k]))
		case "channel_url":
			parts = append(parts, "channel_url "+r.addressText(o[k]))
		default:
			parts = append(parts, k+"（"+jsonType(o[k])+"）")
		}
	}
	return listOr(parts)
}

// videoItem 写一个视频：键，size 照写，地址只写主机。
func (r *worksRun) videoItem(o map[string]json.RawMessage) string {
	var parts []string
	for _, k := range sortedKeys(keysOf(o)) {
		v := o[k]
		switch {
		case k == "size":
			parts = append(parts, "size "+r.publicValue(v))
		case len(urlHosts(v)) > 0:
			parts = append(parts, k+" "+r.addressText(v))
		default:
			parts = append(parts, k+"（"+jsonType(v)+"）")
		}
	}
	return listOr(parts)
}

// resItem 写一个资源包：键，res_name 只写扩展名，mc_version、add_version 照写，cdn_info / res_info 写键和类型（res_size
// 照写，res_md5 只写长度），地址只写主机。
func (r *worksRun) resItem(o map[string]json.RawMessage) string {
	var parts []string
	for _, k := range sortedKeys(keysOf(o)) {
		v := o[k]
		switch {
		case k == "res_name":
			var s string
			if json.Unmarshal(v, &s) == nil {
				ext := strings.ToLower(path.Ext(s))
				if ext == "" || utf8.RuneCountInString(ext) > 10 {
					ext = "没有扩展名"
				}
				parts = append(parts, "res_name 扩展名 "+r.red.show(ext))
			} else {
				parts = append(parts, "res_name（"+jsonType(v)+"）")
			}
		case k == "mc_version" || k == "add_version" || k == "res_id":
			if k == "res_id" {
				parts = append(parts, "res_id（"+jsonType(v)+"）")
			} else {
				parts = append(parts, k+" "+r.publicValue(v))
			}
		case k == "cdn_info" || k == "res_info":
			parts = append(parts, k+" "+r.resInfo(v))
		case k == "res_url":
			var s string
			if json.Unmarshal(v, &s) == nil && s == "res_url" {
				parts = append(parts, `res_url 占位串 "res_url"`)
			} else {
				parts = append(parts, "res_url "+r.addressText(v))
			}
		case len(urlHosts(v)) > 0:
			parts = append(parts, k+" "+r.addressText(v))
		default:
			parts = append(parts, k+"（"+jsonType(v)+"）")
		}
	}
	return listOr(parts)
}

func (r *worksRun) resInfo(raw json.RawMessage) string {
	o, ok := jsonObject(raw)
	if !ok {
		return jsonType(raw)
	}
	var parts []string
	for _, k := range sortedKeys(keysOf(o)) {
		v := o[k]
		switch {
		case k == "res_size":
			parts = append(parts, "res_size "+r.publicValue(v))
		case k == "res_md5" && jsonType(v) == "字符串":
			parts = append(parts, fmt.Sprintf("res_md5（%d 字）", valueLen(v)))
		default:
			parts = append(parts, k+"（"+jsonType(v)+"）")
		}
	}
	return "{" + strings.Join(parts, "、") + "}"
}

// ───── --works-form ─────

// pickFormSamples 挑 --works-form 的样本：手机版列表里 pri_type 是 2（add-ons）的，在架的、驳回的、待提交的各取先出现的一件。
func (r *worksRun) pickFormSamples() []*worksSample {
	list := r.lists[netease.PlatformPE]
	if list == nil {
		return nil
	}
	var out []*worksSample
	for _, st := range []string{netease.ItemStatusOnline, netease.ItemStatusReject, netease.ItemStatusInit} {
		for i, row := range list.Rows {
			id := orderID(row["item_id"])
			if r.cellText(row, "pri_type") != "2" || r.cellText(row, "status") != st || !isDigits(id) {
				continue
			}
			out = append(out, &worksSample{worksItem: worksItem{platform: netease.PlatformPE, id: id, row: row}, pos: i,
				reasons: []string{"pri_type 2、status " + st + " 的第一件"}})
			break
		}
	}
	return out
}

func (r *worksRun) formDetailSamples(ctx context.Context, w *textWriter) {
	w.line(0, "二、作品详情（--works-form：手机版 add-ons 作品，pri_type 2）")
	samples := r.pickFormSamples()
	if len(samples) == 0 {
		w.line(1, "手机版列表里没有 pri_type 是 2、状态是在架、驳回或待提交的作品。")
		return
	}
	w.line(1, fmt.Sprintf("样本：在架的、驳回的、待提交的各取先出现的一件，一共 %d 件。", len(samples)))
	r.showSamples(ctx, w, samples)
}
