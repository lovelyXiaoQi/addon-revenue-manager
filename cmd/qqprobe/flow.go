package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"arris/internal/guard"
	"arris/internal/qqbot"
)

// 本文件是要人配合的部分。往群里发什么、发到哪、发几条都在这里定死：
//   - 目标群和操作人由一次性口令绑定：终端显示 6 位随机数（3 分钟内有效），负责人在要测的群里 @机器人 带上它；
//     收到带口令的 @ 之后先在终端问操作的人“是不是你刚发的”，按 y 才绑定。确认之前、以及按 y 之后再核对的 settle
//     （3 秒，接住路上晚到的）之内出现第二个来源（别的群或别的人）带着同一个口令，整次绑定作废、一条都不发；
//     绑定之后（整个探测期间）再出现这样的来源，立即停止，余下的发送全部跳过（已经发出去的收不回，报告里写明条数）。
//     绑定之后每一步只认：同一个群、同一个人、不是机器人、提示发出之后的新消息。
//   - 只有 send 一个出口往群里发：每条以【探测 n/N】开头，每个编号最多用一次，总数不超过确认时说的 N；
//     不 @全体、不发文件；两条之间至少隔 sendGap。
//   - 所有长连接共用一份记账和一个建连上限（确认时说的数）。
//   - 统一的停止状态：封禁、下架、凭据不对、意图无权限、限频（HTTP 401、429 不管业务码）任何一个出现（预检里出现的
//     也算，见 main.go），就不再拨号、不再发：等待中途结束；发送用的 ctx 随之取消（续期凭证也中断）；节流等完、
//     取到凭证之后群 POST 出门之前（qqbot.WithGate）各再查一次；每次拨号之前也查。长连接进终态、绑定之后的口令
//     冲突由别的协程报来（haltAsync），主协程在 latch 里锁存。

// flowTiming 是各处的等待时长（测试里改小）。
type flowTiming struct {
	wait        time.Duration   // 每一步等人
	confirm     time.Duration   // 等确认
	codeTTL     time.Duration   // 口令的有效期
	settle      time.Duration   // 按 y 之后再看多久有没有别的来源带同一个口令（路上晚到的）
	switchWait  time.Duration   // 操作人确认切换了开关之后再等事件多久
	resumeHold  time.Duration   // 断线恢复：断开多久
	online      time.Duration   // 等 READY / RESUMED
	sendGap     time.Duration   // 两条发送之间（每群 20 条/分钟，留余量）
	clockSkew   time.Duration   // 消息时间可以比提示早这么多（两边时钟的偏差）
	longWindows []time.Duration // --long-resume 的断开时长
	replyEarly  time.Duration   // --reply-window：消息时间之后多久回第一条
	replyLate   time.Duration   // ……第二条
}

func defaultTiming() flowTiming {
	return flowTiming{
		wait: 5 * time.Minute, confirm: 10 * time.Minute, codeTTL: 3 * time.Minute, settle: 3 * time.Second, switchWait: 30 * time.Second,
		resumeHold: 20 * time.Second, online: time.Minute, sendGap: 3500 * time.Millisecond, clockSkew: 30 * time.Second,
		longWindows: []time.Duration{time.Minute, 5 * time.Minute, 10 * time.Minute}, replyEarly: 59 * time.Minute, replyLate: 61 * time.Minute,
	}
}

// flowOptions 是显式开启的项目。
type flowOptions struct {
	longResume    bool // P02：1、5、10 分钟的恢复窗口
	staleResume   bool // P15：用失效的会话 Resume 一次
	replyWindow   bool // P07：59 / 61 分钟的回复时效
	proactiveOnly bool // 只测主动消息（--proactive-only，见 proactive_only.go）；和上面三项不能同用
}

// 今日剩余会话少于这个数就不连：探测最多用十来次，再给平台留余量。
const minSessions = 30

// dialBudget 是这次探测最多建几次长连接（确认时显示的就是它）：计划内的 4 次（建连、短恢复、旧游标恢复、意图
// 1<<26），加 2 次给自动重连；可选项按实际加。
func dialBudget(o flowOptions, t flowTiming) int {
	if o.proactiveOnly {
		return 2 // 计划内的 1 次，加 1 次给自动重连
	}
	n := 6
	if o.longResume {
		n += len(t.longWindows)
	}
	if o.staleResume {
		n += 2 // 失效会话的 Resume，加被拒之后的一次 Identify
	}
	if o.replyWindow {
		n++
	}
	return n
}

// msgSpec 是一条测试消息：【探测 n/N】+ 测什么 + 结尾（链接）+ 填充。
type msgSpec struct {
	what     string
	markdown bool
	tail     string
	fill     string
	runes    int // 填到总共这么多字
	repeat   int // 填充重复这么多次
}

func (m msgSpec) content(n, total int) string {
	s := prefix(n, total) + m.what
	if m.tail != "" {
		s += " " + m.tail
	}
	if m.repeat > 0 {
		s += " " + strings.Repeat(m.fill, m.repeat)
	}
	if m.runes > 0 {
		s += " "
		if k := m.runes - utf8.RuneCountInString(s); k > 0 {
			s += strings.Repeat(m.fill, k)
		}
	}
	return s
}

func prefix(n, total int) string { return fmt.Sprintf("【探测 %d/%d】", n, total) }

// 消息编号（从 1 起）：plan 里的位置。
const (
	msgSeqFirst  = 1  // 1～7：被动回复 序号 1、重复 1、2～6
	msgLenFirst  = 8  // 8～11：长度
	msgLinkFirst = 12 // 12～18：链接
	msgP06First  = 19 // 19～22：主动消息和开关
	msgWindow    = 23 // 23、24：--reply-window
)

var basePlan = []msgSpec{
	{what: "被动回复 序号1"}, {what: "重复序号1"}, {what: "被动回复 序号2"}, {what: "被动回复 序号3"},
	{what: "被动回复 序号4"}, {what: "被动回复 序号5"}, {what: "被动回复 序号6"},
	{what: "中文 500 字", fill: "测", runes: 500}, {what: "中文 2000 字", fill: "测", runes: 2000},
	{what: "ASCII 2000 字符", fill: "a", runes: 2000}, {what: "emoji 100 个", fill: "😀", repeat: 100},
	{what: "文本 IP 链接", tail: "https://203.0.113.10/"}, {what: "文本 普通域名链接", tail: "https://example.com/"},
	{what: "文本 腾讯域名链接", tail: "https://bot.q.qq.com/wiki/"}, {what: "Markdown 无链接", markdown: true, tail: "**粗体**"},
	{what: "Markdown IP 链接", markdown: true, tail: "[链接](https://203.0.113.10/)"},
	{what: "Markdown 普通域名链接", markdown: true, tail: "[链接](https://example.com/)"},
	{what: "Markdown 腾讯域名链接", markdown: true, tail: "[链接](https://bot.q.qq.com/wiki/)"},
	{what: "主动消息 当前设置"}, {what: "主动消息 停用推送后"}, {what: "被动回复 停用推送后"}, {what: "主动消息 重新启用后"},
}

var windowPlan = []msgSpec{{what: "被动回复 59 分钟"}, {what: "被动回复 61 分钟"}}

func messagePlan(o flowOptions) []msgSpec {
	if o.proactiveOnly {
		return append([]msgSpec(nil), proactiveOnlyPlan...)
	}
	p := append([]msgSpec(nil), basePlan...)
	if o.replyWindow {
		p = append(p, windowPlan...)
	}
	return p
}

// flowSteps 是交互部分的步数（终端里的 [n/总数]）。
func flowSteps(o flowOptions, t flowTiming) int {
	if o.proactiveOnly {
		return 6 // 确认、建连、绑定、群内状态、主动消息、被动对照
	}
	n := 16
	if o.longResume {
		n += len(t.longWindows)
	}
	if o.staleResume {
		n++
	}
	if o.replyWindow {
		n++
	}
	return n
}

type phaseTrace struct {
	phase int
	real  time.Time // 收到这条 Trace 的真实时刻（算恢复耗时用；Trace.At 是长连接自己的时钟）
	qqbot.Trace
}

type anchor struct {
	name string
	id   string
	base time.Time // 消息时间（没有时是收到的时刻）
	used int
	max  int
}

func (a *anchor) usable() bool {
	return a != nil && a.used < a.max && time.Since(a.base) < qqbot.ReplyWindow-5*time.Minute
}

type sendRow struct {
	n        int
	seq      int
	what     string
	runes    int
	bytes    int
	markdown bool
	res      sendResult
}

type sendResult struct {
	text  string // 成功 / 失败 / 待核 / 已跳过（…） / 因终态跳过 / 因限频跳过 / 已中止
	http  int
	code  int64
	kind  qqbot.Kind
	trace string // 发出之后失败时腾讯回复里的追踪编号（原样；只有 --proactive-only 的报告经 traceLabel 写出）
}

func (r sendResult) short() string {
	switch {
	case r.code != 0:
		return fmt.Sprintf("%s %d", r.text, r.code)
	case r.http != 0 && r.text == "失败":
		return fmt.Sprintf("%s HTTP %d", r.text, r.http)
	}
	return r.text
}

func (r sendResult) sent() bool {
	return r.text == "成功" || r.text == "失败" || r.text == "待核"
}

type outcome int

const (
	gotIt outcome = iota
	timedOut
	skipped
	aborted
	ended   // 长连接停了
	stopped // 统一的停止状态
)

func (f *flow) outText(o outcome) string {
	if o == stopped {
		return f.stopResult
	}
	return [...]string{"已收到", "超时", "已跳过", "已中止", "长连接已停止", ""}[o]
}

type flow struct {
	a     *app
	r     *report
	c     *qqbot.Client
	t     flowTiming
	o     flowOptions
	plan  []msgSpec
	lines <-chan string
	quota *qqbot.MemoryQuota
	dial  *qqbot.DialBudget
	start time.Time

	stepN, stepTotal int
	stepSince        time.Time // 当前步骤打印步骤名之前的时刻：这之后收到的才算“提示之后”
	stepFrom         int       // 那时 events 的长度
	pending          string    // 终端里还没收尾的状态行

	sendCap    int
	used       map[int]bool // 用过的消息编号
	sentN      int
	stop       string // 停止的原因（锁存；只在主协程读写，别的协程报来的停止由 latch 接过来）
	stopResult string // 停止之后各步的结果：因终态跳过 / 因限频跳过 / 因口令冲突跳过 / 因程序错误跳过

	asyncMu     sync.Mutex
	asyncWhy    string        // 别的协程（长连接的状态回调、事件处理）报来的停止原因
	asyncResult string        // ……和之后各步的结果
	stopCh      chan struct{} // 进入停止状态（包括报来的）时关闭：等待中途结束，正在进行的发送（含续期凭证）随之取消
	stopOnce    sync.Once
	broken      string // 长连接不能用了（不是停止）：要长连接的步骤跳过

	mu        sync.Mutex // 下面这些 onEvent、onTrace 也会碰
	events    []*got
	kept      int // 留存记录的字节数
	dropped   map[string]int
	samples   map[string]int
	traces    []phaseTrace
	notify    chan struct{}
	phase     int
	kinds     map[int]string
	group     string // 绑定的群
	operator  string // 绑定的人（这个群里的 member_openid）
	bindCode  string // 还在等候选时的口令；结束（绑定、作废、过期、跳过）就清掉
	boundCode string // 绑定之后的口令，留到探测结束：别的群或别的人再带着它 @ 机器人就停止
	secrets   map[string]bool

	stream   *qqbot.Stream
	optional bool // 当前的长连接是“意图 1<<26”那一步：它的 4014 不算停止

	msgs     map[string]*got
	seen     map[string]bool // 当过锚点的 d.id
	anchors  []*anchor
	noAnchor bool
	lastSend time.Time
	labels   labeler

	replies   []sendRow
	contents  []sendRow
	p06       []string
	switches  []*got
	resumes   []string
	replay    []string
	samplesQ  []string
	lastQuota string // 最后一次配额取样：完成 / 失败（…） / 不合规

	brief    []sendRow // --proactive-only：主动消息和被动对照
	botState []string  // --proactive-only：群内状态那一节
}

func newFlow(a *app, r *report, c *qqbot.Client, t flowTiming, o flowOptions, total int) *flow {
	plan := messagePlan(o)
	return &flow{
		a: a, r: r, c: c, t: t, o: o, plan: plan, quota: &qqbot.MemoryQuota{}, dial: qqbot.NewDialBudget(dialBudget(o, t)),
		start: time.Now(), stepN: 2 * len(a.endpoints), stepTotal: total, sendCap: len(plan), used: map[int]bool{},
		notify: make(chan struct{}, 1), kinds: map[int]string{}, dropped: map[string]int{}, samples: map[string]int{},
		secrets: map[string]bool{}, msgs: map[string]*got{}, seen: map[string]bool{}, stopCh: make(chan struct{}),
	}
}

// newCode 是绑定用的一次性口令：6 位十进制随机数（crypto/rand），只在这一次运行里有效、只显示在终端。
func newCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "000000"
	}
	return fmt.Sprintf("%06d", n.Int64())
}

// hasCode：消息里有这个口令（前后不是数字）。
func hasCode(content, code string) bool {
	if code == "" {
		return false
	}
	for i := 0; ; {
		j := strings.Index(content[i:], code)
		if j < 0 {
			return false
		}
		j += i
		before := j == 0 || !isDigitByte(content[j-1])
		after := j+len(code) == len(content) || !isDigitByte(content[j+len(code)])
		if before && after {
			return true
		}
		i = j + 1
	}
}

func isDigitByte(b byte) bool { return b >= '0' && b <= '9' }

// ───────────────────────── 终端 ─────────────────────────

// begin 开始一步：终端里一行指令；报告里一行。Ctrl+C 之后只记进报告。
func (f *flow) begin(ctx context.Context, name, p string) *step {
	f.stepN++
	// 步骤名就是给人的提示：人看到它就可能动手，所以“提示之后”从打印步骤名之前算起
	f.stepSince, f.stepFrom = time.Now(), f.mark()
	s := f.r.add(&step{Name: name, P: p})
	if ctx.Err() == nil {
		f.endPending()
		fmt.Fprintf(f.a.stderr, "[%d/%d] %s\n", f.stepN, f.stepTotal, name)
	}
	return s
}

// waiting 打印一行状态（不换行），之后由 status / rewrite 在同一行改写。
// 提示打出来之前先丢掉已经敲进来的输入：之后读到的才是对这条提示的回答（提示之后立刻回答的不会被丢掉）。
func (f *flow) waiting(text string) {
	f.drainLines()
	f.endPending()
	fmt.Fprint(f.a.stderr, "       "+text)
	f.pending = text
}

// status 写这一步的结果：有没收尾的状态行时就地改写它。
func (f *flow) status(text string) {
	if f.pending != "" {
		f.rewrite(text)
		fmt.Fprintln(f.a.stderr)
		f.pending = ""
		return
	}
	fmt.Fprintln(f.a.stderr, "       "+text)
}

// rewrite 就地改写还没收尾的状态行（宽字符按两格算，多出来的用空格盖掉）。
func (f *flow) rewrite(text string) {
	if f.pending == "" {
		f.waiting(text)
		return
	}
	pad := max(0, 2*utf8.RuneCountInString(f.pending)-2*utf8.RuneCountInString(text))
	fmt.Fprint(f.a.stderr, "\r       "+text+strings.Repeat(" ", pad))
	f.pending = text
}

func (f *flow) endPending() {
	if f.pending != "" {
		fmt.Fprintln(f.a.stderr)
		f.pending = ""
	}
}

// ───────────────────────── 停止 ─────────────────────────

// halt 锁存停止状态（第一次的原因为准）。result 是之后各步的结果。
func (f *flow) halt(result, reason string) {
	if f.stop != "" {
		return
	}
	f.stop, f.stopResult = reason, result
	f.stopOnce.Do(func() { close(f.stopCh) })
	f.r.observe("停止：" + reason)
	f.endPending()
	fmt.Fprintln(f.a.stderr, "       停止："+reason)
	if reason == reasonCodeConflict {
		f.r.observe(fmt.Sprintf("绑定之后，别的群或别的人带着同一个口令 @ 了机器人：余下的发送全部跳过。在这之前已往绑定的群发出 %d 条，"+
			"发出去的收不回", f.sentN))
	}
}

// reasonCodeConflict：绑定之后又出现了带同一个口令的别的来源。
const reasonCodeConflict = "口令出现在多个来源（绑定之后）"

// haltAsync 是别的协程报停止：记下来、关掉 stopCh（等待和发送马上结束），由主协程在 latch 里锁存。
func (f *flow) haltAsync(result, reason string) {
	f.asyncMu.Lock()
	if f.asyncWhy == "" {
		f.asyncWhy, f.asyncResult = reason, result
	}
	f.asyncMu.Unlock()
	f.stopOnce.Do(func() { close(f.stopCh) })
}

// latch 看当前的长连接是不是进了终态：下架、封禁、凭据、意图无权限、升级被限频之类都锁存成停止；建连次数用完只是长连接
// 不能用了；“意图 1<<26”那一步的 4014 只说明那个意图没权限。
func (f *flow) latch() {
	f.asyncMu.Lock()
	why, result := f.asyncWhy, f.asyncResult
	f.asyncMu.Unlock()
	if why != "" {
		f.halt(result, why)
	}
	if f.stream == nil || f.stop != "" {
		return
	}
	st := f.stream.Status()
	switch {
	case st.State != qqbot.StateTerminal:
	case st.Reason == qqbot.ReasonDialBudget:
		f.broken = "建连次数用完"
	case f.optional && st.CloseCode == 4014:
	default:
		f.halt("因终态跳过", "长连接终态："+st.Reason)
	}
}

// stopClass 看一次失败是不是停止类的：HTTP 401、429 不管业务码；凭据、封禁、下线类的码；限频、主动消息频控的码。
// 是的话返回之后各步的结果和停止的原因；不是时两个都是空的。预检和发送共用这一份判断。
func stopClass(ae *qqbot.APIError) (result, reason string) {
	switch {
	case terminalClass(ae):
		return "因终态跳过", "凭据或机器人状态异常（" + codeOrHTTP(ae) + "）"
	case ae.HTTPStatus == http.StatusTooManyRequests || ae.Kind == qqbot.KindRateLimited || ae.Kind == qqbot.KindQuota:
		return "因限频跳过", "限频（" + codeOrHTTP(ae) + "）"
	}
	return "", ""
}

// terminalClass：凭据不对、封禁、下线这类终态（HTTP 401 不管业务码）。
func terminalClass(ae *qqbot.APIError) bool {
	return ae.HTTPStatus == http.StatusUnauthorized || ae.Kind == qqbot.KindAuth
}

// stopErr：停止类的失败锁存成停止。
func (f *flow) stopErr(ae *qqbot.APIError) {
	if result, reason := stopClass(ae); result != "" {
		f.halt(result, reason)
	}
}

// check 看这一步能不能做；不能时记下原因、返回 false。
func (f *flow) check(ctx context.Context, s *step, needGroup, needStream bool) bool {
	f.latch()
	switch {
	case ctx.Err() != nil:
		s.Result = "已中止"
	case f.stop != "":
		s.Result = f.stopResult
	case needStream && f.broken != "":
		s.Result = "已跳过（" + f.broken + "）"
	case needGroup && f.group == "":
		s.Result = "已跳过（没有绑定群）"
	default:
		return true
	}
	if ctx.Err() == nil {
		f.status(s.Result)
	}
	return false
}

func (f *flow) ready(ctx context.Context, s *step, needGroup bool) bool {
	return f.check(ctx, s, needGroup, true)
}

// readyToSend：只发消息、不等事件的步骤（长连接断了也能做；停止状态照样拦）。
func (f *flow) readyToSend(ctx context.Context, s *step) bool { return f.check(ctx, s, true, false) }

// safe 跑一步；程序错误（panic）锁存成停止，后面的步骤跳过，报告照样写出来。
func (f *flow) safe(ctx context.Context, step func(context.Context)) {
	defer func() {
		if p := recover(); p != nil {
			f.endPending()
			f.halt("因程序错误跳过", "探测工具出了程序错误（"+guard.Text(p)+"）")
		}
	}()
	step(ctx)
}

// ───────────────────────── 长连接 ─────────────────────────

// startStream 新建一条长连接（共用记账、建连上限）。停止了或建连次数用完时不建，返回 0。
func (f *flow) startStream(ctx context.Context, kind string, resume *qqbot.ResumePoint, intents qqbot.Intent) int {
	f.latch()
	if f.stop != "" {
		return 0
	}
	if f.dial.Left() <= 0 {
		f.broken = "建连次数用完"
		return 0
	}
	f.mu.Lock()
	f.phase++
	p := f.phase
	f.kinds[p] = kind
	f.mu.Unlock()
	optional := intents&qqbot.IntentInteraction != 0
	opts := qqbot.StreamOptions{
		Intents: intents, Resume: resume, Quota: f.quota, Budget: f.dial, MaxDialsPerHour: 20, MaxDialsPerDay: 40,
		Handler: func(_ context.Context, ev *qqbot.Event) error { f.onEvent(p, ev); return nil },
		Trace:   func(t qqbot.Trace) { f.onTrace(p, t) },
		// 进终态的那一刻就报停止（和 latch 同一个判断）：正在续期凭证、正在发的那一条随之取消，不等下一次检查
		OnState: func(st qqbot.Status) {
			if st.State == qqbot.StateTerminal && st.Reason != qqbot.ReasonDialBudget && !(optional && st.CloseCode == 4014) {
				f.haltAsync("因终态跳过", "长连接终态："+st.Reason)
			}
		},
	}
	if f.a.allowGateway != nil {
		opts.AllowGateway = f.a.allowGateway
	}
	if f.a.streamHook != nil {
		f.a.streamHook(&opts)
	}
	f.stream = qqbot.NewStream(f.c, opts)
	f.optional = optional
	_ = f.stream.Start(ctx)
	return p
}

func (f *flow) stopStream() {
	if f.stream != nil {
		f.latch()
		f.stream.Stop()
		f.latch()
		f.stream = nil
		f.optional = false
	}
}

func (f *flow) onTrace(p int, t qqbot.Trace) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.traces) < 5000 {
		f.traces = append(f.traces, phaseTrace{phase: p, real: time.Now(), Trace: t})
	}
}

// traceReal 是 phase 里第一条 kind 的 Trace 的真实时刻。
func (f *flow) traceReal(p int, kinds ...qqbot.TraceKind) time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.traces {
		if t.phase != p {
			continue
		}
		for _, k := range kinds {
			if t.Kind == k {
				return t.real
			}
		}
	}
	return time.Time{}
}

func (f *flow) mark() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.events)
}

func (f *flow) drainLines() {
	for {
		select {
		case _, ok := <-f.lines:
			if !ok {
				f.lines = nil
				return
			}
		default:
			return
		}
	}
}

func (f *flow) streamDone() <-chan struct{} {
	if f.stream == nil {
		return nil
	}
	return f.stream.Done()
}

// waitFor 等 from 之后留存的、满足 match 的事件。skippable 时回车跳过。
func (f *flow) waitFor(ctx context.Context, from int, timeout time.Duration, skippable bool, match func(g *got) bool) (*got, outcome) {
	g, out, _, _ := f.waitEventOrLine(ctx, from, timeout, skippable, false, match)
	return g, out
}

// waitEventOrLine 等事件；lines 为真时输入的一行原样交回（outcome 是 skipped、line 是内容）。next 是下次接着找的位置。
func (f *flow) waitEventOrLine(ctx context.Context, from int, timeout time.Duration, skippable, lines bool, match func(g *got) bool) (*got, outcome, string, int) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	done := f.streamDone()
	scan := func() *got {
		f.mu.Lock()
		defer f.mu.Unlock()
		for from < len(f.events) {
			g := f.events[from]
			from++
			if match(g) {
				return g
			}
		}
		return nil
	}
	for {
		if g := scan(); g != nil {
			return g, gotIt, "", from
		}
		select {
		case <-f.notify:
		case <-timer.C:
			return nil, timedOut, "", from
		case <-ctx.Done():
			return nil, aborted, "", from
		case <-f.stopCh:
			if f.latch(); f.stop != "" {
				return nil, stopped, "", from
			}
		case l, ok := <-f.lines:
			switch {
			case !ok:
				f.lines = nil
			case lines:
				return nil, skipped, l, from
			case skippable:
				return nil, skipped, "", from
			}
		case <-done:
			done = nil
			if g := scan(); g != nil {
				return g, gotIt, "", from
			}
			f.latch()
			if f.stop != "" {
				return nil, stopped, "", from
			}
			return nil, ended, "", from
		}
	}
}

// pause 等 d（回车提前结束）；长连接停了、进了停止状态时立刻结束。返回实际等了多久。
func (f *flow) pause(ctx context.Context, d time.Duration, skippable bool) (outcome, time.Duration) {
	start := time.Now()
	timer := time.NewTimer(max(d, 0))
	defer timer.Stop()
	done := f.streamDone()
	for {
		select {
		case <-timer.C:
			return gotIt, time.Since(start)
		case <-ctx.Done():
			return aborted, time.Since(start)
		case <-f.stopCh:
			if f.latch(); f.stop != "" {
				return stopped, time.Since(start)
			}
		case <-done:
			done = nil
			if f.latch(); f.stop != "" {
				return stopped, time.Since(start)
			}
		case _, ok := <-f.lines:
			if !ok {
				f.lines = nil
			} else if skippable {
				return skipped, time.Since(start)
			}
		}
	}
}

// fresh：消息时间不早于提示（容 clockSkew 的偏差）。没有消息时间的不认。
func (f *flow) fresh(ts, since time.Time) bool {
	return !ts.IsZero() && !ts.Before(since.Add(-f.t.clockSkew))
}

// operatorAt 只认：绑定的群、绑定的人、不是机器人（也不是分不清）、提示发出（since）之后收到、消息时间不早于提示。
// requireNew 时还要求这条消息没当过锚点（重复投递的同一条不算新消息）。
func (f *flow) operatorAt(since time.Time, requireNew bool) func(g *got) bool {
	return func(g *got) bool {
		m := g.msg
		if g.typ != qqbot.EventGroupAtMessage || m == nil || g.candidate || m.id == "" || m.maybeBot {
			return false
		}
		if requireNew && f.seen[m.id] {
			return false
		}
		return f.group != "" && m.group == f.group && m.sender == f.operator && g.at.After(since) && f.fresh(m.ts, since)
	}
}

// keep 记下一条 @ 消息（A1、A2……），返回它的锚点；同一个 d.id 只当一次锚点（重复投递的拿不到新锚点）。
func (f *flow) keep(name string, g *got) *anchor {
	f.msgs[name] = g
	m := g.msg
	if f.seen[m.id] {
		return nil
	}
	f.seen[m.id] = true
	base := m.ts
	if base.IsZero() || base.After(g.at) {
		base = g.at
	}
	a := &anchor{name: name, id: m.id, base: base, max: qqbot.GroupMaxReplies}
	f.anchors = append(f.anchors, a)
	return a
}

// anchorFor 是 name 那条消息的锚点：只有还有余量、没过期的才给；没有时 nil。
func (f *flow) anchorFor(name string) *anchor {
	g := f.msgs[name]
	if g == nil || g.msg == nil {
		return nil
	}
	for _, a := range f.anchors {
		if a.id == g.msg.id && a.name == name && a.usable() {
			return a
		}
	}
	return nil
}

// waitAts 等操作人的 n 条新 @（提示之后的），依次记成 names。requireNew 时重复投递的不算。返回收到几条和最后的结果。
func (f *flow) waitAts(ctx context.Context, since time.Time, from int, names []string, requireNew bool) (int, outcome) {
	for i, name := range names {
		g, out, _, next := f.waitEventOrLine(ctx, from, f.t.wait, true, false, f.operatorAt(since, requireNew))
		if out != gotIt {
			return i, out
		}
		from = next
		f.keep(name, g)
	}
	return len(names), gotIt
}

// ───────────────────────── 发送：唯一的出口 ─────────────────────────

// send 往绑定的群发第 n 条。a 为 nil 时是主动消息。
func (f *flow) send(ctx context.Context, n int, a *anchor, seq int) sendRow {
	spec := f.plan[n-1]
	content := spec.content(n, len(f.plan))
	row := sendRow{n: n, seq: seq, what: spec.what, runes: utf8.RuneCountInString(content), bytes: len(content), markdown: spec.markdown}
	skip := func() string {
		f.latch()
		switch {
		case ctx.Err() != nil:
			return "已中止"
		case f.stop != "":
			return f.stopResult
		case f.group == "":
			return "已跳过（没有绑定群）"
		case f.used[n] || f.sentN >= f.sendCap || n < 1 || n > f.sendCap:
			return "已跳过（超出确认的条数）"
		case !strings.HasPrefix(content, prefix(n, len(f.plan))) || strings.Contains(content, "at-everyone"):
			return "已跳过（内容不合规）" // 防呆：不带前缀、@全体的一律不发
		}
		return ""
	}
	if row.res.text = skip(); row.res.text == "" {
		if wait := f.t.sendGap - time.Since(f.lastSend); wait > 0 {
			if out, _ := f.pause(ctx, wait, false); out == aborted {
				row.res.text = "已中止"
			}
		}
	}
	if row.res.text == "" {
		row.res.text = skip() // 节流等完、真正发出之前再查一次
	}
	if row.res.text != "" {
		f.status(fmt.Sprintf("%s%s  %s", prefix(n, len(f.plan)), spec.what, row.res.text))
		return row
	}
	f.used[n] = true // 这个编号不再用，不管下面发没发出去
	m := qqbot.Message{Content: content, Markdown: spec.markdown}
	if a != nil {
		m.ReplyTo, m.Seq = a.id, seq
	}
	// 发送用的 ctx 在进入停止状态时取消（续期凭证也随之中断）；取到凭证之后、群 POST 出门之前再查一次停止状态。
	// 过了这个检查点才算“发出”（计数、节流都从这里算）。
	posted := false
	gate := func() error {
		f.latch()
		switch {
		case ctx.Err() != nil:
			row.res.text = "已中止"
		case f.stop != "":
			row.res.text = f.stopResult
		case f.sentN >= f.sendCap:
			row.res.text = "已跳过（超出确认的条数）"
		default:
			posted = true
			f.sentN++
			return nil
		}
		return errNotSent
	}
	sctx, cancel := f.sendContext(ctx)
	_, err := f.c.SendGroup(qqbot.WithGate(sctx, gate), f.group, m)
	cancel()
	var ae *qqbot.APIError
	switch {
	case !posted:
		// 没出门：停止了、中止了，或者续期凭证失败
		f.latch()
		switch {
		case row.res.text != "":
		case ctx.Err() != nil:
			row.res.text = "已中止"
		case f.stop != "":
			row.res.text = f.stopResult
		default:
			row.res.text = "未发出"
		}
		if errors.As(err, &ae) && row.res.text == "未发出" {
			row.res.http, row.res.code, row.res.kind = ae.HTTPStatus, ae.Code, ae.Kind
			if f.stopErr(ae); f.stop != "" {
				row.res.text = f.stopResult
			}
		}
		f.status(fmt.Sprintf("%s%s  %s", prefix(n, len(f.plan)), spec.what, row.res.short()))
		return row
	case err == nil:
		row.res.text = "成功"
	case ctx.Err() != nil:
		row.res.text = "已中止"
	case errors.As(err, &ae):
		row.res.text = "失败"
		row.res.http, row.res.code, row.res.kind, row.res.trace = ae.HTTPStatus, ae.Code, ae.Kind, ae.TraceID
		if ae.Kind == qqbot.KindUnconfirmed || ae.Kind == qqbot.KindNetwork && sctx.Err() != nil {
			row.res.text = "待核" // 发出去之后才停止、取消：可能已经到了
		}
		if ae.Kind == qqbot.KindOther && ae.Code != 0 {
			f.r.mismatch(fmt.Sprintf("错误码 %d 不在本包的分类表里（第 %d 条：%s）", ae.Code, n, spec.what))
		}
		f.stopErr(ae)
	default:
		row.res.text = "失败"
	}
	f.lastSend = time.Now()
	f.status(fmt.Sprintf("%s%s  %s", prefix(n, len(f.plan)), spec.what, row.res.short()))
	return row
}

// errNotSent：检查点拦下了这次发送（停止、中止）。
var errNotSent = errors.New("没有发出")

// sendContext 是一次发送用的 ctx：ctx 取消或进入停止状态时取消。
func (f *flow) sendContext(ctx context.Context) (context.Context, context.CancelFunc) {
	sctx, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-f.stopCh:
			cancel()
		case <-sctx.Done():
		}
	}()
	return sctx, cancel
}

func codeOrHTTP(ae *qqbot.APIError) string {
	switch {
	case ae.Code != 0 && ae.HTTPStatus != 0 && ae.HTTPStatus != http.StatusOK:
		return fmt.Sprintf("HTTP %d，错误码 %d", ae.HTTPStatus, ae.Code)
	case ae.Code != 0:
		return fmt.Sprintf("错误码 %d", ae.Code)
	case ae.HTTPStatus != 0:
		return fmt.Sprintf("HTTP %d", ae.HTTPStatus)
	}
	return string(ae.Kind)
}

// p13Names 是长度和链接两步能用的锚点（这一步自己请人 @ 的 X 开头的也算）。
func p13Name(name string) bool {
	switch name {
	case "A2", "A3", "A4", "B", "C":
		return true
	}
	return strings.HasPrefix(name, "X")
}

// nextAnchor 给长度和链接两步找一条还能回复的消息；没有时请操作人再 @ 一次（只请一次），重复投递的不算。
func (f *flow) nextAnchor(ctx context.Context) *anchor {
	for _, a := range f.anchors {
		if p13Name(a.name) && a.usable() {
			return a
		}
	}
	if f.noAnchor || f.broken != "" || f.stop != "" || ctx.Err() != nil {
		return nil
	}
	f.endPending()
	since, from := time.Now(), f.mark()
	fmt.Fprintln(f.a.stderr, "       在绑定的群里 @机器人 发一条消息")
	f.waiting(fmt.Sprintf("等待中（%s，回车跳过）", secs(f.t.wait)))
	name := fmt.Sprintf("X%d", len(f.anchors)+1)
	n, out := f.waitAts(ctx, since, from, []string{name}, true)
	f.status(f.outText(out))
	if n == 0 {
		f.noAnchor = true
		return nil
	}
	a := f.anchorFor(name)
	if a == nil {
		f.noAnchor = true
	}
	return a
}

func (f *flow) reply(ctx context.Context, n int) sendRow {
	a := f.nextAnchor(ctx)
	if a == nil {
		row := sendRow{n: n, what: f.plan[n-1].what}
		row.res.text = "已跳过（没有可用的锚点）"
		switch {
		case ctx.Err() != nil:
			row.res.text = "已中止"
		case f.stop != "":
			row.res.text = f.stopResult
		}
		return row
	}
	a.used++
	return f.send(ctx, n, a, a.used)
}

// ───────────────────────── 步骤 ─────────────────────────

func (f *flow) confirm(ctx context.Context, gw *qqbot.Gateway) bool {
	s := f.begin(ctx, "确认", "")
	if ctx.Err() != nil {
		s.Result = "已中止"
		return false
	}
	minutes, helper := "10～15 分钟", "在群里 @机器人 若干次；群主停用、再启用一次群消息推送"
	if f.o.longResume {
		minutes = "30 分钟以上"
	}
	if f.o.replyWindow {
		minutes = "75 分钟以上"
	}
	if f.o.proactiveOnly {
		minutes, helper = "1 分钟", "在群里带口令 @机器人 一次"
	}
	w := f.a.stderr
	fmt.Fprintf(w, "  往群里发        最多 %d 条\n", f.sendCap)
	fmt.Fprintf(w, "  建长连接        最多 %d 次（今日剩余 %d 次）\n", f.dial.Left(), gw.SessionsRemaining)
	fmt.Fprintln(w, "  发往            你带口令 @机器人、并在这里确认过的那个群；只发这一个群，不 @全体成员，不发文件")
	fmt.Fprintf(w, "  每条开头        【探测 n/%d】，后面是这一条测什么\n", f.sendCap)
	fmt.Fprintf(w, "  用时            约 %s\n", minutes)
	fmt.Fprintln(w, "  要人配合        "+helper)
	fmt.Fprintln(w, "  平台的长连接    运行期间须停用（一个机器人同时只能有一条）；本工具检查不了")
	if gw.SessionsRemaining < minSessions {
		s.Result = fmt.Sprintf("未开始（今日剩余会话 %d 次，少于 %d）", gw.SessionsRemaining, minSessions)
		f.status(s.Result)
		return false
	}
	f.drainLines()
	fmt.Fprint(w, "继续输入 y 回车：")
	if f.lines == nil { // 标准输入已经读完：没人确认
		fmt.Fprintln(w)
		s.Result = "未确认"
		return false
	}
	timer := time.NewTimer(f.t.confirm)
	defer timer.Stop()
	select {
	case l, ok := <-f.lines: // 回车已经换了行
		if !ok {
			fmt.Fprintln(w)
		}
		if ok && isYes(l) {
			s.Result = "已确认"
			return true
		}
		s.Result = "未确认"
	case <-timer.C:
		fmt.Fprintln(w)
		s.Result = "超时"
	case <-ctx.Done():
		fmt.Fprintln(w)
		s.Result = "已中止"
	}
	return false
}

// connect：P01 建连（只订 1<<25）、P04 心跳。
func (f *flow) connect(ctx context.Context) {
	s := f.begin(ctx, "建长连接（意图 1<<25）", "P01 P04")
	if !f.check(ctx, s, false, false) {
		return
	}
	p := f.startStream(ctx, "主连接", nil, qqbot.IntentGroupAndC2C)
	if p == 0 {
		s.Result = "已跳过（" + f.broken + "）"
		if f.stop != "" {
			s.Result = f.stopResult
		}
		f.broken = "没连上"
		f.status(s.Result)
		return
	}
	f.waiting(fmt.Sprintf("等待中（%s）", secs(f.t.online)))
	_, out := f.waitFor(ctx, 0, f.t.online, false, func(g *got) bool { return g.phase == p && g.typ == qqbot.EventReady })
	switch out {
	case gotIt:
		s.Result = "成功"
	case aborted:
		s.Result = "已中止"
	case stopped:
		s.Result = f.stopResult
		s.Detail = f.stop
		f.broken = "没连上"
	default:
		st := f.stream.Status()
		s.Result, s.Detail = "失败", st.Reason
		if out == timedOut {
			s.Result = "超时"
		}
		f.broken = "没连上"
		f.stopStream()
	}
	f.status(s.Result)
	if !f.o.proactiveOnly { // 只测主动消息时报告里没有配额一节：不多取这一次网关
		f.sample(ctx, "建连后")
	}
}

// askBind 是收到候选之后问操作人的话。
const askBind = "是你刚发的那条吗？y 回车确认，n 回车作废"

// sameSource：两个候选来自同一个群、同一个人。
func sameSource(a, b *got) bool { return a.msg.group == b.msg.group && a.msg.sender == b.msg.sender }

// bind：P01、P05、P09。终端给口令，操作人在要测的群里 @机器人 带上它；收到之后先在终端问“是你刚发的吗”，按 y 才绑定。
// 确认之前（以及按 y 之后再核对的 settle 之内）出现第二个来源带同一个口令：作废，一条都不发。口令过期、跳过、超时、
// 作废之后立即清掉；绑定之后口令转成 boundCode 留到探测结束：再有别的来源带着它出现，就锁存停止（onEvent）。
func (f *flow) bind(ctx context.Context) {
	s := f.begin(ctx, "在要测的群里 @机器人，带上终端显示的口令", "P01 P05 P09")
	if !f.ready(ctx, s, false) {
		return
	}
	code := newCode()
	since := time.Now()
	expires := since.Add(f.t.codeTTL)
	f.mu.Lock()
	f.bindCode = code
	f.secrets[code] = true
	from := len(f.events)
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.bindCode = ""
		f.mu.Unlock()
	}()
	fmt.Fprintf(f.a.stderr, "       口令：探测 %s（%s 内有效）\n", code, secs(f.t.codeTTL))
	f.waiting(fmt.Sprintf("等待中（%s，回车跳过）", secs(f.t.codeTTL)))
	// anyCand：带着口令、不是机器人的 @（留存时已经只留这些）。isCand：还要字段齐全、在提示之后收到、消息时间不早于提示，
	// 才能当“候选 1”。判断第二个来源时不看时间和字段齐不齐：带着这个口令的别的来源一律算。
	anyCand := func(g *got) bool { return g.candidate && g.msg != nil && !g.msg.maybeBot }
	isCand := func(g *got) bool {
		m := g.msg
		return anyCand(g) && m.id != "" && m.group != "" && m.sender != "" && g.at.After(since) && f.fresh(m.ts, since)
	}
	start := from
	var first *got
	other := func(g *got) bool { return anyCand(g) && !sameSource(first, g) }
	invalidate := func() {
		s.Result = "作废（口令出现在多个来源）"
		f.status(s.Result)
		f.r.observe("口令出现在多个来源（别的群或别的人带着同一个口令 @ 了机器人）：这次没有绑定，一条也没发")
	}
	for {
		left := time.Until(expires)
		if left <= 0 {
			s.Result = "口令过期"
			f.status(s.Result)
			return
		}
		g, out, line, next := f.waitEventOrLine(ctx, from, left, true, true, anyCand)
		from = next
		switch out {
		case gotIt:
			if first == nil {
				if !isCand(g) {
					continue // 字段不齐或时间不对的不当候选 1；选出候选 1 之后再按来源核对它
				}
				first = g
				if f.anyEvent(start, other) { // 候选 1 之前已经到了的别的来源
					invalidate()
					return
				}
				f.status(fmt.Sprintf("候选 1：%s 收到，群内角色 %s", g.at.Format("15:04:05"), g.msg.role))
				f.waiting(askBind)
				continue
			}
			if !other(g) {
				continue // 同一个人在同一个群里又发了一次（或重投）
			}
			invalidate()
			return
		case skipped:
			switch {
			case first == nil && normalizeAnswer(line) != "":
				continue // 还没有候选时只有回车算跳过（误按的 y 之类不当回事）
			case first == nil:
				s.Result = "已跳过"
			case answerOf(line) == answerOther:
				// 认不出（空行、中文、乱码、全角之外的别的字）：不作废，说一声、再问一遍，直到口令过期。不回显输入的内容。
				f.status(fmt.Sprintf("没认出这次输入（%d 字节）", len(line)))
				f.waiting(askBind)
				continue
			case answerOf(line) == answerNo:
				s.Result = "未确认（操作的人没有确认候选）"
			default:
				// 按 y 之前已经到了、但还没扫到的候选，和按 y 之后 settle 之内路上晚到的，都算第二个来源
				f.waiting(fmt.Sprintf("核对有没有别的来源（%s）", secs(f.t.settle)))
				switch _, out := f.waitFor(ctx, start, f.t.settle, false, other); out {
				case gotIt:
					invalidate()
					return
				case timedOut:
				default:
					s.Result = f.outText(out)
					f.status(s.Result)
					return
				}
				// 绑定和最后一次核对在同一把锁里：之后到的带口令的 @ 都走 onEvent 里“绑定之后”的那条判断
				f.mu.Lock()
				conflict := false
				for _, e := range f.events[start:] {
					conflict = conflict || other(e)
				}
				if !conflict {
					f.group, f.operator, f.boundCode = first.msg.group, first.msg.sender, code
				}
				f.mu.Unlock()
				if conflict {
					invalidate()
					return
				}
				f.keep("A1", first)
				s.Result = "已绑定"
			}
			f.status(s.Result)
			return
		case timedOut:
			s.Result = "口令过期"
		default:
			s.Result = f.outText(out)
		}
		f.status(s.Result)
		return
	}
}

// anyEvent：from 之后留存的事件里有没有满足 match 的。
func (f *flow) anyEvent(from int, match func(g *got) bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.events[min(from, len(f.events)):] {
		if match(e) {
			return true
		}
	}
	return false
}

// replySeq：P07 同一条消息回复序号 1、重复 1、2～6。
func (f *flow) replySeq(ctx context.Context) {
	s := f.begin(ctx, "被动回复：序号 1、重复 1、2～6", "P07")
	if !f.readyToSend(ctx, s) {
		return
	}
	a1 := f.anchorFor("A1")
	if a1 == nil {
		s.Result = "已跳过（没有可用的锚点）"
		f.status(s.Result)
		return
	}
	ok, sent := 0, 0
	for i, seq := range []int{1, 1, 2, 3, 4, 5, 6} {
		row := f.send(ctx, msgSeqFirst+i, a1, seq)
		f.replies = append(f.replies, row)
		if row.res.text == "成功" {
			ok++
		}
		if row.res.sent() {
			sent++
		}
	}
	a1.used = a1.max
	s.Result = fmt.Sprintf("发出 %d 条，成功 %d", sent, ok)
	if ctx.Err() != nil {
		s.Result += "（中止）"
	}
}

// dedupe：P05 同一句话发两次、引用一次。两条手动发的即使 d.id 相同也照样采样（对照用），锚点另按 d.id 去重。
func (f *flow) dedupe(ctx context.Context) {
	s := f.begin(ctx, "在绑定的群里 @机器人，把同一句话连发两次", "P05")
	if f.ready(ctx, s, true) {
		f.waiting(fmt.Sprintf("等待中（%s，回车跳过）", secs(f.t.wait)))
		n, out := f.waitAts(ctx, f.stepSince, f.stepFrom, []string{"A2", "A3"}, false)
		s.Result = f.outText(out)
		if out != gotIt && n > 0 {
			s.Result += fmt.Sprintf("（收到 %d 条）", n)
		}
		f.status(s.Result)
	}
	s = f.begin(ctx, "在绑定的群里引用上面任意一条，@机器人 发出", "P05")
	if f.ready(ctx, s, true) {
		f.waiting(fmt.Sprintf("等待中（%s，回车跳过）", secs(f.t.wait)))
		_, out := f.waitAts(ctx, f.stepSince, f.stepFrom, []string{"A4"}, true)
		s.Result = f.outText(out)
		f.status(s.Result)
	}
}

// resumeResult 是一次断线恢复的结果。
type resumeResult struct {
	phase            int
	before           []*got // 鉴权之后、RESUMED（或新会话的 READY）之前收到的
	result           string
	down             time.Duration // 断开到发出鉴权
	took             time.Duration // 发出鉴权到上线
	hasDown, hasTook bool
}

// resumeAfter 断开 hold 之后从 rp 恢复，等 RESUMED 或新会话的 READY。
func (f *flow) resumeAfter(ctx context.Context, kind string, rp *qqbot.ResumePoint, hold time.Duration, holdText string) resumeResult {
	f.stopStream()
	downAt := time.Now()
	if hold > 0 {
		f.waiting(holdText)
		if out, _ := f.pause(ctx, hold, true); out == aborted {
			f.status("已中止")
			return resumeResult{result: "已中止"}
		}
		f.rewrite("恢复中")
	}
	from := f.mark()
	p := f.startStream(ctx, kind, rp, qqbot.IntentGroupAndC2C)
	if p == 0 {
		if f.stop != "" {
			return resumeResult{result: f.stopResult}
		}
		return resumeResult{result: "已跳过（" + f.broken + "）"}
	}
	g, out := f.waitFor(ctx, from, f.t.online, false, func(g *got) bool {
		return g.phase == p && (g.typ == qqbot.EventResumed || g.typ == qqbot.EventReady)
	})
	res := resumeResult{phase: p}
	if auth := f.traceReal(p, qqbot.TraceResume, qqbot.TraceIdentify); !auth.IsZero() {
		res.down, res.hasDown = auth.Sub(downAt), true
		if online := f.traceReal(p, qqbot.TraceOnline); !online.IsZero() {
			res.took, res.hasTook = online.Sub(auth), true
		}
	}
	f.mu.Lock()
	for _, e := range f.events[from:] {
		if e == g {
			break
		}
		if e.phase == p {
			res.before = append(res.before, e)
		}
	}
	f.mu.Unlock()
	switch {
	case out == gotIt && g.typ == qqbot.EventResumed:
		res.result = "RESUMED"
	case out == gotIt:
		res.result = "新会话（" + f.failure(p) + "）"
	case out == aborted:
		res.result = "已中止"
	case out == stopped:
		res.result = f.stopResult
	default:
		f.broken = "长连接断了"
		res.result = f.outText(out) + "（" + f.failure(p) + "）"
	}
	return res
}

// failure 是某个 phase 里恢复失败的原因：op 9 的 d、关闭码、本包的固定说法。
func (f *flow) failure(p int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var parts []string
	for _, t := range f.traces {
		if t.phase != p {
			continue
		}
		switch {
		case t.Kind == qqbot.TraceInvalidSession:
			parts = append(parts, "op 9 d="+t.Value)
		case t.Kind == qqbot.TraceClosed && t.Code != 0:
			parts = append(parts, fmt.Sprintf("关闭码 %d", t.Code))
		case t.Kind == qqbot.TraceClosed && t.Value != "" && t.Value != "已停止":
			parts = append(parts, t.Value)
		}
	}
	if len(parts) == 0 {
		return "恢复时给了新会话"
	}
	return strings.Join(dedupe(parts), "，")
}

func dedupe(list []string) []string {
	var out []string
	for _, s := range list {
		if !containsStr(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func containsStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// newAts 是恢复时补发的、提示之后操作人发的新 @（没当过锚点的）。
func (f *flow) newAts(before []*got, since time.Time) []*got {
	var out []*got
	for _, e := range before {
		m := e.msg
		if e.typ == qqbot.EventGroupAtMessage && m != nil && !e.candidate && m.id != "" && !m.maybeBot && m.group == f.group &&
			m.sender == f.operator && f.fresh(m.ts, since) && !f.seen[m.id] {
			out = append(out, e)
		}
	}
	return out
}

func (f *flow) resumeRow(test string, rp *qqbot.ResumePoint, rr resumeResult, k int) string {
	down, took := "—", "—"
	if rr.hasDown {
		down = secs(rr.down)
	}
	if rr.hasTook {
		took = ms(rr.took)
	}
	return fmt.Sprintf("| %s | %s | %s | %s | %s | %d | %s |", test, down, took, f.labels.label("会话", rp.SessionID),
		rr.result, k, f.resumedShape(rr.phase))
}

// resumeShort：P02 断开 hold，期间操作人在群里 @ 两条，再 Resume，看它们是否在 RESUMED 之前补发。
func (f *flow) resumeShort(ctx context.Context) {
	hold := f.t.resumeHold
	s := f.begin(ctx, fmt.Sprintf("断开后 %s 内在绑定的群里 @机器人 发两条", secs(hold)), "P02 P15")
	if !f.ready(ctx, s, true) {
		return
	}
	rp := f.stream.ResumePoint()
	if rp == nil {
		s.Result = "已跳过（没有恢复点）"
		f.status(s.Result)
		return
	}
	since := time.Now()
	rr := f.resumeAfter(ctx, "恢复（短）", rp, hold, fmt.Sprintf("已断开，%s 后恢复（回车提前）", secs(hold)))
	k := 0
	for _, e := range f.newAts(rr.before, since) {
		if k < 2 {
			f.keep([]string{"B", "C"}[k], e)
			k++
		}
	}
	s.Result = fmt.Sprintf("%s，补发 @ %d 条", rr.result, k)
	f.status(s.Result)
	f.resumes = append(f.resumes, f.resumeRow("断开后恢复", rp, rr, k))
	if rr.result == "RESUMED" && k < 2 {
		f.r.observe(fmt.Sprintf("断开 %s 期间操作人的 @ 在 RESUMED 之前补发了 %d 条（若期间确实发了两条）", secs(rr.down), k))
	}
	if strings.HasPrefix(rr.result, "新会话") {
		f.r.observe("断开 " + secs(rr.down) + " 后 Resume，腾讯给的是新会话（" + f.failure(rr.phase) + "）：期间的事件可能漏收")
	} else if rr.result != "RESUMED" && rr.result != "已中止" && !strings.HasPrefix(rr.result, "因") {
		f.r.mismatch(fmt.Sprintf("断开 %s 后 Resume 没有成功：%s", secs(rr.down), rr.result))
	}
}

// resumedShape 是 phase 里 RESUMED 的 d 的形态（只有类型）。
func (f *flow) resumedShape(p int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, g := range f.events {
		if g.phase == p && g.typ == qqbot.EventResumed {
			return g.shape
		}
	}
	return "—"
}

// replayOld：P05、P15 从 A2 之前的游标恢复，对照补发的事件和原来的：同一个会话里一对一配对（按 d.id，没有时按 s），
// 一条原消息能对上几条补发的算“有歧义”，单列。
func (f *flow) replayOld(ctx context.Context) {
	s := f.begin(ctx, "从旧游标恢复，对照补发的事件", "P05 P15")
	if !f.ready(ctx, s, true) {
		return
	}
	var originals []*got
	for _, name := range []string{"A2", "A3", "A4", "B", "C"} {
		if g := f.msgs[name]; g != nil && g.hasSeq && g.msg != nil {
			originals = append(originals, g)
		}
	}
	rp := f.stream.ResumePoint()
	if rp == nil || len(originals) == 0 {
		s.Result = "已跳过（没有可对照的消息）"
		f.status(s.Result)
		return
	}
	old := originals[0].seq - 1
	if old < 1 || old >= rp.Seq || originals[0].session != rp.SessionID {
		s.Result = "已跳过（游标不合适）"
		f.status(s.Result)
		return
	}
	cut := *rp
	cut.Seq = old
	f.waiting("恢复中")
	rr := f.resumeAfter(ctx, "恢复（旧游标）", &cut, 0, "")
	pairs, ambiguous := pairReplays(originals, rr.before)
	var outerSame, idSame, idxSame, seqSame int
	found := len(pairs)
	for _, pr := range pairs {
		o, e := pr[0], pr[1]
		if o.id != "" && e.id == o.id {
			outerSame++
		}
		if e.msg.id == o.msg.id {
			idSame++
		}
		if o.msg.msgIdx != "" && e.msg.msgIdx == o.msg.msgIdx {
			idxSame++
		}
		if e.hasSeq && e.seq == o.seq {
			seqSame++
		}
	}
	s.Result = fmt.Sprintf("%s，补发 %d 条", rr.result, len(rr.before))
	f.status(s.Result)
	f.replay = append(f.replay,
		fmt.Sprintf("| 从 s=%d 之前恢复 | %s | %d | %d/%d | %d | %d/%d | %d/%d | %d/%d | %d/%d |", originals[0].seq, rr.result, len(rr.before),
			found, len(originals), ambiguous, idSame, found, outerSame, found, idxSame, found, seqSame, found))
	if found > 0 && idSame < found {
		f.r.mismatch(fmt.Sprintf("补发的消息 d.id 和原来不同（%d/%d 相同）：去重不能靠 d.id", idSame, found))
	}
	if rr.result == "RESUMED" && found+ambiguous < len(originals) {
		f.r.mismatch(fmt.Sprintf("从旧游标恢复只补发了 %d/%d 条原来的消息", found+ambiguous, len(originals)))
	}
	if found > 0 && outerSame < found {
		f.r.mismatch(fmt.Sprintf("补发的事件外层 id 和原来不同（%d/%d 相同）：去重不能只靠外层 id", outerSame, found))
	}
	if found > 0 && seqSame < found {
		f.r.mismatch(fmt.Sprintf("补发的事件 s 和原来不同（%d/%d 相同）", seqSame, found))
	}
	if ambiguous > 0 {
		f.r.observe(fmt.Sprintf("旧游标恢复：%d 条原消息对上了不止一条补发（同一个 d.id 补发了几次）", ambiguous))
	}
}

// pairReplays 把补发的事件和原消息一对一配对：同一个会话里先按 d.id，配不上的再按 s。一条原消息在某一轮能对上
// 不止一条补发的（同一个 d.id 或同一个 s 来了几次）算“有歧义”，不配、单独计数；配过的补发不再用。
func pairReplays(originals, replays []*got) (pairs [][2]*got, ambiguous int) {
	used := map[*got]bool{}
	done := map[*got]bool{}
	for _, byID := range []bool{true, false} {
		for _, o := range originals {
			if done[o] {
				continue
			}
			var cands []*got
			for _, x := range replays {
				if used[x] || x.msg == nil || x.session != o.session {
					continue
				}
				if byID && o.msg.id != "" && x.msg.id == o.msg.id || !byID && o.hasSeq && x.hasSeq && x.seq == o.seq {
					cands = append(cands, x)
				}
			}
			switch {
			case len(cands) == 1:
				used[cands[0]], done[o] = true, true
				pairs = append(pairs, [2]*got{o, cands[0]})
			case len(cands) > 1:
				done[o] = true
				ambiguous++
			}
		}
	}
	return pairs, ambiguous
}

// lengthsAndLinks：P13。
func (f *flow) lengthsAndLinks(ctx context.Context) {
	for _, part := range []struct {
		name     string
		from, to int
	}{{"长度（4 条）", msgLenFirst, msgLinkFirst - 1}, {"链接（7 条）", msgLinkFirst, msgP06First - 1}} {
		s := f.begin(ctx, part.name, "P13")
		if !f.readyToSend(ctx, s) {
			continue
		}
		ok, sent := 0, 0
		for n := part.from; n <= part.to; n++ {
			row := f.reply(ctx, n)
			f.contents = append(f.contents, row)
			if row.res.text == "成功" {
				ok++
			}
			if row.res.sent() {
				sent++
			}
		}
		s.Result = fmt.Sprintf("发出 %d 条，成功 %d", sent, ok)
	}
}

// toggle 等群主切换推送开关：收到这个群的事件（提示之后的）就算观察到；操作人输入 y 表示做完了，再等一会儿事件，
// 等不到记“未知”；直接回车或超时算跳过。只有观察到事件，相关的发送才做。
func (f *flow) toggle(ctx context.Context, s *step, want string) (observed bool, state string) {
	since, from := f.stepSince, f.stepFrom
	match := func(g *got) bool {
		return g.typ == want && g.sw != nil && g.sw.group == f.group && g.at.After(since)
	}
	f.waiting(fmt.Sprintf("做完输入 y 回车（%s，直接回车跳过）", secs(f.t.wait)))
	g, out, line, _ := f.waitEventOrLine(ctx, from, f.t.wait, true, true, match)
	if out == skipped && isYes(line) {
		f.rewrite("已确认，等事件")
		g, out = f.waitFor(ctx, from, f.t.switchWait, false, match)
		if out == timedOut {
			s.Result = "已确认，没收到事件（未知）"
			f.status(s.Result)
			return false, "未知"
		}
	}
	s.Result = f.outText(out)
	f.status(s.Result)
	if out != gotIt {
		return false, s.Result
	}
	f.switches = append(f.switches, g)
	return true, "已收到"
}

// proactive：P06 主动消息和群推送开关。
func (f *flow) proactive(ctx context.Context) {
	s := f.begin(ctx, "主动消息（当前设置）", "P06")
	if f.readyToSend(ctx, s) {
		row := f.send(ctx, msgP06First, nil, 0)
		s.Result = row.res.short()
		f.p06 = append(f.p06, fmt.Sprintf("| 当前设置 | — | %s | %s |", row.res.text, codeText(row.res)))
	}

	s = f.begin(ctx, "群主在机器人资料页停用群消息推送", "P06")
	disabled := false
	if f.ready(ctx, s, true) {
		var state string
		disabled, state = f.toggle(ctx, s, qqbot.EventGroupMsgReject)
		if disabled {
			row := f.send(ctx, msgP06First+1, nil, 0)
			f.p06 = append(f.p06, fmt.Sprintf("| 停用后 主动 | %s | %s | %s |", qqbot.EventGroupMsgReject, row.res.text, codeText(row.res)))
			if row.res.text == "成功" {
				f.r.observe("收到 GROUP_MSG_REJECT 之后主动消息仍然成功（通知开关和主动发言权限不一定是同一个开关）")
			}
		} else {
			f.p06 = append(f.p06, fmt.Sprintf("| 停用 | %s | 没发 |  |", state))
		}
	}

	s = f.begin(ctx, "在绑定的群里 @机器人 发一条消息（推送停用中）", "P06")
	if f.ready(ctx, s, true) {
		if !disabled {
			s.Result = "已跳过（没观察到停用）"
			f.status(s.Result)
		} else {
			f.waiting(fmt.Sprintf("等待中（%s，回车跳过）", secs(f.t.wait)))
			_, out := f.waitAts(ctx, f.stepSince, f.stepFrom, []string{"D"}, true)
			s.Result = f.outText(out)
			f.status(s.Result)
			if a := f.anchorFor("D"); out == gotIt && a != nil {
				a.used++
				row := f.send(ctx, msgP06First+2, a, a.used)
				f.p06 = append(f.p06, fmt.Sprintf("| 停用后 被动 | — | %s | %s |", row.res.text, codeText(row.res)))
			}
		}
	}

	s = f.begin(ctx, "群主重新启用群消息推送", "P06")
	if f.ready(ctx, s, true) {
		if !disabled {
			s.Result = "已跳过（没观察到停用）"
			f.status(s.Result)
		} else if enabled, state := f.toggle(ctx, s, qqbot.EventGroupMsgReceive); enabled {
			row := f.send(ctx, msgP06First+3, nil, 0)
			f.p06 = append(f.p06, fmt.Sprintf("| 启用后 主动 | %s | %s | %s |", qqbot.EventGroupMsgReceive, row.res.text, codeText(row.res)))
		} else {
			f.p06 = append(f.p06, fmt.Sprintf("| 启用 | %s | 没发 |  |", state))
		}
	}
}

func codeText(r sendResult) string {
	switch {
	case r.code != 0:
		return fmt.Sprint(r.code)
	case r.http != 0:
		return fmt.Sprintf("HTTP %d", r.http)
	}
	return ""
}

// longResume：P02 更长的断开窗口（--long-resume）。同一个会话接连断开，表里写会话的代号。
func (f *flow) longResume(ctx context.Context) {
	for _, w := range f.t.longWindows {
		s := f.begin(ctx, fmt.Sprintf("断开 %s，期间在绑定的群里 @机器人 发一条", secs(w)), "P02")
		if !f.ready(ctx, s, true) {
			continue
		}
		rp := f.stream.ResumePoint()
		if rp == nil {
			s.Result = "已跳过（没有恢复点）"
			f.status(s.Result)
			continue
		}
		since := time.Now()
		rr := f.resumeAfter(ctx, "恢复（"+secs(w)+"）", rp, w, fmt.Sprintf("已断开，%s 后恢复（回车提前）", secs(w)))
		k := 0
		for _, e := range f.newAts(rr.before, since) {
			f.keep(fmt.Sprintf("L%d", len(f.anchors)+1), e)
			k++
		}
		s.Result = fmt.Sprintf("%s，补发 @ %d 条", rr.result, k)
		f.status(s.Result)
		f.resumes = append(f.resumes, f.resumeRow("断开后恢复", rp, rr, k))
	}
}

// staleResume：P15 用不存在的会话 Resume 一次（--stale-resume），看 op 9 的 d 或关闭码。
func (f *flow) staleResume(ctx context.Context) {
	s := f.begin(ctx, "用失效的会话 Resume 一次", "P15")
	if !f.ready(ctx, s, false) {
		return
	}
	rp := f.stream.ResumePoint()
	if rp == nil {
		s.Result = "已跳过（没有恢复点）"
		f.status(s.Result)
		return
	}
	bogus := *rp
	bogus.SessionID = "qqprobe-invalid-session"
	f.stopStream()
	if !f.check(ctx, s, false, true) { // 停掉的那条连接可能正好进了终态
		return
	}
	f.waiting(fmt.Sprintf("等待中（%s）", secs(f.t.online)))
	from := f.mark()
	p := f.startStream(ctx, "失效会话", &bogus, qqbot.IntentGroupAndC2C)
	if p == 0 {
		s.Result = "已跳过（" + f.broken + "）"
		if f.stop != "" {
			s.Result = f.stopResult
		}
		f.status(s.Result)
		return
	}
	_, out := f.waitFor(ctx, from, f.t.online, false, func(g *got) bool {
		return g.phase == p && (g.typ == qqbot.EventReady || g.typ == qqbot.EventResumed)
	})
	s.Result = f.failure(p)
	switch {
	case out == gotIt:
		s.Result += "，之后新会话"
	case out == stopped:
		s.Result = f.stopResult
	default:
		f.broken = "长连接断了"
	}
	f.status(s.Result)
	f.resumes = append(f.resumes, fmt.Sprintf("| 失效会话 Resume | — | — | — | %s | — | — |", s.Result))
}

// intents：P01 再订 1<<26（按钮）。会新建一个会话，所以放在后面；它的 4014 只说明这个意图没权限。
func (f *flow) intents(ctx context.Context) {
	s := f.begin(ctx, "建长连接（意图 1<<25 + 1<<26）", "P01")
	if !f.check(ctx, s, false, false) {
		return
	}
	if f.broken == "没连上" || f.broken == "建连次数用完" {
		s.Result = "已跳过（" + f.broken + "）"
		f.status(s.Result)
		return
	}
	f.stopStream()
	if !f.check(ctx, s, false, false) {
		return
	}
	f.waiting(fmt.Sprintf("等待中（%s）", secs(f.t.online)))
	from := f.mark()
	p := f.startStream(ctx, "意图 1<<25 + 1<<26", nil, qqbot.IntentGroupAndC2C|qqbot.IntentInteraction)
	if p == 0 {
		s.Result = "已跳过（" + f.broken + "）"
		if f.stop != "" {
			s.Result = f.stopResult
		}
		f.status(s.Result)
		return
	}
	_, out := f.waitFor(ctx, from, f.t.online, false, func(g *got) bool { return g.phase == p && g.typ == qqbot.EventReady })
	switch out {
	case gotIt:
		s.Result = "成功"
	case aborted:
		s.Result = "已中止"
	case stopped:
		s.Result = f.stopResult
		s.Detail = f.stop
	default:
		st := f.stream.Status()
		s.Result = "失败"
		s.Detail = "意图 1<<25 + 1<<26：" + st.Reason
		if st.CloseCode != 0 {
			s.Code = int64(st.CloseCode)
		}
	}
	f.status(s.Result)
	f.stopStream()
}

// replyWindowStep：P07 回复时效（--reply-window）。
func (f *flow) replyWindowStep(ctx context.Context) {
	s := f.begin(ctx, fmt.Sprintf("在绑定的群里 @机器人 发一条消息，之后等 %s", secs(f.t.replyLate)), "P07")
	if !f.check(ctx, s, true, false) {
		return
	}
	if f.stream == nil {
		from := f.mark()
		p := f.startStream(ctx, "回复时效", nil, qqbot.IntentGroupAndC2C)
		if p == 0 {
			s.Result = "已跳过（" + f.broken + "）"
			if f.stop != "" {
				s.Result = f.stopResult
			}
			f.status(s.Result)
			return
		}
		if _, out := f.waitFor(ctx, from, f.t.online, false, func(g *got) bool { return g.phase == p && g.typ == qqbot.EventReady }); out != gotIt {
			s.Result = "没连上（" + f.outText(out) + "）"
			f.status(s.Result)
			return
		}
	}
	f.waiting(fmt.Sprintf("等待中（%s，回车跳过）", secs(f.t.wait)))
	n, out := f.waitAts(ctx, f.stepSince, f.stepFrom, []string{"W"}, true)
	f.status(f.outText(out))
	a := f.anchorFor("W")
	if n == 0 || a == nil {
		s.Result = f.outText(out)
		if n > 0 {
			s.Result = "已跳过（没有可用的锚点）"
		}
		return
	}
	f.stopStream() // 等的时候不占着长连接
	results := []string{}
	for i, at := range []time.Duration{f.t.replyEarly, f.t.replyLate} {
		f.waiting(fmt.Sprintf("等到 %s（回车跳过）", secs(at)))
		o, _ := f.pause(ctx, time.Until(a.base.Add(at)), true)
		f.status(f.outText(o))
		if o != gotIt {
			results = append(results, f.outText(o))
			break
		}
		a.used++
		row := f.send(ctx, msgWindow+i, a, a.used)
		f.replies = append(f.replies, row)
		results = append(results, secs(at)+" "+row.res.short())
	}
	s.Result = strings.Join(results, "；")
}

// sample：P03 取一次 /gateway/bot，记进共用的记账（较小的剩余为准），对照本机拨了几次。返回结果：完成 / 失败（…）/ 不合规。
func (f *flow) sample(ctx context.Context, name string) string {
	if ctx.Err() != nil {
		return "已中止"
	}
	if f.stop != "" {
		return f.stopResult
	}
	g, err := f.c.GatewayBot(ctx)
	result, remaining := "完成", ""
	var ae *qqbot.APIError
	switch {
	case err != nil:
		result = "失败（" + errClass(err) + "）"
		remaining = result
		// 取样接口自己被限频（真实探测里刚建完长连接马上取网关时见过 40023001），不代表发消息会被限频：只记这一次取样
		// 失败，流程照常。凭据、封禁、下线这类终态照样停。
		if errors.As(err, &ae) && terminalClass(ae) {
			f.stopErr(ae)
		}
	case qqbot.RecordGateway(ctx, f.quota, f.c.AppID(), g, time.Now()) != nil:
		result = "不合规"
		remaining = fmt.Sprintf("%d（不合规，没记）", g.SessionsRemaining)
	default:
		remaining = fmt.Sprint(g.SessionsRemaining)
	}
	f.mu.Lock()
	dials, ids, res := 0, 0, 0
	for _, t := range f.traces {
		switch t.Kind {
		case qqbot.TraceDial:
			dials++
		case qqbot.TraceIdentify:
			ids++
		case qqbot.TraceResume:
			res++
		}
	}
	f.mu.Unlock()
	f.samplesQ = append(f.samplesQ, fmt.Sprintf("| %s | %s | %s | %d | %d | %d |", name, secs(time.Since(f.start)), remaining, dials, ids, res))
	return result
}

// errClass 是错误的类别（固定的说法、码），不含对方的原文。
func errClass(err error) string {
	var ae *qqbot.APIError
	switch {
	case err == nil:
		return ""
	case !errors.As(err, &ae):
		return "未知"
	case ae.Kind == qqbot.KindNetwork:
		return "网络：" + qqbot.NetworkClass(err)
	case ae.Code != 0:
		return fmt.Sprintf("%s %d", ae.Kind, ae.Code)
	case ae.HTTPStatus != 0:
		return fmt.Sprintf("%s HTTP %d", ae.Kind, ae.HTTPStatus)
	}
	return string(ae.Kind)
}

// sampleStep：最后一次配额取样。失败或数值不合规时这一步“未完成”（退出码随之不是 0）。
func (f *flow) sampleStep(ctx context.Context) {
	s := f.begin(ctx, "会话配额取样", "P03")
	if !f.check(ctx, s, false, false) {
		return
	}
	switch r := f.sample(ctx, "结束"); r {
	case "完成":
		s.Result = "完成"
	case "不合规":
		s.Result = "未完成（配额数值不合规）"
	default:
		s.Result = "未完成（取样" + r + "）"
	}
	f.status(s.Result)
}
