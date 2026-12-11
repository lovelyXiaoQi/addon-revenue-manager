package qqbot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// 指令面板的几个调用：路径、请求体、回复怎么解；错误只带码（腾讯的 message、trace_id、凭证都不进错误）。

type panelReq struct {
	method, path, query, body, auth string
}

// panelServer 是假的面板接口：换凭证照 fakeQQ 的规矩发 TOKEN-SECRET-n，别的请求记下来、按 replies 依次回答（用完了回最后一个）。
type panelServer struct {
	mu      sync.Mutex
	tokenN  int
	reqs    []panelReq
	replies []panelReply
}

type panelReply struct {
	status int
	body   string
	cut    bool          // 不回答，直接断开连接
	delay  time.Duration // 先等这么久再回答
}

func (s *panelServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	if r.URL.Path == "/app/getAppAccessToken" {
		s.tokenN++
		n := s.tokenN
		s.mu.Unlock()
		fmt.Fprintf(w, `{"access_token":"TOKEN-SECRET-%d","expires_in":7200}`, n)
		return
	}
	s.reqs = append(s.reqs, panelReq{r.Method, r.URL.Path, r.URL.RawQuery, string(body), r.Header.Get("Authorization")})
	rep := panelReply{status: 200, body: `{}`}
	if len(s.replies) > 0 {
		rep = s.replies[0]
		if len(s.replies) > 1 {
			s.replies = s.replies[1:]
		}
	}
	s.mu.Unlock()
	time.Sleep(rep.delay)
	if rep.cut {
		if hj, ok := w.(http.Hijacker); ok {
			if c, _, err := hj.Hijack(); err == nil {
				c.Close()
				return
			}
		}
	}
	if rep.status != 200 {
		w.WriteHeader(rep.status)
	}
	io.WriteString(w, rep.body)
}

func (s *panelServer) answer(list ...panelReply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replies = list
}

func (s *panelServer) requests() []panelReq {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]panelReq(nil), s.reqs...)
}

func newPanelClient(t *testing.T) (*panelServer, *Client) {
	t.Helper()
	s := &panelServer{}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	c := New(testAppID, testSecret)
	c.HTTP = srv.Client()
	c.APIBase, c.TokenURL = srv.URL, srv.URL+"/app/getAppAccessToken"
	return s, c
}

var testPanel = Panel{Items: []PanelItem{{Type: PanelItemCommand, Name: "今日流水", Desc: "今天全部可见组件的流水"},
	{Type: PanelItemCommand, Name: "帮助", Desc: "能用的指令和写法"}}, Remark: "arris-panel"}

const testPanelJSON = `{"items":[{"type":"command","name":"今日流水","desc":"今天全部可见组件的流水","only_admin":false},` +
	`{"type":"command","name":"帮助","desc":"能用的指令和写法","only_admin":false}],"remark":"arris-panel"}`

func TestPanelRequests(t *testing.T) {
	ctx := context.Background()
	s, c := newPanelClient(t)

	s.answer(panelReply{status: 200, body: `{"panel_id":"p_100"}`})
	id, err := c.CreatePanel(ctx, []string{"G1"}, testPanel)
	if err != nil || id != "p_100" {
		t.Fatalf("%q %v", id, err)
	}
	s.answer(panelReply{status: 200, body: `{"version":3}`})
	v, err := c.UpdatePanel(ctx, "p_100", testPanel)
	if err != nil || v != 3 {
		t.Fatalf("%d %v", v, err)
	}
	s.answer(panelReply{status: 200, body: `{}`})
	if err := c.UpdatePanelTargets(ctx, "p_100", PanelOpAdd, []string{"G2"}); err != nil {
		t.Fatal(err)
	}
	if err := c.UpdatePanelTargets(ctx, "p_100", PanelOpDel, []string{"G1"}); err != nil {
		t.Fatal(err)
	}
	// 删除：{} 和 204 空包体都算成功
	if err := c.DeletePanel(ctx, "p_100"); err != nil {
		t.Fatal(err)
	}
	s.answer(panelReply{status: http.StatusNoContent})
	if err := c.DeletePanel(ctx, "p_100"); err != nil {
		t.Fatalf("204：%v", err)
	}
	want := []struct{ line, body string }{
		{"POST /v2/panels", `{"scope":"group","target_type":"specific","group_openids":["G1"],"panel":` + testPanelJSON + `}`},
		{"PUT /v2/panels/p_100", `{"panel":` + testPanelJSON + `}`},
		{"PUT /v2/panels/p_100/target", `{"op":"add","group_openids":["G2"]}`},
		{"PUT /v2/panels/p_100/target", `{"op":"del","group_openids":["G1"]}`},
		{"DELETE /v2/panels/p_100", ""},
		{"DELETE /v2/panels/p_100", ""},
	}
	got := s.requests()
	if len(got) != len(want) {
		t.Fatalf("%d 个请求：%+v", len(got), got)
	}
	for i, w := range want {
		g := got[i]
		if g.method+" "+g.path != w.line || (w.body == "" && g.body != "") || (w.body != "" && !sameJSON(g.body, w.body)) {
			t.Errorf("第 %d 个：%s %s %s\nwant %s %s", i+1, g.method, g.path, g.body, w.line, w.body)
		}
		if g.auth != "QQBot TOKEN-SECRET-1" {
			t.Errorf("第 %d 个的鉴权头：%q", i+1, g.auth)
		}
	}
}

// 列表：scope=group、cursor、limit 都带上；records 逐条解，一个字段类型不对不连累别的；records 不是数组、回复不是对象是错。
func TestListPanels(t *testing.T) {
	ctx := context.Background()
	s, c := newPanelClient(t)
	s.answer(panelReply{status: 200, body: `{"records":[` +
		`{"panel_id":"p_1","scope":"group","target_type":"specific","panel":` + testPanelJSON + `,` +
		`"created_at":"2026-12-01T10:00:00+08:00","updated_at":"2026-12-02T10:00:00+08:00","version":"7"},` +
		`{"panel_id":"p_2","scope":"group","target_type":"all","panel":{"items":"坏的","remark":"别人的"},"created_at":"不是时间","version":1},` +
		`"不是对象"],"next_cursor":"c2","is_end":false}`})
	page, err := c.ListPanels(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if page.NextCursor != "c2" || page.IsEnd || len(page.Records) != 2 {
		t.Fatalf("%+v", page)
	}
	r1, r2 := page.Records[0], page.Records[1]
	if r1.ID != "p_1" || r1.Scope != "group" || r1.TargetType != "specific" || r1.Version != 7 || r1.Panel.Remark != "arris-panel" ||
		len(r1.Panel.Items) != 2 || r1.Panel.Items[0].Name != "今日流水" || !r1.CreatedAt.Equal(time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)) ||
		r1.UpdatedAt.IsZero() {
		t.Fatalf("第 1 条：%+v", r1)
	}
	if r2.ID != "p_2" || r2.TargetType != "all" || r2.Panel.Remark != "别人的" || r2.Panel.Items != nil || !r2.CreatedAt.IsZero() {
		t.Fatalf("第 2 条：%+v", r2)
	}
	s.answer(panelReply{status: 200, body: `{"records":null,"next_cursor":"","is_end":true}`})
	if page, err := c.ListPanels(ctx, "c2", 20); err != nil || len(page.Records) != 0 || !page.IsEnd ||
		page.Shape != "is_end:bool,next_cursor:string,records:null" {
		t.Fatalf("%+v %v", page, err)
	}
	for _, tc := range []struct{ body, shape string }{
		{`{"records":{}}`, "records:object"},
		{`[]`, "array"},
		{`null`, "null"},
		{`<html>`, "invalid"},
	} {
		s.answer(panelReply{status: 200, body: tc.body})
		_, err := c.ListPanels(ctx, "", 50)
		var ae *APIError
		if !errors.As(err, &ae) || ae.Kind != KindOther || ae.HTTPStatus != 200 || ae.Shape != tc.shape {
			t.Errorf("%s：%#v", tc.body, err)
		}
	}
	reqs := s.requests()
	for i, wantQ := range []url.Values{{"scope": {"group"}, "cursor": {""}, "limit": {"50"}}, {"scope": {"group"}, "cursor": {"c2"}, "limit": {"20"}}} {
		q, _ := url.ParseQuery(reqs[i].query)
		if reqs[i].method != http.MethodGet || reqs[i].path != "/v2/panels" || q.Encode() != wantQ.Encode() || !strings.Contains(reqs[i].query, "cursor=") {
			t.Errorf("第 %d 次：%+v", i+1, reqs[i])
		}
	}
}

// 参数不对时不发请求；建面板 2xx 却没有编号的是结果不明（可能已经建了）。
func TestPanelArgumentsAndUnconfirmedCreate(t *testing.T) {
	ctx := context.Background()
	s, c := newPanelClient(t)
	many := make([]string, MaxPanelGroups+1)
	for i := range many {
		many[i] = fmt.Sprintf("G%d", i)
	}
	tooMany := Panel{Remark: "x"}
	for range MaxPanelItems + 1 {
		tooMany.Items = append(tooMany.Items, PanelItem{Type: PanelItemCommand, Name: "帮助"})
	}
	for i, err := range []error{
		func() error { _, err := c.CreatePanel(ctx, nil, testPanel); return err }(),
		func() error { _, err := c.CreatePanel(ctx, many, testPanel); return err }(),
		func() error { _, err := c.CreatePanel(ctx, []string{"G 1"}, testPanel); return err }(),
		func() error { _, err := c.CreatePanel(ctx, []string{"G1"}, tooMany); return err }(),
		func() error { _, err := c.CreatePanel(ctx, []string{"G1"}, Panel{Remark: "x"}); return err }(),
		func() error {
			_, err := c.CreatePanel(ctx, []string{"G1"}, Panel{Items: testPanel.Items, Remark: strings.Repeat("r", 256)})
			return err
		}(),
		func() error { _, err := c.UpdatePanel(ctx, "p/1", testPanel); return err }(),
		func() error { _, err := c.UpdatePanel(ctx, "", testPanel); return err }(),
		c.UpdatePanelTargets(ctx, "p_1", "set", []string{"G1"}),
		c.UpdatePanelTargets(ctx, "p?1", PanelOpAdd, []string{"G1"}),
		c.UpdatePanelTargets(ctx, "p_1", PanelOpDel, nil),
		c.DeletePanel(ctx, "p#1"),
	} {
		if KindOf(err) != KindOther {
			t.Errorf("第 %d 个：%v", i+1, err)
		}
	}
	if got := s.requests(); len(got) != 0 {
		t.Fatalf("参数不对时不该发请求：%+v", got)
	}
	// 建面板 2xx 却没有能用的编号：结果不明，带上回复的形状（空对象也是：编号没有默认值可言）
	for _, tc := range []struct{ body, shape string }{
		{`{}`, "{}"},
		{`{"panel_id":""}`, "panel_id:string"},
		{`{"panel_id":12}`, "panel_id:number"},
		{`{"panel_id":"p/1"}`, "panel_id:string"},
		{`{"data":{"panel_id":"p_1"}}`, "data:object"},
	} {
		s.answer(panelReply{status: 200, body: tc.body})
		_, err := c.CreatePanel(ctx, []string{"G1"}, testPanel)
		var ae *APIError
		if !errors.As(err, &ae) || ae.Kind != KindUnconfirmed || ae.Shape != tc.shape {
			t.Errorf("%s：%#v", tc.body, err)
		}
	}
}

// 列表回复里没有 records：proto3 把空列表省掉了。顶层的键全是认识的（records、next_cursor、is_end，空对象也算）就是空的一页；
// 有别的键（外面包了一层……）是错、带上形状，不能当成没有面板。
func TestListPanelsWithoutRecords(t *testing.T) {
	ctx := context.Background()
	s, c := newPanelClient(t)
	for _, tc := range []struct{ body, cursor, shape string }{
		{`{}`, "", "{}"},
		{`{"is_end":true}`, "", "is_end:bool"},
		{`{"next_cursor":""}`, "", "next_cursor:string"},
		{`{"next_cursor":"","is_end":true}`, "", "is_end:bool,next_cursor:string"},
		{`{"next_cursor":"c3"}`, "c3", "next_cursor:string"},
	} {
		s.answer(panelReply{status: 200, body: tc.body})
		page, err := c.ListPanels(ctx, "", 50)
		if err != nil || len(page.Records) != 0 || page.NextCursor != tc.cursor || page.Shape != tc.shape {
			t.Errorf("%s：%+v %v", tc.body, page, err)
		}
	}
	for _, tc := range []struct{ body, shape string }{
		{`{"data":{"records":[]}}`, "data:object"},
		{`{"total":0}`, "total:number"},
		{`{"is_end":true,"data":null}`, "data:null,is_end:bool"},
	} {
		s.answer(panelReply{status: 200, body: tc.body})
		page, err := c.ListPanels(ctx, "", 50)
		var ae *APIError
		if !errors.As(err, &ae) || ae.Kind != KindOther || ae.HTTPStatus != 200 || ae.Shape != tc.shape || page != nil {
			t.Errorf("%s：%+v %#v", tc.body, page, err)
		}
	}
	// 204 空包体：不是这个接口该有的回复
	s.answer(panelReply{status: http.StatusNoContent})
	_, err := c.ListPanels(ctx, "", 50)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Kind != KindOther || ae.Shape != "empty" {
		t.Errorf("204：%#v", err)
	}
}

// 改面板的回复里没有 version：顶层只有认识的键（空对象也算）就是 0（proto3 把 0 省掉了）；有别的键时是错、带上形状。
func TestUpdatePanelOmittedVersion(t *testing.T) {
	ctx := context.Background()
	s, c := newPanelClient(t)
	for _, tc := range []struct {
		body string
		want int64
	}{{`{}`, 0}, {`{"version":5}`, 5}, {`{"version":"6"}`, 6}, {`{"version":7,"extra":true}`, 7}, {`{"version":null}`, 0}} {
		s.answer(panelReply{status: 200, body: tc.body})
		if v, err := c.UpdatePanel(ctx, "p_1", testPanel); err != nil || v != tc.want {
			t.Errorf("%s：%d %v", tc.body, v, err)
		}
	}
	s.answer(panelReply{status: 200, body: `{"data":{"version":5}}`})
	_, err := c.UpdatePanel(ctx, "p_1", testPanel)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Kind != KindOther || ae.HTTPStatus != 200 || ae.Shape != "data:object" {
		t.Errorf("包了一层：%#v", err)
	}
	// 增删关联对象：成功回 {}，没有要解的字段
	s.answer(panelReply{status: 200, body: `{}`})
	if err := c.UpdatePanelTargets(ctx, "p_1", PanelOpAdd, []string{"G1"}); err != nil {
		t.Errorf("关联对象回 {}：%v", err)
	}
}

// 回复的形状：只有顶层的键名和 JSON 类型，按键名排好；键名只留 ASCII 字母、数字、下划线，截到 32 个；最多 12 个键，多的写 …+N；
// 不含任何值。
func TestReplyShape(t *testing.T) {
	long := strings.Repeat("k", 40)
	var many []string
	for i := range 15 {
		many = append(many, fmt.Sprintf(`"k%02d":%d`, i, i))
	}
	for _, tc := range []struct{ raw, want string }{
		{``, "empty"},
		{`  `, "empty"},
		{`{`, "invalid"},
		{`oops`, "invalid"},
		{`[1,2]`, "array"},
		{`"text"`, "string"},
		{`12`, "number"},
		{`true`, "bool"},
		{`null`, "null"},
		{`{}`, "{}"},
		{`{"code":0,"data":{"x":1}}`, "code:number,data:object"},
		{`{"b":[],"a":"SECRET-VALUE","c":false,"d":null,"e":1.5}`, "a:string,b:array,c:bool,d:null,e:number"},
		{`{"a-b.c":1,"中文":"x","x y":true,"":2,"__ok__":3}`, "?:number,?:string,__ok__:number,abc:number,xy:bool"},
		{`{"` + long + `":1}`, strings.Repeat("k", 32) + ":number"},
		{`{` + strings.Join(many, ",") + `}`, "k00:number,k01:number,k02:number,k03:number,k04:number,k05:number,k06:number,k07:number," +
			"k08:number,k09:number,k10:number,k11:number,…+3"},
	} {
		if got := replyShape([]byte(tc.raw)); got != tc.want {
			t.Errorf("%q：%q，应为 %q", tc.raw, got, tc.want)
		}
		if strings.Contains(replyShape([]byte(tc.raw)), "SECRET") || strings.Contains(replyShape([]byte(tc.raw)), "1.5") {
			t.Errorf("形状里有值：%q", tc.raw)
		}
	}
}

// 错误只带码：腾讯的 message、trace_id 不进错误；HTTP 状态、错误码、类别照常；网络错误只有类别；凭证失效时扔掉缓存的凭证。
func TestPanelErrorsCarryOnlyCodes(t *testing.T) {
	ctx := context.Background()
	const upstream = "UPSTREAM-TEXT 内容有安全风险"
	cases := []struct {
		reply  panelReply
		kind   Kind
		code   int64
		status int
		text   string
	}{
		{panelReply{status: 400, body: `{"err_code":40030020,"message":"` + upstream + ` TOKEN-SECRET-1","trace_id":"TRACE-1"}`}, KindOther, 40030020, 400,
			"QQ 开放平台返回错误 40030020"},
		{panelReply{status: 200, body: `{"code":40030006,"message":"` + upstream + `"}`}, KindOther, 40030006, 200, "QQ 开放平台返回错误 40030006"},
		{panelReply{status: 429, body: `{"message":"` + upstream + `"}`}, KindRateLimited, 0, 429, "QQ 开放平台请求失败（HTTP 429）"},
		{panelReply{status: 401, body: `{"err_code":11243,"message":"` + upstream + `"}`}, KindAuth, 11243, 401, "QQ 开放平台返回错误 11243"},
		{panelReply{status: 502, body: upstream}, KindOther, 0, 502, "QQ 开放平台请求失败（HTTP 502）"},
		{panelReply{cut: true}, KindNetwork, 0, 0, "调用 QQ 开放平台接口失败：连接被"}, // 关闭或重置，看系统
	}
	for _, tc := range cases {
		s, c := newPanelClient(t)
		s.answer(tc.reply)
		_, err := c.UpdatePanel(ctx, "p_1", testPanel)
		var ae *APIError
		if !errors.As(err, &ae) || ae.Kind != tc.kind || ae.Code != tc.code || ae.HTTPStatus != tc.status || !strings.HasPrefix(err.Error(), tc.text) ||
			ae.TraceID != "" {
			t.Errorf("%+v：%#v %v", tc.reply, err, err)
			continue
		}
		for _, text := range []string{fmt.Sprintf("%v %+v %#v", err, err, err), ae.Message} {
			if strings.Contains(text, "UPSTREAM") || strings.Contains(text, "TRACE-1") || strings.Contains(text, "TOKEN-SECRET") ||
				strings.Contains(text, testSecret) || strings.Contains(text, "127.0.0.1") {
				t.Errorf("错误里有不该有的：%s", text)
			}
		}
		var buf bytes.Buffer
		slog.New(slog.NewTextHandler(&buf, nil)).Warn("x", "err", err)
		if strings.Contains(buf.String(), "UPSTREAM") || strings.Contains(buf.String(), "TOKEN-SECRET") {
			t.Errorf("日志里有不该有的：%s", buf.String())
		}
	}
	// 凭证失效（11243）：缓存的凭证扔掉，下一次换新的
	s, c := newPanelClient(t)
	s.answer(panelReply{status: 401, body: `{"err_code":11243}`}, panelReply{status: 200, body: `{"version":1}`})
	if _, err := c.UpdatePanel(ctx, "p_1", testPanel); KindOf(err) != KindAuth {
		t.Fatal(err)
	}
	if _, err := c.UpdatePanel(ctx, "p_1", testPanel); err != nil {
		t.Fatal(err)
	}
	if reqs := s.requests(); reqs[1].auth != "QQBot TOKEN-SECRET-2" {
		t.Fatalf("应换了凭证：%+v", reqs)
	}
	// 超时：说明里只有类别；底层原因照旧认得出是超时（调用方据此分"结果不明"）
	s, c = newPanelClient(t)
	s.answer(panelReply{status: 200, body: `{"records":[]}`, delay: 400 * time.Millisecond})
	c.HTTP.Timeout = 100 * time.Millisecond
	_, err := c.ListPanels(ctx, "", 50)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Kind != KindNetwork || ae.Message != "调用 QQ 开放平台接口失败：超时" || NetworkClass(err) != "超时" {
		t.Fatalf("%#v", err)
	}
	var ne net.Error
	if !errors.As(err, &ne) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("底层原因应还在：%v", err)
	}
}

// AuthFailure 和回复算出来的 Kind 一致：码说了算（11243、100016、封禁 11265 是凭据一类；40034105 不是，哪怕跟着 401），没有码时看
// HTTP 401。
func TestAuthFailure(t *testing.T) {
	for _, tc := range []struct {
		code   int64
		status int
		want   bool
	}{
		{11243, 401, true}, {11241, 200, true}, {100016, 200, true}, {11265, 200, true}, {40054016, 400, true}, {0, 401, true},
		{12345, 401, true}, {40034105, 401, false}, {11253, 403, false}, {40030020, 400, false}, {0, 429, false}, {0, 500, false},
		{0, 0, false},
	} {
		if got := AuthFailure(tc.code, tc.status); got != tc.want {
			t.Errorf("%d / %d：%v", tc.code, tc.status, got)
		}
	}
}
