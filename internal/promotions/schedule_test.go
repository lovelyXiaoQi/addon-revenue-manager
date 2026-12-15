package promotions

import (
	"arris/internal/bjtime"
	"testing"
	"time"
)

func TestScheduleRandomWindows(t *testing.T) {
	_, materials, _ := samplePlan(6)
	now := bjtime.MustParse("2026-12-13").Start().Add(23 * time.Hour)
	in := ScheduleInput{Rule: defaultRule(), EndTime: "18:00", Through: "2027-01-04", Materials: []VersionGrant{{1, 1}, {2, 1}, {3, 1}, {4, 1}, {5, 1}, {6, 1}}}
	if err := in.validate(now); err != nil {
		t.Fatal(err)
	}
	for _, pick := range []func(int) int{func(int) int { return 0 }, func(n int) int { return n - 1 }, func(n int) int { return n / 2 }} {
		v := in.slots(now, pick, materials)
		if len(v) != 20 {
			t.Fatal(len(v))
		}
		for i, s := range v {
			monday := bjtime.MustParse("2026-12-14").AddDays((i / 5) * 7)
			lower := monday.Start().Unix() + 36000 + int64(i%5)*96*60
			if s.Start != monday.AddDays(14).Start().Unix() || s.RunAt < lower || s.EndAt != lower+96*60 || s.RunAt > s.EndAt-900 || s.Ordinal != i%5+1 {
				t.Fatal(i, s)
			}
		}
	}
	in.EndTime = "12:29"
	if in.validate(now) == nil {
		t.Fatal("时段过短")
	}
	in.EndTime = "12:30"
	if err := in.validate(now); err != nil {
		t.Fatal(err)
	}
	in.Materials = append(in.Materials, VersionGrant{3, 2})
	if in.validate(now) == nil {
		t.Fatal("同一组件不得授权两个版本")
	}
	in.Materials = in.Materials[:3]
	in.Rule.Weekday = 7
	in.Rule.LeadWeeks = 4
	v := in.slots(now, func(n int) int { return n - 1 }, materials)
	if len(v) != 9 || v[0].Start != bjtime.MustParse("2027-01-11").Start().Unix() {
		t.Fatal(v)
	}
}

func TestScheduleNoBackfill(t *testing.T) {
	_, materials, _ := samplePlan(6)
	now := bjtime.MustParse("2026-12-14").Start().Add(13 * time.Hour)
	in := ScheduleInput{Rule: defaultRule(), EndTime: "18:00", Through: "2026-12-14", Materials: []VersionGrant{{1, 1}, {2, 1}, {3, 1}, {4, 1}, {5, 1}}}
	v := in.slots(now, func(int) int { return 0 }, materials)
	if len(v) != 3 || v[0].Ordinal != 3 || v[0].RunAt < now.Unix() {
		t.Fatal(v)
	}
	if len(in.slots(now.Add(5*time.Hour), func(int) int { return 0 }, materials)) != 0 {
		t.Fatal("错过窗口仍生成新时段")
	}
}
