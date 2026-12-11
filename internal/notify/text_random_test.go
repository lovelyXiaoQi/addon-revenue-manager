package notify

import (
	"fmt"
	"math/rand/v2"
	"net/url"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"arris/internal/netease"
)

// 处理外部文字（网易的作品名、状态、消息标题、审核意见、新闻）的几个函数，用随机生成的"不怀好意"的输入跑几万次：
// 任何输入都不 panic，结果满足它们各自声称的条件。随机种子固定，失败时打出输入，可以照着复现。

func u(c rune) string { return string(c) }

func raw(b ...byte) string { return string(b) }

// textPieces 是拼随机文字用的碎片：普通文字、标签和不成对的尖括号、完整和截断的转义、小写后字节数会变的字符
// （Ⱥ 变长，İ、开尔文符号变短）、多字节字符、组合字符、改变方向的字符、控制字符、各种空白、非法的 UTF-8。
var textPieces = []string{
	"a", "Z", "q", "0", "9", " ", "  ", "\t", "\n", "\r\n", "\x00", "\x1b[31m", "\x7f", "=", "\"", "'", "/",
	"<", ">", "</", "/>", "<p>", "</P>", "<br/>", "<BR >", "<b>", "</b>", "<script>", "</script>", "</SCRIPT >", "</script",
	"<style>", "</sTyLe>", "<scr", "ipt>", "<!--", "-->", "<a href=\"x\">", "<at user_id=\"all\"></at>", "< /script>",
	"&lt;", "&gt;", "&amp;", "&quot;", "&#60;", "&#x3e;", "&#x3C", "&lt", "&", "&#", "&#x", "&#1114112;", "&#0;",
	"&#x202e;", "&nbsp;", "&#xD800;",
	u(0x23a), u(0x2c65), u(0x130), u(0x131), u(0x212a), u(0x17f), u(0xdf), u(0x1e9e), u(0x3a3), u(0x3c2), u(0x1c5),
	u(0x2126), "齿轮", "工坊", "审核意见", u(0x1f600), "e" + u(0x301), u(0x301),
	u(0x202e), u(0x202a), u(0x2066), u(0x2069), u(0x200e), u(0x200f), u(0x61c), u(0x200b), u(0xfeff), u(0x200d), u(0x2060), u(0xad),
	u(0xa0), u(0x2028), u(0x2029), u(0x3000), u(0x85),
	u(0xfffd), raw(0xff), raw(0xfe), raw(0xc3), raw(0xe2, 0x80), raw(0xf0, 0x9f, 0x98), raw(0xed, 0xa0, 0x80), raw(0xc0, 0xaf),
	u(0xff1c), u(0xff1e), "…",
}

func randomText(r *rand.Rand, pieces []string, maxPieces int) string {
	var b strings.Builder
	for range r.IntN(maxPieces + 1) {
		b.WriteString(pieces[r.IntN(len(pieces))])
	}
	return b.String()
}

// isBidiControl：clean 要去掉的改变文字方向的字符。
func isBidiControl(r rune) bool {
	return r >= 0x202A && r <= 0x202E || r >= 0x2066 && r <= 0x2069 || r == 0x200E || r == 0x200F || r == 0x061C
}

// checkLine 检查 clean、plainText 的结果：checkSafe 之外，空白只有单个的半角空格，不在头尾。
func checkLine(s string) error {
	if err := checkSafe(s); err != nil {
		return err
	}
	if strings.Contains(s, "  ") || strings.HasPrefix(s, " ") || strings.HasSuffix(s, " ") {
		return fmt.Errorf("空白没有整理")
	}
	return nil
}

// checkSafe 检查一段排进消息里的文字：合法的 UTF-8；没有半角尖括号、控制字符（含换行，一段文字不能伪造出新的一行）、
// 改变方向的字符、零宽字符这类看不见的格式字符、U+FFFD；空白只有半角空格。
func checkSafe(s string) error {
	if !utf8.ValidString(s) {
		return fmt.Errorf("不是合法的 UTF-8")
	}
	for _, r := range s {
		switch {
		case r == '<' || r == '>':
			return fmt.Errorf("有半角尖括号")
		case unicode.IsControl(r):
			return fmt.Errorf("有控制字符 %U", r)
		case isBidiControl(r):
			return fmt.Errorf("有改变方向的字符 %U", r)
		case unicode.Is(unicode.Cf, r):
			return fmt.Errorf("有看不见的格式字符 %U", r)
		case unicode.IsSpace(r) && r != ' ':
			return fmt.Errorf("有别的空白 %U", r)
		case r == utf8.RuneError:
			return fmt.Errorf("有 U+FFFD")
		}
	}
	return nil
}

// noPanic 调 fn；panic 时报告是哪个输入。
func noPanic(t *testing.T, what string, input any, fn func()) {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("%s 在输入 %q 上 panic：%v", what, input, p)
		}
	}()
	fn()
}

func TestCleanAndPlainTextOnRandomInput(t *testing.T) {
	r := rand.New(rand.NewPCG(20261208, 1))
	const rounds = 30000
	for i := range rounds {
		in := randomText(r, textPieces, 40)
		max := r.IntN(120) // 0 = 不限
		for _, f := range []struct {
			name string
			fn   func(string, int) string
		}{{"clean", clean}, {"plainText", plainText}} {
			var out string
			noPanic(t, f.name, in, func() { out = f.fn(in, max) })
			if err := checkLine(out); err != nil {
				t.Fatalf("第 %d 次 %s(%q, %d) = %q：%v", i, f.name, in, max, out, err)
			}
			if n := utf8.RuneCountInString(out); max > 0 && n > max {
				t.Fatalf("第 %d 次 %s(%q, %d) 有 %d 个字，超过上限", i, f.name, in, max, n)
			}
		}
	}
}

// scrubPieces 是拼"带邮箱、带金额"的随机文字用的碎片。
var scrubPieces = []string{"someone", "a", "Z", "0", "1", "9", ".", "_", "%", "+", "-", "@", "%40", "example", ".com", " ", u(0xff20),
	u(0xfe6b), "&#64;", "&#x40;", "&commat;", u(0x200b), "¥", "￥", "$", "＄", "RMB", "cny", "人民币", "元", "美元", "万", ",", "，",
	u(0xff11), u(0xff0e), "旦", "年", "***", "收益", "发票", "\n", "<", "齿轮"}

// 补审 A、B、C：打完码（scrubExternal）的外部文字里再也认不出邮箱，金额（除了"元旦"这类词）也认不出；打两遍和一遍一样。
func TestScrubExternalOnRandomInput(t *testing.T) {
	r := rand.New(rand.NewPCG(20261208, 6))
	for i := range 30000 {
		in := randomText(r, scrubPieces, 16)
		var out string
		noPanic(t, "scrubExternal", in, func() { out = scrubExternal(in) })
		if netease.LooksLikeEmail(out) {
			t.Fatalf("第 %d 次 scrubExternal(%q) = %q：还认得出邮箱", i, in, out)
		}
		for _, m := range moneyLike.FindAllStringIndex(out, -1) {
			next, _ := utf8.DecodeRuneInString(out[m[1]:])
			if !strings.HasSuffix(out[m[0]:m[1]], "元") || !strings.ContainsRune(notMoneyAfterYuan, next) {
				t.Fatalf("第 %d 次 scrubExternal(%q) = %q：还认得出金额 %q", i, in, out, out[m[0]:m[1]])
			}
		}
		if again := scrubExternal(out); again != out {
			t.Fatalf("第 %d 次 scrubExternal(%q) = %q，再打一遍又变了：%q", i, in, out, again)
		}
	}
}

func TestTagNameAndEndTagOnRandomInput(t *testing.T) {
	r := rand.New(rand.NewPCG(20261208, 2))
	for i := range 30000 {
		in := randomText(r, textPieces, 8)
		var name string
		noPanic(t, "tagName", in, func() { name = tagName(in) })
		switch {
		case len(name) > len(in) || !strings.Contains(asciiLower(in), name):
			t.Fatalf("第 %d 次 tagName(%q) = %q：不是原文里的一段", i, in, name)
		case strings.ContainsAny(name, "ABCDEFGHIJKLMNOPQRSTUVWXYZ /\t\n\r"):
			t.Fatalf("第 %d 次 tagName(%q) = %q：有大写 ASCII 或分隔符", i, in, name)
		case utf8.ValidString(in) && !utf8.ValidString(name):
			t.Fatalf("第 %d 次 tagName(%q) = %q：切坏了字符", i, in, name)
		}
		// endTag / indexFoldASCII：下标落在原文的字符开头，那里确实是（只差 ASCII 大小写的）结束标签；和"先把 ASCII
		// 变小写再找"（字节位置不变）的结果一样。
		s := randomText(r, textPieces, 30)
		for _, tag := range []string{"script", "style"} {
			var j, k int
			noPanic(t, "endTag", s, func() { j, k = endTag(s, tag), indexFoldASCII(s, "</"+tag) })
			if want := strings.Index(asciiLower(s), "</"+tag); k != want {
				t.Fatalf("第 %d 次 indexFoldASCII(%q) = %d，want %d", i, s, k, want)
			}
			if j < 0 {
				continue
			}
			if !strings.HasPrefix(asciiLower(s[j:]), "</"+tag) || !utf8.RuneStart(s[j]) {
				t.Fatalf("第 %d 次 endTag(%q, %s) = %d：那里不是结束标签", i, s, tag, j)
			}
			if after := j + len(tag) + 2; after < len(s) && !strings.ContainsRune(">/ \t\n\r\f", rune(s[after])) {
				t.Fatalf("第 %d 次 endTag(%q, %s) = %d：标签名后面还有字", i, s, tag, j)
			}
		}
	}
}

// linkPieces 是拼随机网址用的碎片。
var linkPieces = []string{
	"https://", "http://", "https:", "javascript:", "//", "mc.163.com", "163.com", "x.netease.com", "netease.com", "evil.com",
	"163.com.evil.com", "evil163.com", ".", "/", "/news/1.html", "@", "user:pw@", ":8443", ":", "?", "#", "&", "=", "%", "%2",
	"%20", "%zz", "%E6%96%B0", "<", ">", "\"", "'", " ", "\t", "\n", "[", "]", "[::1]", "\\", "^", "`", "{", "|", "}",
	u(0x23a), u(0x212a), u(0x202e), "新闻", raw(0xff), raw(0xc3), "a", "Z", "0", "-", "_", "~", "!", "$", "(", ")", "*", "+", ",", ";",
}

func TestNewsLinkOnRandomInput(t *testing.T) {
	r := rand.New(rand.NewPCG(20261208, 3))
	accepted := 0
	for i := range 40000 {
		in := randomText(r, linkPieces, 10)
		if r.IntN(3) == 0 { // 多造一些像样的地址
			in = "https://" + []string{"mc.163.com", "163.com", "a.b.netease.com", "evil.com"}[r.IntN(4)] + randomText(r, linkPieces, 6)
		}
		var out string
		noPanic(t, "newsLink", in, func() { out = newsLink(in) })
		if out == "" {
			continue
		}
		accepted++
		if err := linkOK(out); out != in || err != nil {
			t.Fatalf("第 %d 次 newsLink(%q) = %q：%v", i, in, out, err)
		}
	}
	if accepted < 1000 {
		t.Fatalf("随机输入里能通过的太少（%d），测不到通过时的条件", accepted)
	}
}

// linkOK 检查 newsLink 声称的条件：https、网易的主机、没有用户名密码和端口、只有网址里允许直接出现的 ASCII 字符、
// 不长于 300 字节、没有空白、尖括号、引号。
func linkOK(s string) error {
	if len(s) > 300 {
		return fmt.Errorf("太长")
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c >= 0x7f || strings.IndexByte("<>\"\\^`{|}", c) >= 0 {
			return fmt.Errorf("有不该有的字符 %q", c)
		}
	}
	p, err := url.Parse(s)
	if err != nil {
		return err
	}
	host := strings.ToLower(p.Hostname())
	switch {
	case p.Scheme != "https":
		return fmt.Errorf("不是 https")
	case p.User != nil || p.Port() != "":
		return fmt.Errorf("带了用户名密码或端口")
	case !(host == "163.com" || host == "netease.com" || strings.HasSuffix(host, ".163.com") || strings.HasSuffix(host, ".netease.com")):
		return fmt.Errorf("主机 %q 不是网易的", host)
	}
	return nil
}

func TestTruncateRunesOnRandomInput(t *testing.T) {
	r := rand.New(rand.NewPCG(20261208, 4))
	for i := range 20000 {
		in := randomText(r, textPieces, 30)
		n := r.IntN(40)
		var out string
		noPanic(t, "truncateRunes", in, func() { out = truncateRunes(in, n) })
		if utf8.RuneCountInString(out) > n {
			t.Fatalf("第 %d 次 truncateRunes(%q, %d) = %q：超过上限", i, in, n, out)
		}
		if utf8.ValidString(in) && (!utf8.ValidString(out) || !strings.HasPrefix(in, out)) {
			t.Fatalf("第 %d 次 truncateRunes(%q, %d) = %q：应是原文的开头", i, in, n, out)
		}
	}
}

// 每一种通知（含不认识的种类）在随机内容上都排得出来、不 panic；标题、每一行、"该做什么"都是安全的一行（checkSafe），
// 不超过 maxLines 行；链接只能是平台自己的地址。
func TestRenderOnRandomItems(t *testing.T) {
	r := rand.New(rand.NewPCG(20261208, 5))
	kinds := []string{"future_kind", ""}
	for k := range specs {
		kinds = append(kinds, k)
	}
	text := func() string { return randomText(r, textPieces, 12) }
	num := func() int64 {
		return []int64{0, 1, -1, 41, 1 << 40, -(1 << 62), 1<<63 - 1, r.Int64N(1 << 34)}[r.IntN(8)]
	}
	for i := range 4000 {
		var items []Item
		for range 1 + r.IntN(25) {
			days := int(num() % 1000)
			it := Item{
				Kind: kinds[r.IntN(len(kinds))], AccountID: num(), AccountLabel: text(), ComponentID: num(), ComponentName: text(),
				ItemID: text(), Platform: []string{"pe", "pc", "", text()}[r.IntN(4)], PeriodID: num(), PeriodLabel: text(),
				PeriodStart: text(), PeriodEnd: text(), MemberID: num(), MemberName: text(), Reason: text(), Failures: int(num() % 100),
				Since: num(), Status: []string{"reject", "online", "reviewing", text()}[r.IntN(4)],
				StatusFrom: []string{"accept", "init", "self_test", text()}[r.IntN(4)], AccountLabels: []string{text(), text()},
				CycleDays: num(), LastPayment: text(), Deadline: text(), From: text(), To: text(), Orders: num(),
				ReasonAt: num(), ReviewCode: num(), MailType: []string{"system_notice", "income_notice", text()}[r.IntN(3)],
				MailTitle: text(), MailTime: num(), MailAccounts: []string{text(), text(), text()}, NewsTitle: text(), MailCount: int(num() % 1000),
				NewsSummary: text(), NewsLink: []string{"https://mc.163.com/a.html", text(), "https://evil.com/<x>"}[r.IntN(3)],
			}
			if r.IntN(2) == 0 {
				it.DaysLeft = &days
			}
			items = append(items, it)
		}
		kind := kinds[r.IntN(len(kinds))]
		n := Notification{Kind: kind, Items: items}
		var m Message
		noPanic(t, "Render", n, func() { m = Render(n, "https://arris.example.com") })
		lines := append([]string{m.Title}, m.Lines...)
		if m.Action != "" {
			lines = append(lines, m.Action)
		}
		for _, l := range lines {
			if err := checkSafe(l); err != nil {
				t.Fatalf("第 %d 次 %s：%q：%v\n内容：%+v", i, kind, l, err, items)
			}
		}
		if len(m.Lines) > maxLines || (m.Link != "" && !strings.HasPrefix(m.Link, "https://arris.example.com/")) {
			t.Fatalf("第 %d 次 %s：%d 行，链接 %q", i, kind, len(m.Lines), m.Link)
		}
	}
}
