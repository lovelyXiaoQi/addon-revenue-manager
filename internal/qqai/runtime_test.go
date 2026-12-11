package qqai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/egress"
	"arris/internal/qqcmd"
)

var names = []string{"风铃小径", "雨后"}

// input 是交给识别器的一句（今天是 2026-12-08，清单是 names，没有上一条）。
func input(text string) qqcmd.RecognizeInput {
	return qqcmd.RecognizeInput{Text: text, Components: names, Today: today}
}

// recognize 问一次识别器，返回指令、ok、错误的代号（不是"暂不可用"的错误直接判失败）。
func (e *env) recognize(text string) (qqcmd.Command, bool, string) {
	e.t.Helper()
	cmd, ok, err := e.svc.Recognize(e.ctx, input(text))
	if err == nil {
		return cmd, ok, ""
	}
	var ue *UnavailableError
	if !errors.As(err, &ue) || !errors.Is(err, qqcmd.ErrRecognizerUnavailable) {
		e.t.Fatalf("应是暂不可用：%v", err)
	}
	return cmd, ok, ue.Code
}

func status(code int, body string, header ...string) func(http.ResponseWriter, *http.Request, []byte) {
	return func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		for i := 0; i+1 < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}
}

// 停用、没配置齐、没测过、本地先拦的：不出网，按没认出来回。
func TestNoCallWhenOffOrFiltered(t *testing.T) {
	e := newEnv(t)
	e.model.answer(intentJSON("flow"))
	check := func(what string) {
		t.Helper()
		if e.svc.Active(e.ctx) {
			t.Fatalf("%s：Active 应为假", what)
		}
		if _, ok, code := e.recognize("今儿一共出了多少单呀"); ok || code != "" || e.model.calls.Load() != 0 {
			t.Fatalf("%s：ok=%v code=%s 请求 %d", what, ok, code, e.model.calls.Load())
		}
	}
	check("没配置")
	e.mustSave(Input{BaseURL: ptr(fakeBase), Model: ptr(testMod), APIKey: ptr(testKey)})
	check("没测过、没启用")
	e.ready()
	if !e.svc.Active(e.ctx) {
		t.Fatal("启用之后 Active 应为真")
	}
	calls := e.model.calls.Load()
	if _, ok, _ := e.recognize("我的分成这期能打多少钱"); ok || e.model.calls.Load() != calls {
		t.Fatal("本地先拦的不该出网")
	}
	if cmd, ok, code := e.recognize("今儿一共出了多少单呀"); !ok || code != "" || cmd.Kind != qqcmd.KindFlow {
		t.Fatalf("启用之后：%+v %v %s", cmd, ok, code)
	}
	e.mustSave(Input{Enabled: ptr(false)})
	calls = e.model.calls.Load()
	if _, ok, code := e.recognize("今儿一共出了多少单呀"); ok || code != "" || e.model.calls.Load() != calls || e.svc.Active(e.ctx) {
		t.Fatal("停用之后不该出网，Active 应为假")
	}
	if st := e.status(); st.Counts.Filtered != 1 || st.Counts.Calls != 1 || st.Counts.Recognized != 1 || st.Runtime.State != RuntimeOff {
		t.Fatalf("计数、状态：%+v %+v", st.Counts, st.Runtime)
	}
}

// 鉴权失败、欠费、无权、模型或路径不对、要求跳转：暂停这份配置（之后不出网，直接暂不可用），直到测试连接成功或者配置变了。
func TestPauseUntilTestedOrChanged(t *testing.T) {
	for _, c := range []struct {
		handler func(http.ResponseWriter, *http.Request, []byte)
		code    string
	}{
		{status(401, `{"error":{"message":"key `+testKey+`"}}`), CodeAuth},
		{status(402, ``), CodeBilling},
		{status(403, ``), CodeForbidden},
		{status(404, ``), CodeEndpointOrModel},
		{status(302, ``, "Location", "https://elsewhere.example.com/"), CodeRedirect},
	} {
		t.Run(c.code, func(t *testing.T) {
			e := newEnv(t)
			e.ready()
			e.model.set(c.handler)
			if _, ok, code := e.recognize("今儿一共出了多少单呀"); ok || code != c.code {
				t.Fatalf("%v %s", ok, code)
			}
			calls := e.model.calls.Load()
			e.clock.Advance(2 * time.Hour)
			if _, _, code := e.recognize("今儿一共出了多少单呀"); code != c.code || e.model.calls.Load() != calls {
				t.Fatalf("暂停时不该出网：%s %d", code, e.model.calls.Load()-calls)
			}
			st := e.status()
			if st.Runtime.State != RuntimePaused || st.Runtime.Code != c.code || st.Runtime.LastFailure != c.code ||
				st.Counts.Unavailable != 1 || st.Counts.Failed != 1 {
				t.Fatalf("状态：%+v %+v", st.Runtime, st.Counts)
			}
			// 测试连接成功：恢复。
			e.model.answer(intentJSON("flow"))
			if res, err := e.svc.Test(e.ctx, e.revision(), e.admin); err != nil || !res.OK {
				t.Fatalf("%+v %v", res, err)
			}
			if _, ok, code := e.recognize("今儿一共出了多少单呀"); !ok || code != "" {
				t.Fatalf("恢复之后：%v %s", ok, code)
			}
		})
	}
	// 配置变了：暂停清掉（新配置要重新测、重新启用）。
	e := newEnv(t)
	e.ready()
	e.model.set(status(401, ``))
	e.recognize("今儿一共出了多少单呀")
	e.mustSave(Input{Model: ptr("deepseek-pro")})
	if st := e.status(); st.Runtime.State != RuntimeOff || st.Runtime.Code != "" {
		t.Fatalf("配置变了：%+v", st.Runtime)
	}
	e.model.answer(intentJSON("flow"))
	if res, _ := e.svc.Test(e.ctx, e.revision(), e.admin); !res.OK {
		t.Fatal(res)
	}
	e.mustSave(Input{Enabled: ptr(true)})
	if _, ok, _ := e.recognize("今儿一共出了多少单呀"); !ok {
		t.Fatal("新配置应能用")
	}
}

// 429：按 Retry-After（秒、HTTP 日期，没有时 60 秒）冷却，冷却中不出网；到点再试。欠费的 429（已知的码）是暂停不是冷却。
func TestCooldownOn429(t *testing.T) {
	e := newEnv(t)
	e.ready()
	e.model.set(status(429, `{"error":{"message":"slow down"}}`, "Retry-After", "30"))
	if _, _, code := e.recognize("今儿一共出了多少单呀"); code != CodeQuotaOrRateUnknown {
		t.Fatal(code)
	}
	st := e.status()
	if st.Runtime.State != RuntimeCooldown || st.Runtime.Code != CodeQuotaOrRateUnknown || !st.Runtime.Until.Equal(e.clock.Now().Add(30*time.Second)) {
		t.Fatalf("冷却：%+v", st.Runtime)
	}
	calls := e.model.calls.Load()
	e.clock.Advance(29 * time.Second)
	if _, _, code := e.recognize("今儿一共出了多少单呀"); code != CodeQuotaOrRateUnknown || e.model.calls.Load() != calls {
		t.Fatal("冷却中不该出网")
	}
	e.clock.Advance(2 * time.Second)
	e.model.set(status(429, ``, "Retry-After", e.clock.Now().Add(90*time.Second).UTC().Format(http.TimeFormat)))
	e.recognize("今儿一共出了多少单呀")
	if st := e.status(); !st.Runtime.Until.Equal(e.clock.Now().Add(90 * time.Second)) {
		t.Fatalf("HTTP 日期：%+v", st.Runtime)
	}
	e.clock.Advance(91 * time.Second)
	e.model.set(status(429, ``))
	e.recognize("今儿一共出了多少单呀")
	if st := e.status(); !st.Runtime.Until.Equal(e.clock.Now().Add(time.Minute)) {
		t.Fatalf("没有 Retry-After：%+v", st.Runtime)
	}
	e.clock.Advance(61 * time.Second)
	e.model.answer(intentJSON("flow"))
	if _, ok, _ := e.recognize("今儿一共出了多少单呀"); !ok {
		t.Fatal("冷却过了应恢复")
	}
	// 已知的欠费码（智谱的 1113 等，按地址认出服务才细分，见 TestStatusCodes）：429 也是暂停，不是冷却。
	if classify(outcome{code: CodeBilling, status: 429}) != classPause || classify(outcome{code: CodeRateLimited, status: 429}) != classCooldown ||
		classify(outcome{code: CodeOverloaded, status: 503}) != classCircuit ||
		classify(outcome{code: CodeUnsupported, status: 200}) != classPause || classify(outcome{code: CodeUnsupported, status: 400}) != classOther {
		t.Fatal("分类：429、503、回了流式、400")
	}
}

// 连续 3 次超时、连不上、5xx（1 分钟之内）熔断 1 分钟，熔断中不出网；到点只放一个去试：成了恢复，没成再熔断。
// 隔得久的失败、中间有一次成功的，不熔断。
func TestCircuitBreaker(t *testing.T) {
	e := newEnv(t)
	e.ready()
	e.model.set(status(500, ``))
	for i := range circuitFailures {
		if _, _, code := e.recognize("今儿一共出了多少单呀"); code != CodeUpstreamError {
			t.Fatalf("第 %d 次：%s", i+1, code)
		}
		e.clock.Advance(10 * time.Second)
	}
	st := e.status()
	if st.Runtime.State != RuntimeCooldown || st.Runtime.Code != CodeCircuit {
		t.Fatalf("应熔断：%+v", st.Runtime)
	}
	calls := e.model.calls.Load()
	if _, _, code := e.recognize("今儿一共出了多少单呀"); code != CodeCircuit || e.model.calls.Load() != calls {
		t.Fatal("熔断中不该出网")
	}
	e.clock.Advance(circuitOpen)
	// 到点：只放一个。它还没回来时别的请求照样不出网。
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	e.model.set(func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		entered <- struct{}{}
		<-release
		w.WriteHeader(http.StatusBadGateway)
	})
	done := make(chan string)
	go func() { _, _, code := e.recognize("今儿一共出了多少单呀"); done <- code }()
	<-entered
	if _, _, code := e.recognize("今儿一共出了多少单呀"); code != CodeCircuit {
		t.Fatalf("试探期间：%s", code)
	}
	close(release)
	if code := <-done; code != CodeUpstreamError {
		t.Fatal(code)
	}
	if st := e.status(); st.Runtime.Code != CodeCircuit || !st.Runtime.Until.Equal(e.clock.Now().Add(circuitOpen)) {
		t.Fatalf("试探失败应再熔断：%+v", st.Runtime)
	}
	e.clock.Advance(circuitOpen)
	e.model.answer(intentJSON("flow"))
	if _, ok, code := e.recognize("今儿一共出了多少单呀"); !ok || code != "" {
		t.Fatalf("试探成功：%v %s", ok, code)
	}
	if st := e.status(); st.Runtime.State != RuntimeOK {
		t.Fatalf("应恢复：%+v", st.Runtime)
	}

	// 隔得久的失败不攒；中间成功一次清零；400（多半是这一句的问题）不算。
	e.model.set(status(503, ``))
	e.recognize("今儿一共出了多少单呀")
	e.recognize("今儿一共出了多少单呀")
	e.clock.Advance(circuitWindow)
	e.recognize("今儿一共出了多少单呀")
	if st := e.status(); st.Runtime.State != RuntimeOK {
		t.Fatalf("隔了 1 分钟的失败不该熔断：%+v", st.Runtime)
	}
	e.model.set(status(400, `{"error":{"message":"Content Exists Risk"}}`))
	if _, _, code := e.recognize("今儿一共出了多少单呀"); code != CodeUnsupported {
		t.Fatal(code)
	}
	e.model.set(status(503, ``))
	e.recognize("今儿一共出了多少单呀")
	if st := e.status(); st.Runtime.State != RuntimeOK {
		t.Fatalf("400 清零了连续失败：%+v", st.Runtime)
	}
}

// 超时取配置的超时和 ctx 剩余时间里小的；超时算失败（暂不可用）。
func TestTimeouts(t *testing.T) {
	e := newEnv(t)
	e.ready()
	e.mustSave(Input{TimeoutSeconds: ptr(1)})
	e.model.answer(intentJSON("flow"))
	if res, _ := e.svc.Test(e.ctx, e.revision(), e.admin); !res.OK {
		t.Fatal(res)
	}
	e.mustSave(Input{Enabled: ptr(true)})
	// 假服务一直不回，阻塞在测试自己的 channel 上（测试结束时关掉），然后直接断开、什么都不写。不能阻塞在 r.Context().Done()
	// 上：客户端到时限取消后它随之返回，服务端会补写一个空包体的 200，客户端偶尔会先收到它（b143：CI 的竞态检测里撞到过）。
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	e.model.set(func(http.ResponseWriter, *http.Request, []byte) {
		<-stop
		panic(http.ErrAbortHandler)
	})
	start := time.Now()
	if _, _, code := e.recognize("今儿一共出了多少单呀"); code != CodeTimeout || time.Since(start) > 5*time.Second {
		t.Fatalf("配置的超时：%s %v", code, time.Since(start))
	}
	e.svc.rt = runtimeState{}
	ctx, cancel := context.WithTimeout(e.ctx, 150*time.Millisecond)
	defer cancel()
	start = time.Now()
	_, _, err := e.svc.Recognize(ctx, input("今儿一共出了多少单呀"))
	var ue *UnavailableError
	if !errors.As(err, &ue) || ue.Code != CodeTimeout || time.Since(start) > 900*time.Millisecond {
		t.Fatalf("ctx 剩余时间更短：%v %v", err, time.Since(start))
	}
}

// b143：自己的时限到了之后收到的回复一律算超时，不看包体和状态码——假服务在客户端时限到点后立刻回一个空包体的 200（同客户端
// 取消后服务端补写的那种），不管客户端先看到取消还是先收到它，结果都是 timeout，不是 bad_response。
func TestReplyAfterDeadlineIsTimeout(t *testing.T) {
	e := newEnv(t)
	e.ready()
	e.mustSave(Input{TimeoutSeconds: ptr(5)})
	e.model.answer(intentJSON("flow"))
	if res, _ := e.svc.Test(e.ctx, e.revision(), e.admin); !res.OK {
		t.Fatal(res)
	}
	e.mustSave(Input{Enabled: ptr(true)})
	var until atomic.Int64 // 这一次客户端的截止时刻（UnixNano）
	e.model.set(func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		time.Sleep(time.Until(time.Unix(0, until.Load())))
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusOK)
	})
	for i := range 20 {
		e.svc.rt = runtimeState{}
		ctx, cancel := context.WithTimeout(e.ctx, 80*time.Millisecond)
		d, _ := ctx.Deadline()
		until.Store(d.UnixNano())
		_, _, err := e.svc.Recognize(ctx, input("今儿一共出了多少单呀"))
		cancel()
		var ue *UnavailableError
		if !errors.As(err, &ue) || ue.Code != CodeTimeout {
			t.Fatalf("第 %d 次：%v", i+1, err)
		}
	}
	// 时限已过（ctx 已取消，或者截止时刻已到、取消还没传过来）时直接判超时。
	past, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Millisecond))
	defer cancel()
	if !expired(past) {
		t.Error("截止时刻已过")
	}
	if expired(context.Background()) || expired(e.ctx) {
		t.Error("没有截止时刻的不算")
	}
}

// 全站同时最多 2 个在途：占满时不排队，直接暂不可用、不出网；测试连接不占名额。
func TestInFlightLimit(t *testing.T) {
	e := newEnv(t)
	e.ready()
	release := make(chan struct{})
	var entered atomic.Int64
	e.model.set(func(w http.ResponseWriter, _ *http.Request, body []byte) {
		if !strings.Contains(string(body), testText) {
			entered.Add(1)
			<-release
		}
		writeCompletion(w, intentJSON("flow"), "stop")
	})
	var wg sync.WaitGroup
	results := make(chan bool, MaxInFlight)
	for range MaxInFlight {
		wg.Go(func() {
			_, ok, _ := e.svc.Recognize(e.ctx, input("今儿一共出了多少单呀"))
			results <- ok
		})
	}
	for entered.Load() < MaxInFlight {
		time.Sleep(5 * time.Millisecond)
	}
	calls := e.model.calls.Load()
	if _, _, code := e.recognize("今儿一共出了多少单呀"); code != CodeLocalLimit || e.model.calls.Load() != calls {
		t.Fatalf("占满：%s", code)
	}
	if res, err := e.svc.Test(e.ctx, e.revision(), e.admin); err != nil || !res.OK {
		t.Fatalf("测试连接不占名额：%+v %v", res, err)
	}
	close(release)
	wg.Wait()
	close(results)
	for ok := range results {
		if !ok {
			t.Fatal("在途的应照常完成")
		}
	}
	if _, ok, _ := e.recognize("今儿一共出了多少单呀"); !ok {
		t.Fatal("名额应已还回")
	}
}

// 调用期间配置换了代：结果属于旧配置，不用。
func TestResultOfAnOldProfileIsDropped(t *testing.T) {
	e := newEnv(t)
	e.ready()
	e.model.set(func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		e.exec(`UPDATE qq_ai SET enabled = 0, profile = profile + 1, revision = revision + 1`)
		writeCompletion(w, intentJSON("flow"), "stop")
	})
	if _, ok, code := e.recognize("今儿一共出了多少单呀"); ok || code != "" {
		t.Fatalf("%v %s", ok, code)
	}
}

// 出站检查：域名解析到内网、本机、元数据地址（或者混着这些地址）就整体不连，对方收不到请求，配置暂停；解析不了是 dns；
// 证书不对是 tls；正式的拨号器在套接字上再挡一遍；不跟随跳转（跳转的目标收不到请求）。
func TestOutboundGuard(t *testing.T) {
	for _, c := range []struct {
		addrs []string
		err   error
		code  string
	}{
		{[]string{"127.0.0.1"}, nil, CodeBlockedAddress},
		{[]string{fakePublicIP.String(), "10.0.0.8"}, nil, CodeBlockedAddress},
		{[]string{"169.254.169.254"}, nil, CodeBlockedAddress},
		{[]string{"::ffff:192.168.1.1"}, nil, CodeBlockedAddress},
		{[]string{"203.0.113.9"}, nil, CodeBlockedAddress},
		{nil, nil, CodeDNS},
		{nil, errors.New("no such host"), CodeDNS},
	} {
		e := newEnv(t)
		e.ready()
		calls := e.model.calls.Load()
		e.svc.Resolve = func(context.Context, string) ([]netip.Addr, error) {
			var out []netip.Addr
			for _, a := range c.addrs {
				out = append(out, netip.MustParseAddr(a))
			}
			return out, c.err
		}
		e.svc.Dial = nil // 正式的拨号器（检查都在它前面）
		e.svc.dropTransport()
		if _, _, code := e.recognize("今儿一共出了多少单呀"); code != c.code || e.model.calls.Load() != calls {
			t.Fatalf("%v：%s，请求 %d", c.addrs, code, e.model.calls.Load()-calls)
		}
	}
	// 正式的拨号器：就算解析的那一步被绕过，套接字上也连不上本机。
	e := newEnv(t)
	port, _ := strconv.Atoi(e.model.srv.URL[strings.LastIndex(e.model.srv.URL, ":")+1:])
	e.svc.Dial = nil
	if _, err := e.svc.dialIP(e.ctx, netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(port))); !errors.Is(err, egress.ErrBlocked) ||
		e.model.calls.Load() != 0 {
		t.Fatalf("套接字上的检查：%v", err)
	}
	// 证书不对：tls。
	e = newEnv(t)
	e.ready()
	e.svc.RootCAs = nil
	e.svc.dropTransport()
	calls := e.model.calls.Load()
	if _, _, code := e.recognize("今儿一共出了多少单呀"); code != CodeTLS || e.model.calls.Load() != calls {
		t.Fatalf("证书：%s", code)
	}
	// 跳转：不跟随。
	e = newEnv(t)
	e.ready()
	var elsewhere atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	e.model.set(func(w http.ResponseWriter, r *http.Request, _ []byte) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	})
	if _, _, code := e.recognize("今儿一共出了多少单呀"); code != CodeRedirect || elsewhere.Load() != 0 {
		t.Fatalf("跳转：%s %d", code, elsewhere.Load())
	}
}

// 密钥、原话、组件名、上游的回答和错误原文都不出现在返回的错误、状态、审计里（上游故意把它们回显在错误正文和响应头里）。
func TestSecretsAndTextStayInside(t *testing.T) {
	e := newEnv(t)
	e.ready()
	const text = "风铃小径卖得咋样哇咔咔"
	echo := func(code int) func(http.ResponseWriter, *http.Request, []byte) {
		return func(w http.ResponseWriter, r *http.Request, body []byte) {
			w.Header().Set("X-Echo", r.Header.Get("Authorization"))
			w.WriteHeader(code)
			_, _ = fmt.Fprintf(w, `{"error":{"message":"bad key %s for %s","code":"%s"}}`, r.Header.Get("Authorization"), body, testKey)
		}
	}
	var seen []string
	for _, code := range []int{400, 401, 429, 500} {
		e.svc.rt = runtimeState{}
		e.model.set(echo(code))
		_, _, err := e.svc.Recognize(e.ctx, input(text))
		if err == nil {
			t.Fatalf("%d 应出错", code)
		}
		seen = append(seen, err.Error())
		st := e.status()
		seen = append(seen, fmt.Sprintf("%+v", st.Runtime), fmt.Sprintf("%+v", st.Counts))
	}
	e.svc.tests = map[int64][]time.Time{}
	e.model.set(echo(401))
	res, _ := e.svc.Test(e.ctx, e.revision(), e.admin)
	seen = append(seen, fmt.Sprintf("%+v", res), fmt.Sprintf("%+v", e.status().LastTest))
	rows, _ := e.conn.Query(`SELECT COALESCE(detail, '') FROM audit_log`)
	for rows.Next() {
		var d string
		_ = rows.Scan(&d)
		seen = append(seen, d)
	}
	rows.Close()
	all := strings.Join(seen, "\n")
	for _, leak := range []string{testKey, "MARKED", text, "哇咔咔", "风铃小径", "雨后", "bad key", SystemPrompt[:30], "/v1/chat/completions"} {
		if strings.Contains(all, leak) {
			t.Fatalf("不该出现 %q：\n%s", leak, all)
		}
	}
}
