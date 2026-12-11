package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"arris/internal/netease"
)

// ───── 认新作品用的指纹（--works 作品ID --works-marks，0.8.6，只发 GET）─────
//
// 平台在新建结果不明之后，读新出现的作品的详情，拿资源包的 md5 和各文件的地址跟自己上传时的回执比，认"是不是我建的那件"
// （internal/submissions 的核对）。这靠两个没核实的前提：① 详情里 res[].res_info.res_md5 / cdn_info.res_md5 就是上传的那个文件
// 的 md5；② 详情里 channel[].channel_url、video_info_list[].url / cover、corp_proof_image 就是回执里的 url（整串逐字相同）。原值
// （地址、md5）不能进报告，所以报告里写指纹：SHA-256(原文) 的前 16 位十六进制（md5 先转小写；地址原样整串，不做任何规整），主会话
// 在服务器上对回执里的值用同样的算法算一遍来比。请求：手机版作品列表 1 个、这件的详情 1 个（不带尾斜杠回 308 时多 1 个），最多 3 个。

const worksMarksRequests = 3

// fingerprint 是原文的指纹：SHA-256 的前 16 位十六进制。
func fingerprint(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])[:16]
}

// imgSrc 认 info（HTML）里 <img> 的 src：双引号、单引号、不带引号三种写法。
var imgSrc = regexp.MustCompile(`(?is)<img\b[^>]*?\ssrc\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))`)

func (r *worksRun) marksSection(ctx context.Context, w *textWriter) {
	id := r.opt.ids[0]
	w.line(0, fmt.Sprintf("这次只读一件作品（%s）里认新作品要用的值，写指纹（--works-marks）：手机版的作品列表 1 个请求、这件的详情 1 个，最多 %d 个请求，全是 GET。",
		maskID(id), worksMarksRequests))
	w.line(0, "指纹 = SHA-256(原文) 的前 16 位十六进制。md5 先转小写再算；地址原样整串算（不去空白、不解码、不改大小写、不去查询串）。"+
		"在服务器上对回执里的值同样算一遍来比：地址 printf %s \"<原文>\" | sha256sum | cut -c1-16；md5 printf %s \"<md5>\" | tr A-F a-f | sha256sum | cut -c1-16。")
	w.blank()
	r.readPE(ctx, w)
	if pe := r.lists[netease.PlatformPE]; pe != nil {
		found := false
		for _, row := range pe.Rows {
			if orderID(row["item_id"]) == id {
				found = true
				w.line(1, fmt.Sprintf("列表行：status %s、item_real_status %s、pri_type %s", r.cellText(row, "status"), r.cellText(row, "item_real_status"),
					r.cellText(row, "pri_type")))
			}
		}
		if !found {
			w.line(1, "列表行：这个账号的手机版作品列表里没有它")
		}
	}
	raw, err := r.detail(ctx, netease.PlatformPE, id)
	if err != nil {
		w.line(0, "详情没拿到："+r.errText(err))
		return
	}
	d, ok := jsonObject(raw)
	if !ok {
		w.line(0, "详情不是对象")
		return
	}
	w.blank()
	r.marksRes(w, d["res"])
	w.blank()
	r.marksChannels(w, d["channel"])
	w.blank()
	r.marksVideos(w, d["video_info_list"])
	w.blank()
	r.marksTopAddresses(w, d)
	w.blank()
	r.marksInfoImages(w, d["info"])
}

// strOf 取字符串值：没有这个键、null、空串、不是字符串各自说明。
func strOf(raw json.RawMessage, has bool) (string, string) {
	switch {
	case !has:
		return "", "没有这个键"
	case jsonType(raw) == "null":
		return "", "null"
	case jsonType(raw) != "字符串":
		return "", "不是字符串（" + jsonType(raw) + "）"
	}
	var s string
	_ = json.Unmarshal(raw, &s)
	if s == "" {
		return "", "空串"
	}
	return s, ""
}

// md5Mark 是一个 md5 的指纹（先转小写）。
func (r *worksRun) md5Mark(raw json.RawMessage, has bool) string {
	s, why := strOf(raw, has)
	if why != "" {
		return "没有（" + why + "）"
	}
	r.red.secret(s)
	note := ""
	if s != strings.ToLower(s) {
		note = "，原文里有大写"
	}
	return fmt.Sprintf("%s（%d 个字符%s）", fingerprint(strings.ToLower(s)), utf8.RuneCountInString(s), note)
}

// addrMark 是一个地址的指纹、主机、扩展名、查询串的参数名。
func (r *worksRun) addrMark(raw json.RawMessage, has bool) string {
	s, why := strOf(raw, has)
	if why != "" {
		return "没有（" + why + "）"
	}
	r.red.secret(s)
	parts := []string{"指纹 " + fingerprint(s)}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return parts[0] + fmt.Sprintf("；不是带主机的地址（%d 个字符）", utf8.RuneCountInString(s))
	}
	parts = append(parts, "主机 "+u.Host)
	if ext := path.Ext(u.Path); ext != "" && len(ext) <= 8 {
		parts = append(parts, "扩展名 "+ext)
	} else {
		parts = append(parts, "路径没有扩展名")
	}
	if u.RawQuery == "" {
		parts = append(parts, "没有查询串")
	} else {
		parts = append(parts, "有查询串：参数 "+strings.Join(queryNames(u.RawQuery), "、"))
	}
	if u.Fragment != "" {
		parts = append(parts, "带 # 片段")
	}
	return strings.Join(parts, "；")
}

// queryParamName 是照写的参数名：常见的字母数字写法（含 &amp; 没解开时留下的 amp;）；别的只写字数。
var queryParamName = regexp.MustCompile(`^[0-9A-Za-z_.\-;\[\]]{1,32}$`)

// queryNames 是查询串里的参数名（按 & 原样切开，不用 url.Query：它会丢掉带分号的项），去重、排序；值一律不写。
func queryNames(rawQuery string) []string {
	var names []string
	for _, p := range strings.Split(rawQuery, "&") {
		if p == "" {
			continue
		}
		k, _, _ := strings.Cut(p, "=")
		if un, err := url.QueryUnescape(k); err == nil {
			k = un
		}
		switch {
		case k == "":
			k = "（空的参数名）"
		case !queryParamName.MatchString(k):
			k = fmt.Sprintf("（%d 个字符的参数名）", utf8.RuneCountInString(k))
		}
		if !slices.Contains(names, k) {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	return names
}

// looksLikeAddr：值本身是一个地址（http://、https:// 或 // 开头）。info 这种 HTML 里夹着地址的不算，<img> 另有一节。
func looksLikeAddr(s string) bool {
	l := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://") || strings.HasPrefix(l, "//")
}

func objectsOf(raw json.RawMessage) ([]map[string]json.RawMessage, string) {
	switch jsonType(raw) {
	case "数组":
	case "空":
		return nil, "没有这个键"
	default:
		return nil, jsonType(raw)
	}
	var list []map[string]json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return nil, "数组里不全是对象"
	}
	return list, ""
}

func (r *worksRun) marksRes(w *textWriter, raw json.RawMessage) {
	list, why := objectsOf(raw)
	if why != "" {
		w.line(0, "res："+why)
		return
	}
	w.line(0, fmt.Sprintf("res：%d 项", len(list)))
	for i, e := range list {
		name, nameWhy := strOf(e["res_name"], hasKey(e, "res_name"))
		nameText := "res_name " + nameWhy
		if nameWhy == "" {
			r.red.secret(name)
			nameText = fmt.Sprintf("res_name %d 字", utf8.RuneCountInString(name))
		}
		w.line(1, fmt.Sprintf("res[%d]：%s；res_id %s", i, nameText, scalarOr(e["res_id"])))
		for _, k := range []string{"res_info", "cdn_info"} {
			o, ok := jsonObject(e[k])
			switch {
			case !hasKey(e, k):
				w.line(2, k+"：没有这个键")
			case !ok:
				w.line(2, k+"："+jsonType(e[k]))
			default:
				line := k + ".res_md5：" + r.md5Mark(o["res_md5"], hasKey(o, "res_md5"))
				if size, has := o["res_size"]; has {
					line += "；res_size " + r.sizeOf(size)
				}
				w.line(2, line+"；键："+strings.Join(sortedKeys(keysOf(o)), "、"))
			}
		}
	}
}

func (r *worksRun) marksChannels(w *textWriter, raw json.RawMessage) {
	list, why := objectsOf(raw)
	if why != "" {
		w.line(0, "channel："+why)
		return
	}
	w.line(0, fmt.Sprintf("channel：%d 项", len(list)))
	for _, e := range list {
		w.line(1, fmt.Sprintf("channel_id %s（version %s）：channel_url %s", scalarOr(e["channel_id"]), scalarOr(e["version"]),
			r.addrMark(e["channel_url"], hasKey(e, "channel_url"))))
	}
}

func (r *worksRun) marksVideos(w *textWriter, raw json.RawMessage) {
	list, why := objectsOf(raw)
	if why != "" {
		w.line(0, "video_info_list："+why)
		return
	}
	w.line(0, fmt.Sprintf("video_info_list：%d 项", len(list)))
	for i, e := range list {
		w.line(1, fmt.Sprintf("第 %d 项（size %s）：", i, r.sizeOf(e["size"])))
		w.line(2, "url："+r.addrMark(e["url"], hasKey(e, "url")))
		w.line(2, "cover："+r.addrMark(e["cover"], hasKey(e, "cover")))
	}
}

// marksTopAddresses 写 corp_proof_image，以及详情顶层别的值本身是地址（字符串，http(s):// 或 // 开头）的键。
func (r *worksRun) marksTopAddresses(w *textWriter, d map[string]json.RawMessage) {
	w.line(0, "corp_proof_image："+r.addrMark(d["corp_proof_image"], hasKey(d, "corp_proof_image")))
	var others []string
	for _, k := range sortedKeys(keysOf(d)) {
		if k == "corp_proof_image" {
			continue
		}
		if s, why := strOf(d[k], true); why == "" && looksLikeAddr(s) {
			others = append(others, k)
		}
	}
	if len(others) == 0 {
		w.line(0, "详情顶层别的像地址的键：没有")
		return
	}
	w.line(0, "详情顶层别的像地址的键："+strings.Join(others, "、"))
	for _, k := range others {
		w.line(1, k+"："+r.addrMark(d[k], true))
	}
}

// marksInfoImages 写 info（HTML）里 <img src> 的个数和每个 src 的指纹、主机。src 照 HTML 里的原文算；里面有 HTML 实体（&amp; 这类）
// 时另给解了实体之后的指纹。
func (r *worksRun) marksInfoImages(w *textWriter, raw json.RawMessage) {
	info, why := strOf(raw, raw != nil)
	if why != "" {
		w.line(0, "info 里的 <img>：没有 info（"+why+"）")
		return
	}
	r.red.secret(info)
	matches := imgSrc.FindAllStringSubmatch(info, -1)
	w.line(0, fmt.Sprintf("info 里的 <img>：%d 个", len(matches)))
	for i, m := range matches {
		src := m[1] + m[2] + m[3]
		quoted, _ := json.Marshal(src)
		line := r.addrMark(quoted, true)
		if un := html.UnescapeString(src); un != src {
			r.red.secret(un)
			line += "；解了 HTML 实体之后的指纹 " + fingerprint(un)
		}
		w.line(1, fmt.Sprintf("第 %d 个 src：%s", i+1, line))
	}
}

// sizeOf 是文件大小（字节数）：数字照写并放行。读详情时 6 位以上的数字都记进了复查表（redactor.walk），不放行的话报告里的
// 大小会被换成 ***（0.8.6 的毛病：res_size 和视频的 size 各一处）。文件大小不是敏感内容。不是数字的同 scalarOr。
func (r *worksRun) sizeOf(raw json.RawMessage) string {
	s := scalarOr(raw)
	if jsonType(raw) == "数字" {
		r.red.show(s)
	}
	return s
}

// scalarOr 是数字、真假、null 照写；别的写类型。
func scalarOr(raw json.RawMessage) string {
	switch t := jsonType(raw); t {
	case "数字", "真假", "null":
		return string(raw)
	case "空":
		return "（缺）"
	case "字符串":
		var s string
		_ = json.Unmarshal(raw, &s)
		if len(s) <= 12 && worksSafeText.MatchString(s) {
			return fmt.Sprintf("%q", s)
		}
		return fmt.Sprintf("字符串（%d 个字符）", utf8.RuneCountInString(s))
	default:
		return t
	}
}
