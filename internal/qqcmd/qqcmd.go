// Package qqcmd 是 QQ 群里 @机器人 的只读查询的业务层：收到一句话 → 认出是哪条指令 → 按发问人绑定的平台账号此刻的权限
// 查 → 给出一条回复文字；以及"群里的这个发送者是平台的哪个账号"的一次性码绑定（bind.go）。
//
// 它不认识 internal/qqbot 的类型，不接长连接、不发消息：渠道层从事件里取出几样不透明的字符串（Message）交给 Handle，
// 拿回一条回复文字（或者不回复）和这次做了什么（Result），自己去发、去记账。
//
// 指令（parse.go 的固定字典，可省开头的 /）：
//
//	今日流水 / 当天流水                北京日期今天，能看的组件合计：净钻石、订单数（含退款的）、退款单数
//	本期流水                          包含今天的已建结算期，从第一天到今天；没建回"本期未建立"（不建期、不拉取）
//	流水 [时间] [按天]                 能看的组件合计，时间见 span.go（不写是今天）；按天的每天一行，最多 14 天
//	账号流水 <网易账号> [时间] [按天]    一个账号下能看的组件合计，按平台里的账号名或 #编号查
//	组件流水 <组件> [时间] [按天]       一个组件；名字、内部编号（可带 #）或 19 位作品 ID 精确匹配，重名列最多 3 个可见的
//	排行 [时间] [前N] [按单数]          能看的组件按净钻石（或订单数）排，不写时间是本期（没有本期是本月），默认前 5、最多前 10
//	作品状态 [组件 | 状态词]            items.view：各状态的组件个数；某一状态的组件；某个组件各平台的状态（不贴审核意见原文）
//	待处理事项                        各类待处理的件数，每一类只给有权处理它的人（同总览的待处理事项，不含到账未录，含 QQ 渠道待核的条数）
//	拉取状态                          sync.manage：最近成功、数据截至、失败几项、缺口和争议几项
//	帮助                             这个人现在能用的指令名
//	绑定 <码>                        见 bind.go
//
// 口径和网页一致、复用同一套查询：流水只算要拉流水的平台（跳过拉取的不算，同 /api/flow/*），能看全部的看全部组件，只能看
// 自己的看 catalog.VisibleComponentIDs；先按可见范围挑组件再求和。涉及多个网易账号时同时列出每个账号的小计。
// 不可见的组件或账号和不存在的回同一句。按 flow.FetchedRange 判断数据是否齐全：一行都没拉到时只说"未拉取"，
// 拉到了一部分时数字后面加"部分未拉取"，今天的数据带"截至 hh:mm"。
//
// 硬规则：回复里没有任何金额（到账、应得、已付、结余、分成比例），不管发问人有什么权限——只有钻石数、单数、件数、日期和时刻。
//
// 身份：按绑定找到平台账号，每条消息都重读它此刻的状态和权限（iam.LoadViewer）：停用、要改初始密码、该设置双因素身份认证
// 而没设的一律回"账号不可用"。没绑定的人只能用帮助和绑定。
//
// 限次（limit.go）：每个发送者每分钟 5 条、每个群每分钟 20 条，超了只回一次"请求过多"，之后静默到窗口过去；绑定码的失败另计。
//
// 追问（followup.go）：同一个人 5 分钟内的上一条指令只记结构（不记原话）：重名短选项之后回「1」「2」就选中；交给识别器时一起给它。
//
// 日志：这一层不写日志。绑定码、匿名编号不进审计详情（审计里只有绑定的编号和场景）。
package qqcmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/flow"
	"arris/internal/iam"
	"arris/internal/ledger"
	"arris/internal/notify"
	"arris/internal/pending"
	"arris/internal/secret"
)

// 场景。首版只有群；单聊（c2c）的表结构留着，这一层现在不受理。
const (
	SceneGroup = "group"
	SceneC2C   = "c2c"
)

// Message 是渠道层从一条 @ 消息里取出来的东西，都是不透明的字符串（这一层不解析它们的格式）。
type Message struct {
	AppID    string // 机器人的 AppID
	Scene    string // SceneGroup
	GroupID  string // 群的编号（group_openid）
	SenderID string // 发送者的匿名编号（member_openid）
	Nickname string // 发送者此刻的群内昵称：只在绑定时记下作显示用，可以为空
	FromBot  bool   // 发送者是机器人：不处理
	Text     string // 正文（去掉 @机器人 的部分之后）
	// At 是收到的时刻：限次的窗口、"今天"按它算。零值时取 Service 的时钟。
	At time.Time
}

// Result 是一条消息的处理结果。Reply 为空表示不回复。
type Result struct {
	Reply   string
	Command Kind   // 认出的指令；不认识、被忽略、限次挡掉时可能为空
	Outcome string // Outcome* 之一
	UserID  int64  // 发送者绑定的平台账号；没绑定为 0
	// Recognized 为真：指令是识别器认出来的（字典不认识）。
	Recognized bool
}

// Recognizer 是字典认不出来时的另一种识别（AI 意图识别，internal/qqai）：给它正文、发问人此刻能看到的组件名、今天的日期和这个人
// 的上一条，它返回一条类型化的指令，或者 ok 为假（都不是）。只对已绑定、账号可用的人调用。它返回的指令和字典解析出来的走同一条
// 校验（check）、权限和执行路径；绑定、账号流水仅接受本地字典的写法。组件用名字（Components 里的一个），时间段用 token
// （识别器给的是 token，由平台按北京日期算起止）。错误链里有 ErrRecognizerUnavailable 的回 TextUnavailable，别的错误按不认识回答。
type Recognizer interface {
	Recognize(ctx context.Context, in RecognizeInput) (cmd Command, ok bool, err error)
}

// RecognizeInput 是交给识别器的东西。没有昵称、编号、权限、流水数字。
type RecognizeInput struct {
	Text string // 正文（去掉 @机器人 之后）
	// Components 是发问人此刻看得到的组件名：能看流水的，加上有 items.view 时的全部组件；按组件编号，空白已规整。可能有重名。
	Components []string
	Today      bjtime.Day // 北京日期的今天（按消息收到的时刻）
	// Prev 是这个人 5 分钟内的上一条（同指令的结构）：今日流水、本期流水写成流水加 today、period；组件是名字，此刻不在
	// Components 里的去掉。没有时 nil。
	Prev *Command
}

// RecognizerActivity 是识别器可以另外实现的快速判断（不出网，最多读一次很轻的状态）：Active 为假（停用、没配置齐、没测过）时，
// 字典认不出来的说法直接按不认识回答，不为它查发问人可见的组件、不调用它。没实现的识别器总是被调用。
type RecognizerActivity interface {
	Active(ctx context.Context) bool
}

// ErrRecognizerUnavailable：识别器此刻用不了（模型服务超时、出错、限流、熔断，同时在途的调用占满……）。这时回"识别暂不可用"
// 而不是"未知指令"：说法本身可能没问题。识别器停用、没配置时不是这种情况（直接回 ok 为假，按不认识回答）。
var ErrRecognizerUnavailable = errors.New("识别暂不可用")

// Deps 是 Service 的依赖。Faults、Recognizer 可以为 nil。
type Deps struct {
	DB      *sql.DB
	Box     *secret.Box // 绑定码的摘要
	Catalog *catalog.Store
	Flow    *flow.Store
	Ledger  *ledger.Service
	Netease pending.AccountLister // 网易账号管理器（*accounts.Manager）：流水的账号名和顺序、待处理事项、拉取状态
	// Faults 是通知后台连续出的程序错误（*notify.Service 的 Faults），给待处理事项的"程序错误"一类；nil = 不列。
	Faults     func() []notify.Fault
	Recognizer Recognizer
	Now        func() time.Time
}

// Service 处理群里的 @ 消息。并发安全。
type Service struct {
	deps      Deps
	bindings  *Bindings
	limits    *limits
	followups *followups
}

// New 组装服务。Now 为 nil 时用 time.Now。
func New(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Service{deps: d, bindings: &Bindings{DB: d.DB, Box: d.Box, Now: d.Now}, limits: newLimits(), followups: newFollowups()}
}

// Bindings 是这个服务用的绑定存取（网页上的接口也可以用它）。
func (s *Service) Bindings() *Bindings { return s.bindings }

// Handle 处理一条 @ 消息。Result 总能照发；err 不为 nil 时 Result 是"查询失败"（或识别器出错时的"未知指令"），err 只给
// 调用方记日志（里面没有码、编号和正文）。
func (s *Service) Handle(ctx context.Context, m Message) (Result, error) {
	if m.FromBot || m.Scene != SceneGroup || m.AppID == "" || m.GroupID == "" || m.SenderID == "" {
		return Result{Outcome: OutcomeIgnored}, nil
	}
	if m.At.IsZero() {
		m.At = s.deps.Now()
	}
	p := Parse(m.Text, dayOf(m.At))
	if p.Command.Kind == KindBind {
		return s.handleBind(ctx, m, p)
	}
	if ok, first := s.limits.take(m.At, senderRule(m), groupRule(m)); !ok {
		if first {
			return Result{Reply: TextRateLimited, Command: p.Command.Kind, Outcome: OutcomeRateLimited}, nil
		}
		return Result{Command: p.Command.Kind, Outcome: OutcomeThrottled}, nil
	}
	res, err := s.answer(ctx, m, p)
	if err != nil && res.Outcome != OutcomeRecognizerError {
		res.Reply, res.Outcome = TextFailed, OutcomeError
	}
	return res, err
}

// answer 是限次之后的部分：认人、（字典不认识时）问识别器、按权限执行。
func (s *Service) answer(ctx context.Context, m Message, p Parsed) (Result, error) {
	res := Result{Command: p.Command.Kind}
	userID, bound, err := s.bindings.userOf(ctx, m)
	if err != nil {
		return res, err
	}
	if !bound {
		if p.Status == Recognized && p.Command.Kind == KindHelp {
			res.Reply, res.Outcome = TextHelpNotBound+s.channelNote(ctx), OutcomeOK
			return res, nil
		}
		res.Reply, res.Outcome = TextNotBound, OutcomeNotBound
		return res, nil
	}
	res.UserID = userID
	v, err := iam.LoadViewer(ctx, s.deps.DB, userID)
	if err != nil {
		return res, err
	}
	if v == nil || !v.Usable() {
		res.Reply, res.Outcome = TextUnusable, OutcomeUnusable
		return res, nil
	}
	today := dayOf(m.At)
	prev, hasPrev := s.followups.get(followupKey(m), m.At)
	if p.Status == Unknown && hasPrev && len(prev.choices) > 0 {
		// 上一条回的是重名短选项：只发「1」「2」「3」或「第 N 个」的，选中那个组件，照原指令执行（不问识别器）。
		if n, ok := pickIndex(m.Text); ok {
			if n > len(prev.choices) {
				res.Command, res.Reply, res.Outcome = prev.cmd.Kind, pickProblem(len(prev.choices)), OutcomeBadArgs
				return res, nil
			}
			cmd := prev.cmd
			cmd.Component = "#" + strconv.FormatInt(prev.choices[n-1], 10)
			p = Parsed{Status: Recognized, Command: cmd}
			res.Command = cmd.Kind
		}
	}
	if p.Status == Unknown && s.recognizerActive(ctx) {
		var last *followup
		if hasPrev {
			last = &prev
		}
		cmd, ok, err := s.recognize(ctx, v, m.Text, today, last)
		if err != nil {
			res.Reply, res.Outcome = TextUnknown, OutcomeRecognizerError
			if errors.Is(err, ErrRecognizerUnavailable) {
				res.Reply = TextUnavailable
			}
			return res, fmt.Errorf("qqcmd: 识别器: %w", err)
		}
		if ok {
			p = Parsed{Status: Recognized, Command: cmd}
			res.Command, res.Recognized = cmd.Kind, true
		}
	}
	switch p.Status {
	case Unknown:
		res.Reply, res.Outcome = TextUnknown, OutcomeUnknown
		return res, nil
	case BadArgs:
		res.Reply, res.Outcome = p.Problem, OutcomeBadArgs
		return res, nil
	}
	r, err := s.run(ctx, v, p.Command, m.At)
	res.Reply, res.Outcome = r.reply, r.outcome
	if err != nil {
		return res, err
	}
	s.followups.remember(m, p.Command, r)
	if res.Outcome == OutcomeOK && p.Command.Kind == KindPending {
		res.Reply += s.channelNote(ctx)
	}
	return res, nil
}

// channelNote 是"帮助""待处理事项"的回复后面另起一行的那一句：此刻没有启用的 QQ 渠道时说本群收不到通知（TextNoQQChannel），
// 有的时候、读不出来的时候为空。渠道层（internal/qqchan）只把目标群里的 @ 交给这一层，所以这句只会在目标群里出现。
func (s *Service) channelNote(ctx context.Context) string {
	_, active, ok, err := notify.QQChannel(ctx, s.deps.DB)
	if err != nil || (ok && active) {
		return ""
	}
	return "\n" + TextNoQQChannel
}

// recognizerActive：有识别器，并且它没说自己此刻不在用（见 RecognizerActivity）。
func (s *Service) recognizerActive(ctx context.Context) bool {
	if s.deps.Recognizer == nil {
		return false
	}
	a, ok := s.deps.Recognizer.(RecognizerActivity)
	return !ok || a.Active(ctx)
}

// recognize 问识别器（带上这个人的上一条），并按字典的规则校验它给的指令（check）；不合规则的当作"都不是"。上一条认出过一个
// 组件、这次识别器给的组件名就是它的名字时，用上一条的编号（重名的组件追问时不会又变成短选项）。
func (s *Service) recognize(ctx context.Context, v *iam.Viewer, text string, today bjtime.Day, prev *followup) (Command, bool, error) {
	comps, err := s.askableComponents(ctx, v, today)
	if err != nil {
		return Command{}, false, err
	}
	names := make([]string, 0, len(comps))
	byID := make(map[int64]string, len(comps))
	for _, c := range comps {
		if n := normalizeName(c.Name); n != "" {
			names = append(names, n)
			byID[c.ID] = n
		}
	}
	in := RecognizeInput{Text: text, Components: names, Today: today}
	prevName := ""
	if prev != nil {
		pc := prev.cmd
		switch pc.Kind {
		case KindToday:
			pc = Command{Kind: KindFlow, Span: SpanToday}
		case KindPeriod:
			pc = Command{Kind: KindFlow, Span: SpanPeriod}
		}
		if pc.Component != "" {
			prevName = byID[prev.component] // 此刻看不到的：去掉（回了重名短选项的那条，记下的本来就没有组件）
			pc.Component = prevName
		}
		in.Prev = &pc
	}
	cmd, ok, err := s.deps.Recognizer.Recognize(ctx, in)
	if err != nil || !ok {
		return Command{}, false, err
	}
	c, valid := Valid(cmd)
	if !valid {
		return Command{}, false, nil
	}
	if prevName != "" && c.Component != "" && strings.EqualFold(normalizeName(c.Component), prevName) {
		c.Component = "#" + strconv.FormatInt(prev.component, 10)
	}
	return c, true, nil
}

// handleBind 处理"绑定 <码>"：先按失败次数限次（占一个失败的名额，绑上了再还回去），再消费码。没绑上的都算失败——码不对、
// 格式不对，也包括码对了却冲突、账号不可用的（码不作废，不算失败的话拿着一个对的码就能无限次地让这里开事务、回话）。绑上了
// 回显示名和这个账号此刻能用的指令（读权限出错时只回显示名和"帮助"）。
func (s *Service) handleBind(ctx context.Context, m Message, p Parsed) (Result, error) {
	res := Result{Command: KindBind}
	rules := []limitRule{bindSenderRule(m), bindBotRule(m)}
	if ok, first := s.limits.take(m.At, rules...); !ok {
		if first {
			res.Reply, res.Outcome = TextBindLocked, OutcomeBindLocked
			return res, nil
		}
		res.Outcome = OutcomeBindThrottled
		return res, nil
	}
	if p.Status != Recognized {
		res.Reply, res.Outcome = p.Problem, OutcomeBadArgs
		return res, nil
	}
	r, err := s.bindings.consume(ctx, m, p.Command.Code)
	if err != nil {
		s.limits.giveBack(m.At, rules...) // 库出错不算猜错
		res.Reply, res.Outcome = TextFailed, OutcomeError
		return res, err
	}
	res.Outcome = r.outcome
	switch r.outcome {
	case OutcomeBound, OutcomeAlreadyBound:
		s.limits.giveBack(m.At, rules...) // 绑上了：不算失败
		res.UserID = r.userID
		var commands []string
		if v, err := iam.LoadViewer(ctx, s.deps.DB, r.userID); err == nil && v != nil {
			commands = s.available(v)
		}
		res.Reply = boundText(r.name, commands)
	case OutcomeBadCode:
		res.Reply = TextBadCode
	case OutcomeSenderTaken:
		res.Reply = TextSenderTaken
	case OutcomeUserTaken:
		res.Reply = TextUserTaken
	case OutcomeUnusable:
		res.Reply = TextUnusable
	}
	return res, nil
}
