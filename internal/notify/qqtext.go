package notify

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"arris/internal/bjtime"
)

// QQ 群里的通知文字。
//
// 负责人的规矩："QQ 群推送不带金额"。金额指人民币等货币金额（到账、应得、打款、结余、收益）；钻石数、订单数不算（群里的
// 指令本来就是查这些的，所以这道检查只管通知，不管指令层的回复）。平台自己产生的内容（Item）没有任何金额字段；会带进金额的
// 只有外部来的文字：站内消息的标题、审核意见、首页新闻、网易的作品名、账号检查和拉取的错误说明……所以：
//
//   - 站内消息的"收益通知"在 QQ 里只写类别和时间，不写标题；
//   - 别的外部文字过一遍比 scrubExternal 更严的检查（qqAmount），命中时这段文字整段不写，只留类别和时间——不是打码后照发，
//     也不是整条不发；
//   - 出口（HeldQQ）对每条通知的整段文字再查一次同样的规则：还命中就不发这一条，记失败并写明原因（兜底，正常走不到）。

// qqAmount 的几种写法（宁可多拦）：
//
//   - 货币词挨着数字，前后都算、不分大小写、中间可以有空白：¥ ￥ $ ＄ € £ 元 块 块钱 万元 rmb cny usd eur hkd jpy gbp 美元
//     美金 人民币 港币 港元 日元 欧元 英镑（"元"后面紧跟旦、宵、素、年、月、件、首的不算：元旦、元月……）；
//   - 中文数字（零〇一二两三四五六七八九十百千万亿）加 元、块、块钱、万元；
//   - 带千分位的数：一到三位数字、逗号（半角或全角）、三位数字，如 12,345（后面紧跟着钻石、单、次、个、件、条、人这类量词
//     的不算：那是钻石数、订单数）；
//   - 带两位小数的数：数字、点（半角或全角）、正好两位数字，前后都不挨着数字和点（版本号 1.21.50 那种连着两个点的不算），
//     前面也不是 v、V（v1.20 是版本号）；
//   - 数字挨着说钱的词，前后都算、中间可以有空白（词在前时还可以隔一个冒号，词后面可以带金、额、款）：到账 入账 分成 收益
//     收入 结算 打款 付款 收款 汇款 扣款 罚款 转账 退款 提现 余额 奖金 奖励金 奖励 激励金 激励 补贴 返现 红包 稿酬 佣金 报酬
//     金额 应得 结余 押金 费用 共计 合计 总计。这个数是数量（后面紧跟钻石、钻、单、笔、次、个、件、条、人："退款 3 单"）、日期
//     或期次（后面跟年、月、日、号、期、天、周、季、点、时、分、秒，或者前后挨着 - / : 和数字：2026-11、10:00）、百分比、倍数、
//     版本号（两个点以上）的不算；词后面先跟了别的字的（"退款单数 5"）也不算。
//
// 数字含全角的；打过码的金额（¥***、***元）同样算。不拦：日期（12-08、2026-12-08、2026.12.08、2026年12月8日）、时刻（10:00）、
// 不挨着说钱的词的一位小数和整数（钻石数、单数、作品名里的数字）、"结算 2026-11""11 月收益"里的年月。
const (
	qqMoneyWords = `到账|入账|分成|收益|收入|结算|打款|付款|收款|汇款|扣款|罚款|转账|退款|提现|余额|奖金|奖励金|奖励|激励金|激励|补贴|` +
		`返现|红包|稿酬|佣金|报酬|金额|应得|结余|押金|费用|共计|合计|总计`
	qqNum = `[0-9０-９](?:[0-9０-９,，]|[.．][0-9０-９])*`
)

var (
	qqCurrencyBefore = regexp.MustCompile(`(?i)(?:[¥￥$＄€£]|rmb|cny|usd|eur|hkd|jpy|gbp|人民币|美元|美金|港币|港元|日元|欧元|英镑)\s*[0-9０-９]`)
	qqCurrencyAfter  = regexp.MustCompile(`(?i)[0-9０-９]\s*(?:万元|元|块钱|块|人民币|美元|美金|港币|港元|日元|欧元|英镑|(?:rmb|cny|usd|eur|hkd|jpy|gbp)\b)`)
	qqChineseYuan    = regexp.MustCompile(`[零〇一二两三四五六七八九十百千万亿]\s*(?:万元|元|块钱|块)`)
	qqThousands      = regexp.MustCompile(`[0-9０-９]{1,3}(?:[,，][0-9０-９]{3})+`)
	qqTwoDecimals    = regexp.MustCompile(`[0-9０-９][.．][0-9０-９]{2}`)
	qqWordBefore     = regexp.MustCompile(`(?:` + qqMoneyWords + `)[金额款]?\s*[:：]?\s*(` + qqNum + `)`)
	qqWordAfter      = regexp.MustCompile(`(` + qqNum + `)\s*[万千百亿]?\s*(?:` + qqMoneyWords + `)`)
	qqCountUnit      = regexp.MustCompile(`^\s*(?:钻石|钻|单|笔|次|个|件|条|人)`)
	qqNotAmountUnit  = regexp.MustCompile(`^\s*(?:年|月|日|号|期|天|周|季|点|时|分|秒|%|％|倍)`)
)

// qqAmount：文字里有疑似金额（规则见上）。
func qqAmount(s string) bool {
	if s == "" {
		return false
	}
	// 存进来之前已经打过码的金额（"¥***"、"***元"）也算：数字换成了 ***，按一个数字看
	s = strings.ReplaceAll(s, "***", "0")
	if qqCurrencyBefore.MatchString(s) {
		return true
	}
	for _, re := range []*regexp.Regexp{qqCurrencyAfter, qqChineseYuan} {
		for _, m := range re.FindAllStringIndex(s, -1) {
			if !yuanWord(s, m[1]) {
				return true
			}
		}
	}
	for _, m := range qqThousands.FindAllStringIndex(s, -1) {
		if !qqCountUnit.MatchString(s[m[1]:]) {
			return true
		}
	}
	for _, m := range qqTwoDecimals.FindAllStringIndex(s, -1) {
		// 整个数：往前接着的数字也算进来，再看两头挨着的是不是数字、点、v
		start := m[0]
		for start > 0 {
			r, size := utf8.DecodeLastRuneInString(s[:start])
			if !isDigitRune(r) {
				break
			}
			start -= size
		}
		if start > 0 {
			if before, _ := utf8.DecodeLastRuneInString(s[:start]); isDigitRune(before) || isDot(before) || before == 'v' || before == 'V' {
				continue
			}
		}
		if m[1] < len(s) {
			if after, _ := utf8.DecodeRuneInString(s[m[1]:]); isDigitRune(after) || isDot(after) {
				continue
			}
		}
		return true
	}
	for _, re := range []*regexp.Regexp{qqWordBefore, qqWordAfter} {
		for _, m := range re.FindAllStringSubmatchIndex(s, -1) {
			if moneyNumber(s, m[2], m[3]) {
				return true
			}
		}
	}
	return false
}

// yuanWord：以"元"结尾的匹配后面紧跟着旦、宵、素、年、月、件、首（元旦、元宵、元素……），这个"元"不是钱。
func yuanWord(s string, end int) bool {
	if !strings.HasSuffix(s[:end], "元") {
		return false
	}
	r, _ := utf8.DecodeRuneInString(s[end:])
	return strings.ContainsRune(notMoneyAfterYuan, r)
}

// moneyNumber：挨着说钱的词的数 s[start:end] 算不算金额：版本号（两个点以上）、日期和时刻的一段（前后挨着 - / : 和数字）、
// 后面跟年月日、期次、时刻、百分号、倍的，后面跟钻石、单这类量词的都不算。
func moneyNumber(s string, start, end int) bool {
	num := s[start:end]
	if strings.Count(num, ".")+strings.Count(num, "．") >= 2 {
		return false
	}
	if start > 0 {
		r, size := utf8.DecodeLastRuneInString(s[:start])
		if isDigitRune(r) {
			return false
		}
		if strings.ContainsRune("-/:：－／", r) {
			if prev, _ := utf8.DecodeLastRuneInString(s[:start-size]); isDigitRune(prev) {
				return false
			}
		}
	}
	rest := s[end:]
	if r, size := utf8.DecodeRuneInString(rest); strings.ContainsRune("-/:：－／", r) {
		if next, _ := utf8.DecodeRuneInString(rest[size:]); isDigitRune(next) {
			return false
		}
	}
	return !qqCountUnit.MatchString(rest) && !qqNotAmountUnit.MatchString(rest)
}

func isDigitRune(r rune) bool { return r >= '0' && r <= '9' || r >= '０' && r <= '９' }
func isDot(r rune) bool       { return r == '.' || r == '．' }

// QQAmount 同 qqAmount（给 QQ 的运行时和测试用）。
func QQAmount(s string) bool { return qqAmount(s) }

// qqSafeItem 是一件事去掉带疑似金额的外部文字之后的样子：命中的那一段整段不要（排版时按没有处理：作品名没有时写作品 ID、
// 原因没有时不写原因……）。站内消息、公告的标题另外在 qqMailLine、qqAnnouncementLine 里处理。
func qqSafeItem(it Item) Item {
	drop := func(s *string) {
		if qqAmount(*s) {
			*s = ""
		}
	}
	drop(&it.AccountLabel)
	drop(&it.ComponentName)
	drop(&it.ItemID)
	drop(&it.PeriodLabel)
	drop(&it.MemberName)
	drop(&it.Reason)
	drop(&it.Status)
	drop(&it.StatusFrom)
	drop(&it.Problem)
	drop(&it.Title)
	drop(&it.Submitter)
	drop(&it.Note)
	labels := it.AccountLabels[:0:0]
	for _, l := range it.AccountLabels {
		if !qqAmount(l) {
			labels = append(labels, l)
		}
	}
	it.AccountLabels = labels
	accounts := it.MailAccounts[:0:0]
	for _, l := range it.MailAccounts {
		if !qqAmount(l) {
			accounts = append(accounts, l)
		}
	}
	it.MailAccounts = accounts
	return it
}

// qqMailLine 是 mail_new 的一行：收益通知、标题里有疑似金额的只写类别和时间。
func qqMailLine(it Item) string {
	text := mailWho(it) + "：【" + mailTypeText(it.MailType) + "】"
	if mailTypeKey(it.MailType) != "income_notice" && !qqAmount(it.MailTitle) {
		text += orText(clean(scrubExternal(it.MailTitle), 80), "（没有标题）")
	}
	if c := clock(it.MailTime); c != "" {
		text += "（" + c + "）"
	}
	return text
}

// qqAnnouncementLine 是 announcement_new 的一行：不带链接；标题、摘要里有疑似金额的只写类别（和时间）。
func qqAnnouncementLine(it Item) string {
	if it.NewsTitle != "" || it.NewsLink != "" {
		if qqAmount(it.NewsTitle) || qqAmount(it.NewsSummary) {
			return "【首页新闻】"
		}
		text := "【首页新闻】" + orText(clean(scrubExternal(it.NewsTitle), 80), "（没有标题）")
		if s := clean(scrubExternal(it.NewsSummary), 60); s != "" {
			text += "：" + s
		}
		return text
	}
	text := "【" + mailTypeText(it.MailType) + "】"
	if mailTypeKey(it.MailType) != "income_notice" && !qqAmount(it.MailTitle) {
		text += orText(clean(scrubExternal(it.MailTitle), 80), "（没有标题）")
	}
	var tail []string
	if who := mailWho(it); who != "" {
		tail = append(tail, who)
	}
	if c := clock(it.MailTime); c != "" {
		tail = append(tail, c)
	}
	if len(tail) > 0 {
		text += "（" + strings.Join(tail, "，") + "）"
	}
	return text
}

// qqItemLine 是一件事在 QQ 文字里的那一行（排之前已经过了 qqSafeItem）。
func qqItemLine(kind string, it Item) string {
	switch kind {
	case KindMailNew:
		return qqMailLine(it)
	case KindAnnouncement:
		return qqAnnouncementLine(it)
	case KindDigest:
		if it.Kind == "" || it.Kind == KindDigest {
			return itemLine(it.Kind, it) // 汇总里套汇总（现在的生产者造不出来）：按普通一行排，不往下递归
		}
		since := it.Since
		it.Since = 0
		text := "【" + specs[it.Kind].label + "】" + qqItemLine(it.Kind, it)
		if since > 0 {
			text += "（" + time.Unix(since, 0).In(bjtime.Zone).Format("01-02") + " 起）"
		}
		return text
	}
	return itemLine(kind, it)
}

// qqLineLimit 是一种通知每一行最多几个字：退回的提交要带审批意见的前 100 个字，那一行放宽这么多；别的都是 qqMaxLineRunes。
func qqLineLimit(kind string) int {
	if kind == KindSubmissionReturned {
		return qqMaxLineRunes + submissionNoteRunes
	}
	return qqMaxLineRunes
}

// QQText 把一条通知排成 QQ 群里的纯文本：一行标题（带产生的时刻），下面每件事一行，最多 qqMaxLines 行；有要做的事（Message.Action，
// 网易结算单的"开票；录入新结算期"）时末尾再一行，为它少列一件事（多出来的照样说个数），不会因为件数多被挤掉。不带链接、不带金额
// （见文件开头），网址去掉，@ 和尖括号换成全角（不成为 QQ 的提及和标签）。
func QQText(n Notification) string {
	m := Render(Notification{Kind: n.Kind, Items: n.Items}, "") // 只取标题和要做的事（都没有外部文字，件数照算）
	head := qqLine(m.Title, 60)
	if c := clock(n.CreatedAt); c != "" {
		head = "【" + head + "】" + c
	} else {
		head = "【" + head + "】"
	}
	lines := []string{head}
	limit := qqLineLimit(n.Kind)
	most := qqMaxLines
	if m.Action != "" {
		most-- // 给末尾那一行让出位置
	}
	for i, it := range n.Items {
		if i == most {
			lines = append(lines, fmt.Sprintf("……另有 %d 件", len(n.Items)-i))
			break
		}
		if t := qqLine(shortenIDs(qqItemLine(n.Kind, qqSafeItem(it))), limit); t != "" {
			lines = append(lines, t)
		}
	}
	if m.Action != "" {
		lines = append(lines, qqLine(m.Action, qqMaxLineRunes))
	}
	return strings.Join(lines, "\n")
}
