package submissions

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeOptions 是可以中途换掉的资料表单选项。
type fakeOptions struct {
	mu sync.Mutex
	o  FormOptions
}

func (f *fakeOptions) FormOptions(context.Context, int64) (FormOptions, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.o, nil
}

func (f *fakeOptions) put(o FormOptions) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.o = o
}

// readyOptions 是照真机编的选项（次类别里没有 vip_only 的 19、20）。
func readyOptions() FormOptions {
	at := int64(1_800_000_000)
	return FormOptions{Status: SlotsReady, FetchedAt: &at,
		SubTypes:       []IDTitle{{6, "玩法拓展"}, {7, "原创道具"}, {24, "YSM/CSM"}},
		ModSecondTypes: []IDTitle{{201, "武器装备"}, {208, "大型玩法"}, {202, "物品道具"}},
		ModVersions:    []string{"2.7", "2.10", "3.9"},
		LabelGroups: []LabelGroup{{Group: 1, Title: "玩法", Items: []IDTitle{{101, "生存"}, {106, "建造"}}},
			{Group: 2, Title: "主题", Items: []IDTitle{{201, "古代"}, {209, "原生"}}}},
		LabelLimit: 3, Tags: []string{"生存", "武器"},
		PriceTypes: []PriceTypeOption{{"diamond", "钻石"}, {"free", "免费"}},
		PriceRanks: []PriceRankOption{{Rank: 0, Price: 300, MinDiamond: 300, MinDiscount: 100}, {Rank: 1, Price: 600, MinDiamond: 360,
			CanUseDiscount: true, MinDiscount: 60}}}
}

// rawPatch 是改资料的请求：键、JSON 值的原文成对给。
func rawPatch(kv ...string) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i]] = json.RawMessage(kv[i+1])
	}
	return out
}

func (e *env) save(a Actor, id int64, p map[string]json.RawMessage) (*View, error) {
	e.t.Helper()
	return e.s.UpdateForm(e.ctx, a, id, e.get(a, id).Revision, p)
}

func (e *env) mustSave(a Actor, id int64, p map[string]json.RawMessage) *View {
	e.t.Helper()
	v, err := e.save(a, id, p)
	if err != nil {
		e.t.Fatalf("改资料：%v", err)
	}
	return v
}

// 资料的新键：保存时只查类型和形状（一键一个代号），存成规整的写法；新加的标签 source 由服务端按默认标签表定；不认识的键原样
// 保留；新建手机版作品的草稿默认 pri_type 2，格式是 2。
func TestFormKeysShape(t *testing.T) {
	e := newEnv(t)
	e.s.Forms = &fakeOptions{o: readyOptions()}
	sub := e.newDraft(e.owner, KindNew, 0)
	if string(sub.Form[FieldPriType]) != "2" || sub.FormSchema != FormSchema || FormSchema != 2 {
		t.Fatalf("新建：%s %d", sub.Form, sub.FormSchema)
	}
	bad := map[string][]string{
		"bad_pri_type":        {FieldPriType, `"2"`},
		"bad_sub_type":        {FieldSubType, `6.5`},
		"bad_mod_second_type": {FieldModSecondType, `-1`},
		"bad_mod_version":     {FieldModVersion, `"2 7"`},
		"bad_label_type_list": {FieldLabels, `[101,"x"]`},
		"bad_tags":            {FieldTags, `[{"name":"有 空格","source":1}]`},
		"bad_price_type":      {FieldPriceType, `1`},
		"bad_price":           {FieldPrice, `-1`},
		"bad_price_rank":      {FieldPriceRank, `2000`},
		"bad_is_original":     {FieldIsOriginal, `"yes"`},
	}
	for code, kv := range bad {
		_, err := e.save(e.owner, sub.ID, rawPatch(kv...))
		wantCode(t, err, code)
	}
	// 叫法和页面上的一致：mod_second_type 是"模组类别"。
	if _, err := e.save(e.owner, sub.ID, rawPatch(FieldModSecondType, `"x"`)); err == nil || !strings.Contains(err.Error(), "模组类别要是整数") {
		t.Fatalf("%v", err)
	}
	for _, v := range []string{`[` + strings.Repeat(`101,`, 16) + `101]`} {
		_, err := e.save(e.owner, sub.ID, rawPatch(FieldLabels, v))
		wantCode(t, err, "bad_label_type_list")
	}
	for _, v := range []string{`["生存"]`, `[{"source":1}]`, `[{"name":"` + strings.Repeat("长", 21) + `"}]`, `[{"name":"a","source":"x"}]`,
		`[` + strings.Repeat(`{"name":"a"},`, 20) + `{"name":"a"}]`} {
		_, err := e.save(e.owner, sub.ID, rawPatch(FieldTags, v))
		wantCode(t, err, "bad_tags")
	}
	v := e.mustSave(e.owner, sub.ID, rawPatch(FieldSubType, `6`, FieldModSecondType, `202`, FieldModVersion, `"2.7"`,
		FieldLabels, `[ 106 , 209 ]`, FieldTags, `[{"name":"生存","source":0},{"name":"自己写的","source":1,"extra":true}]`,
		FieldPriceType, `"diamond"`, FieldPrice, `300`, FieldPriceRank, `0`, FieldIsOriginal, `true`, "x_custom", `{"a": [1, 2]}`))
	want := map[string]string{FieldSubType: "6", FieldModSecondType: "202", FieldModVersion: `"2.7"`, FieldLabels: "[106,209]",
		FieldTags: `[{"name":"生存","source":1},{"name":"自己写的","source":0}]`, FieldPriceType: `"diamond"`, FieldPrice: "300",
		FieldPriceRank: "0", FieldIsOriginal: "true", "x_custom": `{"a":[1,2]}`}
	for k, w := range want {
		if got := string(v.Form[k]); got != w {
			t.Errorf("%s = %s，want %s", k, got, w)
		}
	}
	// 默认标签表还没读到：新加的标签用请求里带的 source，没带给 0。
	e.s.Forms = &fakeOptions{o: emptyOptions(SlotsPending)}
	v = e.mustSave(e.owner, sub.ID, rawPatch(FieldTags, `[{"name":"生存","source":1},{"name":"新的"}]`))
	if got := string(v.Form[FieldTags]); got != `[{"name":"生存","source":1},{"name":"新的","source":0}]` {
		t.Fatalf("%s", got)
	}
}

// 上一版（form_schema 1）的草稿照样能读、能存，存一次记成 2；不认识的键照旧保留。
func TestFormSchema1DraftStillWorks(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindUpdate, 1)
	e.exec(`UPDATE submissions SET form = '{"item_name":"旧的","price_type":"diamond","price":300,"old_key":[1]}', form_schema = 1 WHERE id = ?`, sub.ID)
	v := e.get(e.owner, sub.ID)
	if v.FormSchema != 1 || v.Form.str(FieldItemName) != "旧的" {
		t.Fatalf("%+v", v.Form)
	}
	v = e.mustSave(e.owner, sub.ID, patch(FieldInfo, "<p>介绍</p>"))
	if v.FormSchema != 2 || string(v.Form["old_key"]) != "[1]" || string(v.Form[FieldPrice]) != "300" {
		t.Fatalf("%d %s", v.FormSchema, v.Form)
	}
}

// 提交审批时按选项查资料的值：每个代号的触发与解除；409 的 detail 写清楚；配置没读到、不支持的平台或主类别不查。
func TestFormValueBlockers(t *testing.T) {
	e := newEnv(t)
	opts := &fakeOptions{o: readyOptions()}
	e.s.Forms = opts
	sub := e.newDraft(e.owner, KindNew, 0)
	e.mustUpload(e.owner, sub.ID, RolePackage, nil, "包.zip", zipBytes(t, map[string]string{"a": "1"}))
	// 视频、封面先传好（钻石定价要有；视频的规矩另有 TestVideoBlocker）。
	e.mustUpload(e.owner, sub.ID, RoleVideo, nil, "v.mp4", mp4Bytes(defaultMP4()))
	e.mustUpload(e.owner, sub.ID, RoleVideoCover, nil, "c.png", pngBytes(t, VideoCoverWidth, VideoCoverHeight))
	v := e.mustSave(e.owner, sub.ID, patch(FieldItemName, "齿轮工坊", FieldInfo, "<p>介绍</p>"))
	if want := []string{"sub_type", "mod_second_type", "mod_version", "labels", "price"}; !slices.Equal(v.Blockers, want) {
		t.Fatalf("什么都没选：%v", v.Blockers)
	}
	_, err := e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision)
	wantCode(t, err, "submission_incomplete")
	if want := "未填：次类别、模组类别、modAPI 版本、推荐标签、定价"; err.Error() != want {
		t.Fatalf("%v", err)
	}
	// 选错的。
	e.mustSave(e.owner, sub.ID, rawPatch(FieldSubType, `19`, FieldModSecondType, `203`, FieldModVersion, `"9.9"`,
		FieldLabels, `[101,101,107,201]`, FieldTags, `[{"name":"生存"},{"name":"生存"}]`, FieldPriceType, `"diamond"`,
		FieldPrice, `300`, FieldPriceRank, `1`))
	v = e.get(e.owner, sub.ID)
	if want := []string{"sub_type", "mod_second_type", "mod_version", "labels", "tags", "price"}; !slices.Equal(v.Blockers, want) {
		t.Fatalf("选错的：%v", v.Blockers)
	}
	_, err = e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision)
	if want := "不符：次类别、模组类别、modAPI 版本；推荐标签：有不在选项里的、有重复；模组标签重名：生存；价格和档位不一致（档位 1 是 600）"; err.Error() != want {
		t.Errorf("detail：%v，want %s", err, want)
	}
	// 一组都没选、超过上限、档位不存在、免费的价格不是 0、别的定价方式。
	for _, c := range []struct {
		patch map[string]json.RawMessage
		want  string
	}{
		{rawPatch(FieldLabels, `[101,106]`), "推荐标签：主题至少选 1 个"},
		{rawPatch(FieldLabels, `[101,106,201,209]`), "推荐标签：最多 3 个"},
		{rawPatch(FieldPriceRank, `7`), "钻石定价没选档位"},
		{rawPatch(FieldPriceType, `"free"`, FieldPrice, `10`), "免费的价格要是 0"},
		{rawPatch(FieldPriceType, `"gift"`), "定价方式只能是免费或钻石"},
	} {
		v := e.mustSave(e.owner, sub.ID, c.patch)
		_, err := e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("want %q：%v", c.want, err)
		}
	}
	// 改对：都解除，能提交审批。
	e.mustSave(e.owner, sub.ID, rawPatch(FieldSubType, `6`, FieldModSecondType, `202`, FieldModVersion, `"2.10"`,
		FieldLabels, `[106,209]`, FieldTags, `[{"name":"生存"}]`, FieldPriceType, `"diamond"`, FieldPrice, `600`, FieldPriceRank, `1`))
	if v = e.get(e.owner, sub.ID); len(v.Blockers) != 0 {
		t.Fatalf("改对了：%v", v.Blockers)
	}
	// 免费带了档位：挡（评审 L4）；去掉档位放行。
	v = e.mustSave(e.owner, sub.ID, rawPatch(FieldPriceType, `"free"`, FieldPrice, `0`, FieldPriceRank, `-4`, FieldTags, `null`))
	if _, err := e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision); err == nil || err.Error() != "免费不选档位" {
		t.Fatalf("免费带档位：%v", err)
	}
	e.mustSave(e.owner, sub.ID, rawPatch(FieldPriceRank, `null`))
	if v = e.get(e.owner, sub.ID); len(v.Blockers) != 0 {
		t.Fatalf("免费、没有标签：%v", v.Blockers)
	}
	// 推荐标签的第三组（网易以后加的）可选：只有玩法、主题两组要求至少 1 个（评审 P3）。
	three := readyOptions()
	three.LabelGroups = append(three.LabelGroups, LabelGroup{Group: 3, Items: []IDTitle{{301, "新的"}}})
	opts.put(three)
	if v = e.get(e.owner, sub.ID); len(v.Blockers) != 0 {
		t.Fatalf("第三组可选：%v", v.Blockers)
	}
	opts.put(readyOptions())
	// 配置没读到：不查。
	other := e.newDraft(e.owner, KindNew, 0)
	opts.put(emptyOptions(SlotsFailed))
	if v := e.get(e.owner, other.ID); slices.Contains(v.Blockers, "sub_type") || slices.Contains(v.Blockers, "price") {
		t.Fatalf("配置没读到：%v", v.Blockers)
	}
	// 不支持的主类别、平台：不查（options.supported 为假）。
	opts.put(readyOptions())
	e.mustSave(e.owner, other.ID, rawPatch(FieldPriType, `1`))
	if v := e.get(e.owner, other.ID); slices.Contains(v.Blockers, "sub_type") {
		t.Fatalf("地图类：%v", v.Blockers)
	}
	if o, _ := e.s.OptionsFor(e.ctx, &e.get(e.owner, other.ID).Submission); o.Supported || o.Status != SlotsReady || len(o.SubTypes) != 3 {
		t.Fatalf("选项：%+v", o)
	}
	pc, err := e.s.Create(e.ctx, e.owner, CreateInput{Kind: KindNew, AccountID: 1, Platform: "pc"})
	if err != nil {
		t.Fatal(err)
	}
	if _, has := pc.Form[FieldPriType]; has || slices.Contains(pc.Blockers, "sub_type") {
		t.Fatalf("电脑版：%s %v", pc.Form, pc.Blockers)
	}
	if o, _ := e.s.OptionsFor(e.ctx, &pc.Submission); o.Supported {
		t.Fatal("电脑版不支持")
	}
}

// 视频（video）：新建作品钻石定价时视频、封面都要有；免费、没选定价方式、更新已有上架项不要求；只传了其中一个总是挡。
// 不依赖网易的配置（这里没接选项）。
func TestVideoBlocker(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	e.mustUpload(e.owner, sub.ID, RolePackage, nil, "包.zip", zipBytes(t, map[string]string{"a": "1"}))
	v := e.mustSave(e.owner, sub.ID, patch(FieldItemName, "齿轮工坊", FieldInfo, "<p>介绍</p>"))
	if len(v.Blockers) != 0 {
		t.Fatalf("没选定价方式：%v", v.Blockers)
	}
	v = e.mustSave(e.owner, sub.ID, rawPatch(FieldPriceType, `"free"`))
	if len(v.Blockers) != 0 {
		t.Fatalf("免费不要视频：%v", v.Blockers)
	}
	v = e.mustSave(e.owner, sub.ID, rawPatch(FieldPriceType, `"diamond"`))
	if !slices.Equal(v.Blockers, []string{"video"}) {
		t.Fatalf("付费：%v", v.Blockers)
	}
	_, err := e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision)
	if err == nil || err.Error() != "未上传：视频、视频封面" {
		t.Fatalf("%v", err)
	}
	e.mustUpload(e.owner, sub.ID, RoleVideo, nil, "v.mp4", mp4Bytes(defaultMP4()))
	v = e.get(e.owner, sub.ID)
	if _, err = e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision); err == nil || err.Error() != "未上传：视频封面" {
		t.Fatalf("缺封面：%v", err)
	}
	cover := e.mustUpload(e.owner, sub.ID, RoleVideoCover, nil, "c.png", pngBytes(t, VideoCoverWidth, VideoCoverHeight))
	if v = e.get(e.owner, sub.ID); len(v.Blockers) != 0 {
		t.Fatalf("都有：%v", v.Blockers)
	}
	// 免费的也不能只传一个。
	v = e.mustSave(e.owner, sub.ID, rawPatch(FieldPriceType, `"free"`))
	video := v.Files[1]
	if _, err := e.s.DeleteFile(e.ctx, e.owner, sub.ID, video.ID); err != nil || video.Role != RoleVideo {
		t.Fatalf("%+v %v", video, err)
	}
	if v = e.get(e.owner, sub.ID); !slices.Equal(v.Blockers, []string{"video"}) {
		t.Fatalf("免费只有封面：%v", v.Blockers)
	}
	if _, err = e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision); err == nil || err.Error() != "未上传：视频" {
		t.Fatalf("缺视频：%v", err)
	}
	if _, err := e.s.DeleteFile(e.ctx, e.owner, sub.ID, cover.ID); err != nil {
		t.Fatal(err)
	}
	if v = e.get(e.owner, sub.ID); len(v.Blockers) != 0 {
		t.Fatalf("免费都没有：%v", v.Blockers)
	}
	// 更新：都没有不挡（沿用网易上的）；只有一个挡。
	upd := e.newDraft(e.owner, KindUpdate, 1)
	v = e.mustSave(e.owner, upd.ID, rawPatch(FieldPriceType, `"diamond"`, FieldUpdateSummary, `"纪要"`, FieldInfo, `"<p>介绍</p>"`))
	if slices.Contains(v.Blockers, "video") {
		t.Fatalf("更新都没有：%v", v.Blockers)
	}
	e.mustUpload(e.owner, upd.ID, RoleVideoCover, nil, "c.png", pngBytes(t, VideoCoverWidth, VideoCoverHeight))
	if v = e.get(e.owner, upd.ID); !slices.Contains(v.Blockers, "video") {
		t.Fatalf("更新只有封面：%v", v.Blockers)
	}
}

// 授权证明（proof）：资料里 is_original 明确是 false 时要——新建作品一律要；更新只有这次从原创改成非原创才要，本来就是非原创的
// 不要；原创、没填不要（留着的证明文件也不挡）；现状没读到的更新先被 base_unread 挡，不另查。
func TestProofBlocker(t *testing.T) {
	e := newEnv(t)
	sub := e.newDraft(e.owner, KindNew, 0)
	e.mustUpload(e.owner, sub.ID, RolePackage, nil, "包.zip", zipBytes(t, map[string]string{"a": "1"}))
	v := e.mustSave(e.owner, sub.ID, patch(FieldItemName, "齿轮工坊", FieldInfo, "<p>介绍</p>"))
	if len(v.Blockers) != 0 {
		t.Fatalf("没填：%v", v.Blockers)
	}
	v = e.mustSave(e.owner, sub.ID, rawPatch(FieldIsOriginal, `true`))
	if len(v.Blockers) != 0 {
		t.Fatalf("原创：%v", v.Blockers)
	}
	v = e.mustSave(e.owner, sub.ID, rawPatch(FieldIsOriginal, `false`))
	if !slices.Equal(v.Blockers, []string{"proof"}) {
		t.Fatalf("非原创：%v", v.Blockers)
	}
	if _, err := e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision); err == nil || err.Error() != "未上传：授权证明" {
		t.Fatalf("%v", err)
	}
	e.mustUpload(e.owner, sub.ID, RoleProof, nil, "p.png", pngBytes(t, 4, 4))
	if v = e.get(e.owner, sub.ID); len(v.Blockers) != 0 {
		t.Fatalf("有证明：%v", v.Blockers)
	}
	if v = e.mustSave(e.owner, sub.ID, rawPatch(FieldIsOriginal, `true`)); len(v.Blockers) != 0 {
		t.Fatalf("切回原创、证明留着不挡：%v", v.Blockers)
	}

	// 更新：网易上是原创（realDetail），改成非原创要证明。
	e.manualBases = true
	fb := &fakeBases{}
	fb.set(item1, realDetail("名字"), nil)
	e.s.Bases = fb
	upd := e.newDraft(e.owner, KindUpdate, 1)
	v = e.mustSave(e.owner, upd.ID, rawPatch(FieldIsOriginal, `false`))
	if !slices.Contains(v.Blockers, "base_unread") || slices.Contains(v.Blockers, "proof") {
		t.Fatalf("现状没读到：%v", v.Blockers)
	}
	e.runBases()
	if v = e.get(e.owner, upd.ID); !slices.Equal(v.Blockers, []string{"proof"}) {
		t.Fatalf("原创改非原创：%v", v.Blockers)
	}
	e.mustUpload(e.owner, upd.ID, RoleProof, nil, "p.png", pngBytes(t, 4, 4))
	if v = e.get(e.owner, upd.ID); len(v.Blockers) != 0 {
		t.Fatalf("有证明：%v", v.Blockers)
	}
	// 网易上本来就是非原创：不要。
	e.exec(`UPDATE submissions SET state = 'cancelled', ended_at = 1 WHERE id = ?`, upd.ID)
	e.clock.Advance(BaseReuseWithin + time.Second) // 过了复用的时限：重读网易
	fb.set(item1, strings.Replace(realDetail("名字"), `"is_original":true`, `"is_original":false`, 1), nil)
	upd2 := e.newDraft(e.owner, KindUpdate, 1)
	e.runBases()
	v = e.mustSave(e.owner, upd2.ID, patch(FieldUpdateSummary, "纪要"))
	if string(v.Form[FieldIsOriginal]) != "false" || len(v.Blockers) != 0 {
		t.Fatalf("本来就是非原创：%s %v", v.Form[FieldIsOriginal], v.Blockers)
	}
}

// 409 的 detail 只列名目，分"未上传""不符""未填"三段，没有的段不写，说不清的各一句短话接在后面。
func TestIncompleteDetailSections(t *testing.T) {
	e := newEnv(t)
	src := &switchableSlots{set: SlotSet{Status: SlotsPending}}
	e.s.Slots = src
	sub := e.newDraft(e.owner, KindNew, 0)
	e.mustUpload(e.owner, sub.ID, RoleImage, slotPtr(5), "5.png", pngBytes(t, 992, 558))
	e.mustUpload(e.owner, sub.ID, RoleImage, slotPtr(1005), "1005.png", pngBytes(t, 10, 10))
	v := e.mustSave(e.owner, sub.ID, rawPatch(FieldPriceType, `"diamond"`, FieldIsOriginal, `false`))
	src.put(requiredConfig(Slot{ID: 6, Title: "pos机", Width: 900, Height: 580, Required: true}))
	_, err := e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision)
	want := "未上传：资源包、视频、视频封面、授权证明、迭代ICON、pos机；不符：组件ICON 992×558（应为 1000×1000）、图位 1005 已不在配置里；" +
		"未填：作品名、详情"
	if err == nil || err.Error() != want {
		t.Fatalf("%v\nwant %s", err, want)
	}
	if v = e.get(e.owner, sub.ID); !slices.Equal(v.Blockers, []string{"item_name", "info", "package", "video", "proof", "required_images", "image_slots"}) {
		t.Fatalf("代号的先后：%v", v.Blockers)
	}
	// 只有短话的：更新没改动。
	upd := e.newDraft(e.owner, KindUpdate, 1)
	v = e.mustSave(e.owner, upd.ID, patch(FieldInfo, "<p>介绍</p>"))
	v = e.mustSave(e.owner, upd.ID, rawPatch(FieldInfo, `null`))
	if _, err := e.s.Submit(e.ctx, e.owner, upd.ID, v.Revision); err == nil || err.Error() != "未填：详情；没有改动" {
		t.Fatalf("%v", err)
	}
}
