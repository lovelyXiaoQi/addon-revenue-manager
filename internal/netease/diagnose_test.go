package netease

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/bjtime"
)

// 探测用的假开发者平台：一个可配置的“账号”，按路径和查询参数回答。
// 所有不该出现在报告里的原文都带 SECRET 字样（作品 ID、具体时间另外单独查）。

const (
	idA = "4668510487232153601"
	idB = "4668510487232153602"
	idC = "4668510487232153603"
	idP = "4766510487232153699" // 只在电脑版
	// 具体的发货时间不能进报告（只报格式）。
	shipA      = "2026-11-04T00:01:39+08:00"
	shipB      = "2026-11-03 21:15:02"
	shipRecent = "2026-11-18T10:00:00+08:00" // 假时钟的“现在”是 2026-11-20 16:00（北京时间）
	// testUserID 是假账号的 user_id（users/me）：值不能进报告。
	testUserID = "20876543210"
	// noField 放在 fakeAccount.userID 里表示回复里没有 user_id 这个字段。
	noField = "（没有这个字段）"
)

type fakeAccount struct {
	pe, pc     []map[string]any
	java       string // same（同 comp）、error、different
	tpDrop     int    // is_third_party=false 时手机版少给前几个
	pageCap    int    // 作品列表每页最多给几条（0 不限）
	startIgnor bool   // 作品列表不认 start
	countExtra int    // 作品列表的 count 比实际多报几个
	orders     map[string][]map[string]any
	orderCap   int    // 订单最多给几条（0 不限），超了就截断
	orderPage  bool   // 订单接口认 start / span
	filterBy   string // 订单的 begin_time / end_time 按哪个字段筛：默认 ship_time；"none" 表示不筛；"day" 表示只按发货日期筛（不看时刻）
	countStep  int    // 作品列表从第二页起 count 多报几个（翻页途中总数变了）
	sessOnlyOK bool   // 只带 NTES_SESS 时也认
	expired    bool   // 会话已失效
	meCookies  []string
	userID     any  // users/me 的 user_id：nil 用 testUserID；noField 表示没有这个字段
	userIDSess any  // 只带 NTES_SESS 时的 user_id（nil 同 userID）
	failPE     bool // 手机版列表回 HTTP 500
	ordersGone bool // 订单接口说没登录（会话中途失效）

	// 站内消息、审核反馈、公告（用法见 diagnose_inbox_test.go）。
	mails             []map[string]any  // 站内消息，从新到旧
	mailNoSlash       bool              // 只认不带尾斜杠的 mailbox
	mailIgnoreStart   bool              // 站内消息列表不认 start
	mailIgnoreType    bool              // 站内消息列表不认 mail_type
	mailFilteredCount bool              // 按类别筛时 count 是这一类的数（实测不是）
	mailCountsExtra   int               // mail_counts 里 notify 多报几封（加起来就和 count 对不上）
	mailUnread        string            // mailbox/unread/count 的 data（空 = 按 mails 数）
	mailAll           answer            // 不为空时，站内消息的接口（列表、未读数）都这样回答
	feedback          map[string]string // "段/作品ID" → 审核反馈的 data（JSON）；没有的给空反馈
	news              string            // square/news/ 的 data（JSON）
}

// 标准账号的站内消息编号（24 位十六进制，像网易实际用的 ObjectId）：不能出现在报告里。
const (
	mailID1 = "6740aa01b2c3d4e5f6a7b801"
	mailID2 = "6740aa01b2c3d4e5f6a7b802"
	mailID3 = "6740aa01b2c3d4e5f6a7b803"
	mailID4 = "6740aa01b2c3d4e5f6a7b804"
)

func mail(id, title, typ string, read any, at any) map[string]any {
	return map[string]any{"_id": id, "title": title, "mail_type": typ, "have_read": read, "time": at}
}

func standardMails() []map[string]any {
	return []map[string]any{
		mail(mailID1, "审核通知SECRET：作品未通过审核", MailTypeReviewNotice, false, "2026-11-19 10:00:00"),
		mail(mailID2, "系统通知SECRET：春节安排", MailTypeSystemNotice, false, "2026-11-18 09:00:00"),
		mail(mailID3, "审核通知SECRET：作品审核通过", MailTypeReviewNotice, true, "2026-11-10 08:00:00"),
		mail(mailID4, "提醒SECRET：结算", MailTypeNotify, true, "2026-11-01 07:00:00"),
	}
}

const standardNews = `{"count":2,"data":[` +
	`{"title":"新闻标题SECRET一","content":"摘要SECRET一","link":"https://mc.163.com/developer_cn/news/SECRET-1.html"},` +
	`{"title":"新闻标题SECRET二","content":"摘要SECRET二","link":"https://mc.163.com/developer_cn/news/SECRET-2.html"}]}`

func item(id, name, status string, price any) map[string]any {
	return map[string]any{
		"item_id": id, "item_name": name, "status": status, "price_type": "diamond", "price": price,
		"online_time": "2026-01-02 10:00:00", "create_time": "CREATE-SECRET-" + id[15:], "pri_type": 0,
		"weak_offline_reason": "说明SECRET文字",
	}
}

func order(i int, point any, refund any, ship any) map[string]any {
	return map[string]any{
		"app_orderid": fmt.Sprintf("ORDER-SECRET-%03d", i), "app_uid": fmt.Sprintf("BUYER-SECRET-%03d", i),
		"point": point, "point_type": "付费钻石", "refund_status": refund, "ship_time": ship,
		"product_name": "商品名SECRET", "price": 100, "price_type": "diamond", "discount": 1, "purchase_limit": 0,
	}
}

// standardAccount：手机版 3 个作品、电脑版 2 个（一个和手机版同 ID 同名，一个只在电脑版、用 relate_item_id 指向手机版）；
// 作品 A 有 3 笔订单。
func standardAccount() *fakeAccount {
	pcOnly := item(idP, "作品名SECRET丙电脑版", "online", 600)
	pcOnly["relate_item_id"] = idC
	pcOnly["sync_pc_flag"] = true
	return &fakeAccount{
		pe: []map[string]any{
			item(idA, "作品名SECRET甲", "online", 1500),
			item(idB, "作品名SECRET乙", "online", "800"),
			item(idC, "作品名SECRET丙", "init", 0),
		},
		pc:   []map[string]any{item(idA, "作品名SECRET甲", "online", 1500), pcOnly},
		java: "same",
		orders: map[string][]map[string]any{
			"pe/" + idA: {
				order(1, 100, "", shipA),
				order(2, "200", "已退款", shipB),
				order(3, 300, nil, shipA),
			},
		},
		sessOnlyOK: true,
		mails:      standardMails(),
		news:       standardNews,
	}
}

type fakePlatform struct {
	t     *testing.T
	acct  *fakeAccount
	srv   *httptest.Server
	clock *fakeClock

	mu    sync.Mutex
	calls []platformCall
}

type platformCall struct {
	Path, Query, Cookie string
	At                  time.Time
}

func newFakePlatform(t *testing.T, acct *fakeAccount) (*fakePlatform, *Client) {
	t.Helper()
	f := &fakePlatform{t: t, acct: acct, clock: newFakeClock()}
	f.srv = httptest.NewTLSServer(f)
	t.Cleanup(f.srv.Close)
	c := &Client{
		HTTP:    &http.Client{Transport: f.srv.Client().Transport, Timeout: 10 * time.Second},
		APIBase: f.srv.URL, URSBase: f.srv.URL,
		Now: f.clock.Now, Sleep: f.clock.Sleep,
	}
	return f, c
}

func (f *fakePlatform) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		f.t.Errorf("Cookie 模式只该发 GET，收到 %s %s", r.Method, r.URL.Path)
	}
	f.mu.Lock()
	f.calls = append(f.calls, platformCall{Path: r.URL.Path, Query: r.URL.RawQuery, Cookie: r.Header.Get("Cookie"), At: f.clock.Now()})
	f.mu.Unlock()
	a := f.answer(r.URL.Path, r.URL.Query(), r.Header.Get("Cookie"))
	for _, c := range a.cookies {
		w.Header().Add("Set-Cookie", c)
	}
	w.WriteHeader(a.status)
	io.WriteString(w, a.body)
}

// callsTo 是路径是 path 的请求。
func (f *fakePlatform) callsTo(path string) []platformCall {
	var out []platformCall
	for _, c := range f.allCalls() {
		if c.Path == path {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakePlatform) allCalls() []platformCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]platformCall(nil), f.calls...)
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func (f *fakePlatform) answer(path string, q url.Values, cookie string) answer {
	a := f.acct
	switch {
	case path == "/users/me":
		if a.expired || (!a.sessOnlyOK && !strings.Contains(cookie, "P_INFO=")) {
			return reply(`{"status":"no_login","msg":"请先登录SECRET"}`)
		}
		uid := a.userID
		if a.userIDSess != nil && !strings.Contains(cookie, "P_INFO=") {
			uid = a.userIDSess
		}
		if uid == nil {
			uid = testUserID
		}
		field := `"user_id":` + mustJSON(uid) + `,`
		if uid == noField {
			field = ""
		}
		return reply(`{"status":"ok","data":{`+field+`"nickname":"昵称SECRET小明","level":3,"uid":"UID-SECRET-9","head_img":"https://img.example/HEAD-SECRET.png","onsale_item_count":3}}`, a.meCookies...)
	case strings.HasPrefix(path, "/items/categories/"):
		parts := strings.Split(strings.Trim(strings.TrimPrefix(path, "/items/categories/"), "/"), "/")
		switch {
		case len(parts) == 1:
			return f.list(parts[0], q)
		case len(parts) == 3 && parts[2] == "incomes":
			return f.orders(parts[0], parts[1], q)
		case len(parts) == 3 && parts[2] == "feedback" && !strings.HasSuffix(path, "/"):
			if data, ok := a.feedback[parts[0]+"/"+parts[1]]; ok {
				return reply(`{"status":"ok","data":` + data + `}`)
			}
			return reply(`{"status":"ok","data":{"feedback":"","op_time":"","rich_feedback":""}}`)
		}
	case a.mailAll.status != 0 && (path == "/mailbox/unread/count" || path == "/mailbox/" || path == "/mailbox"):
		return a.mailAll
	case path == "/mailbox/unread/count":
		if a.mailUnread != "" {
			return reply(`{"status":"ok","data":` + a.mailUnread + `}`)
		}
		return reply(`{"status":"ok","data":{"count":` + strconv.Itoa(f.unreadMails()) + `}}`)
	case path == "/mailbox/" || path == "/mailbox":
		return f.mailbox(path, q)
	case strings.HasPrefix(path, "/mailbox/"):
		f.t.Errorf("探测不该打开某一封站内消息（会被标成已读）：%s", path)
	case path == "/square/news/" && a.news != "":
		return reply(`{"status":"ok","data":` + a.news + `}`)
	case path == "/square/content/":
		return reply(`{"status":"ok","data":{"data":{"banner":[{"content_category":"","content_pic":"https://img.example/BANNER-SECRET.png",` +
			`"content_text":"横幅SECRET","jump_target":"https://example.com/JUMP-SECRET","jump_type":"url"}],"popup_window":[],"tips":[]}}}`)
	}
	return answer{status: http.StatusNotFound, body: `{"status":"error","msg":"没有这个接口"}`}
}

func (f *fakePlatform) unreadMails() int {
	n := 0
	for _, m := range f.acct.mails {
		if m["have_read"] != true {
			n++
		}
	}
	return n
}

// mailbox 回答站内消息列表：按 mail_type 筛、按 start / span 切；mail_counts 是各类别的总数。和实测一样，按类别筛时
// count 仍是全部消息的总数（mailFilteredCount 为真时改成这一类的数）。
func (f *fakePlatform) mailbox(path string, q url.Values) answer {
	a := f.acct
	if (path == "/mailbox/") == a.mailNoSlash {
		return answer{status: http.StatusNotFound, body: "<html>404 Not Found</html>"}
	}
	list := a.mails
	if t := q.Get("mail_type"); t != "" && !a.mailIgnoreType {
		var kept []map[string]any
		for _, m := range list {
			if m["mail_type"] == t {
				kept = append(kept, m)
			}
		}
		list = kept
	}
	count := len(a.mails)
	if a.mailFilteredCount {
		count = len(list)
	}
	start, _ := strconv.Atoi(q.Get("start"))
	span, _ := strconv.Atoi(q.Get("span"))
	if !a.mailIgnoreStart {
		list = list[min(start, len(list)):]
	}
	if span > 0 && len(list) > span {
		list = list[:span]
	}
	if list == nil {
		list = []map[string]any{}
	}
	all, unread := map[string]int{}, map[string]int{}
	for _, m := range a.mails {
		t, _ := m["mail_type"].(string)
		all[t]++
		if m["have_read"] != true {
			unread[t]++
		}
	}
	if a.mailCountsExtra != 0 {
		all[MailTypeNotify] += a.mailCountsExtra
	}
	return reply(`{"status":"ok","data":{"count":` + strconv.Itoa(count) + `,"unread_count":` + strconv.Itoa(f.unreadMails()) +
		`,"mail":` + mustJSON(list) + `,"mail_counts":` + mustJSON(all) + `,"unread_mail_counts":` + mustJSON(unread) + `}}`)
}

func (f *fakePlatform) list(seg string, q url.Values) answer {
	a := f.acct
	var items []map[string]any
	switch seg {
	case "pe":
		if a.failPE {
			return answer{status: http.StatusInternalServerError, body: "oops"}
		}
		items = a.pe
		if q.Get("is_third_party") == "false" && a.tpDrop > 0 {
			items = items[a.tpDrop:]
		}
	case "comp":
		items = a.pc
	case "java":
		switch a.java {
		case "error":
			return reply(`{"status":"error","msg":"类别不对SECRET"}`)
		case "different":
			items = a.pc[:1]
		default:
			items = a.pc
		}
	default:
		return reply(`{"status":"error"}`)
	}
	count := len(items) + a.countExtra
	start, _ := strconv.Atoi(q.Get("start"))
	span, _ := strconv.Atoi(q.Get("span"))
	if start > 0 {
		count += a.countStep
	}
	if !a.startIgnor {
		items = items[min(start, len(items)):]
	}
	limit := span
	if a.pageCap > 0 && (limit == 0 || limit > a.pageCap) {
		limit = a.pageCap
	}
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	if items == nil {
		items = []map[string]any{}
	}
	return reply(`{"status":"ok","data":{"count":` + strconv.Itoa(count) + `,"item":` + mustJSON(items) + `}}`)
}

func (f *fakePlatform) orders(seg, id string, q url.Values) answer {
	a := f.acct
	if a.ordersGone {
		return reply(`{"status":"no_login"}`)
	}
	begin, err1 := time.Parse("2006-01-02T15:04:05.000Z", q.Get("begin_time"))
	end, err2 := time.Parse("2006-01-02T15:04:05.000Z", q.Get("end_time"))
	if err1 != nil || err2 != nil {
		f.t.Errorf("订单请求的时间段不对：%v", q)
	}
	var list []map[string]any
	for _, o := range a.orders[seg+"/"+id] {
		field := a.filterBy
		if field == "" || field == "day" {
			field = "ship_time"
		}
		// 筛选用的时间解析不了（或者不筛）就照给，和“网易不按它筛”一样。
		if s, _ := o[field].(string); field != "none" {
			t, ok := parseShipTime(s)
			switch {
			case !ok:
			case a.filterBy == "day":
				if d := bjtime.Of(t); d < bjtime.Of(begin) || d > bjtime.Of(end) {
					continue
				}
			case t.Before(begin) || t.After(end):
				continue
			}
		}
		list = append(list, o)
	}
	if rs := q.Get("refund_status"); rs != "" {
		var kept []map[string]any
		for _, o := range list {
			if rs == "310" && o["refund_status"] == "已退款" {
				kept = append(kept, o)
			}
		}
		list = kept
	}
	count := len(list)
	if a.orderPage && q.Has("start") {
		start, _ := strconv.Atoi(q.Get("start"))
		span, _ := strconv.Atoi(q.Get("span"))
		list = list[min(start, len(list)):]
		if span > 0 && len(list) > span {
			list = list[:span]
		}
	}
	if a.orderCap > 0 && len(list) > a.orderCap {
		list = list[:a.orderCap]
	}
	if list == nil {
		list = []map[string]any{}
	}
	return reply(`{"status":"ok","data":{"count":` + strconv.Itoa(count) + `,"total_diamonds":600,"total_points":0,"orders":` + mustJSON(list) + `}}`)
}

// pastedSession 是粘贴进来的 Cookie：NTES_SESS 和 P_INFO 的值都带 SECRET。
func pastedSession(t *testing.T) *Session {
	t.Helper()
	s, err := SessionFromCookieHeader("NTES_SESS=COOKIE-SECRET-sess-0001; P_INFO=COOKIE-SECRET-pinfo-0002; _ntes_nuid=COOKIE-SECRET-nuid-0003")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func diagnose(t *testing.T, acct *fakeAccount, opt DiagnoseOptions) (*DiagnoseReport, *fakePlatform, *Session) {
	t.Helper()
	f, c := newFakePlatform(t, acct)
	s := pastedSession(t)
	r := c.Diagnose(context.Background(), s, opt)
	if r == nil || r.Cookie == nil {
		t.Fatal("应返回 Cookie 模式的报告")
	}
	return r, f, s
}

// around 取 text 里第 i 个字节前后的一段（按字符切，不切坏汉字），用于错误信息。
func around(text string, i int) string {
	r := []rune(text[:i])
	before := string(r[max(0, len(r)-30):])
	after := []rune(text[i:])
	return before + string(after[:min(len(after), 60)])
}

// dateTimePattern 是带时刻的日期（2026-11-04 00:01、2026-11-04T00:01）：报告里哪儿都不该有。
var dateTimePattern = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}`)

// withoutListingSection 去掉报告里“上游事实一”那一节（逐个列出作品的时间，只到日）。
func withoutListingSection(text string) string {
	var b strings.Builder
	skipping := false
	for _, line := range strings.SplitAfter(text, "\n") {
		if line != "" && line[0] != ' ' && line[0] != '\n' {
			skipping = strings.Contains(line, "、上游事实一：")
		}
		if !skipping {
			b.WriteString(line)
		}
	}
	return b.String()
}

// assertClean：报告的文字和结构里都不能有敏感原文，安全网也不该被触发（触发说明探测逻辑自己漏了）。
func assertClean(t *testing.T, r *DiagnoseReport, extra ...string) {
	t.Helper()
	js, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	dump := []string{r.Text(), string(js), fmt.Sprintf("%#v %+v", r, r)}
	if r.Cookie != nil {
		dump = append(dump, fmt.Sprintf("%#v", *r.Cookie))
	}
	if r.Login != nil {
		dump = append(dump, fmt.Sprintf("%#v", *r.Login))
	}
	secrets := append([]string{"SECRET", "Secret", idA, idB, idC, idP, shipA, shipB, shipRecent, mailID1, mailID2, mailID3, mailID4,
		testUserID}, extra...)
	for _, text := range dump {
		for _, s := range secrets {
			if i := strings.Index(text, s); i >= 0 {
				t.Errorf("报告里出现了 %q：…%s…", s, around(text, i))
			}
		}
	}
	// 报告的文字里不该有任何具体日期（发货时间、下单时间、一天窗口是哪天都不报）；唯一的例外是“上游事实一”逐个列出的
	// 作品时间，那里只写到日。结构里的 Started 是探测开始的时间，不算。
	text := r.Text()
	if loc := dateTimePattern.FindStringIndex(text); loc != nil {
		t.Errorf("报告里出现了具体时刻：…%s…", around(text, loc[0]))
	}
	if outside := withoutListingSection(text); strings.Contains(outside, "2026-") {
		t.Errorf("报告里出现了具体日期：…%s…", around(outside, strings.Index(outside, "2026-")))
	}
	if r.Scrubbed != 0 {
		t.Errorf("安全网替换了 %d 处：探测逻辑本身漏了敏感内容\n%s", r.Scrubbed, r.Text())
	}
}

func TestDiagnoseStandardAccount(t *testing.T) {
	acct := standardAccount()
	acct.meCookies = []string{"NTES_SESS=COOKIE-SECRET-rotated-0009; Domain=.163.com; Path=/; Secure"}
	r, f, s := diagnose(t, acct, DiagnoseOptions{Input: "粘贴的 Cookie"})
	cd := r.Cookie
	assertClean(t, r)

	if !cd.LoggedIn || cd.Stopped != "" {
		t.Fatalf("应做完全部检查：%+v", cd.Stopped)
	}
	if want := []string{"NTES_SESS（.163.com）", "P_INFO（.163.com）", "_ntes_nuid（.163.com）"}; !slices.Equal(cd.Cookies, want) {
		t.Errorf("输入的 Cookie：%v", cd.Cookies)
	}
	// 账号信息：两种都行
	if !cd.Account.Full.OK || !cd.Account.SessOnly.OK || !slices.Equal(cd.Account.SessOnlySent, []string{"NTES_SESS"}) ||
		len(cd.Account.FullSent) != 3 {
		t.Errorf("账号信息：%+v", cd.Account)
	}
	if k := fieldKinds(cd.Account.Fields, "level"); len(k) != 1 || k[0].Value != kindNumber {
		t.Errorf("users/me 的字段：%+v", cd.Account.Fields)
	}

	// 作品列表
	pe := cd.PE
	if !pe.OK || pe.Count != 3 || pe.FirstPage != 3 || pe.Items != 3 || pe.Pages != 1 || pe.BadIDs != 0 {
		t.Errorf("手机版列表：%+v", pe)
	}
	if k := fieldKinds(pe.Fields, "price"); !slices.Equal(k, []ValueCount{{kindNumber, 2}, {kindString, 1}}) {
		t.Errorf("price 的类型：%v", k)
	}
	if !slices.Equal(pe.Statuses, []ValueCount{{`"online"`, 2}, {`"init"`, 1}}) ||
		!slices.Equal(pe.IDLengths, []ValueCount{{"19 位", 3}}) || !slices.Equal(pe.IDPrefixes, []ValueCount{{"46", 3}}) ||
		!slices.Equal(pe.IDKinds, []ValueCount{{kindString, 3}}) {
		t.Errorf("手机版列表的统计：%+v %+v %+v %+v", pe.Statuses, pe.IDLengths, pe.IDPrefixes, pe.IDKinds)
	}
	if pc := cd.PC; !pc.OK || pc.Segment != "comp" || pc.Count != 2 || !slices.Equal(pc.SyncFlags, []ValueCount{{"true", 1}}) {
		t.Errorf("电脑版列表：%+v", pc)
	}
	// 参数
	if v := cd.ThirdPartyPE; !v.OK || !v.Compared || !v.SameIDs {
		t.Errorf("is_third_party：%+v", v)
	}
	if v := cd.Java; !v.OK || !v.Compared || !v.SameIDs {
		t.Errorf("java：%+v", v)
	}
	if p := cd.Paging; !p.OK || !p.SpanHonored || !p.StartHonored || p.Returned != 2 || p.Segment != "pe" {
		t.Errorf("翻页：%+v", p)
	}
	// 两个平台
	o := cd.Overlap
	if !o.Done || o.PE != 3 || o.PC != 2 || o.Shared != 1 || o.SharedSameName != 1 || o.PCWithRelate != 1 ||
		o.PCRelateToPE != 1 || o.RelatedDiffName != 1 || o.PCSyncFlag != 1 {
		t.Errorf("重合：%+v", o)
	}
	// 订单：自动挑选先试上架、有价格的（A、B、只在电脑版的 P），再试其余的（C），想找两个有订单的；只有 A 有
	if len(cd.Orders) != 4 || cd.OrderNote != "" {
		t.Fatalf("订单检查：%+v %q", cd.Orders, cd.OrderNote)
	}
	oa := cd.Orders[0]
	if oa.Item != "4668…3601" || oa.Segment != "pe" || oa.Listed != "pe+pc" || !oa.OK || oa.Count != 3 || oa.Returned != 3 ||
		oa.Truncated || oa.Decode != "" || oa.ShipTimeUnparsed != 0 {
		t.Errorf("作品 A 的订单：%+v", oa)
	}
	if !slices.Equal(oa.PointKinds, []ValueCount{{kindNumber, 2}, {kindString, 1}}) ||
		!slices.Equal(oa.ShipTimeShapes, []ValueCount{{"####-##-##T##:##:##+08:00", 2}, {"####-##-## ##:##:##", 1}}) ||
		!slices.Equal(oa.PointTypes, []ValueCount{{`"付费钻石"`, 3}}) ||
		!slices.Equal(oa.RefundStatuses, []ValueCount{{`""`, 1}, {`"已退款"`, 1}, {"null", 1}}) {
		t.Errorf("作品 A 的订单统计：%+v %+v %+v %+v", oa.PointKinds, oa.ShipTimeShapes, oa.PointTypes, oa.RefundStatuses)
	}
	if len(oa.OtherSegments) != 2 || oa.OtherSegments[0].Name != "comp 段" || oa.OtherSegments[0].Count != 0 || !oa.OtherSegments[0].OK {
		t.Errorf("别的平台段：%+v", oa.OtherSegments)
	}
	if v := oa.RefundFilter; v == nil || !v.OK || v.Count != 1 {
		t.Errorf("退款过滤：%+v", v)
	}
	if ob := cd.Orders[1]; ob.Item != "4668…3602" || ob.Count != 0 || len(ob.OtherSegments) != 0 || ob.Picked != "自动挑选" {
		t.Errorf("作品 B：%+v", ob)
	}
	if op := cd.Orders[2]; op.Item != "4766…3699" || op.Segment != "comp" || op.Listed != "pc" || !op.OK {
		t.Errorf("作品 P：%+v", op)
	}
	if oc := cd.Orders[3]; oc.Item != "4668…3603" || oc.Segment != "pe" {
		t.Errorf("作品 C：%+v", oc)
	}
	// 按发货时间筛：30 天的窗口里 3 条都在窗内；退款过滤那次 1 条也在窗内；
	// 订单最多的北京日（2026-11-04，2 条）单独取一次，2 条都在这一天（另一条是 11-03 的，没给）。
	sf := cd.ShipFilter
	if oa.Window != (ShipWindow{Inside: 3}) || sf.Requests != 2 || sf.Total != (ShipWindow{Inside: 4}) {
		t.Errorf("发货时间窗：%+v %+v", oa.Window, sf)
	}
	if d := sf.Day; d == nil || !d.OK || d.Item != "4668…3601" || d.Segment != "pe" || d.Count != 2 || d.Returned != 2 ||
		d.SameDay != 2 || d.OtherDay != 0 || d.Unparsed != 0 || d.Truncated {
		t.Errorf("一天窗口：%+v", sf.Day)
	}
	// 轮换：users/me 换了 NTES_SESS，会话收下了新值
	rot := cd.Rotation
	if !rot.SessRotated || !rot.SessionChanged || rot.WithSetCookie != 2 {
		t.Errorf("轮换：%+v", rot)
	}
	if got := s.value("NTES_SESS"); got != "COOKIE-SECRET-rotated-0009" {
		t.Errorf("会话应收下新的 NTES_SESS")
	}
	// 电脑版那件用 relate_item_id 指向手机版：平台按它合并两个平台的作品（internal/catalog），不算不符。
	if len(r.Mismatches) != 0 {
		t.Errorf("不符：%v", r.Mismatches)
	}
	// 只读：全是 GET（ServeHTTP 里查），请求数和报告一致
	if n := len(f.allCalls()); n != len(r.Requests) || n > diagDefaultMaxRequests {
		t.Errorf("请求数：服务器 %d，报告 %d", n, len(r.Requests))
	}
	// 报告的文字里有结论
	text := r.Text()
	for _, want := range []string{"会话有效", "只带 NTES_SESS 一个 Cookie 调用：成功", "会换：网易在回复里换了 NTES_SESS 的值",
		"写法被接受，count 和实际条数一致", "java 是 comp 的别名", "4668…3601", "没有截断", "relate_item_id",
		"返回的订单发货时间全部落在请求的时间窗内，可以认为是按发货时间筛选的", "2 条在这一天、0 条在别的日子"} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
}

func TestDiagnosePlatformsShareNoItemIDs(t *testing.T) {
	acct := standardAccount()
	pcOnly := item(idP, "作品名SECRET甲电脑版", "online", 1500)
	pcOnly["relate_item_id"] = idA
	acct.pc = []map[string]any{pcOnly}
	r, _, _ := diagnose(t, acct, DiagnoseOptions{})
	o := r.Cookie.Overlap
	if !o.Done || o.Shared != 0 || o.PCRelateToPE != 1 || o.RelatedDiffName != 1 {
		t.Fatalf("%+v", o)
	}
	// 平台按 relate_item_id 合并两个平台的作品（internal/catalog），不再列为不符。
	if slices.ContainsFunc(r.Mismatches, func(m string) bool { return strings.Contains(m, "item_id") }) {
		t.Errorf("不该列为不符：%v", r.Mismatches)
	}
	if !strings.Contains(r.Text(), "两个平台没有任何相同的 item_id") {
		t.Error(r.Text())
	}
	assertClean(t, r)
}

func TestDiagnosePlatformsShareIDsWithDifferentNames(t *testing.T) {
	acct := standardAccount()
	acct.pc = []map[string]any{item(idA, "作品名SECRET甲（电脑）", "online", 1500), item(idB, "作品名SECRET乙", "online", 800)}
	r, _, _ := diagnose(t, acct, DiagnoseOptions{})
	o := r.Cookie.Overlap
	if o.Shared != 2 || o.SharedSameName != 1 || o.SharedDiffName != 1 || o.PCWithRelate != 0 {
		t.Fatalf("%+v", o)
	}
	text := r.Text()
	if !strings.Contains(text, "同一件作品两个平台共用一个 item_id") || !strings.Contains(text, "1 个共用 item_id 的作品两边名字不一样") {
		t.Error(text)
	}
	if len(r.Mismatches) != 0 {
		t.Errorf("没有不符的地方：%v", r.Mismatches)
	}
}

func TestDiagnoseTruncatedOrders(t *testing.T) {
	cases := []struct {
		name      string
		paging    bool
		wantNew   [2]int
		wantWords string
	}{
		{"翻页参数起作用", true, [2]int{0, 2}, "其中 2 条是不加参数时没有的"},
		{"翻页参数不起作用", false, [2]int{0, 0}, "没有多出新的订单"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			acct := standardAccount()
			var many []map[string]any
			for i := range 5 {
				many = append(many, order(i, 10*(i+1), "", shipRecent))
			}
			acct.orders["pe/"+idA] = many
			acct.orderCap = 3
			acct.orderPage = tc.paging
			r, _, _ := diagnose(t, acct, DiagnoseOptions{ItemIDs: []string{idA}, Days: 7})
			cd := r.Cookie
			if len(cd.Orders) != 1 {
				t.Fatalf("%+v", cd.Orders)
			}
			oc := cd.Orders[0]
			if !oc.Truncated || oc.Count != 5 || oc.Returned != 3 || oc.Picked != pickedByUser || oc.Days != 7 {
				t.Fatalf("%+v", oc)
			}
			if len(oc.Paging) != 2 || oc.Paging[0].Name != "start=0 span=5" || oc.Paging[1].Name != "start=3 span=3" ||
				oc.Paging[0].New != tc.wantNew[0] || oc.Paging[1].New != tc.wantNew[1] {
				t.Fatalf("翻页：%+v", oc.Paging)
			}
			if !slices.ContainsFunc(r.Mismatches, func(m string) bool { return strings.Contains(m, "被截断：最近 7 天 count=5，只给了 3 条") }) {
				t.Errorf("截断应列为不符：%v", r.Mismatches)
			}
			if text := r.Text(); !strings.Contains(text, "被截断了：count=5，只给了 3 条") || !strings.Contains(text, tc.wantWords) {
				t.Error(text)
			}
			assertClean(t, r)
		})
	}
}

// 网易若按下单时间筛订单：宽窗口看不出来，按“恰好一个北京日”取时，前一天晚上下单、
// 第二天凌晨发货的订单会被返回，而它按发货时间归日不在这一天。
func TestDiagnoseOrderWindowByOrderTime(t *testing.T) {
	acct := standardAccount()
	withOrderTime := func(i int, ordered, shipped string) map[string]any {
		o := order(i, 100, "", shipped)
		o["order_time"] = ordered
		return o
	}
	acct.orders["pe/"+idA] = []map[string]any{
		withOrderTime(1, "2026-11-17T23:50:00+08:00", "2026-11-18T00:30:00+08:00"),
		withOrderTime(2, "2026-11-18T11:59:00+08:00", "2026-11-18T12:00:00+08:00"),
		withOrderTime(3, "2026-11-18T23:55:00+08:00", "2026-11-19T00:10:00+08:00"),
	}
	acct.filterBy = "order_time"
	r, _, _ := diagnose(t, acct, DiagnoseOptions{ItemIDs: []string{idA}})
	cd := r.Cookie
	if oc := cd.Orders[0]; oc.Window != (ShipWindow{Inside: 3}) {
		t.Fatalf("宽窗口里都在窗内：%+v", oc.Window)
	}
	// 发货最多的是 11-18（2 条）；按下单时间取 11-18 得到 2、3 号，3 号是 11-19 发货的
	if d := cd.ShipFilter.Day; d == nil || d.Returned != 2 || d.SameDay != 1 || d.OtherDay != 1 {
		t.Fatalf("一天窗口：%+v", cd.ShipFilter.Day)
	}
	if !slices.ContainsFunc(r.Mismatches, func(m string) bool {
		return strings.Contains(m, "不（完全）是按发货时间 ship_time 筛选的") && strings.Contains(m, "有 1 条归到了别的日子")
	}) {
		t.Errorf("应列为不符：%v", r.Mismatches)
	}
	if text := r.Text(); !strings.Contains(text, "有 1 条订单的发货时间落在请求的时间窗外，筛选用的不是发货时间") ||
		!strings.Contains(text, "1 条在这一天、1 条在别的日子") {
		t.Error(text)
	}
	assertClean(t, r, "2026-11-17T23:50:00+08:00", "2026-11-18T00:30:00+08:00", "2026-11-19T00:10:00+08:00")
}

// 网易完全不按时间窗筛：宽窗口里就有早于窗口的订单。
func TestDiagnoseOrderWindowIgnored(t *testing.T) {
	acct := standardAccount()
	acct.orders["pe/"+idA] = append(acct.orders["pe/"+idA], order(9, 100, "", "2026-09-01T12:00:00+08:00"))
	acct.filterBy = "none"
	r, _, _ := diagnose(t, acct, DiagnoseOptions{ItemIDs: []string{idA}})
	cd := r.Cookie
	if oc := cd.Orders[0]; oc.Window != (ShipWindow{Inside: 3, Before: 1}) {
		t.Fatalf("%+v", oc.Window)
	}
	// 一天窗口照样返回全部 4 条：2 条在那一天，2 条不在
	if d := cd.ShipFilter.Day; d == nil || d.SameDay != 2 || d.OtherDay != 2 {
		t.Fatalf("一天窗口：%+v", cd.ShipFilter.Day)
	}
	if sf := cd.ShipFilter; sf.Total.Before < 1 {
		t.Fatalf("%+v", sf)
	}
	if !slices.ContainsFunc(r.Mismatches, func(m string) bool { return strings.Contains(m, "早于 ") }) ||
		!strings.Contains(r.Text(), "筛选用的不是发货时间") {
		t.Errorf("%v\n%s", r.Mismatches, r.Text())
	}
	assertClean(t, r, "2026-09-01T12:00:00+08:00")
}

// 没有订单时，时间窗这一项要说清楚答不了；宽窗口全在内、但没做一天窗口时说证据偏弱。
func TestDiagnoseOrderWindowWithoutEvidence(t *testing.T) {
	acct := standardAccount()
	delete(acct.orders, "pe/"+idA)
	r, _, _ := diagnose(t, acct, DiagnoseOptions{})
	if sf := r.Cookie.ShipFilter; sf.Requests != 0 || sf.Day != nil {
		t.Fatalf("%+v", sf)
	}
	if !strings.Contains(r.Text(), "没有可以核对的订单，这一项答不了") {
		t.Error(r.Text())
	}

	var w reportWriter
	w.shipFilter(&CookieDiagnosis{ShipFilter: ShipFilterCheck{Requests: 1, Total: ShipWindow{Inside: 5}}})
	if !strings.Contains(w.b.String(), "只核对了宽时间窗，证据偏弱") {
		t.Error(w.b.String())
	}
}

func TestDiagnoseOrderFieldSurprises(t *testing.T) {
	acct := standardAccount()
	acct.orders["pe/"+idA] = []map[string]any{
		order(1, 100, "退款失败", shipA),
		order(2, 200, "", 1767225600), // 时间是数字
		order(3, "abc", "", shipA),    // point 不是整数：本包整批报错
	}
	r, _, _ := diagnose(t, acct, DiagnoseOptions{ItemIDs: []string{idA}})
	oc := r.Cookie.Orders[0]
	if oc.OK || oc.Decode != "网易返回的第 3 条订单的 point 不是整数" || oc.ShipTimeUnparsed != 1 {
		t.Fatalf("%+v", oc)
	}
	if !slices.Equal(oc.ShipTimeShapes, []ValueCount{{"####-##-##T##:##:##+08:00", 2}, {"数字（10 位）", 1}}) {
		t.Errorf("%v", oc.ShipTimeShapes)
	}
	for _, want := range []string{"本包解析不了：网易返回的第 3 条订单的 point 不是整数", "1 条 ship_time 本包解析不了", `不认识的 refund_status 取值 "退款失败"`} {
		if !slices.ContainsFunc(r.Mismatches, func(m string) bool { return strings.Contains(m, want) }) {
			t.Errorf("不符里缺“%s”：%v", want, r.Mismatches)
		}
	}
	assertClean(t, r)
}

func TestDiagnoseJavaSegment(t *testing.T) {
	for _, tc := range []struct {
		java     string
		ok, same bool
		mismatch bool
	}{
		{"same", true, true, false},
		{"different", true, false, true},
		{"error", false, false, false},
	} {
		t.Run(tc.java, func(t *testing.T) {
			acct := standardAccount()
			acct.java = tc.java
			r, _, _ := diagnose(t, acct, DiagnoseOptions{})
			j := r.Cookie.Java
			if j.OK != tc.ok || j.SameIDs != tc.same {
				t.Fatalf("%+v", j)
			}
			hasMismatch := slices.ContainsFunc(r.Mismatches, func(m string) bool { return strings.Contains(m, "java 段") })
			if hasMismatch != tc.mismatch {
				t.Errorf("不符：%v", r.Mismatches)
			}
			if !tc.ok && (j.Status != `"error"` || !strings.Contains(r.Text(), "作品列表接口不认 java 段")) {
				t.Errorf("%+v\n%s", j, r.Text())
			}
			assertClean(t, r)
		})
	}
}

func TestDiagnoseNoRotation(t *testing.T) {
	r, _, s := diagnose(t, standardAccount(), DiagnoseOptions{})
	rot := r.Cookie.Rotation
	if rot.SessRotated || rot.SessionChanged || rot.WithSetCookie != 0 || len(rot.Changes) != 0 || s.Changed() {
		t.Fatalf("%+v", rot)
	}
	if !strings.Contains(r.Text(), "这次没有：所有回复都没带 Set-Cookie") {
		t.Error(r.Text())
	}
}

func TestDiagnoseCookieChangesWithoutSessRotation(t *testing.T) {
	acct := standardAccount()
	acct.meCookies = []string{
		"NTES_SESS=COOKIE-SECRET-sess-0001; Domain=.163.com; Path=/", // 值没变
		"mc_token=COOKIE-SECRET-new-0004; Path=/",                    // 新增，只属于 mc-launcher
		"_ntes_nuid=; Domain=.163.com; Path=/; Max-Age=0",            // 删除
	}
	r, _, _ := diagnose(t, acct, DiagnoseOptions{})
	rot := r.Cookie.Rotation
	if rot.SessRotated || !rot.SessionChanged {
		t.Fatalf("%+v", rot)
	}
	want := []CookieChange{
		{"NTES_SESS", ".163.com", "原值", 1},
		{"mc_token", "仅 mc-launcher.webapp.163.com", "新增", 1},
		{"_ntes_nuid", ".163.com", "删除", 1},
		{"NTES_SESS", ".163.com", "原值", 1}, // 只带 NTES_SESS 那次
		{"mc_token", "仅 mc-launcher.webapp.163.com", "原值", 1},
		{"_ntes_nuid", ".163.com", "删除", 1},
	}
	// 同类合并：原值 2 次、新增 1 次后原值 1 次、删除 2 次
	got := map[string]int{}
	for _, c := range rot.Changes {
		got[c.Name+"/"+c.Kind] += c.Times
	}
	if got["NTES_SESS/原值"] != 2 || got["mc_token/新增"] != 1 || got["mc_token/原值"] != 1 || got["_ntes_nuid/删除"] != 2 {
		t.Fatalf("%+v（参考 %+v）", rot.Changes, want)
	}
	if !strings.Contains(r.Text(), "网易在回复里设置了 Cookie，但 NTES_SESS 没有换") {
		t.Error(r.Text())
	}
	assertClean(t, r)
}

func TestDiagnoseSessOnlyRejected(t *testing.T) {
	acct := standardAccount()
	acct.sessOnlyOK = false
	r, f, _ := diagnose(t, acct, DiagnoseOptions{})
	a := r.Cookie.Account
	if !a.Full.OK || a.SessOnly.OK || !a.SessOnly.NotLoggedIn || r.Cookie.Stopped != "" {
		t.Fatalf("%+v", a)
	}
	last := f.allCalls()[len(f.allCalls())-1]
	if last.Path != "/users/me" || last.Cookie != "NTES_SESS=COOKIE-SECRET-sess-0001" {
		t.Fatalf("最后一个请求应只带 NTES_SESS：%+v", last)
	}
	if !strings.Contains(r.Text(), "光有 NTES_SESS 不够") {
		t.Error(r.Text())
	}
	assertClean(t, r)
}

func TestDiagnoseExpiredCookie(t *testing.T) {
	acct := standardAccount()
	acct.expired = true
	r, f, _ := diagnose(t, acct, DiagnoseOptions{})
	cd := r.Cookie
	if cd.LoggedIn || !strings.HasPrefix(cd.Stopped, "Cookie 已经失效") || len(f.allCalls()) != 1 || !cd.Account.Full.NotLoggedIn {
		t.Fatalf("%+v，请求 %d 个", cd, len(f.allCalls()))
	}
	text := r.Text()
	if !strings.Contains(text, "没能继续：Cookie 已经失效") || !strings.Contains(text, "重新在浏览器里登录开发者平台后再复制一次 Cookie") {
		t.Error(text)
	}
	assertClean(t, r)
}

func TestDiagnoseUnreachable(t *testing.T) {
	f, c := newFakePlatform(t, standardAccount())
	f.srv.Close()
	r := c.Diagnose(context.Background(), pastedSession(t), DiagnoseOptions{})
	if cd := r.Cookie; cd.LoggedIn || !strings.HasPrefix(cd.Stopped, "连不上网易开发者平台") || len(r.Requests) != 1 {
		t.Fatalf("%+v", cd)
	}
	if strings.Contains(r.Text(), f.srv.URL) {
		t.Error("报告里不该有地址")
	}
	assertClean(t, r)
}

func TestDiagnoseSessionWithoutSess(t *testing.T) {
	f, c := newFakePlatform(t, standardAccount())
	var s Session
	if err := json.Unmarshal([]byte(`{"cookies":[{"name":"P_INFO","value":"COOKIE-SECRET-p","domain":".163.com","path":"/"}]}`), &s); err != nil {
		t.Fatal(err)
	}
	r := c.Diagnose(context.Background(), &s, DiagnoseOptions{})
	if !strings.Contains(r.Cookie.Stopped, "没有 NTES_SESS") || len(f.allCalls()) != 0 {
		t.Fatalf("%+v", r.Cookie)
	}
	assertClean(t, r)
}

func TestDiagnoseOneFailureDoesNotStopTheRest(t *testing.T) {
	acct := standardAccount()
	acct.failPE = true
	r, _, _ := diagnose(t, acct, DiagnoseOptions{})
	cd := r.Cookie
	if cd.PE.OK || cd.PE.HTTPStatus != 500 || cd.PE.Problem != "网易开发者平台请求失败（HTTP 500）" {
		t.Fatalf("手机版列表：%+v", cd.PE)
	}
	if !cd.PC.OK || !cd.Java.OK || cd.ThirdPartyPE.OK || cd.Overlap.Done || cd.Stopped != "" || !cd.Account.SessOnly.OK {
		t.Fatalf("其他检查应照做：%+v", cd)
	}
	// 订单改从电脑版挑：作品 A 在电脑版列表里，用 comp 段查（这里没有订单）
	if len(cd.Orders) == 0 || cd.Orders[0].Segment != "comp" || !cd.Orders[0].OK {
		t.Fatalf("订单：%+v", cd.Orders)
	}
	if !strings.Contains(r.Text(), "手机版（pe 段）：失败（HTTP 500）") {
		t.Error(r.Text())
	}
	assertClean(t, r)
}

func TestDiagnoseSessionExpiresMidway(t *testing.T) {
	acct := standardAccount()
	acct.ordersGone = true
	r, f, _ := diagnose(t, acct, DiagnoseOptions{})
	cd := r.Cookie
	if cd.Stopped != haltExpired || len(cd.Orders) != 1 || !cd.Orders[0].NotLoggedIn {
		t.Fatalf("%+v %+v", cd.Stopped, cd.Orders)
	}
	if cd.Account.SessOnly.Tried || cd.Account.SessOnly.Problem != "没做："+haltExpired {
		t.Errorf("会话失效后不再做只带 NTES_SESS 的检查：%+v", cd.Account.SessOnly)
	}
	if last := f.allCalls()[len(f.allCalls())-1]; !strings.HasSuffix(last.Path, "/incomes/") {
		t.Errorf("失效后不该再发请求：%+v", last)
	}
}

func TestDiagnosePacesRequests(t *testing.T) {
	r, f, _ := diagnose(t, standardAccount(), DiagnoseOptions{})
	calls := f.allCalls()
	if len(calls) < 10 {
		t.Fatalf("请求太少：%d", len(calls))
	}
	for i := 1; i < len(calls); i++ {
		if gap := calls[i].At.Sub(calls[i-1].At); gap < time.Second {
			t.Fatalf("第 %d、%d 个请求只隔了 %v", i, i+1, gap)
		}
	}
	// 等待用的是注入的 Sleep：假时钟没真的等
	if r.Elapsed < time.Duration(len(calls)-1)*time.Second {
		t.Errorf("耗时 %v", r.Elapsed)
	}
	if r.Requests[1].At-r.Requests[0].At < time.Second {
		t.Errorf("报告里的时间：%+v", r.Requests[:2])
	}
}

func TestDiagnoseRequestBudget(t *testing.T) {
	r, f, _ := diagnose(t, standardAccount(), DiagnoseOptions{MaxRequests: 5})
	calls := f.allCalls()
	if len(calls) != 5 {
		t.Fatalf("应正好 5 个请求：%d", len(calls))
	}
	// 最后一个请求留给只带 NTES_SESS 的检查
	if last := calls[4]; last.Path != "/users/me" || last.Cookie != "NTES_SESS=COOKIE-SECRET-sess-0001" {
		t.Fatalf("%+v", last)
	}
	cd := r.Cookie
	if cd.Stopped != errProbeBudget.Error() || !cd.Account.SessOnly.OK {
		t.Fatalf("%+v", cd)
	}
	if !strings.HasPrefix(cd.Java.Problem, "没做：") || cd.Java.Tried {
		t.Errorf("没做的检查要说明：%+v", cd.Java)
	}
	if !strings.Contains(r.Text(), "提前结束："+errProbeBudget.Error()) {
		t.Error(r.Text())
	}

	// 上限给得再小也不会变成“不限”：至少账号信息和只带 NTES_SESS 各一个
	_, f, _ = diagnose(t, standardAccount(), DiagnoseOptions{MaxRequests: 1})
	if n := len(f.allCalls()); n != 2 {
		t.Fatalf("上限是 1 时应只发 2 个请求：%d", n)
	}
}

func TestDiagnoseListTruncatedAndStartIgnored(t *testing.T) {
	hasMismatch := func(r *DiagnoseReport, want string) bool {
		return slices.ContainsFunc(r.Mismatches, func(m string) bool { return strings.Contains(m, want) })
	}

	// 每页 2 条、start 不起作用：ListItems 第二页拿到重复的两条，报“作品列表不完整”（以前会悄悄少交一个）。
	// 报告要把这个错误连同 count、第一页的条数、翻到的不同作品数一起说清楚。
	acct := standardAccount()
	acct.pageCap = 2
	acct.startIgnor = true
	r, _, _ := diagnose(t, acct, DiagnoseOptions{})
	pe := r.Cookie.PE
	if pe.OK || !pe.Incomplete || pe.FirstPage != 2 || pe.Count != 3 || pe.Pages != 2 || pe.Items != 0 || pe.Distinct != 2 ||
		pe.Duplicates != 2 || pe.Problem != "网易作品列表不完整：网易说有 3 个作品，翻了 2 页只拿到 2 个，后面的页给的都是已经拿到过的作品" {
		t.Fatalf("%+v", pe)
	}
	for _, want := range []string{
		"一次要全（span=114514）时只给了 2 条，count 是 3",
		"作品列表（pe 段）翻页拿不全：网易说 count=3，第一页给了 2 条，又翻了 1 页，给的都是前面出现过的作品，一共只有 2 个不同的作品。本包的 ListItems 这时报“作品列表不完整”（网易作品列表不完整：",
	} {
		if !hasMismatch(r, want) {
			t.Errorf("不符里缺“%s”：%v", want, r.Mismatches)
		}
	}
	if hasMismatch(r, "回复成功，但本包没能拿全") {
		t.Errorf("同一件事不该再报一遍：%v", r.Mismatches)
	}
	if text := r.Text(); !strings.Contains(text, "本包的 ListItems 一共请求了 2 页，这几页里一共有 2 个不同的作品。结论：被截断了，而且往后翻拿到的全是前面出现过的作品，只拿到 2 个，拿不全。") {
		t.Error(text)
	}
	if cd := r.Cookie; cd.Stopped != "" || !cd.PC.OK || !cd.Account.SessOnly.OK {
		t.Fatalf("别的检查应照做：%q", cd.Stopped)
	}
	assertClean(t, r)

	// 每页 1 条、作品很多、start 起作用：每页都有新作品，ListItems 翻到这一项的请求上限（5 页）就停，别的检查照做。
	acct = standardAccount()
	for i := range 4 {
		acct.pe = append(acct.pe, item(fmt.Sprintf("46685104872321537%02d", i), "作品名SECRET", "online", 1))
	}
	acct.pageCap = 1
	r, _, _ = diagnose(t, acct, DiagnoseOptions{})
	cd := r.Cookie
	pe = cd.PE
	if pe.OK || pe.Incomplete || pe.FirstPage != 1 || pe.Count != 7 || pe.Pages != diagMaxListPages || pe.Distinct != diagMaxListPages ||
		!strings.Contains(pe.Problem, errCheckBudget.Error()) {
		t.Fatalf("%+v", pe)
	}
	if cd.Stopped != "" || !cd.PC.OK || !cd.Account.SessOnly.OK {
		t.Fatalf("别的检查应照做：%q %+v", cd.Stopped, cd.PC)
	}
	if !hasMismatch(r, "回复成功，但本包没能拿全") {
		t.Errorf("%v", r.Mismatches)
	}

	// count 多报了一个、start 起作用：翻到空页就停，不报错（空页即停是有意保留的），报告里把数字摆出来。
	acct = standardAccount()
	acct.pageCap = 2
	acct.countExtra = 1
	r, _, _ = diagnose(t, acct, DiagnoseOptions{})
	pe = r.Cookie.PE
	if !pe.OK || !pe.EndedOnEmptyPage || pe.Incomplete || pe.Count != 4 || pe.Items != 3 || pe.Pages != 3 {
		t.Fatalf("%+v", pe)
	}
	if !hasMismatch(r, "作品列表（pe 段）翻到空页就停了：网易说 count=4，最后只拿到 3 个作品") ||
		!strings.Contains(r.Text(), "结论：翻到空页就停了，只拿到 3 个作品，比 count 少。") {
		t.Errorf("%v\n%s", r.Mismatches, r.Text())
	}

	// 列表完整、但 start 不起作用：报告里说清楚，不算不符。
	acct = standardAccount()
	acct.startIgnor = true
	r, _, _ = diagnose(t, acct, DiagnoseOptions{})
	if p := r.Cookie.Paging; !p.OK || !p.SpanHonored || p.StartHonored {
		t.Fatalf("%+v", p)
	}
	if hasMismatch(r, "start 参数不起作用") || !strings.Contains(r.Text(), "start 不起作用") {
		t.Errorf("%v\n%s", r.Mismatches, r.Text())
	}
}

func TestDiagnoseThirdPartyDifference(t *testing.T) {
	acct := standardAccount()
	acct.tpDrop = 1
	r, _, _ := diagnose(t, acct, DiagnoseOptions{})
	v := r.Cookie.ThirdPartyPE
	if !v.OK || v.SameIDs || v.OnlyBase != 1 || v.OnlyHere != 0 || v.Count != 2 {
		t.Fatalf("%+v", v)
	}
	if !slices.ContainsFunc(r.Mismatches, func(m string) bool { return strings.Contains(m, "is_third_party=false 后结果不一样") }) {
		t.Errorf("%v", r.Mismatches)
	}
}

func TestDiagnoseSpecifiedItems(t *testing.T) {
	r, f, _ := diagnose(t, standardAccount(), DiagnoseOptions{ItemIDs: []string{" " + idP + " ", "12a", idA}})
	cd := r.Cookie
	if len(cd.Orders) != 3 {
		t.Fatalf("%+v", cd.Orders)
	}
	if o := cd.Orders[0]; o.Problem != "作品 ID 格式不对（应该是一串数字），没查" || o.Tried {
		t.Errorf("%+v", o)
	}
	// 只在电脑版的作品用 comp 段查，另外试 pe、java 段
	if o := cd.Orders[1]; o.Segment != "comp" || o.Listed != "pc" || !o.OK || len(o.OtherSegments) != 2 ||
		o.OtherSegments[0].Name != "pe 段" || o.OtherSegments[1].Name != "java 段" {
		t.Errorf("%+v", o)
	}
	var incomes []string
	for _, c := range f.allCalls() {
		if strings.HasSuffix(c.Path, "/incomes/") {
			incomes = append(incomes, strings.TrimPrefix(c.Path, "/items/categories/"))
		}
	}
	if !slices.Contains(incomes, "comp/"+idP+"/incomes/") || !slices.Contains(incomes, "java/"+idP+"/incomes/") {
		t.Errorf("%v", incomes)
	}
	assertClean(t, r)
}

func TestDiagnoseCanceled(t *testing.T) {
	f, c := newFakePlatform(t, standardAccount())
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	r := c.Diagnose(ctx, pastedSession(t), DiagnoseOptions{Progress: func(int, string) {
		if n++; n == 3 {
			cancel()
		}
	}})
	if r.Cookie.Stopped != haltCanceled || len(f.allCalls()) > 3 {
		t.Fatalf("%q，请求 %d 个", r.Cookie.Stopped, len(f.allCalls()))
	}
}

func TestDiagnoseProgressIsSanitized(t *testing.T) {
	var lines []string
	r, _, _ := diagnose(t, standardAccount(), DiagnoseOptions{Progress: func(n int, what string) {
		lines = append(lines, fmt.Sprintf("%d %s", n, what))
	}})
	if len(lines) != len(r.Requests) {
		t.Fatalf("%d / %d", len(lines), len(r.Requests))
	}
	all := strings.Join(lines, "\n")
	for _, s := range []string{"SECRET", idA, idB, "begin_time", "2026-"} {
		if strings.Contains(all, s) {
			t.Errorf("进度里出现了 %q：\n%s", s, all)
		}
	}
	if !strings.Contains(all, "订单 pe 作品 4668…3601") || !strings.Contains(all, "作品列表 pe [start=0 span=114514]") {
		t.Error(all)
	}
}

func TestTimeShape(t *testing.T) {
	cases := map[string]string{
		`"2026-11-04T00:01:39+08:00"`:     "####-##-##T##:##:##+08:00",
		`"2026-11-04T00:01:39.123+0800"`:  "####-##-##T##:##:##.###+0800",
		`"2026-11-03T16:01:39Z"`:          "####-##-##T##:##:##Z",
		`"2026-11-04 00:01:39"`:           "####-##-## ##:##:##",
		`"2026-11-04"`:                    "####-##-##",
		`"2026-11-04T00:01:39-05"`:        "####-##-##T##:##:##-05",
		`1767225600`:                      "数字（10 位）",
		`""`:                              `""`,
		`null`:                            "null",
		`"Wed, 04 Nov 2026 00:01:39 GMT"`: "（含其他字符的文字）",
		`{"a":1}`:                         "（对象）",
	}
	for in, want := range cases {
		if got := timeShape(json.RawMessage(in), true); got != want {
			t.Errorf("%s → %q，应为 %q", in, got, want)
		}
	}
	if timeShape(nil, false) != "（缺失）" {
		t.Error("缺失")
	}
}

func TestEnumValueHidesNonEnums(t *testing.T) {
	cases := map[string]string{
		`"online"`:              `"online"`,
		`310`:                   "310",
		`"310"`:                 `"310"`,
		`""`:                    `""`,
		`null`:                  "null",
		`true`:                  "true",
		`"someone@example.com"`: "（不像枚举的文字，不显示）",
		`"4668510487232153601"`: "（不像枚举的文字，不显示）",
		`4668510487232153601`:   "（不像枚举的数字，不显示）",
		`"一段很长很长很长很长很长很长很长很长很长很长很长很长的说明文字"`: "（不像枚举的文字，不显示）",
		`[1]`: "（数组）",
	}
	for in, want := range cases {
		if got := enumValue(json.RawMessage(in), true); got != want {
			t.Errorf("%s → %q，应为 %q", in, got, want)
		}
	}
}

func TestMaskItemIDAndFieldNames(t *testing.T) {
	if got := maskItemID(idA); got != "4668…3601" {
		t.Error(got)
	}
	for _, id := range []string{"12345", "12a45678901234", ""} {
		if strings.Contains(maskItemID(id), id) && id != "" {
			t.Errorf("%q 不该原样显示：%q", id, maskItemID(id))
		}
	}
	for in, want := range map[string]string{
		"item_id": "item_id", "pri_type": "pri_type", "4668510487232153601": oddFieldName, "u1234567": oddFieldName,
		"a-b": oddFieldName, "": oddFieldName, "x1": "x1",
	} {
		if got := safeFieldName(in); got != want {
			t.Errorf("%q → %q", in, got)
		}
	}
}

func TestSafetyNetScrubsLeaks(t *testing.T) {
	// 模拟探测逻辑漏了：把敏感值直接塞进报告，收尾时应被替换并计数。
	d := &diagnosis{report: &DiagnoseReport{Mismatches: []string{"漏了 COOKIE-SECRET-xyz", "正常的话"}}}
	d.report.Cookie = &CookieDiagnosis{Cookies: []string{"P_INFO（.163.com）"}, Orders: []OrderCheck{{Item: "BUYER-SECRET-1"}}}
	d.secrets.add("COOKIE-SECRET-xyz")
	d.secrets.add("BUYER-SECRET-1")
	d.secrets.add("短") // 太短的不记
	d.secrets.add("online")
	d.allowed(`"online"`) // 放行的取值不替换
	d.report.Cookie.PE.Statuses = []ValueCount{{`"online"`, 1}}
	r := d.secrets.replacer()
	n := scrubStrings(reflect.ValueOf(d.report), r)
	if n != 2 || d.report.Mismatches[0] != "漏了 ***" || d.report.Cookie.Orders[0].Item != "***" || d.report.Cookie.PE.Statuses[0].Value != `"online"` {
		t.Fatalf("%d %+v %+v", n, d.report.Mismatches, d.report.Cookie.Orders)
	}
}
