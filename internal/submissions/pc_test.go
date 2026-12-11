package submissions

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// pcReadyOptions 是读到了电脑版一侧的选项（照 2026-12-09 真机的形状删减：次类别 35、36，标签 86、88、110、170，图位 7 好友动态
// 160×90 推定必填、1001 轮播图1 400×225 可选）。
func pcReadyOptions() FormOptions {
	o := readyOptions()
	o.PC = &PCOptions{Status: SlotsReady, PriType: PCPriType, SubTypes: []IDTitle{{35, "农业类"}, {36, "装饰类"}},
		Tags: []IDTitle{{86, "动作"}, {88, "休闲"}, {110, "建筑"}, {170, "工业"}}, TagLimit: PCTagLimit, BriefLimit: MaxPCBriefRunes,
		NameLimit: MaxTitleRunes, TagLimitInferred: true,
		Slots: []PCSlot{{ID: 7, Title: "好友动态", Width: 160, Height: 90, Required: true, RequiredInferred: true},
			{ID: 1001, Title: "轮播图1", Width: 400, Height: 225, RequiredInferred: true}}}
	return o
}

func pcCodes(blockers []string) []string {
	var out []string
	for _, b := range blockers {
		if strings.HasPrefix(b, "pc_") {
			out = append(out, b)
		}
	}
	return out
}

// 新建：sync_pc 不开时 pc_* 留着也不查；开了每个 pc_ 代号各有触发的例子、blocker_details 的文字；电脑版图位按电脑版的图位表进门
// 检查（同一个编号和手机版的宣传图各走各的）；电脑版一侧没读到时 pc_config。
func TestPCSyncNew(t *testing.T) {
	e := newEnv(t)
	opts := &fakeOptions{o: pcReadyOptions()}
	e.s.Forms = opts
	sub := e.newDraft(e.owner, KindNew, 0)
	v := e.mustSave(e.owner, sub.ID, rawPatch(FieldPCItemName, `"  电脑版  "`, FieldPCTags, `[1,1]`, FieldPCSubType, `999`))
	if len(pcCodes(v.Blockers)) != 0 || v.Form.str(FieldPCItemName) != "电脑版" {
		t.Fatalf("没开同步：%v %s", v.Blockers, v.Form)
	}
	v = e.mustSave(e.owner, sub.ID, rawPatch(FieldSyncPC, `true`, FieldPCItemName, `""`))
	want := []string{"pc_item_name", "pc_sub_type", "pc_tags", "pc_brief", "pc_info", "pc_required_images"}
	if got := pcCodes(v.Blockers); !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
	if v.BlockerDetails["pc_item_name"] != "未填：电脑版名称" || v.BlockerDetails["pc_sub_type"] != "不符：电脑版次类别" ||
		v.BlockerDetails["pc_tags"] != "不符：电脑版标签" || v.BlockerDetails["pc_required_images"] != "未上传：电脑版好友动态" {
		t.Fatalf("%v", v.BlockerDetails)
	}
	v = e.mustSave(e.owner, sub.ID, rawPatch(FieldPCItemName, `"齿轮工坊PC"`, FieldPCSubType, `35`, FieldPCTags, `[86,88,110,170]`,
		FieldPCBrief, `"简介\n第二行"`, FieldPCInfo, `"<p>介绍<script>x</script></p>"`))
	if got := pcCodes(v.Blockers); !slices.Equal(got, []string{"pc_tags", "pc_required_images"}) || v.BlockerDetails["pc_tags"] != "电脑版标签最多 3 个" ||
		v.Form.str(FieldPCInfo) != "<p>介绍</p>" {
		t.Fatalf("%v %v %s", got, v.BlockerDetails, v.Form.str(FieldPCInfo))
	}
	for k, raw := range map[string]string{FieldPCBrief: `"有\u0007控制字符"`, FieldSyncPC: `"yes"`, FieldPCTags: `["a"]`, FieldPCSubType: `-1`} {
		_, err := e.save(e.owner, sub.ID, rawPatch(k, raw))
		wantCode(t, err, "bad_"+k)
	}
	e.mustSave(e.owner, sub.ID, rawPatch(FieldPCTags, `[88,110]`))
	if _, err := e.upload(e.owner, sub.ID, RolePCImage, slotPtr(7), "7.png", pngBytes(t, 992, 558)); !IsRejected(err) ||
		!strings.Contains(err.Error(), "电脑版图位 7（好友动态）要 160×90") {
		t.Fatalf("尺寸不对：%v", err)
	}
	_, err := e.upload(e.owner, sub.ID, RolePCImage, slotPtr(3), "3.png", pngBytes(t, 160, 90))
	wantCode(t, err, "bad_slot")
	e.mustUpload(e.owner, sub.ID, RoleImage, slotPtr(7), "pe7.png", pngBytes(t, 200, 200)) // 手机版的 7 是另一张图位表
	e.mustUpload(e.owner, sub.ID, RolePCImage, slotPtr(7), "pc7.png", pngBytes(t, 160, 90))
	if v = e.get(e.owner, sub.ID); len(pcCodes(v.Blockers)) != 0 {
		t.Fatalf("齐了：%v", v.Blockers)
	}
	o, _ := e.s.OptionsFor(e.ctx, &v.Submission)
	if o.PC == nil || !o.PC.CanEnable || o.PC.LockedOn || !o.PC.Slots[0].RequiredInferred {
		t.Fatalf("%+v", o.PC)
	}
	// 电脑版一侧还没读到：开着同步就 pc_config，也不收电脑版宣传图。
	pending := pcReadyOptions()
	pending.PC = EmptyPCOptions(SlotsPending)
	opts.put(pending)
	if v = e.get(e.owner, sub.ID); !slices.Equal(pcCodes(v.Blockers), []string{"pc_config"}) {
		t.Fatalf("%v", v.Blockers)
	}
	_, err = e.upload(e.owner, sub.ID, RolePCImage, slotPtr(1001), "1001.png", pngBytes(t, 400, 225))
	wantCode(t, err, "pc_config")
	// 电脑版的提交带了 sync_pc：不查这一组，选项里没有 pc。
	pc, err := e.s.Create(e.ctx, e.owner, CreateInput{Kind: KindNew, AccountID: 1, Platform: "pc"})
	if err != nil {
		t.Fatal(err)
	}
	v = e.mustSave(e.owner, pc.ID, rawPatch(FieldSyncPC, `true`))
	if o, _ := e.s.OptionsFor(e.ctx, &v.Submission); len(pcCodes(v.Blockers)) != 0 || o.PC != nil {
		t.Fatalf("电脑版的提交：%v %+v", v.Blockers, o.PC)
	}
	// 电脑版的提交、手机版里主类别不是 add-ons 的：这一组按不认识的键——形状不对也收、原样存、不过滤、不出 pc_*。
	odd := rawPatch(FieldSyncPC, `"yes"`, FieldPCTags, `["a"]`, FieldPCSubType, `-1`, FieldPCInfo, `"<script>x</script>"`)
	v = e.mustSave(e.owner, pc.ID, odd)
	if string(v.Form[FieldSyncPC]) != `"yes"` || string(v.Form[FieldPCTags]) != `["a"]` || v.Form.str(FieldPCInfo) != "<script>x</script>" ||
		len(pcCodes(v.Blockers)) != 0 {
		t.Fatalf("电脑版的提交：%s %v", v.Form, v.Blockers)
	}
	other := e.newDraft(e.owner, KindNew, 0)
	v = e.mustSave(e.owner, other.ID, rawPatch(FieldPriType, `1`, FieldSyncPC, `"yes"`, FieldPCBrief, `7`))
	if string(v.Form[FieldSyncPC]) != `"yes"` || string(v.Form[FieldPCBrief]) != `7` || len(pcCodes(v.Blockers)) != 0 {
		t.Fatalf("别的类型：%s %v", v.Form, v.Blockers)
	}
	_, err = e.save(e.owner, other.ID, rawPatch(FieldPriType, `2`)) // 改回 add-ons：这一组又要查
	wantCode(t, err, "bad_pc_brief")
	if changeDigest(Form{FieldSyncPC: []byte(`true`)}, "pc") != changeDigest(Form{}, "pc") ||
		changeDigest(Form{FieldSyncPC: []byte(`true`)}, "pe") == changeDigest(Form{}, "pe") {
		t.Fatal("不适用的电脑版键不算改动、适用的算")
	}
}

// pcDetail 是照 2026-12-09 探测报告第十一节的形状编的已同步的手机版作品详情（sync_item_info 18 个键里取相关的；channel 有
// 带 version 的 7、不带 version 的旧图位 8）。
func pcDetail(synced string, canSync string) string {
	extra := `"is_original":true,"sync_pc_flag":` + synced + `,"is_sync":false,"can_synchronize_pc_old":false` + canSync
	if synced == "true" {
		extra += `,"relate_item_id":"4657000000000009999","sync_item_info":{"item_id":"4657000000000009999","item_name":"齿轮工坊PC",` +
			`"category":"comp","pri_type":3,"sub_type":35,"tag":[88,110],"brief":"简介第一行\r\n第二行","info":"<p>介绍<img src=\"` + baseImg + `\"></p>",` +
			`"available_scope":"client/server","requirement":[],"include_map":false,"game_host":null,"mc_version":[],"rarity":0,"status":"online",` +
			`"weak_offline":false,"weak_offline_reason":"","channel":[{"channel_id":7,"channel_url":"` + baseC3 + `","version":1},` +
			`{"channel_id":8,"channel_url":"` + baseC3 + `"}]}`
	}
	return strings.Replace(realDetail("名字"), `"is_original":true`, extra, 1)
}

// 更新：网易上已同步的预填 pc_*、给出现有的电脑版图（旧图位只读带出）、沿用现有的图不要求重传、关不掉；没同步且网易说不能同步
// 的开不了。
func TestPCSyncUpdate(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	fb := &fakeBases{}
	fb.set(item1, pcDetail("true", ""), nil)
	e.s.Bases = fb
	e.s.Forms = &fakeOptions{o: pcReadyOptions()}
	upd := e.newDraft(e.owner, KindUpdate, 1)
	e.runBases()
	v := e.get(e.owner, upd.ID)
	want := map[string]string{FieldSyncPC: "true", FieldPCItemName: `"齿轮工坊PC"`, FieldPCSubType: "35", FieldPCTags: "[88,110]",
		FieldPCBrief: `"简介第一行\n第二行"`, FieldPCInfo: `"<p>介绍<img src=\"` + baseImg + `\"></p>"`}
	for k, w := range want {
		if string(v.Form[k]) != w {
			t.Errorf("预填 %s = %s，want %s", k, v.Form[k], w)
		}
	}
	b := e.base(upd.ID)
	if len(b.PCImages) != 2 || b.PCImages[0].Slot != 7 || b.PCImages[0].Version != 1 || b.PCImages[1].Slot != 8 || b.PCImages[1].Version != 0 ||
		b.PCItemID != "4657000000000009999" {
		t.Fatalf("现状：%+v %s", b.PCImages, b.PCItemID)
	}
	if !slices.Equal(v.Blockers, []string{"no_change"}) {
		t.Fatalf("沿用现有的图：%v", v.Blockers)
	}
	o, _ := e.s.OptionsFor(e.ctx, &v.Submission)
	if !o.PC.LockedOn || !o.PC.CanEnable {
		t.Fatalf("%+v", o.PC)
	}
	if v = e.mustSave(e.owner, upd.ID, rawPatch(FieldSyncPC, `false`)); !slices.Contains(v.Blockers, "pc_locked") {
		t.Fatalf("关掉：%v", v.Blockers)
	}
	// 没同步过、网易说不能同步：开了 pc_not_allowed。
	e.exec(`UPDATE submissions SET state = 'cancelled', ended_at = 1 WHERE id = ?`, upd.ID)
	e.clock.Advance(BaseReuseWithin + time.Second)
	fb.set(item1, pcDetail("false", `,"can_synchronize_pc":false`), nil)
	upd2 := e.newDraft(e.owner, KindUpdate, 1)
	e.runBases()
	v = e.mustSave(e.owner, upd2.ID, rawPatch(FieldSyncPC, `true`))
	o, _ = e.s.OptionsFor(e.ctx, &v.Submission)
	if !slices.Equal(pcCodes(v.Blockers), []string{"pc_not_allowed"}) || o.PC.CanEnable || o.PC.DisabledReason != "pc_not_allowed" {
		t.Fatalf("%v %+v", v.Blockers, o.PC)
	}
}
