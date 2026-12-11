package submissions

// r12 复查三（评 1d13596）的修复（b89）：回执的检查再收紧（R1 图片尺寸、R3 授权证明的主机、R4 资源包必须有 md5）、回执的年龄。

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"arris/internal/netease"
)

// 原 TestR12ReceiptRelaxation：图片回执的 picSize 和入库时的宽高不一样 → 重传；授权证明的地址不在白名单 → 失败；资源包的回执没有
// md5 → 重传。图片的主机、视频的形状照旧放宽（只要 https 地址、正数 fsize）。
func TestReceiptChecksTightened(t *testing.T) {
	meta, _ := json.Marshal(imageMeta{Format: "png", Width: 992, Height: 558})
	img := sendFile{File: File{Name: "1.png", Role: RoleImage, Size: 200000, Meta: meta}, FileType: "image"}
	proof := sendFile{File: File{Name: "授权.png", Role: RoleProof, Meta: meta}, FileType: "image"}
	video := sendFile{File: File{Name: "v.mp4", Role: RoleVideo, Size: 9000000}, FileType: "video"}
	zip := sendFile{File: File{Name: "a.zip", Role: RolePackage}, FileType: "zip_package"}
	for _, c := range []struct {
		name         string
		f            sendFile
		body         string
		retry, fatal string
	}{
		{"图片尺寸不对", img, `{"url":"https://x19.fp.ps.netease.com/file/a","fsize":1,"picSize":[1,1]}`, "图片尺寸 1×1 和传出去的 992×558 不一样", ""},
		{"图片尺寸对", img, `{"url":"https://x19.fp.ps.netease.com/file/a","fsize":1,"picSize":[992,558]}`, "", ""},
		{"图片宽高对调（r14：算对）", img, `{"url":"https://x19.fp.ps.netease.com/file/a","fsize":1,"picSize":[558,992]}`, "", ""},
		{"图片没有 picSize", img, `{"url":"https://x19.fp.ps.netease.com/file/a","fsize":1}`, "", ""},
		{"图片在别的 https 主机", img, `{"url":"https://example.org/a","fsize":5,"picSize":[992,558]}`, "", ""},
		{"授权证明在别的主机", proof, `{"url":"https://example.org/a","fsize":5,"picSize":[992,558]}`, "", "授权证明「授权.png」的回执里的地址不在白名单里"},
		{"授权证明在白名单里", proof, `{"url":"https://x19.fp.ps.netease.com/file/p","fsize":5,"picSize":[992,558]}`, "", ""},
		{"视频没有 fsize", video, `{"url":"https://vod.example.126.net/a","mime":"video/mp4"}`, "回执里的 fsize 不是正数", ""},
		{"视频照常", video, `{"url":"https://x19.fp.ps.netease.com/file/v","fsize":9000000}`, "", ""},
		{"资源包没有 md5", zip, `{"url":"https://pfp.ps.netease.com/x","fsize":10}`, "资源包的回执里没有 md5", ""},
		{"资源包 md5 对", zip, `{"url":"https://pfp.ps.netease.com/x","fsize":10,"md5":"ABC"}`, "", ""},
	} {
		rec, _ := netease.ReceiptOf(c.body, c.f.FileType, "s")
		retry, fatal := checkReceipt(c.f, rec, c.body, "abc")
		if !strings.Contains(retry, c.retry) || (c.retry == "") != (retry == "") || !strings.Contains(fatal, c.fatal) || (c.fatal == "") != (fatal == "") {
			t.Errorf("%s：retry=%q fatal=%q", c.name, retry, fatal)
		}
	}
}

// R1、R4 走一遍发送：图片回执的尺寸对不上、资源包回执没有 md5 → 换凭证重传 3 次都这样 upload_failed，回执不存。
func TestReceiptMismatchFailsUpload(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	se.ne.mu.Lock()
	se.ne.badPicSize = true
	se.ne.mu.Unlock()
	se.mustSend(v.ID, true)
	se.run()
	if v = se.get(se.op, v.ID); v.State != StateFailed || v.Send.ErrorCode != "upload_failed" || !strings.Contains(v.Send.Reason, "尺寸") {
		t.Fatalf("尺寸：%s %+v", v.State, v.Send)
	}
	se2 := newSendEnv(t)
	w := se2.approvedNew(newOpts{free: true})
	se2.ne.mu.Lock()
	se2.ne.noMD5 = map[string]bool{"zip": true}
	se2.ne.mu.Unlock()
	se2.mustSend(w.ID, true)
	se2.run()
	rec, _ := loadReceipts(se2.ctx, se2.conn, w.ID)
	if w = se2.get(se2.op, w.ID); w.State != StateFailed || w.Send.ErrorCode != "upload_failed" || !strings.Contains(w.Send.Reason, "没有 md5") ||
		len(se2.ne.uploaded()) != maxUploadAttempts || len(rec[w.ID]) != 0 {
		t.Fatalf("没有 md5：%s %+v", w.State, w.Send)
	}
}

// 回执的年龄：send 和预览给出最早一份回执的时刻和"在这之前确认有效"；超过 2 小时点确认 → 409 receipts_stale（在身份确认之前回答），
// 回执作废、状态收成发送失败（receipts_stale）；重新发往网易重传全部，照常写。
func TestReceiptsStale(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	se.mustSend(v.ID, true)
	se.run()
	v = se.get(se.op, v.ID)
	p, _ := se.s.Preview(se.ctx, se.op, v.ID)
	if v.Send.ReceiptsOldestAt == nil || v.Send.ReceiptsValidUntil == nil || *v.Send.ReceiptsValidUntil != *v.Send.ReceiptsOldestAt+int64(ReceiptMaxAge/time.Second) ||
		p.ReceiptsValidUntil == nil || *p.ReceiptsValidUntil != *v.Send.ReceiptsValidUntil {
		t.Fatalf("回执的时刻：%+v %+v", v.Send, p.ReceiptsValidUntil)
	}
	first := len(se.ne.uploaded())
	se.clock.Advance(ReceiptMaxAge + time.Second)
	err := se.s.CheckSendAction(se.ctx, se.op, v.ID, v.Revision, SendActionCommit)
	wantCode(t, err, "receipts_stale")
	rec, _ := loadReceipts(se.ctx, se.conn, v.ID)
	if v = se.get(se.op, v.ID); v.State != StateFailed || v.Send.ErrorCode != "receipts_stale" || len(rec[v.ID]) != 0 || se.ne.writeCount() != 0 ||
		v.Send.ReceiptsOldestAt != nil || !v.Can.Send {
		t.Fatalf("太旧：%s %+v", v.State, v.Send)
	}
	se.mustSend(v.ID, false)
	se.run()
	if v = se.get(se.op, v.ID); v.State != StateSent || len(se.ne.uploaded()) != 2*first || se.ne.writeCount() != 1 {
		t.Fatalf("重新发：%s %+v", v.State, v.Send)
	}
	// 发送开始时已经太旧的回执不沿用（取消之后隔了很久再发）。
	w := se.approvedNew(newOpts{free: true})
	se.mustSend(w.ID, true)
	se.run()
	w = se.get(se.op, w.ID)
	if _, err := se.s.CancelSend(se.ctx, se.op, w.ID, w.Revision); err != nil {
		t.Fatal(err)
	}
	se.clock.Advance(ReceiptMaxAge + time.Second)
	before := len(se.ne.uploaded())
	se.mustSend(w.ID, false)
	se.run()
	if w = se.get(se.op, w.ID); w.State != StateSent || len(se.ne.uploaded())-before != first {
		t.Fatalf("取消之后再发：%s %+v，传了 %d 个", w.State, w.Send, len(se.ne.uploaded())-before)
	}
}
