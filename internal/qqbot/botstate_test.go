package qqbot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// botStateServer：换凭证照常发，/v2/groups/… 回 status、header、body，记下请求的方法、路径和凭证。
type botStateServer struct {
	mu     sync.Mutex
	status int
	header map[string]string
	body   string
	reqs   []string
}

func (s *botStateServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.URL.Path == "/app/getAppAccessToken" {
		io.WriteString(w, `{"access_token":"TOKEN-SECRET-BS","expires_in":7200}`)
		return
	}
	s.reqs = append(s.reqs, r.Method+" "+r.URL.EscapedPath()+" "+r.Header.Get("Authorization"))
	for k, v := range s.header {
		w.Header().Set(k, v)
	}
	if s.status != 0 {
		w.WriteHeader(s.status)
	}
	io.WriteString(w, s.body)
}

func newBotStateClient(t *testing.T, status int, header map[string]string, body string) (*Client, *botStateServer) {
	t.Helper()
	s := &botStateServer{status: status, header: header, body: body}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	c := New("102000009", "APP-SECRET-BOTSTATE")
	c.HTTP = srv.Client()
	c.APIBase, c.TokenURL = srv.URL, srv.URL+"/app/getAppAccessToken"
	return c, s
}

func TestGroupBotState(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       BotState
	}{
		{"全有", `{"allow_proactive_msg":false,"recv_msg_setting":"only_mention","member_openid":"M","joined_at":1765000000,"member_role":"member"}`,
			BotState{AllowProactiveMsg: false, HasAllowProactiveMsg: true, RecvMsgSetting: "only_mention", MemberRole: "member"}},
		{"允许", `{"allow_proactive_msg":true,"recv_msg_setting":"all","member_role":"admin"}`,
			BotState{AllowProactiveMsg: true, HasAllowProactiveMsg: true, RecvMsgSetting: "all", MemberRole: "admin"}},
		{"类型不对和缺字段", `{"allow_proactive_msg":"true","member_role":null}`,
			BotState{Problems: []string{"allow_proactive_msg 类型不对（string）", "缺 recv_msg_setting", "member_role 是 null"}}},
		{"布尔值是 null、设置是数字", `{"allow_proactive_msg":null,"recv_msg_setting":2,"member_role":"owner"}`,
			BotState{RecvMsgSetting: "2", MemberRole: "owner", Problems: []string{"allow_proactive_msg 是 null", "recv_msg_setting 是数字"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, s := newBotStateClient(t, 0, nil, tc.body)
			got, err := c.GroupBotState(context.Background(), "GROUP1")
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(*got, tc.want) {
				t.Errorf("%+v\n应为 %+v", *got, tc.want)
			}
			if len(s.reqs) != 1 || s.reqs[0] != "GET /v2/groups/GROUP1/bot_state QQBot TOKEN-SECRET-BS" {
				t.Errorf("请求：%v", s.reqs)
			}
		})
	}
}

// 没权限（11253）：错误码、HTTP 状态码照实给，追踪编号取回复体的 trace_id，没有时取回复头 X-Tps-trace-ID。
func TestGroupBotStateNoPermission(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		header map[string]string
		body   string
		trace  string
	}{
		{"回复头", 403, map[string]string{"X-Tps-trace-ID": "0a1b2c3d4e5f"}, `{"code":11253,"message":"x"}`, "0a1b2c3d4e5f"},
		{"回复体", 200, map[string]string{"X-Tps-trace-ID": "head"}, `{"err_code":11253,"message":"x","trace_id":"body-trace-1"}`, "body-trace-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newBotStateClient(t, tc.status, tc.header, tc.body)
			got, err := c.GroupBotState(context.Background(), "G1")
			var ae *APIError
			if got != nil || !errors.As(err, &ae) || ae.Code != CodeNoAPIPermission || ae.HTTPStatus != tc.status || ae.TraceID != tc.trace {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
}

func TestGroupBotStateBadInputAndReply(t *testing.T) {
	c, s := newBotStateClient(t, 0, nil, `[]`)
	for _, id := range []string{"", "a/b", "a?b", "a#b"} {
		if _, err := c.GroupBotState(context.Background(), id); KindOf(err) != KindOther {
			t.Errorf("%q：%v", id, err)
		}
	}
	if len(s.reqs) != 0 {
		t.Fatalf("群编号不对还发了请求：%v", s.reqs)
	}
	if _, err := c.GroupBotState(context.Background(), "G1"); KindOf(err) != KindOther || !strings.Contains(fmt.Sprint(err), "不是 JSON 对象") {
		t.Fatalf("回复是数组：%v", err)
	}
}
