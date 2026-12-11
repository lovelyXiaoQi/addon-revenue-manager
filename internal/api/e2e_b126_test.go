package api

import (
	"testing"
	"time"

	"arris/internal/flow"
	"arris/internal/notify"
)

// b126 的端到端：拉取计划里作品列表 60 分钟刷新一次；有人在网易网页上提审（平台不知道）→ 平常的那次刷新看到审核中 → 之后按 5 分钟
// 刷新 → 机审驳回 → 5 分钟内的那次刷新发现驳回 → 生成「审核未通过」的通知。驳回之后回到 60 分钟。
func TestE2EWebApplyRejectSeenWithinFiveMinutes(t *testing.T) {
	e := newE2E(t)
	const id = "4692000000000000070"
	st := flow.DefaultSettings()
	st.ListingsRefreshMinutes = 60
	if err := e.fl.SaveSettings(e.ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	w := onlineWork(id, "网页上提审的", 300, 0, e.clock.Now())
	w["status"], w["item_real_status"] = "init", 99
	delete(w, "online_time")
	w["first_online_time"] = nil
	e.ne.put(w, true)
	e.refreshListings() // 人工刷新一次：新作品进库，定时那一路从这时计时
	runDue := func() {
		t.Helper()
		if _, err := e.syncer.RunDue(e.ctx); err != nil {
			t.Fatal(err)
		}
		e.evaluate()
	}
	status := func() string { return e.scalar(`SELECT status FROM listings WHERE item_id = ?`, id) }

	s := e.step("网页上提审：平常的那次（60 分钟）刷新才看到审核中")
	applied := e.clock.Now()
	e.ne.set(id, "status", "reviewing", "apply_review_time", utc(applied))
	for i := 0; i < 59; i++ {
		e.clock.Advance(time.Minute)
		runDue()
	}
	s.check(status() == "init", "60 分钟之前不刷新", status())
	e.clock.Advance(time.Minute)
	runDue()
	s.check(status() == "reviewing", "60 分钟的那次看到审核中", status())

	s = e.step("机审驳回：5 分钟内的那次刷新发现，生成审核未通过")
	e.ne.set(id, "status", "reject")
	e.ne.setFeedback(id, e2eFeedback{OpTime: e.clock.Now().Add(30 * time.Second), Rich: "<p>图标不清晰，请更换</p>"})
	e.clock.Advance(time.Minute)
	for i := 0; i < 4 && status() != "reject"; i++ {
		e.clock.Advance(time.Minute)
		runDue()
	}
	s.check(status() == "reject", "5 分钟之内看到驳回", status())
	e.clock.Advance(notify.DefaultGather) // 同一种通知等一会儿合并
	e.evaluate()
	s.check(e.notifications("review_rejected") == 1, "审核未通过的通知一条", e.notifications("review_rejected"))

	s = e.step("结果出来以后回到 60 分钟")
	runs := e.scalar(`SELECT COUNT(*) FROM sync_runs WHERE kind = 'listings'`)
	for i := 0; i < 30; i++ {
		e.clock.Advance(time.Minute)
		runDue()
	}
	s.check(e.scalar(`SELECT COUNT(*) FROM sync_runs WHERE kind = 'listings'`) == runs, "半小时里不再刷新", runs)
}
