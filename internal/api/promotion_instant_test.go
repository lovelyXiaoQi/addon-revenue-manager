package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"arris/internal/iam"
	"arris/internal/netease"
	"arris/internal/promotions"
)

func instantReviewURL(v promotions.ScheduleView, slot promotions.Slot, id int64) string {
	return fmt.Sprintf("%s/review?component_id=%d&version=1&start_time=%d&schedule_revision=%d&execution_week=%d&slot_ordinal=%d&scheduled_at=%d",
		singlePath, id, slot.Start, v.Revision, slot.Week, slot.Ordinal, slot.RunAt)
}

func instantReview(t *testing.T, c *client, v promotions.ScheduleView, index int, id int64) promotions.Review {
	t.Helper()
	var r promotions.Review
	slot := v.Slots[index]
	c.get(instantReviewURL(v, slot, id)).wantStatus(200).decode(&r)
	if r.ComponentID != id || r.Version != 1 || r.Start != slot.Start || r.ScheduledAt != slot.RunAt || r.Ticket == "" {
		t.Fatal("核对单与原时段不符")
	}
	return r
}

func TestPromotionInstantOneSlotAndNoReplay(t *testing.T) {
	f, u, c := weeklyHarness(t)
	h := f.h
	c.reauth(u)
	v := enableWeekly(t, c, 91, true, true)
	r := instantReview(t, c, v, 2, 84)
	if f.posts != 0 || f.uploads != 0 || h.count("SELECT COUNT(*) FROM promotion_slots WHERE state<>'scheduled'") != 0 {
		t.Fatal("仅核对不应占用、上传或提交")
	}
	f.wantManual.Store(true)
	in := approveReview(r)
	var start promotions.Operation
	c.post(singlePath, in).wantStatus(200).decode(&start)
	c.post(singlePath, in).wantStatus(200)
	got := waitPromotion(t, c, "done")
	if got.ID != start.ID || got.Automatic || got.ComponentID != 84 || got.ScheduledAt != r.ScheduledAt || got.Sent >= v.Slots[0].RunAt ||
		f.uploads != 1 || f.posts != 1 {
		t.Fatal(got)
	}
	var after promotions.ScheduleView
	c.get(weeklyPath).wantStatus(200).decode(&after)
	if after.Revision != v.Revision || !after.Enabled || len(after.Slots) != len(v.Slots) {
		t.Fatal("改动了既有授权或其他时段")
	}
	for i, s := range after.Slots {
		if s.RunAt != v.Slots[i].RunAt || s.EndAt != v.Slots[i].EndAt {
			t.Fatal("原时刻被修改", i)
		}
		if i == 2 {
			if s.State != "done" || s.OperationID != got.ID || s.ComponentID != 84 || !s.Manual || s.SentAt != got.Sent {
				t.Fatal(s)
			}
		} else if s.State != "scheduled" || s.OperationID != "" {
			t.Fatal("其他时段被占用", i, s)
		}
	}
	if h.count(`SELECT COUNT(*) FROM audit_log WHERE action='promotions.application_expedited' AND target=?`, got.ID) != 1 {
		t.Fatal("缺少提前提交的审计记录")
	}
	f.wantManual.Store(false)
	for _, slot := range v.Slots[:5] {
		f.tick(t, slot.RunAt)
	}
	list, _ := f.ReadPromotionRecords(t.Context(), 91)
	if f.uploads != 5 || f.posts != 5 || len(list) != 5 {
		t.Fatal("提前执行后超额或漏发", f.uploads, f.posts)
	}
	for i, id := range []int64{84, 81, 82, 85, 86} {
		if list[i].ItemID != wItem(id) {
			t.Fatal(i, list)
		}
	}
}

func TestPromotionInstantTwoTicketsAndFollowingGap(t *testing.T) {
	f, u, c := weeklyHarness(t)
	h := f.h
	c.reauth(u)
	v := enableWeekly(t, c, 91, true, true)
	// 提前五分钟执行第三件。两个窗口分别核对，哪怕拿到不同的票据，也只能手动领取一次。
	now := v.Slots[0].RunAt - 5*60
	h.clock.Advance(time.Unix(now-60, 0).Sub(h.clock.Now()))
	c = h.loggedIn(u)
	c.reauth(u)
	f.wantManual.Store(true)
	windows := [2]client{*c, *c}
	first := approveReview(instantReview(t, c, v, 2, 84))
	second := approveReview(instantReview(t, c, v, 2, 84))
	results := make(chan int, 2)
	go func() { results <- windows[0].post(singlePath, first).status }()
	go func() { results <- windows[1].post(singlePath, second).status }()
	a, b := <-results, <-results
	if min(a, b) != http.StatusOK || max(a, b) != http.StatusConflict {
		t.Fatalf("两个窗口的领取结果 %d / %d", a, b)
	}
	done := waitPromotion(t, c, "done")
	if done.Sent != now || f.uploads != 1 || f.posts != 1 || h.count("SELECT COUNT(*) FROM promotion_applications") != 1 {
		t.Fatal("两个窗口重复发送", done)
	}
	f.wantManual.Store(false)
	f.tick(t, v.Slots[0].RunAt)
	f.tick(t, now+15*60-1)
	if f.posts != 1 || h.count("SELECT COUNT(*) FROM promotion_slots WHERE run_at=? AND state='scheduled'", v.Slots[0].RunAt) != 1 {
		t.Fatal("定时申请未留出间隔或丢失时段")
	}
	f.tick(t, now+15*60)
	if f.posts != 2 || f.submitted[1].ItemID != wItem(81) {
		t.Fatal("达到间隔后未继续自动提交第一件")
	}
}

func TestPromotionInstantExpiresAtSlotEnd(t *testing.T) {
	f, u, c := weeklyHarness(t)
	c.reauth(u)
	v := enableWeekly(t, c, 91, true, true)
	end := v.Slots[0].EndAt
	f.h.clock.Advance(time.Unix(end-120, 0).Sub(f.h.clock.Now()))
	c = f.h.loggedIn(u)
	c.reauth(u)
	r := instantReview(t, c, v, 0, 81)
	if r.Expires != end {
		t.Fatal("核对单应在时段结束时失效", r.Expires)
	}
	f.h.clock.Advance(time.Minute)
	c.post(singlePath, approveReview(r)).wantStatus(409)
	if f.uploads != 0 || f.posts != 0 {
		t.Fatal("过期时段被执行")
	}
}

func TestPromotionInstantStaleOrReleased(t *testing.T) {
	for _, mode := range []string{"stale", "wrong-card", "changed-version", "paused", "scheduler-wins", "already-held", "expired", "after-upload", "revoked"} {
		t.Run(mode, func(t *testing.T) {
			f, u, c := weeklyHarness(t)
			h := f.h
			c.reauth(u)
			v := enableWeekly(t, c, 91, true, true)
			slot := v.Slots[0]
			switch mode {
			case "stale":
				v.Revision++
				c.get(instantReviewURL(v, slot, 81)).wantStatus(409)
				return
			case "wrong-card":
				c.get(instantReviewURL(v, slot, 82)).wantStatus(409)
				return
			case "expired":
				h.clock.Advance(time.Unix(slot.EndAt, 0).Sub(h.clock.Now()))
				h.loggedIn(u).get(instantReviewURL(v, slot, 81)).wantStatus(409)
				return
			case "scheduler-wins":
				h.clock.Advance(time.Unix(slot.RunAt-60, 0).Sub(h.clock.Now()))
				c = h.loggedIn(u)
				c.reauth(u)
			}
			f.wantManual.Store(true)
			in := approveReview(instantReview(t, c, v, 0, 81))
			switch mode {
			case "paused":
				c.post(weeklyPath+"/pause", nil).wantStatus(200)
			case "changed-version":
				e := promotions.Editor{All: true, UserID: u.ID}
				m, err := h.srv.deps.Promotions.Get(t.Context(), e, 91, 81, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, err = h.srv.deps.Promotions.Save(t.Context(), e, 91, 81, promotions.SaveInput{Version: 1, ItemID: m.ItemID, ImageAction: "keep", Draft: m.Draft}, nil)
				if err != nil {
					t.Fatal(err)
				}
			case "scheduler-wins":
				f.wantManual.Store(false)
				f.tick(t, slot.RunAt)
				c.post(singlePath, in).wantStatus(409)
				if f.uploads != 1 || f.posts != 1 || h.count("select count(*) from promotion_applications where automatic=1") != 1 {
					t.Fatal("定时任务和手动操作重复执行")
				}
				return
			case "already-held":
				if _, err := h.conn.Exec("UPDATE promotion_slots SET state='checking' WHERE run_at=?", slot.RunAt); err != nil {
					t.Fatal(err)
				}
			case "after-upload":
				f.afterUpload = func() {
					if err := h.srv.promotionSender.Pause(t.Context(), 91); err != nil {
						t.Error(err)
					}
				}
				c.post(singlePath, in).wantStatus(200)
				waitPromotion(t, c, "failed")
				if f.uploads != 1 || f.posts != 0 {
					t.Fatal("暂停后仍然提交")
				}
				return
			case "revoked":
				if _, err := h.conn.Exec("DELETE FROM user_permissions WHERE user_id=? AND node='promotions.schedule'", u.ID); err != nil {
					t.Fatal(err)
				}
				c.post(singlePath, in).wantStatus(403)
				return
			}
			c.post(singlePath, in).wantStatus(409)
			if f.uploads != 0 || f.posts != 0 || h.count("SELECT COUNT(*) FROM promotion_applications") != 0 {
				t.Fatal("失效时段产生了操作")
			}
		})
	}
}

func TestPromotionInstantReserveAndManualConfirmation(t *testing.T) {
	f, u, c := weeklyHarness(t)
	c.reauth(u)
	f.repeat = true
	// 轮换第六件在手动列表中是候补，但它是授权排期中的第一件。
	in := weeklyInput(91)
	in.Materials = []promotions.VersionGrant{{ComponentID: 87, Version: 1}}
	in.Rule.WeeklyCap = 2
	var review promotions.ScheduleReview
	c.post(weeklyPath+"/review", in).wantStatus(200).decode(&review)
	var v promotions.ScheduleView
	c.do(http.MethodPut, weeklyPath, promotions.ScheduleApproval{Ticket: review.Ticket, Confirmed: true, Recent: true, Repeat: true}).wantStatus(200).decode(&v)
	f.records[91] = []netease.PromotionApplication{{ID: "other", Platform: "pe", ItemID: wItem(81), Start: v.Slots[0].Start, PositionID: "6", Applied: 1}}
	f.wantManual.Store(true)
	r := instantReview(t, c, v, 0, 87)
	if r.RecentTip == "" {
		t.Fatal("近期提示不应忽略")
	}
	c.post(singlePath, approveReview(r)).wantStatus(200)
	held := waitPromotion(t, c, "confirm")
	if held.Automatic || f.posts != 1 || f.uploads != 1 {
		t.Fatal("手动申请不应使用自动确认授权")
	}
	var again promotions.Review
	c.get(singlePath + "/" + held.ID + "/review").wantStatus(200).decode(&again)
	if again.ScheduledAt != r.ScheduledAt || again.RepeatTip == "" {
		t.Fatal("二次核对丢失原时段")
	}
	c.post(singlePath, approveReview(again)).wantStatus(200)
	done := waitPromotion(t, c, "done")
	if done.ID != held.ID || f.posts != 2 || f.uploads != 1 {
		t.Fatal(done)
	}
}

// 使用真实的账号队列、传图解析与提交实现，所有外部请求只发往本机的模拟网易服务。
func failedPromotionSlot(t *testing.T, mode string) (*promotionNetwork, *testUser, *client, promotions.ScheduleView, promotions.Operation) {
	t.Helper()
	f, _, _ := newPromotionNetwork(t, mode)
	h := f.h
	u := h.makeUser("retry-operator", userOpts{nodes: scheduleNeeds, totp: true})
	c := h.loggedIn(u)
	c.reauth(u)
	in := weeklyInput(91)
	in.Materials = in.Materials[:1]
	in.Rule.Weekday = 7
	var r promotions.ScheduleReview
	c.post(weeklyPath+"/review", in).wantStatus(200).decode(&r)
	var v promotions.ScheduleView
	c.do(http.MethodPut, weeklyPath, promotions.ScheduleApproval{Ticket: r.Ticket, Confirmed: true}).wantStatus(200).decode(&v)
	first := approveReview(instantReview(t, c, v, 0, 81))
	c.post(singlePath, first).wantStatus(200)
	op := waitPromotion(t, c, "failed", "unknown")
	h.clock.Advance(time.Minute)
	c.get(weeklyPath).wantStatus(200).decode(&v)
	if v.Slots[0].OperationID != op.ID || f.uploads.Load() != 1 {
		t.Fatal("原时段未关联操作")
	}
	return f, u, c, v, op
}

func TestPromotionInstantRetryUnsent(t *testing.T) {
	f, _, c, v, op := failedPromotionSlot(t, "bad-size-once")
	h := f.h
	slot := v.Slots[0]
	if !slot.Retryable || slot.SentAt != 0 || op.Attempt != 0 || !strings.Contains(op.Reason, "尺寸") || f.applies.Load() != 0 {
		t.Fatal("应只提示尺寸问题并允许重新申请", slot)
	}
	original := instantReviewURL(v, slot, 81)
	c.get(original).wantStatus(409)
	path := original + "&retry_operation_id=" + op.ID
	var r1, r2 promotions.Review
	c.get(path).wantStatus(200).decode(&r1)
	c.get(path).wantStatus(200).decode(&r2)
	if r1.ScheduledAt != slot.RunAt || r1.Ticket == r2.Ticket || f.uploads.Load() != 1 || f.tokens.Load() != 1 {
		t.Fatal("重新核对不能提前写入")
	}
	h.clock.Advance(30 * time.Second)
	c.post(singlePath, approveReview(r1)).wantStatus(200)
	done := waitPromotion(t, c, "done")
	c.post(singlePath, approveReview(r1)).wantStatus(200)
	c.post(singlePath, approveReview(r2)).wantStatus(409)
	c.get(path).wantStatus(409)
	c.get(weeklyPath).wantStatus(200).decode(&v)
	if done.ID == op.ID || done.Automatic || done.ScheduledAt != slot.RunAt || v.Slots[0].OperationID != done.ID || v.Slots[0].Retryable || v.Slots[0].State != "done" {
		t.Fatal("未将新操作结果对应到原时段", v.Slots[0])
	}
	if f.uploads.Load() != 2 || f.applies.Load() != 1 ||
		h.count("SELECT COUNT(*) FROM promotion_applications WHERE id=? AND state='failed' AND attempt=0", op.ID) != 1 ||
		h.count(`SELECT COUNT(*) FROM audit_log WHERE action='promotions.application_retried' AND target=? AND json_extract(detail,'$.retry_of')=?`, done.ID, op.ID) != 1 {
		t.Fatal("重试重复提交或原历史丢失")
	}
}

func TestPromotionInstantRetryRefused(t *testing.T) {
	for _, mode := range []string{"dropped", "rejected", "bad-size"} {
		t.Run(mode, func(t *testing.T) {
			f, _, c, v, op := failedPromotionSlot(t, mode)
			s := v.Slots[0]
			path := instantReviewURL(v, s, 81) + "&retry_operation_id=" + op.ID
			if mode != "bad-size" {
				if s.Retryable || op.Attempt != 1 {
					t.Fatal("已发过的申请不能直接重试")
				}
				c.get(path).wantStatus(409)
				return
			}
			c.get(instantReviewURL(v, s, 81) + "&retry_operation_id=" + strings.Repeat("a", 32)).wantStatus(409)
			c.get(instantReviewURL(v, v.Slots[1], 81) + "&retry_operation_id=" + op.ID).wantStatus(409)
			var r promotions.Review
			c.get(path).wantStatus(200).decode(&r)
			c.post(weeklyPath+"/pause", nil).wantStatus(200)
			c.post(singlePath, approveReview(r)).wantStatus(409)
			if f.uploads.Load() != 1 || f.applies.Load() != 0 {
				t.Fatal("时段失效后重试仍有写出")
			}
		})
	}
}

func TestPromotionInstantRequiresPermissionAndStepUp(t *testing.T) {
	f, u, c := weeklyHarness(t)
	c.reauth(u)
	v := enableWeekly(t, c, 91, true, true)
	url := instantReviewURL(v, v.Slots[0], 81)
	viewer := f.h.loggedIn(f.h.makeUser("observer", userOpts{nodes: []string{"promotions.view"}}))
	viewer.get(url).wantStatus(403)
	secret, _ := f.h.issueToken(u, "工具", iam.ScopeUploadsWrite)
	f.h.bearer(secret).get(url).wantError(403, "token_not_allowed")
	operator := f.h.makeUser("manual-now", userOpts{nodes: []string{"promotions.view", "promotions.apply"}, totp: true})
	other := f.h.loggedIn(operator)
	r := instantReview(t, other, v, 0, 81)
	other.post(singlePath, approveReview(r)).wantError(403, "reauth_required")
	other.get(reviewPath + "&slot_ordinal=1").wantStatus(400)
	if f.posts != 0 || f.uploads != 0 {
		t.Fatal("未确认身份却写出")
	}
}
