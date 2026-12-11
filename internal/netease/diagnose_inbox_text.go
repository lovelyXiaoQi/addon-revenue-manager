package netease

import (
	"fmt"
	"strings"
)

// 本文件把站内消息、作品审核、公告这几节写成给人看的中文（见 DiagnoseReport.Text）。

// numbers 把“名字 → 数”写成 name=3、other=5。label 不为 nil 时，认识的名字后面注上中文。
func numbers(list []ValueCount, label func(string) string) string {
	if len(list) == 0 {
		return "（没有）"
	}
	parts := make([]string, len(list))
	for i, v := range list {
		parts[i] = fmt.Sprintf("%s=%d", v.Value, v.Count)
		if label != nil {
			if l := label(v.Value); l != "" {
				parts[i] += "（" + l + "）"
			}
		}
	}
	return strings.Join(parts, "、")
}

// labeledCounts 是 counts，字符串取值后面注上中文（label 给不出的注明“参考实现里没有”）。
func labeledCounts(list []ValueCount, label func(string) string) string {
	if len(list) == 0 {
		return "（没有）"
	}
	parts := make([]string, len(list))
	for i, v := range list {
		parts[i] = fmt.Sprintf("%s×%d", v.Value, v.Count)
		if raw, ok := unquote(v.Value); ok && raw != "" {
			if l := label(raw); l != "" {
				parts[i] += "（" + l + "）"
			} else {
				parts[i] += "（参考实现里没有）"
			}
		}
	}
	return strings.Join(parts, "、")
}

// statusCounts 是作品状态的取值，注上参考实现里的中文说法。
func statusCounts(list []ValueCount) string { return labeledCounts(list, ItemStatusLabel) }

// mergeCounts 把几组取值的次数加在一起（按次数从多到少排）。
func mergeCounts(lists ...[]ValueCount) []ValueCount {
	var c counter
	for _, list := range lists {
		for _, v := range list {
			for range v.Count {
				c.add(v.Value)
			}
		}
	}
	return c.list()
}

func sketchText(fields []FieldType, omitted int) string {
	if len(fields) == 0 {
		return "（没有）"
	}
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = f.Name + "（" + counts(f.Kinds) + "）"
	}
	s := strings.Join(parts, "、")
	if omitted > 0 {
		s += fmt.Sprintf("；另有 %d 个路径太深或太多，没列出", omitted)
	}
	return s
}

// ───────────────────────── 站内消息 ─────────────────────────

func (w *reportWriter) mailbox(cd *CookieDiagnosis) {
	mb := cd.Mailbox
	w.heading("站内消息（mailbox）：列表、未读数、翻页、按类别筛选")
	w.fact("只取了列表和未读数，没有打开任何一封（打开会被网易标成已读）；消息的标题、正文、编号、具体时间都不进报告。")

	first := fmt.Sprintf("站内消息列表（mailbox/，start=0&span=%d）：%s。", diagMailSpan, resultText(mb.List))
	if mb.NoSlash.Tried {
		first += "换成不带尾斜杠的 mailbox 再试：" + resultText(mb.NoSlash) + "。"
	}
	switch {
	case !mb.List.Tried:
		w.finding("站内消息列表："+resultText(mb.List)+"。", "")
	case mb.Path == "":
		meaning := "这一项这次没测出结论。"
		if mb.List.NotLoggedIn {
			meaning = "账号信息接口认这份会话，站内消息接口却说没有登录：需要开发方看看是不是还要别的 Cookie 或请求头。"
		} else if failedForReal(mb.List) {
			meaning = "参考实现的写法现在取不到站内消息，平台暂时没法推送站内消息；请照“浏览器观察清单”在网页上看一眼实际的请求。"
		}
		w.finding(first, meaning)
	default:
		var conclusion, meaning string
		switch {
		case mb.Decode != "":
			conclusion = "回复成功，但本包解析不了（" + mb.Decode + "）。"
			meaning = "回复的格式和参考实现说的不一样，平台现在取不了站内消息；下面的字段和类型能帮开发方改。"
		case mb.Path == "mailbox":
			conclusion = "带尾斜杠不行，不带尾斜杠可以，本包解析正常。"
			meaning = "本包要改成不带尾斜杠的写法（MCDevManager 的写法），平台才能取站内消息。"
		default:
			conclusion = "本包解析正常。"
			meaning = "参考实现的写法现在能用：平台可以定时取站内消息的列表来发通知（只取列表，不会把消息标成已读）。"
		}
		w.finding(fmt.Sprintf("%s%s，第一页给了 %d 封。%s", first, countText(mb.Count, mb.HasCount), mb.Returned, conclusion), meaning,
			"data 里的字段："+fieldsText(mb.DataFields),
			"每封消息的字段（类型×封数）："+fieldsText(mb.Fields),
			optional("各种数量：", numbers(mb.DataCounts, nil), len(mb.DataCounts) > 0),
			optional("mail_counts（各类别的消息数）：", numbers(mb.MailCounts, MailTypeLabel)+mailCountsSum(mb), len(mb.MailCounts) > 0),
			optional("unread_mail_counts（各类别的未读数）：", numbers(mb.UnreadCounts, MailTypeLabel), len(mb.UnreadCounts) > 0),
			optional("mail_type 的取值：", labeledCounts(mb.Types, MailTypeLabel), len(mb.Types) > 0),
			optional("have_read 的取值：", counts(mb.ReadFlags), len(mb.ReadFlags) > 0),
			optional("time 的格式（数字换成了 #）：", counts(mb.TimeShapes)+shipTimeMeaning(mb.TimeShapes), len(mb.TimeShapes) > 0),
			optional("", fmt.Sprintf("有 %d 封的 time 本包解析不了", mb.TimeUnparsed), mb.TimeUnparsed > 0),
			optional("_id 的样子：", counts(mb.IDShapes), len(mb.IDShapes) > 0),
			optional("标题长度：", mb.TitleLengths, mb.TitleLengths != ""),
		)
		w.mailOrder(mb)
		w.mailPaging(mb)
		for _, fc := range mb.Filters {
			w.mailFilter(fc)
		}
		if len(mb.ReviewTitles) > 0 {
			total := 0
			hint := false
			for _, v := range mb.ReviewTitles {
				total += v.Count
				if strings.Contains(v.Value, "通过") {
					hint = true
				}
			}
			meaning := "从标题看不出审核结果：审核结果要靠作品状态的变化（见下一节），或者打开消息看正文（会把它标成已读）。"
			if hint {
				meaning = "从标题就能看出审核结果（报告里没有标题本身）：通知可以直接带上标题，不用打开消息。"
			}
			w.finding(fmt.Sprintf("审核通知的标题（这次见到 %d 封）：%s。", total, counts(mb.ReviewTitles)), meaning)
		}
	}

	switch u := mb.Unread; {
	case !u.Tried:
		w.finding("未读数（mailbox/unread/count）："+resultText(u)+"。", "")
	case u.OK:
		text := fmt.Sprintf("未读数（mailbox/unread/count）：%s，未读 %d 封", resultText(u), mb.UnreadCount)
		meaning := ""
		if mb.HasListUnread {
			text += fmt.Sprintf("；列表回复里的 unread_count 是 %d", mb.ListUnread)
			meaning = "两个数一致。"
			if mb.ListUnread != mb.UnreadCount {
				meaning = "两个数不一样：平台判断有没有新消息时以列表为准，不靠这两个数。"
			}
		}
		w.finding(text+"。", meaning)
	default:
		w.finding("未读数（mailbox/unread/count）："+resultText(u)+"。", "这个接口这次没测通；平台找新消息靠列表，不靠它，影响不大。")
	}
}

func (w *reportWriter) mailOrder(mb MailboxCheck) {
	if mb.Order == "" {
		return
	}
	meaning := "看不出顺序：平台先按“每次看前几页、按编号去重”做，等消息多了再核对一次。"
	switch {
	case strings.HasPrefix(mb.Order, orderNewestFirst):
		meaning = "新消息在最前面：平台每次只要从第一页往后看，碰到看到过的那封就可以停。"
	case !strings.HasPrefix(mb.Order, "看不出"):
		meaning = "新消息不一定在最前面：平台不能只看第一页、碰到看到过的就停，要每次多看几页、按编号去重。"
	}
	w.finding("第一页按 time 排："+mb.Order+"；"+mb.UnreadFirst+"。", meaning)
}

func (w *reportWriter) mailPaging(mb MailboxCheck) {
	pg := mb.Paging
	switch {
	case pg.Skipped != "":
		w.finding("翻页参数（start、span）："+pg.Skipped+"。", "")
	case !pg.OK:
		w.finding("用 "+pg.Query+" 取站内消息："+resultText(pg.CallResult)+"。", "翻页参数这次没测出来。")
	default:
		parts := []string{"span 起作用（最多给 2 封）"}
		if !pg.SpanHonored {
			parts[0] = "span 不起作用（给的不止 2 封）"
		}
		meaning := "平台可以用 start 往后翻页。"
		if pg.StartHonored {
			parts = append(parts, "start 起作用（第一封是第一页的第二封）")
		} else {
			parts = append(parts, "start 不起作用（第一封不是第一页的第二封）")
			meaning = "start 不起作用：平台翻页拿不到第一页以后的消息。"
		}
		w.finding(fmt.Sprintf("用 %s 取站内消息：给了 %d 封：%s。", pg.Query, pg.Returned, strings.Join(parts, "，")), meaning)
	}
	end := mb.End
	switch {
	case end.Skipped != "":
		w.finding("翻过头（start=count）："+end.Skipped+"。", "")
	case !end.OK:
		w.finding("翻过头（"+end.Query+"）："+resultText(end.CallResult)+"。", "翻到头的样子这次没测出来。")
	case end.Returned == 0:
		w.finding(fmt.Sprintf("翻过头（%s）：给了空列表，%s。", end.Query, countText(end.Count, end.HasCount)),
			"翻到头之后给空列表：平台翻页时以“给了空页”或“够了 count”为止都行。")
	default:
		w.finding(fmt.Sprintf("翻过头（%s）：还给了 %d 封，%s。", end.Query, end.Returned, countText(end.Count, end.HasCount)),
			"翻过头还给消息（多半是 start 不起作用）：平台不能靠空页判断到头，要靠 count。")
	}
}

func (w *reportWriter) mailFilter(fc MailFilterCheck) {
	name := fmt.Sprintf("只要%s（mail_type=%s）", MailTypeLabel(fc.Type), fc.Type)
	if !fc.OK {
		w.finding(name+"："+resultText(fc.CallResult)+"。", "")
		return
	}
	text := fmt.Sprintf("%s：%s，%s，给了 %d 封，其中 %d 封是这一类", name, resultText(fc.CallResult), countText(fc.Count, fc.HasCount), fc.Returned, fc.Matching)
	if fc.HasExpected {
		text += fmt.Sprintf("（第一页回复的 mail_counts 里这一类是 %d）", fc.Expected)
	}
	var meaning string
	switch {
	case fc.Returned == 0 && fc.HasCount && fc.Count == 0:
		meaning = "这个账号现在没有这一类消息，按类别筛起不起作用这次看不出来。"
	case fc.Matching == fc.Returned:
		meaning = "按类别筛起作用：平台要某一类时可以只取这一类。"
	default:
		meaning = "按类别筛不起作用：平台要自己按 mail_type 挑。"
	}
	switch {
	case !fc.HasCount || !fc.HasAll:
	case fc.Count == fc.All:
		meaning += "筛选时 count 不随筛选变（仍是全部消息的总数），这一类有多少要看 mail_counts，翻页以给了空页为止。"
	case fc.HasExpected && fc.Count == fc.Expected:
		meaning += "筛选时 count 变成了这一类的数（以前实测是全部消息的总数）。"
	}
	w.finding(text+"。", meaning)
}

// mailCountsSum 说 mail_counts 各项加起来和 count 是否相等。
func mailCountsSum(mb MailboxCheck) string {
	sum, ok := countSum(mb.MailCounts)
	switch {
	case !ok || !mb.HasCount:
		return ""
	case sum == mb.Count:
		return fmt.Sprintf("，加起来正好是 count=%d", mb.Count)
	}
	return fmt.Sprintf("，加起来是 %d，和 count=%d 对不上", sum, mb.Count)
}

// ───────────────────────── 作品审核 ─────────────────────────

func (w *reportWriter) review(cd *CookieDiagnosis) {
	w.heading("作品审核：状态的取值和审核反馈（feedback）")
	all := mergeCounts(cd.PE.Statuses, cd.PC.Statuses)
	if len(all) > 0 {
		w.finding("两个平台的作品列表里 status 一共见过："+statusCounts(all)+"。",
			"括号里是参考实现（MCDevManager、mcdev_income）的中文说法，注明“参考实现里没有”的平台只能原样显示。审核结果就体现在这个字段的变化上："+
				"审核中（reviewing）之后变成审核通过（accept，等开发者上架）或审核未通过（reject）。参考实现里没有单独的审核记录接口。",
			optional("手机版 item_real_status 的取值：", counts(cd.PE.RealStatuses), len(cd.PE.RealStatuses) > 0),
			optional("电脑版 item_real_status 的取值：", counts(cd.PC.RealStatuses), len(cd.PC.RealStatuses) > 0),
			optional("手机版 status、item_real_status、weak_offline 一起看：", counts(cd.PE.StatusDetails), len(cd.PE.StatusDetails) > 0),
			optional("电脑版 status、item_real_status、weak_offline 一起看：", counts(cd.PC.StatusDetails), len(cd.PC.StatusDetails) > 0),
			"item_real_status 的含义参考实现里没有定论（MCDevManager 猜过 1 已上架、8 系统下架、100 自测中，自己也注明“未查明”），平台不用它。",
		)
	} else {
		w.fact("作品列表这次没拿到，看不了 status 的取值。")
	}
	for _, fc := range cd.Feedback {
		w.feedback(fc)
	}
	if cd.FeedbackNote != "" {
		w.fact(cd.FeedbackNote)
	}
}

func (w *reportWriter) feedback(fc FeedbackCheck) {
	label := ""
	if raw, ok := unquote(fc.Status); ok {
		label = ItemStatusLabel(raw)
	}
	who := fmt.Sprintf("作品 %s（status=%s", fc.Item, fc.Status)
	if label != "" {
		who += "，" + label
	}
	who += "，" + fc.Segment + " 段）的审核反馈"
	if !fc.Tried || (!fc.OK && fc.Decode == "") {
		w.finding(who+"："+resultText(fc.CallResult)+"。", "")
		return
	}
	head := fmt.Sprintf("%s：%s，data 是%s", who, resultText(fc.CallResult), fc.DataKind)
	if fc.FromList {
		head += "（带 feedbacks 数组）"
	}
	head += fmt.Sprintf("，共 %d 条，其中有内容的 %d 条。", fc.Entries, fc.NonEmpty)
	rejected := fc.Status == `"`+ItemStatusReject+`"`
	var meaning string
	switch {
	case fc.Decode != "":
		meaning = "回复的格式和参考实现说的不一样，本包取不了审核意见；下面的字段和类型能帮开发方改。"
	case rejected && fc.NonEmpty > 0:
		meaning = "被驳回的作品能从这个接口取到审核意见：通知里可以带上驳回原因（原文不进报告）。"
	case rejected:
		meaning = "被驳回的作品，这个接口却没给意见：驳回原因要从别处找（比如审核通知消息的正文，但打开消息会把它标成已读）。"
	case fc.NonEmpty == 0:
		meaning = "没被驳回的作品，反馈是空的（和参考实现说的一致）。"
	default:
		meaning = "没被驳回的作品也有反馈（可能是以前的审核意见）：通知时要按状态的变化判断，不能只看有没有反馈。"
	}
	decode := "本包解析：正常"
	if fc.Decode != "" {
		decode = "本包解析：出错（" + fc.Decode + "）"
	}
	w.finding(head, meaning,
		decode,
		optional("每条的字段（类型×条数）：", fieldsText(fc.Fields), len(fc.Fields) > 0),
		optional("意见原文（rich_feedback、feedback、content 里第一个不为空的）：", fc.BodyLengths, fc.BodyLengths != ""),
		optional("", fmt.Sprintf("%d 条带 HTML 标签", fc.WithHTML), fc.WithHTML > 0),
		optional("op_time 的格式（数字换成了 #）：", counts(fc.OpTimeShapes), len(fc.OpTimeShapes) > 0),
		optional("pack_error_code 的取值：", counts(fc.PackErrorCodes), len(fc.PackErrorCodes) > 0),
	)
}

// ───────────────────────── 公告 ─────────────────────────

func (w *reportWriter) announcements(cd *CookieDiagnosis) {
	w.heading("公告：开发者新闻、首页横幅和弹窗")
	w.fact("参考实现里没有专门的公告接口。平台的公告取自站内消息里的系统通知（mcdev_income 把 system_notice 叫“公告”，见“站内消息”一节）" +
		"和首页的开发者新闻；首页的横幅和弹窗只看结构、不接。后两个只在 mcdev_income 的一次浏览器抓包里见过地址。")
	for _, v := range cd.Mailbox.MailCounts {
		if v.Value == MailTypeSystemNotice {
			w.fact(fmt.Sprintf("站内消息里系统通知（公告）类有 %d 封（第一页回复的 mail_counts）。", v.Count))
		}
	}

	nc := cd.News
	switch {
	case !nc.Tried:
		w.finding("开发者新闻（square/news/）："+resultText(nc.CallResult)+"。", "")
	case !nc.OK && nc.Decode == "":
		w.finding("开发者新闻（square/news/）："+resultText(nc.CallResult)+"。", "抓包里的写法现在取不到首页新闻。")
	default:
		meaning := "抓包里的写法现在能用：平台可以按文章地址去重，把新出现的新闻发出去（地址、标题不进报告）。"
		conclusion := "本包解析正常。"
		if nc.Decode != "" {
			conclusion = "回复成功，但本包解析不了（" + nc.Decode + "）。"
			meaning = "回复的格式和抓包里的不一样；下面的字段和类型能帮开发方改。"
		}
		var paging string
		switch pg := nc.Paging; {
		case pg.Skipped != "":
			paging = "翻页参数：" + pg.Skipped
		case !pg.OK:
			paging = "用 " + pg.Query + " 再取一次：" + resultText(pg.CallResult)
		default:
			paging = fmt.Sprintf("用 %s 再取一次：给了 %d 条，span %s，start %s", pg.Query, pg.Returned,
				map[bool]string{true: "起作用", false: "不起作用"}[pg.SpanHonored], map[bool]string{true: "起作用", false: "不起作用"}[pg.StartHonored])
			if !pg.StartHonored {
				paging += "（首页新闻多半只给最新几条，平台每次取一次、按地址去重就行）"
			}
		}
		w.finding(fmt.Sprintf("开发者新闻（square/news/）：%s，%s，给了 %d 条。%s", resultText(nc.CallResult), countText(nc.Count, nc.HasCount), nc.Returned, conclusion), meaning,
			"每条的字段（类型×条数）："+fieldsText(nc.Fields),
			"data 里的字段："+fieldsText(nc.DataFields),
			optional("文章地址的主机：", counts(nc.LinkHosts), len(nc.LinkHosts) > 0),
			optional("标题长度：", nc.TitleLengths, nc.TitleLengths != ""),
			paging,
		)
	}
	w.sketch("首页横幅和弹窗（square/content/）", cd.SquareContent,
		"参考实现没解析过它（抓包里 banner 是轮播图，popup_window、tips 是空的）；popup_window 或 tips 里有东西时，多半就是网页上的弹窗、提示条公告。")
}

func (w *reportWriter) sketch(name string, sc SketchCheck, meaning string) {
	if !sc.Tried || sc.HTTPStatus == 0 {
		w.finding(name+"："+resultText(sc.CallResult)+"。", "")
		return
	}
	shape := sc.Shape
	if shape != "" && shape[0] < 0x80 {
		shape = " " + shape // “回复是 JSON 对象”：中文和英文之间空一格
	}
	text := fmt.Sprintf("%s：%s，回复是%s，%d 字节", name, resultText(sc.CallResult), shape, sc.Bytes)
	if sc.ContentType != "" {
		text += "，Content-Type " + sc.ContentType
	}
	w.finding(text+"。", meaning, optional("结构（路径：类型×个数，不含内容）：", sketchText(sc.Sketch, sc.Omitted), len(sc.Sketch) > 0))
}
