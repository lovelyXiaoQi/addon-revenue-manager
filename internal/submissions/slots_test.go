package submissions

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
)

// switchableSlots 是可以中途换掉的图位配置（模拟后台读到了新的配置）。
type switchableSlots struct {
	mu  sync.Mutex
	set SlotSet
}

func (s *switchableSlots) Slots(context.Context, int64, string) (SlotSet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.set, nil
}

func (s *switchableSlots) put(set SlotSet) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.set = set
}

// 详情里的图位：没接配置、还没读到、读失败时是空数组加状态；读到了是这个平台的图位。
func TestSlotsForStatus(t *testing.T) {
	e := newEnv(t)
	set, err := e.s.SlotsFor(e.ctx, 1, "pe")
	if err != nil || set.Status != SlotsPending || set.Slots == nil || len(set.Slots) != 0 || set.FetchedAt != nil {
		t.Fatalf("没接配置：%+v %v", set, err)
	}
	src := &switchableSlots{set: SlotSet{Status: SlotsFailed, Slots: []Slot{{ID: 3, Width: 1, Height: 1}}}}
	e.s.Slots = src
	if set, _ = e.s.SlotsFor(e.ctx, 1, "pe"); set.Status != SlotsFailed || len(set.Slots) != 0 {
		t.Fatalf("读失败：%+v", set)
	}
	at := int64(1_800_000_000)
	src.put(SlotSet{Status: SlotsReady, FetchedAt: &at})
	if set, _ = e.s.SlotsFor(e.ctx, 1, "pc"); set.Status != SlotsReady || set.Slots == nil || len(set.Slots) != 0 || *set.FetchedAt != at {
		t.Fatalf("读到了、这个平台没有图位：%+v", set)
	}
}

// 读到了图位配置：建会话时不存在的图位被拒（400 bad_slot，说明列出有的图位）；尺寸不对的传完被拒（422 file_rejected，
// 说明写两边的尺寸）；尺寸对的收下。提交审批之后配置变了：批准不重查。
func TestImageSlotsChecked(t *testing.T) {
	e := newEnv(t)
	src := &switchableSlots{set: SlotSet{Status: SlotsReady, Slots: []Slot{{ID: 3, Title: "迭代ICON", Width: 992, Height: 558},
		{ID: 1001, Title: "轮播图1", Width: 992, Height: 558}}}}
	e.s.Slots = src
	sub := e.newDraft(e.owner, KindUpdate, 1)
	_, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleImage, Slot: slotPtr(5), Name: "a.png", Size: 10})
	wantCode(t, err, "bad_slot")
	if !strings.Contains(err.Error(), "这个账号的手机版没有图位 5（有的图位：3、1001）") {
		t.Fatalf("%v", err)
	}
	if n := e.count(`SELECT COUNT(*) FROM upload_sessions`); n != 0 {
		t.Fatalf("不该建会话：%d", n)
	}
	_, err = e.upload(e.owner, sub.ID, RoleImage, slotPtr(3), "a.png", pngBytes(t, 1000, 1000))
	wantCode(t, err, "file_rejected")
	if !strings.Contains(err.Error(), "图位 3（迭代ICON）要 992×558，传的是 1000×1000") {
		t.Fatalf("%v", err)
	}
	f := e.mustUpload(e.owner, sub.ID, RoleImage, slotPtr(3), "b.png", pngBytes(t, 992, 558))
	e.mustUpload(e.owner, sub.ID, RoleImage, slotPtr(1001), "c.png", pngBytes(t, 992, 558))
	v := e.fillAndSubmit(sub.ID)
	if len(v.Files) != 2 || v.Files[0].ID != f.ID {
		t.Fatalf("%+v", v.Files)
	}

	// 提交审批之后配置变了：图位 3 改了尺寸，1001 没了。批准不重查。
	src.put(SlotSet{Status: SlotsReady, Slots: []Slot{{ID: 3, Title: "迭代ICON", Width: 100, Height: 100}}})
	v, err = e.s.Approve(e.ctx, e.boss, sub.ID, v.Revision, "")
	if err != nil || v.State != StateApproved || len(v.Files) != 2 {
		t.Fatalf("批准：%+v %v", v, err)
	}
	e.wantConsistent()
}

// 图位配置还没读到时照原来的规则：任何 0–99999 的图位都能建会话，尺寸不查。
func TestImageSlotsUnknownNotChecked(t *testing.T) {
	e := newEnv(t)
	e.s.Slots = &switchableSlots{set: SlotSet{Status: SlotsPending}}
	sub := e.newDraft(e.owner, KindUpdate, 1)
	e.mustUpload(e.owner, sub.ID, RoleImage, slotPtr(1005), "a.png", pngBytes(t, 10, 10))
}

// 复查 N6：配置没读到时传上来的宣传图，配置读到之后在 blockers 里标 image_slots（详情、列表都有），提交审批回 409 并逐张写出
// 图位、现有尺寸、应有尺寸；更新、新建都查，和 required_images 可以同时出现；配置读失败时不挡；换成对的图、删掉多的之后能提交。
func TestImageSlotsRecheckedOnSubmit(t *testing.T) {
	e := newEnv(t)
	src := &switchableSlots{set: SlotSet{Status: SlotsPending}}
	e.s.Slots = src
	upd := e.newDraft(e.owner, KindUpdate, 1)
	e.mustUpload(e.owner, upd.ID, RoleImage, slotPtr(3), "3.png", pngBytes(t, 50, 40))
	extra := e.mustUpload(e.owner, upd.ID, RoleImage, slotPtr(1005), "1005.png", pngBytes(t, 10, 10))
	e.mustUpload(e.owner, upd.ID, RoleImage, slotPtr(1001), "1001.png", pngBytes(t, 992, 558))
	if v := e.get(e.owner, upd.ID); hasBlocker(v, "image_slots") {
		t.Fatalf("配置没读到时不查：%v", v.Blockers)
	}

	src.put(requiredConfig())
	v := e.get(e.owner, upd.ID)
	if !slices.Equal(v.Blockers, []string{"info", "image_slots"}) || !v.Can.Submit {
		t.Fatalf("更新：%v", v.Blockers)
	}
	page, err := e.s.List(e.ctx, e.owner, ListFilter{})
	if err != nil || !hasBlocker(page.Items[0], "image_slots") {
		t.Fatalf("列表：%+v %v", page, err)
	}
	v, err = e.s.UpdateForm(e.ctx, e.owner, upd.ID, v.Revision, patch(FieldItemName, "齿轮工坊", FieldInfo, "<p>介绍</p>"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.s.Submit(e.ctx, e.owner, upd.ID, v.Revision)
	wantCode(t, err, "submission_incomplete")
	if want := "不符：迭代ICON 50×40（应为 992×558）、图位 1005 已不在配置里"; err.Error() != want {
		t.Fatalf("%v\nwant %s", err, want)
	}

	// 读失败（还没有能用的配置）：不挡。
	failed := requiredConfig()
	failed.Status = SlotsFailed
	src.put(failed)
	if v = e.get(e.owner, upd.ID); hasBlocker(v, "image_slots") {
		t.Fatalf("读失败时不挡：%v", v.Blockers)
	}

	// 新建作品：配置没读到时传了一张 1005；读到之后缺必填图、图不符两条同时出现。
	src.put(SlotSet{Status: SlotsPending})
	nw := e.newDraft(e.owner, KindNew, 0)
	e.mustUpload(e.owner, nw.ID, RolePackage, nil, "包.zip", zipBytes(t, map[string]string{"a": "1"}))
	e.mustUpload(e.owner, nw.ID, RoleImage, slotPtr(1005), "1005.png", pngBytes(t, 10, 10))
	src.put(requiredConfig())
	if v = e.get(e.owner, nw.ID); !slices.Equal(v.Blockers, []string{"item_name", "info", "required_images", "image_slots"}) {
		t.Fatalf("新建：%v", v.Blockers)
	}

	// 换成对的图、删掉多的：能提交。
	e.mustUpload(e.owner, upd.ID, RoleImage, slotPtr(3), "3.png", pngBytes(t, 992, 558))
	if _, err := e.s.DeleteFile(e.ctx, e.owner, upd.ID, extra.ID); err != nil {
		t.Fatal(err)
	}
	v = e.get(e.owner, upd.ID)
	if len(v.Blockers) != 0 {
		t.Fatalf("改好了：%v", v.Blockers)
	}
	if v, err = e.s.Submit(e.ctx, e.owner, upd.ID, v.Revision); err != nil || v.State != StatePending {
		t.Fatalf("提交审批：%+v %v", v, err)
	}
	e.wantConsistent()
}

// 复查 N5：图位很多时 bad_slot 的说明最多列 20 个编号，后面写"等 N 个"。
func TestBadSlotTextIsBounded(t *testing.T) {
	e := newEnv(t)
	set := SlotSet{Status: SlotsReady}
	for i := 0; i < 64; i++ {
		set.Slots = append(set.Slots, Slot{ID: 2000 + i, Width: 10, Height: 10})
	}
	e.s.Slots = &switchableSlots{set: set}
	sub := e.newDraft(e.owner, KindUpdate, 1)
	_, err := e.s.Begin(e.ctx, e.owner, sub.ID, BeginInput{Role: RoleImage, Slot: slotPtr(5), Name: "a.png", Size: 10})
	wantCode(t, err, "bad_slot")
	if !strings.HasSuffix(err.Error(), "（有的图位：2000、2001、2002、2003、2004、2005、2006、2007、2008、2009、2010、2011、2012、"+
		"2013、2014、2015、2016、2017、2018、2019 等 64 个）") {
		t.Fatalf("%v", err)
	}
}

// requiredConfig 是手机版的图位：3、5 必填，1001 不必填。
func requiredConfig(extra ...Slot) SlotSet {
	return SlotSet{Status: SlotsReady, Slots: append([]Slot{{ID: 3, Title: "迭代ICON", Width: 992, Height: 558, Required: true},
		{ID: 5, Title: "组件ICON", Width: 1000, Height: 1000, Required: true}, {ID: 1001, Title: "轮播图1", Width: 992, Height: 558}}, extra...)}
}

func hasBlocker(v *View, b string) bool {
	for _, x := range v.Blockers {
		if x == b {
			return true
		}
	}
	return false
}

// 新建作品有必填图位还没有图：详情、列表的 blockers 里有 required_images，提交审批回 409 并点名缺的图位；补齐后能提交。
// 图位配置变了（新增必填、不再必填），草稿的 blockers 跟着变；批准时不重查。
func TestRequiredImagesBlockNewSubmissions(t *testing.T) {
	e := newEnv(t)
	src := &switchableSlots{set: requiredConfig()}
	e.s.Slots = src
	sub := e.newDraft(e.owner, KindNew, 0)
	e.mustUpload(e.owner, sub.ID, RolePackage, nil, "包.zip", zipBytes(t, map[string]string{"manifest.json": `{"header":{"name":"包"}}`}))
	v := e.get(e.owner, sub.ID)
	if !hasBlocker(v, "required_images") || !v.Can.Submit {
		t.Fatalf("缺必填图：%v %+v", v.Blockers, v.Can)
	}
	page, err := e.s.List(e.ctx, e.owner, ListFilter{})
	if err != nil || len(page.Items) != 1 || !hasBlocker(page.Items[0], "required_images") {
		t.Fatalf("列表：%+v %v", page, err)
	}
	v, err = e.s.UpdateForm(e.ctx, e.owner, sub.ID, v.Revision, patch(FieldItemName, "齿轮工坊", FieldInfo, "<p>介绍</p>"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision)
	wantCode(t, err, "submission_incomplete")
	if err.Error() != "未上传：迭代ICON、组件ICON" {
		t.Fatalf("%v", err)
	}
	e.mustUpload(e.owner, sub.ID, RoleImage, slotPtr(3), "3.png", pngBytes(t, 992, 558))
	v = e.get(e.owner, sub.ID)
	_, err = e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision)
	wantCode(t, err, "submission_incomplete")
	if err.Error() != "未上传：组件ICON" {
		t.Fatalf("%v", err)
	}
	e.mustUpload(e.owner, sub.ID, RoleImage, slotPtr(5), "5.png", pngBytes(t, 1000, 1000))
	if v = e.get(e.owner, sub.ID); len(v.Blockers) != 0 {
		t.Fatalf("补齐了：%v", v.Blockers)
	}

	// 配置更新：新增一个必填图位 6 → 草稿又被挡住；6 不再必填 → 放开。
	src.put(requiredConfig(Slot{ID: 6, Title: "pos机", Width: 900, Height: 580, Required: true}))
	if v = e.get(e.owner, sub.ID); !slices.Equal(v.Blockers, []string{"required_images"}) {
		t.Fatalf("新增必填：%v", v.Blockers)
	}
	src.put(requiredConfig(Slot{ID: 6, Title: "pos机", Width: 900, Height: 580}))
	if v = e.get(e.owner, sub.ID); len(v.Blockers) != 0 {
		t.Fatalf("不再必填：%v", v.Blockers)
	}
	v, err = e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision)
	if err != nil || v.State != StatePending {
		t.Fatalf("提交审批：%+v %v", v, err)
	}
	// 提交之后配置又加了必填图位：批准不重查。
	src.put(requiredConfig(Slot{ID: 6, Title: "pos机", Width: 900, Height: 580, Required: true}))
	if v, err = e.s.Approve(e.ctx, e.boss, sub.ID, v.Revision, ""); err != nil || v.State != StateApproved || len(v.Blockers) != 0 {
		t.Fatalf("批准：%+v %v", v, err)
	}
}

// 更新已有上架项不查必填图位（没换的图沿用网易上已有的）；图位配置还没读到、读失败时新建作品也不查（审批的人把关）。
func TestRequiredImagesOnlyForNewWithReadyConfig(t *testing.T) {
	e := newEnv(t)
	src := &switchableSlots{set: requiredConfig()}
	e.s.Slots = src
	upd := e.newDraft(e.owner, KindUpdate, 1)
	if v := e.get(e.owner, upd.ID); hasBlocker(v, "required_images") {
		t.Fatalf("更新：%v", v.Blockers)
	}
	v := e.fillAndSubmit(upd.ID)
	if v.State != StatePending {
		t.Fatalf("%+v", v)
	}
	nw := e.newDraft(e.other, KindNew, 0)
	for _, st := range []string{SlotsPending, SlotsFailed} {
		set := requiredConfig()
		set.Status = st
		src.put(set)
		if v := e.get(e.other, nw.ID); hasBlocker(v, "required_images") {
			t.Fatalf("%s：%v", st, v.Blockers)
		}
	}
}
