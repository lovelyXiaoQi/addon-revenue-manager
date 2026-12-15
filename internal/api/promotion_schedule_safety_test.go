package api

import (
	"arris/internal/promotions"
	"testing"
	"time"
)

func TestWeeklyRecoveryAndIsolation(t *testing.T) {
	f, u, c := weeklyHarness(t)
	c.reauth(u)
	a := enableWeekly(t, c, 91, true, true)
	b := enableWeekly(t, c, 92, true, true)
	f.drop = true
	// 从离线状态恢复时只运行最后仍在窗口内的一段，两账号互不阻塞。
	now := max(a.Slots[4].RunAt, b.Slots[0].RunAt)
	f.tick(t, now)
	if f.h.count("select count(*) from promotion_applications where account_id=91 and state='unknown'") != 1 ||
		f.h.count("select count(*) from promotion_applications where account_id=92 and state='done'") != 1 ||
		f.h.count("select count(*) from promotion_slots where state='missed'") != 4 {
		t.Fatal("错过的时段被补发或账号相互阻塞")
	}
	srv := f.h.srv
	if err := srv.promotionSender.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.tick(t, now+1)
	if f.posts != 2 || f.uploads != 2 {
		t.Fatal("重启或重复调度时重发")
	}
	f.tick(t, a.Slots[5].RunAt)
	if f.h.count("select count(*) from promotion_applications where account_id=91") != 1 {
		t.Fatal("未了结时又发送")
	}
}

func TestWeeklyChangedConditions(t *testing.T) {
	for _, mode := range []string{"role", "revoked", "version", "other", "expires", "pause", "repeat", "unexpected", "recent", "new-tip", "paused-upload", "rule"} {
		t.Run(mode, func(t *testing.T) {
			f, u, c := weeklyHarness(t)
			h := f.h
			c.reauth(u)
			v := enableWeekly(t, c, 91, mode != "recent", mode != "repeat")
			exec := func(q string, args ...any) {
				if _, err := h.conn.Exec(q, args...); err != nil {
					t.Error(err)
				}
			}
			switch mode {
			case "role":
				exec("DELETE FROM user_permissions WHERE user_id=? AND node='promotions.schedule'", u.ID)
			case "revoked":
				exec("UPDATE users SET is_active=0 WHERE id=?", u.ID)
			case "other":
				exec("UPDATE netease_accounts SET netease_user_id='b' WHERE id=91")
			case "expires":
				f.tick(t, v.Slots[0].RunAt+35*86400)
				if f.posts != 0 || h.count("select count(*) from promotion_schedules where enabled=1") != 0 {
					t.Fatal("过期仍启用")
				}
				return
			case "version":
				actor := promotions.Editor{All: true, UserID: u.ID}
				m, err := h.srv.deps.Promotions.Get(t.Context(), actor, 91, 81, 0)
				if err != nil {
					t.Fatal(err)
				}
				m.Feature = "新版本"
				_, err = h.srv.deps.Promotions.Save(t.Context(), actor, 91, 81, promotions.SaveInput{Version: 1, ItemID: m.ItemID, ImageAction: "keep", Draft: m.Draft}, nil)
				if err != nil {
					t.Fatal(err)
				}
			case "pause":
				c.post("/api/promotions/schedules/pause", nil).wantStatus(200)
			case "paused-upload":
				f.afterUpload = func() {
					if err := h.srv.promotionSender.Pause(t.Context(), 91); err != nil {
						t.Error(err)
					}
				}
			case "rule":
				r := v.Rule
				r.WeeklyCap = 3
				if _, err := h.srv.deps.Promotions.SaveRule(t.Context(), promotions.Editor{All: true, UserID: u.ID}, 91, r); err != nil {
					t.Fatal(err)
				}
			case "repeat", "unexpected", "recent", "new-tip":
				f.repeat = true
				f.unexpected = mode == "unexpected"
				f.tick(t, v.Slots[0].RunAt)
				if mode == "new-tip" {
					f.tip = "新提示"
				}
				f.tick(t, v.Slots[1].RunAt)
				if mode == "recent" || mode == "new-tip" {
					if f.posts != 1 || f.uploads != 1 {
						t.Fatal("新提示仍自动提交")
					}
				} else if f.posts != 2 || f.uploads != 2 || h.count("select count(*) from promotion_applications where state='confirm'") != 1 {
					t.Fatal("未经授权自动确认")
				}
				return
			}
			f.tick(t, v.Slots[0].RunAt)
			if mode == "version" {
				got, _ := f.ReadPromotionRecords(t.Context(), 91)
				if len(got) != 1 || got[0].ItemID != wItem(82) {
					t.Fatal("未跳过换版素材", got)
				}
				return
			}
			if f.posts != 0 || h.count("select count(*) from promotion_schedules where enabled=1") != 0 {
				t.Fatal("授权失效仍发送", mode)
			}
			if mode != "paused-upload" && f.uploads != 0 {
				t.Fatal("未授权上传")
			}
		})
	}
}

func TestWeeklyGapAfterLateStart(t *testing.T) {
	f, u, c := weeklyHarness(t)
	c.reauth(u)
	v := enableWeekly(t, c, 91, true, true)
	first := v.Slots[0]
	// 第一件延迟至时段末尾，其后一分钟发现第二件也到点，仍然要保证两件实际发送相隔至少 15 分钟。
	if _, err := f.h.conn.Exec("update promotion_slots set run_at=? where account_id=91 and execution_week=? and ordinal=2", first.EndAt, first.Week); err != nil {
		t.Fatal(err)
	}
	f.tick(t, first.EndAt-60)
	f.tick(t, first.EndAt)
	if f.posts != 1 {
		t.Fatal("补发挤到一起")
	}
	f.tick(t, first.EndAt+int64(14*time.Minute/time.Second))
	if f.posts != 2 {
		t.Fatal("错过了仍有效的第二个时段")
	}
}
