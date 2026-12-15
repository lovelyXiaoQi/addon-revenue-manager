package qqcmd

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"arris/internal/bjtime"
)

// Kind 是指令的种类。取值是对外约定（Result.Command，调用方记账、写审计用），不能改。
type Kind string

const (
	KindToday   Kind = "today"   // 今日流水
	KindPeriod  Kind = "period"  // 本期流水
	KindFlow    Kind = "flow"    // 流水 [时间] [按天]（第二版）
	KindAccount Kind = "account" // 账号流水 <网易账号> [时间] [按天]
	KindItem    Kind = "item"    // 组件流水 <组件> [时间] [按天]
	KindRank    Kind = "rank"    // 排行 [时间] [前N] [按单数]（第二版）
	KindWorks   Kind = "works"   // 作品状态 [组件 | 状态词]（第二版）
	KindPending Kind = "pending" // 待处理事项
	KindSync    Kind = "sync"    // 拉取状态
	KindHelp    Kind = "help"    // 帮助
	KindBind    Kind = "bind"    // 绑定 <码>
)

// 排行的排法（Command.By）。
const (
	RankByNet    = ""       // 按净钻石（默认）
	RankByOrders = "orders" // 按订单数
)

// 排行默认前几名、最多前几名。
const (
	DefaultTop = 5
	MaxTop     = 10
)

// Command 是类型化的指令。字典解析（Parse）和识别器（Recognizer）给出的都是它，之后走同一条校验（check）和执行路径。
type Command struct {
	Kind Kind
	// Component 是组件流水、作品状态要看的组件：名字、平台内部的组件编号（可以带 #）或 19 位作品 ID，连续的空白已合成一个空格。
	Component string
	Account   string // 账号流水：平台里的网易账号名或 #编号，仅在本地匹配
	Span      Span   // 各类流水空 = 今天，排行空 = 本期（没有本期时本月）
	Daily     bool   // 各类流水：按天列出（最多 MaxDailyDays 天）
	Top       int    // 排行：前几名；0 = DefaultTop
	By        string // 排行：RankByNet、RankByOrders
	Status    string // 作品状态：问的那一种状态（网易状态原文，见 worksLabels）；空 = 问总体或问组件
	Code      string // 绑定码（半角数字）
}

// Status 是字典解析的结果：认出来了、认出来了但参数不对、不认识。
type Status int

const (
	Unknown    Status = iota // 不是字典里的指令（可以交给 Recognizer）
	Recognized               // 认出来了，参数也对
	BadArgs                  // 认出来了，参数不对：回 Problem，不交给 Recognizer
)

// Parsed 是 Parse 的结果。
type Parsed struct {
	Status  Status
	Command Command // Recognized：完整的指令；BadArgs：只有 Kind
	Problem string  // BadArgs：回给发问人的短句
}

// 参数不对时回的短句：写明该怎么发（见 reply.go 开头；第二版的时间、排行的几句在 reply.go）。
const (
	ProblemNoAccount     = "缺少网易账号，发「账号流水 账号名」或「账号流水 #编号」"
	ProblemLongAccount   = "账号名过长（最多 32 个字），可以改发「账号流水 #编号」"
	ProblemNoComponent   = "缺少组件，发「组件流水 组件名」或「组件流水 #编号」"
	ProblemLongComponent = "组件名过长（最多 64 个字），可以改发「组件流水 #编号」"
	ProblemExtraArgs     = "参数过多，指令后面多了内容；发「帮助」看能用的指令"
	ProblemQuote         = "引号不成对，名称两边的引号要配对"
	ProblemNoCode        = "缺少绑定码。" + BindSteps
	ProblemBadCode       = "绑定码是 8 位数字，发「绑定 12345678」这样的一句；码在平台网页「设置 · 工具」的「QQ 绑定」里生成"
)

// 解析的上限。
const (
	maxTextRunes      = 500 // 正文再长就不当指令看（群里贴进来的长段文字）
	maxComponentRunes = 64  // 组件名
	maxSpanTokens     = 6   // 组件流水、账号流水末尾最多几个词拼成时间（"最近 7 天"、"12-01 到 12-10"）
)

// words 是固定字典：去掉开头的 / 之后的第一个词（英文不分大小写）。只读。
var words = map[string]Kind{
	"今日流水": KindToday, "今天流水": KindToday, "当天流水": KindToday, "today": KindToday,
	"本期流水": KindPeriod, "period": KindPeriod,
	"流水": KindFlow, "flow": KindFlow,
	"账号流水": KindAccount, "account": KindAccount,
	"组件流水": KindItem, "item": KindItem,
	"排行": KindRank, "排行榜": KindRank, "rank": KindRank,
	"作品状态": KindWorks, "works": KindWorks,
	"待处理事项": KindPending, "待处理": KindPending, "todo": KindPending,
	"拉取状态": KindSync, "sync": KindSync,
	"帮助": KindHelp, "help": KindHelp,
	"绑定": KindBind, "bind": KindBind,
}

// glued 是可以和第一个参数连着写的中文指令词（"组件流水雨后""绑定12345678"）。别的新词不连写：连写的"流水怎么样"更像一句
// 话，要留给识别器。
var glued = []struct {
	word string
	kind Kind
}{{"组件流水", KindItem}, {"账号流水", KindAccount}, {"绑定", KindBind}}

// quotes 是引号：开引号 → 可以收尾的引号。组件名用它保留空格。单引号不算（英文名里的撇号）。
var quotes = map[rune]string{'"': `"`, '＂': "＂", '“': "”“", '「': "」", '『': "』"}

// invisible 是正文里要先去掉的零宽字符（复制粘贴时常带上，肉眼看不出）。
const invisible = "\u200b\u200c\u200d\u2060\ufeff"

// token 是一个词；quoted 表示它是用引号括起来的（不当时间词、参数词，不和别的词拼起来）。
type token struct {
	text   string
	quoted bool
}

// 参数词（不分大小写）：按天、前 N、按单数。
var (
	dailyWords = map[string]bool{"按天": true, "每天": true, "逐日": true, "每日": true, "daily": true}
	byWords    = map[string]string{"按单数": RankByOrders, "按订单": RankByOrders, "按订单数": RankByOrders, "按单量": RankByOrders,
		"按钻石": RankByNet, "按净钻石": RankByNet}
	topRe = regexp.MustCompile(`^(?:前|top)([0-9]{1,3}|[一二两三四五六七八九十]+)(?:名|个)?$`)
)

// options 是从参数里挑出来的参数词。
type options struct {
	daily, top, by bool // 写了没有
	topN           int
	byValue        string
}

// takeOptions 从 args 里挑出参数词（引号里的不算），返回剩下的。前 N 的 N 读不懂或超过 MaxTop 时 problem 不为空。
func takeOptions(args []token) (options, []token, string) {
	var o options
	var rest []token
	for _, a := range args {
		low := strings.ToLower(foldSpanText(a.text))
		by, isBy := byWords[low]
		switch {
		case a.quoted:
			rest = append(rest, a)
		case dailyWords[low]:
			o.daily = true
		case isBy:
			o.by, o.byValue = true, by
		case topRe.MatchString(low):
			n, ok := number(topRe.FindStringSubmatch(low)[1])
			if !ok || n < 1 || n > MaxTop {
				return o, nil, ProblemTop
			}
			o.top, o.topN = true, n
		default:
			rest = append(rest, a)
		}
	}
	return o, rest, ""
}

// Parse 按固定字典解析一条 @ 消息的正文：去掉零宽字符、首尾空白、最多一个开头的 /（全角的 ／ 也算），按空白（含全角空格）
// 分词，组件名可以用引号括起来保留空格。时间的写法见 ParseSpanText（today 是北京日期的今天，没写年份的日期按它补）。
// 不认识的是 Unknown；认出来了但参数不对的是 BadArgs，带一句 Problem。
func Parse(text string, today bjtime.Day) Parsed {
	text = strings.Map(func(r rune) rune {
		if strings.ContainsRune(invisible, r) {
			return -1
		}
		return r
	}, text)
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > maxTextRunes {
		return Parsed{Status: Unknown}
	}
	if rest, ok := strings.CutPrefix(text, "/"); ok {
		text = rest
	} else if rest, ok := strings.CutPrefix(text, "／"); ok {
		text = rest
	}
	if text == "" {
		// 只 @ 了机器人、什么都没写：当作帮助。
		return Parsed{Status: Recognized, Command: Command{Kind: KindHelp}}
	}
	toks, balanced := tokenize(text)
	if len(toks) == 0 || toks[0].quoted {
		return Parsed{Status: Unknown}
	}
	kind, ok := words[strings.ToLower(toks[0].text)]
	args := toks[1:]
	if !ok {
		for _, g := range glued {
			if rest, cut := strings.CutPrefix(toks[0].text, g.word); cut && rest != "" {
				kind, ok = g.kind, true
				args = append([]token{{text: rest}}, args...)
				break
			}
		}
	}
	if !ok {
		return Parsed{Status: Unknown}
	}
	bad := func(problem string) Parsed {
		return Parsed{Status: BadArgs, Command: Command{Kind: kind}, Problem: problem}
	}
	if !balanced && kind != KindHelp {
		return bad(ProblemQuote)
	}
	var cmd Command
	switch kind {
	case KindHelp:
		return Parsed{Status: Recognized, Command: Command{Kind: KindHelp}} // 帮助不看参数
	case KindBind:
		switch {
		case len(args) == 0:
			return bad(ProblemNoCode)
		case len(args) > 1:
			return bad(ProblemBadCode)
		}
		code, ok := normalizeCode(args[0].text)
		if !ok {
			return bad(ProblemBadCode)
		}
		return Parsed{Status: Recognized, Command: Command{Kind: KindBind, Code: code}}
	case KindFlow, KindRank:
		o, rest, problem := takeOptions(args)
		switch {
		case problem != "":
			return bad(problem)
		case kind == KindFlow && (o.top || o.by), kind == KindRank && o.daily:
			return bad(ProblemExtraArgs)
		}
		cmd = Command{Kind: kind, Daily: o.daily, Top: o.topN, By: o.byValue}
		if len(rest) > 0 {
			parts := make([]string, 0, len(rest))
			for _, a := range rest {
				if a.quoted {
					return bad(ProblemExtraArgs)
				}
				parts = append(parts, a.text)
			}
			sp, problem := ParseSpanText(strings.Join(parts, ""), today)
			if problem != "" {
				return bad(problem)
			}
			cmd.Span = sp
		}
	case KindItem, KindAccount:
		o, rest, problem := takeOptions(args)
		switch {
		case problem != "":
			return bad(problem)
		case o.top || o.by:
			return bad(ProblemExtraArgs)
		case len(rest) == 0:
			if kind == KindAccount {
				return bad(ProblemNoAccount)
			}
			return bad(ProblemNoComponent)
		}
		nameToks, sp, problem := splitSpan(rest, today)
		if problem != "" {
			return bad(problem)
		}
		name, problem := joinName(nameToks)
		if problem != "" {
			return bad(problem)
		}
		cmd = Command{Kind: kind, Span: sp, Daily: o.daily}
		if kind == KindAccount {
			cmd.Account = name
		} else {
			cmd.Component = name
		}
	case KindWorks:
		if len(args) > 0 {
			if len(args) == 1 && !args[0].quoted {
				if st, ok := worksStatusWord(args[0].text); ok {
					cmd = Command{Kind: KindWorks, Status: st}
					break
				}
			}
			name, problem := joinName(args)
			if problem != "" {
				return bad(problem)
			}
			cmd = Command{Kind: KindWorks, Component: name}
		} else {
			cmd = Command{Kind: KindWorks}
		}
	default: // 今日流水、本期流水、待处理事项、拉取状态：没有参数
		if len(args) > 0 {
			return bad(ProblemExtraArgs)
		}
		cmd = Command{Kind: kind}
	}
	cmd, problem := check(cmd)
	if problem != "" {
		return bad(problem)
	}
	return Parsed{Status: Recognized, Command: cmd}
}

// splitSpan 把组件流水、账号流水的参数拆成名称和末尾的时间：末尾最多 maxSpanTokens 个没加引号的词拼起来是时间写法的，取最长的那一段
// （"月光 工坊 本期" → 月光 工坊 + 本期；"雨后 最近 7 天" → 雨后 + 最近7天）。至少留一个词当组件名（"组件流水 本期" 是叫
// "本期"的组件）。末尾像时间、但天数超过上限之类的，回那一句。
func splitSpan(args []token, today bjtime.Day) ([]token, Span, string) {
	for k := min(len(args)-1, maxSpanTokens); k >= 1; k-- {
		tail := args[len(args)-k:]
		parts := make([]string, 0, k)
		quoted := false
		for _, a := range tail {
			quoted = quoted || a.quoted
			parts = append(parts, a.text)
		}
		if quoted {
			continue
		}
		sp, problem := ParseSpanText(strings.Join(parts, ""), today)
		switch problem {
		case "":
			return args[:len(args)-k], sp, ""
		case ProblemBadSpan:
			continue
		default:
			return nil, "", problem
		}
	}
	return args, "", ""
}

// joinName 把名称的词拼起来：只有一个词时就是它；没加引号、带空格的名字拼回去（匹配时空白都合成一个空格）；加了引号的只能有一个。
func joinName(args []token) (string, string) {
	if len(args) == 1 {
		return args[0].text, ""
	}
	parts := make([]string, 0, len(args))
	for _, a := range args {
		if a.quoted {
			return "", ProblemExtraArgs
		}
		parts = append(parts, a.text)
	}
	return strings.Join(parts, " "), ""
}

// check 校验一条指令的参数并规整（字典和识别器给的都过它）；不对时返回一句 Problem。用不到的参数丢掉。
func check(c Command) (Command, string) {
	switch c.Kind {
	case KindToday, KindPeriod, KindPending, KindSync, KindHelp:
		return Command{Kind: c.Kind}, ""
	case KindFlow, KindAccount, KindItem:
		sp, ok := CheckSpan(string(c.Span))
		if !ok {
			return c, ProblemBadSpan
		}
		if sp == "" {
			sp = SpanToday
		}
		out := Command{Kind: c.Kind, Span: sp, Daily: c.Daily}
		switch c.Kind {
		case KindAccount:
			out.Account = normalizeName(c.Account)
			if out.Account == "" {
				return c, ProblemNoAccount
			}
			if utf8.RuneCountInString(out.Account) > maxNameRunes {
				return c, ProblemLongAccount
			}
		case KindItem:
			name, problem := checkName(c.Component)
			if problem != "" {
				return c, problem
			}
			out.Component = name
		}
		return out, ""
	case KindRank:
		sp, ok := CheckSpan(string(c.Span))
		switch {
		case !ok:
			return c, ProblemBadSpan
		case c.Top < 0 || c.Top > MaxTop:
			return c, ProblemTop
		case c.By != RankByNet && c.By != RankByOrders:
			return c, ProblemExtraArgs
		}
		return Command{Kind: KindRank, Span: sp, Top: c.Top, By: c.By}, ""
	case KindWorks:
		switch {
		case c.Component != "" && c.Status != "":
			return c, ProblemExtraArgs
		case c.Status != "":
			if _, ok := worksLabels[c.Status]; !ok {
				return c, ProblemExtraArgs
			}
			return Command{Kind: KindWorks, Status: c.Status}, ""
		case c.Component != "":
			name, problem := checkName(c.Component)
			if problem != "" {
				return c, problem
			}
			return Command{Kind: KindWorks, Component: name}, ""
		}
		return Command{Kind: KindWorks}, ""
	case KindBind:
		return Command{Kind: KindBind, Code: c.Code}, ""
	}
	return c, ProblemExtraArgs
}

// Valid 是给识别器（和抽测命令）用的 check。绑定码和网易账号名只由本地字典处理。
func Valid(c Command) (Command, bool) {
	if c.Kind == KindBind || c.Kind == KindAccount {
		return Command{}, false
	}
	out, problem := check(c)
	return out, problem == ""
}

// checkName 规整组件名：空白合一、去零宽字符；空的、过长的回一句。
func checkName(s string) (string, string) {
	name := normalizeName(s)
	switch {
	case name == "":
		return "", ProblemNoComponent
	case utf8.RuneCountInString(name) > maxComponentRunes:
		return "", ProblemLongComponent
	}
	return name, ""
}

// tokenize 按空白分词；引号括起来的是一个词（引号本身也起分隔作用）。引号没收尾时第二个返回值为假。
func tokenize(s string) ([]token, bool) {
	var out []token
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, token{text: cur.String()})
			cur.Reset()
		}
	}
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		closers, isQuote := quotes[r]
		switch {
		case unicode.IsSpace(r):
			flush()
		case isQuote:
			flush()
			j := i + 1
			for j < len(runes) && !strings.ContainsRune(closers, runes[j]) {
				j++
			}
			if j == len(runes) {
				return out, false
			}
			out = append(out, token{text: string(runes[i+1 : j]), quoted: true})
			i = j
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out, true
}

// normalizeName 把名字里连续的空白（含全角空格）合成一个半角空格，去掉首尾空白和零宽字符。比较组件名时两边都过它。
func normalizeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if strings.ContainsRune(invisible, r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// normalizeCode 把绑定码换成半角数字（全角数字照收），不是 CodeDigits 位数字时第二个返回值为假。
func normalizeCode(s string) (string, bool) {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r >= '０' && r <= '９':
			b.WriteRune('0' + (r - '０'))
		default:
			return "", false
		}
	}
	if b.Len() != CodeDigits {
		return "", false
	}
	return b.String(), true
}
