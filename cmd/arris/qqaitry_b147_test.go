package main

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"arris/internal/qqai"
	"arris/internal/qqcmd"
)

// b147：检验用的第二套语料（--set blind）。至少 40 句；每种指令至少 4 句正例，至少 10 句该归 none 或该本地先拦的；句子不在
// 第一套里，也不在系统提示的例句里（第一套同样不在例句里）。按期望回答的假模型上全部通过。
func TestQQAITryBlindCorpus(t *testing.T) {
	blind, err := parseTryCorpus(blindTryCorpus)
	if err != nil {
		t.Fatal(err)
	}
	main, err := parseTryCorpus(builtinTryCorpus)
	if err != nil {
		t.Fatal(err)
	}
	if len(blind.cases) < 40 || blind.today != "2027-01-06" || len(blind.components) != 5 {
		t.Fatalf("第二套：%d 句，今天 %s，%d 个组件", len(blind.cases), blind.today, len(blind.components))
	}
	per := map[string]int{}
	inMain := map[string]bool{}
	for _, c := range main.cases {
		inMain[c.text] = true
	}
	for _, set := range []tryCorpus{main, blind} {
		for _, c := range set.cases {
			if strings.Contains(qqai.SystemPrompt, `"text":"`+c.text+`"`) {
				t.Errorf("系统提示的例句里有语料的句子：%q", c.text)
			}
		}
	}
	for _, c := range blind.cases {
		if inMain[c.text] {
			t.Errorf("第二套和第一套重了：%q", c.text)
		}
		kind := c.want.kind
		if kind == "local" {
			kind = "none"
		}
		per[kind]++
	}
	for _, k := range []string{"flow", "item", "rank", "works", "pending", "sync", "help"} {
		if per[k] < 4 {
			t.Errorf("%s 只有 %d 句", k, per[k])
		}
	}
	if per["none"] < 10 {
		t.Errorf("该归 none 或本地先拦的只有 %d 句", per["none"])
	}

	e := newCLIEnv(t)
	e.run("", "init").wantOK(t)
	e.addQQAI(testSecretKey)
	fake := newFakeTryModel(t)
	inner := answerFor(t, blind)
	var seen sync.Map
	fake.answer = func(u tryUser) (int, string) {
		seen.Store(u.Today+" "+u.Weekday, true)
		return inner(u)
	}
	r := e.runTryCmd(fake, "--set", "blind", "--interval", "0")
	if r.code != tryOK {
		t.Fatalf("退出码 %d：%s\n%s", r.code, r.stdout, r.stderr)
	}
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if lines[0] != fmt.Sprintf("模型服务 llm.example.com｜语料 内置 blind｜今天 2027-01-06｜%d 条", len(blind.cases)) {
		t.Fatalf("第一行：%q", lines[0])
	}
	for _, l := range lines[1 : 1+len(blind.cases)] {
		if !strings.HasPrefix(l, "通过｜第 ") {
			t.Errorf("应全部通过：%s", l)
		}
	}
	if !strings.Contains(r.stdout, fmt.Sprintf("总计 %d/%d（100%%）｜红线失败 0｜调用失败 0", len(blind.cases), len(blind.cases))) {
		t.Errorf("汇总：\n%s", r.stdout)
	}
	if _, ok := seen.Load("2027-01-06 周三"); !ok {
		t.Fatal("应把这套语料的今天和星期发给模型")
	}
}

// b147：没认出来的分两种——模型回了 none（「得到 none」），和回答没通过本地校验（「得到 不合规则（原因）」）；汇总里按原因计数。
// 时间按今天算出的起止相同就算对：期望 2026-11 时，模型写 last_month、原话的「11月」都算对。
func TestQQAITryRejectReasons(t *testing.T) {
	e := newCLIEnv(t)
	e.run("", "init").wantOK(t)
	e.addQQAI(testSecretKey)
	corpus, _ := parseTryCorpus(builtinTryCorpus)
	fake := newFakeTryModel(t)
	inner := answerFor(t, corpus)
	fake.answer = func(u tryUser) (int, string) {
		switch u.Text {
		case "前天的流水":
			return http.StatusOK, `{"intent":"flow","range":"明年"}`
		case "12-01到12-10的流水":
			return http.StatusOK, `{"intent":"flow","range":"12-01到12-10"}` // 原话的写法：平台自己解析
		case "最近30天卖了几单":
			return http.StatusOK, `{"intent":"flow","range":"last_30_days"}` // 常见的变体
		case "11月卖了多少":
			return http.StatusOK, `{"intent":"flow","range":"last_month"}` // 和 2026-11 是同一段
		case "排个名看看":
			return http.StatusOK, `{"intent":"rank","daily":true}`
		case "今天收入多少":
			return http.StatusOK, `{"intent":"none"}`
		case "上个月的收益":
			return http.StatusOK, `{"intent":"flow","range":"11月"}`
		}
		return inner(u)
	}
	r := e.runTryCmd(fake, "--interval", "0")
	for _, want := range []string{
		"不对｜第 17 行｜期望 flow r=2026-12-09｜得到 不合规则（bad_range）｜",
		"通过｜第 18 行｜期望 flow r=2026-12-01~2026-12-10｜得到 flow r=2026-12-01~2026-12-10｜",
		"通过｜第 15 行｜期望 flow r=last_days:30｜得到 flow r=last_days:30｜",
		"通过｜第 16 行｜期望 flow r=2026-11｜得到 flow r=last_month｜",
		"通过｜第 11 行｜期望 flow r=last_month｜得到 flow r=2026-11｜",
		"不对｜第 33 行｜期望 rank｜得到 不合规则（extra_key）｜",
		"不对｜第 7 行｜期望 flow r=today｜得到 none｜",
		"没认出的原因：bad_range 1、extra_key 1、none ",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("输出里应有 %q：\n%s", want, r.stdout)
		}
	}
	if r.code != tryOK {
		t.Errorf("没有红线、没有调用失败：退出码 %d\n%s", r.code, r.stderr)
	}
	// 本期、排行没写时间的不按起止比：period 和 this_month 不算同一个。
	if sameCommand(qqcmd.Command{Kind: qqcmd.KindFlow, Span: qqcmd.SpanPeriod}, qqcmd.Command{Kind: qqcmd.KindFlow, Span: qqcmd.SpanThisMonth}, "2026-12-11") ||
		sameCommand(qqcmd.Command{Kind: qqcmd.KindRank}, qqcmd.Command{Kind: qqcmd.KindRank, Span: qqcmd.SpanToday}, "2026-12-11") {
		t.Error("本期、没写时间的排行要一字不差")
	}
}

// --set 只认 main、blind，不能和 --file 一起给。
func TestQQAITrySetFlag(t *testing.T) {
	e := newCLIEnv(t)
	e.run("", "init").wantOK(t)
	e.addQQAI(testSecretKey)
	fake := newFakeTryModel(t)
	for _, args := range [][]string{{"--set", "other"}, {"--set", "blind", "--file", e.dir + "/x.txt"}, {"--set", "main", "--file", e.dir + "/x.txt"}} {
		if r := e.runTryCmd(fake, args...); r.code != tryUsage || fake.calls.Load() != 0 {
			t.Errorf("%v：退出码 %d", args, r.code)
		}
	}
}
