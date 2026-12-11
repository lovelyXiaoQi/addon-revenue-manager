package qqbot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 本文件是几处问题的复现：原来的实验改成断言正确的行为。

// 7：READY 的 Handler 失败时什么都不公布（恢复点、在线、Gap），下一条连接重新 Identify。
func TestReadyPublishedOnlyAfterHandler(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	h := newHarness(t, nil)
	h.rec.fn = func(ev *Event) error {
		if ev.Type == EventReady && fail.Load() {
			return errors.New("落不了库")
		}
		return nil
	}
	h.start(t)
	sc := h.gw.next(t)
	sc.handshake(t, 45000, readyFrame("session-A", 1))
	sc.waitClosed(t)
	if rp := h.s.ResumePoint(); rp != nil {
		t.Fatalf("Handler 失败不该有恢复点：%+v", rp)
	}
	if st := h.s.Status(); st.State == StateOnline || !st.LastReady.IsZero() {
		t.Fatalf("Handler 失败不该在线：%+v", st)
	}
	fail.Store(false)
	next := h.gw.next(t)
	if f := next.handshake(t, 45000, readyFrame("session-B", 1)); opOf(f) != 2 {
		t.Fatalf("应重新 Identify：%v", f)
	}
	h.rec.next(t)
	h.waitState(t, StateOnline)
	if rp := h.s.ResumePoint(); rp == nil || rp.SessionID != "session-B" || rp.Seq != 1 {
		t.Fatalf("%+v", rp)
	}
}

// 7：被迫换会话时 READY 处理失败，Gap 留着，等下一个处理成功的 READY 才填。
func TestFailedReplacementReadyKeepsGap(t *testing.T) {
	h := newHarness(t, nil)
	h.start(t)
	sc := h.online(t, "old")
	sc.closeWith(4006)
	failOnce := true
	h.rec.mu.Lock()
	h.rec.fn = func(ev *Event) error {
		if ev.Type == EventReady && failOnce {
			failOnce = false
			return errors.New("落不了库")
		}
		return nil
	}
	h.rec.mu.Unlock()
	h.gw.next(t).handshake(t, 45000, readyFrame("new-1", 1))
	if st := h.s.Status(); st.Gap != nil {
		t.Fatalf("处理失败不该填 Gap：%+v", st.Gap)
	}
	third := h.gw.next(t)
	if f := third.handshake(t, 45000, readyFrame("new-2", 1)); opOf(f) != 2 {
		t.Fatalf("%v", f)
	}
	ev := h.rec.next(t)
	if ev.Ready == nil || !ev.Ready.Replaced || ev.Ready.GapFrom.IsZero() {
		t.Fatalf("%+v", ev.Ready)
	}
	h.waitState(t, StateOnline)
	if st := h.s.Status(); st.Gap == nil {
		t.Fatalf("%+v", st)
	}
}

// 7：同一会话的 READY 再来一次不交出、不把游标倒回去。
func TestDuplicateReadyIsIdempotent(t *testing.T) {
	h := newHarness(t, nil)
	h.start(t)
	sc := h.online(t, "session")
	sc.send(readyFrame("session", 1))
	sc.send(groupAt(3, "m3"))
	if ev := h.rec.next(t); ev.Seq != 3 {
		t.Fatalf("重复的 READY 不该再交出：%s/%d", ev.Type, ev.Seq)
	}
	if got := strings.Join(h.rec.types(), " "); got != "READY/1 GROUP_AT_MESSAGE_CREATE/2 GROUP_AT_MESSAGE_CREATE/3" {
		t.Errorf("%s", got)
	}
	if rp := h.waitPoint(t, 3); rp.Seq != 3 {
		t.Errorf("游标被倒回：%+v", rp)
	}
	if st := h.s.Status(); st.Duplicates != 1 {
		t.Errorf("%+v", st)
	}
	// 另一个会话的 READY 在已上线的连接上：协议错误，断开
	sc.send(readyFrame("other", 9))
	sc.waitClosed(t)
	if f := h.gw.next(t).handshake(t, 45000, ""); opOf(f) != 6 || dOf(f)["session_id"] != "session" {
		t.Fatalf("%v", f)
	}
}

// 8：新建的会话收到 RESUMED 是协议错误，不算上线。
func TestHandshakePhaseMismatch(t *testing.T) {
	h := newHarness(t, nil)
	h.start(t)
	sc := h.gw.next(t)
	sc.handshake(t, 45000, `{"op":0,"s":1,"t":"RESUMED","d":""}`)
	sc.waitClosed(t)
	if st, rp := h.s.Status(), h.s.ResumePoint(); st.State == StateOnline || rp != nil || len(h.rec.types()) != 0 {
		t.Fatalf("%+v %+v %v", st, rp, h.rec.types())
	}
	if !waitTrace(h, func(tr Trace) bool { return tr.Kind == TraceClosed && tr.Value == "新建的会话收到了 RESUMED" }) {
		t.Errorf("%+v", h.traces.all())
	}
}

// 8：新建会话的握手截止不被别的事件延长（评审：只发普通事件、不发 READY，连接一直挂着）。
func TestIdentifyDeadlineNotExtendedByEvents(t *testing.T) {
	h := newHarness(t, nil)
	h.s.handshakeTimeout = 150 * time.Millisecond
	h.start(t)
	sc := h.gw.next(t)
	sc.setAutoAck(true)
	sc.handshake(t, 45000, "")
	start := time.Now()
	stop := make(chan struct{})
	go func() {
		for s := 1; ; s++ {
			select {
			case <-stop:
				return
			case <-time.After(30 * time.Millisecond):
				sc.send(groupAt(s, fmt.Sprintf("m%d", s)))
			}
		}
	}()
	sc.waitClosed(t)
	close(stop)
	if el := time.Since(start); el > 5*time.Second { // 截止 150 ms；不修的话会一直被延长到 waitClosed 超时（上限放宽：机器忙时调度慢）
		t.Fatalf("握手截止被事件延长了：%s", el)
	}
	if st := h.s.Status(); st.State == StateOnline || h.s.ResumePoint() != nil {
		t.Fatalf("%+v", st)
	}
}

// 8：恢复补发有进展时续等，但总共不超过 4 个截止。
func TestResumeDeadlineExtensionIsCapped(t *testing.T) {
	h := newHarness(t, nil)
	h.s.handshakeTimeout = 100 * time.Millisecond
	h.start(t)
	sc := h.online(t, "session-A")
	sc.drop()
	next := h.gw.next(t)
	next.setAutoAck(true)
	next.handshake(t, 45000, "")
	start := time.Now()
	stop := make(chan struct{})
	go func() {
		for s := 3; ; s++ {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
				next.send(groupAt(s, fmt.Sprintf("m%d", s)))
			}
		}
	}()
	next.waitClosed(t)
	close(stop)
	// 上限 4 × 100 ms（从鉴权算）；不封顶的话会一直续到 waitClosed 超时
	if el := time.Since(start); el < 250*time.Millisecond || el > 5*time.Second { // 上限放宽：机器忙时调度慢
		t.Fatalf("续等的总时长：%s", el)
	}
}

// 6：两个 Stream 共用一份记账：检查和预扣在同一把锁里，剩 11、保留 10 时只有一个能拨。
func TestSharedLedgerReservesAtomically(t *testing.T) {
	h := newHarness(t, nil)
	now := h.clk.Now()
	led := trustedLedger(h.gw.wsURL(), now, 11)
	led.Total = 100
	setLedger(t, h.quota, led)
	b := NewStream(h.s.c, h.s.opts)
	var wg sync.WaitGroup
	var ok atomic.Int32
	for _, s := range []*Stream{h.s, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := s.reserve(context.Background(), &supervisor{}, now)
			if err != nil {
				t.Error(err)
			}
			if r.ok {
				ok.Add(1)
			} else if r.why != waitQuota {
				t.Errorf("另一个应等配额：%+v", r)
			}
		}()
	}
	wg.Wait()
	if q := h.quota.Snapshot(); ok.Load() != 1 || q.Remaining != 10 || len(q.Dials) != 1 {
		t.Fatalf("预扣 %d 次，记账 %+v", ok.Load(), q)
	}
}

// 6：旧的 Stream 拿最新的记账做决定（不再用自己缓存的那份）。
func TestStreamSeesLatestLedger(t *testing.T) {
	h := newHarness(t, nil)
	now := h.clk.Now()
	setLedger(t, h.quota, trustedLedger(h.gw.wsURL(), now, 13))
	b := NewStream(h.s.c, h.s.opts)
	if r, _ := h.s.reserve(context.Background(), &supervisor{}, now); !r.ok {
		t.Fatal(r)
	}
	if r, _ := b.reserve(context.Background(), &supervisor{}, now.Add(6*time.Second)); !r.ok {
		t.Fatal(r)
	}
	if r, _ := h.s.reserve(context.Background(), &supervisor{}, now.Add(12*time.Second)); !r.ok {
		t.Fatal(r)
	}
	if q := h.quota.Snapshot(); q.Remaining != 10 || len(q.Dials) != 3 {
		t.Fatalf("%+v", q)
	}
	if st := h.s.Status(); st.SessionsRemaining != 10 {
		t.Fatalf("%+v", st)
	}
}

// 6：reset_after 不合规：一小时后再查，但那时不当成已经重置（本地的预扣不被抹掉）；合规的重置到了才以腾讯为准。
func TestInvalidResetAfterIsNotAReset(t *testing.T) {
	now := time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC)
	g := &Gateway{URL: "wss://api.bot.qq.com/websocket/", SessionsTotal: 100, SessionsRemaining: 20, MaxConcurrency: 1, ResetAfter: -1}
	b := quotaBook{}
	b.apply(g, now)
	if b.ResetKnown || !b.RecheckAt.Equal(now.Add(time.Hour)) || b.Remaining != 20 {
		t.Fatalf("%+v", b)
	}
	b.Dials = append(b.Dials, now.Add(time.Minute))
	b.Remaining = 10
	b.apply(g, now.Add(time.Hour))
	if b.Remaining != 10 {
		t.Fatalf("一小时后重查不该把剩余抬回 20：%d", b.Remaining)
	}
	g.ResetAfter = 2 * time.Hour
	b.apply(g, now.Add(time.Hour))
	if !b.ResetKnown || b.Remaining != 10 {
		t.Fatalf("%+v", b)
	}
	b.apply(g, now.Add(4*time.Hour)) // 可信的重置时刻过了
	if b.Remaining != 20 {
		t.Fatalf("重置之后以腾讯为准：%d", b.Remaining)
	}
	// 不合规的样本不记
	for _, bad := range []*Gateway{
		{URL: g.URL, SessionsTotal: 100, SessionsRemaining: 101, MaxConcurrency: 1},
		{URL: g.URL, SessionsTotal: 0, SessionsRemaining: 0, MaxConcurrency: 1},
		{URL: g.URL, SessionsTotal: 10, SessionsRemaining: -1, MaxConcurrency: 1},
		{URL: g.URL, SessionsTotal: 10, SessionsRemaining: 5, MaxConcurrency: 0},
	} {
		if err := RecordGateway(context.Background(), &MemoryQuota{}, testAppID, bad, now); err == nil {
			t.Errorf("%+v 应不合规", bad)
		}
	}
}

// 4、6：记账里缓存的地址也要过校验：明文 ws:// 不可信，重新取样。
func TestCachedGatewayIsRevalidated(t *testing.T) {
	h := newHarness(t, nil)
	led := trustedLedger("ws://127.0.0.1:1/websocket/", h.clk.Now(), 50)
	setLedger(t, h.quota, led)
	h.start(t)
	h.gw.next(t)
	if _, calls := h.gw.counts(); calls != 1 {
		t.Fatalf("缓存的地址不合规时应重新取样：%d", calls)
	}
}

func TestValidGatewayURL(t *testing.T) {
	for raw, want := range map[string]bool{
		"wss://api.bot.qq.com/websocket/":      true,
		"wss://api.sgroup.qq.com/websocket":    true,
		"wss://API.BOT.QQ.COM:443/websocket/":  true,
		"ws://api.bot.qq.com/websocket/":       false,
		"https://api.bot.qq.com/websocket/":    false,
		"wss://evilqq.com/websocket/":          false,
		"wss://qq.com.example.com/":            false,
		"wss://qq.com/":                        false,
		"wss://user:pw@api.bot.qq.com/":        false,
		"wss://api.bot.qq.com:8443/websocket/": false,
		"wss://127.0.0.1/websocket/":           false,
		"wss:api.bot.qq.com":                   false,
		"":                                     false,
	} {
		if got := ValidGatewayURL(raw); got != want {
			t.Errorf("%q：%v", raw, got)
		}
	}
	// 生产的默认校验不放行本机的假网关：进终态，不拨号
	h := newHarness(t, func(o *StreamOptions) { o.AllowGateway = nil })
	h.start(t)
	h.waitDone(t)
	if st := h.s.Status(); st.State != StateTerminal || st.Reason != "网关地址不是腾讯的 wss 地址" {
		t.Fatalf("%+v", st)
	}
	h.gw.noConn(t, 50*time.Millisecond)
}

// 4：换凭证、发消息、取网关、WebSocket 拨号都不跟随重定向；被指去的地方一次也没被请求。
func TestNoRedirects(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		io.WriteString(w, `{"access_token":"T","expires_in":7200,"id":"x","url":"wss://127.0.0.1/"}`)
	}))
	defer target.Close()
	for _, code := range []int{301, 302, 307, 308} {
		redirect := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+r.URL.Path, code)
		}))
		c := New(testAppID, testSecret)
		c.HTTP = redirect.Client()
		c.APIBase, c.TokenURL = redirect.URL, redirect.URL+"/app/getAppAccessToken"
		if _, err := c.RenewToken(context.Background()); KindOf(err) != KindRedirect {
			t.Errorf("%d 换凭证：%v", code, err)
		}
		c.mu.Lock()
		c.token, c.renewAt = "TOKEN", time.Now().Add(time.Hour)
		c.mu.Unlock()
		if _, err := c.SendGroup(context.Background(), "G1", Message{Content: "x"}); KindOf(err) != KindRedirect {
			t.Errorf("%d 发消息：%v", code, err)
		}
		if _, err := c.GatewayBot(context.Background()); KindOf(err) != KindRedirect {
			t.Errorf("%d 取网关：%v", code, err)
		}
		redirect.Close()
	}
	// 长连接拨号被重定向
	h := newHarness(t, nil)
	redirect := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/websocket/", http.StatusFound)
	}))
	defer redirect.Close()
	h.gw.set(func(g *fakeGateway) {
		g.gatewayReply = func(int) string {
			return fmt.Sprintf(`{"url":"wss://%s/websocket/","session_start_limit":{"total":1000,"remaining":99,"reset_after":1000000,"max_concurrency":1}}`,
				strings.TrimPrefix(redirect.URL, "https://"))
		}
	})
	h.start(t)
	found := waitTrace(h, func(tr Trace) bool {
		return tr.Kind == TraceDialFailed && tr.Value == "连接网关失败：重定向（没有跟随）"
	})
	h.s.Stop()
	if !found || hits.Load() != 0 {
		t.Fatalf("跟随了重定向：hits=%d %+v", hits.Load(), h.traces.all())
	}
}

// 5：几个 Stream 共用一个建连上限；用完进终态，后来的 Stream 一次也不拨。
func TestDialBudgetIsSharedAndFinal(t *testing.T) {
	budget := NewDialBudget(2)
	h := newHarness(t, func(o *StreamOptions) { o.Budget = budget })
	h.start(t)
	h.gw.next(t).drop()
	h.gw.next(t).drop()
	h.waitDone(t)
	if st := h.s.Status(); st.State != StateTerminal || st.Reason != ReasonDialBudget || budget.Used() != 2 {
		t.Fatalf("%+v used=%d", st, budget.Used())
	}
	b := NewStream(h.s.c, h.s.opts)
	if err := b.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-b.Done()
	h.gw.noConn(t, 50*time.Millisecond)
	if st := b.Status(); st.Reason != ReasonDialBudget {
		t.Fatalf("%+v", st)
	}
}

// 11：2xx 但没有消息编号：不算发出去了（结果待核）。
func TestSendWithoutReceiptIsUnconfirmed(t *testing.T) {
	for _, reply := range []string{`{}`, `{"id":""}`, `{"id":"a b"}`} {
		f, c, _, _ := newTestClient(t)
		f.answer(200, reply)
		if _, err := c.SendGroup(context.Background(), "G1", Message{Content: "x"}); KindOf(err) != KindUnconfirmed {
			t.Errorf("%s：%v", reply, err)
		}
	}
}

// 2：网络错误只归成固定的几类，不带地址和原文。
func TestNetworkClassHasNoDetails(t *testing.T) {
	cases := map[string]error{
		"超时":     &net.OpError{Op: "dial", Net: "tcp", Err: timeoutErr{}},
		"域名解析失败": &net.DNSError{Name: "private-host.invalid", Err: "no such host"},
		"已取消":    context.Canceled,
		"连接被关闭":  io.ErrUnexpectedEOF,
		"其他网络错误": errors.New("dial tcp 10.1.2.3:443: unreachable"),
	}
	for want, err := range cases {
		if got := NetworkClass(err); got != want {
			t.Errorf("%v：%s", err, got)
		}
	}
	f, c, _, srv := newTestClient(t)
	_ = f
	srv.Close()
	_, err := c.RenewToken(context.Background())
	if got := NetworkClass(err); strings.Contains(got, "127.0.0.1") || got == "" {
		t.Errorf("%s", got)
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout 10.1.2.3" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// 13：在 Handler、OnState 里调 Stop 不会等自己；守约（看 ctx）的 Handler 让 Stop 及时返回。
func TestStopFromCallbacks(t *testing.T) {
	var h *harness
	returned := make(chan struct{})
	h = newHarness(t, nil)
	h.rec.fn = func(ev *Event) error {
		if ev.Seq == 2 {
			h.s.Stop() // 自己的回调里：只发停止请求
			close(returned)
		}
		return nil
	}
	h.start(t)
	sc := h.gw.next(t)
	sc.handshake(t, 45000, readyFrame("s", 1))
	sc.send(groupAt(2, "m2"))
	select {
	case <-returned:
	case <-time.After(waitLimit):
		t.Fatal("Handler 里调 Stop 卡住了")
	}
	h.waitDone(t)

	h2 := newHarness(t, nil)
	var once sync.Once
	h2.s.opts.OnState = func(st Status) {
		if st.State == StateOnline {
			once.Do(func() { h2.s.Stop() })
		}
	}
	h2.start(t)
	h2.gw.next(t).handshake(t, 45000, readyFrame("s", 1))
	h2.waitDone(t)

	// Handler 守约：ctx 取消就返回，Stop 不会一直等
	entered := make(chan struct{})
	h3 := newHarness(t, func(o *StreamOptions) {
		o.Handler = func(ctx context.Context, ev *Event) error {
			close(entered)
			<-ctx.Done()
			return ctx.Err()
		}
	})
	h3.start(t)
	h3.gw.next(t).handshake(t, 45000, readyFrame("s", 1))
	<-entered
	done := make(chan struct{})
	go func() { h3.s.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(waitLimit):
		t.Fatal("Stop 等不到守约的 Handler")
	}
	// RequestStop 不等
	h4 := newHarness(t, nil)
	h4.start(t)
	h4.s.RequestStop()
	h4.waitDone(t)
}

// 14：s 倒退的事件不让心跳的 d 变小。
func TestRegressionDoesNotLowerHeartbeatSeq(t *testing.T) {
	h := newHarness(t, nil)
	h.start(t)
	sc := h.gw.next(t)
	sc.setAutoAck(true)
	sc.handshake(t, beatSlack, readyFrame("s", 1))
	h.rec.next(t)
	sc.send(groupAt(5, "m5"))
	h.rec.next(t)
	sc.send(`{"op":0,"id":"ev-x","s":3,"t":"GROUP_ADD_ROBOT","d":{"group_openid":"g1"}}`)
	h.rec.next(t)
	for len(sc.beats) > 0 { // 倒退之前的心跳不算
		<-sc.beats
	}
	for range 2 {
		if b := sc.beat(t); b != `{"op":1,"d":5}` {
			t.Fatalf("%s", b)
		}
	}
}

// 14：chat_type 类型不对算场景冲突；编号是数字的不收；互动的 version 缺省为 1；序号不在 1～上限算过期。
func TestTypeConflictsAreNotMissing(t *testing.T) {
	ev, _ := ParseDispatch([]byte(`{"op":0,"t":"INTERACTION_CREATE","d":{"id":"fixture","type":11,"scene":"group","chat_type":{}}}`), time.Now())
	if ev.Interaction.SceneConsistent() || !ev.Interaction.ChatTypeBad || ev.Interaction.Version != 1 {
		t.Fatalf("%+v", ev.Interaction)
	}
	ev, _ = ParseDispatch([]byte(`{"op":0,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":12345678901234567890,"group_openid":123,"author":{"member_openid":"u"},"content":"x"}}`), time.Now())
	if ev.Message.ID != "" || ev.Message.GroupOpenID != "" {
		t.Fatalf("数字编号不该收：%+v", ev.Message)
	}
	if _, ok := ev.ReplyAnchor(); ok {
		t.Fatal("缺编号不能回复")
	}
	ev, _ = ParseDispatch([]byte(`{"op":0,"t":"INTERACTION_CREATE","d":{"id":"i","type":13,"version":2,"data":{"resolved":{"message_scene":{"ext":["msg_idx=1","ref_msg_idx=2"]}}}}}`), time.Now())
	if ev.Interaction.Version != 2 || strings.Join(ev.Interaction.ResolvedExtKeys, ",") != "msg_idx,ref_msg_idx" {
		t.Fatalf("%+v", ev.Interaction)
	}
	a := ReplyAnchor{Deadline: time.Now().Add(time.Hour), MaxReplies: 5}
	if !a.Expired(time.Now(), 0) || !a.Expired(time.Now(), -1) || a.Expired(time.Now(), 1) {
		t.Fatal("序号边界")
	}
	ev.AppID = "app-1"
	ev.ID = "e"
	if !strings.HasPrefix(ev.Key(), "app-1\x00") {
		t.Fatal("去重键要带 AppID")
	}
}

// waitTrace 等一条满足 match 的 Trace（最多 waitLimit）。
func waitTrace(h *harness, match func(Trace) bool) bool {
	deadline := time.Now().Add(waitLimit)
	for time.Now().Before(deadline) {
		for _, tr := range h.traces.all() {
			if match(tr) {
				return true
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// ───────────────────────── 第二轮 ─────────────────────────

// 第 3 条：首次建会话没走完握手（没 Hello、没鉴权、没 READY）之前不报在线、不交业务事件。
func TestFirstHandshakeIncompleteDeliversNothing(t *testing.T) {
	// 没有 Hello、没发鉴权就来了 READY：协议错误，不在线、没有恢复点、Handler 什么也没收到
	h := newHarness(t, nil)
	h.start(t)
	sc := h.gw.next(t)
	sc.send(readyFrame("early", 1))
	sc.send(groupAt(2, "m2"))
	sc.waitClosed(t)
	if st, rp := h.s.Status(), h.s.ResumePoint(); st.State == StateOnline || rp != nil || len(h.rec.types()) != 0 {
		t.Fatalf("没 Hello 就在线了：%+v %+v %v", st, rp, h.rec.types())
	}
	if !waitTrace(h, func(tr Trace) bool { return tr.Kind == TraceClosed && tr.Value == "鉴权之前收到了 READY" }) {
		t.Errorf("%+v", h.traces.all())
	}
	// 发了 Identify、READY 之前的业务事件：不交出；READY 之后才交
	h2 := newHarness(t, nil)
	h2.start(t)
	sc = h2.gw.next(t)
	sc.setAutoAck(true)
	sc.handshake(t, 45000, "")
	sc.send(groupAt(1, "before"))
	// 早到的事件是派发泵处理到它时才计数：等计数到了再断言（不按固定的 100 毫秒）；之后确认它没交给 Handler。
	if st := h2.waitStatus(t, "早到的事件计数", func(st Status) bool { return st.Early == 1 }); st.State == StateOnline {
		t.Fatalf("%+v", st)
	}
	h2.rec.none(t, 100*time.Millisecond)
	sc.send(readyFrame("s", 2))
	if ev := h2.rec.next(t); ev.Type != EventReady {
		t.Fatalf("%+v", ev)
	}
	sc.send(groupAt(3, "after"))
	if ev := h2.rec.next(t); ev.Seq != 3 {
		t.Fatalf("%+v", ev)
	}
}

// 第 3 条：恢复时收到新会话的 READY：接受新会话、记下可能漏收的时段，不拿旧会话反复重试到进终态。
func TestResumeAcceptsReplacementReady(t *testing.T) {
	h := newHarness(t, nil)
	h.start(t)
	old := h.online(t, "old")
	old.drop()
	next := h.gw.next(t)
	next.setAutoAck(true)
	if f := next.handshake(t, 45000, readyFrame("fresh", 1)); opOf(f) != 6 || dOf(f)["session_id"] != "old" {
		t.Fatalf("%v", f)
	}
	ev := h.rec.next(t)
	if ev.Type != EventReady || ev.Ready == nil || !ev.Ready.Replaced || ev.Ready.GapFrom.IsZero() {
		t.Fatalf("应按会话被换了处理：%+v", ev.Ready)
	}
	st := h.waitState(t, StateOnline)
	if rp := h.s.ResumePoint(); rp.SessionID != "fresh" || st.Gap == nil {
		t.Fatalf("%+v %+v", rp, st)
	}
	// 之后再断：用新会话恢复，不回到旧会话
	next.drop()
	if f := h.gw.next(t).handshake(t, 45000, ""); opOf(f) != 6 || dOf(f)["session_id"] != "fresh" {
		t.Fatalf("%v", f)
	}
}

// 第 2 条：长连接升级（握手）回 HTTP 429：停下，不再拨号。
func TestUpgrade429StopsDialing(t *testing.T) {
	var attempts atomic.Int32
	h := newHarness(t, func(o *StreamOptions) { o.Budget = NewDialBudget(6) })
	base := h.s.c.HTTP.Transport
	h.s.c.HTTP.Transport = roundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/websocket/" {
			attempts.Add(1)
			return &http.Response{StatusCode: 429, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
		}
		return base.RoundTrip(r)
	})
	h.start(t)
	h.waitDone(t)
	if st := h.s.Status(); attempts.Load() != 1 || st.State != StateTerminal || st.Reason != "连接网关被限频（HTTP 429）" {
		t.Fatalf("升级 429 之后又拨了：%d 次，%+v", attempts.Load(), st)
	}
	// 升级被拒（401）连续两次停
	var refused atomic.Int32
	h2 := newHarness(t, nil)
	base = h2.s.c.HTTP.Transport
	h2.s.c.HTTP.Transport = roundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/websocket/" {
			refused.Add(1)
			return &http.Response{StatusCode: 401, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
		}
		return base.RoundTrip(r)
	})
	h2.start(t)
	h2.waitDone(t)
	if refused.Load() != 2 || !strings.Contains(h2.s.Status().Reason, "HTTP 401") {
		t.Fatalf("%d %+v", refused.Load(), h2.s.Status())
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// 第 8 条：两个长连接抢最后一个拨号名额：上限和会话记账在同一次决定里成立，不会多扣一次账。
func TestLastDialSlotDebitsOnce(t *testing.T) {
	h := newHarness(t, nil)
	now := h.clk.Now()
	led := trustedLedger(h.gw.wsURL(), now, 100)
	led.Total = 1000
	setLedger(t, h.quota, led)
	budget := NewDialBudget(1)
	opts := h.s.opts
	opts.Budget = budget
	a, b := NewStream(h.s.c, opts), NewStream(h.s.c, opts)
	ra, _ := a.reserve(context.Background(), &supervisor{}, now)
	rb, _ := b.reserve(context.Background(), &supervisor{}, now.Add(6*time.Second))
	if !ra.ok || rb.ok || !rb.budgetOut {
		t.Fatalf("%+v %+v", ra, rb)
	}
	if q := h.quota.Snapshot(); len(q.Dials) != 1 || q.Remaining != 99 || budget.Used() != 1 {
		t.Fatalf("多扣了：%+v used=%d", q, budget.Used())
	}
}

// 第 8 条：连调用凭证都没换到（没有真的去拨号）：把这次的预扣退回去。
func TestTokenFailureRefundsReservation(t *testing.T) {
	budget := NewDialBudget(5)
	h := newHarness(t, func(o *StreamOptions) { o.Budget = budget })
	now := h.clk.Now()
	setLedger(t, h.quota, trustedLedger(h.gw.wsURL(), now, 100))
	h.s.c.mu.Lock()
	h.s.c.token, h.s.c.renewAt = "", time.Time{}
	h.s.c.mu.Unlock()
	h.s.c.HTTP.Transport = roundTripper(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("synthetic token service unavailable")
	})
	if stop := h.s.step(context.Background(), &supervisor{}); stop {
		t.Fatal("不该停")
	}
	if q := h.quota.Snapshot(); len(q.Dials) != 0 || q.Remaining != 100 || budget.Used() != 0 {
		t.Fatalf("没拨号却扣了：%+v used=%d", q, budget.Used())
	}
}

// 第 9 条：协议错误按具体原因分别计数；Hello、READY 反复超时也有同因终止。
func TestFailureCausesAreSpecific(t *testing.T) {
	h := newHarness(t, nil)
	now := h.clk.Now()
	sv := &supervisor{}
	for i, reason := range []string{"READY 里没有 session_id", "Hello 里没有心跳周期", "READY 里没有 session_id", "Hello 里没有心跳周期"} {
		if h.s.decide(sv, connPlan{}, connResult{connEnd: connEnd{kind: endProtocol, reason: reason}, started: now, ended: now}) {
			t.Fatalf("第 %d 次：不同的协议错误不该合在一起数", i+1)
		}
	}
	sv = &supervisor{}
	for i := range maxSameTimeout {
		stop := h.s.decide(sv, connPlan{}, connResult{connEnd: connEnd{kind: endHandshakeTimeout, reason: "等 Hello 超时"}, started: now, ended: now})
		if stop != (i == maxSameTimeout-1) {
			t.Fatalf("第 %d 次 Hello 超时：%v", i+1, stop)
		}
	}
	if st := h.s.Status(); st.Reason != "握手连续超时：等 Hello 超时" {
		t.Fatalf("%+v", st)
	}
	// 两种超时交替：不是同一个原因
	sv = &supervisor{}
	for i := range 2 * maxSameTimeout {
		reason := []string{"等 Hello 超时", "等 READY 超时"}[i%2]
		if h.s.decide(sv, connPlan{}, connResult{connEnd: connEnd{kind: endHandshakeTimeout, reason: reason}, started: now, ended: now}) {
			t.Fatalf("第 %d 次", i+1)
		}
	}
}

// 第 1 条（库这边）：author.bot 类型不对时按“分不清是不是机器人”算。
func TestBotFieldOfWrongType(t *testing.T) {
	for raw, want := range map[string]bool{`"true"`: true, `1`: true, `{}`: true, `null`: false, `false`: false, `true`: true} {
		ev, _ := ParseDispatch([]byte(`{"op":0,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":"m","group_openid":"g","author":{"member_openid":"u","bot":`+raw+`},"content":"x"}}`), time.Now())
		if got := ev.Message.Author.MaybeBot(); got != want {
			t.Errorf("bot=%s：%v", raw, got)
		}
	}
}

// 本轮第 2 条（库这边）：WithGate 的检查点在取得调用凭证之后、请求出门之前调用；它不放行时这次请求不发，原样返回它的错误。
func TestGateRunsAfterTokenBeforeRequest(t *testing.T) {
	f, c, _, _ := newTestClient(t)
	stop := errors.New("已停止")
	var tokensAtGate int
	ctx := WithGate(context.Background(), func() error { tokensAtGate = f.tokens(); return stop })
	if _, err := c.SendGroup(ctx, "G1", Message{Content: "x"}); !errors.Is(err, stop) {
		t.Fatalf("%v", err)
	}
	if _, path, _ := f.last(); tokensAtGate != 1 || path != "" {
		t.Fatalf("检查点应在换完凭证之后、发消息之前：到检查点时换了 %d 次凭证，发出的请求 %s", tokensAtGate, path)
	}
	// 放行时照常发
	ctx = WithGate(context.Background(), func() error { return nil })
	if _, err := c.SendGroup(ctx, "G1", Message{Content: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, path, _ := f.last(); path != "POST /v2/groups/G1/messages" {
		t.Fatal(path)
	}
	// 取凭证的时候 ctx 已经取消了：不发，归成网络类的“已取消”
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.set(func(f *fakeQQ) { f.paths = nil })
	if _, err := c.SendGroup(cctx, "G1", Message{Content: "x"}); KindOf(err) != KindNetwork || NetworkClass(err) != "已取消" {
		t.Fatalf("%v", err)
	}
	if _, path, _ := f.last(); path != "" {
		t.Fatalf("ctx 取消了还发了：%s", path)
	}
}

// heldWrite 把升级之后的第一次写（也就是鉴权）卡住：对端一个字节都收不到，直到 release；fail 时放开后这次写失败。
type heldWrite struct {
	io.ReadWriteCloser
	entered, release chan struct{}
	fail             bool
	once             sync.Once
}

func (h *heldWrite) Write(b []byte) (int, error) {
	first := false
	h.once.Do(func() {
		first = true
		close(h.entered)
		<-h.release
	})
	if first && h.fail {
		return 0, io.ErrClosedPipe
	}
	return h.ReadWriteCloser.Write(b)
}

// 本轮第 3 条：Hello 之后第一次鉴权还没写成功（被对端卡住，对端收到 0 字节）时对端提前发来 READY：不上线、不公布恢复点、
// 不交给 Handler。写失败：连接以“发送鉴权失败”结束，那个 READY 永远不被处理。写成功：之后才读到它，按正常 READY 处理
// （到这时鉴权已经发出）。
func TestReadyBeforeAuthWriteCompletesIsRejected(t *testing.T) {
	for _, fail := range []bool{true, false} {
		h := newHarness(t, nil)
		base := h.s.c.HTTP.Transport
		entered, release := make(chan struct{}), make(chan struct{})
		var released sync.Once
		t.Cleanup(func() { released.Do(func() { close(release) }) })
		var held atomic.Bool
		h.s.c.HTTP.Transport = roundTripper(func(r *http.Request) (*http.Response, error) {
			resp, err := base.RoundTrip(r)
			if err == nil && resp.StatusCode == http.StatusSwitchingProtocols && held.CompareAndSwap(false, true) {
				resp.Body = &heldWrite{ReadWriteCloser: resp.Body.(io.ReadWriteCloser), entered: entered, release: release, fail: fail}
			}
			return resp, err
		})
		h.start(t)
		sc := h.gw.next(t)
		sc.send(`{"op":10,"d":{"heartbeat_interval":45000}}`)
		select {
		case <-entered:
		case <-time.After(waitLimit):
			t.Fatal("鉴权没开始写")
		}
		sc.send(readyFrame("early", 1))
		sc.send(groupAt(2, "m2"))
		deadline := time.Now().Add(300 * time.Millisecond)
		for time.Now().Before(deadline) {
			if st, rp := h.s.Status(), h.s.ResumePoint(); st.State == StateOnline || rp != nil || len(h.rec.types()) != 0 {
				t.Fatalf("鉴权还没写成功就在线了：%+v %+v %v", st, rp, h.rec.types())
			}
			time.Sleep(5 * time.Millisecond)
		}
		released.Do(func() { close(release) })
		if fail {
			if !waitTrace(h, func(tr Trace) bool { return tr.Kind == TraceClosed && tr.Value == "发送鉴权失败" }) {
				t.Errorf("应以发送鉴权失败结束：%+v", h.traces.all())
			}
			if st, rp := h.s.Status(), h.s.ResumePoint(); st.State == StateOnline || rp != nil || len(h.rec.types()) != 0 {
				t.Fatalf("鉴权没写出去却在线了：%+v %+v %v", st, rp, h.rec.types())
			}
			for _, tr := range h.traces.all() {
				if tr.Kind == TraceDispatch && tr.Conn == 1 {
					t.Fatalf("鉴权写完之前读了分发帧：%+v", tr)
				}
			}
			continue
		}
		if ev := h.rec.next(t); ev.Type != EventReady {
			t.Fatalf("%+v", ev)
		}
		h.waitState(t, StateOnline)
	}
}

// 真实探测新见的 40023001（刚建完长连接马上取网关时）：官方错误码页里没有，先归"稍后重试"（限频）。
func TestGatewayFrequencyCodeIsRetryLater(t *testing.T) {
	if k := kindOf(40023001, 200); k != KindRateLimited {
		t.Fatalf("40023001：%s", k)
	}
}
