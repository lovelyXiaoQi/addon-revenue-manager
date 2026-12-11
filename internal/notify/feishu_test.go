package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// docSign 照抄飞书开放平台《自定义机器人使用指南》里 Go 示例的写法（https://open.feishu.cn/document/client-docs/bot-v3/add-custom-bot，
// 2026-12-08 核对）：以"时间戳 + 换行 + 密钥"为 HMAC-SHA256 的密钥，对空数据算签名，再标准 Base64。
func docSign(timestamp int64, secret string) string {
	stringToSign := fmt.Sprintf("%v", timestamp) + "\n" + secret
	var data []byte
	h := hmac.New(sha256.New, []byte(stringToSign))
	_, _ = h.Write(data)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// 签名和文档的算法一致：照文档示例独立算一遍比对；另有一组用 .NET 的 HMACSHA256（不是 Go）算出来的值，防止两边一起写错。
func TestFeishuSignMatchesTheDocumentedAlgorithm(t *testing.T) {
	for _, c := range []struct {
		ts     int64
		secret string
	}{{1599360473, "demo-Secret-Abc123"}, {1_800_000_000, testSecret}, {0, "x"}} {
		if got, want := feishuSign(c.ts, c.secret), docSign(c.ts, c.secret); got != want {
			t.Fatalf("签名 %d/%s：%s, want %s", c.ts, c.secret, got, want)
		}
	}
	// PowerShell：[Convert]::ToBase64String((New-Object Security.Cryptography.HMACSHA256 -Arg (,[Text.Encoding]::UTF8.GetBytes(
	//   "1599360473`ndemo-Secret-Abc123"))).ComputeHash([byte[]]@()))
	if got := feishuSign(1599360473, "demo-Secret-Abc123"); got != "OwLwjjD8bSlwwChpqhbBjm5vsCHozWACn/eHpO1HV5E=" {
		t.Fatalf("和 .NET 算出来的不一样：%s", got)
	}
}

// 发出去的请求：富文本，标题带品牌前缀（关键词设成 Arris 就能过关键词校验），带服务时钟的时间戳和验得过的签名，
// 发往 webhook 的路径；去掉签名密钥以后不再带时间戳和签名。
func TestFeishuRequest(t *testing.T) {
	e := newEnv(t)
	e.svc.PublicOrigin = "https://arris.example.com"
	ch := e.channel("团队群")
	res, err := e.svc.TestChannel(e.ctx, ch, "frank")
	if err != nil || !res.OK || res.Error != "" || res.Code != "" {
		t.Fatalf("测试消息：%+v %v", res, err)
	}
	bodies := e.feishu.received()
	if len(bodies) != 1 || e.feishu.paths[0] != feishuHookPath+testToken {
		t.Fatalf("请求：%v %v", bodies, e.feishu.paths)
	}
	b := parseFeishu(t, bodies[0])
	ts, err := strconv.ParseInt(b.Timestamp, 10, 64)
	if err != nil || ts != e.clock.Now().Unix() || b.Sign != docSign(ts, testSecret) || b.MsgType != "post" {
		t.Fatalf("时间戳、签名、种类：%+v", b)
	}
	wantContains(t, b.text(), "组件管理平台｜测试消息\n渠道：团队群\n发送人：frank\n", "在平台上查看https://arris.example.com/system/notify")

	if _, err := e.svc.UpdateChannel(e.ctx, ch, ChannelPatch{RemoveSecret: true}); err != nil {
		t.Fatal(err)
	}
	if res, err := e.svc.TestChannel(e.ctx, ch, "frank"); err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	raw := e.feishu.received()[1]
	if strings.Contains(raw, `"sign"`) || strings.Contains(raw, `"timestamp"`) {
		t.Fatalf("没有签名密钥时不带签名：%s", raw)
	}
}

// 飞书的各种回答都认得出来、说得清楚（代号、要不要重试）；飞书给的说明只当普通文字。
func TestFeishuReplies(t *testing.T) {
	e := newEnv(t)
	ch := e.channel("团队群")
	cases := []struct {
		name, body string
		status     int
		header     map[string]string
		ok         bool
		code       string
		retry      bool
		reason     string
	}{
		{"成功", `{"code":0,"msg":"success","data":{}}`, 200, nil, true, "", false, ""},
		{"旧格式的成功", `{"StatusCode":0,"StatusMessage":"success"}`, 200, nil, true, "", false, ""},
		{"签名不对", `{"code":19021,"msg":"sign match fail or timestamp is not within one hour from current time"}`, 200, nil, false,
			"sign_mismatch", false, "签名校验未通过（飞书 19021）"},
		{"IP 不在白名单", `{"code":19022,"msg":"Ip Not Allowed"}`, 200, nil, false, "ip_not_allowed", false, "出口 IP 不在白名单（飞书 19022）"},
		{"关键词不对", `{"code":19024,"msg":"Key Words Not Found"}`, 200, nil, false, "keyword_mismatch", false, "关键词校验未通过（飞书 19024），关键词必须设成「组件管理平台」"},
		{"格式不对", `{"code":9499,"msg":"Bad Request"}`, 200, nil, false, "bad_request", false, "请求格式错误（飞书 9499）"},
		{"限流", `{"code":11232,"msg":"frequency limited"}`, 200, nil, false, "rate_limited", true, "飞书限流（飞书 11232）"},
		{"别的代号", `{"code":19001,"msg":"param invalid: incoming webhook access token invalid"}`, 200, nil, false, "rejected", false,
			"飞书拒绝（代号 19001）：param invalid: incoming webhook access token invalid"},
		{"HTTP 429", `{}`, 429, map[string]string{"Retry-After": "120"}, false, "rate_limited", true, "飞书限流（HTTP 429）"},
		{"HTTP 502", `<html>bad gateway</html>`, 502, nil, false, "http_status", true, "飞书服务出错（HTTP 502）"},
		{"HTTP 404 不是 JSON", `404 page not found`, 404, nil, false, "http_status", false, "飞书拒绝（HTTP 404）"},
		{"回复不是 JSON", `<html>请先登录无线网</html>`, 200, nil, false, "bad_response", true, "飞书回复无法解析"},
		{"重定向", ``, 302, map[string]string{"Location": "https://example.com/elsewhere"}, false, "redirect", false, "飞书返回跳转（HTTP 302），未跟随"},
	}
	for _, c := range cases {
		e.feishu.setHandler(func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			for k, v := range c.header {
				w.Header().Set(k, v)
			}
			w.WriteHeader(c.status)
			_, _ = io.WriteString(w, c.body)
		})
		res, err := e.svc.TestChannel(e.ctx, ch, "frank")
		if err != nil {
			t.Fatal(err)
		}
		if res.OK != c.ok || res.Code != c.code || res.Retryable != c.retry || res.Error != c.reason {
			t.Errorf("%s：%+v", c.name, res)
		}
	}
	// 限流时按飞书说的等（最长 1 小时）。
	err := classifyFeishu(429, http.Header{"Retry-After": {"120"}}, []byte(`{}`), "")
	if se := asSendError(err); se.After != 2*time.Minute {
		t.Fatalf("Retry-After：%+v", se)
	}
	// 飞书给的说明里有标记、换行：只当普通文字。
	err = classifyFeishu(200, http.Header{}, []byte(`{"code":12345,"msg":"<at user_id=\"all\"></at>\n伪造的一行"}`), "")
	if r := asSendError(err).Reason; strings.ContainsAny(r, "<>\n") {
		t.Fatalf("原因：%q", r)
	}
}

// 加固：飞书回复里的说明文字把请求的地址（含令牌）、签名密钥回显出来时，进 last_error 和测试的审计之前抹掉；
// 截断之前抹，截在令牌中间的那一半也不会留下。
func TestFeishuReplyTextNeverCarriesTheToken(t *testing.T) {
	e := newEnv(t)
	ch := e.channel("团队群")
	long := strings.Repeat("x", 80)
	for _, msg := range []string{
		"invalid webhook " + testHook,
		"token " + testToken + " revoked",
		long + testToken, // 截断前抹掉：不会剩下令牌的前一半
		"secret " + testSecret + " mismatch",
	} {
		e.feishu.reply(http.StatusOK, `{"code":19001,"msg":"`+msg+`"}`)
		res, err := e.svc.TestChannel(e.ctx, ch, "frank")
		if err != nil || res.OK || res.Code != "rejected" {
			t.Fatalf("%+v %v", res, err)
		}
		if strings.Contains(res.Error, testToken[:8]) || strings.Contains(res.Error, testSecret[:8]) {
			t.Fatalf("原因里有令牌或密钥：%q", res.Error)
		}
		id := e.notifyNow(KindSyncFailed, Item{ComponentName: "一"})
		e.svc.DeliverDue(e.ctx)
		if d := e.delivery(id, ch); strings.Contains(d.LastError, testToken[:8]) || strings.Contains(d.LastError, testSecret[:8]) ||
			!strings.HasPrefix(d.LastError, "飞书拒绝（代号 19001）") {
			t.Fatalf("送达记录：%+v", d)
		}
	}
	var details strings.Builder
	rows, err := e.conn.Query(`SELECT COALESCE(detail, '') FROM audit_log`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			t.Fatal(err)
		}
		details.WriteString(d)
	}
	rows.Close()
	if all := details.String() + e.logs.String(); strings.Contains(all, testToken[:8]) || strings.Contains(all, testSecret[:8]) {
		t.Fatalf("审计或日志里有令牌或密钥：\n%s", all)
	}
}

// 不跟随跳转：飞书的地址要求跳转到别处时，别处收不到任何请求（webhook 的令牌在路径里，跟过去就泄露了）。
func TestFeishuDoesNotFollowRedirects(t *testing.T) {
	e := newEnv(t)
	var hits atomic.Int64
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1) }))
	defer elsewhere.Close()
	e.feishu.setHandler(func(w http.ResponseWriter, r *http.Request, _ []byte) {
		http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusTemporaryRedirect)
	})
	ch := e.channel("团队群")
	res, err := e.svc.TestChannel(e.ctx, ch, "frank")
	if err != nil || res.OK || res.Code != "redirect" {
		t.Fatalf("%+v %v", res, err)
	}
	if hits.Load() != 0 {
		t.Fatal("不该跟随跳转")
	}
}

// 超时、回复太大、连不上：都说得清，可以重试；错误文字里没有 webhook 的令牌。
func TestFeishuTimeoutsAndOversizedReplies(t *testing.T) {
	e := newEnv(t)
	e.svc.SendTimeout = 200 * time.Millisecond // 测试不真的等 10 秒
	ch := e.channel("团队群")
	release := make(chan struct{})
	e.feishu.setHandler(func(w http.ResponseWriter, r *http.Request, _ []byte) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	start := time.Now()
	res, err := e.svc.TestChannel(e.ctx, ch, "frank")
	close(release)
	if err != nil || res.OK || res.Code != "timeout" || !res.Retryable || time.Since(start) > 5*time.Second {
		t.Fatalf("超时：%+v %v（%v）", res, err, time.Since(start))
	}

	e.feishu.setHandler(func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		_, _ = io.WriteString(w, `{"code":0,"msg":"`+strings.Repeat("x", feishuReplyLimit+10)+`"}`)
	})
	if res, _ := e.svc.TestChannel(e.ctx, ch, "frank"); res.OK || res.Code != "too_large" || !res.Retryable {
		t.Fatalf("回复太大：%+v", res)
	}

	e.feishu.srv.Close() // 连不上
	res, err = e.svc.TestChannel(e.ctx, ch, "frank")
	if err != nil || res.OK || res.Code != "network" || !res.Retryable || strings.Contains(res.Error, testToken) {
		t.Fatalf("连不上：%+v %v", res, err)
	}
}

// 只发往飞书（及 Lark）的群机器人地址：内网地址、别的域名、带用户名密码的、http 的、带端口的、带查询串的、别的路径，
// 都存不进去，并说明原因。
func TestFeishuWebhookMustBeAFeishuBotHook(t *testing.T) {
	ok := map[string]string{
		testHook: testHook,
		"  https://OPEN.FEISHU.CN/open-apis/bot/v2/hook/abcdEFGH_-12  ": "https://open.feishu.cn/open-apis/bot/v2/hook/abcdEFGH_-12",
		"https://open.larksuite.com/open-apis/bot/v2/hook/" + testToken: "https://open.larksuite.com/open-apis/bot/v2/hook/" + testToken,
	}
	for raw, want := range ok {
		got, token, err := parseFeishuWebhook(raw)
		if err != nil || got != want || !strings.HasSuffix(want, token) {
			t.Errorf("%q：%q %q %v", raw, got, token, err)
		}
	}
	bad := map[string]string{
		"": "Webhook 地址为空",
		"http://open.feishu.cn/open-apis/bot/v2/hook/" + testToken:                   "Webhook 地址须为 https",
		"open.feishu.cn/open-apis/bot/v2/hook/" + testToken:                          "Webhook 地址须为 https",
		"https://10.0.0.8/open-apis/bot/v2/hook/" + testToken:                        "主机须为 open.feishu.cn 或 open.larksuite.com",
		"https://127.0.0.1/open-apis/bot/v2/hook/" + testToken:                       "主机须为 open.feishu.cn 或 open.larksuite.com",
		"https://[::1]/open-apis/bot/v2/hook/" + testToken:                           "主机须为 open.feishu.cn 或 open.larksuite.com",
		"https://localhost/open-apis/bot/v2/hook/" + testToken:                       "主机须为 open.feishu.cn 或 open.larksuite.com",
		"https://hooks.example.com/open-apis/bot/v2/hook/" + testToken:               "主机须为 open.feishu.cn 或 open.larksuite.com",
		"https://open.feishu.cn.example.com/open-apis/bot/v2/hook/" + testToken:      "主机须为 open.feishu.cn 或 open.larksuite.com",
		"https://open.feishu.cn./open-apis/bot/v2/hook/" + testToken:                 "主机须为 open.feishu.cn 或 open.larksuite.com",
		"https://user:pass@open.feishu.cn/open-apis/bot/v2/hook/" + testToken:        "Webhook 地址不能含用户名或密码",
		"https://open.feishu.cn@evil.example.com/open-apis/bot/v2/hook/" + testToken: "Webhook 地址不能含用户名或密码",
		"https://open.feishu.cn:8443/open-apis/bot/v2/hook/" + testToken:             "Webhook 地址不能带端口",
		"https://open.feishu.cn/open-apis/bot/v2/hook/" + testToken + "?a=1":         "Webhook 地址不能带 ? 或 #",
		"https://open.feishu.cn/open-apis/bot/v2/hook/" + testToken + "#x":           "Webhook 地址不能带 ? 或 #",
		"https://open.feishu.cn/open-apis/im/v1/messages":                            "不是群机器人的 Webhook 地址",
		"https://open.feishu.cn/open-apis/bot/v2/hook/../../im/v1/messages":          "不是群机器人的 Webhook 地址",
		"https://open.feishu.cn/open-apis/bot/v2/hook/short":                         "不是群机器人的 Webhook 地址",
		"https://open.feishu.cn/open-apis/bot/v2/hook/" + strings.Repeat("a", 600):   "Webhook 地址超过 512 个字符",
	}
	for raw, want := range bad {
		_, _, err := parseFeishuWebhook(raw)
		if err == nil || err.Error() != want {
			t.Errorf("%q：%v，want %q", raw, err, want)
		}
	}
	for _, s := range []string{"", " ", "has space", strings.Repeat("a", 129), "中文密钥"} {
		if _, err := checkFeishuSecret(s); err == nil {
			t.Errorf("签名密钥 %q 应拒绝", s)
		}
	}
	if s, err := checkFeishuSecret("  " + testSecret + " "); err != nil || s != testSecret {
		t.Fatalf("%q %v", s, err)
	}
	if got := maskFeishuWebhook(testHook); got != "https://open.feishu.cn/open-apis/bot/v2/hook/7f3c…5e6f" {
		t.Fatalf("脱敏：%s", got)
	}
}

// 连接前看一眼对方的 IP：解析到内网、本机、链路本地这类地址的不连（防 DNS 被篡改后打到内网）。
func TestFeishuRefusesToDialPrivateAddresses(t *testing.T) {
	for _, addr := range []string{"10.1.2.3:443", "192.168.1.10:443", "172.16.0.1:443", "127.0.0.1:443", "[::1]:443", "169.254.169.254:80",
		"100.64.0.1:443", "0.0.0.0:443", "[fd00::1]:443", "[fe80::1]:443", "224.0.0.1:443", "[::ffff:10.0.0.1]:443", "not-an-ip:443",
		// 加固：IPv6 地址里嵌着内网、本机的 IPv4——NAT64、本地自用的 NAT64 前缀、6to4、Teredo（服务器或取反后的客户端）、
		// IPv4 兼容地址、IPv4 转换地址。
		"[64:ff9b::10.0.0.1]:443", "[64:ff9b::127.0.0.1]:443", "[64:ff9b::169.254.169.254]:443", "[64:ff9b:1::1.1.1.1]:443",
		"[2002:0a00:0001::1]:443", "[2002:c0a8:0101:1::1]:443", "[2002:7f00:0001::1]:443",
		"[2001:0:0a00:1::1:1]:443", "[2001:0:0101:0101::f5ff:fffe]:443",
		"[::10.0.0.1]:443", "[::ffff:0:10.0.0.1]:443", "[::ffff:0:127.0.0.1]:443"} {
		if err := guardDial("tcp", addr, nil); !errors.Is(err, errBlockedAddress) {
			t.Errorf("%s 应拒绝：%v", addr, err)
		}
	}
	for _, addr := range []string{"1.1.1.1:443", "203.0.113.10:443", "[2606:4700::1111]:443", "[64:ff9b::1.1.1.1]:443",
		"[2002:0101:0101::1]:443", "[2001:0:0101:0101::fefe:fefe]:443"} {
		if err := guardDial("tcp", addr, nil); err != nil {
			t.Errorf("%s 应放行：%v", addr, err)
		}
	}
	// 正式用的客户端真的装着这道检查：假装飞书的地址解析到了本机，连不上，对方一个请求都收不到。
	var hits atomic.Int64
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1) }))
	defer local.Close()
	s := &feishuSender{token: testToken, target: local.URL + feishuHookPath + testToken, client: newFeishuClient(time.Second, true),
		now: time.Now}
	err := s.Send(context.Background(), Message{Title: "x"}, AudienceGroup)
	if se := asSendError(err); se.Code != "network" || se.Reason != "飞书主机解析到内网或本机地址，未连接" || hits.Load() != 0 {
		t.Fatalf("%+v，收到 %d 个请求", se, hits.Load())
	}
}

// "改发到本机"的测试设置只能是本机地址。
func TestCheckTestBase(t *testing.T) {
	for raw, want := range map[string]string{"http://127.0.0.1:18080": "http://127.0.0.1:18080", "http://localhost:1/": "http://localhost:1",
		" http://[::1]:8080 ": "http://[::1]:8080", "https://127.0.0.2:9": "https://127.0.0.2:9"} {
		if got, err := CheckTestBase(raw); err != nil || got != want {
			t.Errorf("%q：%q %v", raw, got, err)
		}
	}
	for _, raw := range []string{"http://10.0.0.1:80", "http://example.com:80", "ftp://127.0.0.1:21", "http://127.0.0.1:80/path",
		"http://user@127.0.0.1:1", "http://127.0.0.1:1?x", ""} {
		if _, err := CheckTestBase(raw); err == nil {
			t.Errorf("%q 应拒绝", raw)
		}
	}
}

// 一条消息太长时（飞书要求请求体不超过 20 KB）截短，注明没有列全。
func TestFeishuBodyStaysUnderTheLimit(t *testing.T) {
	s := &feishuSender{secret: testSecret}
	var lines []string
	for i := range 400 {
		lines = append(lines, fmt.Sprintf("第 %d 件：%s", i, strings.Repeat("很长的作品名", 10)))
	}
	raw, err := s.body(Message{Title: "x", Lines: lines, Action: "do", Link: "https://arris.example.com/"}, 1_800_000_000)
	if err != nil || len(raw) > feishuBodyLimit || !strings.Contains(string(raw), "……（未列全）") || !strings.Contains(string(raw), `"sign"`) {
		t.Fatalf("%d 字节：%v", len(raw), err)
	}
}
