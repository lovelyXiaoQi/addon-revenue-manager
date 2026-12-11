package netease

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// 站内消息、审核反馈、公告这几项探测的测试。假平台见 diagnose_test.go（标准账号有 4 封站内消息、2 条首页新闻、
// 一份平台公告）；不该进报告的原文都带 SECRET，站内消息的编号和具体时间另外查。

func hasMismatch(r *DiagnoseReport, want string) bool {
	return slices.ContainsFunc(r.Mismatches, func(m string) bool { return strings.Contains(m, want) })
}

func wantText(t *testing.T, r *DiagnoseReport, wants ...string) {
	t.Helper()
	text := r.Text()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
}

// noMailOpened：探测从不打开某一封站内消息（打开会被网易标成已读），也只发 GET（假平台里查）。
func noMailOpened(t *testing.T, f *fakePlatform) {
	t.Helper()
	for _, c := range f.allCalls() {
		if strings.HasPrefix(c.Path, "/mailbox/") && c.Path != "/mailbox/" && c.Path != "/mailbox/unread/count" {
			t.Errorf("打开了一封站内消息：%s", c.Path)
		}
	}
}

func TestDiagnoseMailboxStandard(t *testing.T) {
	r, f, _ := diagnose(t, standardAccount(), DiagnoseOptions{})
	assertClean(t, r)
	noMailOpened(t, f)
	mb := r.Cookie.Mailbox
	if !mb.Unread.OK || mb.UnreadCount != 2 || !mb.List.OK || mb.Path != "mailbox/" || mb.Decode != "" || mb.NoSlash.Tried ||
		mb.Count != 4 || !mb.HasCount || mb.ListUnread != 2 || !mb.HasListUnread || mb.Returned != 4 || mb.TimeUnparsed != 0 {
		t.Fatalf("%+v", mb)
	}
	checks := []struct {
		name      string
		got, want []ValueCount
	}{
		{"mail_type", mb.Types, []ValueCount{{`"review_notice"`, 2}, {`"system_notice"`, 1}, {`"notify"`, 1}}},
		{"have_read", mb.ReadFlags, []ValueCount{{"false", 2}, {"true", 2}}},
		{"time", mb.TimeShapes, []ValueCount{{"####-##-## ##:##:##", 4}}},
		{"_id", mb.IDShapes, []ValueCount{{"24 位十六进制（像 MongoDB 的 ObjectId）", 4}}},
		{"数量", mb.DataCounts, []ValueCount{{"count", 4}, {"unread_count", 2}}},
		{"mail_counts", mb.MailCounts, []ValueCount{{"notify", 1}, {"review_notice", 2}, {"system_notice", 1}}},
		{"unread_mail_counts", mb.UnreadCounts, []ValueCount{{"review_notice", 1}, {"system_notice", 1}}},
		{"审核通知的标题", mb.ReviewTitles, []ValueCount{{"含“未通过／不通过／驳回／拒绝”", 1}, {"含“通过”（没有上一类字样）", 1}}},
	}
	for _, c := range checks {
		if !slices.Equal(c.got, c.want) {
			t.Errorf("%s：%v", c.name, c.got)
		}
	}
	if k := fieldKinds(mb.Fields, "have_read"); !slices.Equal(k, []ValueCount{{kindBool, 4}}) {
		t.Errorf("字段：%+v", mb.Fields)
	}
	if mb.Order != orderNewestFirst || mb.UnreadFirst != "未读的都排在已读前面" || mb.TitleLengths != "11～18 个字" {
		t.Errorf("%q %q %q", mb.Order, mb.UnreadFirst, mb.TitleLengths)
	}
	if pg := mb.Paging; !pg.OK || pg.Query != "start=1&span=2" || pg.Returned != 2 || !pg.SpanHonored || !pg.StartHonored {
		t.Errorf("翻页：%+v", pg)
	}
	if end := mb.End; !end.OK || end.Query != "start=4&span=2" || end.Returned != 0 || end.Count != 4 {
		t.Errorf("翻过头：%+v", end)
	}
	if len(mb.Filters) != 2 {
		t.Fatalf("%+v", mb.Filters)
	}
	// 和实测一样：筛出来的只有这一类，count 仍是全部消息的总数，这一类的数在 mail_counts 里。
	if fc := mb.Filters[0]; fc.Type != MailTypeReviewNotice || !fc.OK || fc.Count != 4 || fc.All != 4 || fc.Returned != 2 || fc.Matching != 2 ||
		fc.Expected != 2 || !fc.HasExpected {
		t.Errorf("%+v", fc)
	}
	if fc := mb.Filters[1]; fc.Type != MailTypeSystemNotice || fc.Count != 4 || fc.Returned != 1 || fc.Matching != 1 || fc.Expected != 1 {
		t.Errorf("%+v", fc)
	}
	// 请求：未读数 1 个，列表 5 个（第一页、翻页、翻过头、两个类别）
	var queries []string
	for _, c := range f.callsTo("/mailbox/") {
		queries = append(queries, c.Query)
	}
	if len(f.callsTo("/mailbox/unread/count")) != 1 || strings.Join(queries, " ") !=
		"start=0&span=20 start=1&span=2 start=4&span=2 start=0&span=10&mail_type=review_notice start=0&span=10&mail_type=system_notice" {
		t.Errorf("请求：%v", queries)
	}
	if hasMismatch(r, "站内消息") || hasMismatch(r, "mail_type") {
		t.Errorf("没有不符的地方：%v", r.Mismatches)
	}
	wantText(t, r,
		"站内消息列表（mailbox/，start=0&span=20）：成功（HTTP 200，status=\"ok\"）。count=4，第一页给了 4 封。本包解析正常。",
		"没有打开任何一封", `mail_type 的取值："review_notice"×2（审核通知）、"system_notice"×1（系统通知（公告））、"notify"×1（提醒）`,
		"mail_counts（各类别的消息数）：notify=1（提醒）、review_notice=2（审核通知）、system_notice=1（系统通知（公告）），加起来正好是 count=4",
		"第一页按 time 排：从新到旧；未读的都排在已读前面。", "碰到看到过的那封就可以停",
		"用 start=1&span=2 取站内消息：给了 2 封：span 起作用（最多给 2 封），start 起作用（第一封是第一页的第二封）。",
		"翻过头（start=4&span=2）：给了空列表，count=4。",
		"只要审核通知（mail_type=review_notice）：成功（HTTP 200，status=\"ok\"），count=4，给了 2 封，其中 2 封是这一类（第一页回复的 mail_counts 里这一类是 2）。",
		"筛选时 count 不随筛选变（仍是全部消息的总数），这一类有多少要看 mail_counts",
		"审核通知的标题（这次见到 2 封）", "从标题就能看出审核结果",
		"未读数（mailbox/unread/count）：成功（HTTP 200，status=\"ok\"），未读 2 封；列表回复里的 unread_count 是 2。",
		"站内消息列表 mailbox/ [start=0 span=10 mail_type=review_notice]",
	)
}

func TestDiagnoseMailboxSurprises(t *testing.T) {
	acct := standardAccount()
	acct.mails = []map[string]any{ // 从旧到新，还有一种参考实现里没有的类别
		mail(mailID4, "提醒SECRET", MailTypeNotify, true, "2026-11-01 07:00:00"),
		mail(mailID3, "活动SECRET", "activity_notice", true, "2026-11-10 08:00:00"),
		mail(mailID2, "系统SECRET", MailTypeSystemNotice, false, "2026-11-18 09:00:00"),
	}
	acct.mailIgnoreStart = true
	acct.mailIgnoreType = true
	r, _, _ := diagnose(t, acct, DiagnoseOptions{})
	assertClean(t, r)
	mb := r.Cookie.Mailbox
	if mb.Order != "从旧到新" || mb.UnreadFirst != "未读和已读混着排" || !mb.Paging.OK || mb.Paging.StartHonored || !mb.Paging.SpanHonored ||
		mb.End.Returned != 2 {
		t.Fatalf("%+v", mb)
	}
	for _, want := range []string{
		`参考实现里没有的 mail_type 取值 "activity_notice"（1 封）`,
		"站内消息第一页不是按时间从新到旧排的（从旧到新）",
		"站内消息列表的 start 不起作用",
		"站内消息列表翻过头（start=3&span=2）还给了 2 封",
		"按 mail_type=review_notice 筛选不起作用：给的 3 封里只有 0 封是这一类",
		"按 mail_type=system_notice 筛选不起作用：给的 3 封里只有 1 封是这一类",
	} {
		if !hasMismatch(r, want) {
			t.Errorf("不符里缺“%s”：%v", want, r.Mismatches)
		}
	}
	if hasMismatch(r, "span 不起作用") || hasMismatch(r, "不再是全部消息的总数") || hasMismatch(r, "mail_counts 各项加起来") {
		t.Errorf("span 起作用，count 也和实测一样：%v", r.Mismatches)
	}
	wantText(t, r, `"activity_notice"×1（参考实现里没有）`, "平台不能只看第一页、碰到看到过的就停", "按类别筛不起作用：平台要自己按 mail_type 挑")
}

// count 的两件事和实测不一样时要说出来：筛选时 count 变成了这一类的数；mail_counts 加起来不等于 count。
func TestDiagnoseMailboxCountSurprises(t *testing.T) {
	acct := standardAccount()
	acct.mailFilteredCount = true
	acct.mailCountsExtra = 3
	r, _, _ := diagnose(t, acct, DiagnoseOptions{})
	assertClean(t, r)
	for _, want := range []string{
		"按 mail_type=review_notice 筛选时 count=2，不再是全部消息的总数 4（以前实测筛选时 count 不变）：ListMail 关于 Total 的说明要改",
		"按 mail_type=system_notice 筛选时 count=1，不再是全部消息的总数 4",
		"站内消息的 mail_counts 各项加起来是 7，和 count=4 对不上",
	} {
		if !hasMismatch(r, want) {
			t.Errorf("不符里缺“%s”：%v", want, r.Mismatches)
		}
	}
	wantText(t, r, "加起来是 7，和 count=4 对不上", "筛选时 count 变成了这一类的数（以前实测是全部消息的总数）")
}

// 有一封缺 _id：本包报错（去重要靠编号），探测照样把看到的结构报出来。
func TestDiagnoseMailboxDecodeError(t *testing.T) {
	acct := standardAccount()
	delete(acct.mails[2], "_id")
	acct.mails[3]["time"] = 1763520000 // 数字的时间本包也认
	r, _, _ := diagnose(t, acct, DiagnoseOptions{})
	assertClean(t, r)
	mb := r.Cookie.Mailbox
	if mb.List.OK || mb.Decode != "网易返回的第 3 封站内消息缺少 _id" || mb.Path != "mailbox/" || mb.Returned != 4 || mb.NoSlash.Tried {
		t.Fatalf("%+v", mb)
	}
	if !slices.Contains(mb.IDShapes, ValueCount{"（缺失）", 1}) || !slices.Contains(mb.TimeShapes, ValueCount{"数字（10 位）", 1}) {
		t.Errorf("%v %v", mb.IDShapes, mb.TimeShapes)
	}
	if !hasMismatch(r, "站内消息列表回复成功，但本包解析不了：网易返回的第 3 封站内消息缺少 _id") {
		t.Errorf("%v", r.Mismatches)
	}
	wantText(t, r, "回复成功，但本包解析不了（网易返回的第 3 封站内消息缺少 _id）", "下面的字段和类型能帮开发方改")
}

// 带尾斜杠的写法不行时，换成 MCDevManager 不带尾斜杠的写法再试；后面的检查都用试成功的那个。
func TestDiagnoseMailboxNoSlash(t *testing.T) {
	acct := standardAccount()
	acct.mailNoSlash = true
	r, f, _ := diagnose(t, acct, DiagnoseOptions{})
	assertClean(t, r)
	mb := r.Cookie.Mailbox
	if mb.List.OK || mb.List.HTTPStatus != http.StatusNotFound || !mb.NoSlash.OK || mb.Path != "mailbox" || mb.Count != 4 ||
		!mb.Paging.OK || !mb.Paging.StartHonored || len(mb.Filters) != 2 || !mb.Filters[0].OK {
		t.Fatalf("%+v", mb)
	}
	if n := len(f.callsTo("/mailbox")); n != 5 {
		t.Errorf("不带尾斜杠的请求：%d", n)
	}
	if !hasMismatch(r, "站内消息列表带尾斜杠（mailbox/）不行（网易开发者平台请求失败（HTTP 404）），不带尾斜杠（mailbox，MCDevManager 的写法）可以") {
		t.Errorf("%v", r.Mismatches)
	}
	wantText(t, r, "换成不带尾斜杠的 mailbox 再试：成功", "带尾斜杠不行，不带尾斜杠可以", "站内消息列表 mailbox（不带尾斜杠） [start=0 span=20]")
}

func TestDiagnoseMailboxUnavailable(t *testing.T) {
	acct := standardAccount()
	acct.mailAll = answer{status: http.StatusNotFound, body: "<html>404</html>"}
	r, f, _ := diagnose(t, acct, DiagnoseOptions{})
	assertClean(t, r)
	mb := r.Cookie.Mailbox
	if mb.List.OK || !mb.NoSlash.Tried || mb.NoSlash.OK || mb.Path != "" || mb.Unread.OK || mb.Paging.Query != "" || len(mb.Filters) != 0 {
		t.Fatalf("%+v", mb)
	}
	if n := len(f.callsTo("/mailbox/")) + len(f.callsTo("/mailbox")); n != 2 {
		t.Errorf("第一页都没拿到就不往下做了：%d", n)
	}
	for _, want := range []string{
		"站内消息列表（mailbox/）没取到：网易开发者平台请求失败（HTTP 404）；不带尾斜杠（mailbox）也试了：网易开发者平台请求失败（HTTP 404）。本包的 ListMail 现在用不了",
		"未读消息数（mailbox/unread/count）没取到：网易开发者平台请求失败（HTTP 404）",
	} {
		if !hasMismatch(r, want) {
			t.Errorf("不符里缺“%s”：%v", want, r.Mismatches)
		}
	}
	// 别的检查照做
	if cd := r.Cookie; cd.Stopped != "" || !cd.News.OK || len(cd.Orders) == 0 || !cd.Account.SessOnly.OK {
		t.Fatalf("%+v", cd)
	}
	wantText(t, r, "参考实现的写法现在取不到站内消息")
}

// 站内消息接口说没登录、账号信息接口却认：不算会话失效（别的检查照做），也不换写法再试。
func TestDiagnoseMailboxNotLoggedIn(t *testing.T) {
	acct := standardAccount()
	acct.mailAll = reply(`{"status":"no_login","msg":"请先登录SECRET"}`)
	r, _, _ := diagnose(t, acct, DiagnoseOptions{})
	assertClean(t, r)
	mb := r.Cookie.Mailbox
	if !mb.List.NotLoggedIn || mb.NoSlash.Tried || r.Cookie.Stopped != "" || len(r.Cookie.Orders) == 0 {
		t.Fatalf("%+v %q", mb, r.Cookie.Stopped)
	}
	if !hasMismatch(r, "站内消息列表（mailbox/）没取到：网易说没有登录") {
		t.Errorf("%v", r.Mismatches)
	}
	wantText(t, r, "站内消息接口却说没有登录")
}

func TestDiagnoseMailboxEmpty(t *testing.T) {
	acct := standardAccount()
	acct.mails = nil
	r, f, _ := diagnose(t, acct, DiagnoseOptions{})
	mb := r.Cookie.Mailbox
	if !mb.List.OK || mb.Count != 0 || mb.Returned != 0 || mb.Paging.Skipped == "" || mb.End.Skipped != "一封消息都没有，测不出" ||
		len(mb.Filters) != 0 || !strings.HasPrefix(mb.Order, "看不出") {
		t.Fatalf("%+v", mb)
	}
	if n := len(f.callsTo("/mailbox/")); n != 1 {
		t.Errorf("一封都没有时只取第一页：%d", n)
	}
	if hasMismatch(r, "站内消息") {
		t.Errorf("%v", r.Mismatches)
	}
	wantText(t, r, "第一页不到 2 封，测不出翻页参数", "看不出顺序")
}

func TestDiagnoseFeedback(t *testing.T) {
	acct := standardAccount()
	acct.pe[2]["status"] = ItemStatusReject // 作品 C 被驳回
	acct.feedback = map[string]string{
		"pe/" + idC: `{"feedbacks":[{"rich_feedback":"<p>驳回原因SECRET：图标不清晰</p>","op_time":"2026-11-12 10:00:00","pack_error_code":0}]}`,
	}
	r, f, _ := diagnose(t, acct, DiagnoseOptions{})
	assertClean(t, r, "2026-11-12")
	fb := r.Cookie.Feedback
	// 先查被驳回的 C，再查一个已上架的（A）
	if len(fb) != 2 || len(f.callsTo("/items/categories/pe/"+idC+"/feedback")) != 1 || len(f.callsTo("/items/categories/pe/"+idA+"/feedback")) != 1 {
		t.Fatalf("%+v", fb)
	}
	c := fb[0]
	if c.Item != "4668…3603" || c.Status != `"reject"` || c.Segment != "pe" || !c.OK || c.DataKind != kindObject || !c.FromList ||
		c.Entries != 1 || c.NonEmpty != 1 || c.WithHTML != 1 || c.BodyLengths != "都是 23 个字" || c.Decode != "" ||
		!slices.Equal(c.OpTimeShapes, []ValueCount{{"####-##-## ##:##:##", 1}}) || !slices.Equal(c.PackErrorCodes, []ValueCount{{"0", 1}}) {
		t.Errorf("%+v", c)
	}
	if k := fieldKinds(c.Fields, "rich_feedback"); !slices.Equal(k, []ValueCount{{kindString, 1}}) {
		t.Errorf("%+v", c.Fields)
	}
	a := fb[1]
	if a.Item != "4668…3601" || a.Status != `"online"` || !a.OK || a.FromList || a.Entries != 1 || a.NonEmpty != 0 || a.BodyLengths != "都是 0 个字" {
		t.Errorf("%+v", a)
	}
	if hasMismatch(r, "审核反馈") {
		t.Errorf("%v", r.Mismatches)
	}
	wantText(t, r,
		"作品 4668…3603（status=\"reject\"，审核未通过，pe 段）的审核反馈：成功（HTTP 200，status=\"ok\"），data 是对象（带 feedbacks 数组），共 1 条，其中有内容的 1 条。",
		"被驳回的作品能从这个接口取到审核意见", "没被驳回的作品，反馈是空的",
		`status 一共见过："online"×4（已上架）`, `"reject"×1（审核未通过）`,
		"审核反馈 pe 作品 4668…3603",
	)
}

func TestDiagnoseFeedbackSurprises(t *testing.T) {
	acct := standardAccount()
	acct.pe[1]["status"] = ItemStatusSystemOffline // B：反馈里没有认得的字段
	acct.pe[2]["status"] = ItemStatusReject        // C：被驳回，反馈却是空的
	acct.pc[1]["status"] = "auditing"              // 电脑版的 P：参考实现里没有的状态
	acct.feedback = map[string]string{
		"pe/" + idA: `{"feedback":["列表SECRET"]}`, // A：本包解析不了
		"pe/" + idB: `{"reason":"原因SECRET"}`,
		"pe/" + idC: `{"feedback":"","op_time":"","rich_feedback":""}`,
	}
	r, _, _ := diagnose(t, acct, DiagnoseOptions{})
	assertClean(t, r)
	if fb := r.Cookie.Feedback; len(fb) != 3 || fb[0].Status != `"reject"` || fb[1].Status != `"system_offline"` || fb[2].Status != `"online"` {
		t.Fatalf("%+v", fb)
	}
	for _, want := range []string{
		`作品 4668…3603（"reject"，pe 段）的审核反馈是空的：被驳回的作品，这个接口却没给驳回原因`,
		`作品 4668…3602（"system_offline"，pe 段）的审核反馈里没有 rich_feedback、feedback、content 中的任何一个字段`,
		`作品 4668…3601（"online"，pe 段）的审核反馈回复成功，但本包解析不了：网易返回的第 1 条审核反馈的 feedback 格式不对`,
		`作品列表（comp 段）里出现了参考实现里没有的 status 取值 "auditing"（1 个作品）`,
	} {
		if !hasMismatch(r, want) {
			t.Errorf("不符里缺“%s”：%v", want, r.Mismatches)
		}
	}
	wantText(t, r, `"auditing"×1（参考实现里没有）`, "被驳回的作品，这个接口却没给意见")
}

func TestDiagnoseNewsAndSquareContent(t *testing.T) {
	r, f, _ := diagnose(t, standardAccount(), DiagnoseOptions{})
	assertClean(t, r)
	nc := r.Cookie.News
	if !nc.OK || nc.Decode != "" || nc.Count != 2 || nc.Returned != 2 || !slices.Equal(nc.LinkHosts, []ValueCount{{"mc.163.com", 2}}) ||
		nc.TitleLengths != "都是 11 个字" || fieldKinds(nc.Fields, "link") == nil {
		t.Fatalf("%+v", nc)
	}
	// 假平台不认 start / span（和实测一样，永远是最新几条）：不算不符
	if pg := nc.Paging; !pg.OK || pg.StartHonored || !pg.SpanHonored || pg.Returned != 2 {
		t.Errorf("%+v", pg)
	}
	sc := r.Cookie.SquareContent
	if !sc.OK || sc.Shape != "JSON 对象" || sc.Omitted != 0 ||
		!slices.Equal(fieldKinds(sc.Sketch, "data.data.banner[].jump_type"), []ValueCount{{kindString, 1}}) ||
		!slices.Equal(fieldKinds(sc.Sketch, "data.data.popup_window"), []ValueCount{{kindArray, 1}}) {
		t.Errorf("%+v", sc)
	}
	// 探测只访问开发者平台：请求明细里的主机全是它。
	for _, q := range r.Requests {
		if q.Host != apiHost {
			t.Errorf("访问了 %s", q.Host)
		}
	}
	if len(f.allCalls()) != len(r.Requests) {
		t.Errorf("请求数：%d / %d", len(f.allCalls()), len(r.Requests))
	}
	if hasMismatch(r, "新闻") || hasMismatch(r, "公告") {
		t.Errorf("%v", r.Mismatches)
	}
	wantText(t, r,
		"开发者新闻（square/news/）：成功（HTTP 200，status=\"ok\"），count=2，给了 2 条。本包解析正常。",
		"文章地址的主机：mc.163.com×2", "用 start=1&span=2 再取一次：给了 2 条，span 起作用，start 不起作用",
		"首页横幅和弹窗（square/content/）：成功（HTTP 200，status=\"ok\"），回复是 JSON 对象",
		"data.data.banner[].jump_type（字符串×1）",
		"站内消息里系统通知（公告）类有 1 封",
	)
	if strings.Contains(r.Text(), "平台公告服务") {
		t.Error("平台公告服务不再探测")
	}
}

func TestJSONBodyShapes(t *testing.T) {
	for _, tc := range []struct {
		body, shape string
		sketched    bool
	}{
		{`callback_1({"list":[{"title":"公告SECRET"}]});`, "JSONP（一个函数调用包着 JSON）", true},
		{`window.notices.load( [1,2] )`, "JSONP（一个函数调用包着 JSON）", true},
		{"\xef\xbb\xbf" + `  {"a":1}`, "JSON 对象", true}, // 开头带 BOM
		{`[{"a":1}]`, "JSON 数组", true},
		{`<html><body>公告SECRET</body></html>`, "HTML 或 XML", false},
		{`{"a":`, "看着像 JSON，但解析不了（可能不完整）", false},
		{``, "空的", false},
		{`"一段话SECRET"`, "JSON 的单个值（不是对象也不是数组）", false},
		{`alert(1); x(`, "别的文字（不是 JSON）", false},
		{`1x({"a":1})`, "别的文字（不是 JSON）", false}, // 函数名不能以数字开头
	} {
		inner, shape := jsonBody([]byte(tc.body))
		if shape != tc.shape || (inner != nil) != tc.sketched {
			t.Errorf("%q → %q %s", tc.body, shape, inner)
		}
	}
	// JSONP 里的 JSON 照样能列出结构
	inner, _ := jsonBody([]byte(`cb({"notice":{"items":[{"id":"x"},{"id":"y","extra":null}]}})`))
	got, _ := sketchJSON(inner)
	if !slices.Equal(fieldKinds(got, "notice.items[].id"), []ValueCount{{kindString, 2}}) ||
		!slices.Equal(fieldKinds(got, "notice.items[].extra"), []ValueCount{{kindNull, 1}}) {
		t.Fatalf("%+v", got)
	}
}

func TestSketchJSON(t *testing.T) {
	raw := json.RawMessage(`{"b":[{"x":1,"y":"s"},{"x":2}],"a":{"4668510487232153601":true,"ok":null},"c":[[1,"2"]]}`)
	got, omitted := sketchJSON(raw)
	var lines []string
	for _, f := range got {
		lines = append(lines, f.Name+"="+counts(f.Kinds))
	}
	want := []string{
		"a=对象×1", "a.（不像字段名的键）=真假值×1", "a.ok=null×1", // 像编号的键换掉
		"b=数组×1", "b[]=对象×2", "b[].x=数字×2", "b[].y=字符串×1",
		"c=数组×1", "c[]=数组×1", "c[][]=数字×1、字符串×1",
	}
	if !slices.Equal(lines, want) || omitted != 0 {
		t.Fatalf("%q %d", lines, omitted)
	}
	// 太深的不往下看，太多的不列
	deep := strings.Repeat(`{"k":`, maxSketchDepth+3) + "1" + strings.Repeat("}", maxSketchDepth+3)
	got, _ = sketchJSON(json.RawMessage(deep))
	if len(got) != maxSketchDepth {
		t.Errorf("深度：%d", len(got))
	}
	var many []string
	for i := range maxSketchPaths + 5 {
		many = append(many, `"f`+strconv.Itoa(i)+`":1`)
	}
	got, omitted = sketchJSON(json.RawMessage("{" + strings.Join(many, ",") + "}"))
	if len(got) != maxSketchPaths || omitted != 5 {
		t.Errorf("%d %d", len(got), omitted)
	}
}

// 请求数到了上限：这几项都没做，报告里说明，不算不符。
func TestDiagnoseInboxSkippedOnBudget(t *testing.T) {
	r, f, _ := diagnose(t, standardAccount(), DiagnoseOptions{MaxRequests: 5})
	cd := r.Cookie
	if len(f.callsTo("/mailbox/")) != 0 || cd.Mailbox.List.Tried || !strings.HasPrefix(cd.Mailbox.List.Problem, "没做：") ||
		cd.News.Tried || cd.SquareContent.Tried || len(cd.Feedback) == 0 || cd.Feedback[0].Tried {
		t.Fatalf("%+v", cd.Mailbox)
	}
	if hasMismatch(r, "站内消息") || hasMismatch(r, "审核反馈") || hasMismatch(r, "新闻") {
		t.Errorf("%v", r.Mismatches)
	}
	wantText(t, r, "站内消息列表：没做："+errProbeBudget.Error(), "开发者新闻（square/news/）：没做：")
}

func TestMailHelpers(t *testing.T) {
	for in, want := range map[string]string{
		`"6740aa01b2c3d4e5f6a7b801"`: "24 位十六进制（像 MongoDB 的 ObjectId）",
		`"12345"`:                    "5 位数字",
		`12345`:                      "数字",
		`"mail-1_a"`:                 "8 个字符（字母、数字、_、-）",
		`"a b"`:                      "含别的字符（本包不认，会报错）",
		`""`:                         `""`,
		`null`:                       "null",
		`{}`:                         "（对象）",
	} {
		if got := mailIDShape(json.RawMessage(in), true); got != want {
			t.Errorf("%s → %q", in, got)
		}
	}
	for title, want := range map[string]string{
		"作品审核未通过":   "含“未通过／不通过／驳回／拒绝”",
		"您的作品被驳回了":  "含“未通过／不通过／驳回／拒绝”",
		"作品审核通过":    "含“通过”（没有上一类字样）",
		"作品已下架":     "含“下架”",
		"作品已上架":     "含“上架”",
		"关于春节安排的通知": "这几种字样都不含",
	} {
		if got := reviewTitleKind(title); got != want {
			t.Errorf("%q → %q", title, got)
		}
	}
	if got := unreadFirst([]bool{false, false, true}); got != "未读的都排在已读前面" {
		t.Error(got)
	}
	if got := unreadFirst([]bool{true, false}); got != "未读和已读混着排" {
		t.Error(got)
	}
	if got := unreadFirst([]bool{true, true}); !strings.HasPrefix(got, "看不出") {
		t.Error(got)
	}
	if got := mediaType("Application/JSON; charset=utf-8"); got != "application/json" {
		t.Error(got)
	}
	if got := mediaType("text/html\x00<script>"); got != "（异常）" {
		t.Error(got)
	}
}
