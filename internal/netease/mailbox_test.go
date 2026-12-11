package netease

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// mailLine 把一封消息写成一行，方便比较（时间按 UTC 写；解析不了时是零值）。
func mailLine(m Mail) string {
	return fmt.Sprintf("%s|%s|%s|%v|%s|%v|%s", m.ID, m.Title, m.Type, m.Read, m.TimeRaw, m.TimeOK, m.Time.UTC().Format(time.RFC3339Nano))
}

func TestListMail(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("/mailbox/", reply(`{"status":"ok","data":{"count":"37","unread_count":2,"mail_counts":{"review_notice":3},"mail":[
		{"_id":"6740aa01b2c3d4e5f6a7b801","title":"审核通知：作品「示例模组」未通过","mail_type":"review_notice","have_read":false,"time":"2026-11-19T02:00:00.123456+00:00"},
		{"_id":12345,"title":"系统通知","mail_type":"system_notice","have_read":"true","time":1763520000},
		{"_id":"mail-2_b","title":"","mail_type":"notify","have_read":1,"time":"1763520000123"},
		{"_id":" abc ","title":null,"mail_type":null,"time":"不是时间"}
	]}}`))
	page, err := c.ListMail(context.Background(), loggedIn(t), MailQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 37 || !page.HasTotal || page.Unread != 2 || !page.HasUnread || len(page.Mails) != 4 {
		t.Fatalf("%+v", page)
	}
	want := []string{
		// 实测的写法：带微秒、UTC
		"6740aa01b2c3d4e5f6a7b801|审核通知：作品「示例模组」未通过|review_notice|false|2026-11-19T02:00:00.123456+00:00|true|2026-11-19T02:00:00.123456Z",
		// 数字的编号按原文保留；Unix 秒；"true" 也认
		"12345|系统通知|system_notice|true|1763520000|true|2025-11-19T02:40:00Z",
		// Unix 毫秒（写成字符串）；1 也认
		"mail-2_b||notify|true|1763520000123|true|2025-11-19T02:40:00.123Z",
		// 编号去掉两头的空白；null 当空；没有 have_read 当作没读；时间解析不了不算错
		"abc|||false|不是时间|false|0001-01-01T00:00:00Z",
	}
	for i, m := range page.Mails {
		if got := mailLine(m); got != want[i] {
			t.Errorf("第 %d 封：\n got %s\nwant %s", i+1, got, want[i])
		}
	}
	call := f.find("/mailbox/")[0]
	h := call.Header
	if call.Method != http.MethodGet || call.Query != "start=0&span=20" || call.Cookie != "NTES_SESS=sess-from-login" ||
		h.Get("Origin") != "https://mcdev.webapp.163.com" || h.Get("Referer") != "https://mcdev.webapp.163.com/" ||
		h.Get("Accept") != "application/json, text/plain, */*" {
		t.Fatalf("%s ?%s %q %v", call.Method, call.Query, call.Cookie, h)
	}
}

func TestListMailQuery(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("/mailbox/", reply(`{"status":"ok","data":{"count":0,"mail":[]}}`))
	ctx := context.Background()
	if _, err := c.ListMail(ctx, loggedIn(t), MailQuery{Start: 40, Span: 100, Type: MailTypeReviewNotice}); err != nil {
		t.Fatal(err)
	}
	if q := f.find("/mailbox/")[0].Query; q != "start=40&span=100&mail_type=review_notice" {
		t.Fatalf("查询串：%q", q)
	}
	for _, q := range []MailQuery{
		{Start: -1}, {Span: 101}, {Span: -5}, {Type: "Review"}, {Type: "a&b=c"}, {Type: "../x"}, {Type: strings.Repeat("a", 33)},
	} {
		if _, err := c.ListMail(ctx, loggedIn(t), q); err == nil {
			t.Errorf("%+v 应报错", q)
		}
	}
	if n := len(f.find("/mailbox/")); n != 1 {
		t.Fatalf("参数不对时不该发请求：%d", n)
	}
}

// 翻页由调用方按 Start 往后翻：翻过头时网易给空列表，不算错。
func TestListMailPaging(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	page := func(ids ...string) answer {
		var mails []string
		for _, id := range ids {
			mails = append(mails, `{"_id":"`+id+`","title":"t","mail_type":"notify","have_read":true,"time":"2026-11-01 00:00:00"}`)
		}
		return reply(`{"status":"ok","data":{"count":5,"unread_count":0,"mail":[` + strings.Join(mails, ",") + `]}}`)
	}
	f.on("/mailbox/", page("m1", "m2"), page("m3", "m4"), page("m5"), page())
	ctx := context.Background()
	s := loggedIn(t)
	var ids []string
	for start := 0; ; {
		p, err := c.ListMail(ctx, s, MailQuery{Start: start, Span: 2})
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Mails) == 0 {
			if !p.HasTotal || p.Total != 5 {
				t.Fatalf("空页：%+v", p)
			}
			break
		}
		for _, m := range p.Mails {
			ids = append(ids, m.ID)
		}
		start += len(p.Mails)
	}
	var queries []string
	for _, call := range f.find("/mailbox/") {
		queries = append(queries, call.Query)
	}
	if strings.Join(ids, ",") != "m1,m2,m3,m4,m5" ||
		strings.Join(queries, " ") != "start=0&span=2 start=2&span=2 start=4&span=2 start=5&span=2" {
		t.Fatalf("%v %v", ids, queries)
	}
}

func TestListMailEmpty(t *testing.T) {
	for _, tc := range []struct {
		data     string
		hasTotal bool
	}{
		{`{"count":0,"unread_count":0,"mail":[]}`, true},
		{`{"count":0}`, true},
		{`{"count":"0","mail":null}`, true},
		{`{"mail":[]}`, false},
		{`{"count":null,"unread_count":null,"mail":[]}`, false},
	} {
		p, err := decodeMailPage([]byte(tc.data))
		if err != nil || p.Mails == nil || len(p.Mails) != 0 || p.HasTotal != tc.hasTotal || p.Total != 0 {
			t.Errorf("%s: %+v %v", tc.data, p, err)
		}
	}
}

// 字段缺失、类型不对：报错，不交出残缺的一页。
func TestListMailFormat(t *testing.T) {
	const bad = "网易返回的站内消息列表格式不对"
	cases := []struct{ data, err string }{
		{`[]`, bad},
		{`"x"`, bad},
		{`{"count":3}`, bad}, // 有消息却没给列表：不能当成空的
		{`{"count":1,"mail":{}}`, bad},
		{`{"count":1,"mail":"x"}`, bad},
		{`{"count":"x","mail":[]}`, bad},
		{`{"count":-1,"mail":[]}`, bad},
		{`{"count":1.5,"mail":[]}`, bad},
		{`{"unread_count":"many","mail":[]}`, bad},
		{`{"mail":["x"]}`, "网易返回的第 1 封站内消息不是对象"},
		{`{"mail":[{"title":"t"}]}`, "网易返回的第 1 封站内消息缺少 _id"},
		{`{"mail":[{"_id":"   "}]}`, "网易返回的第 1 封站内消息缺少 _id"},
		{`{"mail":[{"_id":null}]}`, "网易返回的第 1 封站内消息缺少 _id"},
		{`{"mail":[{"_id":{"$oid":"6740aa01"}}]}`, "网易返回的第 1 封站内消息的 _id 格式不对"},
		{`{"mail":[{"_id":true}]}`, "网易返回的第 1 封站内消息的 _id 格式不对"},
		{`{"mail":[{"_id":"../x"}]}`, "网易返回的第 1 封站内消息的 _id 格式不对"},
		{`{"mail":[{"_id":"` + strings.Repeat("a", 65) + `"}]}`, "网易返回的第 1 封站内消息的 _id 格式不对"},
		{`{"mail":[{"_id":"a"},{"_id":"b","title":{"zh":"x"}}]}`, "网易返回的第 2 封站内消息的 title 格式不对"},
		{`{"mail":[{"_id":"a","mail_type":["x"]}]}`, "网易返回的第 1 封站内消息的 mail_type 格式不对"},
		{`{"mail":[{"_id":"a","time":true}]}`, "网易返回的第 1 封站内消息的 time 格式不对"},
		{`{"mail":[{"_id":"a","have_read":"maybe"}]}`, "网易返回的第 1 封站内消息的 have_read 不是真假值"},
		{`{"mail":[{"_id":"a","have_read":2}]}`, "网易返回的第 1 封站内消息的 have_read 不是真假值"},
		{`{"mail":[{"_id":"a","have_read":{}}]}`, "网易返回的第 1 封站内消息的 have_read 不是真假值"},
	}
	for _, tc := range cases {
		p, err := decodeMailPage([]byte(tc.data))
		if ae := asAPIError(t, err); p != nil || ae.Error() != tc.err || ae.HTTPStatus != http.StatusOK {
			t.Errorf("%s: %v %q", tc.data, p, ae.Error())
		}
	}
	// 经过接口也一样
	f, c, _ := newFakeNetEase(t)
	f.on("/mailbox/", reply(`{"status":"ok","data":{"count":1,"mail":[{"title":"没有编号"}]}}`))
	if _, err := c.ListMail(context.Background(), loggedIn(t), MailQuery{}); asAPIError(t, err).Error() != "网易返回的第 1 封站内消息缺少 _id" {
		t.Fatal(err)
	}
}

func TestMailUnreadCount(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("/mailbox/unread/count", reply(`{"status":"ok","data":{"count":3}}`), reply(`{"status":"ok","data":{"count":"7"}}`))
	ctx := context.Background()
	for _, want := range []int64{3, 7} {
		if n, err := c.MailUnreadCount(ctx, loggedIn(t)); err != nil || n != want {
			t.Fatalf("%d %v", n, err)
		}
	}
	if call := f.find("/mailbox/unread/count")[0]; call.Method != http.MethodGet || call.Query != "" {
		t.Fatalf("%+v", call)
	}
	for _, data := range []string{`{}`, `{"count":-1}`, `{"count":"x"}`, `{"count":null}`, `{"count":2.5}`, `[]`} {
		f.on("/mailbox/unread/count", reply(`{"status":"ok","data":`+data+`}`))
		if _, err := c.MailUnreadCount(ctx, loggedIn(t)); asAPIError(t, err).Error() != "网易返回的未读消息数格式不对" {
			t.Errorf("%s: %v", data, err)
		}
	}
}

func TestMailNotLoggedIn(t *testing.T) {
	ctx := context.Background()
	for _, a := range []answer{reply(`{"status":"no_login","msg":"请登录"}`), {status: http.StatusUnauthorized, body: `{}`}} {
		f, c, _ := newFakeNetEase(t)
		f.on("/mailbox/", a)
		f.on("/mailbox/unread/count", a)
		if _, err := c.ListMail(ctx, loggedIn(t), MailQuery{}); !errors.Is(err, ErrNotLoggedIn) {
			t.Errorf("列表：%v", err)
		}
		if _, err := c.MailUnreadCount(ctx, loggedIn(t)); !errors.Is(err, ErrNotLoggedIn) {
			t.Errorf("未读数：%v", err)
		}
	}
	f, c, _ := newFakeNetEase(t)
	if _, err := c.ListMail(ctx, nil, MailQuery{}); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatal(err)
	}
	if _, err := c.MailUnreadCount(ctx, nil); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatal(err)
	}
	if len(f.allCalls()) != 0 {
		t.Fatal("没有会话时不该发请求")
	}
}

// 站内消息、审核反馈、新闻的回复只肯读 4 MiB。
func TestSmallRepliesAreCapped(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chunk := bytes.Repeat([]byte("x"), 1<<20)
		for written := 0; written <= smallBodyLimit; written += len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), APIBase: srv.URL, URSBase: srv.URL}
	ctx := context.Background()
	_, err1 := c.ListMail(ctx, loggedIn(t), MailQuery{})
	_, err2 := c.MailUnreadCount(ctx, loggedIn(t))
	_, err3 := c.ReviewFeedback(ctx, loggedIn(t), PlatformPE, "4668510487232153601")
	_, err4 := c.DeveloperNews(ctx, loggedIn(t))
	for i, err := range []error{err1, err2, err3, err4} {
		if ae := asAPIError(t, err); !errors.Is(err, ErrResponseTooLarge) || ae.HTTPStatus != 0 || ae.Error() != "连接网易开发者平台失败：回复太大" {
			t.Errorf("第 %d 个：%v", i+1, err)
		}
	}
}

func TestParseLooseTime(t *testing.T) {
	// 期望都写成 UTC；不带时区的按北京时间。
	cases := map[string]string{
		// 2026-12 实测站内消息的 time、审核反馈的 op_time 就是这个样子：带微秒、UTC
		"2026-11-19T02:00:00.123456+00:00": "2026-11-19T02:00:00.123456Z",
		"2026-11-19 10:00:00":              "2026-11-19T02:00:00Z",
		"2026-11-19T10:00:00+08:00":        "2026-11-19T02:00:00Z",
		"2026-11-19T02:00:00Z":             "2026-11-19T02:00:00Z",
		"2026-11-19T02:00:00.5Z":           "2026-11-19T02:00:00.5Z",
		"1763520000":                       "2025-11-19T02:40:00Z",
		"1763520000.25":                    "2025-11-19T02:40:00.25Z",
		"1763520000123":                    "2025-11-19T02:40:00.123Z",
		" 1763520000 ":                     "2025-11-19T02:40:00Z",
	}
	for in, want := range cases {
		got, ok := parseLooseTime(in)
		if !ok || got.UTC().Format(time.RFC3339Nano) != want {
			t.Errorf("%q → %v %v，应为 %s", in, got, ok, want)
		}
	}
	// 不像时间的不认：空的、太小的数（日期写成的数字）、毫秒带小数、别的文字
	for _, in := range []string{"", "  ", "20261101", "0", "-5", "1763520000123.5", "1763520000.", "昨天", "2026/11/19"} {
		if got, ok := parseLooseTime(in); ok {
			t.Errorf("%q 不该解析成 %v", in, got)
		}
	}
}

func TestMailTypeLabel(t *testing.T) {
	for _, typ := range []string{MailTypeSystemNotice, MailTypeImportantNotice, MailTypeReviewNotice, MailTypeIncomeNotice,
		MailTypeIssueFeedback, MailTypeNotify} {
		if MailTypeLabel(typ) == "" {
			t.Errorf("%s 应有中文说法", typ)
		}
	}
	if MailTypeLabel(MailTypeSystemNotice) != "系统通知（公告）" || MailTypeLabel(MailTypeReviewNotice) != "审核通知" {
		t.Error("文案")
	}
	for _, typ := range []string{"", "activity", "REVIEW_NOTICE"} {
		if MailTypeLabel(typ) != "" {
			t.Errorf("%q 不认识，应返回空串", typ)
		}
	}
}
