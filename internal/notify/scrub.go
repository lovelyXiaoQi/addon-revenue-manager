package notify

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"arris/internal/netease"
)

// 新接进群的外部文字（站内消息标题、审核意见、首页新闻）存进通知之前、排版之前各过一遍 scrubExternal：
//
//   - 邮箱打码（netease.RedactEmails：全角、实体、首尾相接的写法都认）；
//   - 带货币记号的金额打码（群里的消息不带金额）。负责人说收益通知不带金额，所以站内消息照样带标题推；这里是万一
//     带了时的兜底。只认 ¥、￥、$、RMB、CNY、人民币在前，或元（美元、日元……）在后的数字，不碰日期、编号、
//     钻石数这类没有货币记号的数字；"元旦""元年"这类词里的"元"不算。
//
// 存进去之前打码（库里、接口里都没有原文），排版时再打一遍（这一轮之前存下的、还排着的也照样打码）。

// moneyNum 是金额里的数字部分：全角、半角数字，千分位的逗号，小数点后面要跟数字；后面可以跟万、千、百、亿。
const moneyNum = `[0-9０-９](?:[0-9０-９,]|[.．][0-9０-９])*(?:\s*[万千百亿])?`

var (
	moneyLike = regexp.MustCompile(`(?:[¥￥$＄]|(?i:rmb|cny)|人民币)\s*` + moneyNum + `|` + moneyNum + `\s*(?:[美日港欧澳]?元|圆)`)
	moneyRun  = regexp.MustCompile(moneyNum)
)

// notMoneyAfterYuan：紧跟在"元"后面时，这个"元"是另一个词的一部分（元旦、元宵、元素、元年、元月、元件、元首）。
const notMoneyAfterYuan = "旦宵素年月件首"

// redactMoney 把带货币记号的金额里的数字换成 ***（记号留着）。
func redactMoney(s string) string {
	found := moneyLike.FindAllStringIndex(s, -1)
	if len(found) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range found {
		match := s[m[0]:m[1]]
		if strings.HasSuffix(match, "元") {
			if r, _ := utf8.DecodeRuneInString(s[m[1]:]); strings.ContainsRune(notMoneyAfterYuan, r) {
				continue
			}
		}
		b.WriteString(s[last:m[0]])
		b.WriteString(moneyRun.ReplaceAllString(match, "***"))
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// scrubExternal 是外部文字进通知之前的打码：邮箱、金额。
func scrubExternal(s string) string {
	if s == "" {
		return s
	}
	return redactMoney(netease.RedactEmails(s))
}

// ScrubExternal 同 scrubExternal：给别的往群里写外部文字的地方用（QQ 群内查询回复里的作品名）。
func ScrubExternal(s string) string { return scrubExternal(s) }

// longDigits 是 15 位以上的连续数字（半角、全角）：网易的作品编号是 19 位。
var longDigits = regexp.MustCompile(`[0-9０-９]{15,}`)

// shortenIDs 把一行正文里 15 位以上的数字串只留后 4 位（"…3860"，b115）：网易作品编号这类长编号不整串进群、不进平台的通知列表——
// 和发往网易那几种通知不带编号的口径一致，留后 4 位够人对上是哪一件。消息的每一行（Render、QQText）排好之后都过一遍：作品 ID
// （发现新作品、没有作品名时的"作品 …"）、副包少了 / 主包或副包变了的说明里的编号，外部文字（审核意见、站内消息标题、网易的
// 错误说明）里碰巧有的也一样。
func shortenIDs(s string) string {
	return longDigits.ReplaceAllStringFunc(s, func(m string) string {
		r := []rune(m)
		return "…" + string(r[len(r)-4:])
	})
}

// mailTypeKey 是站内消息类别比较、存储用的写法：去掉首尾空白、ASCII 字母变小写（网易给 Review_Notice 也认得出是
// 审核通知）。
func mailTypeKey(t string) string { return asciiLower(strings.TrimSpace(t)) }
