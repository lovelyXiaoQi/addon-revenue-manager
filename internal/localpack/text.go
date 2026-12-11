package localpack

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"arris/internal/bjtime"
)

// ───── Markdown → 详情 HTML ─────
//
// 规则（草案 C.4）：段落 → <p>；**粗** → <strong>；*斜* → <em>；段落里的换行 → <br>；标题 → <p><strong>…</strong></p>；
// 列表项 → 每项一个 <p>，前面加"· "；图片 → <img src="arris-file:<编号>">（编号是先传成详情插图拿到的）；链接只留文字；
// 别的写法当文字（尖括号转义，所以不会带出别的标签）。产物只含平台过滤器认的标签，再过一遍过滤一字不变（测试守着）。

var (
	mdImage   = regexp.MustCompile(`!\[([^\]]*)\]\(([^)\s]+)\)`)
	mdLink    = regexp.MustCompile(`\[([^\]]*)\]\(([^)\s]*)\)`)
	mdBold    = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	mdItalic  = regexp.MustCompile(`\*([^*]+)\*`)
	mdHeading = regexp.MustCompile(`^#{1,6}\s+`)
	mdItem    = regexp.MustCompile(`^(\s*[-*+]\s+|\s*\d+[.)]\s+)`)
)

// MarkdownToHTML 把 Markdown（或纯文本）转成详情 HTML。image 把图片的路径换成文件编号（拿不到时这张图不写，路径记进
// missing）。
func MarkdownToHTML(md string, image func(ref string) (int64, bool)) (string, []string) {
	var out strings.Builder
	var missing []string
	var para []string
	flush := func() {
		if len(para) > 0 {
			out.WriteString("<p>" + strings.Join(para, "<br>") + "</p>")
			para = nil
		}
	}
	inline := func(s string) string {
		var b strings.Builder
		last := 0
		for _, m := range mdImage.FindAllStringSubmatchIndex(s, -1) {
			b.WriteString(inlineText(s[last:m[0]]))
			ref := s[m[4]:m[5]]
			if id, ok := image(ref); ok {
				b.WriteString(`<img src="arris-file:` + strconv.FormatInt(id, 10) + `">`)
			} else {
				missing = append(missing, ref)
			}
			last = m[1]
		}
		b.WriteString(inlineText(s[last:]))
		return b.String()
	}
	for _, line := range strings.Split(strings.ReplaceAll(md, "\r", ""), "\n") {
		t := strings.TrimRight(line, " \t")
		switch {
		case strings.TrimSpace(t) == "":
			flush()
		case mdHeading.MatchString(t):
			flush()
			out.WriteString("<p><strong>" + inline(mdHeading.ReplaceAllString(t, "")) + "</strong></p>")
		case mdItem.MatchString(t):
			flush()
			out.WriteString("<p>· " + inline(mdItem.ReplaceAllString(t, "")) + "</p>")
		default:
			para = append(para, inline(strings.TrimSpace(t)))
		}
	}
	flush()
	return out.String(), missing
}

// textEscaper 只转义 &、<、>（引号照写：平台的过滤器输出文字时也是这样，转换结果再过一遍过滤一字不变）。
var textEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// inlineText 是一段不含图片的文字：先转义，再认粗体、斜体，链接只留文字。
func inlineText(s string) string {
	s = mdLink.ReplaceAllString(s, "$1")
	s = textEscaper.Replace(s)
	s = mdBold.ReplaceAllString(s, "<strong>$1</strong>")
	return mdItalic.ReplaceAllString(s, "<em>$1</em>")
}

// ───── 折扣的人话 ─────

// DiscountSegment 是一段折扣：北京日期的整天（含两端）和折扣（60 是六折）。
type DiscountSegment struct {
	From, To bjtime.Day
	Discount int
}

var discountRe = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})\s*~\s*(\d{4}-\d{2}-\d{2})\s+(\d{1,3})$`)

// ParseDiscount 认人话写的折扣："2026-12-20~2026-12-26 85"，几段用分号、逗号或换行隔开；空串是不打折。只做换算和显然的
// 格式检查，值合不合规（档位、最低折扣、日子）由平台在提交审批时说。
func ParseDiscount(text string) ([]DiscountSegment, error) {
	var out []DiscountSegment
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return r == ';' || r == '；' || r == ',' || r == '，' || r == '\n' }) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		m := discountRe.FindStringSubmatch(part)
		if m == nil {
			return nil, fmt.Errorf("折扣 %q 的写法不对（例：2026-12-20~2026-12-26 85）", part)
		}
		from, err1 := bjtime.Parse(m[1])
		to, err2 := bjtime.Parse(m[2])
		d, _ := strconv.Atoi(m[3])
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("折扣 %q 的日期不对", part)
		}
		if to < from {
			return nil, fmt.Errorf("折扣 %q 的结束早于开始", part)
		}
		out = append(out, DiscountSegment{From: from, To: to, Discount: d})
	}
	return out, nil
}

// DiscountForm 是资料里的 discount：[{begin_at, end_at, discount, vip_discount}]，开始是那天北京时间 0 点、结束是 23:59:59。
func DiscountForm(segs []DiscountSegment) json.RawMessage {
	list := []map[string]int64{}
	for _, s := range segs {
		list = append(list, map[string]int64{"begin_at": s.From.Start().Unix(), "end_at": s.To.AddDays(1).Start().Unix() - 1,
			"discount": int64(s.Discount), "vip_discount": int64(s.Discount)})
	}
	b, _ := json.Marshal(list)
	return b
}

// DiscountText 把资料里的 discount 写回人话（认不出的段写原样的秒数）。
func DiscountText(raw json.RawMessage) string {
	var list []struct {
		BeginAt  int64 `json:"begin_at"`
		EndAt    int64 `json:"end_at"`
		Discount int64 `json:"discount"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return ""
	}
	var parts []string
	for _, s := range list {
		from := bjtime.Of(unix(s.BeginAt))
		to := bjtime.Of(unix(s.EndAt))
		parts = append(parts, fmt.Sprintf("%s~%s %d", from, to, s.Discount))
	}
	return strings.Join(parts, "; ")
}

// ───── 清单 arris.json ─────

// Manifest 是素材目录里的清单：只存资料和编号，不存令牌、不存平台地址以外的凭据。写回时保留不认识的键。
type Manifest struct {
	Account     string                     `json:"account,omitempty"`
	Platform    string                     `json:"platform,omitempty"`
	Kind        string                     `json:"kind,omitempty"`
	Listing     string                     `json:"listing,omitempty"`
	Fields      map[string]json.RawMessage `json:"fields,omitempty"`
	Submissions []ManifestSubmission       `json:"submissions,omitempty"`
	extra       map[string]json.RawMessage
}

// ManifestSubmission 是清单里记的一份提交。
type ManifestSubmission struct {
	ID int64  `json:"id"`
	At string `json:"at"`
}

var manifestKeys = []string{"account", "platform", "kind", "listing", "fields", "submissions"}

// LoadManifest 读素材目录里的 arris.json；没有时返回空的。
func LoadManifest(dir string) (*Manifest, error) {
	data, err := ReadFile(dir, "arris.json", maxTextBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "不存在") {
			return &Manifest{}, nil
		}
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("arris.json 不是合规的 JSON：%v", err)
	}
	_ = json.Unmarshal(data, &m.extra)
	for _, k := range manifestKeys {
		delete(m.extra, k)
	}
	return &m, nil
}

// SaveManifest 把清单写回素材目录（关在目录里），不认识的键原样保留。
func SaveManifest(dir string, m *Manifest) error {
	out := map[string]json.RawMessage{}
	for k, v := range m.extra {
		out[k] = v
	}
	known, _ := json.Marshal(m)
	var km map[string]json.RawMessage
	_ = json.Unmarshal(known, &km)
	for k, v := range km {
		out[k] = v
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.OpenFile("arris.json", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
