package accounts

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"arris/internal/flow"
	"arris/internal/netease"
)

// 审核反馈：经账号管理器取，电脑版走 comp 段；参数不对时不调网易。
func TestReviewFeedbackThroughManager(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	h.f.scriptAPI("/items/categories/pe/"+testItemID+"/feedback",
		apiReply{body: `{"status":"ok","data":{"feedback":"图标不清晰","op_time":"2026-11-19T02:00:00.123456+00:00","pack_error_code":41,"rich_feedback":"<p>图标不清晰</p>"}}`})
	notes, err := h.m.ReviewFeedback(h.ctx, id, "pe", testItemID)
	if err != nil || len(notes) != 1 || notes[0].Body() != "<p>图标不清晰</p>" || notes[0].PackErrorCode != 41 || !notes[0].OpTimeOK {
		t.Fatalf("%+v %v", notes, err)
	}
	h.f.scriptAPI("/items/categories/comp/"+testItemID+"/feedback", apiReply{body: `{"status":"ok","data":null}`})
	if notes, err := h.m.ReviewFeedback(h.ctx, id, "pc", testItemID); err != nil || len(notes) != 0 {
		t.Fatalf("%+v %v", notes, err)
	}
	if got := h.f.names(); !slices.Equal(got, []string{"/items/categories/pe/" + testItemID + "/feedback",
		"/items/categories/comp/" + testItemID + "/feedback"}) {
		t.Fatalf("%v", got)
	}
	h.f.reset()
	if _, err := h.m.ReviewFeedback(h.ctx, id, "java", testItemID); codeOf(t, err) != "bad_platform" {
		t.Fatalf("%v", err)
	}
	if _, err := h.m.ReviewFeedback(h.ctx, id, "pe", "../1"); codeOf(t, err) != "bad_item_id" {
		t.Fatalf("%v", err)
	}
	if len(h.f.allCalls()) != 0 {
		t.Fatalf("参数不对时不该调网易：%v", h.f.names())
	}
	// 网易说格式不对、出错：502 netease_error，账号状态不动
	h.f.scriptAPI("/items/categories/pe/"+testItemID+"/feedback", apiReply{body: `{"status":"ok","data":"x"}`})
	if _, err := h.m.ReviewFeedback(h.ctx, id, "pe", testItemID); codeOf(t, err) != "netease_error" || errors.Is(err, flow.ErrAccountUnavailable) {
		t.Fatalf("%v", err)
	}
	if s := h.stored(id); s.state != StateOK {
		t.Fatalf("%+v", s)
	}
}

// 站内消息只取列表（mailbox/?start=&span=），从不取正文（mailbox/{编号}）；首页新闻取 square/news/。
func TestListMailAndNewsThroughManager(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	h.f.scriptAPI("/mailbox/", apiReply{body: `{"status":"ok","data":{"count":2,"unread_count":1,"mail":[
		{"_id":"6750a1b2c3d4e5f601234567","title":"系统维护公告","mail_type":"system_notice","have_read":false,"time":"2026-12-08T02:00:00.123456+00:00"},
		{"_id":"6750a1b2c3d4e5f601234568","title":"作品审核通过","mail_type":"review_notice","have_read":true,"time":"2026-12-07T02:00:00.123456+00:00"}]}}`})
	page, err := h.m.ListMail(h.ctx, id, netease.MailQuery{Span: 20})
	if err != nil || len(page.Mails) != 2 || page.Mails[0].ID != "6750a1b2c3d4e5f601234567" || page.Mails[0].Read || !page.Mails[0].TimeOK {
		t.Fatalf("%+v %v", page, err)
	}
	h.f.scriptAPI("/square/news/", apiReply{body: `{"status":"ok","data":{"count":1,"data":[{"title":"开发者大会","content":"摘要","link":"https://mc.163.com/news/1.html"}]}}`})
	news, err := h.m.DeveloperNews(h.ctx, id)
	if err != nil || len(news.Items) != 1 || news.Items[0].Link != "https://mc.163.com/news/1.html" {
		t.Fatalf("%+v %v", news, err)
	}
	calls := h.f.allCalls()
	if len(calls) != 2 || calls[0].name != "/mailbox/" || calls[0].query != "start=0&span=20" || calls[1].name != "/square/news/" {
		t.Fatalf("%+v", calls)
	}
	for _, c := range calls {
		if strings.HasPrefix(c.name, "/mailbox/") && c.name != "/mailbox/" {
			t.Fatalf("不该取消息正文：%s", c.name)
		}
	}
}

// 没有凭据（或者停用）的账号：不调网易，返回"账号不可用"——通知按这个静静跳过它。
func TestInboxReadsSkipUnavailableAccounts(t *testing.T) {
	h := newHarness(t)
	id := h.create("账号 2")
	if _, err := h.m.ListMail(h.ctx, id, netease.MailQuery{}); !errors.Is(err, flow.ErrAccountUnavailable) {
		t.Fatalf("%v", err)
	}
	if _, err := h.m.DeveloperNews(h.ctx, id); !errors.Is(err, flow.ErrAccountUnavailable) {
		t.Fatalf("%v", err)
	}
	if _, err := h.m.ReviewFeedback(h.ctx, id, "pe", testItemID); !errors.Is(err, flow.ErrAccountUnavailable) {
		t.Fatalf("%v", err)
	}
	if len(h.f.allCalls()) != 0 {
		t.Fatalf("%v", h.f.names())
	}
}
