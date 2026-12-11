package submissions

import (
	"testing"

	"arris/internal/localpack"
)

// 命令行客户端把 Markdown 转成的详情 HTML 只含平台过滤器认的标签：再过一遍过滤，一字不变。
func TestClientMarkdownSurvivesSanitize(t *testing.T) {
	md := "# 标题 <script>x</script>\n\n**粗** 和 *斜*，[链接](https://e.com) & \"引号\" 'x'\n第二行\n\n- 一\n1. 二\n\n![图](详情图/a.png) 文字 ![](详情图/b.png)\n<b>不认</b>\r\n"
	html, missing := localpack.MarkdownToHTML(md, func(ref string) (int64, bool) { return 7, ref == "详情图/a.png" })
	if len(missing) != 1 || missing[0] != "详情图/b.png" {
		t.Fatalf("%v", missing)
	}
	if got := sanitizeInfo(html, map[int64]bool{7: true}, nil); got.HTML != html || !got.Visible {
		t.Fatalf("过滤后变了：\n%s\n%s", html, got.HTML)
	}
}
