package submissions

import (
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// 详情（form.info）的 HTML 在保存时过滤：用 golang.org/x/net/html 按浏览器的规则解析成树，再只把允许的东西重写出来，
// 不用正则。规则：
//
//   - 只留 p、span、img、br、strong、em、u（网易网页编辑器接受这几种，提交 <b> 会被拒；u 是真机的正文里在用的，
//     2026-12-09 的探测报告第二节）。b、i 换成 strong、em，别的元素（div、a、h1、table……）去掉标签、留下里面的文字和允许的元素；
//   - script、style、iframe、object、svg 这类连同里面的内容一起去掉（里面的文字不是给人看的）；注释、文档类型去掉；
//   - 属性一律去掉（style、class、on*、href……），只有 img 留 src，并且 src 只能是：ImageRef 的写法、指向这份提交自己的
//     详情插图；或者这份提交的网易现状正文里原本就有的那个地址（逐字相同，并且是 AllowedMediaURL：https、主机在
//     MediaHosts 里——更新类的提交预填的正文里是网易文件服务器上的图）。别的 img（别的外部地址、data:、别的提交的文件、
//     不存在的编号）整个去掉；
//   - 嵌套超过 maxDetailNesting 层的元素去掉标签、只留文字；
//   - 文字按 HTML 转义写出（& < > 三个），所以输出总是一段规整、闭合的 HTML。

// ImageRefPrefix 是详情里引用这份提交自己的详情插图的写法：<img src="arris-file:<文件编号>">。平台内部的写法，
// 往网易传时（2.4）换成文件服务器的地址；前端预览时换成 /api/submissions/{id}/files/{文件编号}/content。
const ImageRefPrefix = "arris-file:"

// ImageRef 是指向文件 id 的写法。
func ImageRef(id int64) string { return ImageRefPrefix + strconv.FormatInt(id, 10) }

// parseImageRef 认出 arris-file:<正整数>；别的返回 0。
func parseImageRef(src string) int64 {
	src = strings.TrimSpace(src)
	if len(src) <= len(ImageRefPrefix) || !strings.EqualFold(src[:len(ImageRefPrefix)], ImageRefPrefix) {
		return 0
	}
	digits := src[len(ImageRefPrefix):]
	if len(digits) > 18 || digits[0] == '0' {
		return 0
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0
		}
	}
	id, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0
	}
	return id
}

// droppedWithContent 是连同里面的内容一起去掉的元素。
var droppedWithContent = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Template: true, atom.Iframe: true, atom.Object: true, atom.Embed: true,
	atom.Noscript: true, atom.Noembed: true, atom.Noframes: true, atom.Textarea: true, atom.Title: true, atom.Xmp: true,
	atom.Select: true, atom.Option: true, atom.Head: true, atom.Meta: true, atom.Link: true, atom.Base: true,
	atom.Frame: true, atom.Frameset: true, atom.Plaintext: true, atom.Svg: true, atom.Math: true, atom.Applet: true,
	atom.Audio: true, atom.Video: true, atom.Canvas: true, atom.Form: true, atom.Input: true, atom.Button: true,
}

// kept 是留下的元素和它写出来的名字（b、i 换成 strong、em）。
var kept = map[atom.Atom]string{
	atom.P: "p", atom.Span: "span", atom.Strong: "strong", atom.Em: "em", atom.U: "u", atom.B: "strong", atom.I: "em",
}

// infoResult 是过滤的结果。
type infoResult struct {
	HTML    string  // 过滤后的 HTML
	Visible bool    // 有可见文字（空白、看不见的格式字符不算；插图不算）
	Images  []int64 // 引用了哪些详情插图（按出现的先后，可能重复）
	// Invalid：解析不了（golang.org/x/net/html 拒绝嵌套超过 512 层的 HTML）。这时 HTML 为空，调用方按不合格处理，不把
	// 原文留下，也不悄悄清空别人的详情。
	Invalid bool
}

// sanitizeInfo 过滤详情 HTML。images 是这份提交现有的详情插图（文件编号），不在里面的引用去掉；external 是认的外部图片地址
// （网易现状正文里有的），不在里面的、不是 AllowedMediaURL 的去掉。
func sanitizeInfo(raw string, images map[int64]bool, external map[string]bool) infoResult {
	var res infoResult
	if raw == "" {
		return res
	}
	body := &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}
	nodes, err := html.ParseFragment(strings.NewReader(raw), body)
	if err != nil {
		res.Invalid = true
		return res
	}
	var b strings.Builder
	type item struct {
		n     *html.Node
		close string // n 为 nil 时：要写出的结束标签
		depth int    // 已经写出的、包着它的元素有几层
	}
	var stack []item
	pushChildren := func(first *html.Node, depth int) {
		var kids []*html.Node
		for c := first; c != nil; c = c.NextSibling {
			kids = append(kids, c)
		}
		for i := len(kids) - 1; i >= 0; i-- {
			stack = append(stack, item{n: kids[i], depth: depth})
		}
	}
	for i := len(nodes) - 1; i >= 0; i-- {
		stack = append(stack, item{n: nodes[i]})
	}
	for len(stack) > 0 {
		it := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		n := it.n
		if n == nil {
			b.WriteString(it.close)
			continue
		}
		switch n.Type {
		case html.TextNode:
			if hasVisible(n.Data) {
				res.Visible = true
			}
			writeEscaped(&b, n.Data)
		case html.DocumentNode:
			pushChildren(n.FirstChild, it.depth)
		case html.ElementNode:
			if n.Namespace != "" || droppedWithContent[n.DataAtom] {
				continue // svg、math 里的、脚本样式这类：连同内容去掉
			}
			switch n.DataAtom {
			case atom.Br:
				b.WriteString("<br>")
				continue
			case atom.Img:
				for _, a := range n.Attr {
					if a.Namespace == "" && strings.EqualFold(a.Key, "src") {
						if id := parseImageRef(a.Val); id != 0 && images[id] {
							b.WriteString(`<img src="` + ImageRef(id) + `">`)
							res.Images = append(res.Images, id)
						} else if external[a.Val] && AllowedMediaURL(a.Val) {
							b.WriteString(`<img src="` + html.EscapeString(a.Val) + `">`)
						}
						break
					}
				}
				continue
			}
			name, ok := kept[n.DataAtom]
			if !ok || it.depth >= maxDetailNesting {
				pushChildren(n.FirstChild, it.depth) // 去掉标签，留下里面的
				continue
			}
			b.WriteString("<" + name + ">")
			stack = append(stack, item{close: "</" + name + ">"})
			pushChildren(n.FirstChild, it.depth+1)
		}
		// 注释、文档类型、解析错误留下的东西：去掉
	}
	res.HTML = b.String()
	return res
}

// hasVisible：有不是空白、不是看不见的格式字符（零宽空格、方向控制符……）的字。
func hasVisible(s string) bool {
	for _, r := range s {
		if !unicode.IsSpace(r) && !unicode.Is(unicode.Cf, r) && r != unicode.ReplacementChar && !unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// writeEscaped 把文字转义写出：只转 & < >（文字里的引号不用转），不让文字变成标签。
func writeEscaped(b *strings.Builder, s string) {
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case 0:
		default:
			b.WriteRune(r)
		}
	}
}
