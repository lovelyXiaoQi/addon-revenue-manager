package main

import (
	"net/url"
	"os"
	"strings"
	"testing"
)

// --works 作品ID --works-marks：只读（作品列表 + 详情，不超过 3 个 GET），认新作品要用的值只写指纹 = SHA-256(原文) 的前 16 位；
// md5 先转小写（大小写不同的同一个 md5 指纹一样），地址原样整串（带查询串的照算）；有 / 没有各键照写；原值不进报告。
func TestWorksMarks(t *testing.T) {
	tr := newTestRun(t)
	tr.write(t, cookieFileName, "NTES_SESS=SESS-SECRET-1")
	const id = "4690000000000004321"
	const (
		md5Upper = "ABCDEF0123456789ABCDEF0123456789"
		chURL    = "https://x19.fp.ps.netease.com/file/PATH-SECRET-1.png?sign=SIG-SECRET&t=1"
		vidURL   = "https://x19.fp.ps.netease.com/file/VID-SECRET.mp4"
		coverURL = "https://x19.fp.ps.netease.com/file/COVER-SECRET.jpg?x=1"
		proofURL = "https://x19.fp.ps.netease.com/file/PROOF-SECRET.png"
		preURL   = "https://x19.fp.ps.netease.com/file/PRE-SECRET.mp4"
		img1     = "https://x19.fp.ps.netease.com/file/IMG1-SECRET.png"
		img2     = "https://h.example/IMG2-SECRET.png?a=1&amp;b=2"
	)
	info := `<p>简介SECRET</p><img src="` + img1 + `"><img class='a' src='` + img2 + `'>`
	tr.fake.itemLists = map[string]string{"/items/categories/pe/": `{"status":"ok","data":{"count":1,"item":[{"item_id":"` + id +
		`","item_name":"作品SECRET","status":"init","item_real_status":99,"pri_type":2}]}}`}
	tr.fake.custom = func(path string, q url.Values) (string, bool) {
		if path != "/items/categories/pe/"+id {
			return "", false
		}
		return `{"status":"ok","data":{"item_id":"` + id + `","item_name":"作品SECRET","info":` + jsonText(info) + `,` +
			`"res":[{"res_id":11,"res_name":"包SECRET.zip","res_info":{"res_md5":"` + md5Upper + `","res_size":12345678},` +
			`"cdn_info":{"res_md5":"` + strings.ToLower(md5Upper) + `","cdn_url":"https://x19.gph.netease.com/CDN-SECRET.zip"}},` +
			`{"res_id":12,"res_name":"","res_info":null}],` +
			`"channel":[{"channel_id":3,"version":"2","channel_url":"` + chURL + `"},{"channel_id":5,"channel_url":""},{"channel_id":6}],` +
			`"video_info_list":[{"url":"` + vidURL + `","cover":"` + coverURL + `","size":104857600}],` +
			`"corp_proof_image":"` + proofURL + `","pre_review_video":"` + preURL + `","item_version":"0.1"}}`, true
	}
	if code := tr.run(t, "--works", id, "--works-marks"); code != exitOK {
		t.Fatalf("%d %s", code, tr.stderr.String())
	}
	r := tr.worksReport(t)
	if os.Getenv("NEPROBE_DUMP") != "" {
		t.Log(r)
	}
	if len(tr.fake.paths) > 3 || len(tr.fake.paths) != 2 {
		t.Fatalf("请求：%v", tr.fake.paths)
	}
	for _, m := range tr.fake.methods {
		if m != "GET" {
			t.Fatalf("有 %s 请求", m)
		}
	}
	lower := fingerprint(strings.ToLower(md5Upper))
	for _, want := range []string{
		"printf %s \"<原文>\" | sha256sum | cut -c1-16", "tr A-F a-f",
		"列表行：status init、item_real_status 99、pri_type 2",
		"res：2 项", "res[0]：res_name 11 字；res_id 11",
		// 0.8.7：文件大小是 6 位以上的数字（读详情时进了复查表），照写不换成 ***。
		"res_info.res_md5：" + lower + "（32 个字符，原文里有大写）；res_size 12345678",
		"cdn_info.res_md5：" + lower + "（32 个字符）",
		"res[1]：res_name 空串；res_id 12", "res_info：null", "cdn_info：没有这个键",
		"channel_id 3（version \"2\"）：channel_url 指纹 " + fingerprint(chURL) + "；主机 x19.fp.ps.netease.com；扩展名 .png；有查询串：参数 sign、t",
		"channel_id 5（version （缺））：channel_url 没有（空串）", "channel_id 6（version （缺））：channel_url 没有（没有这个键）",
		"第 0 项（size 104857600）：", "报告里一处也没有出现", "url：指纹 " + fingerprint(vidURL) + "；主机 x19.fp.ps.netease.com；扩展名 .mp4；没有查询串",
		"cover：指纹 " + fingerprint(coverURL) + "；主机 x19.fp.ps.netease.com；扩展名 .jpg；有查询串：参数 x",
		"corp_proof_image：指纹 " + fingerprint(proofURL),
		"详情顶层别的像地址的键：pre_review_video", "pre_review_video：指纹 " + fingerprint(preURL),
		"info 里的 <img>：2 个", "第 1 个 src：指纹 " + fingerprint(img1) + "；主机 x19.fp.ps.netease.com",
		"第 2 个 src：指纹 " + fingerprint(img2) + "；主机 h.example；扩展名 .png；有查询串：参数 a、amp;b",
		"解了 HTML 实体之后的指纹 " + fingerprint(strings.ReplaceAll(img2, "&amp;", "&")),
	} {
		if !strings.Contains(r, want) {
			t.Errorf("报告里没有 %q", want)
		}
	}
	for _, bad := range []string{"SECRET", id, md5Upper, strings.ToLower(md5Upper), "***"} {
		if strings.Contains(r, bad) {
			t.Fatalf("报告里有 %q：\n%s", bad, r)
		}
	}
	if fingerprint("abc") != "ba7816bf8f01cfea" {
		t.Fatal("指纹的算法不对")
	}
	for _, args := range [][]string{{"--works-marks"}, {"--works", "--works-marks"}, {"--works=" + id + "," + id, "--works-marks"},
		{"--works", id, "--works-marks", "--works-dlc"}, {"--works", id, "--works-marks", "--file-token"}} {
		if code := tr.run(t, args...); code != exitUsage {
			t.Errorf("%v 没拒", args)
		}
	}
}

// 详情里各键都没有、列表里也没有这件：照写"没有"，不出错；info 里夹着地址的 HTML 不算顶层地址；查询串参数名按原样切（带分号、编码过的）。
func TestWorksMarksMissing(t *testing.T) {
	tr := newTestRun(t)
	tr.write(t, cookieFileName, "NTES_SESS=SESS-SECRET-1")
	const id = "4690000000000005555"
	tr.fake.itemLists = map[string]string{"/items/categories/pe/": `{"status":"ok","data":{"count":0,"item":[]}}`}
	tr.fake.custom = func(path string, q url.Values) (string, bool) {
		if path != "/items/categories/pe/"+id {
			return "", false
		}
		return `{"status":"ok","data":{"item_id":"` + id + `","res":[],"channel":null,"corp_proof_image":"",` +
			`"info":"<p>见 https://h.example/LINK-SECRET</p>","cover":"//h.example/C-SECRET.png?x%5B0%5D=1&amp;y=2&=3"}}`, true
	}
	if code := tr.run(t, "--works", id, "--works-marks"); code != exitOK {
		t.Fatalf("%d %s", code, tr.stderr.String())
	}
	r := tr.worksReport(t)
	for _, want := range []string{
		"列表行：这个账号的手机版作品列表里没有它", "res：0 项", "channel：null", "video_info_list：没有这个键",
		"corp_proof_image：没有（空串）", "详情顶层别的像地址的键：cover",
		"cover：指纹 " + fingerprint("//h.example/C-SECRET.png?x%5B0%5D=1&amp;y=2&=3") + "；主机 h.example；扩展名 .png；有查询串：参数 amp;y、x[0]、（空的参数名）",
		"info 里的 <img>：0 个",
	} {
		if !strings.Contains(r, want) {
			t.Errorf("报告里没有 %q\n%s", want, r)
		}
	}
	if strings.Contains(r, "SECRET") {
		t.Fatalf("报告里有原文：\n%s", r)
	}
}
