package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/iam"
	"arris/internal/netease"
	"arris/internal/promotions"
)

const weeklyPath = "/api/promotions/91/schedule"

type weeklyFake struct {
	AccountService
	h                        *harness
	mu                       sync.Mutex
	records                  map[int64][]netease.PromotionApplication
	submitted                []netease.PromotionApply
	uploads, posts           int
	repeat, unexpected, drop bool
	afterUpload              func()
	wantManual               atomic.Bool
	tip                      string
}

func wItem(component int64) string { return fmt.Sprintf("46000000000000000%02d", component-80) }
func wComponents(account int64) []int64 {
	if account == 92 {
		return []int64{83}
	}
	return []int64{81, 82, 84, 85, 86, 87}
}

func (f *weeklyFake) ReadPromotionRecords(_ context.Context, account int64) ([]netease.PromotionApplication, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.records[account]), nil
}
func (f *weeklyFake) ReadPromotions(ctx context.Context, account int64) (*promotions.Snapshot, error) {
	records, _ := f.ReadPromotionRecords(ctx, account)
	no := false
	v := &promotions.Snapshot{AgreementRequired: &no, ResourcePosition: true, WeeklyLimit: 5, Applications: records}
	for _, component := range wComponents(account) {
		v.Items = append(v.Items, netease.PromotionItem{ItemID: wItem(component), Name: fmt.Sprintf("组件%d", component), Status: "online"})
	}
	d := bjtime.Of(f.h.clock.Now())
	d = d.AddDays(-((int(d.Start().Weekday()) + 6) % 7))
	for i := 2; i <= 4; i++ {
		start := d.AddDays(i * 7).Start().Unix()
		used := 0
		for _, r := range records {
			if r.Start == start {
				used++
			}
		}
		recent, left := used > 0, max(0, 5-used)
		v.Weeks = append(v.Weeks, promotions.Week{PromotionWeek: netease.PromotionWeek{Start: start, Permit: true, Recent: &recent}, Used: used, Remaining: &left})
	}
	return v, nil
}
func (f *weeklyFake) ReadPromotionGate(_ context.Context, _ int64, recent bool) (netease.PromotionGate, error) {
	if recent {
		return netease.PromotionGate{Tip: f.tip}, nil
	}
	return netease.PromotionGate{}, nil
}
func (f *weeklyFake) UploadPromotion(ctx context.Context, account int64, file netease.UploadFile, before func() error) (string, error) {
	if promotions.IsScheduled(ctx) == f.wantManual.Load() || file.Size <= 0 {
		f.h.t.Error("上传的队列或文件错误")
	}
	if err := before(); err != nil {
		return "", err
	}
	f.mu.Lock()
	f.uploads++
	f.mu.Unlock()
	if f.afterUpload != nil {
		f.afterUpload()
	}
	return promoImage, nil
}
func (f *weeklyFake) ApplyPromotion(ctx context.Context, account int64, p netease.PromotionApply, before func() error) (netease.PromotionReply, error) {
	if promotions.IsScheduled(ctx) == f.wantManual.Load() {
		f.h.t.Error("申请队列不对")
	}
	if err := before(); err != nil {
		return netease.PromotionReply{Outcome: netease.WriteNotSent}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posts++
	f.submitted = append(f.submitted, p)
	if f.drop && account == 91 {
		return netease.PromotionReply{Outcome: netease.WriteUnknown}, nil
	}
	if f.repeat && len(f.records[account]) > 0 && !p.Confirmed {
		return netease.PromotionReply{Outcome: netease.WriteOK, Repeat: true, KnownRepeat: !f.unexpected}, nil
	}
	id := fmt.Sprintf("record-%d", f.posts)
	f.records[account] = append(f.records[account], netease.PromotionApplication{ID: id, ItemID: p.ItemID, Start: p.Start, PositionID: "6", Platform: "pe", Applied: f.h.clock.Now().Unix(), Status: "reviewing"})
	return netease.PromotionReply{Outcome: netease.WriteOK, ID: id}, nil
}

func weeklyHarness(t *testing.T) (*weeklyFake, *testUser, *client) {
	t.Helper()
	h := promotionHarness(t)
	h.clock.Advance(bjtime.MustParse("2026-12-14").Start().Add(9 * time.Hour).Sub(h.clock.Now()))
	user := h.makeUser("scheduler", userOpts{nodes: scheduleNeeds, totp: true})
	f := &weeklyFake{AccountService: h.srv.deps.Accounts, h: h, records: map[int64][]netease.PromotionApplication{}, tip: "近期有手机版推广记录"}
	h.srv.deps.Accounts = f
	file := &promotions.Upload{Name: "picture.png", Data: brandPNG(t, 940, 450)}
	for _, account := range []int64{91, 92} {
		for _, component := range wComponents(account) {
			if component >= 84 {
				if _, err := h.conn.Exec(`INSERT INTO components(id,account_id,item_id,name,created_at,updated_at)VALUES(?,91,?,'示例',0,0)`, component, wItem(component)); err != nil {
					t.Fatal(err)
				}
				if _, err := h.conn.Exec(`INSERT INTO listings(component_id,account_id,item_id,platform,status,first_seen_at,last_seen_at)VALUES(?,91,?,'pe','online',1,1)`, component, wItem(component)); err != nil {
					t.Fatal(err)
				}
			}
			in := promotions.SaveInput{ItemID: wItem(component), ImageAction: "replace", Draft: promotions.Draft{Feature: "特色", Activity: "活动", Update: "更新", ImageConfirmed: true, Regular: true, Mode: "rotate"}}
			if _, err := h.srv.deps.Promotions.Save(t.Context(), promotions.Editor{All: true, UserID: user.ID}, account, component, in, file); err != nil {
				t.Fatal(err)
			}
		}
	}
	return f, user, h.loggedIn(user)
}

func weeklyInput(account int64) promotions.ScheduleInput {
	v := promotions.ScheduleInput{Rule: promotions.Rule{WeeklyCap: 5, LeadWeeks: 2, Weekday: 1, RunTime: "10:00"}, EndTime: "18:00", Through: "2027-01-04"}
	for _, id := range wComponents(account) {
		v.Materials = append(v.Materials, promotions.VersionGrant{ComponentID: id, Version: 1})
	}
	return v
}
func enableWeekly(t *testing.T, c *client, account int64, recent, repeat bool) promotions.ScheduleView {
	t.Helper()
	path := fmt.Sprintf("/api/promotions/%d/schedule", account)
	in := weeklyInput(account)
	var r promotions.ScheduleReview
	c.post(path+"/review", in).wantStatus(200).decode(&r)
	if len(r.Slots) != min(5, len(in.Materials)) || r.Ticket == "" || r.Label == "" || r.RecentTip == "" {
		t.Fatal("授权核对单没有时段、提示或票据")
	}
	var v promotions.ScheduleView
	c.do(http.MethodPut, path, promotions.ScheduleApproval{Ticket: r.Ticket, Confirmed: true, Recent: recent, Repeat: repeat}).wantStatus(200).decode(&v)
	if !v.Enabled || v.Revision != 1 || len(v.Slots) < len(r.Slots) {
		t.Fatal(v)
	}
	for i, s := range r.Slots {
		if s.RunAt != v.Slots[i].RunAt || s.ComponentID == 0 || s.Name == "" || s.Start != bjtime.MustParse("2026-12-28").Start().Unix() {
			t.Fatal("授权时间和预览不一致", s)
		}
	}
	return v
}

func (f *weeklyFake) tick(t *testing.T, at int64) {
	t.Helper()
	f.h.clock.Advance(time.Unix(at, 0).Sub(f.h.clock.Now()))
	srv := f.h.srv
	for range 2 {
		if err := srv.promotionSender.RunDue(t.Context(), f, srv.checkPromotionOwner); err != nil {
			t.Fatal(err)
		}
	}
	srv.promotionSender.Wait() // 派发出去的时段都跑完了再看，不轮询、不看真实时间
	if f.h.count("SELECT COUNT(*) FROM promotion_slots WHERE state='checking'") != 0 ||
		f.h.count("SELECT COUNT(*) FROM promotion_applications WHERE state IN ('checking','uploading','submitting','verifying')") != 0 {
		t.Fatal("排期任务未结束")
	}
}

func TestWeeklyFiveSeparatedAndRotating(t *testing.T) {
	f, u, c := weeklyHarness(t)
	f.repeat = true
	c.reauth(u)
	v := enableWeekly(t, c, 91, true, true)
	if f.posts != 0 || f.uploads != 0 {
		t.Fatal("核对或授权时发生上传")
	}
	for i, slot := range v.Slots[:5] {
		if i > 0 && slot.RunAt-v.Slots[i-1].RunAt < 900 {
			t.Fatal(slot)
		}
		f.tick(t, slot.RunAt-1)
		if f.h.count("select count(*) from promotion_applications where state='done'") != i {
			t.Fatal("时刻提前")
		}
		f.tick(t, slot.RunAt)
		if f.h.count("select count(*) from promotion_applications where automatic=1 and state='done'") != i+1 {
			ops, _ := f.h.srv.promotionSender.List(t.Context(), 91)
			t.Fatal(i, ops)
		}
	}
	list, _ := f.ReadPromotionRecords(t.Context(), 91)
	if len(list) != 5 || f.posts != 9 || f.uploads != 5 {
		t.Fatal(list, f.posts, f.uploads)
	}
	for i, r := range list {
		if r.Applied != v.Slots[i].RunAt || r.ItemID != wItem(wComponents(91)[i]) {
			t.Fatal(r)
		}
	}
	// 新一周后台只验证授权人当前权限，无须浏览器保持登录。上周第六件还未申请，优先轮到。
	f.tick(t, v.Slots[5].RunAt)
	list, _ = f.ReadPromotionRecords(t.Context(), 91)
	if len(list) != 6 || list[5].ItemID != wItem(87) || list[5].Start != bjtime.MustParse("2027-01-04").Start().Unix() {
		t.Fatal(list)
	}
}

// 走完整账号管理器、HTTP 表单、上传回执、二次确认与读回。两端都只连本机 TLS 测试服务。
func TestWeeklyManagerSendsCroppedVersion(t *testing.T) {
	f, _, _ := newPromotionNetwork(t, "repeat")
	f.recent.Store(true)
	h := f.h
	user := h.makeUser("weekly-manager", userOpts{totp: true, nodes: scheduleNeeds})
	c := h.loggedIn(user)
	const path = "/api/promotions/91/materials/81"
	var old promotions.Material
	c.get(path).wantStatus(200).decode(&old)
	raw := brandPNG(t, 992, 558)
	in := promotions.SaveInput{Version: old.Version, ItemID: old.ItemID, Draft: old.Draft, ImageAction: "replace", Crop: &promotions.Crop{X: 0, Y: 65, Width: 992, Height: 475}}
	var saved promotions.Material
	c.saveMaterial(path, in, "宣传图.png", raw).wantStatus(200).decode(&saved)
	if saved.Source == nil || saved.Image == nil || saved.Version != 2 || saved.Image.Width != 940 || saved.Image.Height != 450 || saved.Crop.Y != 65 {
		t.Fatal("未正确选取成图")
	}
	if err := h.conn.QueryRow("SELECT data FROM promotion_images WHERE sha256=?", saved.Image.SHA256).Scan(&f.image); err != nil {
		t.Fatal(err)
	}
	d := weeklyInput(91)
	d.Rule.Weekday = 7
	d.Rule.WeeklyCap = 1
	d.Materials = []promotions.VersionGrant{{ComponentID: 81, Version: 2}}
	c.reauth(user)
	var r promotions.ScheduleReview
	c.post(weeklyPath+"/review", d).wantStatus(200).decode(&r)
	if len(r.Slots) != 1 || r.Slots[0].Start != 1797782400 {
		t.Fatal("下单周和展示周不匹配", r.Slots)
	}
	c.do(http.MethodPut, weeklyPath, promotions.ScheduleApproval{Ticket: r.Ticket, Confirmed: true, Recent: true, Repeat: true}).wantStatus(200)
	if f.tokens.Load() != 0 || f.uploads.Load() != 0 || f.applies.Load() != 0 {
		t.Fatal("核对时不应上传或申请")
	}
	h.clock.Advance(time.Unix(r.Slots[0].RunAt, 0).Sub(h.clock.Now()))
	if err := h.srv.promotionSender.RunDue(t.Context(), h.srv.deps.Accounts, h.srv.checkPromotionOwner); err != nil {
		t.Fatal(err)
	}
	// 首次随机提交发生在登录空闲期之后，重新登录只用于查看结果。
	op := waitPromotion(t, h.loggedIn(user), "done")
	if !op.Automatic || op.Version != 2 || op.RemoteID != "receipt-01" || f.tokens.Load() != 1 || f.uploads.Load() != 1 || f.applies.Load() != 2 {
		t.Fatal(op)
	}
}

func TestWeeklyRecentSnapshotRecomputesAndFreshReadBypassesCache(t *testing.T) {
	f, u, c := weeklyHarness(t)
	const path = "/api/promotions/91"
	const cached = path + "?prefer_recent=true"
	var before, after, fresh promotionView
	c.get(cached).wantStatus(200).decode(&before)
	r := before.Preview.Rule
	r.WeeklyCap = 2
	if _, err := f.h.srv.deps.Promotions.SaveRule(t.Context(), promotions.Editor{UserID: u.ID, All: true}, 91, r); err != nil {
		t.Fatal(err)
	}
	f.h.clock.Advance(time.Second)
	for range 4 {
		c.get(cached).wantStatus(200).decode(&after)
	}
	if after.FetchedAt != before.FetchedAt || after.Preview.Rule.WeeklyCap != 2 || after.Preview.Plans[0].Selected != 2 {
		t.Fatal("复用远端快照时未使用最新本地排期")
	}
	c.get(path).wantStatus(200).decode(&fresh)
	if fresh.FetchedAt == before.FetchedAt {
		t.Fatal("手动刷新仍使用旧记录")
	}
	c.get(path).wantStatus(429)
	f.h.clock.Advance(31 * time.Second)
	c.get(cached).wantStatus(200).decode(&after)
	if after.FetchedAt == fresh.FetchedAt {
		t.Fatal("过期快照仍在复用")
	}
}

func TestWeeklyAuthorizationAndPause(t *testing.T) {
	f, u, c := weeklyHarness(t)
	h := f.h
	var snapshot promotionView
	c.get("/api/promotions/91").wantStatus(200).decode(&snapshot)
	if snapshot.Applications == nil || len(snapshot.Applications) != 0 {
		t.Fatal("零记录账号应返回空数组")
	}
	other := h.loggedIn(h.makeUser("other", userOpts{nodes: []string{"promotions.view", "promotions.apply", "promotions.materials.all"}, totp: true}))
	other.post(weeklyPath+"/review", weeklyInput(91)).wantStatus(403)
	secret, _ := h.issueToken(u, "工具", iam.ScopeUploadsWrite)
	h.bearer(secret).get(weeklyPath).wantError(403, "token_not_allowed")
	var review promotions.ScheduleReview
	c.post(weeklyPath+"/review", weeklyInput(91)).wantStatus(200).decode(&review)
	in := promotions.ScheduleApproval{Ticket: review.Ticket, Confirmed: true}
	c.do(http.MethodPut, weeklyPath, in).wantError(403, "reauth_required")
	c.reauth(u)
	c.do(http.MethodPut, "/api/promotions/92/schedule", in).wantStatus(409)
	c.do(http.MethodPut, weeklyPath, in).wantStatus(200)
	c.do(http.MethodPut, weeklyPath, in).wantStatus(409)
	var paused promotions.ScheduleView
	c.post(weeklyPath+"/pause", nil).wantStatus(200).decode(&paused)
	if paused.Enabled || paused.Revision != 2 {
		t.Fatal("暂停未撤销授权")
	}
	f.tick(t, review.Slots[0].RunAt)
	if f.posts != 0 || f.uploads != 0 {
		t.Fatal("暂停后仍发送")
	}
}
