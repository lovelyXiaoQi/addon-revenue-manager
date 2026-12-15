package netease

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestPromotionImageReceipt(t *testing.T) {
	for _, size := range [][2]int{{992, 475}, {1880, 900}, {470, 225}, {1000, 479}} {
		if !promotionRatio(size[0], size[1]) {
			t.Errorf("同比例宣传图应可用 %v", size)
		}
	}
	if promotionRatio(992, 558) || promotionRatio(450, 940) {
		t.Fatal("不能把未经裁剪的错误比例回执用于申请")
	}
	const link = "https://x19.fp.ps.netease.com/file/demo"
	const receipt = `{"url":"https://x19.fp.ps.netease.com/file/demo","fsize":321,"mime":"image/png","picSize":[940,450]}`
	r := UploadResult{WriteResult: WriteResult{Outcome: WriteOK}, JSON: receipt, Sent: 234, Signature: "sig"}
	if url, ok := PromotionImageURL(&r, 234); !ok || url != link {
		t.Fatal("重编码后文件字节变了，尺寸正确时应能用")
	}
	// 文件服务给 PNG 和 JPEG 都可能附加 charset=binary。图片重编码后的体积可以不同。
	for _, mime := range []string{"image/png; charset=binary", "image/jpeg; charset=binary", "IMAGE/PNG; Charset=Binary", `image/jpeg; charset="binary"`} {
		v := r
		v.JSON = fmt.Sprintf(`{"url":%q,"mime":%q,"fsize":814512,"picSize":[1880,900]}`, link, mime)
		if got, ok := PromotionImageURL(&v, 234); !ok || got != link {
			t.Errorf("合法回执未通过 %q", mime)
		}
	}
	for _, bad := range []string{
		"http://x19.fp.ps.netease.com/file/x", "https://fp.ps.netease.com.example.com/file/x", "https://user@fp.ps.netease.com/file/x",
		"https://x19.fp.ps.netease.com:8443/file/a", "https://pfp.ps.netease.com/file/x", "https://fp.ps.netease.com/file/", "https://fp.ps.netease.com/file/a?token=demo",
		"https://fp.ps.netease.com/file/%2E%2E/a", "https://fp.ps.netease.com/file/a#b", "https://fp.ps.netease.com/path/a",
	} {
		if validPromotionURL(bad) {
			t.Error("错误的图片链接被接受", bad)
		}
	}
	for _, tc := range []struct{ from, to string }{
		{"321", "0"}, {"321", "10485761"}, {"940,450", "450,940"}, {"940,450", "940"}, {"picSize", "size"}, {"image/png", "application/javascript"}, {"https:", "ftp:"},
		{"image/png", "image/png-malformed; charset=binary"}, {"image/png", "image/png;broken"},
		{"image/png", "text/html; image=image/png"}, {"image/png", "image/svg+xml; charset=binary"},
	} {
		v := r
		v.JSON = strings.ReplaceAll(v.JSON, tc.from, tc.to)
		if _, ok := PromotionImageURL(&v, 234); ok {
			t.Error(tc)
		}
	}
	for _, change := range []func(*UploadResult){
		func(v *UploadResult) { v.Signature = "" }, func(v *UploadResult) { v.Sent = 230 }, func(v *UploadResult) { v.Outcome = WriteRejected },
	} {
		v := r
		change(&v)
		if _, ok := PromotionImageURL(&v, 234); ok {
			t.Error("接受了错误的回执")
		}
	}
}

func TestPromotionImageSafeErrors(t *testing.T) {
	// 失败原因可进入操作历史，不能带上文件地址、回执正文、响应头或服务端错误。
	const raw = `{"url":"https://x19.fp.ps.netease.com/file/PRIVATE","mime":"image/png; charset=binary","picSize":[1880,900],"fsize":123,"md5":"PRIVATE"}`
	base := UploadResult{WriteResult: WriteResult{Outcome: WriteOK, HTTPStatus: 200, Reason: "PRIVATE", Msg: "PRIVATE"},
		JSON: raw, Sent: 432, Signature: "PRIVATE"}
	for _, tc := range []struct {
		change func(*UploadResult)
		want   string
	}{
		{func(v *UploadResult) { v.HTTPStatus = 403; v.Outcome = WriteRejected }, "HTTP 403"},
		{func(v *UploadResult) { v.Outcome = WriteRejected }, "拒绝"},
		{func(v *UploadResult) { v.Sent-- }, "未完整传输"},
		{func(v *UploadResult) { v.Signature = ""; v.Outcome = WriteUnknown }, "缺少签名"},
		{func(v *UploadResult) { v.JSON = strings.Replace(raw, "image/png", "text/PRIVATE", 1) }, "格式无效"},
		{func(v *UploadResult) { v.JSON = strings.Replace(raw, "1880", "900", 1) }, "尺寸"},
		{func(v *UploadResult) { v.JSON = strings.Replace(raw, "https:", "http:", 1) }, "地址"},
		{func(v *UploadResult) { v.JSON = strings.Replace(raw, "123", "0", 1) }, "大小"},
	} {
		v := base
		tc.change(&v)
		link, err := CheckPromotionImage(&v, 432)
		if link != "" || err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "PRIVATE") {
			t.Errorf("预期受控提示 %q，实际 %v", tc.want, err)
		}
	}
}

func TestPromotionReplyClassification(t *testing.T) {
	for _, tc := range []struct {
		data    string
		outcome WriteOutcome
		repeat  bool
		id      string
	}{
		{`{"repeat_application":true}`, WriteOK, true, ""},
		{`{"repeat_application":false,"application_id":4600000000000000001}`, WriteOK, false, "4600000000000000001"},
		{`{}`, WriteOK, false, ""},
		{`null`, WriteUnknown, false, ""},
		{`{"repeat_application":"true"}`, WriteUnknown, false, ""},
		{`{"repeat_application":true,"application_id":"a"}`, WriteUnknown, false, ""},
		{`{"repeat_application":false,"application_id":"x/y"}`, WriteUnknown, false, ""},
		{`{"application_id":false}`, WriteUnknown, false, ""},
	} {
		got := PromotionReplyOf(&WriteResult{Outcome: WriteOK, Data: json.RawMessage(tc.data)})
		if got.Outcome != tc.outcome || got.Repeat != tc.repeat || got.ID != tc.id {
			t.Fatal(tc, got)
		}
	}
	for _, v := range []WriteOutcome{WriteNotLoggedIn, WriteUnknown, WriteRejected, WriteNotSent} {
		if got := PromotionReplyOf(&WriteResult{Outcome: v, Data: json.RawMessage(`{"repeat_application":true}`)}); got.Outcome != v || got.Repeat {
			t.Fatal(got)
		}
	}
}

func TestPromotionGateAndTip(t *testing.T) {
	for _, tc := range []struct {
		limit        string
		limited, bad bool
	}{
		{"null", false, false}, {`{}`, false, false}, {`{"pe_apply":false}`, false, false}, {`{"pe_apply":"暂不可用"}`, true, false}, {`{"pe_apply":true}`, true, false}, {`["unexpected"]`, false, true},
	} {
		f, c, _ := newFakeNetEase(t)
		f.on("/promotion-banner/setting/", reply(fmt.Sprintf(`{"status":"ok","data":{"user":{"limit":%s}}}`, tc.limit)))
		got, err := c.PromotionGate(t.Context(), loggedIn(t))
		if (err != nil) != tc.bad || got.Limited != tc.limited {
			t.Fatal(tc, got, err)
		}
	}
	for _, bad := range []string{`{}`, `{"setting":{}}`, `{"setting":{"apply_tip":"  "}}`, `{"setting":{"apply_tip":"{{unknown}}"}}`} {
		f, c, _ := newFakeNetEase(t)
		f.on("/setting/common/", reply(`{"status":"ok","data":`+bad+`}`))
		if _, err := c.PromotionApplyTip(t.Context(), loggedIn(t)); err == nil {
			t.Error(bad)
		}
	}
}

func TestPromotionApplyRefusesInvalidBodies(t *testing.T) {
	p := PromotionApply{ItemID: "4600000000000000001", Start: 1797782400, Feature: "特色", Activity: "活动", Update: "更新", ImageURL: "https://x19.fp.ps.netease.com/file/demo"}
	if _, err := p.Body(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*PromotionApply){
		func(x *PromotionApply) { x.Feature = "\n" }, func(x *PromotionApply) { x.Update = "" }, func(x *PromotionApply) { x.Activity = " " },
		func(x *PromotionApply) { x.Start++ }, func(x *PromotionApply) { x.Start += 86400 }, func(x *PromotionApply) { x.ItemID = "1" },
		func(x *PromotionApply) { x.ImageURL = "https://example.com/file/demo" },
	} {
		x := p
		change(&x)
		if _, err := x.Body(); err == nil {
			t.Error("缺字段或日期错误也能生成申请正文")
		}
	}
}
