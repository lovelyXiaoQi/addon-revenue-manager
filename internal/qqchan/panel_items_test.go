package qqchan

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"arris/internal/bjtime"
	"arris/internal/qqbot"
	"arris/internal/qqcmd"
)

// parseLikeGroup 是群里只发 text 时字典的解析结果。qqcmd.Parse 的参数变了只改这一行。
func parseLikeGroup(text string) qqcmd.Parsed { return qqcmd.Parse(text, bjtime.Of(time.Now())) }

// panelNeedsArgs 是面板上只写了指令词、必须接参数的项：单独发出去是"缺参数"（BadArgs），说明里写接什么。别的项点了就是一句完整
// 的指令，字典要完整认得（Recognized）。加这一类的项时在这里加一行。
var panelNeedsArgs = map[string]bool{"账号流水": true, "组件流水": true, "绑定": true}

// panelWidth 是面板的字数，按最保守的算：非 ASCII 一律算 2。
func panelWidth(s string) int {
	n := 0
	for _, r := range s {
		if r < utf8.RuneSelf {
			n++
		} else {
			n += 2
		}
	}
	return n
}

// 面板内容逐项核对：字典认得（能直接发的完整认得，必须接参数的单独发是"缺参数"）；不带开头的 /、首尾没有空白；字数在上限内；
// 不超过 20 项、名字不重复；发给腾讯的就是这张表。
func TestPanelItemsMatchCommands(t *testing.T) {
	const maxName, maxDesc = 14, 30 // 官方：name 14 个字符，desc 30 个
	if panelVersion < 1 {
		t.Fatalf("panelVersion = %d", panelVersion)
	}
	if n := len(panelItems); n == 0 || n > qqbot.MaxPanelItems {
		t.Fatalf("面板项 %d 项，应为 1–%d", n, qqbot.MaxPanelItems)
	}
	seen := map[string]bool{}
	for i, it := range panelItems {
		t.Logf("%-6s 名字 %2d/%d  说明 %2d/%d  %s", it.Name, panelWidth(it.Name), maxName, panelWidth(it.Desc), maxDesc, it.Desc)
		if seen[it.Name] {
			t.Errorf("第 %d 项重名：%q", i+1, it.Name)
		}
		seen[it.Name] = true
		if it.Name != strings.TrimSpace(it.Name) || strings.HasPrefix(it.Name, "/") || strings.HasPrefix(it.Name, "／") {
			t.Errorf("第 %d 项 %q：不带开头的 /、首尾不留空白", i+1, it.Name)
		}
		if w := panelWidth(it.Name); w == 0 || w > maxName {
			t.Errorf("第 %d 项 %q：名字 %d 个字符（非 ASCII 算 2），上限 %d", i+1, it.Name, w, maxName)
		}
		if w := panelWidth(it.Desc); w == 0 || w > maxDesc {
			t.Errorf("第 %d 项 %q：说明 %q %d 个字符（非 ASCII 算 2），上限 %d", i+1, it.Name, it.Desc, w, maxDesc)
		}
		want := qqcmd.Recognized
		if panelNeedsArgs[it.Name] {
			want = qqcmd.BadArgs
		}
		if p := parseLikeGroup(it.Name); p.Status != want {
			t.Errorf("第 %d 项 %q：字典的解析是 %+v，应为 %d（0 不认识、1 认得、2 缺参数）", i+1, it.Name, p, want)
		}
	}
	for name := range panelNeedsArgs {
		if !seen[name] {
			t.Errorf("panelNeedsArgs 里的 %q 不在面板上", name)
		}
	}
	if panelRemark == "" || len(panelRemark) > 255 {
		t.Fatalf("备注 %q", panelRemark)
	}
	content := panelContent()
	if content.Remark != panelRemark || len(content.Items) != len(panelItems) {
		t.Fatalf("%+v", content)
	}
	for i, it := range content.Items {
		if it.Type != qqbot.PanelItemCommand || it.OnlyAdmin || it.Name != panelItems[i].Name || it.Desc != panelItems[i].Desc {
			t.Errorf("第 %d 项：%+v", i+1, it)
		}
	}
	// PanelItems 是副本：改它不影响这张表
	items := PanelItems()
	items[0].Name = "改了"
	if panelItems[0].Name == "改了" {
		t.Fatal("PanelItems 应返回副本")
	}
}

// 字数的算法：ASCII 算 1，别的（汉字、全角标点）算 2。
func TestPanelWidth(t *testing.T) {
	for s, want := range map[string]int{"": 0, "abc": 3, "今日流水": 8, "绑定 8 位": 9, "＃": 2, "最近7天": 7} {
		if got := panelWidth(s); got != want {
			t.Errorf("%q：%d，应为 %d", s, got, want)
		}
	}
}
