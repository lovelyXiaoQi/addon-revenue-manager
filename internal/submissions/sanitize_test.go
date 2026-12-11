package submissions

import (
	"math/rand/v2"
	"strings"
	"testing"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// 现状正文里的网易图片地址（测试用）：前三个合规，后面几个故意放进"认的地址"里，过滤时照样要去掉（AllowedMediaURL 再核一遍）。
const (
	netImg      = "https://x19.fp.ps.netease.com/file/5f0a/abc.png"
	netImgQuery = "https://x19.fp.ps.netease.com/file/b.jpg?x=1&y=2"
	netImgOther = "https://x19.fp.ps.netease.com/file/other.png" // 合规，但不在这份提交的现状里
)

var externalForTest = map[string]bool{
	netImg: true, netImgQuery: true,
	"//x19.fp.ps.netease.com/file/a.png":                 true,
	"https://x19.fp.ps.netease.com.evil.example/a.png":   true,
	"https://user@x19.fp.ps.netease.com/a.png":           true,
	"http://x19.fp.ps.netease.com/a.png":                 true,
	"javascript:alert(1)":                                true,
	"https://x19.fp.ps.netease.com:8443/a.png":           true,
	"https://X19.FP.PS.NETEASE.COM/a.png":                true,
	"https://x19.fp.ps.netease.com\\@evil.example/a.png": true,
}

// 详情 HTML 的过滤：只留 p、span、img、br、strong、em、u；属性一律去掉，img 只留指向这份提交自己的详情插图的 src、或者这份
// 提交的网易现状正文里原本就有的网易图片地址。
func TestSanitizeInfo(t *testing.T) {
	images := map[int64]bool{7: true, 12: true}
	cases := []struct {
		name, in, want string
		visible        bool
	}{
		{"空", "", "", false},
		{"允许的标签原样", "<p>甲<strong>乙</strong><em>丙</em><span>丁</span><br>戊</p>", "<p>甲<strong>乙</strong><em>丙</em><span>丁</span><br>戊</p>", true},
		{"b、i 换成 strong、em", "<b>粗</b><i>斜</i>", "<strong>粗</strong><em>斜</em>", true},
		{"script 连同内容去掉", `<p>前</p><script>alert(1)</script><p>后</p>`, "<p>前</p><p>后</p>", true},
		{"style 元素连同内容去掉", `<style>p{color:red}</style>字`, "字", true},
		{"属性全去掉", `<p style="color:red" class="x" onclick="evil()" id="a">字</p>`, "<p>字</p>", true},
		{"onerror 的 img 去掉属性、src 不对整个去掉", `<img src="x" onerror="alert(1)">`, "", false},
		{"javascript: 的链接只留文字", `<a href="javascript:alert(1)">点我</a>`, "点我", true},
		{"别的元素去掉标签留文字", `<div><h1>标题</h1><table><tr><td>格</td></tr></table></div>`, "标题格", true},
		{"嵌套", "<p><span><strong><em>深</em></strong></span></p>", "<p><span><strong><em>深</em></strong></span></p>", true},
		{"未闭合的补上", "<p><strong>没闭合", "<p><strong>没闭合</strong></p>", true},
		{"错乱的嵌套按浏览器的规则理顺", "<strong><p>甲</strong>乙</p>", "<strong></strong><p><strong>甲</strong>乙</p>", true},
		{"自己的插图留下（大小写不敏感，去掉空白）", `<p><img src=" ARRIS-FILE:7 " alt="x" width="10"></p>`, `<p><img src="arris-file:7"></p>`, false},
		{"外部地址的插图去掉", `<img src="https://evil.example.com/a.png">`, "", false},
		{"data: 的插图去掉", `<img src="data:image/png;base64,AAAA">`, "", false},
		{"别人的文件编号去掉", `<img src="arris-file:8">`, "", false},
		{"编号写法不对的去掉", `<img src="arris-file:07"><img src="arris-file:7x"><img src="arris-file:">`, "", false},
		{"文字转义", `1 &lt; 2 &amp;&amp; "引号" 'x'`, `1 &lt; 2 &amp;&amp; "引号" 'x'`, true},
		{"注释去掉", "<!-- 注释 -->字", "字", true},
		{"svg 里的东西整个去掉", `<svg><script>alert(1)</script><text>字</text></svg>`, "", false},
		{"iframe 去掉", `<iframe src="https://x"></iframe>`, "", false},
		{"只有空白和零宽字符不算可见", "<p>  ​\n</p>", "<p>  ​\n</p>", false},
		{"只有插图不算可见", `<img src="arris-file:12">`, `<img src="arris-file:12">`, false},
		{"标签名大小写", "<P><STRONG>大写</STRONG></P>", "<p><strong>大写</strong></p>", true},
		// 按 HTML5 的规则，<p<script> 是一个叫 p<script 的元素（不认识的，去掉标签留文字）。
		{"破坏性的写法", `<p<script>x</script>>"><img/src=x onerror=alert(1)//`, `x&gt;"&gt;`, true},
		{"u 留下", "<p><u>下划线</u></p>", "<p><u>下划线</u></p>", true},
		{"现状里的网易图片留下", `<p><img src="` + netImg + `" style="width:1px"></p>`, `<p><img src="` + netImg + `"></p>`, false},
		{"地址里的 & 转义写出", `<img src="` + netImgQuery + `">`, `<img src="https://x19.fp.ps.netease.com/file/b.jpg?x=1&amp;y=2">`, false},
		{"现状里没有的网易地址去掉", `<img src="` + netImgOther + `">`, "", false},
		{"地址不逐字相同（前后带空白）去掉", `<img src=" ` + netImg + `">`, "", false},
		{"协议相对的地址去掉", `<img src="//x19.fp.ps.netease.com/file/a.png">`, "", false},
		{"主机像但不是", `<img src="https://x19.fp.ps.netease.com.evil.example/a.png">`, "", false},
		{"带用户名的地址", `<img src="https://user@x19.fp.ps.netease.com/a.png">`, "", false},
		{"http 的地址", `<img src="http://x19.fp.ps.netease.com/a.png">`, "", false},
		{"javascript: 的地址", `<img src="javascript:alert(1)">`, "", false},
		{"带端口的地址", `<img src="https://x19.fp.ps.netease.com:8443/a.png">`, "", false},
		{"主机大写的地址", `<img src="https://X19.FP.PS.NETEASE.COM/a.png">`, "", false},
		{"反斜杠的地址", `<img src="https://x19.fp.ps.netease.com\@evil.example/a.png">`, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := sanitizeInfo(c.in, images, externalForTest)
			if got.HTML != c.want || got.Visible != c.visible {
				t.Fatalf("sanitizeInfo(%q)\n got %q visible=%v\nwant %q visible=%v", c.in, got.HTML, got.Visible, c.want, c.visible)
			}
			// 过滤的结果再过滤一遍不变（输出总是规整的）。
			if again := sanitizeInfo(got.HTML, images, externalForTest); again.HTML != got.HTML {
				t.Fatalf("再过滤一遍变了：%q → %q", got.HTML, again.HTML)
			}
		})
	}
}

// 很深的嵌套：超过 maxDetailNesting 层的去掉标签、只留文字；解析器不接受的（超过 512 层）标成不合格，不悄悄清空。
func TestSanitizeInfoDeepNesting(t *testing.T) {
	in := strings.Repeat("<span>", 300) + "深" + strings.Repeat("</span>", 300)
	got := sanitizeInfo(in, nil, nil)
	if n := strings.Count(got.HTML, "<span>"); n != maxDetailNesting || got.Invalid {
		t.Fatalf("留下了 %d 层，want %d", n, maxDetailNesting)
	}
	if !strings.Contains(got.HTML, "深") || !got.Visible {
		t.Fatalf("文字应留下：%q", got.HTML[:80])
	}
	if again := sanitizeInfo(got.HTML, nil, nil); again.HTML != got.HTML {
		t.Fatal("再过滤一遍应不变")
	}
	deep := sanitizeInfo(strings.Repeat("<span>", 5000)+"深", nil, nil)
	if !deep.Invalid || deep.HTML != "" {
		t.Fatalf("太深的应标成不合格：%+v", deep.Invalid)
	}
	_, _, _, err := normalizeForm(Form{FieldInfo: []byte(`"` + strings.Repeat("<span>", 600) + `"`)}, formEnv{})
	wantCode(t, err, "bad_info")
}

func TestImageRefsCollected(t *testing.T) {
	got := sanitizeInfo(`<img src="arris-file:12"><p><img src="arris-file:7"></p><img src="arris-file:9">`, map[int64]bool{7: true, 12: true}, nil)
	if len(got.Images) != 2 || got.Images[0] != 12 || got.Images[1] != 7 {
		t.Fatalf("引用：%v", got.Images)
	}
}

// 性质：随便拼出来的 HTML，过滤后再按浏览器的规则解析，只剩白名单里的元素，属性只有 img 的 src，src 只是认的插图或认的网易地址；
// 再过滤一遍不变。
func TestSanitizeInfoProperties(t *testing.T) {
	pieces := []string{"<p>", "</p>", "<span>", "</span>", "<strong>", "</strong>", "<em>", "</em>", "<u>", "</u>", "<b>", "</b>", "<i>",
		"<br>", "<div>", "</div>", "<a href=\"javascript:x\">", "</a>", "<script>", "</script>", "<style>", "<svg>", "</svg>", "<!--", "-->",
		"<img src=\"arris-file:7\">", "<img src=\"arris-file:8\">", "<img src=\"" + netImg + "\">", "<img src=\"" + netImgQuery + "\">",
		"<img src=\"" + netImgOther + "\">", "<img src=\"//x19.fp.ps.netease.com/a.png\">", "<img src=\"https://user@x19.fp.ps.netease.com/a\">",
		"<img src=x onerror=alert(1)>", "字", "&amp;", "&lt;", "<", ">", "\"", "'", " ", "\n", "<p style=\"x\" onclick=\"y\">", "<u class=\"z\">",
		"<table><tr><td>", "<template>", "<textarea>", "<img/src=\"" + netImg + "\">", "<IMG SRC=\"" + netImg + "\">"}
	allowed := map[string]bool{"p": true, "span": true, "strong": true, "em": true, "u": true, "br": true, "img": true}
	images := map[int64]bool{7: true}
	r := rand.New(rand.NewPCG(7, 11))
	for i := 0; i < 3000; i++ {
		var b strings.Builder
		for n := r.IntN(30); n > 0; n-- {
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		got := sanitizeInfo(b.String(), images, externalForTest)
		if got.Invalid {
			continue
		}
		nodes, err := html.ParseFragment(strings.NewReader(got.HTML), &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body})
		if err != nil {
			t.Fatal(err)
		}
		var walk func(n *html.Node)
		walk = func(n *html.Node) {
			switch n.Type {
			case html.ElementNode:
				if !allowed[n.Data] || n.Namespace != "" {
					t.Fatalf("留下了 <%s>：%q → %q", n.Data, b.String(), got.HTML)
				}
				for _, a := range n.Attr {
					ok := n.Data == "img" && a.Key == "src" && (a.Val == "arris-file:7" || a.Val == netImg || a.Val == netImgQuery)
					if !ok {
						t.Fatalf("留下了属性 %s=%q：%q → %q", a.Key, a.Val, b.String(), got.HTML)
					}
				}
			case html.CommentNode, html.DoctypeNode:
				t.Fatalf("留下了注释：%q", got.HTML)
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
		for _, n := range nodes {
			walk(n)
		}
		if again := sanitizeInfo(got.HTML, images, externalForTest); again.HTML != got.HTML {
			t.Fatalf("再过滤一遍变了：%q → %q", got.HTML, again.HTML)
		}
	}
}

// 现状正文里取图片地址：只取合规的网易地址、去重、按出现的先后。
func TestInfoImageURLs(t *testing.T) {
	got := infoImageURLs(`<p><img src="` + netImg + `"><img src="https://evil.example/a.png"><img src="` + netImg + `"></p><img src="` + netImgQuery + `">`)
	if strings.Join(got, " ") != netImg+" "+netImgQuery {
		t.Fatalf("%v", got)
	}
	if got := infoImageURLs(""); got == nil || len(got) != 0 {
		t.Fatalf("%v", got)
	}
}
