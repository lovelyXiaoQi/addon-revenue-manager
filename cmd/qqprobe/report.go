package main

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"arris/internal/qqbot"
)

// step 是报告里的一步。
type step struct {
	Name       string
	P          string // 对应的实测项（P01…）
	Result     string
	HTTPStatus int
	Code       int64
	Kind       qqbot.Kind
	Detail     string
}

// section 是报告里的一节：标题加若干行（表格或条目）。
type section struct {
	title string
	lines []string
}

// report 是脱敏的报告。能出现的只有：本工具写好的步骤名、结果和说法，HTTP 状态码、业务码、本包的错误类别、
// 本包认识的事件名和字段路径、类型、长度、数量、时长，以及去标识化的代号（人#n、会话#n）。远端的 message、
// 网络错误的原文、不认识的事件名和键名、主机和路径（白名单以外的）都不写。
type report struct {
	mode         string // 空：默认流程；否则写在开头（--proactive-only），没有内容的末尾几节不写
	steps        []*step
	sections     []section
	mismatches   []string
	observations []string
	untested     []string
}

func (r *report) add(s *step) *step {
	r.steps = append(r.steps, s)
	return s
}

func (r *report) mismatch(s string) {
	for _, m := range r.mismatches {
		if m == s {
			return
		}
	}
	r.mismatches = append(r.mismatches, s)
}

// mismatchOnce 同 mismatch（重复的只记一次）。
func (r *report) mismatchOnce(s string) { r.mismatch(s) }

// observe 记一条要结合条件看的观察（不算与假设不符）。
func (r *report) observe(s string) {
	for _, m := range r.observations {
		if m == s {
			return
		}
	}
	r.observations = append(r.observations, s)
}

func (r *report) skip(s string) {
	for _, m := range r.untested {
		if m == s {
			return
		}
	}
	r.untested = append(r.untested, s)
}

func (r *report) section(title string, lines ...string) {
	if len(lines) > 0 {
		r.sections = append(r.sections, section{title, lines})
	}
}

var numerals = []string{"一", "二", "三", "四", "五", "六", "七", "八", "九", "十", "十一", "十二", "十三", "十四", "十五"}

func (r *report) text(now time.Time) string {
	var b strings.Builder
	line := func(s string) { b.WriteString(s + "\n") }
	n := 0
	heading := func(title string) {
		line("")
		line(numerals[min(n, len(numerals)-1)] + "、" + title)
		n++
	}
	line("QQ 机器人协议探测报告")
	line("生成时间：" + now.Format("2006-01-02 15:04:05") + "（北京时间）")
	line("工具版本：" + versionText())
	if r.mode != "" {
		line("模式：" + r.mode)
	}
	line("本报告不含 AppID、AppSecret、调用凭证、群和用户的编号、群名、昵称、消息原文，可以直接发给开发方。")
	heading("结果")
	line("| # | 步骤 | 实测项 | 结果 | HTTP | 错误码 | 类别 |")
	line("|---|---|---|---|---|---|---|")
	for i, s := range r.steps {
		httpText, codeText := "", ""
		if s.HTTPStatus != 0 {
			httpText = fmt.Sprint(s.HTTPStatus)
		}
		if s.Code != 0 {
			codeText = fmt.Sprint(s.Code)
		}
		line(fmt.Sprintf("| %d | %s | %s | %s | %s | %s | %s |", i+1, s.Name, s.P, s.Result, httpText, codeText, s.Kind))
	}
	var details []string
	for i, s := range r.steps {
		if s.Detail != "" {
			details = append(details, fmt.Sprintf("- %d. %s", i+1, s.Detail))
		}
	}
	if len(details) > 0 {
		heading("细节")
		for _, d := range details {
			line(d)
		}
	}
	for _, sec := range r.sections {
		heading(sec.title)
		for _, l := range sec.lines {
			line(l)
		}
	}
	if len(r.observations) > 0 {
		heading("要结合条件看的观察")
		for _, m := range r.observations {
			line("- " + m)
		}
	}
	if r.mode == "" || len(r.mismatches) > 0 {
		heading("与本包现有假设不符的地方")
		if len(r.mismatches) == 0 {
			line("- （没有）")
		}
		for _, m := range r.mismatches {
			line("- " + m)
		}
	}
	if r.mode == "" || len(r.untested) > 0 {
		heading("没测的")
		if len(r.untested) == 0 {
			line("- （没有）")
		}
		for _, m := range r.untested {
			line("- " + m)
		}
	}
	line("")
	return b.String()
}

// scrub 把报告里出现的敏感原文换成 ***（正常是 0 处：报告只写结构）。长的先换，免得短的把长的切碎。
func scrub(text string, secrets []string) (string, int) {
	list := append([]string(nil), secrets...)
	sort.Slice(list, func(i, j int) bool { return len(list[i]) > len(list[j]) })
	n := 0
	for _, s := range list {
		if c := strings.Count(text, s); c > 0 {
			n += c
			text = strings.ReplaceAll(text, s, "***")
		}
	}
	return text, n
}

// ───────────────────────── 去标识化 ─────────────────────────

// labeler 给编号起代号：同一类里相同的值得到相同的代号（群#1、人#2……），报告里只出现代号。
type labeler struct {
	m map[string]map[string]int
}

func (l *labeler) label(kind, v string) string {
	if v == "" {
		return "（缺）"
	}
	if l.m == nil {
		l.m = map[string]map[string]int{}
	}
	if l.m[kind] == nil {
		l.m[kind] = map[string]int{}
	}
	n, ok := l.m[kind][v]
	if !ok {
		n = len(l.m[kind]) + 1
		l.m[kind][v] = n
	}
	return fmt.Sprintf("%s#%d", kind, n)
}

func same(a, b string) string {
	switch {
	case a == "" && b == "":
		return "都缺"
	case a == "" || b == "":
		return "一方缺"
	case a == b:
		return "相同"
	}
	return "不同"
}

func yesNo(v bool) string {
	if v {
		return "是"
	}
	return "否"
}

func ms(d time.Duration) string { return fmt.Sprintf("%d ms", d.Milliseconds()) }

func secs(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d.Round(time.Second).Seconds()))
	}
	return fmt.Sprintf("%d 分钟", int(d.Round(time.Minute).Minutes()))
}
