package qqai

// r28 评审（b141 / 89ca743）复现用的失败测试。放进 internal/qqai/ 跑：
//   CGO_ENABLED=0 go test ./internal/qqai/ -run TestR28 -count=1

import "testing"

// R28-2：本地先拦放过的几类（规则是第一版就有的，b141 只改了注释和"清单"）。
func TestR28ScreenBypasses(t *testing.T) {
	for _, s := range []string{
		// 中文数字的钱：规则只认"块钱"，不认单独的"块"；大写数字不认。
		"上个月赚了一百块吗", "两千块够不够", "这期分了三百块", "壹佰元",
		// 手机号：两个空格、斜杠、逗号、下划线分隔，中文数字、数学粗体数字、阿拉伯-印度数字、圈数字写的。
		"我手机 138  1234  5678", "138/1234/5678", "138，1234，5678", "138_1234_5678", "一三八一二三四五六七八",
		"𝟏𝟑𝟖𝟏𝟐𝟑𝟒𝟓𝟔𝟕𝟖", "١٣٨١٢٣٤٥٦٧٨", "①③⑧①②③④⑤⑥⑦⑧",
		// 8 位绑定码中间夹空格：要 9 位以上才算。
		"码 2026 1101", "20 26 11 01",
	} {
		if _, rule := screen(s); rule == "" {
			t.Errorf("%q 应本地先拦", s)
		}
	}
	// 不该拦的照旧放过。
	for _, s := range []string{"2026-11-01", "11-01", "11月1日", "最近30天", "前3", "12-01~12-10", "2025-12-01到2026-01-10", "这期前10名"} {
		if _, rule := screen(s); rule != "" {
			t.Errorf("%q 不该拦（%s）", s, rule)
		}
	}
}

// b143：拦下的规则名对得上；另几种写法（全角数字夹全角空格、天城文数字、带圈的大写、中文数字夹空格、大写的圆）也拦；
// 「~」「到」「至」不算分隔符，日期区间、斜杠和点写的日期照旧放过。
func TestR28ScreenRules(t *testing.T) {
	for s, want := range map[string]string{
		"上个月赚了一百块吗":       "amount",
		"壹佰元":             "amount",
		"贰仟圆够不够":          "amount",
		"138  1234  5678": "digits",
		"１３８\u3000１２３４\u3000５６７８": "digits",
		"१३८१२३४५६७८":             "digits",
		"❶❸❽❶❷❸❹❺❻❼❽":             "digits",
		"一三八 一二三四 五六七八":           "digits",
		"码 2026 1101":             "digits",
		"码 2026,1101":             "digits",
		"138.1234.5678":           "digits",
		"\xbd\xf1\xcc\xec":        "encoding",
	} {
		if _, rule := screen(s); rule != want {
			t.Errorf("%q：%q，want %q", s, rule, want)
		}
	}
	for _, s := range []string{"2026-11-01~2026-11-30", "2026-11-01 ~ 2026-11-30", "2026/11/01", "2026.11.01", "2026-11-01至2026-11-30",
		"11-01到11-15", "2025年12月", "最近 366 天", "上周前3", "12-01 12-10", "这期第一名"} {
		if clean, rule := screen(s); rule != "" || clean != s {
			t.Errorf("%q 不该拦：%q %q", s, clean, rule)
		}
	}
}

// R28-4：screen 的 encoding 一条永远不会命中：strings.Map 先把不合法的 UTF-8 字节换成了 U+FFFD。
func TestR28ScreenEncodingRuleReachable(t *testing.T) {
	if _, rule := screen("\xbd\xf1\xcc\xec"); rule != "encoding" {
		t.Errorf("GBK 的「今天」：rule = %q，want encoding", rule)
	}
}
