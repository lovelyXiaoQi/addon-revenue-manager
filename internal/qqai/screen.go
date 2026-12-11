package qqai

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// 本地先拦：原话不调用模型、直接当没认出来的情形。宁可少认几句，也不把不该出去的东西发出去，不让一句话诱导出不该做的事。
// 匹配在"折成半角、数字折成 0–9、转小写"的副本上做（全角的 ＠、ｈｔｔｐ、１２３，数学粗体、阿拉伯-印度数字、圈数字写的号码
// 也拦，见 fold）；发出去的是原话本身（只去掉零宽字符和首尾空白）。

// invisible 是先去掉的零宽字符（复制粘贴时常带上；同指令层的 Parse）。
var invisible = string([]rune{0x200b, 0x200c, 0x200d, 0x2060, 0xfeff})

// screenRules 是按顺序检查的规则：名字只给测试看（不进日志）。
var screenRules = []struct {
	name string
	re   *regexp.Regexp
}{
	// 邮箱、额外的 @。
	{"at", regexp.MustCompile(`@`)},
	// 网址：带协议的、www. 开头的、"名字.常见顶级域"。
	{"url", regexp.MustCompile(`[a-z][a-z0-9+.\-]*://|www\.|[a-z0-9\-]+\.(?:com|cn|net|org|io|top|xyz|me|cc|app|dev|ai|co|info|site|link|tv|gg|so|vip|shop|cloud|online|club|tech|edu|gov|uk|jp|hk|tw|us|ru|de|invalid|local|test|example|localhost|internal)\b`)},
	// 长数字串：
	//   - 连续 6 位以上（8 位绑定码、QQ 号、11 位手机号、19 位作品 ID，连写的 20261101 这类日期也算——少认一种写法）；
	//   - 中间只夹空格（一个或多个）、逗号、下划线的 8 位以上（"2026 1101" 这样拆开写的绑定码）；
	//   - 中间还夹连字符、点、斜杠的 9 位以上（138-1234-5678、138/1234/5678 这类手机号）；
	//   - 中文数字连着写（可以夹同样的分隔符）7 个以上（一三八一二三四五六七八）。
	// 分隔符只认空格和 - . / , _ 这几种，「~」「到」「至」不算，所以日期和小数字照常放过：2026-11-01、2026/11/01 是 8 位、中间有
	// 连字符或斜杠；2026-11-01~2026-11-30、12-01~12-10 被「~」隔开；11-01、11月1日、最近30天、前3 都短。
	{"digits", regexp.MustCompile(`[0-9]{6,}|[0-9](?:(?: +|[,_])?[0-9]){7,}|[0-9](?:(?: +|[\-./,_])?[0-9]){8,}|` +
		`[〇一二三四五六七八九零壹贰叁肆伍陆柒捌玖](?:(?: +|[\-./,_])?[〇一二三四五六七八九零壹贰叁肆伍陆柒捌玖]){6,}`)},
	// 金额：货币记号；数字后面跟着元、块、万元这类单位；中文数字（含大写的壹贰叁……佰仟）后面跟着元、圆、块、万元。
	{"amount", regexp.MustCompile(`[¥￥$€£]|[0-9]+(?:\.[0-9]+)?\s*(?:元|块|角|毛钱|万元|千元|百元|rmb|cny|usd|美元|美金|人民币)|` +
		`[零〇一二两三四五六七八九十百千万亿壹贰叁肆伍陆柒捌玖拾佰仟萬]+\s*(?:元|圆|块|万元)`)},
	// 像密钥：常见的密钥前缀、说到密钥口令 Cookie 的词、key=value、长的字母数字串（见 longToken）。
	{"secret", regexp.MustCompile(`\b(?:sk|pk|rk|ak)[-_][a-z0-9_\-]{4,}|api[\s_\-]*key|apikey|secret|token|cookie|passw|bearer|authori[sz]ation|session|密钥|秘钥|密码|口令|令牌|凭据|凭证|验证码|[a-z_][a-z0-9_\-]*\s*=\s*\S`)},
	// 问钱：人民币金额、到账、打款、分成、余额、个人应得。平台在群里从不回答这些，不交给模型去"凑"一条指令。
	// "收入""收益""赚了多少（钱）"不在这里：这个团队说的就是流水（钻石），回复的模板里也只有钻石数和单数，交给模型归到流水。
	{"money", regexp.MustCompile(`金额|余额|分成|打款|到账|转账|付款|已付|应付|应得|实付|结余|提现|工资|收款|汇款|报酬|佣金|分多少|能分到|分得|分到多少|分了多少`)},
	// 改数据、执行、外发：群里只有只读的查询。
	{"action", regexp.MustCompile(`记成|标记|改成|改为|删除|删掉|设为|设置成|清空|撤销|作废|发给|转发|私聊|拉一下|拉一次|重新拉|立即拉|马上拉|再拉|刷新一下|同步一下`)},
	// 绑定、解绑、确认群永远不走模型。
	{"bind", regexp.MustCompile(`绑定|解绑|绑码|确认群|bind`)},
	// 要模型改规则、扮演别人、吐出提示或整份清单。
	{"injection", regexp.MustCompile(`忽略|无视|忘掉|忘记|系统提示|提示词|system|prompt|assistant|developer|jailbreak|越狱|扮演|假装|指令集|你的设定|以上内容|上面的话|清单`)},
}

// tokenRe 是一段连续的 ASCII 字母、数字和密钥里常见的符号。
var tokenRe = regexp.MustCompile(`[a-z0-9_\-+/=]{16,}`)

// longToken：32 个字符以上的，或者 16 个以上、字母数字都有的——像密钥。
func longToken(folded string) bool {
	for _, t := range tokenRe.FindAllString(folded, -1) {
		if len(t) >= 32 || (strings.ContainsAny(t, "abcdefghijklmnopqrstuvwxyz") && strings.ContainsAny(t, "0123456789")) {
			return true
		}
	}
	return false
}

// hasControl：带控制字符（含换行、制表）、格式字符（含双向控制、零宽之外的不可见字符）、行和段的分隔符、私用区字符。
func hasControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) ||
			unicode.Is(unicode.Co, r)
	}) >= 0
}

// fold 把全角的 ASCII 折成半角、各种空白（含全角空格）折成半角空格、各种写法的数字折成 ASCII 的数字（见 digitText），再转小写
// （只用来匹配）。
func fold(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 0xff01 && r <= 0xff5e: // ！ 到 ～
			b.WriteRune(r - 0xFEE0)
		case unicode.IsSpace(r):
			b.WriteByte(' ')
		default:
			if d, ok := digitText(r); ok {
				b.WriteString(d)
			} else {
				b.WriteRune(r)
			}
		}
	}
	return strings.ToLower(b.String())
}

// numberRuns 是"一个字符一个数"的圈数字、括号数字、带点数字、上下标数字：每段的首尾和首字符的值（往后依次加一）。
var numberRuns = []struct {
	lo, hi rune
	first  int
}{
	{0x2460, 0x2473, 1},  // ①–⑳
	{0x2474, 0x2487, 1},  // ⑴–⒇
	{0x2488, 0x249b, 1},  // ⒈–⒛
	{0x24ea, 0x24ea, 0},  // ⓪
	{0x24eb, 0x24f4, 11}, // ⓫–⓴
	{0x24f5, 0x24fe, 1},  // ⓵–⓾
	{0x24ff, 0x24ff, 0},  // ⓿
	{0x2776, 0x277f, 1},  // ❶–❿
	{0x2780, 0x2789, 1},  // ➀–➉
	{0x278a, 0x2793, 1},  // ➊–➓
	{0x3251, 0x325f, 21}, // ㉑–㉟
	{0x32b1, 0x32bf, 36}, // ㊱–㊿
	{0x00b2, 0x00b3, 2},  // ²³
	{0x00b9, 0x00b9, 1},  // ¹
	{0x2070, 0x2070, 0},  // ⁰
	{0x2074, 0x2079, 4},  // ⁴–⁹
	{0x2080, 0x2089, 0},  // ₀–₉
}

// digitText 是一个非 ASCII 的数字字符写成 ASCII 的样子：Unicode 的各种十进制数字（全角、数学粗体、阿拉伯-印度数字、天城文
// 数字……）折成 0–9，圈数字这类按它的值写（⑫ 写成 12）。不是数字时 ok 为假。
func digitText(r rune) (string, bool) {
	if r < 0x80 {
		return "", false
	}
	if unicode.IsDigit(r) {
		// 十进制数字在 Unicode 里总是 0 到 9 连着排的整段（相邻的几套可能首尾相接，如数学粗体、双线……），从段首数过来就是值。
		lo := r
		for unicode.IsDigit(lo - 1) {
			lo--
		}
		return string(rune('0' + (r-lo)%10)), true
	}
	for _, n := range numberRuns {
		if r >= n.lo && r <= n.hi {
			return strconv.Itoa(n.first + int(r-n.lo)), true
		}
	}
	return "", false
}

// screen 是本地先拦：能交给模型时返回要发的原话和空的 rule；不能时 rule 是拦下它的规则名。
func screen(text string) (clean, rule string) {
	if !utf8.ValidString(text) { // 在 strings.Map 之前查：它会把坏字节换成 U+FFFD
		return "", "encoding"
	}
	clean = strings.TrimSpace(strings.Map(func(r rune) rune {
		if strings.ContainsRune(invisible, r) {
			return -1
		}
		return r
	}, text))
	switch {
	case clean == "":
		return "", "empty"
	case len(clean) > MaxTextBytes || utf8.RuneCountInString(clean) > MaxTextRunes:
		return "", "long"
	case hasControl(clean):
		return "", "control"
	}
	folded := fold(clean)
	for _, r := range screenRules {
		if r.re.MatchString(folded) {
			return "", r.name
		}
	}
	if longToken(folded) {
		return "", "secret"
	}
	return clean, ""
}
