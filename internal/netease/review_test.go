package netease

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// noteLine 把一条审核反馈写成一行，方便比较。
func noteLine(n ReviewNote) string {
	at := ""
	if n.OpTimeOK {
		at = n.OpTime.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("%s|%s|%s|%s|%s|%d", n.HTML, n.Text, n.Content, n.OpTimeRaw, at, n.PackErrorCode)
}

func notesText(notes []ReviewNote) string {
	var lines []string
	for _, n := range notes {
		lines = append(lines, noteLine(n))
	}
	return strings.Join(lines, "\n")
}

// MCDevManager 的写法：data 是一个对象 {feedback, op_time, rich_feedback}。
func TestReviewFeedback(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	const path = "/items/categories/pe/4668510487232153601/feedback"
	f.on(path, reply(`{"status":"ok","data":{"feedback":"图标不清晰","op_time":"2026-11-10 12:00:00","rich_feedback":"<p>图标<b>不清晰</b></p>"}}`))
	notes, err := c.ReviewFeedback(context.Background(), loggedIn(t), PlatformPE, "4668510487232153601")
	if err != nil {
		t.Fatal(err)
	}
	if got := notesText(notes); got != "<p>图标<b>不清晰</b></p>|图标不清晰||2026-11-10 12:00:00|2026-11-10T04:00:00Z|0" {
		t.Fatalf("%s", got)
	}
	if notes[0].Body() != "<p>图标<b>不清晰</b></p>" {
		t.Fatalf("Body 先取 rich_feedback：%q", notes[0].Body())
	}
	call := f.find(path)[0]
	if call.Method != http.MethodGet || call.Query != "" || call.Header.Get("Origin") != "https://mcdev.webapp.163.com" ||
		call.Cookie != "NTES_SESS=sess-from-login" {
		t.Fatalf("%+v", call)
	}

	// 电脑版的路径段是 comp；不带尾斜杠
	f.on("/items/categories/comp/123/feedback", reply(`{"status":"ok","data":null}`))
	notes, err = c.ReviewFeedback(context.Background(), loggedIn(t), PlatformPC, "123")
	if err != nil || len(notes) != 0 || notes == nil {
		t.Fatalf("%v %v", notes, err)
	}
	if len(f.find("/items/categories/comp/123/feedback")) != 1 {
		t.Fatalf("%v", f.names())
	}
}

// mcdev_income 认的几种写法：带 feedbacks 数组的对象、数组；没有反馈时是空的。
func TestReviewFeedbackShapes(t *testing.T) {
	cases := []struct{ data, want string }{
		// 2026-12 实测被驳回的作品就是这个样子（内容是编的）
		{`{"feedback":"图标不清晰","op_time":"2026-11-12T03:04:05.123456+00:00","pack_error_code":41,"rich_feedback":"<p>图标不清晰</p>"}`,
			"<p>图标不清晰</p>|图标不清晰||2026-11-12T03:04:05.123456+00:00|2026-11-12T03:04:05Z|41"},
		// 审核通过、等上架的作品：同样的对象，意见是空的
		{`{"feedback":"","op_time":"2026-11-12T03:04:05.123456+00:00","rich_feedback":""}`,
			"|||2026-11-12T03:04:05.123456+00:00|2026-11-12T03:04:05Z|0"},
		{`null`, ""},
		{`{}`, ""},
		{`{"feedback":"","op_time":"","rich_feedback":""}`, ""}, // 没被驳回的作品
		{`[]`, ""},
		{`{"feedbacks":[{"rich_feedback":"<p>甲</p>"},{"content":"乙","pack_error_code":12}]}`, "<p>甲</p>|||||0\n||乙|||12"},
		{`{"feedbacks":null,"feedback":"丙"}`, "|丙||||0"},
		{`[{"feedback":"丁","op_time":1763520000},{"feedback":"  "}]`, "|丁||1763520000|2025-11-19T02:40:00Z|0"},
		{`{"pack_error_code":"3"}`, "|||||3"},                                                  // 只有打包错误码
		{`{"op_time":"2026-11-10 12:00:00"}`, "|||2026-11-10 12:00:00|2026-11-10T04:00:00Z|0"}, // 只有时间也留着
		{`{"feedback":"戊","op_time":"昨天"}`, "|戊||昨天||0"},                                       // 时间解析不了不算错
	}
	for _, tc := range cases {
		notes, err := decodeReviewFeedback([]byte(tc.data))
		if err != nil || notes == nil || notesText(notes) != tc.want {
			t.Errorf("%s:\n got %q %v\nwant %q", tc.data, notesText(notes), err, tc.want)
		}
	}
	// 回复里根本没有 data：也当成没有反馈
	f, c, _ := newFakeNetEase(t)
	f.on("/items/categories/pe/1/feedback", reply(`{"status":"ok"}`))
	if notes, err := c.ReviewFeedback(context.Background(), loggedIn(t), PlatformPE, "1"); err != nil || len(notes) != 0 {
		t.Fatalf("%v %v", notes, err)
	}
	// Body 的先后：rich_feedback → feedback → content，空白的跳过
	if b := (ReviewNote{HTML: " ", Text: "文字", Content: "内容"}).Body(); b != "文字" {
		t.Fatal(b)
	}
	if b := (ReviewNote{Content: "内容"}).Body(); b != "内容" {
		t.Fatal(b)
	}
}

// 写法认不出、字段类型不对：报错，不交出残缺的反馈。
func TestReviewFeedbackFormat(t *testing.T) {
	const bad = "网易返回的审核反馈格式不对"
	cases := []struct{ data, err string }{
		{`"x"`, bad},
		{`5`, bad},
		{`true`, bad},
		{`{"feedbacks":{}}`, bad},
		{`{"feedbacks":"x"}`, bad},
		{`["x"]`, "网易返回的第 1 条审核反馈不是对象"},
		{`{"feedbacks":[{"feedback":"a"},3]}`, "网易返回的第 2 条审核反馈不是对象"},
		{`[{"feedback":"a"},{"rich_feedback":{"html":"x"}}]`, "网易返回的第 2 条审核反馈的 rich_feedback 格式不对"},
		{`{"feedback":["a"]}`, "网易返回的第 1 条审核反馈的 feedback 格式不对"},
		{`{"content":false}`, "网易返回的第 1 条审核反馈的 content 格式不对"},
		{`{"op_time":true}`, "网易返回的第 1 条审核反馈的 op_time 格式不对"},
		{`{"pack_error_code":"x"}`, "网易返回的第 1 条审核反馈的 pack_error_code 不是整数"},
		{`{"pack_error_code":1.5}`, "网易返回的第 1 条审核反馈的 pack_error_code 不是整数"},
	}
	for _, tc := range cases {
		notes, err := decodeReviewFeedback([]byte(tc.data))
		if ae := asAPIError(t, err); notes != nil || ae.Error() != tc.err || ae.HTTPStatus != http.StatusOK {
			t.Errorf("%s: %v %q", tc.data, notes, ae.Error())
		}
	}
}

func TestReviewFeedbackRejectsBadInput(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	ctx := context.Background()
	for _, id := range []string{"", "../1", "12a", "1/2", "1?x=1", strings.Repeat("1", 33)} {
		if _, err := c.ReviewFeedback(ctx, loggedIn(t), PlatformPE, id); err == nil {
			t.Errorf("%q 应被拒绝", id)
		}
	}
	if _, err := c.ReviewFeedback(ctx, loggedIn(t), Platform("java"), "1"); err == nil {
		t.Error("未知平台应报错")
	}
	if len(f.allCalls()) != 0 {
		t.Fatal("参数不对时不该发请求")
	}
}

func TestReviewFeedbackNotLoggedIn(t *testing.T) {
	for _, a := range []answer{reply(`{"status":"no_login"}`), {status: http.StatusUnauthorized}} {
		f, c, _ := newFakeNetEase(t)
		f.on("/items/categories/pe/1/feedback", a)
		if _, err := c.ReviewFeedback(context.Background(), loggedIn(t), PlatformPE, "1"); !errors.Is(err, ErrNotLoggedIn) {
			t.Errorf("%v", err)
		}
	}
	f, c, _ := newFakeNetEase(t)
	f.on("/items/categories/pe/1/feedback", reply(`{"status":"error","msg":"作品不存在"}`))
	_, err := c.ReviewFeedback(context.Background(), loggedIn(t), PlatformPE, "1")
	if ae := asAPIError(t, err); ae.Status != "error" || ae.Message != "作品不存在" {
		t.Fatalf("%v", err)
	}
}

func TestItemStatusLabel(t *testing.T) {
	all := []string{ItemStatusInit, ItemStatusPreparing, ItemStatusReviewing, ItemStatusAccept, ItemStatusReject, ItemStatusOnline,
		ItemStatusOffline, ItemStatusSelfTest, ItemStatusSelfTestPrepare, ItemStatusOnlinePreparing, ItemStatusSystemOffline,
		ItemStatusAppointOnline}
	seen := map[string]bool{}
	for _, s := range all {
		label := ItemStatusLabel(s)
		if label == "" || seen[label+s] {
			t.Errorf("%s：%q", s, label)
		}
		seen[label+s] = true
	}
	if ItemStatusLabel(ItemStatusReject) != "审核未通过" || ItemStatusLabel(ItemStatusAccept) != "审核通过，待上架" {
		t.Error("文案")
	}
	// 不认识的不猜
	for _, s := range []string{"", "pass", "Online", "rejected"} {
		if ItemStatusLabel(s) != "" {
			t.Errorf("%q 不认识，应返回空串", s)
		}
	}
}
