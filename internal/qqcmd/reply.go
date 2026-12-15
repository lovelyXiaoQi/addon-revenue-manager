package qqcmd

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"arris/internal/bjtime"
	"arris/internal/flow"
	"arris/internal/notify"
)

// 固定的回复。不带金额（到账、应得、已付、结余、分成比例都不出现，不管发问人有什么权限）。
//
// 群里的回复是发问人唯一看得到的东西，没有界面上下文可以依靠：要人去做下一步的回复都写出去哪做、发什么（平台网页上的叫法
// 同页面：「设置 · 工具」里的「QQ 绑定」区块、「生成绑定码」按钮），仍然一两句。只是答数的回复（流水、待处理、拉取状态）照旧只写事实。
const (
	// BindSteps 是"怎么绑定"的那一句（未绑定、帮助、缺码都带它）。回复里的 @ 一律用全角（同进群的通知：半角的 @ 不进群）。
	BindSteps = "在平台网页「设置 · 工具」的「QQ 绑定」里点「生成绑定码」，再＠机器人发「绑定 码」，如「绑定 12345678」"

	TextUnknown      = "未知指令，发「帮助」看能用的指令"
	TextNotBound     = "未绑定平台账号。" + BindSteps
	TextHelpNotBound = "可用指令｜绑定。" + BindSteps // 没绑定的人发"帮助"
	TextNoCommands   = "可用指令｜无：账号还没有可查的权限，请管理员在平台上分配"
	TextUnusable     = "平台账号暂不可用（已停用、要改初始密码或要设置双因素身份认证）。先登录平台网页处理，停用的找管理员"
	TextForbidden    = "无权限，发「帮助」看能用的指令"
	TextNoVisible    = "无可见流水" // 能看的组件一个都没有（今日流水、本期流水接在开头后面）
	TextNoAccount    = "无可见流水，请用平台里的网易账号名，或发「账号流水 #编号」"
	TextNoItem       = "无可见流水：组件名要和平台上的一致，也可以发「组件流水 #编号」" // 不可见的组件、不存在的组件：同一句
	TextNoPeriod     = "本期未建立"
	TextRateLimited  = "请求过多，1 分钟后再发"
	TextFailed       = "查询失败，稍后再试"
	TextUnavailable  = "识别暂不可用，请用固定说法，发「帮助」看能用的指令" // 字典认不出来、交给识别器，识别器此刻用不了（见 ErrRecognizerUnavailable）
	TextNoPrevPeriod = "上期未建立"
	TextNoWorks      = "没有这个组件：组件名要和平台上的一致，也可以发「作品状态 #编号」"

	// 第二版参数不对的短句（时间、按天、排行）：写明该怎么发。
	ProblemBadSpan      = "时间写法不对，时间如 " + spanExamples
	ProblemFutureSpan   = "起始日期在今天之后，换成不晚于今天的时间，如 " + spanExamples
	ProblemLongSpan     = "时间最长 366 天，缩短后再发，如「流水 最近30天」"
	ProblemDailyTooLong = "按天最多列 14 天，缩短时间再发，如「流水 最近7天 按天」"
	ProblemTop          = "前几名最多 10，如「排行 本期 前3」"

	// spanExamples 是时间写法的例子（参数不对的短句、帮助里都用它）。
	spanExamples = "昨天、上周、11月、最近7天、12-01~12-10"

	// TextHelpSpans、TextHelpAsk 是帮助的第二、三行：时间的写法（能查流水的人）、直接问的例子（识别器在用时）。
	TextHelpSpans = "时间如 " + spanExamples + "，末尾加「按天」逐日列出"
	TextHelpAsk   = "也可以直接问，如「上周哪个卖得最好」「有几个在审核」"

	TextBadCode     = "绑定码无效（不对、过期或已用过，码 5 分钟内有效）。在平台网页「设置 · 工具」的「QQ 绑定」里重新生成，再发「绑定 新码」" // 不对、过期、用过：同一句
	TextBindLocked  = "绑定尝试过多，10 分钟后再发「绑定 码」"
	TextSenderTaken = "你已绑定另一个平台账号。要换绑，先登录那个账号，在平台网页「设置 · 工具」的「QQ 绑定」里解除绑定"
	TextUserTaken   = "这个平台账号已在本群绑定了别的 QQ。要换成这个 QQ，先在平台网页「设置 · 工具」的「QQ 绑定」里解除原来的绑定，再生成绑定码"
	textHelpAgain   = "随时发「帮助」再看"

	// TextNoQQChannel：此刻没有启用的 QQ 渠道，平台的通知不会发到群里（"帮助""待处理事项"的回复另起一行带上它）。
	TextNoQQChannel = "本群收不到通知：平台里没有启用的 QQ 渠道，请管理员在平台网页「通知设置」里新建或启用"

	textNotFetched = "未拉取"   // 这段日子一行流水都还没拉到
	textPartial    = "部分未拉取" // 有要拉的日子没拉到
	sep            = "｜"
	listSep        = "／"
	nl             = "\n" // 多行回复（按天、排行、作品状态、帮助）的换行
)

// 结果代号（Result.Outcome）。取值是对外约定，不能改。
const (
	OutcomeOK              = "ok"
	OutcomeIgnored         = "ignored"      // 机器人发的、不是群、缺编号：不处理、不回复
	OutcomeUnknown         = "unknown"      // 不认识
	OutcomeBadArgs         = "bad_args"     // 认出来了、参数不对
	OutcomeRateLimited     = "rate_limited" // 超了限次，回了一次 TextRateLimited
	OutcomeThrottled       = "throttled"    // 超了限次，已经回过，静默
	OutcomeNotBound        = "not_bound"
	OutcomeUnusable        = "unusable" // 绑定的账号停用、要改初始密码、该设置双因素身份认证而没设
	OutcomeForbidden       = "forbidden"
	OutcomeNoVisible       = "no_visible"
	OutcomeAmbiguous       = "ambiguous" // 组件重名，回了可见的短选项
	OutcomeNoPeriod        = "no_period"
	OutcomeRecognizerError = "recognizer_error" // 识别器出错：按不认识回答；识别器此刻用不了时回 TextUnavailable
	OutcomeError           = "error"            // 这一层出错：回 TextFailed

	OutcomeBound         = "bound"
	OutcomeAlreadyBound  = "already_bound" // 这个发送者本来就绑着这个账号：码照样用掉
	OutcomeBadCode       = "bad_code"
	OutcomeSenderTaken   = "sender_taken" // 这个发送者已经绑着别的账号
	OutcomeUserTaken     = "user_taken"   // 这个账号在这个群里已经绑着别的发送者
	OutcomeBindLocked    = "bind_locked"  // 失败次数到了上限，回了一次 TextBindLocked
	OutcomeBindThrottled = "bind_throttled"
)

// plain 去掉控制字符和零宽字符，空白合成一个空格。
func plain(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// clip 截到 n 个字符，截了的加"…"。
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// maxNameRunes 是回复里组件名、网易账号名、显示名最多几个字符。
const maxNameRunes = 32

// external 是回复里来自外部（网易的作品名）或别人填写（显示名）的文字：去控制字符、截短、邮箱和带货币记号的金额打码
// （notify.ScrubExternal，同进群的通知），尖括号和 @ 换成全角（不让它成为 QQ 的提及或标签）。
func external(s string) string {
	s = notify.ScrubExternal(clip(plain(s), maxNameRunes))
	return strings.NewReplacer("<", "＜", ">", "＞", "@", "＠").Replace(s)
}

// 保留 #编号 和「账号 #编号」给平台编号，防止一个账号的名字被当作另一个账号的编号。
var accountNumberName = regexp.MustCompile(`^(?:账号 )?[#＃][0-9０-９]+$`)

func accountName(id int64, label string) string {
	name := notify.QQAccountLabel(label)
	if name == "" || accountNumberName.MatchString(name) || strings.Contains(name, sep) {
		return "账号 #" + itoa(id)
	}
	return clip(name, maxNameRunes)
}

// clockText 是一个时刻：今天的只写时分，别的天带上月-日。
func clockText(unix int64, today bjtime.Day) string {
	t := time.Unix(unix, 0).In(bjtime.Zone)
	if bjtime.Of(t) == today {
		return t.Format("15:04")
	}
	return t.Format("01-02 15:04")
}

// coverage 是一段日子的流水拉到了多少：要不要说"未拉取""部分未拉取"、截至什么时候、几天有争议。
type coverage struct {
	rows        int                // 有流水行的"组件 × 平台 × 天"
	missing     int                // 要拉却没拉到的"组件 × 平台 × 天"
	disputed    int                // 有没裁决的争议的天数（不分组件）
	todayAt     int64              // 今天的行里最早开始取数的时刻：数据至少截至这时；0 = 今天一行都没拉到
	missingDays map[bjtime.Day]int // 每一天有几个平台没拉到（按天列出时用）
	listings    int                // 一共几个平台
}

// flowText 是一段日子的流水汇总：head 是开头（"今日流水 12-08"），后面是净钻石、订单、退款单数，再是截至、缺没缺、争议。
// 一行都没拉到时只说"未拉取"，不给 0（"拉到了是 0"和"还没拉到"分开）。
func flowText(head string, t flow.Totals, c coverage, today bjtime.Day) string {
	parts := []string{head}
	if c.rows == 0 && c.missing > 0 {
		return strings.Join(append(parts, textNotFetched), sep)
	}
	parts = append(parts, "净钻石 "+itoa(t.NetDiamonds), "订单 "+itoa(t.OrderCount), "退款 "+itoa(t.RefundCount))
	if c.todayAt > 0 {
		parts = append(parts, "截至 "+clockText(c.todayAt, today))
	}
	if c.missing > 0 {
		parts = append(parts, textPartial)
	}
	if c.disputed > 0 {
		parts = append(parts, "争议 "+strconv.Itoa(c.disputed)+" 天")
	}
	return strings.Join(parts, sep)
}

// 给合计、逐日明细留足位置。账号多时按整行省略，避免渠道层截在数字中间。
func flowReplyText(head string, t flow.Totals, cov coverage, today bjtime.Day, accounts []string, daily string) string {
	if len(accounts) == 0 {
		return flowText(head, t, cov, today) + daily
	}
	total := flowText(head+sep+strconv.Itoa(len(accounts))+" 个账号合计", t, cov, today)
	if daily != "" {
		daily = nl + "每日合计" + daily
	}
	const budget = 1400 // 小于 qqchan.pack 留给指令的 1484 字
	left := budget - utf8.RuneCountInString(total) - utf8.RuneCountInString(daily)
	var b strings.Builder
	b.WriteString(total)
	for i, line := range accounts {
		n := 1 + utf8.RuneCountInString(line)
		if n > left {
			b.WriteString(nl + "另有 " + strconv.Itoa(len(accounts)-i) + " 个账号未列出，可发「账号流水 账号名 时间」")
			break
		}
		b.WriteString(nl + line)
		left -= n
	}
	b.WriteString(daily)
	return b.String()
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// boundText 是绑定成功（或本来就绑着这个账号）时的回复：显示名、现在能用的指令（按这个账号此刻的权限）、"帮助"。
func boundText(name string, commands []string) string {
	head := "已绑定 " + external(name) + "。"
	if len(commands) == 0 {
		return head + "账号还没有可查的权限，请管理员在平台上分配；" + textHelpAgain
	}
	return head + "可用指令：" + strings.Join(commands, listSep) + "；" + textHelpAgain
}
