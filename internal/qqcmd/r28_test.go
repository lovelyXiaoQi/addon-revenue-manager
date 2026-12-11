package qqcmd

// r28 评审（b141 / 89ca743）复现用的失败测试。放进 internal/qqcmd/ 跑：
//   CGO_ENABLED=0 go test ./internal/qqcmd/ -run TestR28 -count=1

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"arris/internal/bjtime"
)

// R28-1：没写年份的跨年区间，终点在今天之后时整句认不得（任务书：终点晚于今天 → 截到今天）。
// 1 月 3 日问「12-20~01-05」「12-20到1月5日」，应是 2026-12-20~2027-01-05（执行时截到今天），现在回「时间写法不对」。
func TestR28CrossYearRangeEndAfterToday(t *testing.T) {
	d := bjtime.Day("2027-01-03")
	for _, in := range []string{"12-20~01-05", "12-20到1月5日"} {
		sp, problem := ParseSpanText(in, d)
		if problem != "" || sp != "2026-12-20~2027-01-05" {
			t.Errorf("今天 %s 说 %q：%q %q，want 2026-12-20~2027-01-05", d, in, sp, problem)
		}
	}
	// 写反了的照旧认不得（终点早于起点、挪到下一年又远在将来）。
	if sp, problem := ParseSpanText("12-01~11-01", "2026-12-11"); problem == "" {
		t.Errorf("写反了的应认不得：%q", sp)
	}
	// b143：挪到下一年的终点最多比今天晚 31 天；1 月里写反的同样认不得。
	for in, want := range map[string]Span{"12-20~02-03": "2026-12-20~2027-02-03", "12-20~02-04": "", "12-20~12-10": "", "12-01~11-01": "",
		"12-30~01-02": "2026-12-30~2027-01-02"} {
		sp, problem := ParseSpanText(in, d)
		if sp != want || (want == "") != (problem == ProblemBadSpan) {
			t.Errorf("今天 %s 说 %q：%q %q，want %q", d, in, sp, problem, want)
		}
	}
	// 执行时截到今天，回复里写出算出来的起止。
	fx := newFixture(t)
	w, reply, _, err := fx.svc.spanRange(fx.ctx, "2026-12-20~2027-01-05", d)
	if err != nil || reply != "" || w.from != "2026-12-20" || w.to != d || rangeText(w, d) != "2026-12-20～2027-01-03" {
		t.Errorf("截到今天：%+v %q %v", w, reply, err)
	}
}

// R28-5：组件重名的短选项先于时间、按天的校验：先让人选，选完才告诉他时间不对、按天太长。
func TestR28AmbiguousAfterSpanCheck(t *testing.T) {
	fx := newFixture(t)
	all := fx.bound("all")
	if got := fx.reply(all, "组件流水 雨后 最近30天 按天"); got != ProblemDailyTooLong {
		t.Errorf("按天 30 天：%q，want %q（不该先出重名短选项）", got, ProblemDailyTooLong)
	}
	if got := fx.reply(all, "组件流水 雨后 2027-01"); got != ProblemFutureSpan {
		t.Errorf("将来的月份：%q，want %q", got, ProblemFutureSpan)
	}
	// b143：时间没问题的照旧回短选项，选了照原指令执行；看不到的组件照旧先回 TextNoItem。
	if got := fx.reply(all, "组件流水 雨后 最近7天 按天"); !strings.HasPrefix(got, "重名｜1. #3 雨后／2. #4 雨后") {
		t.Errorf("时间没问题：%q", got)
	}
	if got := fx.reply(all, "1"); !strings.HasPrefix(got, "雨后｜12-02～12-08｜") || strings.Count(got, nl) != 7 {
		t.Errorf("选第 1 个（按天 7 行）：%q", got)
	}
	if got := fx.reply(all, "组件流水 纸船 最近30天 按天"); got != TextNoItem {
		t.Errorf("不存在的组件：%q", got)
	}
}

// R28-6：年份写成 0000 的日期。字典把「0000-01-01」当没写年份、补成今年的 01-01；token 校验放过 0000-01-01（月份的 0000-01 却拒）。
func TestR28YearZero(t *testing.T) {
	if sp, problem := ParseSpanText("0000-01-01", "2026-12-11"); problem == "" {
		t.Errorf("0000-01-01 应认不得，得到 %q", sp)
	}
	if _, ok := CheckSpan("0000-01-01"); ok {
		t.Error("CheckSpan 应拒 0000-01-01（同 0000-01）")
	}
	// b143：早于 2000 年的一律算写法不对，字典和 CheckSpan 同一条；2000 年起照收。
	for _, in := range []string{"1999-12-31", "1999年12月", "1999-12", "0000年1月", "1999-12-01~2000-01-01", "1999/12/31到2000/1/5"} {
		if sp, problem := ParseSpanText(in, "2026-12-11"); problem != ProblemBadSpan {
			t.Errorf("字典 %q：%q %q", in, sp, problem)
		}
	}
	for _, tok := range []string{"1999-12-31", "1999-12", "0000-01", "1999-12-01~2000-01-01", "0001-01-01"} {
		if _, ok := CheckSpan(tok); ok {
			t.Errorf("CheckSpan 应拒 %q", tok)
		}
	}
	for _, tok := range []string{"2000-01-01", "2000-01", "2000-01-01~2000-12-31"} {
		if _, ok := CheckSpan(tok); !ok {
			t.Errorf("CheckSpan 应收 %q", tok)
		}
	}
	if sp, problem := ParseSpanText("2000年1月1日", "2026-12-11"); problem != "" || sp != "2000-01-01" {
		t.Errorf("2000 年：%q %q", sp, problem)
	}
}

// b143：回了重名短选项的那条追问，记下的指令不带用户打的组件名（组件只靠选项里的编号）；回序号照旧选中；交给识别器的上一条
// 不带组件。
func TestR28AmbiguousFollowupKeepsNoName(t *testing.T) {
	fx := newFixture(t)
	r := &fakeRecognizer{ok: false}
	fx.svc.deps.Recognizer = r
	all := fx.bound("all")
	if got := fx.reply(all, "组件流水 雨后 上周"); !strings.HasPrefix(got, "重名｜") {
		t.Fatalf("%q", got)
	}
	e, ok := fx.svc.followups.get(followupKey(all), fx.clock.Now())
	if !ok || e.cmd != (Command{Kind: KindItem, Span: SpanLastWeek}) || e.component != 0 || !slices.Equal(e.choices, []int64{3, 4}) {
		t.Fatalf("记下的：%+v", e)
	}
	fx.reply(all, "那本月呢")
	if p := r.last.Prev; p == nil || *p != (Command{Kind: KindItem, Span: SpanLastWeek}) {
		t.Fatalf("交给识别器的上一条：%+v", p)
	}
	if got := fx.reply(all, "2"); got != "雨后｜11-30～12-06｜未拉取" {
		t.Fatalf("选第 2 个：%q", got)
	}
	if e, _ := fx.svc.followups.get(followupKey(all), fx.clock.Now()); e.cmd.Component != "#4" || e.component != 4 || e.choices != nil {
		t.Fatalf("选中之后记编号：%+v", e)
	}
}

// b143：作品状态按状态列名字时，重名的后面加「#编号」；最后一个名字截短过时，末尾不再多接一个「…」。
func TestR28WorksListNames(t *testing.T) {
	fx := newFixture(t)
	fx.exec(`UPDATE listings SET status = 'reviewing' WHERE id IN (31, 41)`)
	all := fx.bound("all")
	if got := fx.reply(all, "作品状态 审核中"); got != "作品状态 审核中｜2 个｜雨后 #3／雨后 #4" {
		t.Errorf("重名：%q", got)
	}
	for id := 200; id < 211; id++ {
		item := fmt.Sprintf("46%017d", id)
		fx.exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (?, 1, ?, ?, 0, 0)`, id, item,
			fmt.Sprintf("%d", id)+strings.Repeat("长", 40))
		fx.exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at, ever_listed)
			VALUES (?, ?, 1, 'pe', ?, 'reviewing', 0, 0, 0)`, id*10, id, item)
	}
	got := fx.reply(all, "作品状态 审核中")
	if !strings.HasPrefix(got, "作品状态 审核中｜13 个｜雨后 #3／雨后 #4／200长") || !strings.HasSuffix(got, "／207"+strings.Repeat("长", 28)+"…") ||
		strings.Contains(got, "……") {
		t.Errorf("截短：%q", got)
	}
}
