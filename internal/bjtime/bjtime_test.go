package bjtime

import (
	"testing"
	"time"
)

func TestOfUsesBeijingDate(t *testing.T) {
	// UTC 16:00 正好是北京时间次日 00:00。
	before := time.Date(2026, 11, 21, 15, 59, 59, 0, time.UTC)
	after := time.Date(2026, 11, 21, 16, 0, 0, 0, time.UTC)
	if got := Of(before); got != "2026-11-21" {
		t.Fatalf("Of(before) = %s", got)
	}
	if got := Of(after); got != "2026-11-22" {
		t.Fatalf("Of(after) = %s", got)
	}
}

func TestStartAndEnd(t *testing.T) {
	d := MustParse("2026-11-21")
	if got := d.Start().UTC().Format(time.RFC3339); got != "2026-11-20T16:00:00Z" {
		t.Fatalf("Start = %s", got)
	}
	if got := d.End().UTC().Format("2006-01-02T15:04:05.000Z"); got != "2026-11-21T15:59:59.999Z" {
		t.Fatalf("End = %s", got)
	}
}

func TestAddDaysCrossesMonthAndYear(t *testing.T) {
	if got := MustParse("2026-12-31").AddDays(1); got != "2027-01-01" {
		t.Fatalf("got %s", got)
	}
	if got := MustParse("2028-03-01").AddDays(-1); got != "2028-02-29" {
		t.Fatalf("闰年: got %s", got)
	}
	if got := MustParse("2026-10-23").DaysUntil("2026-11-21"); got != 29 {
		t.Fatalf("DaysUntil = %d", got)
	}
}

func TestParseRejectsBadDates(t *testing.T) {
	for _, s := range []string{"", "2026-2-1", "2026-02-30", "20260201", "2026-13-01", "2026-11-21T00:00"} {
		if _, err := Parse(s); err == nil {
			t.Fatalf("Parse(%q) 应该失败", s)
		}
	}
}

func TestRange(t *testing.T) {
	days := Range("2026-10-30", "2026-11-02")
	want := []Day{"2026-10-30", "2026-10-31", "2026-11-01", "2026-11-02"}
	if len(days) != len(want) {
		t.Fatalf("len = %d", len(days))
	}
	for i := range want {
		if days[i] != want[i] {
			t.Fatalf("days[%d] = %s", i, days[i])
		}
	}
	if got := Range("2026-11-02", "2026-11-01"); len(got) != 0 {
		t.Fatalf("倒序区间应为空, got %v", got)
	}
}
