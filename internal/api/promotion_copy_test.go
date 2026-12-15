package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"arris/internal/bjtime"
	"arris/internal/promotions"
)

func TestPromotionWeekScopeAndDefaultCopy(t *testing.T) {
	f, _, c := weeklyHarness(t)
	h := f.h
	const path = "/api/promotions/91/materials/81"
	var m promotions.Material
	// 旧版没勾选沿用、没设置任何周，正常使用默认文案，历史行不发生写入。
	if _, err := h.conn.Exec("UPDATE promotion_materials SET regular=0 WHERE component_id=81"); err != nil {
		t.Fatal(err)
	}
	c.get(path).wantStatus(200).decode(&m)
	if m.WeekScope != "every" || !m.Regular || m.Version != 1 {
		t.Fatal(m)
	}
	check := func(scope string, base bool, weeks []string) {
		t.Helper()
		var list []promotions.MaterialSummary
		c.get("/api/promotions/91/materials").wantStatus(200).decode(&list)
		v := list[0]
		if v.ComponentID != 81 || v.WeekScope != scope || v.BaseReady != base || !slices.Equal(v.ReadyWeeks, weeks) || len(v.Missing) > 0 {
			t.Fatal(v)
		}
	}
	check("every", true, nil)
	// 旧版勾选沿用，同时加了五份空白的周文案。没有任何缺项，也不会让五个空框进入新版本。
	const blank = `[{"week":"2026-12-21"},{"week":"2026-12-28"},{"week":"2027-01-04"},{"week":"2027-01-11"},{"week":"2027-01-18"}]`
	if _, err := h.conn.Exec("UPDATE promotion_materials SET regular=1,overrides=? WHERE component_id=81", blank); err != nil {
		t.Fatal(err)
	}
	check("every", true, nil)
	if h.count("SELECT COUNT(*) FROM promotion_materials WHERE component_id=81 AND overrides=?", blank) != 1 {
		t.Fatal("读取时篡改了历史素材")
	}
	if _, err := h.conn.Exec("UPDATE promotion_materials SET regular=0 WHERE component_id=81"); err != nil {
		t.Fatal(err)
	}
	check("selected", false, []string{"2026-12-21", "2026-12-28", "2027-01-04", "2027-01-11", "2027-01-18"})
	in := promotions.SaveInput{ItemID: m.ItemID, Version: m.Version, ImageAction: "keep", Draft: m.Draft}
	in.WeekScope = "selected"
	c.saveMaterial(path, in, "", nil).wantStatus(400)
	in.WeekScope = "bad"
	c.saveMaterial(path, in, "", nil).wantStatus(400)
	in.WeekScope = "selected"
	in.Overrides = []promotions.WeekText{{Week: "2027-01-11"}, {Week: "2026-12-28", Activity: "  跨年  ", Update: "  \n "}}
	c.saveMaterial(path, in, "", nil).wantStatus(200)
	check("selected", false, []string{"2026-12-28", "2027-01-11"})
	c.get(path).wantStatus(200).decode(&m)
	if m.WeekScope != "selected" || m.Regular || m.Overrides[0].Activity != "跨年" || m.Overrides[0].Update != "" || m.Version != 2 {
		t.Fatal(m)
	}
	review := applicationReviewForWeek(t, c, 2, "2026-12-28")
	if review.Activity != "跨年" || review.Update != m.Update {
		t.Fatal("活动和更新应逐栏回填")
	}
	c.get("/api/promotions/91/applications/review?component_id=81&version=2&start_time=1798992000").wantError(409, "promotion_not_ready")
	in.Version = 2
	in.WeekScope = "every"
	in.Update = "新默认更新"
	c.saveMaterial(path, in, "", nil).wantStatus(200)
	check("every", true, []string{"2026-12-28"})
	review = applicationReviewForWeek(t, c, 3, "2026-12-28")
	if review.Activity != "跨年" || review.Update != "新默认更新" || f.uploads != 0 || f.posts != 0 {
		t.Fatal("未动态复用或意外提交")
	}
}

func TestWeeklyOnlyPicksSelectedWeeksAndReusesEachField(t *testing.T) {
	f, u, c := weeklyHarness(t)
	const path = "/api/promotions/91/materials/81"
	var m promotions.Material
	c.get(path).wantStatus(200).decode(&m)
	d := m.Draft
	d.WeekScope = "selected"
	d.Activity, d.Update = "默认活动", "默认更新"
	d.Overrides = []promotions.WeekText{{Week: "2026-12-28"}, {Week: "2027-01-11", Update: "单独更新"}}
	c.saveMaterial(path, promotions.SaveInput{Version: 1, ItemID: m.ItemID, Draft: d, ImageAction: "keep"}, "", nil).wantStatus(200)
	in := weeklyInput(91)
	in.Materials = []promotions.VersionGrant{{ComponentID: 81, Version: 2}}
	in.Rule.WeeklyCap = 1
	c.reauth(u)
	var review promotions.ScheduleReview
	c.post(weeklyPath+"/review", in).wantStatus(200).decode(&review)
	var v promotions.ScheduleView
	c.do(http.MethodPut, weeklyPath, promotions.ScheduleApproval{Ticket: review.Ticket, Confirmed: true}).wantStatus(200).decode(&v)
	if len(v.Slots) != 2 || len(review.Dates) != 2 {
		t.Fatal("不参加的周不应分配提交时段")
	}
	f.tick(t, v.Slots[0].RunAt)
	f.tick(t, v.Slots[0].RunAt+7*86400)
	f.tick(t, v.Slots[1].RunAt)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.submitted) != 2 || f.uploads != 2 {
		t.Fatal("只应申请已勾选的两周", len(f.submitted))
	}
	a, b := f.submitted[0], f.submitted[1]
	if a.Start != bjtime.MustParse("2026-12-28").Start().Unix() || b.Start != bjtime.MustParse("2027-01-11").Start().Unix() ||
		a.Activity != "默认活动" || a.Update != "默认更新" || b.Activity != "默认活动" || b.Update != "单独更新" {
		t.Fatal("实际提交文案与选周不符")
	}
}

func applicationReviewForWeek(t *testing.T, c *client, version int64, week string) promotions.Review {
	t.Helper()
	var v promotions.Review
	c.get(fmt.Sprintf("%s/review?component_id=81&version=%d&start_time=%d", singlePath, version, bjtime.MustParse(week).Start().Unix())).wantStatus(200).decode(&v)
	return v
}
