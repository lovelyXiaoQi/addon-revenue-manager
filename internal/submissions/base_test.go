package submissions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBases 是假的"网易上的作品详情"：按作品 ID 给原文或错误（errs 里有的给错误）；hang、hangItems 里的卡住直到 ctx 结束。
// 记下读了几次（calls、按作品的 byItem）。没设原文的作品给一份只有作品 ID 的详情。
type fakeBases struct {
	mu        sync.Mutex
	data      map[string]json.RawMessage
	err       error
	errs      map[string]error
	hang      bool
	hangItems map[string]bool
	calls     int
	byItem    map[string]int
}

func (f *fakeBases) ReadItemDetail(ctx context.Context, accountID int64, platform, itemID string) (json.RawMessage, error) {
	f.mu.Lock()
	f.calls++
	if f.byItem == nil {
		f.byItem = map[string]int{}
	}
	f.byItem[itemID]++
	hang, err, data := f.hang || f.hangItems[itemID], f.err, f.data[itemID]
	if e, ok := f.errs[itemID]; ok {
		err = e
	}
	if data == nil {
		data = json.RawMessage(`{"item_id":"` + itemID + `"}`)
	}
	f.mu.Unlock()
	if hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (f *fakeBases) set(itemID string, data string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.data == nil {
		f.data = map[string]json.RawMessage{}
	}
	f.data[itemID], f.err = json.RawMessage(data), err
}

const (
	item1    = "4600000000000000001" // listing 1（手机版）的作品 ID
	baseImg  = "https://x19.fp.ps.netease.com/file/abc.png"
	baseC3   = "https://x19.fp.ps.netease.com/file/c3.png"
	baseVid  = "https://x19.fp.ps.netease.com/file/v.mp4"
	baseCov  = "https://x19.fp.ps.netease.com/file/cover.png"
	otherImg = "https://x19.fp.ps.netease.com/file/not-in-base.png"
)

// realDetail 是照 2026-12-09 真机报告第二节（在架那件）编的作品详情：类别、版本、标签、定价、正文（strong、p、u、br、img）、
// 6 个图位里取两个（一个地址在白名单外）、视频、资源包（res_url 是占位串，cdn_url 在别的主机）。
func realDetail(name string) string {
	return `{"item_id":"` + item1 + `","item_name":"` + name + `",
		"info":"<p><strong>介绍</strong><u>下划线</u><br></p><p><img src=\"` + baseImg + `\" data-x=\"1\"></p><script>x</script>",
		"pri_type":2,"sub_type":6,"mod_second_type":202,"mod_version":"2.7","mc_version":"","label_type_list":[106,209],
		"tags":[{"name":"生存","source":1},{"name":"武器","source":1}],"price_type":"diamond","price":300,"price_rank":0,"is_original":true,
		"update_summary":"上一次的纪要","item_version":"1.2","status":"online","apply_review_time":"2026-11-19T02:00:00.123456+00:00",
		"channel":[{"channel_id":5,"channel_url":"https://evil.example/c5.png","version":2},{"channel_id":3,"channel_url":"` + baseC3 + `","version":1}],
		"video_info_list":[{"cover":"` + baseCov + `","size":29270410,"url":"` + baseVid + `"}],
		"res":[{"add_version":true,"cdn_url":"https://x19.gph.netease.com/x.zip","res_id":1,"res_name":"齿轮工坊.zip","res_url":"res_url",
			"res_info":{"res_md5":"0123456789abcdef0123456789abcdef","res_size":384517,"res_time":"x"}}]}`
}

func (e *env) runBases() int {
	e.t.Helper()
	n, err := e.s.RunBaseReads(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) base(id int64) *BaseView {
	e.t.Helper()
	b, err := e.s.BaseFor(e.ctx, &e.get(e.owner, id).Submission)
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

// 建更新类的草稿只记下"要读"、不在请求里等网易（账号正忙、网易卡住都不影响建草稿）；后台读到之后 ready，base 给出现状的
// 资料（info 过滤过）、图位、视频、资源包、版本号和状态，地址只给白名单主机上的；新建作品的没有 base。
func TestBaseReadAndView(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	fb := &fakeBases{hang: true}
	e.s.Bases = fb
	sub := e.newDraft(e.owner, KindUpdate, 1)
	if fb.calls != 0 {
		t.Fatal("建草稿时不该读网易")
	}
	b := e.base(sub.ID)
	if b == nil || b.Status != BasePending || b.Form != nil || b.FetchedAt != nil || b.Images == nil || len(b.Images) != 0 {
		t.Fatalf("还没读：%+v", b)
	}
	if !e.get(e.owner, sub.ID).Can.RefreshBase {
		t.Fatal("提交人能要求重读")
	}
	// 网易卡住：到期放下；不到 3 次留着 pending 自动再读，连续 3 次才记 failed（评审 L5）。
	e.s.baseReadTimeout = 30 * time.Millisecond
	for i := 1; i <= BaseTimeoutsToFail; i++ {
		if n := e.runBases(); n != 1 {
			t.Fatalf("第 %d 轮读了 %d 件", i, n)
		}
		b = e.base(sub.ID)
		if i < BaseTimeoutsToFail && (b.Status != BasePending || b.Error != "") {
			t.Fatalf("第 %d 次超时：%+v", i, b)
		}
	}
	if b.Status != BaseFailed || !strings.Contains(b.Error, "读取超时") || !strings.Contains(b.Error, "连续 3 次") || b.ErrorAt == nil {
		t.Fatalf("连续超时：%+v", b)
	}

	fb.hang = false
	fb.set(item1, realDetail("齿轮工坊"), nil)
	e.clock.Advance(BaseRefreshEvery)
	if _, err := e.s.RefreshBase(e.ctx, e.owner, sub.ID); err != nil {
		t.Fatal(err)
	}
	if b = e.base(sub.ID); b.Status != BasePending || b.Error != "" {
		t.Fatalf("重读：%+v", b)
	}
	e.runBases()
	b = e.base(sub.ID)
	if b.Status != BaseReady || b.FetchedAt == nil || *b.FetchedAt != e.clock.Now().Unix() || b.Error != "" {
		t.Fatalf("读到了：%+v", b)
	}
	form := *b.Form
	want := map[string]string{FieldItemName: `"齿轮工坊"`, FieldInfo: `"<p><strong>介绍</strong><u>下划线</u><br></p><p><img src=\"` + baseImg + `\"></p>"`,
		FieldPriType: "2", FieldSubType: "6", FieldModSecondType: "202", FieldModVersion: `"2.7"`, FieldLabels: "[106,209]",
		FieldTags: `[{"name":"生存","source":1},{"name":"武器","source":1}]`, FieldPriceType: `"diamond"`, FieldPrice: "300",
		FieldPriceRank: "0", FieldIsOriginal: "true"}
	if len(form) != len(want) {
		t.Fatalf("base.form 的键：%v", form)
	}
	for k, w := range want {
		if got := string(form[k]); got != w {
			t.Errorf("base.form.%s = %s，want %s", k, got, w)
		}
	}
	if len(b.Images) != 2 || b.Images[0].Slot != 3 || *b.Images[0].URL != baseC3 || b.Images[1].Slot != 5 || b.Images[1].URL != nil ||
		b.Images[1].Version != 2 {
		t.Fatalf("图位：%+v", b.Images)
	}
	if b.Video == nil || *b.Video.URL != baseVid || *b.Video.Cover != baseCov || b.Video.Size != 29270410 {
		t.Fatalf("视频：%+v", b.Video)
	}
	if len(b.Packages) != 1 || b.Packages[0] != (BasePackage{Name: "齿轮工坊.zip", Size: 384517, MD5: "0123456789abcdef0123456789abcdef"}) {
		t.Fatalf("资源包：%+v", b.Packages)
	}
	if b.ItemVersion != "1.2" || b.ItemStatus != "online" || b.ApplyReviewTime != "2026-11-19T02:00:00.123456+00:00" ||
		b.Truncated == nil || len(b.Truncated) != 0 {
		t.Fatalf("%+v", b)
	}
	raw, _ := json.Marshal(b)
	if strings.Contains(string(raw), "evil.example") || strings.Contains(string(raw), "gph.netease.com") {
		t.Fatalf("不在白名单的地址不给：%s", raw)
	}
	// 新建作品的没有 base。
	nw := e.newDraft(e.owner, KindNew, 0)
	if b := e.base(nw.ID); b != nil {
		t.Fatalf("新建：%+v", b)
	}
	if e.get(e.owner, nw.ID).Can.RefreshBase {
		t.Fatal("新建作品不能要求重读")
	}
}

// 预填：第一次读到时把没动过的键填成网易上的值（动过的不动），算一次改动（revision 加 1、审计记成系统做的）；基准换成预填后的
// 资料：原样提交一份没改的更新被 no_change 挡住，改了一点就放行。update_summary 不预填。
func TestBasePrefill(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	fb := &fakeBases{}
	fb.set(item1, realDetail("网易上的名字"), nil)
	e.s.Bases = fb
	e.s.Forms = &fakeOptions{o: readyOptions()}

	// 用户在快照回来之前已经改了次类别和作品名。
	touched := e.newDraft(e.owner, KindUpdate, 1)
	e.mustSave(e.owner, touched.ID, rawPatch(FieldSubType, `7`, FieldItemName, `"我改的名字"`))
	before := e.get(e.owner, touched.ID).Revision
	e.runBases()
	v := e.get(e.owner, touched.ID)
	if v.Revision != before+1 || v.Form.str(FieldItemName) != "我改的名字" || string(v.Form[FieldSubType]) != "7" ||
		string(v.Form[FieldModSecondType]) != "202" || string(v.Form[FieldPrice]) != "300" || !strings.Contains(v.Form.str(FieldInfo), baseImg) ||
		v.Title != "我改的名字" {
		t.Fatalf("预填：%d→%d %s", before, v.Revision, v.Form)
	}
	if _, has := v.Form[FieldUpdateSummary]; has {
		t.Fatal("update_summary 不预填")
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = ? AND target = ? AND username = 'system'`, ActionFormPrefilled, itoa(touched.ID)); n != 1 {
		t.Fatal("预填记审计（系统）")
	}
	// 改了次类别：不是"没改"。
	if slices.Contains(v.Blockers, "no_change") {
		t.Fatalf("%v", v.Blockers)
	}

	// 用户什么都没动：预填之后原样提交被 no_change 挡住；补一个更新纪要就放行。
	e.exec(`UPDATE submissions SET state = 'cancelled', ended_at = 1 WHERE id = ?`, touched.ID)
	plain := e.newDraft(e.owner, KindUpdate, 1)
	e.runBases()
	v = e.get(e.owner, plain.ID)
	if v.Form.str(FieldItemName) != "网易上的名字" || v.Title != "网易上的名字" || !slices.Equal(v.Blockers, []string{"no_change"}) {
		t.Fatalf("没动过：%s %v", v.Form, v.Blockers)
	}
	_, err := e.s.Submit(e.ctx, e.owner, plain.ID, v.Revision)
	wantCode(t, err, "submission_incomplete")
	v = e.mustSave(e.owner, plain.ID, patch(FieldUpdateSummary, "修了问题"))
	if len(v.Blockers) != 0 {
		t.Fatalf("改了纪要：%v", v.Blockers)
	}
	// 重读（r10 M3）：预填过、没改过的键跟着新现状走（算一次改动、审计记成预填），改过的（更新纪要不是预填的键）不动；
	// 没改过的照旧算没改过。
	fb.set(item1, realDetail("网易上又改了名字"), nil)
	e.clock.Advance(BaseRefreshEvery)
	if _, err := e.s.RefreshBase(e.ctx, e.owner, plain.ID); err != nil {
		t.Fatal(err)
	}
	rev := e.get(e.owner, plain.ID).Revision
	e.runBases()
	v = e.get(e.owner, plain.ID)
	if v.Revision != rev+1 || v.Form.str(FieldItemName) != "网易上又改了名字" || v.Form.str(FieldUpdateSummary) != "修了问题" ||
		string((*e.base(plain.ID).Form)[FieldItemName]) != `"网易上又改了名字"` || len(v.Blockers) != 0 {
		t.Fatalf("重读：%d→%d %s %v", rev, v.Revision, v.Form, v.Blockers)
	}
	v = e.mustSave(e.owner, plain.ID, rawPatch(FieldUpdateSummary, `null`))
	if !slices.Equal(v.Blockers, []string{"no_change"}) {
		t.Fatalf("跟着现状走的键不算改动：%v", v.Blockers)
	}
	// 用户改过的键：再重读、网页上也改了它，保留用户的。
	v = e.mustSave(e.owner, plain.ID, rawPatch(FieldItemName, `"我改的名字"`))
	fb.set(item1, realDetail("网易上第三次改名"), nil)
	e.clock.Advance(BaseRefreshEvery)
	if _, err := e.s.RefreshBase(e.ctx, e.owner, plain.ID); err != nil {
		t.Fatal(err)
	}
	e.runBases()
	if v = e.get(e.owner, plain.ID); v.Form.str(FieldItemName) != "我改的名字" || slices.Contains(v.Blockers, "no_change") {
		t.Fatalf("改过的键：%s %v", v.Form, v.Blockers)
	}
}

// 更新不能改定价、主类别（price_locked、pri_type_locked，和现状比）；和现状一样的值不按选项查（网易上的次类别不在选项里也放行），
// 改了才查；现状还没读到时不查这两条。
func TestBaseLocks(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	fb := &fakeBases{}
	fb.set(item1, strings.Replace(realDetail("名字"), `"sub_type":6`, `"sub_type":19`, 1), nil)
	e.s.Bases = fb
	e.s.Forms = &fakeOptions{o: readyOptions()}
	sub := e.newDraft(e.owner, KindUpdate, 1)
	v := e.mustSave(e.owner, sub.ID, rawPatch(FieldPrice, `600`, FieldPriceRank, `1`, FieldUpdateSummary, `"纪要"`))
	// 现状还没读到：不能提交审批（base_unread，评审 M1），没法核对定价。
	if !slices.Contains(v.Blockers, "base_unread") || slices.Contains(v.Blockers, "price_locked") {
		t.Fatalf("现状还没读到：%v", v.Blockers)
	}
	_, err := e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision)
	if err == nil || !strings.Contains(err.Error(), "网易上的现状还没读到") {
		t.Fatalf("%v", err)
	}
	e.runBases()
	v = e.get(e.owner, sub.ID)
	if string(v.Form[FieldSubType]) != "19" || slices.Contains(v.Blockers, "sub_type") || !slices.Contains(v.Blockers, "price_locked") ||
		slices.Contains(v.Blockers, "base_unread") {
		t.Fatalf("%s %v", v.Form, v.Blockers)
	}
	_, err = e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision)
	if err == nil || err.Error() != "更新里不能改定价" {
		t.Fatalf("%v", err)
	}
	e.mustSave(e.owner, sub.ID, rawPatch(FieldPrice, `300`, FieldPriceRank, `0`, FieldSubType, `20`))
	if v = e.get(e.owner, sub.ID); !slices.Equal(v.Blockers, []string{"sub_type"}) {
		t.Fatalf("改了次类别才查：%v", v.Blockers)
	}
	e.mustSave(e.owner, sub.ID, rawPatch(FieldSubType, `19`, FieldPriType, `1`))
	v = e.get(e.owner, sub.ID)
	if !slices.Equal(v.Blockers, []string{"pri_type_locked"}) {
		t.Fatalf("改了主类别：%v", v.Blockers)
	}
	_, err = e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision)
	if err == nil || err.Error() != "更新里不能改主类别" {
		t.Fatalf("%v", err)
	}
	// 资料里删掉定价的键 = 照网易上的：不挡。
	e.mustSave(e.owner, sub.ID, rawPatch(FieldPriType, `null`, FieldPriceType, `null`, FieldPrice, `null`, FieldPriceRank, `null`))
	if v = e.get(e.owner, sub.ID); len(v.Blockers) != 0 {
		t.Fatalf("删掉的键：%v", v.Blockers)
	}
	// 读到过之后重读失败：旧快照照旧用，不算没读到。
	fb.set(item1, "", errors.New("网易开发者平台请求失败（HTTP 502）"))
	e.clock.Advance(BaseRefreshEvery)
	if _, err := e.s.RefreshBase(e.ctx, e.owner, sub.ID); err != nil {
		t.Fatal(err)
	}
	e.runBases()
	if v = e.get(e.owner, sub.ID); e.base(sub.ID).Status != BaseFailed || len(v.Blockers) != 0 {
		t.Fatalf("重读失败：%v", v.Blockers)
	}
}

// 读失败：failed 带原因，可以重读；重读 30 秒一次（429 refresh_too_soon，带 retry_after）；只有提交人、草稿和已退回、更新类的
// 提交能要求；作品在网易上没有了、详情超过 1 MiB 都按失败记；服务退出时正在读的那件照旧是 pending。
func TestBaseFailuresAndRefresh(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	fb := &fakeBases{}
	e.s.Bases = fb
	fb.set(item1, "", errors.New("网易开发者平台返回错误（status=item_not_exist）：作品不存在"))
	sub := e.newDraft(e.owner, KindUpdate, 1)
	e.runBases()
	b := e.base(sub.ID)
	if b.Status != BaseFailed || b.Error != "网易开发者平台返回错误（status=item_not_exist）：作品不存在" || b.Form != nil {
		t.Fatalf("%+v", b)
	}
	v := e.mustSave(e.owner, sub.ID, patch(FieldInfo, "<p>介绍</p>", FieldUpdateSummary, "纪要"))
	if !slices.Equal(v.Blockers, []string{"base_unread"}) {
		t.Fatalf("没读到：%v", v.Blockers)
	}
	_, err := e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision)
	if err == nil || err.Error() != "网易上的现状读取失败，请重新读取" {
		t.Fatalf("%v", err)
	}
	if n := e.runBases(); n != 0 {
		t.Fatal("失败了不自己重读")
	}
	_, err = e.s.RefreshBase(e.ctx, e.owner, sub.ID)
	wantCode(t, err, "refresh_too_soon")
	var re *RetryError
	if !errors.As(err, &re) || re.RetryAfterSeconds() != int64(BaseRefreshEvery/time.Second) {
		t.Fatalf("%v", err)
	}
	if b.RefreshAfter != e.clock.Now().Unix()+int64(BaseRefreshEvery/time.Second) {
		t.Fatalf("refresh_after %d", b.RefreshAfter)
	}
	_, err = e.s.RefreshBase(e.ctx, e.other, sub.ID)
	wantCode(t, err, "not_found")
	_, err = e.s.RefreshBase(e.ctx, e.boss, sub.ID)
	wantCode(t, err, "forbidden")
	nw := e.newDraft(e.owner, KindNew, 0)
	e.clock.Advance(BaseRefreshEvery)
	_, err = e.s.RefreshBase(e.ctx, e.owner, nw.ID)
	wantCode(t, err, "bad_kind")

	// 详情超过 1 MiB。
	fb.set(item1, `{"info":"`+strings.Repeat("a", MaxBaseBytes)+`"}`, nil)
	if _, err := e.s.RefreshBase(e.ctx, e.owner, sub.ID); err != nil {
		t.Fatal(err)
	}
	e.runBases()
	if b = e.base(sub.ID); b.Status != BaseFailed || !strings.Contains(b.Error, "超过 1024 KiB") {
		t.Fatalf("太大：%+v", b)
	}
	// 服务退出：正在读的那件照旧是 pending。
	fb.hang = true
	e.clock.Advance(BaseRefreshEvery)
	if _, err := e.s.RefreshBase(e.ctx, e.owner, sub.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(e.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := e.s.RunBaseReads(ctx); err != nil {
			t.Error(err)
		}
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	<-done
	if b = e.base(sub.ID); b.Status != BasePending {
		t.Fatalf("退出时：%+v", b)
	}
	// 提交审批之后不能再要求重读。
	fb.hang = false
	fb.set(item1, realDetail("名字"), nil)
	e.runBases()
	v = e.get(e.owner, sub.ID)
	if _, err := e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(BaseRefreshEvery)
	_, err = e.s.RefreshBase(e.ctx, e.owner, sub.ID)
	wantCode(t, err, "bad_state")
}

// 正文里的图：现状正文里有的网易图片地址保留，现状里没有的网易地址、别的外部地址去掉，arris-file: 照旧；新建作品只认 arris-file:；
// 删详情插图时现状里的图不受影响。
func TestInfoKeepsBaseImages(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	fb := &fakeBases{}
	fb.set(item1, realDetail("名字"), nil)
	e.s.Bases = fb
	sub := e.newDraft(e.owner, KindUpdate, 1)
	e.runBases()
	d := e.mustUpload(e.owner, sub.ID, RoleDetailImage, nil, "d.png", pngBytes(t, 4, 4))
	info := `<p><img src="` + baseImg + `"><img src="` + otherImg + `"><img src="https://evil.example/a.png"><img src="` + ImageRef(d.ID) +
		`"><img src="//x19.fp.ps.netease.com/file/abc.png"></p>`
	v := e.mustSave(e.owner, sub.ID, patch(FieldInfo, info))
	if got := v.Form.str(FieldInfo); got != `<p><img src="`+baseImg+`"><img src="`+ImageRef(d.ID)+`"></p>` {
		t.Fatalf("%s", got)
	}
	if _, err := e.s.DeleteFile(e.ctx, e.owner, sub.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	if got := e.get(e.owner, sub.ID).Form.str(FieldInfo); got != `<p><img src="`+baseImg+`"></p>` {
		t.Fatalf("删插图后：%s", got)
	}
	nw := e.newDraft(e.owner, KindNew, 0)
	if got := e.mustSave(e.owner, nw.ID, patch(FieldInfo, info)).Form.str(FieldInfo); got != "<p></p>" {
		t.Fatalf("新建：%s", got)
	}
}

// moreListings 给账号 account 加 n 个手机版上架项（各是一个新组件），提交人能更新它们；返回上架项编号。
func (e *env) moreListings(account int64, n int) []int64 {
	e.t.Helper()
	var ids []int64
	for i := 0; i < n; i++ {
		id := int64(100 + len(e.owner.Components) + i)
		item := fmt.Sprintf("46000000000000%05d", id)
		e.exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (?, ?, ?, ?, 0, 0)`, id, account, item,
			fmt.Sprintf("组件 %d", id))
		e.exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at)
			VALUES (?, ?, ?, 'pe', ?, 'online', 0, 0)`, id, id, account, item)
		ids = append(ids, id)
	}
	for _, id := range ids {
		e.owner.Components[id] = true
	}
	return ids
}

func (e *env) newUpdateOn(account, listing int64) *View {
	e.t.Helper()
	v, err := e.s.Create(e.ctx, e.owner, CreateInput{Kind: KindUpdate, AccountID: account, Platform: "pe", ListingID: listingPtr(listing)})
	if err != nil {
		e.t.Fatalf("建草稿：%v", err)
	}
	return v
}

// 评审 M2 ③、P5：同一个上架项 5 分钟内读到过的快照，还没读到过的提交直接复用——"建、撤销"25 轮只读网易一次；提交人撤销时
// 快照原文当场清空（对照用的留着，照样能复用）；过了 5 分钟再建的才重读。
func TestBaseReuseWithinListing(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	fb := &fakeBases{}
	fb.set(item1, realDetail("名字"), nil)
	e.s.Bases = fb
	for i := 0; i < 25; i++ {
		sub := e.newDraft(e.owner, KindUpdate, 1)
		e.runBases()
		v := e.get(e.owner, sub.ID)
		if b := e.base(sub.ID); b.Status != BaseReady || b.Form == nil || v.Title != "名字" {
			t.Fatalf("第 %d 轮：%+v", i, b)
		}
		if _, err := e.s.Cancel(e.ctx, e.owner, sub.ID, v.Revision, "", false); err != nil {
			t.Fatal(err)
		}
		if n := e.count(`SELECT COUNT(*) FROM submission_bases WHERE submission_id = ? AND raw IS NULL AND form IS NOT NULL`, sub.ID); n != 1 {
			t.Fatal("撤销自己的：原文清空、对照的留着")
		}
		e.clock.Advance(10 * time.Second)
	}
	if fb.calls != 1 {
		t.Fatalf("读了网易 %d 次", fb.calls)
	}
	e.clock.Advance(BaseReuseWithin)
	e.newDraft(e.owner, KindUpdate, 1)
	e.runBases()
	if fb.calls != 2 {
		t.Fatalf("过了 5 分钟要重读：%d", fb.calls)
	}
}

// 评审 M2 ②：要求重读按人限频——10 份草稿轮流重读，第二份就被挡（429 refresh_too_soon，retry_after 是剩下的秒数）；过了 30 秒
// 又能；别人不受影响；被挡、出错的不占名额。
func TestRefreshLimitedPerUser(t *testing.T) {
	e := newEnv(t)
	listings := e.moreListings(1, 10)
	var subs []*View
	for _, l := range listings {
		subs = append(subs, e.newDraft(e.owner, KindUpdate, l))
	}
	e.clock.Advance(BaseRefreshEvery)
	if _, err := e.s.RefreshBase(e.ctx, e.owner, subs[0].ID); err != nil {
		t.Fatal(err)
	}
	for _, sub := range subs[1:] {
		_, err := e.s.RefreshBase(e.ctx, e.owner, sub.ID)
		wantCode(t, err, "refresh_too_soon")
		var re *RetryError
		if !errors.As(err, &re) || re.RetryAfterSeconds() != int64(BaseRefreshPerUser/time.Second) {
			t.Fatalf("%v", err)
		}
	}
	e.clock.Advance(BaseRefreshPerUser - time.Second)
	_, err := e.s.RefreshBase(e.ctx, e.owner, subs[1].ID)
	if wantCode(t, err, "refresh_too_soon"); !strings.Contains(err.Error(), "1 秒后再试") {
		t.Fatalf("%v", err)
	}
	e.clock.Advance(time.Second)
	if _, err := e.s.RefreshBase(e.ctx, e.owner, subs[1].ID); err != nil {
		t.Fatal(err)
	}
	// 出错的（新建作品的 bad_kind）不占名额。
	e.clock.Advance(BaseRefreshPerUser)
	last := e.get(e.owner, subs[9].ID)
	if _, err := e.s.Cancel(e.ctx, e.owner, last.ID, last.Revision, "", false); err != nil {
		t.Fatal(err)
	}
	nw := e.newDraft(e.owner, KindNew, 0)
	_, err = e.s.RefreshBase(e.ctx, e.owner, nw.ID)
	wantCode(t, err, "bad_kind")
	if _, err := e.s.RefreshBase(e.ctx, e.owner, subs[2].ID); err != nil {
		t.Fatalf("出错的不占名额：%v", err)
	}
}

// 评审 M2 ①：每个网易账号每分钟最多读 6 次，超了的留 pending、下一轮（过了一分钟）被读到。
func TestBaseBudgetPerAccount(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	fb := &fakeBases{}
	e.s.Bases = fb
	var subs []*View
	for _, l := range e.moreListings(1, BaseReadsPerAccount+2) {
		subs = append(subs, e.newDraft(e.owner, KindUpdate, l))
	}
	if n := e.runBases(); n != BaseReadsPerAccount || fb.calls != BaseReadsPerAccount {
		t.Fatalf("第一轮：%d 件、读了 %d 次", n, fb.calls)
	}
	if n := e.count(`SELECT COUNT(*) FROM submission_bases WHERE status = 'pending'`); n != 2 {
		t.Fatalf("留着的：%d", n)
	}
	e.clock.Advance(30 * time.Second)
	if n := e.runBases(); n != 0 {
		t.Fatalf("一分钟内不再读：%d", n)
	}
	e.clock.Advance(31 * time.Second)
	if n := e.runBases(); n != 2 || fb.calls != BaseReadsPerAccount+2 {
		t.Fatalf("下一轮：%d 件、读了 %d 次", n, fb.calls)
	}
	for _, sub := range subs {
		if b := e.base(sub.ID); b.Status != BaseReady {
			t.Fatalf("%d：%+v", sub.ID, b)
		}
	}
}

// 评审 L5：各账号各读各的——一个账号卡住（超时）不耽误别的账号；一个账号读失败之后这一轮跳过它剩下的，下一轮再读。
func TestBaseAccountsReadSeparately(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	e.exec(`INSERT INTO netease_accounts (id, label, session_state, is_active, sort_order, created_at, updated_at) VALUES (3, '账号 3', 'ok', 1, 2, 0, 0)`)
	other := e.moreListings(3, 1)[0]
	mine := e.moreListings(1, 2)
	fb := &fakeBases{hangItems: map[string]bool{item1: true}}
	e.s.Bases = fb
	e.s.baseReadTimeout = 50 * time.Millisecond
	stuck := e.newDraft(e.owner, KindUpdate, 1) // 账号 1，卡住
	e.newUpdateOn(1, mine[0])
	fine := e.newUpdateOn(3, other)
	if n := e.runBases(); n != 2 {
		t.Fatalf("一轮：%d", n)
	}
	if b := e.base(fine.ID); b.Status != BaseReady {
		t.Fatalf("别的账号照读：%+v", b)
	}
	if b := e.base(stuck.ID); b.Status != BasePending || fb.byItem[fmt.Sprintf("46000000000000%05d", mine[0])] != 0 {
		t.Fatalf("超时之后这个账号这一轮不再读：%+v %v", b, fb.byItem)
	}
	// 读失败：这一轮跳过同账号剩下的。
	fb.mu.Lock()
	fb.hangItems = nil
	fb.errs = map[string]error{item1: errors.New("网易开发者平台请求失败（HTTP 502）")}
	fb.mu.Unlock()
	e.clock.Advance(time.Minute)
	e.runBases()
	if b := e.base(stuck.ID); b.Status != BaseFailed {
		t.Fatalf("%+v", b)
	}
	if n := e.count(`SELECT COUNT(*) FROM submission_bases WHERE status = 'pending'`); n != 1 {
		t.Fatalf("同账号剩下的留到下一轮：%d", n)
	}
	e.runBases()
	if n := e.count(`SELECT COUNT(*) FROM submission_bases WHERE status = 'pending'`); n != 0 {
		t.Fatalf("下一轮读到：%d", n)
	}
}

// 评审 L1：快照里的资料取的时候截断——作品名 200 字（去控制字符）、正文不超过上限、推荐标签 32 个、模组标签 40 个（名字 40 字），
// 截过的键在 base.truncated 里。
func TestBaseTruncated(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	var tags, labels []string
	for i := 0; i < 50; i++ {
		tags = append(tags, fmt.Sprintf(`{"name":"标签%d","source":1}`, i))
		labels = append(labels, fmt.Sprintf("%d", 100+i))
	}
	detail := `{"item_id":"` + item1 + `","item_name":"` + strings.Repeat("名", 300) + `\u0007","info":"<p>` +
		strings.Repeat("字", MaxInfoRunes+100) + `</p>","tags":[` + strings.Join(tags, ",") + `],"label_type_list":[` + strings.Join(labels, ",") + `]}`
	fb := &fakeBases{}
	fb.set(item1, detail, nil)
	e.s.Bases = fb
	sub := e.newDraft(e.owner, KindUpdate, 1)
	e.runBases()
	b := e.base(sub.ID)
	if !slices.Equal(b.Truncated, []string{FieldItemName, FieldInfo, FieldLabels, FieldTags}) {
		t.Fatalf("truncated：%v", b.Truncated)
	}
	f := Form(*b.Form)
	if n := len([]rune(f.str(FieldItemName))); n != 200 || hasControl(f.str(FieldItemName)) {
		t.Fatalf("作品名 %d", n)
	}
	if n := len([]rune(f.str(FieldInfo))); n > MaxInfoRunes || n < MaxInfoRunes-2000 {
		t.Fatalf("正文 %d", n)
	}
	if got, _ := f.tags(); len(got) != maxBaseTags {
		t.Fatalf("标签 %d", len(got))
	}
	if got, _ := f.ints(FieldLabels); len(got) != maxBaseLabels {
		t.Fatalf("推荐标签 %d", len(got))
	}
}

// 评审 L2：现状读到时提交已经提交审批了的不预填、也不记"预填过"；撤回到草稿（或者被退回）时补一次预填（照"没动过的键"）。
func TestPrefillAfterWithdraw(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	fb := &fakeBases{}
	fb.set(item1, realDetail("网易上的名字"), nil)
	e.s.Bases = fb
	sub := e.newDraft(e.owner, KindUpdate, 1)
	v := e.mustSave(e.owner, sub.ID, patch(FieldUpdateSummary, "纪要"))
	// 模拟"读到之前就提交了审批"（现在要读到过才能提交：只有升级上来的、并发的边角会这样）。
	e.exec(`UPDATE submissions SET state = 'pending', content_digest = ?, revision = revision + 1 WHERE id = ?`, strings.Repeat("0", 64), sub.ID)
	e.runBases()
	if n := e.count(`SELECT COUNT(*) FROM submission_bases WHERE submission_id = ? AND prefilled_at IS NULL`, sub.ID); n != 1 {
		t.Fatal("不能改时不记预填过")
	}
	if v = e.get(e.owner, sub.ID); v.Title != "齿轮工坊" {
		t.Fatalf("没预填：%s", v.Title)
	}
	v, err := e.s.Withdraw(e.ctx, e.owner, sub.ID, v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if v.State != StateDraft || v.Title != "网易上的名字" || v.Form.str(FieldUpdateSummary) != "纪要" || string(v.Form[FieldPrice]) != "300" {
		t.Fatalf("撤回后补上预填：%+v %s", v.State, v.Form)
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = ? AND target = ? AND username = 'system'`, ActionFormPrefilled, itoa(sub.ID)); n != 1 {
		t.Fatal("补的预填记成系统做的")
	}
}

// 更新类的资料里没有 item_name、info 这个键是"照网易上的"：有现状快照时 item_name、info 两条按快照判断（快照里有名字、正文有
// 可见文字就不挡）；键在而值是空的照旧挡；现状没读到时照资料挡；快照里正文没有文字时照样挡。新建作品不变。
func TestUpdateMissingKeysUseBase(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	fb := &fakeBases{}
	fb.set(item1, realDetail("网易上的名字"), nil)
	e.s.Bases = fb
	sub := e.newDraft(e.owner, KindUpdate, 1)
	// 资料里没有这两个键、现状还没读到：照资料挡。
	v := e.mustSave(e.owner, sub.ID, rawPatch(FieldItemName, `null`, FieldUpdateSummary, `"纪要"`))
	if !slices.Equal(v.Blockers, []string{"item_name", "info", "base_unread"}) {
		t.Fatalf("没读到：%v", v.Blockers)
	}
	// 读到了，但没预填（升级之前读的、没有 seed 的就是这样）：资料里没有的两个键按快照判断。
	e.exec(`UPDATE submission_bases SET seed = NULL WHERE submission_id = ?`, sub.ID)
	e.runBases()
	v = e.get(e.owner, sub.ID)
	if _, has := v.Form[FieldInfo]; has || len(v.Blockers) != 0 {
		t.Fatalf("照网易上的：%s %v", v.Form, v.Blockers)
	}
	if v, err := e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision); err != nil || v.State != StatePending {
		t.Fatalf("提交审批：%v", err)
	}
	v, _ = e.s.Withdraw(e.ctx, e.owner, sub.ID, e.get(e.owner, sub.ID).Revision)
	// 键在、值是空的：用户清空了，照旧挡。
	v = e.mustSave(e.owner, sub.ID, rawPatch(FieldItemName, `""`, FieldInfo, `"<p> </p>"`))
	if !slices.Equal(v.Blockers, []string{"item_name", "info"}) {
		t.Fatalf("清空了：%v", v.Blockers)
	}
	_, err := e.s.Submit(e.ctx, e.owner, sub.ID, v.Revision)
	if err == nil || err.Error() != "未填：作品名、详情" {
		t.Fatalf("%v", err)
	}
	// 快照里的正文没有文字、名字是空的：键不在也挡。
	e.exec(`UPDATE submission_bases SET form = json_set(form, '$.info', '<p></p>', '$.item_name', '') WHERE submission_id = ?`, sub.ID)
	v = e.mustSave(e.owner, sub.ID, rawPatch(FieldItemName, `null`, FieldInfo, `null`))
	if !slices.Equal(v.Blockers, []string{"item_name", "info"}) {
		t.Fatalf("快照里也没有：%v", v.Blockers)
	}
	// 新建作品不变：没有作品名就挡。
	nw := e.newDraft(e.owner, KindNew, 0)
	if !slices.Contains(nw.Blockers, "item_name") || !slices.Contains(nw.Blockers, "info") {
		t.Fatalf("新建：%v", nw.Blockers)
	}
}

// 读现状失败（含超时）记一行 WARN：提交编号、账号编号、平台、原因、连续第几次；读成功清零、不记；被预算挡住的不记；不写作品名。
func TestBaseReadFailuresAreLogged(t *testing.T) {
	e := newEnv(t)
	e.manualBases = true
	var buf bytes.Buffer
	e.s.Log = slog.New(slog.NewTextHandler(&buf, nil))
	fb := &fakeBases{}
	fb.set(item1, realDetail("不该出现在日志里的名字"), nil)
	fb.errs = map[string]error{item1: errors.New("网易账号未登录")}
	e.s.Bases = fb
	sub := e.newDraft(e.owner, KindUpdate, 1)
	e.runBases()
	line := buf.String()
	for _, want := range []string{"level=WARN", "读取提交的网易现状失败", fmt.Sprintf("submission=%d", sub.ID), "account=1", "platform=pe",
		"reason=网易账号未登录", "attempt=1"} {
		if !strings.Contains(line, want) {
			t.Fatalf("日志里没有 %q：%s", want, line)
		}
	}
	// 再失败一次（超时）：第 2 次。
	e.clock.Advance(BaseRefreshEvery)
	if _, err := e.s.RefreshBase(e.ctx, e.owner, sub.ID); err != nil {
		t.Fatal(err)
	}
	fb.mu.Lock()
	fb.errs, fb.hangItems = nil, map[string]bool{item1: true}
	fb.mu.Unlock()
	e.s.baseReadTimeout = 20 * time.Millisecond
	buf.Reset()
	e.runBases()
	if !strings.Contains(buf.String(), "读取超时") || !strings.Contains(buf.String(), "attempt=2") || strings.Contains(line+buf.String(), "不该出现") {
		t.Fatalf("超时：%s", buf.String())
	}
	// 读成功：不记，次数清零。
	fb.mu.Lock()
	fb.hangItems = nil
	fb.mu.Unlock()
	buf.Reset()
	e.runBases()
	if buf.Len() != 0 || e.base(sub.ID).Status != BaseReady {
		t.Fatalf("成功不记：%s", buf.String())
	}
	// 被预算挡住、留到下一轮：不记。
	for _, l := range e.moreListings(1, BaseReadsPerAccount+1) {
		e.newUpdateOn(1, l)
	}
	buf.Reset()
	e.runBases()
	if buf.Len() != 0 || e.count(`SELECT COUNT(*) FROM submission_bases WHERE status = 'pending'`) == 0 {
		t.Fatalf("预算挡住的不记：%s", buf.String())
	}
}
