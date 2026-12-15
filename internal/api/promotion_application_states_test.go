package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"arris/internal/promotions"
)

func TestPromotionApplyRepeatRequiresSeparateConfirmation(t *testing.T) {
	for _, mode := range []string{"repeat", "twice", "cancel", "changed", "expired-review"} {
		t.Run(mode, func(t *testing.T) {
			scenario := "repeat"
			if mode == "twice" {
				scenario = "twice"
			}
			f, u, c := newPromotionNetwork(t, scenario)
			a := approveReview(applicationReview(t, c, reviewPath))
			c.reauth(u)
			c.post(singlePath, a).wantStatus(200)
			op := waitPromotion(t, c, "confirm")
			if op.Attempt != 1 || f.applies.Load() != 1 || f.uploads.Load() != 1 {
				t.Fatal(op)
			}
			path := singlePath + "/" + op.ID
			c.post(singlePath, a).wantStatus(200)
			if f.applies.Load() != 1 {
				t.Fatal("重放第一次核对单触发了第二次提交")
			}
			var view promotionView
			c.get("/api/promotions/91").wantStatus(200).decode(&view)
			if p := view.Preview.Plans[0]; p.Selected != 0 || p.Capacity != nil || p.Blocked != "该开发者有未了结的申请" {
				t.Fatal("待确认期间应该保留占位", p)
			}
			if mode == "cancel" {
				c.post(path+"/cancel", nil).wantStatus(200)
				waitPromotion(t, c, "cancelled")
				c.get(path + "/review").wantStatus(409)
				if f.applies.Load() != 1 || f.h.count("SELECT COUNT(*) FROM promotion_applications WHERE image_url<>''") != 0 {
					t.Fatal("取消后仍有上传回执或发送")
				}
				return
			}
			r := applicationReview(t, c, path+"/review")
			if r.RepeatTip == "" || r.Ticket == a.Ticket {
				t.Fatal("二次确认必须单独提示和核对")
			}
			next := approveReview(r)
			without := next
			without.Repeat = false
			c.post(singlePath, without).wantStatus(400)
			if mode == "expired-review" {
				f.h.clock.Advance(11 * time.Minute)
				c.reauth(u)
				c.post(singlePath, next).wantStatus(409)
				c.post(path+"/cancel", nil).wantStatus(200)
				if f.applies.Load() != 1 {
					t.Fatal("过期确认仍然提交")
				}
				return
			}
			if mode == "changed" {
				f.recent.Store(true)
				c.post(singlePath, next).wantStatus(200)
				waitPromotion(t, c, "failed")
				if f.applies.Load() != 1 {
					t.Fatal("提示变化仍然提交")
				}
				return
			}
			c.post(singlePath, next).wantStatus(200)
			if mode == "twice" {
				waitPromotion(t, c, "unknown")
				c.get(path + "/review").wantStatus(409)
			} else {
				got := waitPromotion(t, c, "done")
				if got.RemoteID != "receipt-01" || got.Attempt != 2 {
					t.Fatal(got)
				}
			}
			c.post(singlePath, next).wantStatus(200)
			if f.applies.Load() != 2 || f.tokens.Load() != 1 || f.uploads.Load() != 1 {
				t.Fatal("二次确认重复传图或多发了申请")
			}
		})
	}
}

func TestPromotionApplyRemoteOutcomes(t *testing.T) {
	for _, tc := range []struct {
		mode, state string
		posts       int32
	}{
		{"bad-size", "failed", 0}, {"manual", "failed", 0}, {"rejected", "failed", 1}, {"expired", "failed", 1},
		{"upload-denied", "failed", 0},
		{"lost-after-accept", "done", 1}, {"repeat-found", "done", 1}, {"different-id", "unknown", 1},
		{"incomplete", "unknown", 1}, {"dropped", "unknown", 1},
		{"partial-receipt", "unknown", 1},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f, u, c := newPromotionNetwork(t, tc.mode)
			c.reauth(u)
			in := approveReview(applicationReview(t, c, reviewPath))
			c.post(singlePath, in).wantStatus(200)
			op := waitPromotion(t, c, tc.state)
			path := singlePath + "/" + op.ID
			if tc.mode == "upload-denied" && op.Reason != "网易图片服务器返回 HTTP 403，未提交申请" {
				t.Fatal("未区分上传拒绝和提交失败", op.Reason)
			}
			if int32(op.Attempt) != tc.posts || f.uploads.Load() != 1 || f.applies.Load() != tc.posts {
				t.Fatal(op, f.applies.Load(), f.uploads.Load())
			}
			if tc.state == "done" {
				if got := c.post(path+"/check", nil).wantError(409, "promotion_not_ready"); got.Detail != "只有结果不明的申请可以回查" {
					t.Fatal("只有结果不明的申请可以回查", got)
				}
			}
			if tc.state == "unknown" {
				c.post(path+"/resolve", map[string]bool{"confirmed_not_applied": true}).wantStatus(409)
				if tc.mode == "incomplete" {
					f.incomplete.Store(false)
				}
				c.post(path+"/check", nil).wantStatus(200)
				if tc.mode == "incomplete" {
					waitPromotion(t, c, "done")
				} else {
					waitPromotion(t, c, "unknown")
				}
				if tc.mode == "dropped" {
					// 页面重载后仍然禁止另发。不能以为超时就是申请失败。
					c.get(reviewPath).wantStatus(429)
					f.h.clock.Advance(16 * time.Second)
					c.get(reviewPath).wantStatus(409)
					f.h.clock.Advance(11 * time.Minute)
					c.reauth(u)
					c.post(path+"/resolve", map[string]bool{"confirmed_not_applied": false}).wantStatus(400)
					c.post(path+"/resolve", map[string]bool{"confirmed_not_applied": true}).wantStatus(200)
					waitPromotion(t, c, "failed")
					if f.h.count(`SELECT COUNT(*) FROM audit_log WHERE action='promotions.application_resolved'`) != 1 {
						t.Fatal("缺少人工核实审计")
					}
				}
				if tc.mode == "partial-receipt" {
					f.h.clock.Advance(11 * time.Minute)
					c.reauth(u)
					c.post(path+"/resolve", map[string]bool{"confirmed_not_applied": true}).wantStatus(200)
					waitPromotion(t, c, "unknown")
				}
				if tc.mode == "different-id" {
					if !op.Conflict || op.ReleaseAt != 0 {
						t.Fatal("回执冲突不能直接放行")
					}
					f.h.clock.Advance(time.Minute)
					c.post(path+"/resolve", map[string]any{"confirmed_not_applied": false, "application_id": "wrong"}).wantStatus(200)
					if !waitPromotion(t, c, "unknown").Conflict {
						t.Fatal("接受了错误的申请号")
					}
					c.post(path+"/resolve", map[string]any{"confirmed_not_applied": false, "application_id": "receipt-01"}).wantStatus(200)
					if got := waitPromotion(t, c, "done"); got.Conflict || got.RemoteID != "receipt-01" {
						t.Fatal(got)
					}
					if f.h.count(`SELECT COUNT(*) FROM audit_log WHERE action='promotions.application_matched'`) != 1 {
						t.Fatal("缺人工核对回执审计")
					}
				}
			}
			c.post(singlePath, in).wantStatus(200)
			if f.applies.Load() != tc.posts || f.uploads.Load() != 1 {
				t.Fatal("读回、重放或定结论导致重发")
			}
		})
	}
}

func TestPromotionApplyStopsWhenInputsChange(t *testing.T) {
	for _, tc := range []string{"material", "rule", "limited", "bad-image", "lost-permission", "edited-while-uploading", "identity", "expired-ticket", "other-operator"} {
		t.Run(tc, func(t *testing.T) {
			f, u, c := newPromotionNetwork(t, "ok")
			h := f.h
			c.reauth(u)
			in := approveReview(applicationReview(t, c, reviewPath))
			edit := func() {
				_, err := h.srv.deps.Promotions.Save(t.Context(), promotions.Editor{UserID: u.ID, All: true}, 91, 81, promotions.SaveInput{
					Version: 1, ItemID: promoItem, ImageAction: "keep", Draft: promotions.Draft{Mode: "off", Feature: "新版本"},
				}, nil)
				if err != nil {
					t.Error(err)
				}
			}
			switch tc {
			case "material":
				edit()
				c.post(singlePath, in).wantStatus(409)
			case "rule":
				_, err := h.srv.deps.Promotions.SaveRule(t.Context(), promotions.Editor{UserID: u.ID, All: true}, 91,
					promotions.Rule{WeeklyCap: 1, LeadWeeks: 2, Weekday: 1, RunTime: "09:00"})
				if err != nil {
					t.Fatal(err)
				}
				c.post(singlePath, in).wantStatus(409)
			case "limited":
				f.limited.Store(true)
				c.get(reviewPath).wantStatus(409)
				c.post(singlePath, in).wantStatus(200)
				waitPromotion(t, c, "failed")
			case "bad-image":
				if _, err := h.conn.Exec(`UPDATE promotion_images SET data=zeroblob(size)`); err != nil {
					t.Fatal(err)
				}
				c.get(reviewPath).wantStatus(http.StatusUnprocessableEntity)
				c.post(singlePath, in).wantStatus(200)
				waitPromotion(t, c, "failed")
			case "lost-permission", "edited-while-uploading":
				f.afterUpload = func() {
					if tc == "lost-permission" {
						if _, err := h.conn.Exec("DELETE FROM sessions WHERE user_id=?", u.ID); err != nil {
							t.Error(err)
						}
					} else {
						edit()
					}
				}
				peer := h.loggedIn(h.makeUser("checker", userOpts{nodes: []string{"promotions.view", "promotions.apply"}, totp: true}))
				c.post(singlePath, in).wantStatus(200)
				waitPromotion(t, peer, "failed")
			case "identity":
				if _, err := h.conn.Exec(`UPDATE netease_accounts SET netease_user_id='a' WHERE id=92`); err != nil {
					t.Fatal(err)
				}
				c.post(singlePath, in).wantStatus(409)
			case "expired-ticket":
				h.clock.Advance(11 * time.Minute)
				c.reauth(u)
				c.post(singlePath, in).wantStatus(409)
			case "other-operator":
				peer := h.makeUser("peer", userOpts{nodes: []string{"promotions.apply", "promotions.view"}, totp: true})
				other := h.loggedIn(peer)
				other.reauth(peer)
				other.post(singlePath, in).wantStatus(409)
			}
			if f.applies.Load() != 0 {
				t.Fatal("申请条件变化仍然写入")
			}
			if tc != "lost-permission" && tc != "edited-while-uploading" && f.tokens.Load() != 0 {
				t.Fatal("不应先取上传凭证")
			}
		})
	}
}

func TestPromotionApplyConcurrentAndRestart(t *testing.T) {
	f, u, c := newPromotionNetwork(t, "ok")
	h := f.h
	c.reauth(u)
	a := approveReview(applicationReview(t, c, reviewPath))
	b := approveReview(applicationReview(t, c, reviewPath))
	entered, release := make(chan struct{}), make(chan struct{})
	f.afterUpload = func() { close(entered); <-release }
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	c.post(singlePath, a).wantStatus(200)
	select {
	case <-entered:
	case <-time.After(8 * time.Second):
		t.Fatal("未开始上传")
	}
	c.post(singlePath, b).wantStatus(409)
	c.post(singlePath, a).wantStatus(200)
	close(release)
	op := waitPromotion(t, c, "done")
	if f.applies.Load() != 1 || f.uploads.Load() != 1 {
		t.Fatal("同时启动造成重复申请")
	}
	for _, tc := range []struct{ state, want string }{
		{"checking", "failed"}, {"uploading", "failed"}, {"submitting", "unknown"}, {"verifying", "unknown"},
	} {
		if _, err := h.conn.Exec(`UPDATE promotion_applications SET state=?,image_url=?,remote_id='' WHERE id=?`, tc.state, promoImage, op.ID); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.promotionSender.Recover(t.Context()); err != nil {
			t.Fatal(err)
		}
		got := waitPromotion(t, c, tc.want)
		if f.applies.Load() != 1 || f.uploads.Load() != 1 || got.State != tc.want {
			t.Fatal(fmt.Sprintf("恢复 %s 时发生了重发", tc.state))
		}
	}
}
