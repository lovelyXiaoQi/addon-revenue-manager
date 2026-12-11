package client

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// b121：查流水的日期参数——不给是最近 7 天（到今天，北京日期）、--days N、--from / --to；跨度上限 366 天、先后、写法在本地就报。
func TestFlowRange(t *testing.T) {
	now := time.Date(2026, 12, 9, 17, 30, 0, 0, time.UTC) // 北京时间 12-10 01:30：今天是 12-10
	for name, c := range map[string]struct {
		from, to string
		days     int
		wantFrom string
		wantTo   string
		err      string
	}{
		"默认 7 天":       {"", "", 0, "2026-12-04", "2026-12-10", ""},
		"--days 1":     {"", "", 1, "2026-12-10", "2026-12-10", ""},
		"--days 30":    {"", "", 30, "2026-11-11", "2026-12-10", ""},
		"--days 366":   {"", "", 366, "2025-12-10", "2026-12-10", ""},
		"--days 367":   {"", "", 367, "", "", "最多查 366 天"},
		"给了日期":         {"2026-11-01", "2026-11-30", 0, "2026-11-01", "2026-11-30", ""},
		"跨 366 天":      {"2025-12-01", "2026-12-01", 0, "2025-12-01", "2026-12-01", ""},
		"跨 367 天":      {"2025-12-01", "2026-12-02", 0, "", "", "不能超过 366 天"},
		"先后反了":         {"2026-12-02", "2026-12-01", 0, "", "", "不能晚于"},
		"只给一头":         {"2026-12-01", "", 0, "", "", "要一起给"},
		"写法不对":         {"2026/12/01", "2026-12-02", 0, "", "", "YYYY-MM-DD"},
		"--days 和日期混着": {"2026-12-01", "2026-12-02", 3, "", "", "只能给一种"},
		"--days 负数":    {"", "", -1, "", "", "正数"},
	} {
		from, to, err := FlowRange(c.from, c.to, c.days, now)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s：应报 %q，得 %v", name, c.err, err)
			}
			continue
		}
		if err != nil || from != c.wantFrom || to != c.wantTo {
			t.Errorf("%s：%s～%s %v", name, from, to, err)
		}
	}
	// b124：上限可以更小（MCP 的 flow_daily 是 92 天）；超了的错误认得出是跨度（ErrFlowSpan），别的错误不是。
	if from, _, err := FlowRangeWithin("2026-09-10", "2026-12-10", 0, 92, now); err != nil || from != "2026-09-10" {
		t.Fatalf("92 天：%v", err)
	}
	for _, err := range []error{
		func() error { _, _, err := FlowRangeWithin("2026-09-09", "2026-12-10", 0, 92, now); return err }(),
		func() error { _, _, err := FlowRangeWithin("", "", 93, 92, now); return err }(),
		func() error { _, _, err := FlowRange("", "", 367, now); return err }(),
	} {
		if !errors.Is(err, ErrFlowSpan) {
			t.Fatalf("跨度超了：%v", err)
		}
	}
	if _, _, err := FlowRangeWithin("2026-12-02", "2026-12-01", 0, 92, now); err == nil || errors.Is(err, ErrFlowSpan) {
		t.Fatalf("先后反了不是跨度：%v", err)
	}
	if ScopeLabel("income.read") != "查询流水（income.read）" || ScopeLabel("x.y") != "x.y" {
		t.Fatal("范围的展示名")
	}
}
