package promotions

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/netease"
)

func samplePlan(size int) (*Snapshot, []entry, time.Time) {
	now := bjtime.MustParse("2026-12-20").End() // 北京周日
	start := bjtime.MustParse("2026-12-28").Start().Unix()
	no := false
	week := netease.PromotionWeek{Start: start, Permit: true, Recent: &no}
	s := &Snapshot{AgreementRequired: &no, ResourcePosition: true, WeeklyLimit: WeeklyLimit, Weeks: []Week{availability(week, nil)}}
	var entries []entry
	for i := 1; i <= size; i++ {
		id := fmt.Sprintf("46000000000000000%02d", i)
		entries = append(entries, entry{Material: Material{ComponentID: int64(i), ItemID: id, Name: "同名", Version: 1, Image: &ImageInfo{Width: 940, Height: 450},
			Draft: Draft{Mode: "rotate", Feature: "特色", Activity: "常规活动", Update: "本周更新", Regular: true, ImageConfirmed: true}}, pc: "5" + id[1:]})
		s.Items = append(s.Items, netease.PromotionItem{ItemID: id, Name: "同名", Status: "online"})
	}
	return s, entries, now
}

func TestPreviewRankingAndTiming(t *testing.T) {
	s, l, now := samplePlan(6)
	start := s.Weeks[0].Start
	l[3].Mode = "priority"
	s.Applications = []netease.PromotionApplication{
		{ItemID: l[3].ItemID, Platform: "pe", Start: start - 604800, Applied: 90},
		{ItemID: l[0].pc, Platform: "pc", Start: start - 604800, Applied: 40},
		{ItemID: l[1].ItemID, Platform: "pe", Start: start - 604800, Applied: 20},
		{ItemID: l[1].ItemID, Platform: "pe", Start: start - 1209600, Applied: 10},
	}
	view := buildPlans(s, l, defaultRule(), "", now.UTC())
	if view.ThisStart != start || view.NextStart != start+604800 || len(view.Plans) != 2 {
		t.Fatal(view)
	}
	p := view.Plans[0]
	if p.Selected != 5 || p.Reserve != 1 || p.Blocked != "" || p.RunAt != bjtime.MustParse("2026-12-14").Start().Add(10*time.Hour).Unix() {
		t.Fatal(p)
	}
	var order []int64
	for i, r := range p.Rows {
		if r.Rank != i+1 || len(r.Reasons) == 0 {
			t.Fatal(r)
		}
		order = append(order, r.ComponentID)
	}
	if !slices.Equal(order, []int64{4, 3, 5, 6, 2, 1}) || p.Rows[5].State != "reserve" {
		t.Fatal(p.Rows)
	}
	if view.Plans[1].Blocked == "" || view.Plans[1].Selected != 0 {
		t.Fatal("未开放的下周不能改投", view.Plans)
	}
	if got := buildPlans(s, l, defaultRule(), "", now.Add(time.Millisecond)); got.ThisStart != start+604800 {
		t.Fatal("北京跨周", got)
	}
	r := Rule{WeeklyCap: 2, LeadWeeks: 3, Weekday: 7, RunTime: "23:59"}
	if got := buildPlans(s, l, r, "", now); got.ThisStart != bjtime.MustParse("2027-01-04").Start().Unix() || got.Plans[0].Selected != 2 || got.Plans[0].Reserve != 4 {
		t.Fatal(got)
	}
}

func TestPreviewManualAndCrossPlatform(t *testing.T) {
	s, l, now := samplePlan(6)
	w := s.Weeks[0].PromotionWeek
	// 同一组件手机版与电脑版已各有一笔，消耗两次，名单只排除这一个组件。
	s.Applications = []netease.PromotionApplication{
		{ID: "a", ItemID: l[0].ItemID, Platform: "pe", PositionID: "6", Start: w.Start, Applied: 90},
		{ID: "b", ItemID: l[0].pc, Platform: "pc", PositionID: "4", Start: w.Start, Applied: 91},
	}
	plan := func() Plan {
		s.Weeks[0] = availability(w, s.Applications)
		return buildPlans(s, l, defaultRule(), "", now).Plans[0]
	}
	p := plan()
	if p.Selected != 3 || p.Reserve != 2 || p.Used != 2 || len(p.Rows) != 6 || p.Rows[5].State != "applied" || p.Rows[5].ComponentID != 1 {
		t.Fatal(p)
	}
	// 人工抢先申请了原先第一件。新预演必须重读名额并移除已申请项。
	s.Applications = append(s.Applications, netease.PromotionApplication{ID: "c", ItemID: l[1].pc, Platform: "pc", PositionID: "4", Start: w.Start, Applied: 92})
	p = plan()
	if p.Selected != 2 || p.Reserve != 2 || p.Used != 3 || p.Rows[0].ComponentID != 3 || p.Rows[4].State != "applied" || p.Rows[5].State != "applied" {
		t.Fatal(p)
	}
	s.Applications[2].ItemID = "未知"
	if bad := plan(); bad.Selected != 0 || bad.Capacity != nil || bad.Blocked == "" {
		t.Fatal(bad)
	}
	s.Applications[2].ItemID = l[1].pc
	s.Applications = append(s.Applications,
		netease.PromotionApplication{ID: "d", ItemID: "其他手机版作品1", Platform: "pe", PositionID: "6", Start: w.Start, Applied: 93},
		netease.PromotionApplication{ID: "e", ItemID: "其他手机版作品2", Platform: "pe", PositionID: "6", Start: w.Start, Applied: 94},
	)
	if full := plan(); full.Selected != 0 || full.Capacity == nil || *full.Capacity != 0 || full.Reserve != 4 {
		t.Fatal(full)
	}
}

func TestPreviewSummaryUsesDefaultsForEachBlankField(t *testing.T) {
	_, l, _ := samplePlan(1)
	m := l[0].Material
	m.Overrides = []WeekText{{Week: "2026-12-21", Activity: "活动", Update: "更新"}, {Week: "2026-12-28"}}
	if s := m.summary(); !s.BaseReady || len(s.Weeks) != 1 || len(s.Missing) != 0 {
		t.Fatal(s)
	}
	m.Overrides[0].Update = ""
	if w, missing := m.forWeek("2026-12-21"); w.Activity != "活动" || w.Update != m.Update || len(missing) > 0 {
		t.Fatal(w, missing)
	}
	if w, missing := m.forWeek("2026-12-28"); w.Activity != m.Activity || w.Update != m.Update || len(missing) > 0 {
		t.Fatal(w, missing)
	}
	m.Overrides[0].Update = "更新"
	m.Overrides = m.Overrides[:1]
	m.Activity = ""
	if s := m.summary(); !slices.Equal(s.Missing, []string{"缺活动说明"}) {
		t.Fatal(s)
	}
	m.Regular = false
	if s := m.summary(); len(s.Missing) != 0 {
		t.Fatal(s)
	}
}

func TestPreviewMissingAndDatedCopy(t *testing.T) {
	s, l, now := samplePlan(10)
	l[0].ValidFrom, l[0].ValidUntil = "2026-10-01", "2026-12-27"
	l[1].ValidFrom, l[1].ValidUntil = "2026-12-01", "2027-01-02"
	l[2].Regular = false
	l[2].Overrides = []WeekText{{Week: "2027-01-04"}}
	l[3].Image = nil
	l[4].ImageConfirmed = false
	l[5].Overrides = []WeekText{{Week: "2026-12-28", Activity: "", Update: "周更"}}
	l[5].Activity = ""
	l[6].Mode = "off"
	l[7].Version = 0
	s.Items[8].RejectReason = "评分不足"
	l[9].Regular = false
	l[9].Overrides = []WeekText{{Week: "2026-12-28", Activity: "活动", Update: "更新"}}
	copy, reasons := l[9].forWeek(bjtime.MustParse("2026-12-28"))
	if copy.Activity != "活动" || copy.Update != "更新" || len(reasons) != 0 {
		t.Fatal(copy, reasons)
	}
	s.Items = append(s.Items, netease.PromotionItem{ItemID: "888", Name: "尚未同步"})
	p := buildPlans(s, l, defaultRule(), "", now).Plans[0]
	if p.Selected != 1 || p.Reserve != 0 || p.Rows[0].ComponentID != 10 {
		t.Fatal(p)
	}
	why := map[int64]string{}
	for _, r := range p.Rows {
		why[r.ComponentID] = strings.Join(r.Reasons, "/")
	}
	for id, want := range map[int64]string{1: "已过期", 2: "未覆盖", 3: "不在选定", 4: "缺宣传图", 5: "未确认", 6: "缺活动", 7: "不参与", 8: "尚未配置", 9: "评分不足", 0: "尚未同步"} {
		if !strings.Contains(why[id], want) {
			t.Errorf("%d %s 要包含 %s", id, why[id], want)
		}
	}
}

func TestPreviewStopsOnUncertainty(t *testing.T) {
	for name, adjust := range map[string]func(*Snapshot){
		"无位置":    func(s *Snapshot) { s.ResourcePosition = false },
		"需协议":    func(s *Snapshot) { v := true; s.AgreementRequired = &v },
		"协议未知":   func(s *Snapshot) { s.AgreementRequired = nil },
		"暂不可申请":  func(s *Snapshot) { s.Weeks[0].Permit = false },
		"特殊档期":   func(s *Snapshot) { s.Weeks[0].Remaining = nil },
		"近期提示未知": func(s *Snapshot) { s.Weeks[0].Recent = nil },
	} {
		t.Run(name, func(t *testing.T) {
			s, l, now := samplePlan(1)
			adjust(s)
			p := buildPlans(s, l, defaultRule(), "", now).Plans[0]
			if p.Selected != 0 || p.Capacity != nil || p.Blocked == "" || p.Rows[0].State != "blocked" {
				t.Fatal(p)
			}
		})
	}
}
