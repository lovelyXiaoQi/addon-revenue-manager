package statements

import (
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"arris/internal/netease"
)

// 在等上个月的结算单时，网易列出的张数比上一次多了，但库里没有上个月那一行（解析不了而跳过的、月份写成别的月的）：这个月不再每分钟
// 读，记一行 WARN；跳过的张数照常记在读取情况里。下个月照常再等（记号只管这个月；写成了下个月的那张到时候就算出了）。r25 C1。
func TestHuntStopsWhenListingGrows(t *testing.T) {
	for name, reply := range map[string]func() *netease.StatementList{
		"解析不了": func() *netease.StatementList {
			return &netease.StatementList{Statements: []netease.Statement{stmt("aa10", "2026-10", 100)}, Skipped: 1, Listed: 2, Count: 2}
		},
		"月份不是上个月": func() *netease.StatementList {
			return &netease.StatementList{Statements: []netease.Statement{stmt("aa10", "2026-10", 100), stmt("aa99", "2026-12", 100)},
				Listed: 2, Count: 2}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			var logs strings.Builder
			e.s.Log = slog.New(slog.NewTextHandler(&logs, nil))
			e.now = bjAt("2026-12-09", 21, 0)
			e.serve("pe", stmt("aa10", "2026-10", 100))
			e.serve("pc", stmt("bb11", "2026-11", 100)) // 电脑版上个月的已经有了：不等
			if err := e.refresh(1); err != nil {
				t.Fatal(err)
			}
			e.now = bjAt("2026-12-10", 0, 0)
			if err := e.refresh(1); err != nil { // 在等，没变化
				t.Fatal(err)
			}
			e.takeCalls()
			e.now = e.now.Add(time.Minute)
			e.replies["pe"] = func() (*netease.StatementList, error) { return reply(), nil }
			if err := e.refresh(1); err != nil {
				t.Fatal(err)
			}
			if c := e.takeCalls(); !slices.Equal(c, []call{{1, "pe", false}}) {
				t.Fatalf("%+v", c)
			}
			e.now = e.now.Add(time.Minute)
			if e.due(1) {
				t.Fatal("列出的多了：这个月不再每分钟读")
			}
			if n := strings.Count(logs.String(), "level=WARN"); n != 1 || !strings.Contains(logs.String(), "不再每分钟读") {
				t.Fatalf("WARN 一行：%s", logs.String())
			}
			states, _ := ReadStatesIn(e.ctx, e.conn)
			if name == "解析不了" && (len(states) == 0 || states[0].Platform != "pe" || states[0].Skipped != 1) {
				t.Fatalf("跳过的张数看得到：%+v", states)
			}
			// 6 小时后照平常读；下个月 10 日照常再等（12 月的）。
			e.now = e.now.Add(MaxAge)
			if !e.due(1) {
				t.Fatal("6 小时照常")
			}
			e.replies["pe"] = func() (*netease.StatementList, error) { return reply(), nil }
			e.serve("pc", stmt("bb11", "2026-11", 100), stmt("bb12", "2026-12", 100))
			e.now = bjAt("2027-01-09", 21, 0)
			if err := e.refresh(1); err != nil {
				t.Fatal(err)
			}
			e.takeCalls()
			e.now = bjAt("2027-01-10", 0, 0)
			if err := e.refresh(1); err != nil {
				t.Fatal(err)
			}
			want := []call{{1, "pe", false}}
			if name == "月份不是上个月" {
				want = nil // 那张写成 2026-12 的已经在库里了：1 月等 12 月时它就算出了
			}
			if c := e.takeCalls(); !slices.Equal(c, want) {
				t.Fatalf("1 月等 12 月的：%+v", c)
			}
		})
	}
}

// "以前出过"只看近 3 个月（等 11 月的看 8–10 月）：很久以前出过的不等。
func TestHuntNeedsRecentStatements(t *testing.T) {
	e := newEnv(t)
	e.now = bjAt("2026-12-09", 21, 0)
	e.serve("pe", stmt("aa06", "2026-07", 100)) // 太早
	e.serve("pc", stmt("bb08", "2026-08", 100)) // 近 3 个月里
	if err := e.refresh(1); err != nil {
		t.Fatal(err)
	}
	e.takeCalls()
	e.now = bjAt("2026-12-10", 0, 0)
	if err := e.refresh(1); err != nil {
		t.Fatal(err)
	}
	if c := e.takeCalls(); !slices.Equal(c, []call{{1, "pc", false}}) {
		t.Fatalf("只有近 3 个月出过的等：%+v", c)
	}
}

// 排队的上限：要读的都是在等的那种读时 HuntQueueLimit；有平常的读（6 小时到了、失败后重试、没读过）时 0（照平常）；不用读时 0。
func TestStatementsQueueLimit(t *testing.T) {
	e := newEnv(t)
	limit := func() time.Duration {
		t.Helper()
		d, err := e.s.StatementsQueueLimit(e.ctx, 1, e.now)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	e.now = bjAt("2026-12-09", 21, 0)
	if limit() != 0 {
		t.Fatal("没读过：照平常")
	}
	e.serve("pe", stmt("aa10", "2026-10", 100))
	e.serve("pc", stmt("bb10", "2026-10", 100))
	if err := e.refresh(1); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(time.Hour)
	if limit() != 0 {
		t.Fatal("不用读：0")
	}
	e.now = bjAt("2026-12-10", 0, 0)
	if got := limit(); got != HuntQueueLimit {
		t.Fatalf("只有在等的读：%v", got)
	}
	e.now = bjAt("2026-12-10", 3, 1) // 离上次读成功满 6 小时：平常也到期了
	if limit() != 0 {
		t.Fatal("平常也到期：照平常")
	}
}
