package statements

import (
	"errors"
	"slices"
	"testing"
	"time"

	"arris/internal/bjtime"
)

// bjAt 是北京时间 day 的 hour:minute。
func bjAt(day string, hour, minute int) time.Time {
	return bjtime.MustParse(day).Start().Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
}

func TestHuntMonth(t *testing.T) {
	for _, c := range []struct {
		at   time.Time
		want string
	}{
		{bjAt("2026-12-09", 23, 59), ""},
		{bjAt("2026-12-10", 0, 0), "2026-11"},
		{bjAt("2026-12-15", 23, 59), "2026-11"},
		{bjAt("2026-12-16", 0, 0), ""},
		{bjAt("2027-01-10", 0, 0), "2026-12"}, // 跨年
		{bjAt("2027-03-12", 8, 0), "2027-02"},
	} {
		if got := huntMonth(c.at); got != c.want {
			t.Errorf("%v：%q，应为 %q", c.at, got, c.want)
		}
	}
}

// 每月 10 日 0 点起、上个月的结算单还没出现的"账号 × 平台"每一轮（一分钟）都读；9 日照 6 小时；某个"账号 × 平台"读到上个月的
// 之后只有它回到 6 小时；读到时通知一次且只一次；没有变化的读不记审计；15 日之后回落。
func TestHuntPreviousMonth(t *testing.T) {
	e := newEnv(t)
	e.now = bjAt("2026-12-09", 21, 0)
	e.serve("pe", stmt("aa10", "2026-10", 100))
	e.serve("pc", stmt("bb10", "2026-10", 200))
	if err := e.refresh(1); err != nil { // 底数
		t.Fatal(err)
	}
	e.takeCalls()
	// 9 日：照 6 小时。
	e.now = bjAt("2026-12-09", 23, 59)
	if e.due(1) {
		t.Fatal("9 日不加快")
	}
	// 10 日 0 点起：两个平台每一轮都读。
	e.now = bjAt("2026-12-10", 0, 0)
	for minute := 0; minute < 3; minute++ {
		if !e.due(1) {
			t.Fatalf("10 日 %d 分应到期", minute)
		}
		if err := e.refresh(1); err != nil {
			t.Fatal(err)
		}
		if c := e.takeCalls(); len(c) != 2 {
			t.Fatalf("两个平台都读：%+v", c)
		}
		e.now = e.now.Add(20 * time.Second)
		if e.due(1) {
			t.Fatal("同一分钟里不读两次")
		}
		e.now = e.now.Add(40 * time.Second)
	}
	if len(e.events) != 0 || len(e.audits) != 0 {
		t.Fatalf("没有变化的读不通知、不记审计：%+v %+v", e.events, e.audits)
	}
	// 手机版出了 11 月的：通知一次，之后只有电脑版每分钟读，手机版回到 6 小时。
	e.serve("pe", stmt("aa10", "2026-10", 100), stmt("aa11", "2026-11", 300))
	if err := e.refresh(1); err != nil {
		t.Fatal(err)
	}
	if len(e.events) != 1 || e.events[0].Month != "2026-11" || e.events[0].Platform != "pe" {
		t.Fatalf("%+v", e.events)
	}
	e.takeCalls()
	for i := 0; i < 5; i++ {
		e.now = e.now.Add(time.Minute)
		if err := e.refresh(1); err != nil {
			t.Fatal(err)
		}
		if c := e.takeCalls(); !slices.Equal(c, []call{{1, "pc", false}}) {
			t.Fatalf("只读电脑版：%+v", c)
		}
	}
	if len(e.events) != 1 {
		t.Fatalf("只通知一次：%+v", e.events)
	}
	// 16 日 0 点起回落：电脑版到 6 小时才读。
	e.now = bjAt("2026-12-16", 0, 0)
	if err := e.refresh(1); err != nil { // 15 日最后一次的读之后过了很久：照 6 小时也到期
		t.Fatal(err)
	}
	e.takeCalls()
	e.now = e.now.Add(MaxAge - time.Minute)
	if e.due(1) {
		t.Fatal("16 日之后回到 6 小时")
	}
}

// 跨年：1 月 10 日等 12 月的。
func TestHuntAcrossYear(t *testing.T) {
	e := newEnv(t)
	e.now = bjAt("2027-01-09", 21, 0)
	e.serve("pe", stmt("aa11", "2026-11", 100))
	e.serve("pc", stmt("bb11", "2026-11", 100), stmt("bb12", "2026-12", 100))
	if err := e.refresh(1); err != nil {
		t.Fatal(err)
	}
	e.takeCalls()
	e.now = bjAt("2027-01-10", 0, 1)
	if err := e.refresh(1); err != nil {
		t.Fatal(err)
	}
	if c := e.takeCalls(); !slices.Equal(c, []call{{1, "pe", false}}) {
		t.Fatalf("只有还没出 12 月的手机版加快：%+v", c)
	}
}

// 等的时候读失败照常退避（10 分钟、20 分钟……），不每分钟撞；一张结算单都没出过的"账号 × 平台"不加快。
func TestHuntKeepsBackoffAndSkipsPlatformsWithoutStatements(t *testing.T) {
	e := newEnv(t)
	e.now = bjAt("2026-12-09", 21, 0)
	e.serve("pe", stmt("aa10", "2026-10", 100))
	// 电脑版一张都没有
	if err := e.refresh(1); err != nil {
		t.Fatal(err)
	}
	e.takeCalls()
	e.now = bjAt("2026-12-10", 0, 0)
	e.fail("pe", errors.New("网易开发者平台请求失败（HTTP 502）"))
	if err := e.refresh(1); err == nil {
		t.Fatal("应失败")
	}
	if c := e.takeCalls(); !slices.Equal(c, []call{{1, "pe", false}}) {
		t.Fatalf("一张都没有的电脑版不加快：%+v", c)
	}
	for _, step := range []struct {
		after time.Duration
		due   bool
	}{{time.Minute, false}, {RetryBase - time.Second, false}, {RetryBase, true}} {
		e.now = bjAt("2026-12-10", 0, 0).Add(step.after)
		if got := e.due(1); got != step.due {
			t.Fatalf("失败后 %v：到期 %v，应为 %v", step.after, got, step.due)
		}
	}
}
