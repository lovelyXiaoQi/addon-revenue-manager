package submissions

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"arris/internal/apperr"
)

// 发往网易（2.4）的测试：真的 netease.Client 接一台严格的假网易（send_fake_test.go）。

type sendEnv struct {
	*env
	ne     *fakeNE
	sender *neSender
	slots  *switchableSlots
	opts   *fakeOptions
	op     Actor // 有 works.operate 的人
}

func peSlots() SlotSet {
	return SlotSet{Status: SlotsReady, Slots: []Slot{{ID: 3, Title: "迭代ICON", Width: 992, Height: 558, Required: true, Version: 2},
		{ID: 5, Title: "组件ICON", Width: 1000, Height: 1000, Required: true, Version: 3},
		{ID: 6, Title: "pos机", Width: 900, Height: 580, Required: true, Version: 1}}}
}

func newSendEnv(t *testing.T) *sendEnv {
	t.Helper()
	e := newEnv(t)
	ne, c := newFakeNE(t)
	se := &sendEnv{env: e, ne: ne, sender: newNESender(t, c), slots: &switchableSlots{set: peSlots()}, opts: &fakeOptions{o: readyOptions()}}
	se.wire(e.s)
	se.op = e.boss
	se.op.Operate = true
	return se
}

func (se *sendEnv) wire(s *Store) {
	s.Sender, s.Bases, s.Slots, s.Forms = se.sender, se.sender, se.slots, se.opts
	s.WriteTimeout = 3 * time.Second // 假网易"超时"时不用等满 2 分钟
}

// restart 是同一个库、同一个暂存目录上的新 Store（模拟进程重启）。
func (se *sendEnv) restart() {
	s := se.newStore()
	se.wire(s)
	se.s = s
}

// run 跑一轮发送的后台、等它做完。
func (se *sendEnv) run() {
	se.t.Helper()
	if _, err := se.s.RunSends(se.ctx); err != nil {
		se.t.Fatal(err)
	}
	se.s.WaitSends()
}

type newOpts struct {
	free, video, proof, detail, discount bool
	// pkg：资源包的内容种子——同一个种子是同一个包（r13 N1：同账号已建成过的包再发被挡）；空时每份提交各不相同。
	pkg string
}

// approvedNew 建一份已批准的新建作品：资源包、三张必填图位、（可选）视频和封面、授权证明（非原创）、详情插图；资料照真机的
// 形状；直接把状态改成已批准（审批本身在别的测试里）。
func (se *sendEnv) approvedNew(o newOpts) *View {
	t := se.t
	t.Helper()
	sub := se.newDraft(se.owner, KindNew, 0)
	seed := o.pkg
	if seed == "" {
		seed = fmt.Sprintf("提交 %d", sub.ID)
	}
	se.mustUpload(se.owner, sub.ID, RolePackage, nil, "奇思联动.zip", zipBytes(t, map[string]string{"manifest.json": "{}", "seed.txt": seed}))
	se.mustUpload(se.owner, sub.ID, RoleImage, slotPtr(3), "3.png", pngBytes(t, 992, 558))
	se.mustUpload(se.owner, sub.ID, RoleImage, slotPtr(5), "5.png", pngBytes(t, 1000, 1000))
	se.mustUpload(se.owner, sub.ID, RoleImage, slotPtr(6), "6.png", pngBytes(t, 900, 580))
	if o.video {
		se.mustUpload(se.owner, sub.ID, RoleVideo, nil, "v.mp4", mp4Bytes(defaultMP4()))
		se.mustUpload(se.owner, sub.ID, RoleVideoCover, nil, "c.png", pngBytes(t, VideoCoverWidth, VideoCoverHeight))
	}
	info := `"<p>介绍</p>"`
	if o.detail {
		img := se.mustUpload(se.owner, sub.ID, RoleDetailImage, nil, "d.png", pngBytes(t, 20, 20))
		info = fmt.Sprintf(`"<p>介绍<img src=\"%s\"></p>"`, ImageRef(img.ID))
	}
	p := rawPatch(FieldItemName, `"青铜重工：奇思联动"`, FieldInfo, info, FieldSubType, "6", FieldModSecondType, "202", FieldModVersion, `"2.7"`,
		FieldLabels, "[101,201]", FieldTags, `[{"name":"生存"},{"name":"自写标签"}]`, FieldIsOriginal, "true")
	if o.free {
		p[FieldPriceType], p[FieldPrice] = json.RawMessage(`"free"`), json.RawMessage("0")
	} else {
		p[FieldPriceType], p[FieldPrice], p[FieldPriceRank] = json.RawMessage(`"diamond"`), json.RawMessage("300"), json.RawMessage("0")
	}
	if o.proof {
		se.mustUpload(se.owner, sub.ID, RoleProof, nil, "授权.png", pngBytes(t, 50, 50))
		p[FieldIsOriginal] = json.RawMessage("false")
	}
	if o.discount {
		p[FieldPriceRank], p[FieldPrice] = json.RawMessage("1"), json.RawMessage("600")
		p[FieldDiscount] = json.RawMessage(`[{"begin_at":1800460800,"end_at":1801065599,"discount":85,"vip_discount":85}]`)
	}
	se.mustSave(se.owner, sub.ID, p)
	se.exec(`UPDATE submissions SET state = 'approved', revision = revision + 1 WHERE id = ?`, sub.ID)
	return se.get(se.op, sub.ID)
}

func (se *sendEnv) mustSend(id int64, pause bool) *View {
	se.t.Helper()
	v, err := se.s.Send(se.ctx, se.op, id, se.get(se.op, id).Revision, pause)
	if err != nil {
		se.t.Fatalf("发送：%v", err)
	}
	return v
}

func (se *sendEnv) phase(id int64) (string, string) {
	se.t.Helper()
	v := se.get(se.op, id)
	if v.Send == nil {
		return v.State, ""
	}
	return v.State, v.Send.Phase
}

func (se *sendEnv) actions(id int64) []string {
	se.t.Helper()
	rows, err := se.conn.Query(`SELECT action FROM audit_log WHERE target = ? AND action LIKE 'uploads.send%' OR target = ? AND action = 'uploads.sent' ORDER BY id`,
		itoa(id), itoa(id))
	if err != nil {
		se.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		_ = rows.Scan(&a)
		out = append(out, strings.TrimPrefix(a, "uploads."))
	}
	return out
}

// maskReceipts 把发出去的正文里的回执换成预览里"已传"的占位（按回执原文认出是哪个文件），好和预览逐项比。
func (se *sendEnv) maskReceipts(id int64, body []byte) []byte {
	se.t.Helper()
	files, err := filesOf(se.ctx, se.conn, id)
	if err != nil {
		se.t.Fatal(err)
	}
	rec, err := loadReceipts(se.ctx, se.conn, id)
	if err != nil {
		se.t.Fatal(err)
	}
	byBody := map[string]sendFile{}
	for _, f := range files[id] {
		if r, ok := rec[id][f.ID]; ok {
			ft, secure := fileTypeOf(f.Role)
			byBody[r.Body] = sendFile{File: f, FileType: ft, Secure: secure}
		}
	}
	var walk func(v any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			if b, ok := x["body"].(string); ok && x["sign"] != nil {
				if f, ok := byBody[b]; ok {
					out := map[string]any{}
					for k, v := range placeholder(f, true) {
						out[k] = v
					}
					return out
				}
			}
			for k, e := range x {
				x[k] = walk(e)
			}
		case []any:
			for i, e := range x {
				x[i] = walk(e)
			}
		}
		return v
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		se.t.Fatal(err)
	}
	out, _ := json.Marshal(walk(v))
	return out
}

// 新建（钻石、带视频、非原创带授权证明、详情带插图、带折扣）全流程：预览 → 发送（停在待确认）→ 预览里文件"已传" → 确认 →
// 写作品一次 → 新作品编号落库、挂上组件和上架项、通知、审计；预览和实际发出的逐项一致；回执的 body 是文件服务器的原文。
func TestSendNewFullFlow(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{video: true, proof: true, detail: true, discount: true})
	if !v.Can.Send || !v.Can.SendPreview || v.Send != nil {
		t.Fatalf("can：%+v send %+v", v.Can, v.Send)
	}
	p, err := se.s.Preview(se.ctx, se.op, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Blockers) != 0 || !slices.Equal(p.Warnings, []string{"new_discount_not_sent"}) || len(p.Files) != 8 || p.Path != "items/categories/pe/upload" {
		t.Fatalf("预览：%+v", p)
	}
	roles := []string{}
	for _, f := range p.Files {
		roles = append(roles, fmt.Sprintf("%s/%s/%v/%v", f.Role, f.FileType, f.Secure, f.Uploaded))
	}
	if strings.Join(roles, ",") != "package/zip_package/true/false,image/image/false/false,image/image/false/false,image/image/false/false,"+
		"video/video/false/false,video_cover/image/false/false,proof/image/false/false,detail_image/image/false/false" {
		t.Fatalf("文件：%v", roles)
	}
	var unv []string
	for _, u := range p.Unverified {
		unv = append(unv, u.Key)
	}
	// 新建的钻石定价、模组标签、视频、授权证明、详情插图真机核实过（2026-12-10 测试提交），未核实清单里不再有。
	if len(unv) != 0 {
		t.Fatalf("未核实：%v", unv)
	}
	if !strings.Contains(string(p.Body), `<回执原文：文件 #`) || strings.Contains(string(p.Body), `"discount"`) {
		t.Fatalf("预览正文：%s", p.Body)
	}
	// 发送：停在待确认。
	v = se.mustSend(v.ID, true)
	if v.State != StateSending || v.Send.Phase != PhaseUploading || v.Send.FilesTotal != 8 || v.Send.FilesDone != 0 {
		t.Fatalf("发送：%s %+v", v.State, v.Send)
	}
	se.run()
	if st, ph := se.phase(v.ID); st != StateSending || ph != PhaseAwaitingCommit || se.ne.writeCount() != 0 {
		t.Fatalf("传完：%s %s，写了 %d 次", st, ph, se.ne.writeCount())
	}
	ups := se.ne.uploaded()
	if len(ups) != 8 || ups[0].host != "pfp.ps.netease.com" || ups[1].host != "fp.ps.netease.com" || ups[4].name != "v.mp4" {
		t.Fatalf("上传：%+v", ups)
	}
	v = se.get(se.op, v.ID)
	if v.Send.FilesDone != 8 || !v.Can.SendCommit || !v.Can.SendCancel || v.Can.Send {
		t.Fatalf("待确认：%+v %+v", v.Send, v.Can)
	}
	p, _ = se.s.Preview(se.ctx, se.op, v.ID)
	if !p.Files[0].Uploaded || !strings.Contains(string(p.Body), "<已传：文件 #") || strings.Contains(string(p.Body), "<回执原文：") {
		t.Fatalf("传完的预览：%s", p.Body)
	}
	// 确认：写一次，建成。
	v, err = se.s.Commit(se.ctx, se.op, v.ID, v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	se.run()
	v = se.get(se.op, v.ID)
	if v.State != StateSent || v.EndedAt == nil || v.Send.Result != ResultOK || len(v.Send.ItemID) != 19 || v.Send.ListingID == nil ||
		v.Send.ItemStatus != "init" || v.Send.ItemVersion != "0.1" || se.ne.writeCount() != 1 {
		t.Fatalf("写作品：%s %+v，写了 %d 次", v.State, v.Send, se.ne.writeCount())
	}
	sent := se.ne.lastWrite().body
	if got, want := canon(t, se.maskReceipts(v.ID, sent)), canon(t, p.Body); got != want {
		t.Fatalf("预览和发出去的不一样：\n发出：%s\n预览：%s", got, want)
	}
	var m map[string]json.RawMessage
	_ = json.Unmarshal(sent, &m)
	for k, want := range map[string]string{"price_type": `"diamond"`, "price": "600", "price_rank": "1", "pri_type": "2", "is_original": "false",
		"charge_type": `"worlds"`, "charge_desc": `"青铜重工：奇思联动付费备注"`, "item_id": `""`, "mc_version": "[]", "is_check_apply": "false",
		"tags": `[{"name":"生存","source":1},{"name":"自写标签","source":0}]`, "label_type_list": "[101,201]"} {
		if string(m[k]) != want {
			t.Errorf("%s = %s，want %s", k, m[k], want)
		}
	}
	if !strings.Contains(string(m["info"]), `<img src=\"https://x19.fp.ps.netease.com/file/`) {
		t.Errorf("详情插图没换成地址：%s", m["info"])
	}
	// 授权证明发回执里的地址字符串（真机 2026-12-10：发回执对象被拒「URL格式错误」）。
	var proof string
	if err := json.Unmarshal(m["corp_proof_image"], &proof); err != nil || !strings.HasPrefix(proof, "https://x19.fp.ps.netease.com/file/") {
		t.Errorf("授权证明：%s", m["corp_proof_image"])
	}
	var channels []map[string]any
	_ = json.Unmarshal(m["channel"], &channels)
	if len(channels) != 3 || channels[0]["version"] != float64(2) || channels[1]["version"] != float64(3) || channels[2]["version"] != float64(1) {
		t.Errorf("channel：%s", m["channel"])
	}
	var videos []map[string]any
	_ = json.Unmarshal(m["video_info_list"], &videos)
	if len(videos) != 1 || videos[0]["size"] != float64(len(mp4Bytes(defaultMP4()))) {
		t.Errorf("视频：%s", m["video_info_list"])
	}
	if _, ok := m["discount"]; ok {
		t.Error("新建的正文带了折扣")
	}
	// 回执的 body 是文件服务器的原文（逐字），假网易按原文核过签名。
	if !strings.Contains(string(sent), `"body":"{\"url\": \"https://pfp.ps.netease.com/file/1\", \"mime\": `) {
		t.Errorf("回执原文：%s", sent)
	}
	// 挂上了组件和上架项。
	var platform, item string
	if err := se.conn.QueryRow(`SELECT platform, item_id FROM listings WHERE id = ?`, *v.Send.ListingID).Scan(&platform, &item); err != nil ||
		platform != "pe" || item != v.Send.ItemID {
		t.Fatalf("上架项：%s %s %v", platform, item, err)
	}
	if !slices.ContainsFunc(se.takeEvents(), func(ev Event) bool { return ev.Kind == EventSent && ev.SubmissionID == v.ID }) {
		t.Fatal("没有通知")
	}
	acts := se.actions(v.ID)
	if acts[0] != "send_started" || strings.Count(strings.Join(acts, ","), "send_file_uploaded") != 8 || !slices.Contains(acts, "send_committed") ||
		acts[len(acts)-1] != "sent" {
		t.Fatalf("审计：%v", acts)
	}
	// 结束了：不能再发、不能撤销；预览照样看得到。
	if v.Can.Send || v.Can.Cancel || v.Can.Withdraw {
		t.Fatalf("%+v", v.Can)
	}
	if _, err := se.s.Preview(se.ctx, se.op, v.ID); err != nil {
		t.Fatal(err)
	}
}

// 免费、不停下：传完文件直接写；免费的 price_rank 是 -4。
func TestSendNewFreeWithoutPause(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	se.mustSend(v.ID, false)
	se.run()
	v = se.get(se.op, v.ID)
	if v.State != StateSent || se.ne.writeCount() != 1 {
		t.Fatalf("%s %+v", v.State, v.Send)
	}
	var m map[string]json.RawMessage
	_ = json.Unmarshal(se.ne.lastWrite().body, &m)
	if string(m["price_type"]) != `"free"` || string(m["price"]) != "0" || string(m["price_rank"]) != "-4" || string(m["video_info_list"]) != "[]" ||
		string(m["is_original"]) != "true" {
		t.Fatalf("%s %s %s", m["price_type"], m["price_rank"], m["is_original"])
	}
	if _, ok := m["corp_proof_image"]; ok {
		t.Fatal("原创也带了授权证明")
	}
}

// detailFor 是照真机形状编的一件在架作品的详情（键有先后；有只读的键、dlc_info 两个 null、为空的 pri_effect_type、平台不认识
// 的键、带 res_id 的资源包、平台活动的折扣）。
func detailFor(itemID string) string {
	return `{"item_id":"` + itemID + `","item_name":"齿轮工坊","info":"<p>原来的介绍</p>","mystery_key":{"keep":[1,2]},
		"pri_type":2,"sub_type":6,"mod_second_type":202,"mod_version":"2.7","mc_version":"","label_type_list":[106,209],
		"tags":[{"name":"生存","source":1}],"price_type":"diamond","price":300,"price_rank":0,"is_original":true,"update_summary":"上次的",
		"item_version":"1.2","status":"online","item_real_status":1,"create_time":"2026-01-01T00:00:00.000000+00:00","category":"pe",
		"author_info":"x","perf_data":{},"change_log":[],"intercept_fields":["info"],"queue_position":0,"urgent_status":0,"urgent_reason":"",
		"dlc_info":{"dlc_switch":false,"dlc_type":"off","master":null,"slave_list":null},"pri_effect_type":null,"sub_effect_type":null,
		"discount":[{"begin_at":1706630400,"end_at":1709308799,"discount":80,"vip_discount":80,"is_activity_discount":7}],
		"channel":[{"channel_id":3,"channel_url":"https://x19.fp.ps.netease.com/file/old3","version":"1"},
		           {"channel_id":5,"channel_url":"https://x19.fp.ps.netease.com/file/old5","version":"2"}],
		"video_info_list":[{"cover":"https://x19.fp.ps.netease.com/file/oldc","size":29270410,"url":"https://x19.fp.ps.netease.com/file/oldv"}],
		"res":[{"add_version":true,"cdn_info":{"res_md5":"x"},"cdn_url":"https://x19.gph.netease.com/x.zip","mc_version":[],"res_id":1,
		        "res_info":{"res_md5":"y"},"res_name":"旧.zip","res_url":"res_url"}],
		"sync_pc_flag":false,"is_sync":false}`
}

// approvedUpdate 建一份已批准的更新（listing 1）：后台从假网易读到现状、预填，改了详情和更新纪要，换了资源包和图位 3。
func (se *sendEnv) approvedUpdate() *View {
	t := se.t
	t.Helper()
	se.ne.putItem(item1, detailFor(item1))
	se.manualBases = true
	sub := se.newDraft(se.owner, KindUpdate, 1)
	se.runBases()
	se.mustSave(se.owner, sub.ID, rawPatch(FieldInfo, `"<p>新的介绍</p>"`, FieldUpdateSummary, `"修了齿轮"`))
	se.mustUpload(se.owner, sub.ID, RolePackage, nil, "新.zip", zipBytes(t, map[string]string{"manifest.json": "{}"}))
	se.mustUpload(se.owner, sub.ID, RoleImage, slotPtr(3), "3.png", pngBytes(t, 992, 558))
	se.exec(`UPDATE submissions SET state = 'approved', revision = revision + 1 WHERE id = ?`, sub.ID)
	return se.get(se.op, sub.ID)
}

// 更新：整份往返——最新详情去掉只读的键、dlc_info、为空的 pri_effect_type / sub_effect_type，只合进改过的键（审批之后网页上
// 改了的、这份没改的键照最新的），换包去掉 res_id、add_version true，换的图位用新回执、别的图位照旧，不认识的键原样带回、
// 照原来的先后，平台活动的折扣原样带回；预览里标出审批之后网易那边又变了的键；严格的假网易照单收下。
func TestSendUpdateRoundTrip(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedUpdate()
	// 审批之后有人在网页上改了 modAPI 版本。
	se.ne.putItem(item1, strings.Replace(detailFor(item1), `"mod_version":"2.7"`, `"mod_version":"3.9"`, 1))
	p, err := se.s.Preview(se.ctx, se.op, v.ID)
	if err != nil || p.BaseFrom != "snapshot" || !slices.Contains(p.RemovedKeys, "dlc_info") || !slices.Contains(p.RemovedKeys, "pri_effect_type") {
		t.Fatalf("预览：%+v %v", p, err)
	}
	se.mustSend(v.ID, true)
	se.run()
	p, _ = se.s.Preview(se.ctx, se.op, v.ID)
	if p.BaseFrom != "latest" || !slices.ContainsFunc(p.Drifted, func(d DriftKey) bool { return d.Key == FieldModVersion && !d.Overwritten }) ||
		!slices.Equal(p.ChangedKeys, []string{"channel", "info", "res", "update_summary"}) {
		t.Fatalf("预览：%s %+v %v", p.BaseFrom, p.Drifted, p.ChangedKeys)
	}
	v = se.get(se.op, v.ID)
	if _, err := se.s.Commit(se.ctx, se.op, v.ID, v.Revision); err != nil {
		t.Fatal(err)
	}
	se.run()
	v = se.get(se.op, v.ID)
	if v.State != StateSent || se.ne.writeCount() != 1 || v.Send.ItemVersion != "1.3" || v.Send.ItemID != item1 {
		t.Fatalf("%s %+v，写了 %d 次", v.State, v.Send, se.ne.writeCount())
	}
	w := se.ne.lastWrite()
	if w.path != "/items/categories/pe/"+item1+"/update" {
		t.Fatal(w.path)
	}
	if got, want := canon(t, se.maskReceipts(v.ID, w.body)), canon(t, p.Body); got != want {
		t.Fatalf("预览和发出去的不一样：\n发出：%s\n预览：%s", got, want)
	}
	var m map[string]json.RawMessage
	_ = json.Unmarshal(w.body, &m)
	for _, k := range append(append([]string{}, updateReadOnlyKeys...), "dlc_info", "pri_effect_type", "sub_effect_type") {
		if _, ok := m[k]; ok {
			t.Errorf("带了 %s", k)
		}
	}
	if string(m["mod_version"]) != `"3.9"` || string(m["info"]) != `"<p>新的介绍</p>"` || string(m["update_summary"]) != `"修了齿轮"` ||
		string(m["mystery_key"]) != `{"keep":[1,2]}` || !strings.Contains(string(m["discount"]), `"is_activity_discount":7`) {
		t.Fatalf("%s %s %s %s", m["mod_version"], m["info"], m["mystery_key"], m["discount"])
	}
	var res []map[string]any
	_ = json.Unmarshal(m["res"], &res)
	if len(res) != 1 || res[0]["res_id"] != nil || res[0]["add_version"] != true || res[0]["res_name"] != "新.zip" || res[0]["cdn_url"] == nil {
		t.Fatalf("res：%s", m["res"])
	}
	var ch []map[string]any
	_ = json.Unmarshal(m["channel"], &ch)
	if len(ch) != 2 || ch[0]["version"] != float64(2) || ch[1]["channel_url"] != "https://x19.fp.ps.netease.com/file/old5" {
		t.Fatalf("channel：%s", m["channel"])
	}
	keys := topKeysOf(w.body)
	if keys[0] != "item_name" || keys[len(keys)-1] != "is_check_apply" || !slices.Contains(keys, "mystery_key") ||
		slices.Index(keys, "mystery_key") > slices.Index(keys, "pri_type") {
		t.Fatalf("键的先后：%v", keys)
	}
}

func topKeysOf(raw []byte) []string {
	keys, _, _ := orderedObject(raw)
	return keys
}

// 进程在各个阶段退出之后接着做：传到一半（已传的文件不重传）；准备写（committing，什么都没发）接着写；已经在写（writing）
// 记成结果不明、不再发。
func TestSendResumesAfterRestart(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{})
	se.ne.mu.Lock()
	se.ne.uploadFails[3] = "hang" // 第 3 个文件传到一半服务退出
	se.ne.mu.Unlock()
	se.mustSend(v.ID, true)
	if _, err := se.s.RunSends(se.ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		se.ne.mu.Lock()
		hanging := se.ne.hanging
		se.ne.mu.Unlock()
		// 等第 3 个文件的请求整个到了假服务器、卡住了再退出（只等进度的话，请求可能半路被取消，假服务器收到半截表单）。
		return se.s.progressOf(v.ID) != nil && se.s.progressOf(v.ID).FileID != 0 && len(se.ne.uploaded()) == 2 && hanging == 1
	})
	se.s.stopRun(v.ID) // 模拟服务退出：后台任务的 ctx 取消
	se.s.WaitSends()
	if st, ph := se.phase(v.ID); st != StateSending || ph != PhaseUploading || se.get(se.op, v.ID).Send.FilesDone != 2 {
		t.Fatalf("退出时：%s %s", st, ph)
	}
	se.restart()
	se.run()
	if st, ph := se.phase(v.ID); st != StateSending || ph != PhaseAwaitingCommit {
		t.Fatalf("接着传：%s %s", st, ph)
	}
	names := map[string]int{}
	for _, u := range se.ne.uploaded() {
		names[u.name]++
	}
	if names["奇思联动.zip"] != 1 || names["3.png"] != 1 || names["5.png"] != 1 || names["6.png"] != 1 {
		t.Fatalf("重传了：%v", names)
	}
	// committing：什么都没发，重启后接着写。
	se.exec(`UPDATE submission_sends SET phase = 'committing' WHERE submission_id = ?`, v.ID)
	se.restart()
	se.run()
	if st, _ := se.phase(v.ID); st != StateSent || se.ne.writeCount() != 1 {
		t.Fatalf("committing 接着写：%s，写了 %d 次", st, se.ne.writeCount())
	}
	// writing：写作品的请求可能已经发出去了——重启后结果不明，不再发。
	v2 := se.approvedNew(newOpts{free: true})
	se.mustSend(v2.ID, true)
	se.run()
	se.exec(`UPDATE submission_sends SET phase = 'writing' WHERE submission_id = ?`, v2.ID)
	se.restart()
	se.run()
	v2 = se.get(se.op, v2.ID)
	if v2.State != StateUnknown || v2.Send.ErrorCode != "interrupted" || se.ne.writeCount() != 1 || !v2.Can.SendCheck {
		t.Fatalf("writing：%s %+v，写了 %d 次", v2.State, v2.Send, se.ne.writeCount())
	}
}

func sleepShort() { time.Sleep(10 * time.Millisecond) }

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for range 500 {
		if cond() {
			return
		}
		sleepShort()
	}
	t.Fatal("等不到")
}

// 写作品的请求超时、断线、5xx、回复不是 JSON：结果不明，没有第二个写请求；核对列出写之后新出现的作品（写之前就有的同名作品
// 不算）。再发要等够 30 分钟、之后做两次相隔至少 5 分钟、都没发现新作品的核对、带确认字段（文件不重传）；找到了不能再建，只能
// 算成功并选中它。
func TestSendUnknownAndCheck(t *testing.T) {
	for _, kind := range []string{"timeout", "drop", "502", "html"} {
		t.Run(kind, func(t *testing.T) {
			se := newSendEnv(t)
			// 写之前作品列表里就有一件同名的（旧的）：核对时不能把它当成新建的。
			se.ne.putItem("4600000000000000099", `{"item_id":"4600000000000000099","item_name":"青铜重工：奇思联动","status":"online"}`)
			v := se.approvedNew(newOpts{free: true})
			se.ne.failWrites(kind)
			se.mustSend(v.ID, false)
			se.run()
			v = se.get(se.op, v.ID)
			if v.State != StateUnknown || v.Send.Result != ResultUnknown || v.Send.ErrorCode != "write_unknown" || se.ne.writeCount() != 1 ||
				v.Can.Send || v.Can.Cancel || !v.Can.SendCheck || v.Can.SendResolve || v.Send.Retry == nil || v.Send.Retry.Blocked != "retry_too_soon" {
				t.Fatalf("%s %+v %+v，写了 %d 次", v.State, v.Send, v.Can, se.ne.writeCount())
			}
			se.run() // 再跑一轮也不会再发
			_, err := se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", true)
			wantCode(t, err, "check_required")
			v, err = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
			if err != nil || len(v.Send.Check.Found) != 0 || v.Send.Check.Outcome != CheckNone || v.Send.Check.CanRetry || v.Send.Check.CanMarkSent ||
				v.Send.Retry.CleanChecks != 0 {
				t.Fatalf("核对：%+v %+v %v", v.Send.Check, v.Send.Retry, err)
			}
			_, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", true)
			wantCode(t, err, "retry_too_soon")
			se.clock.Advance(RetryWaitNew)
			v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
			if v.Send.Retry.CleanChecks != 1 || v.Send.Retry.Blocked != "checks_required" || v.Send.Retry.NextCheckAt != v.Send.Check.CheckedAt+300 {
				t.Fatalf("第一次有效核对：%+v", v.Send.Retry)
			}
			se.clock.Advance(time.Minute) // 隔得太近的不算
			v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
			_, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", true)
			wantCode(t, err, "checks_required")
			se.clock.Advance(RetryCheckGap)
			v, _ = se.s.Check(se.ctx, se.op, v.ID, v.Revision)
			if !v.Send.Retry.Allowed || v.Send.Retry.CleanChecks != 2 || !v.Send.Check.CanRetry || !v.Can.SendRetry {
				t.Fatalf("两次有效核对：%+v", v.Send.Retry)
			}
			_, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", false)
			wantCode(t, err, "confirmation_required")
			uploads := len(se.ne.uploaded())
			v, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", true)
			if err != nil || v.State != StateSending || v.Send.Phase != PhaseAwaitingCommit {
				t.Fatalf("再发：%v %+v", err, v.Send)
			}
			v, _ = se.s.Commit(se.ctx, se.op, v.ID, v.Revision)
			se.run()
			if v = se.get(se.op, v.ID); v.State != StateSent || se.ne.writeCount() != 2 || len(se.ne.uploaded()) != uploads {
				t.Fatalf("再发之后：%s，写了 %d 次，传了 %d 个", v.State, se.ne.writeCount(), len(se.ne.uploaded())-uploads)
			}
		})
	}
	// 建成了但回 502：核对找到它、平台认出来就是它（读详情，宣传图的地址和回执一样），不能再建，算成功、挂上上架项。
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	se.ne.failWrites("applied502")
	se.mustSend(v.ID, false)
	se.run()
	v = se.get(se.op, v.ID)
	v, err := se.s.Check(se.ctx, se.op, v.ID, v.Revision)
	if err != nil || len(v.Send.Check.Found) != 1 || v.Send.Check.CanRetry || v.Send.Check.Outcome != CheckMatched || !v.Send.Check.Found[0].SameName ||
		v.Send.Check.Found[0].Match != MatchSame || v.Send.Retry.Blocked != "found_on_netease" {
		t.Fatalf("核对：%+v %v", v.Send.Check, err)
	}
	found := v.Send.Check.Found[0].ItemID
	se.clock.Advance(time.Hour)
	_, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveRetry, "", true)
	wantCode(t, err, "found_on_netease")
	_, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, "4600000000000000099", false)
	wantCode(t, err, "bad_item_id")
	v, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveSent, found, false)
	if err != nil || v.State != StateSent || v.Send.ItemID != found || v.Send.ListingID == nil || se.ne.writeCount() != 1 {
		t.Fatalf("算成功：%v %s %+v", err, v.State, v.Send)
	}
}

// 网易明确拒绝（原文照存）、没登录（没处理）、要排队确认（没带作品编号：当结果不明，这一版不提供确认排队后再发，不能取消、
// 不能由审批人撤销，能核对、定结论——这里放弃）；失败的能原样再发，也能由提交人撤回到草稿。
func TestSendRejectedNoLoginAndQueue(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	se.ne.failWrites("rejected")
	se.mustSend(v.ID, false)
	se.run()
	v = se.get(se.op, v.ID)
	if v.State != StateFailed || v.Send.Result != ResultRejected || v.Send.NeteaseStatus != "params error" ||
		string(v.Send.NeteaseErrors) != `{"res":{"0":{"res_url":["文件不存在"]}}}` || !v.Can.Send || v.Can.SendCheck {
		t.Fatalf("被拒：%s %+v", v.State, v.Send)
	}
	se.ne.failWrites("no_login")
	v = se.mustSend(v.ID, false)
	se.run()
	if v = se.get(se.op, v.ID); v.State != StateFailed || v.Send.Result != ResultNoLogin || v.Send.ErrorCode != "netease_no_login" ||
		se.ne.writeCount() != 2 {
		t.Fatalf("没登录：%s %+v", v.State, v.Send)
	}
	se.ne.failWrites("need_check")
	se.mustSend(v.ID, false)
	se.run()
	v = se.get(se.op, v.ID)
	if v.State != StateConfirmQueue || v.Send.QueueLength == nil || *v.Send.QueueLength != 42 || v.Can.SendConfirmQueue || !v.Can.SendCheck ||
		v.Can.SendCancel || v.Can.Cancel || len(se.ne.order) != 0 || v.Send.Retry == nil {
		t.Fatalf("排队：%s %+v %+v", v.State, v.Send, v.Can)
	}
	_, err := se.s.ConfirmQueue(se.ctx, se.op, v.ID, v.Revision)
	wantCode(t, err, "queue_confirm_unverified")
	wantCode(t, se.s.CheckSendAction(se.ctx, se.op, v.ID, v.Revision, SendActionConfirmQueue), "queue_confirm_unverified")
	if v, err = se.s.Check(se.ctx, se.op, v.ID, v.Revision); err != nil || v.Send.Check.Outcome != CheckNone || !v.Can.SendResolve {
		t.Fatalf("排队时核对：%v %+v", err, v.Send.Check)
	}
	// 不能取消（r10 复查 N3）、不能由审批人撤销；放弃要带确认字段，放弃之后提交结束（cancelled），没再写网易。
	_, err = se.s.CancelSend(se.ctx, se.op, v.ID, v.Revision)
	wantCode(t, err, "bad_state")
	_, err = se.s.Cancel(se.ctx, se.boss, v.ID, v.Revision, "排队了，撤掉", true)
	wantCode(t, err, "bad_state")
	_, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveAbandon, "", false)
	wantCode(t, err, "confirmation_required")
	if v, err = se.s.Resolve(se.ctx, se.op, v.ID, v.Revision, ResolveAbandon, "", true); err != nil || v.State != StateCancelled || v.EndedAt == nil ||
		v.Send == nil || !v.Send.Abandoned || v.Send.AbandonedAt == nil || v.Can.Send || se.ne.writeCount() != 3 {
		t.Fatalf("放弃：%v %s %+v", err, v.State, v.Send)
	}
	// 被拒之后回执作废、再发时重传了一遍（4 + 4）；没登录、排队之后再发沿用回执。
	if uploads := len(se.ne.uploaded()); uploads != 8 {
		t.Fatalf("传了 %d 个", uploads)
	}
	// 失败的提交：提交人撤回到草稿（改了要重新提交审批）。
	v2 := se.approvedNew(newOpts{free: true})
	se.ne.failWrites("rejected")
	se.mustSend(v2.ID, false)
	se.run()
	v2 = se.get(se.owner, v2.ID)
	if !v2.Can.Withdraw {
		t.Fatalf("%+v", v2.Can)
	}
	if v2, err = se.s.Withdraw(se.ctx, se.owner, v2.ID, v2.Revision); err != nil || v2.State != StateDraft {
		t.Fatalf("撤回：%v", err)
	}
}

// 上传：超时、断线、5xx 换个凭证重传（最多 3 次）；4xx 不重传，这次发送失败；回执没传过的不算。
func TestSendUploadRetries(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	se.ne.mu.Lock()
	se.ne.uploadFails[1] = "503"
	se.ne.uploadFails[2] = "503"
	se.ne.mu.Unlock()
	se.mustSend(v.ID, true)
	se.run()
	if st, ph := se.phase(v.ID); st != StateSending || ph != PhaseAwaitingCommit || se.ne.tokens != 6 {
		t.Fatalf("重传：%s %s，凭证 %d 个", st, ph, se.ne.tokens)
	}
	if _, err := se.s.CancelSend(se.ctx, se.op, v.ID, se.get(se.op, v.ID).Revision); err != nil { // 同一个账号同时只发一份
		t.Fatal(err)
	}
	v2 := se.approvedNew(newOpts{free: true})
	se.ne.mu.Lock()
	se.ne.uploadFails[se.ne.uploadN+1] = "401"
	se.ne.mu.Unlock()
	before := se.ne.tokens
	se.mustSend(v2.ID, true)
	se.run()
	v2 = se.get(se.op, v2.ID)
	if v2.State != StateFailed || v2.Send.ErrorCode != "upload_rejected" || se.ne.tokens != before+1 {
		t.Fatalf("4xx：%s %+v，凭证 %d 个", v2.State, v2.Send, se.ne.tokens-before)
	}
}

// 发送前检查、一个账号同时只发一份、并发点两次只起一个任务、权限、取消（已传的文件下次不重传）。
func TestSendGuards(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true})
	_, err := se.s.Send(se.ctx, se.boss, v.ID, v.Revision, true) // 没有 works.operate
	wantCode(t, err, "forbidden")
	_, err = se.s.Preview(se.ctx, se.boss, v.ID)
	wantCode(t, err, "forbidden")
	// 同步生成电脑版（新开）：挡住。
	se.exec(`UPDATE submissions SET form = json_set(form, '$.sync_pc', json('true')) WHERE id = ?`, v.ID)
	err = se.s.CheckSendAction(se.ctx, se.op, v.ID, se.get(se.op, v.ID).Revision, SendActionSend)
	var be *SendBlockedError
	if !errors.As(err, &be) || !slices.Equal(be.Codes, []string{"sync_pc_unverified"}) {
		t.Fatalf("同步生成电脑版：%v", err)
	}
	se.exec(`UPDATE submissions SET form = json_remove(form, '$.sync_pc', '$.is_original') WHERE id = ?`, v.ID)
	err = se.s.CheckSendAction(se.ctx, se.op, v.ID, se.get(se.op, v.ID).Revision, SendActionSend)
	if !errors.As(err, &be) || !slices.Equal(be.Codes, []string{"is_original"}) {
		t.Fatalf("没写是否原创：%v", err)
	}
	se.exec(`UPDATE submissions SET form = json_set(form, '$.is_original', json('true')) WHERE id = ?`, v.ID)
	// 并发点两次：同一个 revision，只有一次成。
	rev := se.get(se.op, v.ID).Revision
	_, err1 := se.s.Send(se.ctx, se.op, v.ID, rev, true)
	_, err2 := se.s.Send(se.ctx, se.op, v.ID, rev, true)
	if err1 != nil || err2 == nil {
		t.Fatalf("%v %v", err1, err2)
	}
	// 同一个账号的另一份：409 send_busy。
	other := se.approvedNew(newOpts{free: true})
	_, err = se.s.Send(se.ctx, se.op, other.ID, other.Revision, true)
	wantCode(t, err, "send_busy")
	se.run()
	// 取消（待确认）：回到已批准，回执留着；再发不重传。
	v = se.get(se.op, v.ID)
	v, err = se.s.CancelSend(se.ctx, se.op, v.ID, v.Revision)
	if err != nil || v.State != StateApproved || v.Send.FilesDone != 4 {
		t.Fatalf("取消：%v %+v", err, v.Send)
	}
	uploads := len(se.ne.uploaded())
	se.mustSend(v.ID, false)
	se.run()
	if v = se.get(se.op, v.ID); v.State != StateSent || len(se.ne.uploaded()) != uploads {
		t.Fatalf("取消后再发：%s，多传了 %d 个", v.State, len(se.ne.uploaded())-uploads)
	}
	// 写作品中、结果不明的不能取消、不能撤销。
	v3 := se.approvedNew(newOpts{free: true})
	se.ne.failWrites("502")
	se.mustSend(v3.ID, false)
	se.run()
	v3 = se.get(se.op, v3.ID)
	_, err = se.s.CancelSend(se.ctx, se.op, v3.ID, v3.Revision)
	wantCode(t, err, "bad_state")
	_, err = se.s.Cancel(se.ctx, se.boss, v3.ID, v3.Revision, "不要了", true)
	wantCode(t, err, "bad_state")
	// 电脑版的提交：不支持。
	pc, err := se.s.Create(se.ctx, se.owner, CreateInput{Kind: KindNew, AccountID: 1, Platform: "pc"})
	if err != nil {
		t.Fatal(err)
	}
	se.exec(`UPDATE submissions SET state = 'approved' WHERE id = ?`, pc.ID)
	err = se.s.CheckSendAction(se.ctx, se.op, pc.ID, se.get(se.op, pc.ID).Revision, SendActionSend)
	if !errors.As(err, &be) || !slices.Contains(be.Codes, "not_supported") {
		t.Fatalf("电脑版：%v", err)
	}
	if ae, ok := apperr.As(err); !ok || ae.Code != "send_blocked" {
		t.Fatalf("%v", err)
	}
}

// 授权证明的写法（真机 2026-12-10）：写作品被网易明确拒绝之后再发——回执在被拒时作废（settle），再发重传全部文件、按新的回执
// 重新拼正文，授权证明是地址字符串，写一次就建成。回执里没有地址：拼不出正文（body_failed），不写。
func TestSendProofURLAndResendAfterRejected(t *testing.T) {
	se := newSendEnv(t)
	v := se.approvedNew(newOpts{free: true, proof: true})
	se.ne.failWrites("rejected")
	se.mustSend(v.ID, false)
	se.run()
	if v = se.get(se.op, v.ID); v.State != StateFailed || v.Send.ErrorCode != "netease_rejected" || se.ne.writeCount() != 1 {
		t.Fatalf("被拒：%s %+v", v.State, v.Send)
	}
	first := len(se.ne.uploaded())
	rec, _ := loadReceipts(se.ctx, se.conn, v.ID)
	if first != len(v.Files) || len(rec[v.ID]) != 0 {
		t.Fatalf("传了 %d 个，被拒之后回执还剩 %d 个", first, len(rec[v.ID]))
	}
	se.mustSend(v.ID, false)
	se.run()
	if v = se.get(se.op, v.ID); v.State != StateSent || se.ne.writeCount() != 2 || len(se.ne.uploaded()) != 2*first {
		t.Fatalf("再发：%s %+v，写 %d 次、传 %d 个", v.State, v.Send, se.ne.writeCount(), len(se.ne.uploaded()))
	}
	var m map[string]json.RawMessage
	_ = json.Unmarshal(se.ne.lastWrite().body, &m)
	rec, _ = loadReceipts(se.ctx, se.conn, v.ID)
	want := ""
	for _, f := range v.Files {
		if f.Role == RoleProof {
			want = rec[v.ID][f.ID].URL
		}
	}
	if want == "" || string(m["corp_proof_image"]) != `"`+want+`"` {
		t.Fatalf("授权证明：%s，回执的地址 %q", m["corp_proof_image"], want)
	}

	// 回执里没有地址：拼不出正文，不写。
	w := se.approvedNew(newOpts{free: true, proof: true})
	se.mustSend(w.ID, true)
	se.run()
	se.exec(`UPDATE submission_receipts SET url = NULL WHERE file_id IN (SELECT id FROM submission_files WHERE submission_id = ? AND role = 'proof')`, w.ID)
	w = se.get(se.op, w.ID)
	if _, err := se.s.Commit(se.ctx, se.op, w.ID, w.Revision); err != nil {
		t.Fatal(err)
	}
	se.run()
	if w = se.get(se.op, w.ID); w.State != StateFailed || w.Send.ErrorCode != "body_failed" || !strings.Contains(w.Send.Reason, "授权证明的回执里没有地址") ||
		se.ne.writeCount() != 2 {
		t.Fatalf("没有地址：%s %+v", w.State, w.Send)
	}
}
