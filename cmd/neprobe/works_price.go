package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"arris/internal/netease"
)

// ───── 改价要看的键（--works 作品ID[,…] --works-price，0.8.8，只发 GET）─────
//
// 平台的"改价"（只对已上架、钻石定价的作品）写之前要判断这件作品有没有折扣 / 活动、开没开渠道价，依据是详情里几个键的取值；以前的
// 报告只记了这些键的类型。这一节把这几样的原值照写——它们是开关、档位、时刻，不是敏感信息——作品名、地址、编号照旧脱敏（编号留前后
// 4 位）。请求：手机版作品列表 1 个、每件详情 1 个、定价设置（setting/common/?name=item_price_setting）1 个，全是 GET。

const (
	worksPriceMax      = 6  // 最多几件
	worksPriceRequests = 10 // 请求上限
	priceValueRunes    = 60 // 照写的字符串超过这么多字就截断
)

// priceKeyName 是详情顶层里要全部列出来的键名（含这几个词的）；settingPriceName 是定价设置里要列出来的。
var (
	priceKeyName     = regexp.MustCompile(`(?i)price|discount|promotion|activity|channel`)
	settingPriceName = regexp.MustCompile(`(?i)price|cd`)
	discountEndKey   = regexp.MustCompile(`(?i)end`)
	discountStartKey = regexp.MustCompile(`(?i)begin|start`)
)

// priceDetailKeys 是详情里逐个写出的键（顺序照这个）。
var priceDetailKeys = []string{"price_type", "price", "price_rank", "discount_activity_status", "is_in_promotion_application",
	"other_channel_price", "channel_price_rank"}

// priceTally 是小结用的：某个键的取值 → 哪几件。
type priceTally struct {
	order []string
	works map[string][]string
}

func (t *priceTally) add(value, work string) {
	if t.works == nil {
		t.works = map[string][]string{}
	}
	if _, ok := t.works[value]; !ok {
		t.order = append(t.order, value)
	}
	t.works[value] = append(t.works[value], work)
}

func (r *worksRun) priceSection(ctx context.Context, w *textWriter) {
	w.line(0, fmt.Sprintf("这次只读 %d 件作品里和改价有关的键（--works-price）：手机版的作品列表 1 个请求、每件的详情 1 个、定价设置 1 个，最多 %d 个请求，全是 GET。",
		len(r.opt.ids), worksPriceRequests))
	w.line(0, "列表行的状态、定价、折扣、活动、渠道价、时刻、版本和定价设置是开关 / 档位 / 时刻，照原值写，括号里是 JSON 类型；作品名、地址、编号照旧脱敏。")
	w.blank()
	r.readPE(ctx, w)
	var actStatus, promo priceTally
	var channelOn, discountOpen []string
	now := r.a.now()
	for i, id := range r.opt.ids {
		name := fmt.Sprintf("作品 %d（%s）", i+1, maskID(id))
		w.blank()
		w.line(0, name)
		r.priceListRow(w, id)
		raw, err := r.detail(ctx, netease.PlatformPE, id)
		if err != nil {
			w.line(1, "详情没拿到："+r.errText(err))
			continue
		}
		d, ok := jsonObject(raw)
		if !ok {
			w.line(1, "详情不是对象")
			continue
		}
		w.line(1, "详情：")
		shown := map[string]bool{}
		for _, k := range priceDetailKeys {
			w.line(2, k+"："+r.priceValue(d[k], hasKey(d, k)))
			shown[k] = true
		}
		open := r.priceDiscount(w, d, now)
		shown["discount"] = true
		var named []string
		for _, k := range sortedKeys(keysOf(d)) {
			if priceKeyName.MatchString(k) {
				named = append(named, k)
			}
		}
		w.line(2, fmt.Sprintf("名字里含 price、discount、promotion、activity、channel 的顶层键（%d 个）：%s", len(named), listOr(named)))
		for _, k := range named {
			if !shown[k] {
				w.line(3, k+"："+r.priceValue(d[k], true))
			}
		}
		for _, k := range []string{"first_online_time", "online_time"} {
			if raw, has := d[k]; has {
				w.line(2, k+"："+r.timeText(raw)+"（"+jsonType(raw)+"）")
			} else {
				w.line(2, k+"：没有这个键")
			}
		}
		w.line(2, "item_version："+r.priceValue(d["item_version"], hasKey(d, "item_version")))

		actStatus.add(r.priceValue(d["discount_activity_status"], hasKey(d, "discount_activity_status")), maskID(id))
		promo.add(r.priceValue(d["is_in_promotion_application"], hasKey(d, "is_in_promotion_application")), maskID(id))
		var ch []string
		for _, k := range []string{"other_channel_price", "channel_price_rank"} {
			if v, has := d[k]; has && !priceEmpty(v) {
				ch = append(ch, k+" "+r.priceValue(v, true))
			}
		}
		if len(ch) > 0 {
			channelOn = append(channelOn, maskID(id)+"（"+strings.Join(ch, "、")+"）")
		}
		if open != "" {
			discountOpen = append(discountOpen, maskID(id)+"（"+open+"）")
		}
	}
	w.blank()
	r.priceSetting(ctx, w)
	w.blank()
	w.line(0, "小结：")
	for _, t := range []struct {
		key   string
		tally priceTally
	}{{"discount_activity_status", actStatus}, {"is_in_promotion_application", promo}} {
		var parts []string
		for _, v := range t.tally.order {
			parts = append(parts, fmt.Sprintf("%s %d 件（%s）", v, len(t.tally.works[v]), strings.Join(t.tally.works[v], "、")))
		}
		w.line(1, t.key+"："+listOr(parts))
	}
	w.line(1, "开了渠道价的（other_channel_price、channel_price_rank 在、而且不是空串、\"0\"、0、false、null、空数组、空对象）："+listOr(channelOn))
	w.line(1, "有没结束的折扣的（有一段的结束时刻晚于现在，或结束时刻认不出）："+listOr(discountOpen))
}

// priceListRow 写这件在手机版作品列表里那一行的几样原文。
func (r *worksRun) priceListRow(w *textWriter, id string) {
	pe := r.lists[netease.PlatformPE]
	if pe == nil {
		w.line(1, "列表行：作品列表没拿到")
		return
	}
	for _, row := range pe.Rows {
		if orderID(row["item_id"]) != id {
			continue
		}
		var parts []string
		for _, k := range []string{"status", "item_real_status", "pri_type", "sync_pc_flag"} {
			parts = append(parts, k+" "+r.priceValue(row[k], hasKey(row, k)))
		}
		if v, has := row["appoint_online_time"]; has {
			parts = append(parts, "appoint_online_time "+r.timeText(v)+"（"+jsonType(v)+"）")
		} else {
			parts = append(parts, "appoint_online_time 没有这个键")
		}
		w.line(1, "列表行："+strings.Join(parts, "；"))
		return
	}
	w.line(1, "列表行：这个账号的手机版作品列表里没有它")
}

// priceDiscount 写 discount：类型、条数，每段的键名、开始 / 结束时刻的原值、别的键（折扣值）。返回没结束的那几段的说明（没有时
// 空串）：结束时刻晚于 now，或者认不出结束时刻。
func (r *worksRun) priceDiscount(w *textWriter, d map[string]json.RawMessage, now time.Time) string {
	raw, has := d["discount"]
	if !has {
		w.line(2, "discount：没有这个键")
		return ""
	}
	var segs []json.RawMessage
	if jsonType(raw) != "数组" || json.Unmarshal(raw, &segs) != nil {
		w.line(2, "discount："+r.priceValue(raw, true))
		return ""
	}
	w.line(2, fmt.Sprintf("discount：数组 %d 段", len(segs)))
	var open []string
	for i, seg := range segs {
		o, ok := jsonObject(seg)
		if !ok {
			w.line(3, fmt.Sprintf("第 %d 段：%s", i+1, r.priceValue(seg, true)))
			continue
		}
		keys := sortedKeys(keysOf(o))
		var parts []string
		end, endKnown := time.Time{}, false
		for _, k := range keys {
			v := o[k]
			if worksTimeKey.MatchString(k) || discountStartKey.MatchString(k) || discountEndKey.MatchString(k) {
				parts = append(parts, k+" "+r.timeText(v)+"（"+jsonType(v)+"）")
				if discountEndKey.MatchString(k) {
					end, endKnown = priceTime(v)
				}
				continue
			}
			parts = append(parts, k+" "+r.priceValue(v, true))
		}
		w.line(3, fmt.Sprintf("第 %d 段：键 %s；%s", i+1, listOr(keys), strings.Join(parts, "；")))
		switch {
		case !endKnown:
			open = append(open, fmt.Sprintf("第 %d 段认不出结束时刻", i+1))
		case end.After(now):
			open = append(open, fmt.Sprintf("第 %d 段到 %s", i+1, bjText(end)))
		}
	}
	return strings.Join(open, "、")
}

// priceSetting 读定价设置，写档位表、adjust_price_tip、改价的冷却和名字里含 price、cd 的设置项（公开配置，照写）。
func (r *worksRun) priceSetting(ctx context.Context, w *textWriter) {
	w.line(0, "定价设置（GET setting/common/?name=item_price_setting；网易给所有开发者的公开配置，照写）：")
	fmt.Fprintf(r.a.stderr, "  读取设置 item_price_setting……\n")
	data, err := r.c.SettingRaw(ctx, r.s, "item_price_setting")
	if err != nil {
		w.line(1, "没拿到："+r.errText(err))
		return
	}
	top, ok := jsonObject(data)
	if !ok {
		w.line(1, "不是对象（"+jsonType(data)+"）")
		return
	}
	setting := top
	if s, ok := jsonObject(top["setting"]); ok {
		setting = s
	}
	ranks := setting["item_price_rank"]
	if jsonType(ranks) == "字符串" {
		var text string
		_ = json.Unmarshal(ranks, &text)
		ranks = json.RawMessage(text)
	}
	var list []json.RawMessage
	if json.Unmarshal(ranks, &list) != nil {
		w.line(1, "档位表（item_price_rank）："+r.priceValue(setting["item_price_rank"], hasKey(setting, "item_price_rank")))
	} else {
		w.line(1, fmt.Sprintf("档位表（item_price_rank，下标就是作品的 price_rank）：%d 档", len(list)))
		for i, it := range list {
			o, ok := jsonObject(it)
			if !ok {
				w.line(2, fmt.Sprintf("%d → %s", i, r.priceValue(it, true)))
				continue
			}
			var rest []string
			for _, k := range sortedKeys(keysOf(o)) {
				if k != "price" {
					rest = append(rest, k+" "+r.priceValue(o[k], true))
				}
			}
			line := fmt.Sprintf("%d → %s", i, r.priceValue(o["price"], hasKey(o, "price")))
			if len(rest) > 0 {
				line += "（" + strings.Join(rest, "；") + "）"
			}
			w.line(2, line)
		}
	}
	tip := "没有这个键"
	if v, has := setting["adjust_price_tip"]; has {
		tip = r.priceFull(v)
	}
	w.line(1, "adjust_price_tip："+tip)
	for _, k := range []string{"price_rank_change_cd_count", "price_rank_change_cd_day"} {
		w.line(1, k+"："+r.priceValue(setting[k], hasKey(setting, k)))
	}
	var named []string
	for _, k := range sortedKeys(keysOf(setting)) {
		if settingPriceName.MatchString(k) && !slices.Contains([]string{"item_price_rank", "adjust_price_tip", "price_rank_change_cd_count",
			"price_rank_change_cd_day"}, k) {
			named = append(named, k)
		}
	}
	w.line(1, fmt.Sprintf("名字里含 price、cd 的别的设置项（%d 个）：%s", len(named), listOr(named)))
	for _, k := range named {
		w.line(2, k+"："+r.priceValue(setting[k], true))
	}
}

// priceValue 写一个照写的取值："原值（JSON 类型）"。没有这个键、null 照写；字符串超过 60 个字截断；带 :// 的当地址，只写主机；
// 对象、数组写形状与长度。写出来的原值登记放行（详情里 6 位以上的数字、长串都进了复查表，不放行会被换成 ***）。
func (r *worksRun) priceValue(raw json.RawMessage, has bool) string {
	if !has {
		return "没有这个键"
	}
	raw = bytes.TrimSpace(raw)
	switch t := jsonType(raw); t {
	case "null":
		return "null"
	case "真假", "数字":
		return r.red.show(string(raw)) + "（" + t + "）"
	case "字符串":
		var s string
		_ = json.Unmarshal(raw, &s)
		if strings.Contains(s, "://") {
			host := "认不出主机"
			if h := hostOf(s); h != "" {
				host = "主机 " + h
			}
			return fmt.Sprintf("地址（%s，%d 字）（字符串）", host, utf8.RuneCountInString(s))
		}
		r.red.show(s)
		if rs := []rune(s); len(rs) > priceValueRunes {
			return fmt.Sprintf("%q…（字符串，%d 字，截断了）", string(rs[:priceValueRunes]), len(rs))
		}
		return strconv.Quote(s) + "（字符串）"
	case "对象":
		o, _ := jsonObject(raw)
		return fmt.Sprintf("对象，键 %d 个：%s", len(o), listOr(sortedKeys(keysOf(o))))
	case "数组":
		var list []json.RawMessage
		_ = json.Unmarshal(raw, &list)
		kinds := map[string]bool{}
		for _, e := range list {
			kinds[jsonType(e)] = true
		}
		return fmt.Sprintf("数组 %d 项（元素：%s）", len(list), listOr(sortedKeys(kinds)))
	default:
		return t
	}
}

// priceFull 是公开配置里的一段说明文字（adjust_price_tip）：字符串照原文全写；别的同 priceValue。
func (r *worksRun) priceFull(raw json.RawMessage) string {
	if jsonType(raw) != "字符串" {
		return r.priceValue(raw, true)
	}
	var s string
	_ = json.Unmarshal(raw, &s)
	return strconv.Quote(r.red.show(s)) + "（字符串）"
}

// priceEmpty：没有活动 / 没开的写法——空串、"0"、0、false、null、空数组、空对象（同平台改价时的保守判断，外加两种空容器）。
func priceEmpty(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	switch string(raw) {
	case `""`, `"0"`, "0", "false", "null", "[]", "{}":
		return true
	}
	return false
}

// priceTime 认一个时刻：秒或毫秒的时间戳（数字或数字串），或者认得出的时间字符串。
func priceTime(raw json.RawMessage) (time.Time, bool) {
	if n, ok := jsonInt(raw); ok {
		switch {
		case n >= 1e12 && n < 1e13:
			return time.UnixMilli(n), true
		case n >= 1e9 && n < 1e10:
			return time.Unix(n, 0), true
		}
		return time.Time{}, false
	}
	return shipTime(raw)
}
