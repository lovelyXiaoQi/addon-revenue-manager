package submissions

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 评审 r9 M2：更新已同步的作品，资料里预填的、一个字没改的电脑版值（标签 4 个、次类别不在此刻的选项里）不按平台自定的上限和
// 选项去挡；改了的才查。什么都没改时连电脑版的配置没读到也不挡；传了电脑版宣传图就算改了。
func TestPCUpdateChecksOnlyChangedKeys(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	fb := &fakeBases{}
	d := strings.Replace(pcDetail("true", ""), `"sub_type":35,"tag":[88,110]`, `"sub_type":15,"tag":[86,88,110,170]`, 1)
	fb.set(item1, d, nil)
	e.s.Bases = fb
	opts := &fakeOptions{o: pcReadyOptions()}
	e.s.Forms = opts
	upd := e.newDraft(e.owner, KindUpdate, 1)
	e.runBases()
	v := e.get(e.owner, upd.ID)
	if string(v.Form[FieldPCSubType]) != "15" || string(v.Form[FieldPCTags]) != "[86,88,110,170]" || !slices.Equal(v.Blockers, []string{"no_change"}) {
		t.Fatalf("预填后没改：%s %s %v", v.Form[FieldPCSubType], v.Form[FieldPCTags], v.Blockers)
	}
	// 改成和网易上一样的值：照样不查。
	v = e.mustSave(e.owner, upd.ID, rawPatch(FieldPCTags, `[86, 88, 110, 170]`, FieldPCSubType, `15`))
	if len(pcCodes(v.Blockers)) != 0 {
		t.Fatalf("和现状一样：%v", v.Blockers)
	}
	// 改了才查：次类别不在选项里、标签超过上限。
	v = e.mustSave(e.owner, upd.ID, rawPatch(FieldPCSubType, `16`, FieldPCTags, `[86,88,110,170,88]`))
	if got := pcCodes(v.Blockers); !slices.Equal(got, []string{"pc_sub_type", "pc_tags"}) {
		t.Fatalf("改了：%v", got)
	}
	v = e.mustSave(e.owner, upd.ID, rawPatch(FieldPCSubType, `35`, FieldPCTags, `[86,88]`, FieldPCBrief, `""`))
	if got := pcCodes(v.Blockers); !slices.Equal(got, []string{"pc_brief"}) {
		t.Fatalf("改成选项里的、简介清空：%v", got)
	}
	// 删掉改过的键 = 照网易上的；什么都没改时电脑版一侧没读到也不挡。
	v = e.mustSave(e.owner, upd.ID, rawPatch(FieldPCSubType, `null`, FieldPCTags, `null`, FieldPCBrief, `null`))
	pending := pcReadyOptions()
	pending.PC = EmptyPCOptions(SlotsPending)
	opts.put(pending)
	if v = e.get(e.owner, upd.ID); len(pcCodes(v.Blockers)) != 0 {
		t.Fatalf("没改、配置没读到：%v", v.Blockers)
	}
	opts.put(pcReadyOptions())
	e.mustUpload(e.owner, upd.ID, RolePCImage, slotPtr(1001), "1001.png", pngBytes(t, 400, 225))
	opts.put(pending)
	if v = e.get(e.owner, upd.ID); !slices.Equal(pcCodes(v.Blockers), []string{"pc_config"}) {
		t.Fatalf("传了电脑版宣传图：%v", v.Blockers)
	}
	// 必填的电脑版图位：更新已同步的不要求（网易上没有图位 7 也不挡；同手机版更新不要求必填图位）。
	opts.put(pcReadyOptions())
	if v = e.get(e.owner, upd.ID); len(pcCodes(v.Blockers)) != 0 {
		t.Fatalf("更新不要求必填图位：%v", v.Blockers)
	}
}

// 评审 r9 M3：同步生成电脑版只对手机版 add-ons。电脑版那件（详情里同样 sync_pc_flag: true、relate_item_id 指回手机版）的更新：
// 资料里不预填 sync_pc，现状里不给电脑版那几样、pe_item_id 是手机版那件，没有 pc_locked，选项里没有 pc。
func TestPCPlatformSyncedItem(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	fb := &fakeBases{}
	pcItem := "4600000000000000002"
	plain := strings.Replace(realDetail("齿轮工坊PC"), item1, pcItem, 1)
	synced := strings.Replace(plain, `"is_original":true`, `"is_original":true,"sync_pc_flag":true,"relate_item_id":"`+item1+`"`, 1)
	fb.set(pcItem, synced, nil)
	e.s.Bases = fb
	e.s.Forms = &fakeOptions{o: pcReadyOptions()}
	pc, err := e.s.Create(e.ctx, e.owner, CreateInput{Kind: KindUpdate, AccountID: 1, Platform: "pc", ListingID: listingPtr(2)})
	if err != nil {
		t.Fatal(err)
	}
	e.runBases()
	v := e.get(e.owner, pc.ID)
	b := e.base(pc.ID)
	o, _ := e.s.OptionsFor(e.ctx, &v.Submission)
	if _, ok := v.Form[FieldSyncPC]; ok || b.PEItemID != item1 || b.PCItemID != "" || o.PC != nil || !slices.Equal(v.Blockers, []string{"no_change"}) {
		t.Fatalf("电脑版的更新：sync_pc=%s pe=%q pc=%q pc 选项=%v %v", v.Form[FieldSyncPC], b.PEItemID, b.PCItemID, o.PC != nil, v.Blockers)
	}
	if _, ok := (*b.Form)[FieldSyncPC]; ok {
		t.Fatal("电脑版提交的现状里不给 sync_pc")
	}
	// b71 之前的快照（电脑版的也取了 sync_pc、把 relate_item_id 记成 pc_item_id）：给出来的时候按平台改过来。
	e.exec(`UPDATE submission_bases SET form = json_set(form, '$.sync_pc', json('true')), extra = json_set(extra, '$.pc_item_id', ?) WHERE submission_id = ?`,
		item1, pc.ID)
	if b = e.base(pc.ID); b.PEItemID != item1 || b.PCItemID != "" {
		t.Fatalf("旧快照：pe=%q pc=%q", b.PEItemID, b.PCItemID)
	}
	if _, ok := (*b.Form)[FieldSyncPC]; ok {
		t.Fatal("旧快照里的 sync_pc 不给")
	}
	if v = e.get(e.owner, pc.ID); !slices.Equal(v.Blockers, []string{"no_change"}) {
		t.Fatalf("旧快照：%v", v.Blockers)
	}
}

// 评审 r9 M3：升级前建的更新草稿（资料里没有任何 pc_* 键，预填已经做过、不会再做）——手机版已同步的、手机版没同步的、电脑版
// 的各一份——重读现状之后 blockers 和之前一样。资料里没有 sync_pc 是"照网易上的"；明确写了 false 才是 pc_locked。
func TestPCOldDraftsAfterRefresh(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	fb := &fakeBases{}
	pcItem := "4600000000000000002"
	pcPlain := strings.Replace(realDetail("齿轮工坊PC"), item1, pcItem, 1)
	pcSynced := strings.Replace(pcPlain, `"is_original":true`, `"is_original":true,"sync_pc_flag":true,"relate_item_id":"`+item1+`"`, 1)
	e.s.Bases = fb
	e.s.Forms = &fakeOptions{o: pcReadyOptions()}
	cases := []struct {
		name, platform, item, after string
		listing                     int64
	}{
		{"手机版已同步", "pe", item1, pcDetail("true", ""), 1},
		{"手机版没同步", "pe", item1, pcDetail("false", `,"can_synchronize_pc":false`), 1},
		{"电脑版", "pc", pcItem, pcSynced, 2},
	}
	for _, c := range cases {
		e.clock.Advance(BaseReuseWithin + time.Second)
		before := realDetail("名字")
		if c.platform == "pc" {
			before = pcPlain
		}
		fb.set(c.item, before, nil)
		sub, err := e.s.Create(e.ctx, e.owner, CreateInput{Kind: KindUpdate, AccountID: 1, Platform: c.platform, ListingID: listingPtr(c.listing)})
		if err != nil {
			t.Fatal(err)
		}
		e.runBases()
		// 升级前建的：资料里没有电脑版这一组（当时的预填不取）。
		e.exec(`UPDATE submissions SET form = json_remove(form, '$.sync_pc', '$.pc_item_name', '$.pc_sub_type', '$.pc_tags', '$.pc_brief',
			'$.pc_info') WHERE id = ?`, sub.ID)
		was := e.get(e.owner, sub.ID).Blockers
		fb.set(c.item, c.after, nil)
		e.clock.Advance(time.Minute)
		if _, err := e.s.RefreshBase(e.ctx, e.owner, sub.ID); err != nil {
			t.Fatal(err)
		}
		e.runBases()
		v := e.get(e.owner, sub.ID)
		if !slices.Equal(v.Blockers, was) {
			t.Errorf("%s：重读现状前 %v，之后 %v", c.name, was, v.Blockers)
		}
		if c.name == "手机版已同步" {
			if _, ok := v.Form[FieldSyncPC]; ok {
				t.Fatalf("重读不预填：%s", v.Form)
			}
			o, _ := e.s.OptionsFor(e.ctx, &v.Submission)
			if o.PC == nil || !o.PC.LockedOn {
				t.Fatalf("已同步的恒开：%+v", o.PC)
			}
			if v = e.mustSave(e.owner, sub.ID, rawPatch(FieldSyncPC, `false`)); !slices.Contains(v.Blockers, "pc_locked") {
				t.Fatalf("明确写了 false：%v", v.Blockers)
			}
			if v = e.mustSave(e.owner, sub.ID, rawPatch(FieldSyncPC, `true`)); len(pcCodes(v.Blockers)) != 0 {
				t.Fatalf("写回 true：%v", v.Blockers)
			}
		}
		e.exec(`UPDATE submissions SET state = 'cancelled', ended_at = 1 WHERE id = ?`, sub.ID)
	}
}

// b65 到 b66 之间建的电脑版更新草稿：资料里预填过 sync_pc，基准摘要也算着它——现在它按不认识的键不算改动，没改时照样 no_change。
func TestPCStrayKeyStillNoChange(t *testing.T) {
	e := newEnv(t)
	pc, err := e.s.Create(e.ctx, e.owner, CreateInput{Kind: KindUpdate, AccountID: 1, Platform: "pc", ListingID: listingPtr(2)})
	if err != nil {
		t.Fatal(err)
	}
	e.markBaseRead(pc.ID)
	f := e.get(e.owner, pc.ID).Form.clone()
	f[FieldSyncPC] = []byte("true")
	text, _ := f.encode()
	e.exec(`UPDATE submissions SET form = ?, initial_form_digest = ? WHERE id = ?`, text, changeDigest(f, ""), pc.ID)
	if v := e.get(e.owner, pc.ID); !slices.Contains(v.Blockers, "no_change") {
		t.Fatalf("没改：%v", v.Blockers)
	}
	if v := e.mustSave(e.owner, pc.ID, rawPatch(FieldItemName, `"新名字"`)); slices.Contains(v.Blockers, "no_change") {
		t.Fatalf("改了作品名：%v", v.Blockers)
	}
}

// 评审 r9 L3：没同步过的作品能不能开，看作品列表里的 can_synchronize_pc（记在上架项上，不另读）；还没读到过不挡；列表里的比
// 详情里的作数。详情里没有 sync_pc_flag 时看列表的。
func TestPCCanSyncFromListing(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	fb := &fakeBases{}
	fb.set(item1, pcDetail("false", `,"can_synchronize_pc":true`), nil)
	e.s.Bases = fb
	e.s.Forms = &fakeOptions{o: pcReadyOptions()}
	upd := e.newDraft(e.owner, KindUpdate, 1)
	e.runBases()
	pcOpts := func() *PCOptions {
		t.Helper()
		v := e.get(e.owner, upd.ID)
		o, err := e.s.OptionsFor(e.ctx, &v.Submission)
		if err != nil || o.PC == nil {
			t.Fatalf("%v %+v", err, o.PC)
		}
		return o.PC
	}
	if o := pcOpts(); !o.CanEnable || e.base(upd.ID).CanSyncPC == nil || !*e.base(upd.ID).CanSyncPC {
		t.Fatalf("列表没读到过、详情说能：%+v", o)
	}
	e.exec(`UPDATE listings SET can_sync_pc = 0 WHERE id = 1`)
	if o := pcOpts(); o.CanEnable || o.DisabledReason != "pc_not_allowed" || *e.base(upd.ID).CanSyncPC {
		t.Fatalf("列表说不能：%+v", o)
	}
	v := e.mustSave(e.owner, upd.ID, rawPatch(FieldSyncPC, `true`))
	if !slices.Equal(pcCodes(v.Blockers), []string{"pc_not_allowed"}) {
		t.Fatalf("%v", v.Blockers)
	}
	e.exec(`UPDATE listings SET can_sync_pc = 1 WHERE id = 1`)
	if o := pcOpts(); !o.CanEnable {
		t.Fatalf("列表说能：%+v", o)
	}
	// 详情里没有 sync_pc_flag（快照里没有这个键）、列表里说已同步：恒开。
	e.exec(`UPDATE submission_bases SET form = json_remove(form, '$.sync_pc') WHERE submission_id = ?`, upd.ID)
	e.exec(`UPDATE listings SET sync_pc_flag = 1 WHERE id = 1`)
	if o := pcOpts(); !o.LockedOn {
		t.Fatalf("列表说已同步：%+v", o)
	}
}

// 评审 r9 L4：删详情插图时详情和电脑版介绍里对它的引用一起去掉（同一个事务）。
func TestPCInfoImageRemovedWithDetailImage(t *testing.T) {
	e := newEnv(t)
	e.s.Forms = &fakeOptions{o: pcReadyOptions()}
	sub := e.newDraft(e.owner, KindNew, 0)
	f := e.mustUpload(e.owner, sub.ID, RoleDetailImage, nil, "a.png", pngBytes(t, 20, 20))
	ref := `"<p>介绍<img src=\"arris-file:` + strconv.FormatInt(f.ID, 10) + `\"></p>"`
	e.mustSave(e.owner, sub.ID, rawPatch(FieldSyncPC, `true`, FieldInfo, ref, FieldPCInfo, ref))
	if _, err := e.s.DeleteFile(e.ctx, e.owner, sub.ID, f.ID); err != nil {
		t.Fatal(err)
	}
	v := e.get(e.owner, sub.ID)
	if v.Form.str(FieldInfo) != "<p>介绍</p>" || v.Form.str(FieldPCInfo) != "<p>介绍</p>" {
		t.Fatalf("info=%s pc_info=%s", v.Form[FieldInfo], v.Form[FieldPCInfo])
	}
}

// 评审 r9 L5 与提示：电脑版简介的 \r\n、\r 规整成 \n；名称、简介、更新纪要不收双向文字格式符（各自的 bad_<键>）。
func TestPCBriefNewlinesAndBidi(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	v := e.mustSave(e.owner, sub.ID, rawPatch(FieldPCBrief, `"第一行\r\n第二行\r第三行"`))
	if v.Form.str(FieldPCBrief) != "第一行\n第二行\n第三行" {
		t.Fatalf("%q", v.Form.str(FieldPCBrief))
	}
	for _, k := range []string{FieldItemName, FieldPCItemName, FieldPCBrief} {
		for _, r := range []string{`‪`, `‮`, `⁦`, `⁩`} {
			_, err := e.save(e.owner, sub.ID, rawPatch(k, `"名字`+r+`abc"`))
			wantCode(t, err, "bad_"+k)
		}
	}
	upd := e.newDraft(e.owner, KindUpdate, 1)
	_, err := e.save(e.owner, upd.ID, rawPatch(FieldUpdateSummary, `"修了‮问题"`))
	wantCode(t, err, "bad_update_summary")
	if v = e.mustSave(e.owner, sub.ID, rawPatch(FieldItemName, `"阿拉伯文‏也行"`)); v.Form.str(FieldItemName) != "阿拉伯文‏也行" {
		t.Fatalf("别的格式符照收：%q", v.Form.str(FieldItemName))
	}
}

// 提示：现状里电脑版图位编号限在 0–99999，版本号越界记 0。
func TestPCBaseSlotRange(t *testing.T) {
	d := strings.Replace(pcDetail("true", ""), `{"channel_id":8,"channel_url":"`+baseC3+`"}`,
		`{"channel_id":8,"channel_url":"`+baseC3+`"},{"channel_id":-3},{"channel_id":100000},{"channel_id":1001,"version":9999999999}`, 1)
	snap, err := extractBase([]byte(d), "pe")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, im := range snap.extra.PCImages {
		got = append(got, strconv.Itoa(im.Slot)+"/"+strconv.Itoa(im.Version))
	}
	if !slices.Equal(got, []string{"7/1", "8/0", "1001/0"}) {
		t.Fatalf("%v", got)
	}
	if snap, _ = extractBase([]byte(d), "pc"); snap.extra.PCImages != nil || snap.form[FieldSyncPC] != nil || snap.extra.PEItemID != "4657000000000009999" {
		t.Fatalf("电脑版的提交只取 relate_item_id：%+v", snap.extra)
	}
}
