package netease

import (
	"fmt"
	"strings"
	"time"
)

// Text 把报告写成给人看的中文。每项先给结论，再用“意思是”说明它对平台意味着什么，最后列依据。
// 方括号里的〔6.x〕对应交接文档 handoff-netease.md 第 6 节的第几个问题，给开发方对照用。
func (r *DiagnoseReport) Text() string {
	w := &reportWriter{}
	switch {
	case r.Cookie != nil:
		w.cookie(r)
	case r.Login != nil:
		w.login(r)
	}
	w.mismatches(r.Mismatches)
	w.requests(r)
	if r.Scrubbed > 0 {
		w.blank()
		w.line(0, fmt.Sprintf("注意：收尾检查时在报告里发现 %d 处疑似敏感内容，已经替换成 ***。这说明工具本身有缺陷，请告诉开发方（报告仍然可以发）。", r.Scrubbed))
	}
	return w.b.String()
}

type reportWriter struct {
	b       strings.Builder
	section int
	item    int
}

func (w *reportWriter) line(indent int, s string) {
	w.b.WriteString(strings.Repeat("  ", indent))
	w.b.WriteString(s)
	w.b.WriteByte('\n')
}

func (w *reportWriter) blank() { w.b.WriteByte('\n') }

var chineseNumerals = []string{"一", "二", "三", "四", "五", "六", "七", "八", "九", "十",
	"十一", "十二", "十三", "十四", "十五", "十六", "十七", "十八", "十九", "二十"}

func (w *reportWriter) heading(title string) {
	w.blank()
	n := fmt.Sprint(w.section + 1)
	if w.section < len(chineseNumerals) {
		n = chineseNumerals[w.section]
	}
	w.section++
	w.item = 0
	w.line(0, n+"、"+title)
}

// finding 写一条结论：结论一句、“意思是”一句，再列依据。
func (w *reportWriter) finding(conclusion, meaning string, details ...string) {
	w.item++
	w.line(1, fmt.Sprintf("%d. %s", w.item, conclusion))
	if meaning != "" {
		w.line(2, "意思是："+meaning)
	}
	for _, d := range details {
		if d != "" {
			w.line(2, "· "+d)
		}
	}
}

// fact 写一条没有结论的事实（依据、背景）。
func (w *reportWriter) fact(s string) {
	if s != "" {
		w.line(1, "· "+s)
	}
}

// ───────────────────────── 格式化 ─────────────────────────

func seconds(d time.Duration) string {
	switch {
	case d <= 0:
		return "0 秒"
	case d < 10*time.Second:
		return fmt.Sprintf("%.2f 秒", d.Seconds())
	case d < 10*time.Minute:
		return fmt.Sprintf("%.1f 秒", d.Seconds())
	}
	return fmt.Sprintf("%.0f 分钟", d.Minutes())
}

func age(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%.0f 小时", d.Hours())
	}
	return fmt.Sprintf("%.1f 天", d.Hours()/24)
}

func counts(list []ValueCount) string {
	if len(list) == 0 {
		return "（没有）"
	}
	parts := make([]string, len(list))
	for i, v := range list {
		parts[i] = fmt.Sprintf("%s×%d", v.Value, v.Count)
	}
	return strings.Join(parts, "、")
}

func fieldsText(fields []FieldType) string {
	if len(fields) == 0 {
		return "（没有）"
	}
	parts := make([]string, len(fields))
	for i, f := range fields {
		s := f.Name + "（" + counts(f.Kinds)
		if f.Missing > 0 {
			s += fmt.Sprintf("；%d 条没有", f.Missing)
		}
		parts[i] = s + "）"
	}
	return strings.Join(parts, "、")
}

func names(list []string) string {
	if len(list) == 0 {
		return "（没有）"
	}
	return strings.Join(list, "、")
}

// resultText 说一次调用的结果：成功（HTTP 200，status="ok"）或 失败：原因（HTTP 500）。
func resultText(r CallResult) string {
	if !r.Tried {
		if r.Problem != "" {
			return r.Problem
		}
		return "没做"
	}
	var meta []string
	if r.HTTPStatus != 0 {
		meta = append(meta, fmt.Sprintf("HTTP %d", r.HTTPStatus))
	}
	if r.Status != "" {
		meta = append(meta, "status="+r.Status)
	}
	m := ""
	if len(meta) > 0 {
		m = "（" + strings.Join(meta, "，") + "）"
	}
	if r.OK {
		return "成功" + m
	}
	return "失败" + m + "：" + r.Problem
}

func countText(count int64, has bool) string {
	if !has {
		return "回复里没有 count"
	}
	return fmt.Sprintf("count=%d", count)
}

// ───────────────────────── Cookie 模式 ─────────────────────────

func (w *reportWriter) cookie(r *DiagnoseReport) {
	cd := r.Cookie
	w.heading("输入和登录状态")
	if cd.Input != "" {
		w.fact("输入：" + cd.Input)
	}
	w.fact(fmt.Sprintf("会话里有 %d 个 Cookie（只列名字和域，不含值）：%s", len(cd.Cookies), names(cd.Cookies)))
	w.fact("探测时冒充的浏览器：" + r.UserAgent)
	switch {
	case cd.LoggedIn:
		meaning := "这份会话是有效的登录状态，后面的检查都用它做。"
		if cd.InputAge > 0 {
			meaning += "会话文件是约 " + age(cd.InputAge) + "前保存的，说明会话至少能活这么久（网易也可能在中途换过 Cookie）。"
		}
		w.finding("会话有效：开发者平台的账号信息接口认它。", meaning)
	case cd.Stopped != "":
		w.finding("没能继续："+cd.Stopped+"。", stopMeaning(cd))
		return
	default:
		w.finding("账号信息接口没有回成功，但也没说没登录："+resultText(cd.Account.Full)+"。", "还不能确定会话是否有效；后面的检查照常做了，结果仅供参考。")
	}
	w.account(cd)
	w.rotation(cd)
	w.lists(cd)
	w.listParams(cd)
	w.java(cd)
	w.overlap(cd)
	w.orders(cd)
	w.shipFilter(cd)
	w.mailbox(cd)
	w.review(cd)
	w.announcements(cd)
	w.facts(cd)
	if cd.Stopped != "" {
		w.blank()
		w.line(0, "提前结束："+cd.Stopped+"。")
	}
}

func stopMeaning(cd *CookieDiagnosis) string {
	switch {
	case strings.HasPrefix(cd.Stopped, "Cookie 已经失效"):
		return "粘贴的 Cookie 或保存的会话已经过期了。请重新在浏览器里登录开发者平台后再复制一次 Cookie，或者用登录模式重新登录，然后再跑一次。"
	case strings.HasPrefix(cd.Stopped, "连不上"):
		return "这台电脑连不上网易的服务器（网络问题、代理或防火墙）。请检查网络后再跑一次。"
	case strings.Contains(cd.Stopped, "NTES_SESS"):
		return "复制的 Cookie 不完整。请按说明从浏览器的“网络”面板里复制发往 mc-launcher.webapp.163.com 的请求的 Cookie。"
	}
	return "这次没测出结论，可以再跑一次。"
}

func (w *reportWriter) account(cd *CookieDiagnosis) {
	a := cd.Account
	w.heading("账号信息接口（users/me）只带 NTES_SESS 行不行〔6.3〕")
	w.finding("带上全部 Cookie 调用："+resultText(a.Full)+"。", "", "这次实际带出的 Cookie："+names(a.FullSent))
	sess := a.SessOnly
	switch {
	case sess.OK:
		w.finding("只带 NTES_SESS 一个 Cookie 调用："+resultText(sess)+"。",
			"开发者平台只认 NTES_SESS；平台保存会话时有它就够了，其他 Cookie 不是必需的（带上也没坏处）。",
			"这次实际带出的 Cookie："+names(a.SessOnlySent))
	case sess.NotLoggedIn:
		w.finding("只带 NTES_SESS 一个 Cookie 调用：网易说没有登录。",
			"光有 NTES_SESS 不够，还得带上别的 Cookie。平台现在是按浏览器的规则把同域的 Cookie 都带上的，这样做是对的；粘贴 Cookie 时也要整串粘贴。",
			"这次实际带出的 Cookie："+names(a.SessOnlySent))
	default:
		w.finding("只带 NTES_SESS 一个 Cookie 调用："+resultText(sess)+"。", "这一项没测出结论。")
	}
	if len(a.Fields) > 0 {
		w.fact("账号信息回复 data 里的字段（类型×条数）：" + fieldsText(a.Fields))
	}
}

func (w *reportWriter) rotation(cd *CookieDiagnosis) {
	rot := cd.Rotation
	w.heading("网易会不会在接口回复里换 Cookie〔6.11〕")
	var changes []string
	for _, c := range rot.Changes {
		changes = append(changes, fmt.Sprintf("%s（%s）%s %d 次", c.Name, c.Domain, c.Kind, c.Times))
	}
	evidence := fmt.Sprintf("%d 个回复里有 %d 个带 Set-Cookie", rot.Responses, rot.WithSetCookie)
	switch {
	case rot.SessRotated:
		w.finding("会换：网易在回复里换了 NTES_SESS 的值。",
			"平台每次调用开发者平台后都要看会话有没有变（本包的 Session.Changed），变了就重新存一次，否则存下的旧 Cookie 可能很快失效。"+
				"另外，浏览器里那份 Cookie 也可能因此失效，需要时重新登录即可。",
			evidence, "Set-Cookie 明细："+names(changes))
	case rot.WithSetCookie > 0:
		w.finding("网易在回复里设置了 Cookie，但 NTES_SESS 没有换。",
			"会话本身不会因为调接口而变旧；本包会把这些 Cookie 收进会话，会话变了照样重新存一次即可。",
			evidence, "Set-Cookie 明细："+names(changes))
	default:
		w.finding("这次没有：所有回复都没带 Set-Cookie。",
			"调接口不会让存下的会话变旧（至少这次没有）；会话的有效期要靠隔几天再跑一次来估计。", evidence)
	}
	if rot.SessionChanged {
		w.fact("探测结束时会话和开始时不一样了，工具已经按平台的做法处理（见终端提示）。")
	}
}

func (w *reportWriter) lists(cd *CookieDiagnosis) {
	w.heading("作品列表：一次要全（span=114514）的写法〔6.6〕")
	for _, l := range []ListCheck{cd.PE, cd.PC} {
		w.list(l)
	}
}

func platformName(p string) string {
	switch p {
	case "pe":
		return "手机版"
	case "pc":
		return "电脑版"
	}
	return p
}

func (w *reportWriter) list(l ListCheck) {
	name := fmt.Sprintf("%s（%s 段）", platformName(l.Platform), l.Segment)
	if !l.Tried {
		w.finding(name+"："+resultText(l.CallResult)+"。", "")
		return
	}
	if !l.OK && !l.HasCount && l.FirstPage == 0 && len(l.Fields) == 0 {
		w.finding(name+"："+resultText(l.CallResult)+"。", "这个平台的作品列表这次没拿到，和它有关的比较都做不了。")
		return
	}
	head := fmt.Sprintf("%s：%s，%s，第一页给了 %d 条；本包的 ListItems 一共请求了 %d 页，",
		name, resultText(l.CallResult), countText(l.Count, l.HasCount), l.FirstPage, l.Pages)
	if l.OK {
		head += fmt.Sprintf("最后交出 %d 个作品。", l.Items)
	} else {
		head += fmt.Sprintf("这几页里一共有 %d 个不同的作品。", l.Distinct)
	}
	var conclusion, meaning string
	switch {
	case l.Incomplete:
		conclusion = fmt.Sprintf("结论：被截断了，而且往后翻拿到的全是前面出现过的作品，只拿到 %d 个，拿不全。", l.Distinct)
		meaning = "网易多半不认 start 参数。本包这时报“作品列表不完整”，不交出残缺的列表（不然平台会把没拿到的作品当成已下架），" +
			"所以这个平台的作品列表要等这个问题解决才能更新。"
	case l.OK && l.EndedOnEmptyPage && l.HasCount && int64(l.Items) < l.Count:
		conclusion = fmt.Sprintf("结论：翻到空页就停了，只拿到 %d 个作品，比 count 少。", l.Items)
		meaning = "count 可能多算了（比如把 item_id 为空的行也算上），也可能翻页途中列表变短了；本包遇到空页不报错、交出已经拿到的。"
	case l.HasCount && int64(l.FirstPage) < l.Count && l.OK:
		conclusion = fmt.Sprintf("结论：被截断了（网易一次最多给 %d 条），本包翻页拿全了。", l.FirstPage)
		meaning = "span=114514 不能一次要全，但 start 翻页有效，平台能拿全这个平台的作品（要多发几个请求）。"
	case l.HasCount && int64(l.FirstPage) < l.Count:
		conclusion = fmt.Sprintf("结论：被截断了（网易一次最多给 %d 条），翻页时出错了。", l.FirstPage)
		meaning = "span=114514 不能一次要全，平台要靠翻页（start）才能拿全；翻页参数是否有效见下一节。"
	case l.HasCount && int64(l.FirstPage) == l.Count:
		conclusion = "结论：写法被接受，count 和实际条数一致。"
		meaning = "“一次要全”的写法现在还能用，平台一次请求就能拿到这个平台的全部作品。"
	case !l.HasCount && l.OK:
		conclusion = "结论：回复里没有 count，没法核对是否拿全。"
	default:
		conclusion = "结论：没拿到可以核对的回复。"
	}
	w.finding(head+conclusion, meaning,
		"作品条目里的字段（类型×条数）："+fieldsText(l.Fields),
		"data 里的字段："+fieldsText(l.DataFields),
		"status 的取值（括号里是参考实现里的说法）："+statusCounts(l.Statuses),
		optional("item_real_status 的取值：", counts(l.RealStatuses), len(l.RealStatuses) > 0),
		"price_type 的取值："+counts(l.PriceTypes),
		optional("pri_type 的取值：", counts(l.PriTypes), len(l.PriTypes) > 0),
		optional("sync_pc_flag 的取值：", counts(l.SyncFlags), len(l.SyncFlags) > 0),
		"item_id 的类型："+counts(l.IDKinds)+"；位数："+counts(l.IDLengths)+"；前两位："+counts(l.IDPrefixes),
		optional("", fmt.Sprintf("有 %d 个作品的 item_id 缺失、为空或不是纯数字", l.BadIDs), l.BadIDs > 0),
		optional("", fmt.Sprintf("有 %d 个作品的 price 不是整数（本包会记成 0）", l.PriceNotInteger), l.PriceNotInteger > 0),
		optional("", fmt.Sprintf("有 %d 次 item_id 重复出现（本包会去重）", l.Duplicates), l.Duplicates > 0),
	)
}

func optional(prefix, text string, show bool) string {
	if !show {
		return ""
	}
	return prefix + text
}

func (w *reportWriter) listParams(cd *CookieDiagnosis) {
	w.heading("作品列表的参数：is_third_party=false 和翻页〔6.6〕")
	for _, v := range []ListVariantCheck{cd.ThirdPartyPE, cd.ThirdPartyPC} {
		name := fmt.Sprintf("加 is_third_party=false 取 %s 段", v.Segment)
		if !v.OK {
			w.finding(name+"："+resultText(v.CallResult)+"。", "这个参数的影响这次没测出来。")
			continue
		}
		head := fmt.Sprintf("%s：成功，%s，给了 %d 条。", name, countText(v.Count, v.HasCount), v.Returned)
		switch {
		case !v.Compared:
			w.finding(head+"本包写法的列表没拿到，没法比较。", "")
		case v.SameIDs:
			w.finding(head+"和不加时的作品完全相同。", "这个参数加不加都一样，平台不需要它。")
		default:
			w.finding(head+fmt.Sprintf("和不加时不一样：多 %d 个、少 %d 个。", v.OnlyHere, v.OnlyBase),
				"这个参数会改变返回的作品（多半是过滤掉了第三方作品），要和开发方确认平台该不该加。")
		}
	}
	p := cd.Paging
	switch {
	case p.Skipped != "":
		w.finding("翻页参数（start、span）："+p.Skipped+"。", "")
	case !p.OK:
		w.finding(fmt.Sprintf("用 start=1&span=2 取 %s 段：%s。", p.Segment, resultText(p.CallResult)), "翻页参数这次没测出来。")
	default:
		head := fmt.Sprintf("用 start=1&span=2 取 %s 段：给了 %d 条", p.Segment, p.Returned)
		var parts []string
		if p.SpanHonored {
			parts = append(parts, "span 起作用（最多给 2 条）")
		} else {
			parts = append(parts, "span 不起作用（给的不止 2 条）")
		}
		if p.StartHonored {
			parts = append(parts, "start 起作用（第一条是全列表的第二个）")
		} else {
			parts = append(parts, "start 不起作用（第一条不是全列表的第二个）")
		}
		meaning := "列表被截断时，平台可以用 start 往后翻页拿全。"
		if !p.StartHonored {
			meaning = "start 不起作用：如果列表被截断，平台靠 start 翻页是拿不全的。"
		}
		w.finding(head+"："+strings.Join(parts, "，")+"。", meaning)
	}
}

func (w *reportWriter) java(cd *CookieDiagnosis) {
	j := cd.Java
	w.heading("电脑版的路径段：comp 和 java 是不是一回事〔6.4〕")
	if !j.Tried {
		w.finding("java 段："+resultText(j.CallResult)+"。", "")
		return
	}
	if !j.OK {
		w.finding("用 java 段取作品列表："+resultText(j.CallResult)+"。",
			"作品列表接口不认 java 段（至少这样写不认），电脑版只能用 comp。订单接口用 java 段的情况见“订单”一节。")
		return
	}
	head := fmt.Sprintf("用 java 段取作品列表：成功，%s，给了 %d 条。", countText(j.Count, j.HasCount), j.Returned)
	switch {
	case !j.Compared:
		w.finding(head+"comp 段的列表没拿到，没法比较。", "")
	case j.SameIDs:
		w.finding(head+"和 comp 段的作品完全相同。", "java 是 comp 的别名，取作品列表时用哪个都一样（本包用 comp）。")
	default:
		w.finding(head+fmt.Sprintf("和 comp 段不一样：java 多 %d 个、少 %d 个。", j.OnlyHere, j.OnlyBase),
			"java 和 comp 不是一回事，平台用 comp 取电脑版作品；需要开发方进一步看是哪些作品。")
	}
}

func (w *reportWriter) overlap(cd *CookieDiagnosis) {
	o := cd.Overlap
	w.heading("同一件作品在手机版和电脑版是不是同一个 item_id")
	if !o.Done {
		w.finding("没法比较："+o.Skipped+"。", "")
		return
	}
	evidence := fmt.Sprintf("手机版 %d 个作品，电脑版 %d 个作品；两个列表里都有的 item_id 有 %d 个（其中两边名字相同的 %d 个、不同的 %d 个）",
		o.PE, o.PC, o.Shared, o.SharedSameName, o.SharedDiffName)
	related := fmt.Sprintf("电脑版有 %d 个作品带 relate_item_id，其中 %d 个指向手机版列表里的作品（名字相同 %d 个、不同 %d 个）；手机版有 %d 个带 relate_item_id，其中 %d 个指向电脑版列表里的作品",
		o.PCWithRelate, o.PCRelateToPE, o.RelatedSameName, o.RelatedDiffName, o.PEWithRelate, o.PERelateToPC)
	if o.PCWithRelate == 0 && o.PEWithRelate == 0 {
		related = "两个列表里都没有作品带 relate_item_id（或者这个字段不存在）"
	}
	switch {
	case o.PE == 0 || o.PC == 0:
		w.finding("有一个平台没有作品，看不出来。", "", evidence, related)
	case o.Shared == 0 && o.PCRelateToPE > 0:
		w.finding(fmt.Sprintf("两个平台没有任何相同的 item_id；电脑版有 %d 个作品用 relate_item_id 指向手机版的作品。", o.PCRelateToPE),
			"同一件作品在两个平台上是两个不同的 item_id，靠 relate_item_id 关联；平台按它把电脑版并入手机版那件的组件（internal/catalog）。",
			evidence, related)
	case o.Shared == 0:
		w.finding("两个平台没有任何相同的 item_id，也没有用 relate_item_id 互相关联的作品。",
			"这个账号两个平台的作品看不出对应关系：要么各是各的作品，要么同一件作品在两个平台是不同的 item_id 而且没有关联字段。“item_id 同时覆盖两个平台”的说法在这个账号上得不到印证。",
			evidence, related)
	case o.PCRelateToPE > 0:
		w.finding(fmt.Sprintf("两种情况都有：%d 个 item_id 两个平台都有；另有 %d 个电脑版作品是单独的 item_id，用 relate_item_id 指向手机版的作品。", o.Shared, o.PCRelateToPE),
			"有的作品两个平台共用一个 item_id，有的作品电脑版是另一个 item_id（关联到手机版）。平台两种都合成一个组件：电脑版带 relate_item_id 的按它，不带的按自己的 item_id。",
			evidence, related)
	case o.Shared == o.PC || o.Shared == o.PE:
		w.finding("作品较少的那个平台，每件作品在另一个平台的列表里都有同一个 item_id。",
			"同一件作品两个平台共用一个 item_id；电脑版不带 relate_item_id 时平台按 item_id 把两个平台的作品合成一个组件。", evidence, related)
	default:
		w.finding(fmt.Sprintf("有 %d 个 item_id 两个平台都有，其余只在一个平台。", o.Shared),
			"同一个 item_id 可以同时出现在两个平台；只在一个平台的，多半是只上架了一个平台。", evidence, related)
	}
	if o.SharedDiffName > 0 {
		w.fact(fmt.Sprintf("有 %d 个共用 item_id 的作品两边名字不一样：平台以哪边的名字为准需要定一下。", o.SharedDiffName))
	}
	w.fact(fmt.Sprintf("sync_pc_flag 为真的作品：手机版 %d 个、电脑版 %d 个（mcdev_income 认为这个标记表示“同时维护电脑版”）。", o.PESyncFlag, o.PCSyncFlag))
	w.fact("item_id 的位数和前两位见“作品列表”一节。")
}

func (w *reportWriter) orders(cd *CookieDiagnosis) {
	w.heading(fmt.Sprintf("订单（最近 %d 天）〔6.4、6.5〕", cd.OrderDays))
	for _, oc := range cd.Orders {
		w.order(oc)
	}
	if cd.OrderNote != "" {
		w.fact(cd.OrderNote)
	}
}

func listedText(listed string) string {
	switch listed {
	case "pe":
		return "在手机版列表里"
	case "pc":
		return "在电脑版列表里"
	case "pe+pc":
		return "两个平台的列表里都有"
	}
	return "两个列表里都没有"
}

func (w *reportWriter) order(oc OrderCheck) {
	name := fmt.Sprintf("作品 %s（%s，%s）用 %s 段查", oc.Item, listedText(oc.Listed), oc.Picked, oc.Segment)
	if !oc.Tried {
		w.finding(name+"："+resultText(oc.CallResult)+"。", "")
		return
	}
	head := fmt.Sprintf("%s：%s，count=%d，实际给了 %d 条。", name, resultText(oc.CallResult), oc.Count, oc.Returned)
	if !oc.OK && oc.Decode == "" {
		w.finding(head, "这个作品的订单这次没拿到。")
		return
	}
	conclusion, meaning := "没有截断。", "这段时间的订单一次就拿全了。"
	if oc.Truncated {
		conclusion = fmt.Sprintf("被截断了：count=%d，只给了 %d 条。", oc.Count, oc.Returned)
		meaning = "订单多的时候网易不会一次全给，平台要把时间段拆小重拉（翻页参数是否有效见下面）。"
	}
	if oc.Count == 0 && oc.Returned == 0 && oc.Decode == "" {
		w.finding(head+"这段时间没有订单。", "这个作品答不了订单相关的问题。")
		return
	}
	decode := "本包解析这批订单：正常"
	if oc.Decode != "" {
		decode = "本包解析这批订单：出错（" + oc.Decode + "）"
	}
	w.finding(head+conclusion, meaning,
		decode,
		"订单条目里的字段（类型×条数）："+fieldsText(oc.Fields),
		"data 里的字段："+fieldsText(oc.DataFields),
		optional("point 的类型：", counts(oc.PointKinds)+pointMeaning(oc.PointKinds), len(oc.PointKinds) > 0),
		optional("ship_time 的格式（数字换成了 #）：", counts(oc.ShipTimeShapes)+shipTimeMeaning(oc.ShipTimeShapes), len(oc.ShipTimeShapes) > 0),
		optional("", fmt.Sprintf("有 %d 条 ship_time 本包解析不了", oc.ShipTimeUnparsed), oc.ShipTimeUnparsed > 0),
		optional("发货时间和请求的时间窗：", windowText(oc.Window), oc.Returned > 0),
		optional("point_type 的取值：", counts(oc.PointTypes)+"（只有“付费钻石”算流水）", len(oc.PointTypes) > 0),
		optional("refund_status 的取值：", counts(oc.RefundStatuses)+"（本包把“已退款”“退款中”算退款）", len(oc.RefundStatuses) > 0),
	)
	for _, v := range oc.Paging {
		w.variant("翻页：加 "+v.Name, v, oc.Count, true)
	}
	for _, v := range oc.OtherSegments {
		w.variant("同一个 item_id 改用 "+v.Name, v, oc.Count, false)
	}
	if v := oc.RefundFilter; v != nil {
		w.variant("加 "+v.Name+"（退款过滤）", *v, oc.Count, false)
	}
}

func pointMeaning(kinds []ValueCount) string {
	for _, k := range kinds {
		if k.Value == kindString {
			return "（有字符串形式的数字，本包两种都认）"
		}
	}
	return ""
}

func shipTimeMeaning(shapes []ValueCount) string {
	var notes []string
	for _, s := range shapes {
		v := s.Value
		switch {
		case strings.HasSuffix(v, "Z"):
			notes = append(notes, "带 Z 的是 UTC 时间")
		case strings.Contains(v, "+") || strings.Count(v, "-") > 2:
			notes = append(notes, "带时区")
		case strings.Contains(v, "#:#"):
			notes = append(notes, "不带时区的，本包按北京时间理解")
		}
	}
	if len(notes) == 0 {
		return ""
	}
	return "（" + strings.Join(dedupe(notes), "；") + "）"
}

func dedupe(list []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range list {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func (w *reportWriter) variant(name string, v OrderVariantCheck, baseCount int64, paging bool) {
	if !v.OK {
		w.line(2, "· "+name+"："+resultText(v.CallResult))
		return
	}
	s := fmt.Sprintf("%s：成功，%s，给了 %d 条", name, countText(v.Count, v.HasCount), v.Returned)
	switch {
	case paging && v.New > 0:
		s += fmt.Sprintf("，其中 %d 条是不加参数时没有的（翻页参数起作用）", v.New)
	case paging:
		s += "，没有多出新的订单（翻页参数不起作用）"
	case strings.HasPrefix(name, "加 refund_status"):
		if v.HasCount && v.Count < baseCount {
			s += fmt.Sprintf("（不加时 count=%d，说明网易支持按退款状态过滤）", baseCount)
		} else {
			s += fmt.Sprintf("（不加时 count=%d，看不出过滤的效果）", baseCount)
		}
	}
	if v.Returned > 0 {
		s += "；发货时间：" + windowText(v.Window)
	}
	w.line(2, "· "+s)
}

func windowText(sw ShipWindow) string {
	s := fmt.Sprintf("窗内 %d 条、早于窗口 %d 条、晚于窗口 %d 条", sw.Inside, sw.Before, sw.After)
	if sw.Unparsed > 0 {
		s += fmt.Sprintf("、解析不了 %d 条", sw.Unparsed)
	}
	return s
}

// shipFilter 写“订单的时间窗是不是按发货时间筛选”的结论。
func (w *reportWriter) shipFilter(cd *CookieDiagnosis) {
	sf := cd.ShipFilter
	w.heading("订单接口的时间窗（begin_time～end_time）是不是按发货时间 ship_time 筛选")
	day := sf.Day
	dayChecked := day != nil && day.Returned > 0
	if sf.Requests == 0 && !dayChecked {
		w.finding("没有可以核对的订单，这一项答不了。", "可以指定一个最近有流水的作品再跑一次。")
		if day != nil && day.Tried && !day.OK {
			w.fact("“恰好一个北京日”的那次请求：" + resultText(day.CallResult))
		}
		return
	}
	outside := sf.Total.Before + sf.Total.After
	dayOther := 0
	if day != nil {
		dayOther = day.OtherDay
	}
	evidence := []string{fmt.Sprintf("统计了 %d 次有订单返回的请求：%s", sf.Requests, windowText(sf.Total))}
	switch {
	case dayChecked:
		text := fmt.Sprintf("用恰好一个北京日的时间窗（00:00:00.000～23:59:59.999，日期不显示）再取作品 %s 的订单（%s 段）：count=%d，给了 %d 条，按发货时间归日后 %d 条在这一天、%d 条在别的日子",
			day.Item, day.Segment, day.Count, day.Returned, day.SameDay, day.OtherDay)
		if day.Unparsed > 0 {
			text += fmt.Sprintf("、%d 条解析不了", day.Unparsed)
		}
		if day.Truncated {
			text += "（这一天的订单也被截断了）"
		}
		evidence = append(evidence, text)
	case day != nil && day.Tried && !day.OK:
		evidence = append(evidence, "“恰好一个北京日”的那次请求："+resultText(day.CallResult))
	case day != nil && day.Tried:
		evidence = append(evidence, "“恰好一个北京日”的那次请求没有返回订单")
	default:
		evidence = append(evidence, "没有做“恰好一个北京日”的核对")
	}
	switch {
	case outside+dayOther > 0:
		w.finding(fmt.Sprintf("有 %d 条订单的发货时间落在请求的时间窗外，筛选用的不是发货时间（或者不完全是）。", outside+dayOther),
			"平台按日期区间取订单、再按发货时间归到各天：区间边缘的订单会被归到没有请求的那一天而漏掉，取订单的方式要改（比如每次多取一段，再按发货时间筛）。",
			evidence...)
	case dayChecked:
		w.finding("返回的订单发货时间全部落在请求的时间窗内，可以认为是按发货时间筛选的。",
			"平台按天取订单、再按发货时间归日，不会因为筛选口径不同而漏单或错归。不过这只是“没发现反例”：如果网易按下单时间筛，"+
				"只有午夜前后下单、过了午夜才发货的订单会露馅；订单少、又都不在午夜前后时看不出来，可以换一个订单多的作品（--item）再跑一次。",
			evidence...)
	default:
		w.finding("返回的订单发货时间全部落在请求的时间窗内，但只核对了宽时间窗，证据偏弱。",
			"宽时间窗一直到“现在”，就算网易按下单时间筛，订单也很少会落到窗外；要确认还得看“恰好一个北京日”的核对。", evidence...)
	}
}

// ───────────────────────── 登录模式 ─────────────────────────

func (w *reportWriter) login(r *DiagnoseReport) {
	ld := r.Login
	w.heading("登录结果")
	if ld.Success {
		w.finding("登录成功。", "平台现在的邮箱密码登录流程（协议的写法）在网易那边是通的。")
	} else {
		detail := ""
		if ld.FailRet != 0 || ld.FailDetail != "" {
			detail = fmt.Sprintf("网易的 ret=%d", ld.FailRet)
			if ld.FailDetail != "" {
				detail += "，dt=" + ld.FailDetail
			}
		}
		meaning := "登录没成功，下面各步的记录可以帮开发方判断是协议写法的问题还是账号本身的问题。"
		if ld.ModeText {
			meaning += "网易还附带了一段说明文字，可能含个人信息，报告里不显示；需要时请负责人自己在浏览器里登录看看。"
		}
		w.finding("登录失败："+ld.FailReason+"。", meaning, detail)
	}
	if len(ld.DeviceCookies) > 0 {
		w.fact(fmt.Sprintf("带上了上次保存的 %d 个设备 Cookie（和平台一样，旧的 NTES_SESS 不带）：%s", len(ld.DeviceCookies), names(ld.DeviceCookies)))
	} else {
		w.fact("没有带设备 Cookie（第一次登录，或者没有找到上次保存的会话）。")
	}
	w.fact("探测时冒充的浏览器：" + r.UserAgent)

	w.heading("登录服务的每一步")
	if len(ld.Steps) == 0 {
		w.fact("一步都没走到。")
	}
	for _, st := range ld.Steps {
		w.line(1, "· "+stepText(st))
	}

	w.puzzles(ld)
	w.nextURLs(ld)
	w.captchas(ld)
	w.confirm(ld)
	if ld.Success {
		w.heading("登录得到的会话")
		w.finding("用新会话调账号信息："+resultText(ld.Check)+"。", checkMeaning(ld.Check),
			fmt.Sprintf("会话里有 %d 个 Cookie（只列名字和域）：%s", len(ld.Result), names(ld.Result)))
	}
}

func checkMeaning(r CallResult) string {
	switch {
	case r.OK:
		return "登录得到的会话可以直接用来调开发者平台的接口。"
	case r.NotLoggedIn:
		return "登录成功了，开发者平台却不认这份会话：可能还差一步（比如 users/login 确认或 nextUrls），需要开发方看。"
	}
	return "这一项没测出结论。"
}

func stepText(st LoginStep) string {
	parts := []string{st.Step + "：HTTP " + fmt.Sprint(st.HTTPStatus)}
	if st.Problem != "" {
		parts = []string{st.Step + "：没拿到回复（" + st.Problem + "）"}
	}
	if st.Ret != "" {
		parts = append(parts, "ret="+st.Ret)
	}
	if st.Detail != "" {
		parts = append(parts, "dt="+st.Detail)
	}
	if st.CapFlag != "" {
		parts = append(parts, "capFlag="+st.CapFlag)
	}
	if st.HasCapID {
		s := "带 capId"
		if st.CapIDChanged {
			s += "（和之前的不同）"
		}
		parts = append(parts, s)
	}
	if st.HasPuzzle {
		parts = append(parts, "给了工作量证明题")
	}
	if st.HasTicket {
		parts = append(parts, "给了登录票据 tk")
	}
	if st.NextURLs >= 0 {
		parts = append(parts, fmt.Sprintf("nextUrls %d 个", st.NextURLs))
	}
	if st.HasMode {
		parts = append(parts, "附带说明文字（不显示）")
	}
	if len(st.SetCookies) > 0 {
		parts = append(parts, "种下 Cookie："+names(st.SetCookies))
	}
	parts = append(parts, seconds(st.Took))
	return strings.Join(parts, "，")
}

func (w *reportWriter) puzzles(ld *LoginDiagnosis) {
	w.heading("工作量证明题（VDF）〔6.7〕")
	if len(ld.Puzzles) == 0 {
		w.finding("这次没有遇到工作量证明题。", "powGetP 的回复里没有 pVInfo（或者没走到这一步）。")
		return
	}
	for i, pz := range ld.Puzzles {
		var scale []string
		if pz.HasT {
			scale = append(scale, fmt.Sprintf("t 约 %d 次", pz.T))
		}
		if pz.HasMinTime {
			scale = append(scale, fmt.Sprintf("minTime 约 %d 毫秒", pz.MinTime))
		}
		if pz.HasMaxTime {
			scale = append(scale, fmt.Sprintf("maxTime 约 %d 毫秒", pz.MaxTime))
		}
		if pz.ModBits > 0 {
			scale = append(scale, fmt.Sprintf("模数 %d 位", pz.ModBits))
		}
		if pz.HashFunc != "" {
			scale = append(scale, "hashFunc="+pz.HashFunc)
		}
		if pz.NeedCheck != "" {
			scale = append(scale, "needCheck="+pz.NeedCheck)
		}
		var conclusion, meaning string
		switch {
		case pz.Rejected:
			conclusion = "被判校验失败（ret=" + pz.Verdict + "）。"
			meaning = "网易不认本包“算满 t 次再等到 minTime”的做法（或者时间没对上），要改解题的方式。本包会整轮重试最多 3 次。"
		case pz.Verdict == `"200"` || pz.Verdict == `"201"` || pz.Verdict == "200" || pz.Verdict == "201":
			conclusion = "交答案那一轮回了 ret=" + pz.Verdict + "，题解被接受了。"
			meaning = "本包“算满 t 次再等到 minTime”的做法网易认。"
		case pz.Verdict != "":
			conclusion = "交答案那一轮回了 ret=" + pz.Verdict + "，不是题解的问题（没有被判 803～806），但这一轮也看不出题解对不对。"
		case !pz.Solved:
			conclusion = "题没有交上去（解题出错或流程在这之前就停了）。"
		default:
			conclusion = "交了答案，但没看到这一轮的结果。"
		}
		timing := ""
		if pz.Solved {
			timing = fmt.Sprintf("从拿到题到交答案用了 %s，其中为凑够 minTime 等了 %s", seconds(pz.Solve), seconds(pz.Waited))
		}
		w.finding(fmt.Sprintf("第 %d 道题：%s。%s", i+1, strings.Join(scale, "，"), conclusion), meaning, timing)
	}
}

func (w *reportWriter) nextURLs(ld *LoginDiagnosis) {
	n := ld.NextURLs
	w.heading("nextUrls 和 NTES_SESS 是哪一步种下的〔6.1〕")
	switch {
	case !n.Present:
		w.finding("l 的回复里没有 nextUrls。", "现在的登录流程不需要再访问别的地址。")
	default:
		w.finding(fmt.Sprintf("l 的回复里有 nextUrls：%d 个，其中登录服务的 go 步 %d 个、不在信任名单里（本包不访问）的 %d 个。", n.Count, n.GoSteps, n.Untrusted),
			"网易登录后还会让浏览器访问这些地址来种 Cookie，本包照做了（尽力而为）。",
			"主机："+counts(n.Hosts))
	}
	for _, v := range n.Visits {
		w.line(2, "· 访问 "+v)
	}
	switch {
	case ld.SessSetBy != "":
		w.finding("NTES_SESS 是在“"+ld.SessSetBy+"”的回复里种下的。", sessMeaning(ld.SessSetBy))
	case ld.Success:
		w.finding("没有看到哪个回复种下 NTES_SESS，但登录成功了。", "需要开发方看看会话是怎么来的。")
	default:
		w.finding("没有拿到 NTES_SESS。", "登录没有走到种下登录 Cookie 的那一步。")
	}
}

func sessMeaning(by string) string {
	switch {
	case strings.Contains(by, "登录步骤 l"):
		return "l 这一步直接种下登录 Cookie，nextUrls 不是必需的。"
	case strings.Contains(by, "登录步骤 go"):
		return "登录 Cookie 要经过 nextUrls 里的 go 步才种下：nextUrls 这一步不能省（本包已经在做）。"
	case strings.Contains(by, "nextUrl"):
		return "登录 Cookie 是访问 nextUrls 时种下的：nextUrls 这一步不能省（本包已经在做）。"
	case strings.Contains(by, "users/login"):
		return "登录 Cookie 是 users/login 确认时种下的：这一步不能省（本包已经在做）。"
	}
	return ""
}

func (w *reportWriter) captchas(ld *LoginDiagnosis) {
	w.heading("验证码〔6.8〕")
	if len(ld.Captchas) == 0 {
		w.finding("这次登录没有要求验证码。", "网易没起疑（多半是带了设备 Cookie，或者这台电脑、这个网络常用）。验证码相关的问题这次答不了。")
	}
	for _, c := range ld.Captchas {
		trigger := fmt.Sprintf("ret=%d", c.Ret)
		if c.Ret == 0 {
			trigger = "ini 的 capFlag"
		}
		w.finding(fmt.Sprintf("第 %d 次：网易要求%s（由 %s 触发，验证码 id 用的是%s）。结果：%s。", c.Round, captchaKindName(c.Kind), trigger, c.IDSource, c.Outcome), "")
	}
	for _, st := range ld.Steps {
		if st.Ret == `"447"` || st.Ret == "447" {
			if st.HasCapID {
				w.fact(st.Step + " 回 447 时带了 capId" + map[bool]string{true: "，和之前拿到的不同（本包会换用新的）", false: "，和之前拿到的相同"}[st.CapIDChanged] + "。")
			} else {
				w.fact(st.Step + " 回 447 时没有带 capId（本包沿用 ini 给的）。")
			}
		}
	}
}

func captchaKindName(kind string) string {
	switch kind {
	case CaptchaSlide:
		return "滑块验证"
	case CaptchaClick:
		return "点选验证"
	case CaptchaSmart:
		return "智能无感验证"
	}
	return "验证（" + kind + "）"
}

func (w *reportWriter) confirm(ld *LoginDiagnosis) {
	c := ld.Confirm
	w.heading("登录确认（POST users/login）〔6.2〕")
	if !c.Tried {
		w.finding("没有做这一步（登录没有走到最后）。", "")
		return
	}
	text := fmt.Sprintf("HTTP %d", c.HTTPStatus)
	if c.Status != "" {
		text += "，status=" + c.Status
	}
	if len(c.SetCookies) > 0 {
		text += "，种下 Cookie：" + names(c.SetCookies)
	}
	meaning := "这一步本包只是照 mcdev_income 的做法做了，失败也不影响登录；它是不是必需的，这个工具判断不了（要对比做和不做两种情况）。"
	w.finding("结果："+text+"。", meaning)
}

// ───────────────────────── 通用部分 ─────────────────────────

func (w *reportWriter) mismatches(list []string) {
	w.heading("与本包（internal/netease）现有解析假设不符的地方")
	if len(list) == 0 {
		w.fact("这次没有发现不符的地方。")
		return
	}
	for i, m := range list {
		w.line(1, fmt.Sprintf("%d. %s", i+1, m))
	}
}

func (w *reportWriter) requests(r *DiagnoseReport) {
	w.blank()
	w.line(0, fmt.Sprintf("附：请求明细（共 %d 个，总耗时 %s）", len(r.Requests), seconds(r.Elapsed)))
	for i, q := range r.Requests {
		result := fmt.Sprintf("HTTP %d", q.HTTPStatus)
		if q.Problem != "" {
			result = "没拿到回复：" + q.Problem
		}
		if q.Code != "" {
			result += " " + q.Code
		}
		w.line(1, fmt.Sprintf("#%d  +%s  %s %s  %s  → %s，%s", i+1, seconds(q.At), q.Method, q.Host, q.What, result, seconds(q.Took)))
		if len(q.SetCookies) > 0 {
			w.line(3, "Set-Cookie："+names(q.SetCookies))
		}
	}
}
