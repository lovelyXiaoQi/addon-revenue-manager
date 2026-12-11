package main

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
)

// 作品与提审的只读核实（--works）：用假网易跑第十节"审核轮次的线索"——自动挑作品、指定作品、请求数到上限、参数检查。
// 作品名、意见原文、地址、模组码、关联的作品 ID 都带 SECRET（不能进报告）。

const (
	worksA = "4689900000000000001" // 手机版，reject，带 repeat_apply_review_time
	worksB = "4689900000000000002" // 手机版，online（不挑）
	worksC = "4689900000000000003" // 手机版，accept，update_time 是秒数
	worksD = "4689900000000000004" // 电脑版，reject，同步出来的（relate_item_id 指向 A），详情又包了一层 item
	worksE = "4689900000000000005" // 电脑版，reviewing，详情取不到
)

func newWorksRun(t *testing.T) *testRun {
	tr := newTestRun(t)
	tr.write(t, cookieFileName, "NTES_SESS=SESS-SECRET-1; S_INFO=INFO-SECRET-1")
	tr.fake.itemLists = map[string]string{
		"/items/categories/pe/": `{"status":"ok","data":{"count":3,"item":[` +
			`{"item_id":"` + worksA + `","item_name":"作品SECRET甲","status":"reject","item_real_status":99,` +
			`"apply_review_time":"2026-12-07T02:00:00.123456+00:00","repeat_apply_review_time":"2026-12-10T02:00:00.123456+00:00",` +
			`"update_time":"2026-12-07T03:00:00+00:00","create_time":"2026-10-01 10:00:00","online_time":"2026-11-01T00:00:00+00:00",` +
			`"first_online_time":null,"queue_position":0,"urgent_status":0,"item_version":"0.5","normal_number":"MODCODE-SECRET-1","relate_item_id":""},` +
			`{"item_id":"` + worksB + `","item_name":"作品SECRET乙","status":"online","item_version":"1.2"},` +
			`{"item_id":"` + worksC + `","item_name":"作品SECRET丙","status":"accept","apply_review_time":"2026-12-01T00:00:00+00:00","update_time":1765000000}]}}`,
		"/items/categories/comp/": `{"status":"ok","data":{"count":2,"item":[` +
			`{"item_id":"` + worksD + `","item_name":"作品SECRET甲电脑版","status":"reject","sync_pc_flag":true,"relate_item_id":"` + worksA + `"},` +
			`{"item_id":"` + worksE + `","item_name":"作品SECRET戊","status":"reviewing","queue_position":12}]}}`,
	}
	details := map[string]string{
		"/items/categories/pe/" + worksA: `{"status":"ok","data":{"item_id":"` + worksA + `","item_name":"作品SECRET甲","status":"reject",` +
			`"apply_review_time":"2026-12-07T02:00:00.123456+00:00","update_time":"2026-12-07T04:00:00+00:00","author_info":"<p>作者SECRET</p>",` +
			`"res":[{"res_url":"res_url","cdn_url":"https://x19.gph.netease.com/SECRETPATH/a.zip"}],` +
			`"change_log":[{"create_time":"2026-11-01 10:00:00","content":"更新说明SECRET一"},{"create_time":"2026-12-07 10:00:00","content":"更新说明SECRET二"}]}}`,
		"/items/categories/pe/" + worksA + "/feedback": `{"status":"ok","data":[` +
			`{"feedback":"意见SECRET一","rich_feedback":"<p>意见SECRET一</p>","op_time":"2026-12-07T05:00:00.5+00:00","pack_error_code":0},` +
			`{"feedback":"意见SECRET旧","rich_feedback":"","op_time":"2026-11-20T05:00:00+00:00","pack_error_code":0}]}`,
		"/items/categories/pe/" + worksC:                 `{"status":"ok","data":{"item_id":"` + worksC + `","status":"accept","change_log":null}}`,
		"/items/categories/pe/" + worksC + "/feedback":   `{"status":"ok","data":{"feedback":"","op_time":"2026-12-02T00:00:00+00:00","rich_feedback":""}}`,
		"/items/categories/comp/" + worksD:               `{"status":"ok","data":{"item":{"item_id":"` + worksD + `","status":"reject","repeat_apply_review_time":"2026-12-10T02:00:00+00:00"}}}`,
		"/items/categories/comp/" + worksD + "/feedback": `{"status":"ok","data":null}`,
		"/items/categories/comp/" + worksE:               `{"status":"error","msg":"作品不存在SECRET"}`,
	}
	tr.fake.custom = func(path string, _ url.Values) (string, bool) {
		body, ok := details[path]
		return body, ok
	}
	return tr
}

func (tr *testRun) worksReport(t *testing.T) string {
	t.Helper()
	list, _ := filepath.Glob(filepath.Join(tr.dir, "neprobe-works-*.txt"))
	if len(list) != 1 {
		t.Fatalf("报告：%v\n%s", list, tr.stderr.String())
	}
	data, err := os.ReadFile(list[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// wantClean：报告里没有原文，请求全是 GET。
func (tr *testRun) wantClean(t *testing.T, text string) {
	t.Helper()
	for _, bad := range []string{"SECRET", "x19.gph", worksA, worksD, "res_url"} {
		if strings.Contains(text, bad) {
			t.Errorf("报告里不该有 %q", bad)
		}
	}
	if !strings.Contains(text, "报告里一处也没有出现。") {
		t.Errorf("脱敏复查应该什么都没找到：\n%s", text)
	}
	for i, m := range tr.fake.methods {
		if m != "GET" {
			t.Errorf("只发 GET：%s %s", m, tr.fake.paths[i])
		}
	}
}

func TestWorksReviewRounds(t *testing.T) {
	tr := newWorksRun(t)
	if code := tr.run(t, "--works", "--works-only"); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.worksReport(t)
	cUpdate := time.Unix(1765000000, 0).In(bjtime.Zone).Format("2006-01-02 15:04:05")
	for _, want := range []string{
		"网易开发者平台协议探测报告（作品与提审的只读核实）",
		"这次只做第十节（--works-only）",
		"手机版的作品列表：3 件。",
		"电脑版的作品列表：2 件。",
		"十、审核轮次的线索",
		"  没指定作品：挑列表里 reject、reviewing、preparing、accept 的（按这个先后，同一种手机版在前），最多 6 件；符合的一共 4 件，这次查 4 件。",
		"  1. 手机版 作品 4689…0001\n    列表那一行：\n      status：\"reject\"（审核未通过）\n      item_real_status：99\n" +
			"      apply_review_time：\"2026-12-07T02:00:00.123456+00:00\"（北京时间 2026-12-07 10:00:00）\n" +
			"      repeat_apply_review_time：\"2026-12-10T02:00:00.123456+00:00\"（北京时间 2026-12-10 10:00:00）\n" +
			"      update_time：\"2026-12-07T03:00:00+00:00\"（北京时间 2026-12-07 11:00:00）\n" +
			"      create_time：\"2026-10-01 10:00:00\"（不带时区）\n" +
			"      online_time：\"2026-11-01T00:00:00+00:00\"（北京时间 2026-11-01 08:00:00）\n" +
			"      first_online_time：null\n      queue_position：0\n      urgent_status：0\n      item_version：\"0.5\"\n      没有这个字段的：first_accept_time\n",
		"    详情（同名字段和列表对照）：\n" +
			"      update_time：\"2026-12-07T04:00:00+00:00\"（北京时间 2026-12-07 12:00:00）——和列表不一样\n" +
			"      和列表一样的：status、apply_review_time\n" +
			"      列表里有、详情里没有的：item_real_status、repeat_apply_review_time、create_time、online_time、first_online_time、queue_position、urgent_status、item_version\n" +
			"      两边都没有的：first_accept_time\n",
		"      change_log：2 条；元素的键：content、create_time；最近 2 条（按里面第一个像时间的键，从新到旧）：\n" +
			"        第 2 条：create_time \"2026-12-07 10:00:00\"（不带时区）\n        第 1 条：create_time \"2026-11-01 10:00:00\"（不带时区）\n",
		"    审核反馈：data 是数组，2 条；每条的键：feedback、op_time、pack_error_code、rich_feedback。\n" +
			"      第 1 条：op_time \"2026-12-07T05:00:00.5+00:00\"（北京时间 2026-12-07 13:00:00）；pack_error_code 0；feedback 9 字；rich_feedback 16 字\n" +
			"      第 2 条：op_time \"2026-11-20T05:00:00+00:00\"（北京时间 2026-11-20 13:00:00）；pack_error_code 0；feedback 9 字；rich_feedback 0 字\n" +
			"      按 op_time 最新的是第 1 条。\n",
		"  2. 电脑版 作品 4689…0004",
		"    详情（data 里又包了一层 item；同名字段和列表对照）：",
		"      repeat_apply_review_time：\"2026-12-10T02:00:00+00:00\"（北京时间 2026-12-10 10:00:00）（列表里没有这个字段）",
		"    审核反馈：data 是 null，0 条。",
		"  3. 电脑版 作品 4689…0005",
		"    详情没拿到：网易返回错误（HTTP 200，status=error）。",
		"    审核反馈：data 是一个对象，1 条；每条的键：feedback、op_time、rich_feedback。\n      第 1 条：op_time 空串；feedback 0 字；rich_feedback 0 字\n" +
			"      op_time 都认不出，看不出哪条最新。",
		"  4. 手机版 作品 4689…0003",
		"      update_time：1765000000（按秒算是北京时间 " + cUpdate + "）",
		"      change_log：null",
		"  指纹（每件一行：段 作品 | status | apply_review_time | repeat_apply_review_time | update_time | 反馈条数 | 最新 op_time；",
		"    手机版 4689…0001 | reject | 2026-12-07T02:00:00.123456+00:00 | 2026-12-10T02:00:00.123456+00:00 | 2026-12-07T03:00:00+00:00 | 2 | 2026-12-07T05:00:00.5+00:00\n" +
			"    电脑版 4689…0004 | reject | - | - | - | 0 | -\n" +
			"    电脑版 4689…0005 | reviewing | - | - | - | 1 | -\n" +
			"    手机版 4689…0003 | accept | 2026-12-01T00:00:00+00:00 | - | 1765000000 | 1 | 2026-12-02T00:00:00+00:00\n",
		"请求：一共 10 个，全是 GET（相邻两个至少隔 1 秒）。",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺：\n%s\n----- 报告 -----\n%s", want, text)
		}
	}
	tr.wantClean(t, text)
	if n := len(tr.fake.paths); n != 10 {
		t.Errorf("请求数 %d：%v", n, tr.fake.paths)
	}
}

// 指定作品：--works 后面隔着空格跟作品 ID；列表里没有的不查。请求数 = 2 + 每件 2 个。
func TestWorksGivenItems(t *testing.T) {
	tr := newWorksRun(t)
	if code := tr.run(t, "--works", worksA+","+"4689900000000000099,"+worksA, "--works-only"); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.worksReport(t)
	for _, want := range []string{
		"  查的是指定的 2 件作品（两个段的列表里作品 ID 是它的都查）。",
		"  两个段拿到的列表里都没有、没查的：4689…0099。",
		"  1. 手机版 作品 4689…0001",
		"请求：一共 4 个，全是 GET",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺：%s\n%s", want, text)
		}
	}
	if strings.Contains(text, "2. ") {
		t.Errorf("只该查一件：\n%s", text)
	}
	tr.wantClean(t, text)
}

// 请求数到上限：停下，写明后面几件没查；已经查了的照样有指纹。
func TestWorksRequestBudget(t *testing.T) {
	tr := newWorksRun(t)
	if code := tr.run(t, "--works", "--works-only", "--max-requests", "5"); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.worksReport(t)
	for _, want := range []string{
		"    审核反馈没拿到：请求数到了上限（5 个，可以用 --max-requests 放大）。",
		"  请求数到了上限（5 个，可以用 --max-requests 放大），后面 2 件没查。",
		"    电脑版 4689…0004 | reject | - | - | - | 取不到 | 取不到",
		"请求：一共 5 个",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺：%s\n%s", want, text)
		}
	}
	if n := len(tr.fake.paths); n != 5 {
		t.Errorf("请求数 %d", n)
	}
	tr.wantClean(t, text)
}

// 列表里没有可挑的作品：这一节没查，不发详情、反馈的请求。
func TestWorksNothingToPick(t *testing.T) {
	tr := newWorksRun(t)
	tr.fake.itemLists = map[string]string{
		"/items/categories/pe/":   `{"status":"ok","data":{"count":1,"item":[{"item_id":"` + worksB + `","item_name":"作品SECRET乙","status":"online"}]}}`,
		"/items/categories/comp/": `{"status":"ok","data":{"count":0,"item":null}}`,
	}
	if code := tr.run(t, "--works", "--works-only"); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.worksReport(t)
	if !strings.Contains(text, "列表里没有 reject、reviewing、preparing、accept 的作品，这一节没查。") || strings.Contains(text, "指纹") ||
		len(tr.fake.paths) != 2 {
		t.Errorf("%v\n%s", tr.fake.paths, text)
	}
}

func TestWorksFlags(t *testing.T) {
	for _, args := range [][]string{
		{"--works-only"},
		{"--works", "--dup-orders", worksA},
		{"--works", "--item", worksA},
		{"--works", "--days", "10"},
		{"--works=12a"},
		{"--works", strings.Repeat(worksA+",", 10) + worksB},
	} {
		tr := newWorksRun(t)
		if code := tr.run(t, args...); code != exitUsage {
			t.Errorf("%v：退出码 %d", args, code)
		}
		if len(tr.fake.paths) != 0 {
			t.Errorf("%v：参数不对不该发请求", args)
		}
	}
	if got := joinWorksArg([]string{"--works", "1,2", "--works-only", "-works", "--x"}); strings.Join(got, " ") != "--works=1,2 --works-only -works --x" {
		t.Errorf("%q", got)
	}
}
