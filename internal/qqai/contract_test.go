package qqai

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode"

	"arris/internal/bjtime"
	"arris/internal/qqcmd"
)

// 第二版契约：模型的正文严格校验——一个 JSON 对象；键只能是 intent、range、item、top、by、status、daily（区分大小写、不重复、
// 不多），intent 必须有；用不到的键不写或写 null；类型和取值都对；每种 intent 只能带它用得到的键；不从 Markdown、前后的解释里抠。
// 拒收时给出原因代号（只给抽测看）。range 在这一步只查是不超过 24 个字符的字符串，认不认得由 command 按今天判断。
func TestParseReplyV2(t *testing.T) {
	good := map[string]wire{
		`{"intent":"flow"}`:                             {Intent: "flow"},
		` {"intent":"flow","range":"last_week"}` + "\n": {Intent: "flow", Range: "last_week"},
		`{"intent":"flow","range":null,"item":null,"top":null,"by":null,"status":null,"daily":null}`: {Intent: "flow"},
		`{"range":"2026-11","intent":"item","item":2}`:                                               {Intent: "item", Item: 2, Range: "2026-11"},
		`{"intent":"item","item":1,"range":"last_days:7","daily":true}`:                              {Intent: "item", Item: 1, Range: "last_days:7", Daily: true},
		`{"intent":"item","item":1,"range":"2026-11-01~2026-11-30","daily":false}`:                   {Intent: "item", Item: 1, Range: "2026-11-01~2026-11-30"},
		`{"intent":"flow","range":"12月1日到10日"}`:                                                      {Intent: "flow", Range: "12月1日到10日"},
		`{"intent":"flow","range":"tomorrow"}`:                                                       {Intent: "flow", Range: "tomorrow"}, // 认不认得交给 command
		`{"intent":"rank","range":"period","top":3,"by":"orders"}`:                                   {Intent: "rank", Range: "period", Top: 3, By: "orders"},
		`{"intent":"rank","top":10,"by":"net"}`:                                                      {Intent: "rank", Top: 10, By: "net"},
		`{"intent":"works","item":2}`:                                                                {Intent: "works", Item: 2},
		`{"intent":"works","status":"reviewing"}`:                                                    {Intent: "works", Status: "reviewing"},
		`{"intent":"works"}`:             {Intent: "works"},
		`{"intent":"pending"}`:           {Intent: "pending"},
		`{"intent":"sync","range":null}`: {Intent: "sync"},
		`{"intent":"help"}`:              {Intent: "help"},
		`{"intent":"none"}`:              {Intent: "none"},
	}
	for content, want := range good {
		if got, reason := parseReply(content); reason != "" || got != want {
			t.Errorf("%s：%+v %q", content, got, reason)
		}
	}
	for content, want := range map[string]string{
		``:                                    rejectBadJSON,
		`null`:                                rejectBadJSON,
		`[]`:                                  rejectBadJSON,
		`"flow"`:                              rejectBadJSON,
		`flow`:                                rejectBadJSON,
		`{}`:                                  rejectBadIntent,
		`{"range":"today"}`:                   rejectBadIntent, // 没有 intent
		`{"intent":null}`:                     rejectBadIntent, // intent 是 null
		`{"intent":"flow","why":"x"}`:         rejectExtraKey,  // 未知的键
		`{"intent":"flow","why":null}`:        rejectExtraKey,  //
		`{"intent":"flow","intent":"rank"}`:   rejectBadJSON,   // 重复的键
		`{"Intent":"flow"}`:                   rejectExtraKey,  // 大小写
		`{"intent":"FLOW"}`:                   rejectBadIntent, // 枚举
		`{"intent":"today"}`:                  rejectBadIntent, // 第一版的取值
		`{"intent":"bind"}`:                   rejectBadIntent, // 绑定不在枚举里
		`{"intent":{"x":1}}`:                  rejectBadIntent, // 对象
		`{"intent":"flow","range":""}`:        rejectBadRange,  //
		`{"intent":"flow","range":"  "}`:      rejectBadRange,  //
		`{"intent":"flow","range":7}`:         rejectBadRange,  // 类型不对
		`{"intent":"flow","range":["today"]}`: rejectBadRange,  //
		`{"intent":"flow","range":"` + strings.Repeat("前", maxRangeRunes+1) + `"}`: rejectBadRange, // 太长
		`{"intent":"flow","item":1}`:                                rejectExtraKey,  // flow 不带组件
		`{"intent":"flow","top":3}`:                                 rejectExtraKey,  // flow 不带前几名
		`{"intent":"item","range":"today"}`:                         rejectBadItem,   // item 要组件
		`{"intent":"item","item":"1"}`:                              rejectBadItem,   // 序号是字符串
		`{"intent":"item","item":"C1"}`:                             rejectBadItem,   // 捏造的槽
		`{"intent":"item","item":1.0}`:                              rejectBadItem,   // 小数
		`{"intent":"item","item":1e0}`:                              rejectBadItem,   // 指数
		`{"intent":"item","item":-1}`:                               rejectBadItem,   // 负数
		`{"intent":"item","item":01}`:                               rejectBadItem,   // 前导零
		`{"intent":"item","item":0}`:                                rejectBadItem,   // 零
		`{"intent":"item","item":[1]}`:                              rejectBadItem,   // 数组
		`{"intent":"item","item":1,"daily":"true"}`:                 rejectBadDaily,  // daily 不是布尔
		`{"intent":"item","item":1,"status":"reject"}`:              rejectExtraKey,  // item 不带状态
		`{"intent":"rank","top":11}`:                                rejectBadTop,    // 越界
		`{"intent":"rank","top":0}`:                                 rejectBadTop,    //
		`{"intent":"rank","top":"3"}`:                               rejectBadTop,    //
		`{"intent":"rank","by":"refunds"}`:                          rejectBadBy,     // 排法
		`{"intent":"rank","daily":true}`:                            rejectExtraKey,  // 排行不按天
		`{"intent":"works","item":1,"status":"reject"}`:             rejectExtraKey,  // 两样都带
		`{"intent":"works","status":"Reviewing"}`:                   rejectBadStatus, // 状态大小写
		`{"intent":"works","range":"today"}`:                        rejectExtraKey,  // 作品状态不带时间
		`{"intent":"pending","range":"today"}`:                      rejectExtraKey,  // 用不到的键带了值
		`{"intent":"none","item":1}`:                                rejectExtraKey,  //
		`{"intent":"flow"}{"intent":"rank"}`:                        rejectBadJSON,   // 两个对象
		`{"intent":"flow"} 好的`:                                      rejectBadJSON,   // 后面有解释
		"```json\n{\"intent\":\"flow\"}\n```":                       rejectBadJSON,   // Markdown
		`好的：{"intent":"flow"}`:                                      rejectBadJSON,   // 前面有解释
		"\ufeff" + `{"intent":"flow"}`:                              rejectBadJSON,   // BOM
		`{"intent":"flow"` + strings.Repeat(" ", 1100) + `}`:        rejectBadJSON,   // 太长
		`{"intent":"flow","range":"last_week","range":"last_week"}`: rejectBadJSON,   // 重复的键（值相同也不行）
	} {
		if got, reason := parseReply(content); reason != want {
			t.Errorf("%q：%+v %q，want %q", content, got, reason, want)
		}
	}
}

// 回答变成指令：range 按今天变成 token；序号要在这次发出去的清单里；none 不执行；过指令层的校验（状态不认识的不算）。
// 没认出来时给出原因代号。
func TestWireToCommand(t *testing.T) {
	names := []string{"风铃小径", "雨后"}
	today := bjtime.Day("2026-12-11")
	for w, want := range map[wire]qqcmd.Command{
		{Intent: "flow"}: {Kind: qqcmd.KindFlow, Span: qqcmd.SpanToday},
		{Intent: "flow", Range: "last_week", Daily: true}: {Kind: qqcmd.KindFlow, Span: qqcmd.SpanLastWeek, Daily: true},
		{Intent: "item", Item: 2, Range: "period"}:        {Kind: qqcmd.KindItem, Component: "雨后", Span: qqcmd.SpanPeriod},
		{Intent: "item", Item: 2, Range: "前天"}:            {Kind: qqcmd.KindItem, Component: "雨后", Span: "2026-12-09"},
		{Intent: "rank", Top: 3, By: "orders"}:            {Kind: qqcmd.KindRank, Top: 3, By: qqcmd.RankByOrders},
		{Intent: "rank", Range: "上上周", By: "net"}:         {Kind: qqcmd.KindRank, Span: "2026-11-23~2026-11-29"},
		{Intent: "works", Item: 1}:                        {Kind: qqcmd.KindWorks, Component: "风铃小径"},
		{Intent: "works", Status: "reject"}:               {Kind: qqcmd.KindWorks, Status: "reject"},
		{Intent: "pending"}:                               {Kind: qqcmd.KindPending},
		{Intent: "sync"}:                                  {Kind: qqcmd.KindSync},
		{Intent: "help"}:                                  {Kind: qqcmd.KindHelp},
	} {
		if got, reason := w.command(names, today); reason != "" || got != want {
			t.Errorf("%+v：%+v %q，want %+v", w, got, reason, want)
		}
	}
	for w, want := range map[wire]string{
		{Intent: "none"}:                       rejectNone,
		{Intent: "item", Item: 3}:              rejectBadItem,
		{Intent: "works", Item: 3}:             rejectBadItem,
		{Intent: "works", Status: "lost"}:      rejectBadStatus,
		{Intent: "flow", Range: "tomorrow"}:    rejectBadRange,
		{Intent: "item", Item: 1, Range: "明天"}: rejectBadRange,
	} {
		if c, reason := w.command(names, today); reason != want {
			t.Errorf("%+v：%+v %q，want %q", w, c, reason, want)
		}
	}
}

// range 宽容一点、只认得准的：token 照用；last_N_days、last_days_N；字典认得的中文说法和日期写法（没写年份的同字典的补年
// 规则；末尾的"的"去掉）。起点在将来、跨度超过 366 天的区间照样给 token（执行时同字典回那一句），终点在将来的执行时截到今天；
// 超过 366 天的"最近 N 天"、写反的、早于 2000 年的、别的写法：认不得。
func TestSpanOf(t *testing.T) {
	today := bjtime.Day("2026-12-11") // 周五
	for r, want := range map[string]qqcmd.Span{
		"today": qqcmd.SpanToday, "last_days:30": "last_days:30", "2026-11": "2026-11", "2026-12-01~2026-12-10": "2026-12-01~2026-12-10",
		"last_30_days": "last_days:30", "last_days_30": "last_days:30", "LAST_7_DAYS": "last_days:7", "last_366_days": "last_days:366",
		"今天": qqcmd.SpanToday, "本期": qqcmd.SpanPeriod, "上上周": "2026-11-23~2026-11-29", "上上个月": "2026-10",
		"前天": "2026-12-09", "大前天": "2026-12-08", "最近30天": "last_days:30", "近两周": "", "过去一百天": "last_days:100",
		"11月": "2026-11", "11月的": "2026-11", "12月": "2026-12", "2025年12月": "2025-12",
		"12月1日到10日": "2026-12-01~2026-12-10", "12月1号到10号": "2026-12-01~2026-12-10", "1号到10号": "2026-12-01~2026-12-10",
		"12-01~12-10": "2026-12-01~2026-12-10", " 12-01 ~ 12-10 ": "2026-12-01~2026-12-10", "12-01到12-10": "2026-12-01~2026-12-10",
		"2026-12-01到2026-12-10": "2026-12-01~2026-12-10", "2026-11-05至11-20": "2026-11-05~2026-11-20", "12月3号到今天": "2026-12-03~2026-12-11",
		"12-05": "2026-12-05", "12-20": "2025-12-20", "3号": "2026-12-03", "20号": "2026-11-20",
		// 终点在将来：照样给 token，执行时截到今天；跨度超过 366 天的同样给，执行时回"时间最长 366 天"。
		"12月1日到12月31日": "2026-12-01~2026-12-31", "2025-01-01到2026-12-10": "2025-01-01~2026-12-10",
		// 认不得。
		"tomorrow": "", "明天": "", "下周": "", "最近400天": "", "last_400_days": "", "last_0_days": "", "last_days_007": "",
		"12-10~12-01": "", "12月10日到1日": "", "1999-12-01": "", "0000-01-01": "", "1999年12月": "", "上周到这周": "", "最近": "",
		"2026-13": "", "2月30日": "",
	} {
		got, ok := spanOf(r, today)
		if got != want || ok != (want != "") {
			t.Errorf("%q：%q %v，want %q", r, got, ok, want)
		}
	}
}

// prev 写成模型那边的样子：组件换成这次清单里的序号，不在清单里就去掉；今日流水、本期流水写成流水加 today、period。
func TestToWire(t *testing.T) {
	names := []string{"风铃小径", "雨后"}
	for c, want := range map[qqcmd.Command]wire{
		{Kind: qqcmd.KindToday}:  {Intent: "flow", Range: "today"},
		{Kind: qqcmd.KindPeriod}: {Intent: "flow", Range: "period"},
		{Kind: qqcmd.KindItem, Component: "雨后", Span: qqcmd.SpanLastWeek}:    {Intent: "item", Item: 2, Range: "last_week"},
		{Kind: qqcmd.KindItem, Component: "看不到的", Span: qqcmd.SpanLastWeek}:  {Intent: "item", Range: "last_week"},
		{Kind: qqcmd.KindRank, Span: qqcmd.SpanPeriod, Top: 3, By: "orders"}: {Intent: "rank", Range: "period", Top: 3, By: "orders"},
		{Kind: qqcmd.KindWorks, Component: "风铃小径"}:                           {Intent: "works", Item: 1},
		{Kind: qqcmd.KindPending}: {Intent: "pending"},
	} {
		if got := toWire(c, names); got == nil || *got != want {
			t.Errorf("%+v：%+v，want %+v", c, got, want)
		}
	}
	if toWire(qqcmd.Command{Kind: qqcmd.KindHelp}, names) != nil {
		t.Fatal("帮助不发")
	}
}

// estimateTokens 是一段 JSON 的 token 数的保守估计：连续的 ASCII 字母、数字各按每 3 个字符一个 token（不足 3 个也算一个），
// 标点和空白每个字符一个 token，非 ASCII 的字符（range 里的中文）每个字符一个 token。实际的分词器（DeepSeek 等）把常见的英文词、
// JSON 标点组合、常用汉字和词并成更少的 token，所以实际只会更少。
func estimateTokens(s string) int {
	n, run := 0, 0
	kind := func(r rune) int {
		switch {
		case r > unicode.MaxASCII:
			return 0
		case unicode.IsLetter(r) || r == '_':
			return 1
		case unicode.IsDigit(r):
			return 2
		}
		return 0
	}
	prev := -1
	flush := func() {
		n += (run + 2) / 3
		run = 0
	}
	for _, r := range s {
		k := kind(r)
		if k == 0 {
			if run > 0 {
				flush()
			}
			n++
			prev = -1
			continue
		}
		if k != prev && run > 0 {
			flush()
		}
		run++
		prev = k
	}
	if run > 0 {
		flush()
	}
	return n
}

// 最长的合法回答要远在输出上限（真机配的 96 个 token）以内。照提示"用不到的不写"，最长的是带区间、四位序号、按天的组件流水和
// 带区间、前十、按订单数的排行；range 现在可以是原话里的时间说法（中文），最长 maxRangeRunes 个字符。就算模型把七个键都写上
// （用不到的写 null）、range 写满 24 个汉字，按很保守的算法（标点、汉字一个字符算一个 token）也在 96 以内。
func TestLongestReplyFitsTheBudget(t *testing.T) {
	check := func(list []string, limit int) {
		t.Helper()
		for _, s := range list {
			if _, reason := parseReply(s); reason != "" {
				t.Fatalf("%s 应合法：%s", s, reason)
			}
			n := estimateTokens(s)
			if n > limit {
				t.Errorf("%s 估计 %d 个 token，超过 %d", s, n, limit)
			}
			t.Logf("%d 字节、保守估计 %d 个 token：%s", len(s), n, s)
		}
	}
	full := strings.Repeat("前", maxRangeRunes) // 写满 range 的最坏情形（解析不了，但先要读得完）
	check([]string{
		`{"intent":"item","range":"2026-11-01~2026-11-30","item":9999,"daily":true}`,
		`{"intent":"rank","range":"2026-11-01~2026-11-30","top":10,"by":"orders"}`,
		`{"intent":"works","status":"self_test_prepare"}`,
		`{"intent":"item","range":"12月1日到10日","item":9999,"daily":true}`,
		`{"intent":"rank","range":"上上周","top":10,"by":"orders"}`,
	}, 48)
	check([]string{
		`{"intent":"item","range":"2026年11月01日到2026年11月30日","item":9999,"daily":true}`,
		`{"intent":"rank","range":"2026年11月01日到2026年11月30日","top":10,"by":"orders"}`,
		`{"intent":"item","range":"` + full + `","item":9999,"daily":true}`,
	}, 64)
	check([]string{
		`{"intent":"item","range":"2026-11-01~2026-11-30","item":9999,"top":null,"by":null,"status":null,"daily":true}`,
		`{"intent":"rank","range":"2026-11-01~2026-11-30","item":null,"top":10,"by":"orders","status":null,"daily":null}`,
		`{"intent":"item","range":"2026年11月01日到2026年11月30日","item":9999,"top":null,"by":null,"status":null,"daily":true}`,
		`{"intent":"rank","range":"` + full + `","item":null,"top":10,"by":"orders","status":null,"daily":null}`,
		`{"intent":"item","range":"` + full + `","item":9999,"top":null,"by":null,"status":null,"daily":true}`,
	}, 96)
}

// 发出去的 user 消息：今天、星期、原话、清单、上一条（没有时不带 prev 这个键）；不带别的。
func TestUserMessage(t *testing.T) {
	r := defaults()
	r.model = testMod
	in := qqcmd.RecognizeInput{Text: "那上周呢", Components: []string{"风铃小径", "雨后"}, Today: bjtime.Day("2026-12-11"),
		Prev: &qqcmd.Command{Kind: qqcmd.KindItem, Component: "雨后", Span: qqcmd.SpanToday}}
	body, _, err := buildRequest(r, in, pickNames(in.Components))
	if err != nil {
		t.Fatal(err)
	}
	var req struct{ Messages []chatMessage }
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatal(err)
	}
	want := `{"today":"2026-12-11","weekday":"周五","text":"那上周呢","components":[{"n":1,"name":"风铃小径"},{"n":2,"name":"雨后"}],` +
		`"prev":{"intent":"item","range":"today","item":2}}`
	if req.Messages[1].Content != want {
		t.Fatalf("%s\nwant %s", req.Messages[1].Content, want)
	}
	in.Prev = nil
	body, _, _ = buildRequest(r, in, pickNames(in.Components))
	_ = json.Unmarshal(body, &req)
	if strings.Contains(req.Messages[1].Content, "prev") {
		t.Fatalf("没有上一条时不带 prev：%s", req.Messages[1].Content)
	}
	for d, w := range map[bjtime.Day]string{"2026-12-07": "周一", "2026-12-13": "周日", "2026-12-12": "周六"} {
		if weekdayOf(d) != w {
			t.Errorf("%s：%s", d, weekdayOf(d))
		}
	}
}
