package netease

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// emailLike 是（归一之后的）文字里像邮箱的部分：本地部分 + @（或 URL 编码的 %40）+ 至少两段的域名。
// 不求精确：宁可多打码（比如把 "a@b.c" 这样的也算上），不能漏。三个分组是本地部分、分隔符、域名：打码时按正则
// 实际切开的位置切（本地部分里也可能有 %40），打完的分隔符前面一定是 ***，下一遍不会再认成邮箱。
var emailLike = regexp.MustCompile(`(?i)([a-z0-9._%+\-]+)(@|%40)([a-z0-9\-]+(?:\.[a-z0-9\-]+)+)`)

// maxRedactPasses：替换到不再变化最多跑这么多遍。每一遍至少让一个分隔符（@、%40）前面变成 ***，不再认得出来，
// 所以遍数不会超过分隔符的个数加一；这个上限只是防万一。
const maxRedactPasses = 64

// RedactEmails 把文字里像邮箱的部分打码（照账号视图的脱敏方式：@ 前面超过 3 个字符留前 2 个，否则留第 1 个，
// 后面一律 ***，域名保留）。网易给的说明文字（风控提示、接口的 msg、网络错误里的地址）、通知里的外部文字（站内消息
// 标题、审核意见、新闻）可能带着邮箱：存进 last_error、审计详情、事件日志、通知之前都要过一遍。
//
// 先归一再匹配：全角字母数字和 ＠、﹫、HTML 实体（&#64;、&#x40;、&commat; 等）、句号的几种写法都当成 ASCII 认；
// 零宽字符这类看不见的格式字符跳过。匹配到的那一段整段换成打码后的样子（用归一后的写法），别处原样不动。
// 一遍之后再看一遍，直到不再变化：两个地址首尾相接时，第一遍会把后一个的本地部分当成前一个的域名吞进去，
// 第二遍才认得出后一个。
func RedactEmails(s string) string {
	for range maxRedactPasses {
		out := redactOnce(s)
		if out == s {
			return out
		}
		s = out
	}
	return s
}

// redactOnce 是 RedactEmails 的一遍。
func redactOnce(s string) string {
	if !strings.ContainsAny(s, "@%&＠﹫") {
		return s
	}
	norm, spans := normalizeForEmails(s)
	found := emailLike.FindAllStringSubmatchIndex(norm, -1)
	if len(found) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range found {
		start, end := spans[m[0]].start, spans[m[1]-1].end
		b.WriteString(s[last:start])
		b.WriteString(maskEmail(norm[m[2]:m[3]], norm[m[4]:m[5]], norm[m[6]:m[7]]))
		last = end
	}
	b.WriteString(s[last:])
	return b.String()
}

// maskEmail 给一个（归一后的）邮箱打码：本地部分超过 3 个字留前 2 个，否则留第 1 个，后面一律 ***。按字切，
// 不按字节：正则不分大小写时开尔文符号这类多字节字符也算字母。
func maskEmail(local, sep, domain string) string {
	shown := []rune(local)
	if len(shown) > 3 {
		shown = shown[:2]
	} else if len(shown) > 0 {
		shown = shown[:1]
	}
	return string(shown) + "***" + sep + domain
}

// span 是归一后的一个字节来自原文的哪一段 [start, end)。
type span struct{ start, end int }

// normalizeForEmails 把 s 归一成认邮箱用的样子，并给出归一后每个字节在原文里的出处（同一个原文字符变出来的字节
// 出处相同，所以匹配的边界总落在原文字符的边界上）。只为匹配用，结果不直接给人看。
func normalizeForEmails(s string) (string, []span) {
	var b strings.Builder
	spans := make([]span, 0, len(s))
	emit := func(text string, start, end int) {
		b.WriteString(text)
		for range len(text) {
			spans = append(spans, span{start, end})
		}
	}
	for i := 0; i < len(s); {
		if s[i] == '&' {
			if c, n := emailEntity(s[i:]); n > 0 {
				emit(string(c), i, i+n)
				i += n
				continue
			}
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n <= 1:
			emit(s[i:i+1], i, i+1) // 坏的字节原样（正则把它当 U+FFFD，不会匹配）
			n = 1
		case unicode.Is(unicode.Cf, r):
			// 零宽字符、改变方向的字符、软连字符这类看不见的：跳过（夹在邮箱中间也照样认得出）
		default:
			if c, ok := emailASCII(r); ok {
				emit(string(c), i, i+n)
			} else {
				emit(s[i:i+n], i, i+n)
			}
		}
		i += n
	}
	return b.String(), spans
}

// emailASCII：看起来像邮箱里的 ASCII 字符的写法。
func emailASCII(r rune) (byte, bool) {
	switch {
	case r >= 0xFF01 && r <= 0xFF5E: // 全角 ASCII（含 ＠、．、全角字母数字）
		return byte(r - 0xFEE0), true
	case r == 0xFE6B: // ﹫
		return '@', true
	case r == 0x3002, r == 0xFF61, r == 0xFE52: // 。｡﹒
		return '.', true
	}
	return 0, false
}

// emailNamedEntities 是认作邮箱字符的 HTML 命名实体。
var emailNamedEntities = map[string]byte{"commat": '@', "period": '.', "percnt": '%', "plus": '+', "hyphen": '-', "dash": '-',
	"lowbar": '_', "UnderBar": '_'}

// emailEntity：s 以一个代表邮箱字符（字母、数字、@、.、%、+、-、_）的 HTML 实体开头时，返回那个字符和实体的长度；
// 否则长度为 0。数字实体可以不带结尾的分号（浏览器照样认）。
func emailEntity(s string) (byte, int) {
	if len(s) < 3 || s[0] != '&' {
		return 0, 0
	}
	if s[1] == '#' {
		i, base := 2, 10
		if i < len(s) && (s[i] == 'x' || s[i] == 'X') {
			i, base = 3, 16
		}
		start, v := i, 0
		for i < len(s) && i-start < 8 {
			d := hexDigit(s[i])
			if d < 0 || d >= base {
				break
			}
			v = v*base + d
			i++
		}
		if i == start {
			return 0, 0
		}
		if i < len(s) && s[i] == ';' {
			i++
		}
		if v < 0x80 && emailByte(byte(v)) {
			return byte(v), i
		}
		return 0, 0
	}
	end := strings.IndexByte(s, ';')
	if end < 2 || end > 10 {
		return 0, 0
	}
	if c, ok := emailNamedEntities[s[1:end]]; ok {
		return c, end + 1
	}
	return 0, 0
}

func hexDigit(c byte) int {
	switch {
	case '0' <= c && c <= '9':
		return int(c - '0')
	case 'a' <= c && c <= 'f':
		return int(c-'a') + 10
	case 'A' <= c && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func emailByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("@.%+-_", c) >= 0
}

// LooksLikeEmail 报告 s（归一之后）里还有没有认得出的邮箱。RedactEmails 的结果一定是假。
func LooksLikeEmail(s string) bool {
	norm, _ := normalizeForEmails(s)
	return emailLike.MatchString(norm)
}
