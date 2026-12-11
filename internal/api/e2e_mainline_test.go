package api

// b116 主线：照今天真机上要走的顺序，一件新作品从草稿到上架、改价；另一件测试作品自测、取消自测、删除。经 HTTP 接口走，对面是
// 一个假网易（e2e_netease_test.go），后台用显式的"跑一轮"推进（e2e_env_test.go）。每一步断言接口的回答、库里的状态、假网易收到
// 的请求；失败时报"[哪一步] 期望……；实际……"。
//
// 下面这几步的网易一侧是假网易照平台的假定写的（真机没核实，第一次真用后照真机的回答改；r22）：第 5 步挂到主包时网易把名单里的残留
// 清掉；第 6 步提审要排队确认、确认后再发就生效；第 7 步预约后列表里的 appoint_online_time 是发出去的那一刻；第 8 步改价的回复与
// 改完详情的样子；第 9 步自测直接进 self_test、取消自测后 item_real_status 回 99（之后才删得掉）。这些断言守的是平台这一侧的流程，
// 对真机的写法没有说服力。

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/iam"
	"arris/internal/notify"
	"arris/internal/reviews"
	"arris/internal/submissions"
	"arris/internal/works"
)

// e2eMP4 是一段能过平台检查的 MP4（ftyp、moov 在前，1920×1080、30 秒、H.264）。
func e2eMP4() []byte {
	box := func(typ string, payload ...[]byte) []byte {
		body := bytes.Join(payload, nil)
		out := make([]byte, 8, 8+len(body))
		binary.BigEndian.PutUint32(out, uint32(8+len(body)))
		copy(out[4:], typ)
		return append(out, body...)
	}
	u32 := func(v uint32) []byte { b := make([]byte, 4); binary.BigEndian.PutUint32(b, v); return b }
	u16 := func(v uint16) []byte { b := make([]byte, 2); binary.BigEndian.PutUint16(b, v); return b }
	ftyp := box("ftyp", []byte("isom"), u32(512), []byte("isomiso2avc1mp41"))
	mvhd := box("mvhd", []byte{0, 0, 0, 0}, u32(0), u32(0), u32(1000), u32(30_000), make([]byte, 80))
	matrix := make([]byte, 36)
	binary.BigEndian.PutUint32(matrix[0:], 0x00010000)
	binary.BigEndian.PutUint32(matrix[16:], 0x00010000)
	binary.BigEndian.PutUint32(matrix[32:], 0x40000000)
	tkhd := box("tkhd", []byte{0, 0, 0, 3}, u32(0), u32(0), u32(1), u32(0), u32(30_000), make([]byte, 8), make([]byte, 8), matrix,
		u32(1920<<16), u32(1080<<16))
	visual := box("avc1", make([]byte, 6), u16(1), make([]byte, 16), u16(1920), u16(1080), make([]byte, 50))
	stbl := box("stbl", box("stsd", u32(0), u32(1), visual))
	hdlr := box("hdlr", u32(0), u32(0), []byte("vide"), make([]byte, 13))
	trak := box("trak", tkhd, box("mdia", box("mdhd", make([]byte, 24)), hdlr, box("minf", stbl)))
	return bytes.Join([][]byte{ftyp, box("moov", mvhd, trak), box("mdat", make([]byte, 1000))}, nil)
}

// draftNew 是 c（成员的令牌，或者别人的会话）建一份新建作品的草稿、经分片上传接口传齐文件（资源包、3 张宣传图、视频 + 封面、
// 授权证明、详情插图）、填好资料（钻石 300、非原创、3 个模组标签、设成主包的副包、详情里引用那张插图），返回草稿；zip 是资源包。
func (e *e2eEnv) draftNew(s *e2eStep, c *client, name string, zip []byte) submissionView {
	e.t.Helper()
	var v submissionView
	c.post("/api/submissions", map[string]any{"kind": "new", "account_id": e.acc, "platform": "pe"}).wantStatus(http.StatusOK).decode(&v)
	s.check(v.State == "draft" && v.Slots != nil && len(*v.Slots) == 4, "草稿、4 个图位（不含只有 VIP 能用的）", v)
	up := func(role, file string, data []byte, slot int) submissionFileView {
		var u uploadView
		body := map[string]any{"role": role, "name": file, "size": len(data), "sha256": hexSum(data)}
		if slot != 0 {
			body["slot"] = slot
		}
		c.post(fmt.Sprintf("/api/submissions/%d/uploads", v.ID), body).wantStatus(http.StatusOK).decode(&u)
		for off := 0; off < len(data); off += 64 << 10 {
			end := min(off+64<<10, len(data))
			c.put(fmt.Sprintf("/api/uploads/%s?offset=%d", u.UploadID, off), data[off:end]).wantStatus(http.StatusOK)
		}
		var f submissionFileView
		c.post("/api/uploads/"+u.UploadID+"/complete", nil).wantStatus(http.StatusOK).decode(&f)
		return f
	}
	up("package", name+".mcaddon", zip, 0)
	up("image", "迭代ICON.png", pngData(e.t, 992, 558), 3)
	up("image", "组件ICON.png", pngData(e.t, 1000, 1000), 5)
	up("image", "pos机.png", pngData(e.t, 900, 580), 6)
	up("video", "宣传片.mp4", e2eMP4(), 0)
	up("video_cover", "封面.png", pngData(e.t, 992, 558), 0)
	up("proof", "授权证明.png", pngData(e.t, 800, 600), 0)
	img := up("detail_image", "插图.png", pngData(e.t, 1000, 1869), 0)
	var cur submissionView
	c.get(fmt.Sprintf("/api/submissions/%d", v.ID)).wantStatus(http.StatusOK).decode(&cur)
	c.patch(fmt.Sprintf("/api/submissions/%d", v.ID), map[string]any{"revision": cur.Revision, "form": map[string]any{
		"item_name": name, "info": fmt.Sprintf(`<p>介绍</p><p><img src="arris-file:%d"></p>`, img.ID),
		"sub_type": 6, "mod_second_type": 204, "mod_version": "3.10", "label_type_list": []int{107, 106, 209},
		"tags":       []map[string]any{{"name": "生存"}, {"name": "武器"}, {"name": "科技"}},
		"price_type": "diamond", "price": 300, "price_rank": 0, "is_original": false,
		"dlc_type": "slave", "dlc_master": e2eMaster,
	}}).wantStatus(http.StatusOK).decode(&cur)
	return cur
}

func TestE2EMainline(t *testing.T) {
	e := newE2E(t)

	s := e.step("0 起点：作品列表镜像进来了、表单配置读齐了")
	s.check(e.scalar(`SELECT COUNT(*) FROM listings WHERE account_id = ?`, e.acc) == "8", "8 个上架项（主包、5 件副包、折扣、最贵的）",
		e.scalar(`SELECT COUNT(*) FROM listings WHERE account_id = ?`, e.acc))
	s.check(e.count(`SELECT COUNT(*) FROM netease_form_configs WHERE account_id = ? AND price_raw IS NOT NULL AND tags_raw IS NOT NULL`, e.acc) == 1,
		"表单配置、定价设置、默认标签表都读到了", e.acc)

	s = e.step("1 成员用令牌建草稿、传文件、填资料、提交审批")
	v := e.draftNew(s, e.tok, "齿轮工坊", zipData(t))
	s.check(len(v.Blockers) == 0, "没有 blockers", v.Blockers)
	sub := fmt.Sprintf("/api/submissions/%d", v.ID)
	e.tok.post(sub+"/submit", map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&v)
	s.check(v.State == "pending" && v.ContentDigest != "", "待审批", v.State)
	// 令牌打不了审批之后的任何接口。
	for _, r := range []*response{
		e.tok.post(sub+"/approve", map[string]any{"revision": v.Revision}),
		e.tok.post(sub+"/return", map[string]any{"revision": v.Revision, "note": "x"}),
		e.tok.get(sub + "/send/preview"),
		e.tok.post(sub+"/send", map[string]any{"revision": v.Revision}),
		e.tok.post(sub+"/send/commit", map[string]any{"revision": v.Revision}),
		e.tok.post(fmt.Sprintf("/api/works/%d/operations/preview", e.listingOf(e2eMaster)), map[string]any{"kind": "apply_review"}),
		e.tok.get(fmt.Sprintf("/api/works/%d/review", e.listingOf(e2eMaster))),
		e.tok.get("/api/flow/daily?from=2027-01-01&to=2027-01-07"), // b121：只带上传范围的令牌查不了流水
	} {
		s.check(r.status == http.StatusForbidden && codeOf(r) == "token_not_allowed", "令牌 403 token_not_allowed", string(r.body))
	}

	s = e.step("2 管理员批准（要身份确认）")
	e.bc.post(sub+"/approve", map[string]any{"revision": v.Revision}).wantError(http.StatusForbidden, "reauth_required")
	e.bc.reauth(e.boss)
	e.bc.post(sub+"/approve", map[string]any{"revision": v.Revision, "note": "可以"}).wantStatus(http.StatusOK).decode(&v)
	s.check(v.State == "approved" && v.ReviewedBy != nil && *v.ReviewedBy == e.boss.ID, "approved、批准人是管理员", v)

	s = e.step("3 发送预览")
	var p submissions.SendPreview
	e.oc.get(sub + "/send/preview").wantStatus(http.StatusOK).decode(&p)
	s.check(p.Kind == "new" && p.Path == "items/categories/pe/upload" && len(p.Blockers) == 0, "新建、没有挡住的", p.Blockers)
	s.check(len(p.Unverified) == 0, "新建的未核实清单为空", p.Unverified)
	s.check(slices.Contains(p.Warnings, "dlc_not_sent"), "dlc_not_sent 的提示", p.Warnings)
	roles := []string{}
	for _, f := range p.Files {
		roles = append(roles, f.Role)
	}
	s.check(len(p.Files) == 8, "8 个文件", roles)

	s = e.step("3 发往网易：传文件、停在待确认")
	mark := e.ne.mark()
	e.oc.post(sub+"/send", map[string]any{"revision": v.Revision, "pause_before_commit": true}).wantError(http.StatusForbidden, "reauth_required")
	e.oc.reauth(e.op)
	e.oc.post(sub+"/send", map[string]any{"revision": v.Revision, "pause_before_commit": true}).wantStatus(http.StatusOK).decode(&v)
	s.check(v.State == "sending" && v.Send != nil && v.Send.Phase == "uploading", "sending / uploading", v.Send)
	e.runSends()
	e.oc.get(sub).wantStatus(http.StatusOK).decode(&v)
	s.check(v.State == "sending" && v.Send.Phase == "awaiting_commit" && v.Send.FilesDone == 8 && v.Send.ReceiptsValidUntil != nil &&
		*v.Send.ReceiptsValidUntil > e.clock.Now().Unix(), "awaiting_commit、8 个文件传好、回执有效时刻在以后", v.Send)
	reqs := e.ne.since(mark)
	files := 0
	for _, r := range reqs {
		if r.File {
			files++
		}
		s.check(r.Method == http.MethodGet || r.File, "传文件阶段只要凭证、传文件，不写作品", r.String())
	}
	s.check(files == 8, "文件服务器收到 8 个文件", paths(reqs))
	// 图片的回执被文件服务器重新处理过（fsize 变大、md5 不是原来的、带 picSize），照样收下；资源包的回执 md5 是原样的。
	s.check(e.count(`SELECT COUNT(*) FROM submission_receipts r JOIN submission_files f ON f.id = r.file_id
		WHERE r.submission_id = ? AND r.body LIKE '%"picSize": [%' AND f.role IN ('image', 'video_cover', 'proof', 'detail_image')`, v.ID) == 6,
		"6 份图片回执带 picSize", e.count(`SELECT COUNT(*) FROM submission_receipts WHERE submission_id = ?`, v.ID))
	s.check(e.count(`SELECT COUNT(*) FROM submission_receipts r JOIN submission_files f ON f.id = r.file_id
		WHERE r.submission_id = ? AND f.role = 'package' AND r.body LIKE '%"md5": "' || ? || '"%'`, v.ID, md5Hex(zipData(t))) == 1,
		"资源包回执的 md5 是传出去的", v.ID)

	s = e.step("3 确认 → 新建")
	mark = e.ne.mark()
	e.oc.post(sub+"/send/commit", map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&v)
	e.runSends()
	e.oc.get(sub).wantStatus(http.StatusOK).decode(&v)
	writes := e.ne.writes(mark)
	s.check(len(writes) == 1 && writes[0].Path == "items/categories/pe/upload", "只发一次新建", paths(writes))
	body := decodeBody(t, writes[0].Body)
	_, hasDLC := body["dlc_info"]
	s.check(!hasDLC, "新建正文没有 dlc_info", keysOf(body))
	proof, isStr := body["corp_proof_image"].(string)
	s.check(isStr && strings.HasPrefix(proof, "https://x19.fp.ps.netease.com/"), "corp_proof_image 是地址字符串", body["corp_proof_image"])
	vids, _ := body["video_info_list"].([]any)
	s.check(len(vids) == 1, "video_info_list 一项", body["video_info_list"])
	vid := vids[0].(map[string]any)
	s.check(receiptURL(vid["url"]) != "" && receiptURL(vid["cover"]) != "" && vid["size"] != nil, "视频、封面是回执对象、带 size", vid)
	tags, _ := body["tags"].([]any)
	s.check(len(tags) == 3, "tags 3 个", body["tags"])
	s.check(jsonText(body["price_type"]) == `"diamond"` && jsonText(body["price"]) == "300" && jsonText(body["price_rank"]) == "0",
		"定价三键 diamond / 300 / 0", []any{body["price_type"], body["price"], body["price_rank"]})
	s.check(jsonText(body["is_original"]) == "false" && jsonText(body["is_check_apply"]) == "false" && jsonText(body["item_id"]) == `""`,
		"is_original false、is_check_apply false、item_id 空串", []any{body["is_original"], body["is_check_apply"], body["item_id"]})
	info, _ := body["info"].(string)
	s.check(strings.Contains(info, `src="https://x19.fp.ps.netease.com/`) && !strings.Contains(info, "arris-file:"), "详情插图换成回执的地址", info)
	chans, _ := body["channel"].([]any)
	s.check(len(chans) == 3, "图位 3 个（3、5、6）", jsonText(chans))
	s.check(v.State == "sent" && v.Send.ItemID != "" && v.Send.ListingID != nil && v.ComponentID != nil, "sent、作品编号、上架项、组件", v)
	newID := v.Send.ItemID
	newListing := *v.Send.ListingID
	s.check(e.scalar(`SELECT item_id FROM listings WHERE id = ?`, newListing) == newID &&
		e.scalar(`SELECT component_id FROM listings WHERE id = ?`, newListing) == fmt.Sprint(*v.ComponentID), "上架项挂在组件上", newListing)

	s = e.step("4 总览的待处理：此刻没有要紧项；24 小时后出现已传到网易未提审（主包未挂）")
	for _, td := range todosOf(t, e.bc) {
		s.check(!td.Urgent, "没有要紧项", td)
	}
	e.clock.Advance(24*time.Hour + time.Minute)
	e.relogin()
	var sna *todoView
	for _, td := range todosOf(t, e.bc) {
		if td.Kind == "sent_not_applied" {
			sna = &td
		}
	}
	s.check(sna != nil && len(sna.Entries) == 1 && sna.Entries[0].SubmissionID != nil && *sna.Entries[0].SubmissionID == v.ID &&
		sna.Entries[0].MasterNotAttached, "sent_not_applied 一件、这份提交、master_not_attached", sna)

	s = e.step("5 挂到主包：预览")
	p5 := e.opPreview(newListing, map[string]any{"kind": "attach_master", "submission_id": v.ID})
	s.check(len(p5.Reads) == 3 && len(p5.Blockers) == 0 && len(p5.ListDigest) == 64, "读了三样、没有挡住的、list_digest", p5)
	s.check(p5.Master != nil && p5.Master.ItemID == e2eMaster && p5.Master.Count == 6 && len(p5.Master.Slaves) == 6, "主包名单 6 项", p5.Master)
	var residue, initOne int
	for _, x := range p5.Master.Slaves {
		if !x.InList {
			residue++
			s.check(x.ItemID == e2eResidue, "不在列表里的是残留那一项", x)
		}
		if x.Status == "init" {
			initOne++
		}
	}
	s.check(residue == 1 && initOne == 1, "1 项残留、1 项 init", p5.Master.Slaves)

	s = e.step("5 挂到主包：发起、后台发更新")
	before := e.ne.item(newID)
	mark = e.ne.mark()
	op5 := e.opStart(newListing, map[string]any{"kind": "attach_master", "submission_id": v.ID, "list_digest": p5.ListDigest})
	s.check(op5.State == "pending" && op5.MasterItemID == e2eMaster, "pending、主包", op5)
	e.runWorks()
	writes = e.ne.writes(mark)
	s.check(len(writes) == 1 && writes[0].Path == "items/categories/pe/"+newID+"/update", "只发一次更新", paths(writes))
	ub := decodeBody(t, writes[0].Body)
	for k, val := range ub {
		if k == "dlc_info" || k == "is_check_apply" {
			continue
		}
		s.check(jsonText(val) == jsonText(before[k]), "除 dlc_info 外原样带回："+k, []string{jsonText(val), jsonText(before[k])})
	}
	dlc, _ := ub["dlc_info"].(map[string]any)
	sl, _ := dlc["slave_list"].([]any)
	var ids []string
	for _, x := range sl {
		ids = append(ids, x.(map[string]any)["item_id"].(string))
	}
	s.check(dlc["dlc_type"] == "slave" && strings.Join(ids, ",") == strings.Join([]string{e2eSlaveA, e2eSlaveB, e2eSlaveC, e2eSlaveD, e2eSlaveI,
		e2eResidue, newID}, ","), "slave_list 是原 6 项原样 + 自己", ids)
	op5 = e.opGet(newListing, op5.ID)
	s.check(op5.State == "done" && len(op5.ResidueDropped) == 1 && op5.ResidueDropped[0].ItemID == e2eResidue && len(op5.Missing) == 0,
		"done、residue_dropped 是那项残留、没有 missing", op5)
	s.check(e.notifications("dlc_slaves_missing") == 0, "没有副包少了的通知", e.notifications("dlc_slaves_missing"))
	e.oc.get(sub).wantStatus(http.StatusOK).decode(&v)
	s.check(v.Work != nil && v.Work.Dlc != nil && v.Work.Dlc.MasterItemID == e2eMaster, "提交详情的 work.dlc 显示主包", v.Work)

	e.applyReview(newListing, newID, "6 提审（第一轮）")
	apply1 := e.ne.item(newID)["apply_review_time"].(string)
	at1, _ := time.Parse(time.RFC3339Nano, apply1)

	s = e.step("6 一分钟后后台读审核反馈：审核中、没有意见")
	e.ne.setFeedback(newID, e2eFeedback{OpTime: at1.Add(11 * time.Second)}) // 真机：机审过了、进了人工，提审后 11 秒、意见为空
	mark = e.ne.mark()
	e.clock.Advance(time.Minute + time.Second)
	e.runWorks()
	s.check(slices.Contains(paths(e.ne.since(mark)), "GET items/categories/pe/{id}/feedback"), "后台到点读了审核反馈", paths(e.ne.since(mark)))
	rv := e.review(e.oc, newListing)
	s.check(rv.Latest != nil && rv.Latest.Status == "reviewing" && !rv.Latest.HasFeedback && rv.Latest.Source == "operation" &&
		rv.Latest.ApplyReviewTime == apply1, "一轮：审核中、没有意见、来源 operation、这一轮的提审时刻", rv.Latest)

	s = e.step("6 网易驳回并给意见：通知一条、审核历史里一轮驳回（意见只给有权限的人）")
	e.ne.set(newID, "status", "reject")
	e.ne.setFeedback(newID, e2eFeedback{OpTime: e.clock.Now().Add(-time.Second), Rich: "<p>图标不清晰，请更换</p>"})
	e.refreshListings()
	e.evaluate()
	e.clock.Advance(notify.DefaultGather) // 同一种通知等一会儿合并
	e.evaluate()
	s.check(e.notifications("review_rejected") == 1, "审核未通过的通知一条", e.notifications("review_rejected"))
	e.oc.post(fmt.Sprintf("/api/works/%d/review/refresh", newListing), nil).wantStatus(http.StatusOK)
	rv = e.review(e.oc, newListing)
	s.check(rv.Latest != nil && rv.Latest.Status == "reject" && rv.Latest.Feedback != nil && *rv.Latest.Feedback == "图标不清晰，请更换" &&
		rv.Latest.ApplyReviewTime == apply1 && len(rv.Previous) == 0, "同一轮变成驳回、意见原文（works.operate 看得到）", rv)
	vr := e.review(e.loggedIn(e.viewer), newListing)
	s.check(vr.Latest != nil && vr.Latest.Feedback == nil && vr.Latest.FeedbackHidden && !vr.CanViewFeedback, "只有 items.view：有意见、看不到原文", vr.Latest)

	e.applyReview(newListing, newID, "6 再提审（第二轮）")
	apply2 := e.ne.item(newID)["apply_review_time"].(string)
	at2, _ := time.Parse(time.RFC3339Nano, apply2)
	s = e.step("6 第二轮审核通过")
	s.check(apply2 != apply1, "第二轮的提审时刻变了", apply2)
	e.ne.set(newID, "status", "accept")
	e.ne.setFeedback(newID, e2eFeedback{OpTime: at2.Add(20 * time.Minute)})
	e.oc.post(fmt.Sprintf("/api/works/%d/review/refresh", newListing), nil).wantStatus(http.StatusOK)
	rv = e.review(e.oc, newListing)
	s.check(rv.Latest != nil && rv.Latest.Status == "accept" && rv.Latest.ApplyReviewTime == apply2 && !rv.Latest.HasFeedback &&
		len(rv.Previous) == 1 && rv.Previous[0].Status == "reject" && rv.Previous[0].Feedback != nil, "第二轮通过、之前一轮驳回", rv)
	e.refreshListings()

	s = e.step("7 预约上架")
	appointAt := e.clock.Now().Add(2 * time.Hour).In(bjtime.Zone).Format("2006-01-02 15:04")
	p7 := e.opPreview(newListing, map[string]any{"kind": "appoint_online", "appoint_time": appointAt})
	s.check(len(p7.Blockers) == 0 && p7.AppointTime == appointAt+":00" && p7.Work != nil && p7.Work.Status == "accept", "能预约、发给网易的写法", p7)
	op7 := e.runOp(s, newListing, map[string]any{"kind": "appoint_online", "appoint_time": appointAt},
		"PUT items/categories/pe/{id}/appoint_online", `{"appoint_online_time":"`+appointAt+`:00","op_platform":"all"}`)
	s.check(op7.AppointAfter == appointAt+":00", "写完读到的预约时刻是发出去的那一刻", op7)
	s = e.step("7 取消预约")
	p7 = e.opPreview(newListing, map[string]any{"kind": "cancel_appoint"})
	s.check(len(p7.Blockers) == 0, "能取消预约", p7.Blockers)
	e.runOp(s, newListing, map[string]any{"kind": "cancel_appoint"}, "PUT items/categories/pe/{id}/appoint_online",
		`{"appoint_online_time":null,"op_platform":"all"}`)
	s = e.step("7 上架")
	p7 = e.opPreview(newListing, map[string]any{"kind": "online"})
	s.check(len(p7.Blockers) == 0, "能上架", p7.Blockers)
	e.runOp(s, newListing, map[string]any{"kind": "online"}, "PUT items/categories/pe/{id}/online", `{"op_platform":"all"}`)
	s.check(e.ne.item(newID)["status"] == "online" && e.scalar(`SELECT status FROM listings WHERE id = ?`, newListing) == "online",
		"网易上、平台记的都是 online", e.scalar(`SELECT status FROM listings WHERE id = ?`, newListing))
	e.clock.Advance(25 * time.Hour)
	e.relogin()
	for _, td := range todosOf(t, e.bc) {
		s.check(td.Kind != "accepted_not_online" && td.Kind != "sent_not_applied", "上架后不再有审核通过未上架、已传未提审", td.Kind)
	}

	s = e.step("8 改价 300 → 600")
	p8 := e.opPreview(newListing, map[string]any{"kind": "change_price", "price_rank": 1, "confirm_price": 600})
	s.check(len(p8.Blockers) == 0 && len(p8.PriceChoices) == 1 && p8.PriceChoices[0].Price == 600 && p8.PriceRules != nil &&
		strings.Contains(p8.PriceRules.AdjustTip, "临近价格档位"), "能改、只能改成 600、带网易的改价规矩", p8)
	op8 := e.runOp(s, newListing, map[string]any{"kind": "change_price", "price_rank": 1, "confirm_price": 600},
		"POST items/categories/pe/{id}/change_price", `{"price":600,"price_rank":1,"price_type":"diamond"}`)
	s.check(op8.PriceAfter != nil && op8.PriceAfter.Price == 600, "写完读到 600", op8.PriceAfter)
	s = e.step("8 紧接着再改：price_cooldown")
	b8 := e.oc.post(fmt.Sprintf("/api/works/%d/operations", newListing), map[string]any{"kind": "change_price", "price_rank": 0, "confirm_price": 300}).
		wantError(http.StatusConflict, "work_blocked")
	s.check(slices.Contains(b8.Reasons, "price_cooldown"), "price_cooldown", b8)
	s = e.step("8 有折扣的作品：has_discount，没发")
	mark = e.ne.mark()
	disc := e.listingOf(e2eDiscount)
	p8 = e.opPreview(disc, map[string]any{"kind": "change_price", "price_rank": 2, "confirm_price": 1000})
	s.check(hasBlockerCode(p8.Blockers, "has_discount"), "预览挡住 has_discount", p8.Blockers)
	od := e.opStart(disc, map[string]any{"kind": "change_price", "price_rank": 2, "confirm_price": 1000})
	e.runWorks()
	od = e.opGet(disc, od.ID)
	s.check(od.State == "failed" && od.ErrorCode == "has_discount" && len(e.ne.writes(mark)) == 0, "failed has_discount、一个写请求都没发", od)
	s = e.step("8 20000 → 1300：price_step_too_large")
	b8 = e.oc.post(fmt.Sprintf("/api/works/%d/operations", e.listingOf(e2eTop)), map[string]any{"kind": "change_price", "price_rank": 7, "confirm_price": 1300}).
		wantError(http.StatusConflict, "work_blocked")
	s.check(slices.Contains(b8.Reasons, "price_step_too_large"), "price_step_too_large", b8)

	e.flowByToken(t)
	e.testWork(t)
}

// applyReview 走一次提审：预览 → 发起 → 网易要排队确认 → 3 分钟内确认被挡 → 拨过 3 分钟确认 → 再发（is_check_apply 为真）→ done。
func (e *e2eEnv) applyReview(listing int64, itemID, name string) {
	e.t.Helper()
	s := e.step(name + "：预览、发起、网易要排队确认")
	p := e.opPreview(listing, map[string]any{"kind": "apply_review", "note": "请审核"})
	s.check(p.Method == http.MethodPut && p.Path == "items/categories/pe/"+itemID+"/apply_review" && len(p.Blockers) == 0, "PUT …/apply_review、没有挡住的", p)
	mark := e.ne.mark()
	op := e.opStart(listing, map[string]any{"kind": "apply_review", "note": "请审核"})
	e.runWorks()
	op = e.opGet(listing, op.ID)
	s.check(op.State == "queue_confirm" && op.ErrorCode == "need_check_apply" && op.QueueLength != nil && *op.QueueLength == 41 &&
		op.ConfirmAfter != nil, "queue_confirm、排队长度 41、confirm_after", op)
	w := e.ne.writes(mark)
	s.check(len(w) == 1 && jsonText(decodeBody(e.t, w[0].Body)["is_check_apply"]) == "false", "第一次 is_check_apply 为假", paths(w))
	s.check(e.ne.item(itemID)["status"] != "reviewing", "网易那边没生效", e.ne.item(itemID)["status"])
	s = e.step(name + "：3 分钟内确认被挡，之后确认")
	confirm := fmt.Sprintf("/api/works/%d/operations/%d/confirm-queue", listing, op.ID)
	e.oc.post(confirm, nil).wantError(http.StatusConflict, "confirm_too_soon")
	e.clock.Advance(3 * time.Minute)
	e.oc.reauth(e.op)
	mark = e.ne.mark()
	e.oc.post(confirm, nil).wantStatus(http.StatusOK).decode(&op)
	e.runWorks()
	op = e.opGet(listing, op.ID)
	w = e.ne.writes(mark)
	s.check(len(w) == 1 && jsonText(decodeBody(e.t, w[0].Body)["is_check_apply"]) == "true", "确认后再发一次、is_check_apply 为真", paths(w))
	s.check(op.State == "done" && op.Attempts == 2 && e.ne.item(itemID)["status"] == "reviewing", "done、发了两次、网易上审核中", op)
}

// runOp 发起一次作品操作、让后台跑一轮：断言只发了一个写请求（方法路径 want、正文 wantBody）、操作 done。
func (e *e2eEnv) runOp(s *e2eStep, listing int64, body map[string]any, want, wantBody string) works.OperationView {
	e.t.Helper()
	mark := e.ne.mark()
	op := e.opStart(listing, body)
	s.check(op.State == "pending", "pending", op)
	e.runWorks()
	op = e.opGet(listing, op.ID)
	w := e.ne.writes(mark)
	s.check(len(w) == 1 && paths(w)[0] == want, "只发一次 "+want, paths(w))
	if wantBody != "" {
		s.check(jsonText(decodeBody(e.t, w[0].Body)) == wantBody, "正文 "+wantBody, string(w[0].Body))
	}
	s.check(op.State == "done", "done", op)
	return op
}

func (e *e2eEnv) review(c *client, listing int64) reviews.View {
	e.t.Helper()
	var v reviews.View
	c.get(fmt.Sprintf("/api/works/%d/review", listing)).wantStatus(http.StatusOK).decode(&v)
	return v
}

func hasBlockerCode(list []works.Blocker, code string) bool {
	return slices.ContainsFunc(list, func(b works.Blocker) bool { return b.Code == code })
}

// e2eZip 是一个资源包（tag 不同、字节就不同：不同的资源包）。
func e2eZip(t *testing.T, tag string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	w, _ := zw.Create("manifest.json")
	_, _ = w.Write([]byte(`{"header": {"name": "` + tag + `", "uuid": "u-` + tag + `", "version": [1, 0, 0]}, "modules": [{"type": "data"}]}`))
	w, _ = zw.Create("scripts/main.py")
	_, _ = w.Write([]byte(strings.Repeat("print('"+tag+"')\n", 500)))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// testWork 是主线第 9 步：另一件测试作品——提交人自己批准（uploads.review.own）、发往网易（不停在待确认）→ 自测 → 取消自测 →
// 删除（输对名字）→ deleted_on_netease、上架项记消失；之后用同一个资源包再建不被 package_already_created 挡（对照：主线那件的
// 资源包照样挡）。
func (e *e2eEnv) testWork(t *testing.T) {
	s := e.step("9 另一件测试作品：自己提交、自己批准（uploads.review.own）")
	self := e.makeUser("selfie", userOpts{nodes: []string{"uploads.submit", "uploads.view.own", "uploads.review"}, member: memberSM, totp: true})
	sc := e.loggedIn(self)
	pkg := e2eZip(t, "测试作品")
	v := e.draftNew(s, sc, "测试作品 请忽略", pkg)
	sub := fmt.Sprintf("/api/submissions/%d", v.ID)
	sc.post(sub+"/submit", map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&v)
	sc.reauth(self)
	// 没有 uploads.review.own：有别的审批人时不能批自己的。
	sc.post(sub+"/approve", map[string]any{"revision": v.Revision}).wantError(http.StatusForbidden, "self_approval")
	e.exec(`INSERT INTO user_permissions (user_id, node) VALUES (?, 'uploads.review.own')`, self.ID)
	sc = e.loggedIn(self)
	sc.reauth(self)
	sc.post(sub+"/approve", map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&v)
	s.check(v.State == "approved" && v.ReviewedBy != nil && *v.ReviewedBy == self.ID, "自己批准了", v)

	s = e.step("9 发往网易（不停在待确认）")
	e.oc.reauth(e.op)
	e.oc.post(sub+"/send", map[string]any{"revision": v.Revision, "pause_before_commit": false}).wantStatus(http.StatusOK).decode(&v)
	e.runSends()
	e.oc.get(sub).wantStatus(http.StatusOK).decode(&v)
	s.check(v.State == "sent" && v.Send.ListingID != nil, "sent", v.Send)
	id, listing := v.Send.ItemID, *v.Send.ListingID

	s = e.step("9 自测 → 取消自测")
	p := e.opPreview(listing, map[string]any{"kind": "self_test"})
	s.check(len(p.Blockers) == 0 && len(p.SelfTestModes) == 2, "能自测、两种自测", p)
	mark := e.ne.mark()
	op := e.opStart(listing, map[string]any{"kind": "self_test"})
	e.runWorks()
	op = e.opGet(listing, op.ID)
	s.check(op.State == "queue_confirm", "自测也要排队确认", op)
	e.clock.Advance(3 * time.Minute)
	e.oc.reauth(e.op)
	e.oc.post(fmt.Sprintf("/api/works/%d/operations/%d/confirm-queue", listing, op.ID), nil).wantStatus(http.StatusOK)
	e.runWorks()
	op = e.opGet(listing, op.ID)
	w := e.ne.writes(mark)
	s.check(op.State == "done" && len(w) == 2 && paths(w)[1] == "PUT items/categories/pe/{id}/self-test-apply" &&
		jsonText(decodeBody(t, w[1].Body)) == `{"is_check_apply":true,"self_test_pass_check":false}`, "自测 done、确认后带 is_check_apply 再发", paths(w))
	s.check(e.ne.item(id)["status"] == "self_test", "网易上 self_test", e.ne.item(id)["status"])
	e.runOp(s, listing, map[string]any{"kind": "cancel_self_test"}, "PUT items/categories/pe/{id}/cancel_self_test", `{}`)
	s.check(e.ne.item(id)["status"] == "init", "取消自测回到 init", e.ne.item(id)["status"])

	s = e.step("9 删除（输对名字）")
	p = e.opPreview(listing, map[string]any{"kind": "delete"})
	s.check(len(p.Blockers) == 0 && p.Work != nil && p.Work.Name == "测试作品 请忽略" && string(p.Body) == "null", "能删、作品名、不带正文", p)
	e.runOp(s, listing, map[string]any{"kind": "delete", "confirm_name": p.Work.Name}, "DELETE items/categories/pe/{id}", "")
	s.check(e.ne.item(id) == nil, "网易上没了", id)
	wv := e.workView(listing)
	s.check(wv.DeletedOnNetease != nil && wv.Missing, "deleted_on_netease、上架项记消失", wv)
	p = e.opPreview(listing, map[string]any{"kind": "apply_review"})
	s.check(hasBlockerCode(p.Blockers, "deleted_on_netease"), "之后的作品操作都挡住 deleted_on_netease", p.Blockers)
	s.check(e.scalar(`SELECT missing_since IS NOT NULL FROM listings WHERE id = ?`, listing) == "1", "上架项记了消失", listing)

	s = e.step("9 用同一个资源包再建：不被 package_already_created 挡（主线那件的资源包照样挡）")
	again := e.approvedDraft(s, sc, self, "测试作品 再来一次", pkg)
	var sp submissions.SendPreview
	e.oc.get(fmt.Sprintf("/api/submissions/%d/send/preview", again)).wantStatus(http.StatusOK).decode(&sp)
	s.check(!slices.Contains(sp.Blockers, "package_already_created") && len(sp.Blockers) == 0, "删掉的那件的资源包不挡", sp.Blockers)
	twin := e.approvedDraft(s, sc, self, "齿轮工坊 第二件", zipData(t))
	e.oc.get(fmt.Sprintf("/api/submissions/%d/send/preview", twin)).wantStatus(http.StatusOK).decode(&sp)
	s.check(slices.Contains(sp.Blockers, "package_already_created"), "在网易上的那件的资源包照样挡", sp.Blockers)
}

// approvedDraft 是 u 自己建、自己批准的一份新建作品的提交。
func (e *e2eEnv) approvedDraft(s *e2eStep, c *client, u *testUser, name string, pkg []byte) int64 {
	e.t.Helper()
	v := e.draftNew(s, c, name, pkg)
	sub := fmt.Sprintf("/api/submissions/%d", v.ID)
	c.post(sub+"/submit", map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&v)
	c.reauth(u)
	c.post(sub+"/approve", map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&v)
	s.check(v.State == "approved", "批准了", v.State)
	return v.ID
}

// flowByToken：成员负责主包那件组件，另建一个只带「查询流水」（income.read）的令牌，查到这件组件今天的流水；同一个令牌打提交的
// 接口 403 token_not_allowed（b121）。
func (e *e2eEnv) flowByToken(t *testing.T) {
	s := e.step("10 查流水：带『查询流水』的令牌查到自己负责的组件的数")
	comp, _ := strconv.ParseInt(e.scalar(`SELECT component_id FROM listings WHERE id = ?`, e.listingOf(e2eMaster)), 10, 64)
	e.setOwner(comp, memberWalter)
	today := string(bjtime.Of(e.clock.Now()))
	e.addFlow(comp, "pe", today, 4, 1200, 300)
	secret, _ := e.issueToken(e.member, "查流水", iam.ScopeIncomeRead)
	flowTok := e.bearer(secret)
	var days []dayPointView
	flowTok.get("/api/flow/daily?from=" + today + "&to=" + today).wantStatus(http.StatusOK).decode(&days)
	s.check(len(days) == 1 && days[0].OrderCount == 4 && days[0].NetDiamonds == 900, "今天 4 单、净钻石 900", days)
	var comps []componentFlowView
	flowTok.get("/api/flow/components?from=" + today + "&to=" + today).wantStatus(http.StatusOK).decode(&comps)
	s.check(len(comps) == 1 && comps[0].ComponentID == comp && comps[0].Totals.NetDiamonds == 900, "只看到自己负责的那件", comps)
	r := flowTok.get("/api/submissions")
	s.check(r.status == http.StatusForbidden && codeOf(r) == "token_not_allowed", "查流水的令牌打不了提交的接口", string(r.body))
	r = e.tok.get("/api/flow/components?from=" + today + "&to=" + today)
	s.check(r.status == http.StatusForbidden && codeOf(r) == "token_not_allowed", "上传的令牌查不了流水", string(r.body))
}
