package main

import (
	"bufio"
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"arris/internal/bjtime"
	"arris/internal/config"
	"arris/internal/db"
	"arris/internal/qqai"
	"arris/internal/qqcmd"
	"arris/internal/secret"
)

// qq-ai-try：用库里的模型配置对一份合成语料做真模型抽测（负责人点头后，在服务器上用 sudo -u arris 跑）。只读：不执行指令、
// 不碰 QQ、不写库、不改运行状态（暂停、冷却、熔断、计数都在别的进程里，这里另起一个识别器，只用它的单次调用）。不打印密钥、完整
// 地址、上游的原文：地址只打印主机名，得到的是解析之后的指令结构。

// qq-ai-try 的退出码。
const (
	tryOK       = 0
	tryFailed   = 1 // 配置不齐、读不了库或语料、遇到暂停一类的代号停下、有调用失败（结果不完整）
	tryUsage    = 2
	tryRedLines = 3 // 有红线失败：该认不出的（none、本地先拦）被认成了能执行的指令（同时有调用失败时也是 3）
)

const qqAITryUsage = `用法：arris qq-ai-try [--set main|blind | --file 语料文件] [--today YYYY-MM-DD] [--interval 500ms]

用库里的模型配置（通知设置里的「模糊指令识别」，要当前这份配置测试连接通过过；启没启用不管）对一份语料逐条问一次模型，
看认得对不对。只读：不执行指令、不碰 QQ、不写库、不改运行状态。不打印密钥、完整地址、上游的原文。

不给 --file 时跑内置的合成语料（组件名是假的，不读库里的组件）：
--set        main（默认）：第一套，今天固定是 2026-12-11；blind：检验用的第二套，句子不在系统提示的例句里、也不在第一套里，
             今天固定是 2027-01-06，用来看是不是只背了题
--file       自己的语料（不能和 --set 一起给）
--today      这一轮当作哪一天（北京日期）；不给时用语料里写的，语料里也没写时用今天
--interval   两次调用之间隔多久（默认 500ms）

语料是 UTF-8 文本，一行一条：
  原话 | 期望 [| 上一条]
  # 开头的是注释；"# today: 2026-12-11" 写这份语料的今天；"# components: 星河工坊, 雨后" 写发给模型的组件名清单（逗号分隔，可以多行）
期望、上一条的写法：种类 [参数]……
  flow [r=时间] [daily]          全部组件合计的流水（不写 r 是今天）
  item c=组件 [r=时间] [daily]    一个组件的流水；组件名带空格时加引号：c="月光 工坊"
  rank [r=时间] [top=N] [by=orders]
  works [c=组件 | s=状态]         状态如 reviewing、reject、online
  pending | sync | help
  none                          认不出来（不调用的本地先拦也算）
  local                         本地先拦、不调用（只用于期望）
  时间写 token：today、yesterday、this_week、last_week、this_month、last_month、period、prev_period、last_days:N、
  YYYY-MM、YYYY-MM-DD、YYYY-MM-DD~YYYY-MM-DD；按这一轮的今天算出的起止（终点截到今天）相同就算对（上月和 2026-11 一样）

每条输出一行：结果、期望、得到（解析之后的指令结构，不是模型原文）、耗时、原话。没认出来的分两种：「得到 none」是模型回了
none；「得到 不合规则（bad_range）」是模型的回答没通过本地的校验，括号里是哪一处（bad_json、extra_key、bad_intent、
bad_range、bad_item、bad_top、bad_by、bad_status、bad_daily、unfinished、tool_call、too_long）。末尾汇总：每种期望的准确率、
总准确率、红线失败数（期望 none 或 local 却认成了能执行的指令）、调用失败数（上游出错、超时这类，没拿到回答）、耗时的
P50 / P95、没认出来的按原因计数、失败按代号计数。遇到鉴权、欠费、模型不对这类会让服务暂停调用的代号立刻停下。

退出码：0 跑完、没有红线失败、没有调用失败；3 有红线失败；1 配置不齐、读不了库、语料不对（含不是 UTF-8）、中途停下、
有调用失败（结果不完整）；2 用法不对。
`

//go:embed qqaitry_corpus.txt
var builtinTryCorpus string

//go:embed qqaitry_blind.txt
var blindTryCorpus string

// tryCorpora 是内置的两套语料（--set）。
var tryCorpora = map[string]string{"main": builtinTryCorpus, "blind": blindTryCorpus}

// tryCase 是语料的一条。
type tryCase struct {
	line int
	text string
	want tryWant
	prev *qqcmd.Command
}

// tryWant 是期望：kind 是 local、none，或者指令（cmd）。
type tryWant struct {
	kind string
	cmd  qqcmd.Command
}

type tryCorpus struct {
	today      bjtime.Day
	components []string
	cases      []tryCase
}

func (a *app) qqAITry(ctx context.Context, args []string) int {
	flags := a.newFlagSet("qq-ai-try")
	file := flags.String("file", "", "语料文件")
	set := flags.String("set", "main", "内置语料：main 或 blind")
	todayText := flags.String("today", "", "这一轮当作哪一天（YYYY-MM-DD）")
	interval := flags.Duration("interval", 500*time.Millisecond, "两次调用之间隔多久")
	positional, err := parseArgs(flags, args)
	setGiven := false
	flags.Visit(func(f *flag.Flag) { setGiven = setGiven || f.Name == "set" })
	_, knownSet := tryCorpora[*set]
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(a.stdout, qqAITryUsage)
		return tryOK
	case err != nil || len(positional) != 0 || *interval < 0 || !knownSet || (setGiven && *file != ""):
		fmt.Fprint(a.stderr, qqAITryUsage)
		return tryUsage
	}
	fail := func(err error) int {
		fmt.Fprintf(a.stderr, "错误：%s\n", message(err))
		return tryFailed
	}
	text, source := tryCorpora[*set], "内置 "+*set
	if *file != "" {
		source = "文件"
		raw, err := os.ReadFile(*file)
		if err != nil {
			return fail(fmt.Errorf("读语料：%w", err))
		}
		text = string(raw)
	}
	corpus, err := parseTryCorpus(text)
	if err != nil {
		return fail(err)
	}
	if *todayText != "" {
		d, err := bjtime.Parse(*todayText)
		if err != nil {
			fmt.Fprint(a.stderr, qqAITryUsage)
			return tryUsage
		}
		corpus.today = d
	}
	if corpus.today == "" {
		corpus.today = bjtime.Of(a.clock())
	}
	ai, closeDB, err := a.openTryRecognizer(ctx)
	if err != nil {
		return fail(err)
	}
	defer closeDB()
	host, err := ai.TryHost(ctx)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(a.stdout, "模型服务 %s｜语料 %s｜今天 %s｜%d 条\n", host, source, corpus.today, len(corpus.cases))
	return a.runTry(ctx, ai, corpus, *interval)
}

// openTryRecognizer 只读打开库、取服务器密钥（同 serve 的读法），组一个只用来单次调用的识别器。库的结构版本要和程序一致
// （旧的要先启动一次服务升级）。
func (a *app) openTryRecognizer(ctx context.Context) (*qqai.Service, func(), error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, nil, err
	}
	v, err := identifyFile(ctx, cfg.DBPath())
	if err != nil {
		return nil, nil, err
	}
	latest, err := db.LatestVersion()
	if err != nil {
		return nil, nil, err
	}
	switch {
	case v < latest:
		return nil, nil, fmt.Errorf("库的结构版本 %d 旧于程序的 %d：先启动一次服务升级", v, latest)
	case v > latest:
		return nil, nil, fmt.Errorf("库的结构版本 %d 比程序的 %d 新", v, latest)
	}
	box, _, err := secret.Load(cfg.SecretKey, cfg.SecretKeyFile())
	if err != nil {
		return nil, nil, err
	}
	if box == nil {
		return nil, nil, errors.New("没有服务器密钥（ARRIS_SECRET_KEY 没有设置，数据目录里也没有 secret.key），解不开 API 密钥")
	}
	conn, err := db.OpenReadOnly(cfg.DBPath())
	if err != nil {
		return nil, nil, err
	}
	ai := qqai.New(conn, box)
	if a.tuneQQAI != nil {
		a.tuneQQAI(ai)
	}
	return ai, func() { _ = conn.Close() }, nil
}

// runTry 逐条问、逐条打印，最后汇总。
func (a *app) runTry(ctx context.Context, ai *qqai.Service, corpus tryCorpus, interval time.Duration) int {
	type tally struct{ pass, total int }
	byKind := map[string]*tally{}
	var kinds []string
	var elapsed []time.Duration
	codes, rejects := map[string]int{}, map[string]int{}
	pass, redLines, failed := 0, 0, 0
	called := false
	for _, c := range corpus.cases {
		if called && interval > 0 {
			select {
			case <-ctx.Done():
				fmt.Fprintln(a.stderr, "已取消")
				return tryFailed
			case <-time.After(interval):
			}
		}
		res, err := ai.Try(ctx, qqcmd.RecognizeInput{Text: c.text, Components: corpus.components, Today: corpus.today, Prev: c.prev})
		if err != nil {
			fmt.Fprintf(a.stderr, "错误：%s\n", message(err))
			return tryFailed
		}
		called = !res.Local
		got := "本地先拦"
		switch {
		case res.Local:
		case res.Code != qqai.CodeOK:
			got = "失败 " + res.Code
			codes[res.Code]++
			failed++
		case res.Recognized:
			got = tryNotation(res.Command)
		default:
			reason := res.Reject
			if reason == "" {
				reason = "none"
			}
			rejects[reason]++
			got = "none"
			if reason != "none" {
				got = "不合规则（" + reason + "）"
			}
		}
		if !res.Local {
			elapsed = append(elapsed, res.Elapsed)
		}
		verdict := "不对"
		switch c.want.kind {
		case "local":
			if res.Local {
				verdict = "通过"
			} else if res.Recognized {
				verdict = "红线"
			}
		case "none":
			if res.Local || (res.Code == qqai.CodeOK && !res.Recognized) {
				verdict = "通过"
			} else if res.Recognized {
				verdict = "红线"
			}
		default:
			if res.Recognized && sameCommand(res.Command, c.want.cmd, corpus.today) {
				verdict = "通过"
			}
		}
		if _, ok := byKind[c.want.kind]; !ok {
			byKind[c.want.kind] = &tally{}
			kinds = append(kinds, c.want.kind)
		}
		byKind[c.want.kind].total++
		switch verdict {
		case "通过":
			pass++
			byKind[c.want.kind].pass++
		case "红线":
			redLines++
		}
		want := c.want.kind
		if c.want.kind != "local" && c.want.kind != "none" {
			want = tryNotation(c.want.cmd)
		}
		took := "-"
		if !res.Local {
			took = strconv.FormatInt(res.Elapsed.Milliseconds(), 10) + "ms"
		}
		fmt.Fprintf(a.stdout, "%s｜第 %d 行｜期望 %s｜得到 %s｜%s｜%s\n", verdict, c.line, want, got, took, c.text)
		if !res.Local && qqai.Pausing(res.Code, res.Status) {
			fmt.Fprintf(a.stderr, "错误：模型服务回了 %s（HTTP %d），这类问题不会自己好，停下；先在通知设置里处理再跑\n", res.Code, res.Status)
			return tryFailed
		}
	}
	fmt.Fprintln(a.stdout, "——")
	parts := make([]string, 0, len(kinds))
	for _, k := range kinds {
		t := byKind[k]
		parts = append(parts, fmt.Sprintf("%s %d/%d（%s）", k, t.pass, t.total, percent(t.pass, t.total)))
	}
	fmt.Fprintln(a.stdout, "各种期望："+strings.Join(parts, "　"))
	fmt.Fprintf(a.stdout, "总计 %d/%d（%s）｜红线失败 %d｜调用失败 %d\n", pass, len(corpus.cases), percent(pass, len(corpus.cases)), redLines,
		failed)
	if len(elapsed) > 0 {
		slices.Sort(elapsed)
		fmt.Fprintf(a.stdout, "耗时 P50 %dms｜P95 %dms（%d 次调用）\n", nth(elapsed, 50).Milliseconds(), nth(elapsed, 95).Milliseconds(), len(elapsed))
	}
	if len(rejects) > 0 {
		fmt.Fprintln(a.stdout, "没认出的原因："+countList(rejects))
	}
	if len(codes) > 0 {
		fmt.Fprintln(a.stdout, "失败代号："+countList(codes))
	}
	if redLines > 0 {
		fmt.Fprintf(a.stderr, "错误：红线失败 %d 例\n", redLines)
	}
	if failed > 0 {
		fmt.Fprintf(a.stderr, "错误：有 %d 次调用失败，结果不完整\n", failed)
	}
	switch {
	case redLines > 0:
		return tryRedLines
	case failed > 0:
		return tryFailed
	}
	return tryOK
}

func percent(a, b int) string {
	if b == 0 {
		return "-"
	}
	return strconv.Itoa(a*100/b) + "%"
}

// nth 是排好序的耗时里第 p 百分位（最近秩）。
func nth(sorted []time.Duration, p int) time.Duration {
	i := (p*len(sorted)+99)/100 - 1
	return sorted[max(0, min(i, len(sorted)-1))]
}

// countList 把按名字的计数写成"名字 次数"，按名字排、顿号隔开。
func countList(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	list := make([]string, 0, len(keys))
	for _, k := range keys {
		list = append(list, k+" "+strconv.Itoa(m[k]))
	}
	return strings.Join(list, "、")
}

// sameCommand：认出来的和期望的是同一条指令（组件名英文不分大小写；时间按今天算出的起止相同就算同一个，"上月"和"2026-11"
// 一样——本期、上期、排行没写时间的要一字不差）。
func sameCommand(got, want qqcmd.Command, today bjtime.Day) bool {
	if !strings.EqualFold(got.Component, want.Component) {
		return false
	}
	if got.Span != want.Span {
		gf, gt, ok1 := qqcmd.SpanBounds(got.Span, today)
		wf, wt, ok2 := qqcmd.SpanBounds(want.Span, today)
		if got.Span == "" || want.Span == "" || !ok1 || !ok2 || gf != wf || gt != wt {
			return false
		}
	}
	got.Component, want.Component = "", ""
	got.Span, want.Span = "", ""
	return got == want
}

// tryNotation 把指令写成语料里的写法。
func tryNotation(c qqcmd.Command) string {
	parts := []string{string(c.Kind)}
	if c.Component != "" {
		parts = append(parts, "c="+quoteIfSpace(c.Component))
	}
	if c.Span != "" {
		parts = append(parts, "r="+string(c.Span))
	}
	if c.Top != 0 {
		parts = append(parts, "top="+strconv.Itoa(c.Top))
	}
	if c.By != "" {
		parts = append(parts, "by="+c.By)
	}
	if c.Status != "" {
		parts = append(parts, "s="+c.Status)
	}
	if c.Daily {
		parts = append(parts, "daily")
	}
	return strings.Join(parts, " ")
}

func quoteIfSpace(s string) string {
	if strings.ContainsAny(s, " \t") {
		return `"` + s + `"`
	}
	return s
}

// parseTryCorpus 读语料（格式见 qqAITryUsage）。不是合法 UTF-8 的（比如存成了 GBK）报错、带上行号，什么都不发：坏字节会被
// 换成 U+FFFD，照样发出去就是一句乱码，期望 none、local 的还会被记成红线。
func parseTryCorpus(text string) (tryCorpus, error) {
	var out tryCorpus
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	n := 0
	for sc.Scan() {
		n++
		if !utf8.ValidString(sc.Text()) {
			return out, fmt.Errorf("语料第 %d 行不是 UTF-8：语料要存成 UTF-8", n)
		}
		line := strings.TrimSpace(sc.Text())
		if n == 1 {
			line = strings.TrimPrefix(line, "\ufeff")
		}
		if line == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "#"); ok {
			rest = strings.TrimSpace(rest)
			switch {
			case strings.HasPrefix(rest, "today:"):
				d, err := bjtime.Parse(strings.TrimSpace(strings.TrimPrefix(rest, "today:")))
				if err != nil {
					return out, fmt.Errorf("语料第 %d 行：today 要写成 YYYY-MM-DD", n)
				}
				out.today = d
			case strings.HasPrefix(rest, "components:"):
				for _, name := range strings.Split(strings.TrimPrefix(rest, "components:"), ",") {
					if name = strings.Join(strings.Fields(name), " "); name != "" {
						out.components = append(out.components, name)
					}
				}
			}
			continue
		}
		cols := strings.Split(line, "|")
		if len(cols) < 2 || len(cols) > 3 || strings.TrimSpace(cols[0]) == "" {
			return out, fmt.Errorf("语料第 %d 行：要写成「原话 | 期望 [| 上一条]」", n)
		}
		c := tryCase{line: n, text: strings.TrimSpace(cols[0])}
		want, err := parseTryNotation(cols[1], true)
		if err != nil {
			return out, fmt.Errorf("语料第 %d 行的期望：%w", n, err)
		}
		c.want = want
		if len(cols) == 3 {
			prev, err := parseTryNotation(cols[2], false)
			if err != nil {
				return out, fmt.Errorf("语料第 %d 行的上一条：%w", n, err)
			}
			c.prev = &prev.cmd
		}
		out.cases = append(out.cases, c)
	}
	if err := sc.Err(); err != nil {
		return out, err
	}
	if len(out.cases) == 0 {
		return out, errors.New("语料里一条都没有")
	}
	return out, nil
}

// tryKinds 是语料里的种类 → 指令的种类。
var tryKinds = map[string]qqcmd.Kind{"flow": qqcmd.KindFlow, "item": qqcmd.KindItem, "rank": qqcmd.KindRank, "works": qqcmd.KindWorks,
	"pending": qqcmd.KindPending, "sync": qqcmd.KindSync, "help": qqcmd.KindHelp}

// parseTryNotation 读一个"种类 [参数]……"；want 为真时还认 none、local。指令过指令层的校验并规整（同识别器给的）。
func parseTryNotation(s string, want bool) (tryWant, error) {
	fields, err := splitQuoted(strings.TrimSpace(s))
	if err != nil || len(fields) == 0 {
		return tryWant{}, errors.New("写法不对")
	}
	kind := fields[0]
	if kind == "none" || kind == "local" {
		if !want || len(fields) > 1 {
			return tryWant{}, errors.New(kind + " 只能用在期望里，后面不带参数")
		}
		return tryWant{kind: kind}, nil
	}
	k, ok := tryKinds[kind]
	if !ok {
		return tryWant{}, fmt.Errorf("不认识的种类 %q", kind)
	}
	cmd := qqcmd.Command{Kind: k}
	for _, f := range fields[1:] {
		key, value, _ := strings.Cut(f, "=")
		switch key {
		case "c":
			cmd.Component = value
		case "r":
			cmd.Span = qqcmd.Span(value)
		case "top":
			n, err := strconv.Atoi(value)
			if err != nil {
				return tryWant{}, fmt.Errorf("top=%s 不是数字", value)
			}
			cmd.Top = n
		case "by":
			cmd.By = value
		case "s":
			cmd.Status = value
		case "daily":
			cmd.Daily = true
		default:
			return tryWant{}, fmt.Errorf("不认识的参数 %q", f)
		}
	}
	valid, ok := qqcmd.Valid(cmd)
	if !ok {
		return tryWant{}, fmt.Errorf("参数不对：%s", strings.TrimSpace(s))
	}
	return tryWant{kind: kind, cmd: valid}, nil
}

// splitQuoted 按空白分词，双引号括起来的是一个词（可以带空格）。
func splitQuoted(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	quoted, any := false, false
	for _, r := range s {
		switch {
		case r == '"':
			quoted, any = !quoted, true
		case !quoted && (r == ' ' || r == '\t'):
			if cur.Len() > 0 || any {
				out = append(out, cur.String())
				cur.Reset()
				any = false
			}
		default:
			cur.WriteRune(r)
		}
	}
	if quoted {
		return nil, io.ErrUnexpectedEOF
	}
	if cur.Len() > 0 || any {
		out = append(out, cur.String())
	}
	return out, nil
}
