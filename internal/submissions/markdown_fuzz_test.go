package submissions

import (
	"math/rand/v2"
	"strings"
	"testing"

	"arris/internal/localpack"
)

// 随机拼的 Markdown 过客户端转换、再过平台的过滤，一字不变（r8 评审对拍过 20 万组；这里 2 万组）；错误嵌套的样例也一样。
func TestClientMarkdownFuzz(t *testing.T) {
	pieces := []string{"*", "**", "***", "_", "a", "字", " ", "\n", "\n\n", "# ", "## ", "- ", "1. ", "* ", "<", ">", "&", "&amp;", "&lt;",
		"<b>", "</b>", "<script>", "[链接](javascript:alert(1))", "[x](", ")", "![图](详情图/a.png)", "![](b.png)", "](", "![", "\"", "'",
		"​", "‮", "<img src=x>", "`code`", "\t", "　", "<p>", "</p>", "<!--", "-->"}
	r := rand.New(rand.NewPCG(8, 88))
	for i := 0; i < 20000; i++ {
		var b strings.Builder
		for n := r.IntN(25); n > 0; n-- {
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		html, _ := localpack.MarkdownToHTML(b.String(), func(ref string) (int64, bool) { return 7, ref == "详情图/a.png" })
		if got := sanitizeInfo(html, map[int64]bool{7: true}, nil); got.HTML != html {
			t.Fatalf("%q\n→ %q\n→ %q", b.String(), html, got.HTML)
		}
	}
	for _, md := range []string{"x *a **b* c**", "**a *b** c*", "前 **粗 *斜** 尾*", "*a* **b**"} {
		html, _ := localpack.MarkdownToHTML(md, nil)
		if got := sanitizeInfo(html, nil, nil); got.HTML != html {
			t.Fatalf("%q → %q → %q", md, html, got.HTML)
		}
	}
}
