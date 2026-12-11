package qqchan

// 几处修复：复现用的测试改成断言修好之后的表现，加上每一条修复自己的测试。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"arris/internal/apperr"
	"arris/internal/notify"
	"arris/internal/qqbot"
	"arris/internal/qqcmd"
)

// closeWith 以关闭码 code 关掉现在的长连接（腾讯封禁 4915、下架 4914……）。
func (f *fakeQQ) closeWith(code int) {
	f.mu.Lock()
	c := f.live
	f.live, f.liveSess = nil, nil
	f.mu.Unlock()
	if c != nil {
		_ = c.Close(websocket.StatusCode(code), "closed by fake")
	}
}

func (f *fakeQQ) conns() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.wsConns
}

func (f *fakeQQ) tokens() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tokenN
}

// dials 是库里会话记账的拨号时刻。
func dials(t *testing.T, e *env) []time.Time {
	t.Helper()
	var raw string
	if err := e.conn.QueryRow(`SELECT quota FROM qq_gateway WHERE app_id = ?`, testAppID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var l qqbot.QuotaLedger
	if err := json.Unmarshal([]byte(raw), &l); err != nil {
		t.Fatal(err)
	}
	return l.Dials
}

func (e *env) problem(id int64) (Problem, bool) {
	for _, p := range e.rt.Problems() {
		if p.ID == id {
			return p, true
		}
	}
	return Problem{}, false
}

func (e *env) status() *Status {
	e.t.Helper()
	st, err := e.rt.Status(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	return st
}

// ───────────────────────── F1：qqbot 报来的终态（封禁、下架）让运行时停下 ─────────────────────────

// 长连接被以 4915（封禁）关掉、qqbot 判了终态：运行时不再主动发、不再带出、不再查授权；终态记进库，问题里有长连接终态。
func TestStreamTerminalStopsRuntime(t *testing.T) {
	e := newEnv(t)
	boss := e.user("boss", false)
	e.user("u", false)
	e.target(groupA)
	e.channel()
	e.bind(groupA, memberX, "u")
	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(true) })
	e.configureActive(true)
	e.eventually("已授权", func() bool { return e.grant().State == GrantAllowed })

	e.fake.closeWith(4915)
	e.eventually("终态", func() bool { return e.status().State == qqbot.StateTerminal })
	e.eventually("终态记进库", func() bool {
		return e.count(`SELECT COUNT(*) FROM qq_gateway WHERE app_id = ? AND terminal IS NOT NULL AND terminal_code = 4915`, testAppID) == 1
	})
	q0 := e.fake.queries()
	id := e.post("封禁之后的通知")
	if err := e.rt.RetryActive(e.ctx, Actor{UserID: boss, Username: "boss"}); err != nil {
		t.Fatal(err)
	}
	e.rt.Wake()
	time.Sleep(300 * time.Millisecond)
	if n := len(e.fake.snapshot()); n != 0 {
		t.Fatalf("终态后还发了 %d 条", n)
	}
	if q := e.fake.queries(); q != q0 {
		t.Fatalf("终态后还查授权：%d → %d", q0, q)
	}
	if e.rt.current() != nil {
		t.Fatal("终态后还有当前连接")
	}
	if status, reply, _, _ := e.delivery(id); status != "held" || reply != 0 {
		t.Fatalf("%s %d", status, reply)
	}
	if !e.hasProblem(notify.QQProblemTerminal) {
		t.Fatalf("%+v", e.rt.Problems())
	}
}

// 已经拿着连接的工作 goroutine：换凭证的时候长连接进了终态，请求出门前被挡住（qqbot.WithGate），通知放回去存着。
func TestTerminalBlocksInFlightSend(t *testing.T) {
	e := newEnv(t)
	e.target(groupA)
	e.channel()
	block := make(chan struct{})
	e.fake.set(func(f *fakeQQ) {
		f.botState = grantReply(true)
		f.respond = func(n int, _ sentMsg) (int, string) {
			if n == 1 {
				return 401, `{}` // 凭证失效：换一个再发
			}
			return 0, ""
		}
	})
	e.configureActive(true)
	e.eventually("已授权", func() bool { return e.grant().State == GrantAllowed })
	var waiting atomic.Bool
	e.fake.set(func(f *fakeQQ) {
		f.tokenGate = func() {
			waiting.Store(true)
			<-block
		}
	})
	t.Cleanup(func() {
		select {
		case <-block:
		default:
			close(block)
		}
	})
	id := e.post("换凭证时封禁")
	e.eventually("卡在换凭证", func() bool { return waiting.Load() && len(e.fake.snapshot()) == 1 })
	e.fake.closeWith(4915)
	e.eventually("终态", func() bool { return e.status().State == qqbot.StateTerminal })
	close(block)
	e.eventually("放回去", func() bool { status, reply, _, _ := e.delivery(id); return status == "held" && reply == 0 })
	time.Sleep(100 * time.Millisecond)
	if n := len(e.fake.snapshot()); n != 1 {
		t.Fatalf("终态之后的请求出了门：%d", n)
	}
	if e.count(`SELECT COUNT(*) FROM qq_replies WHERE status = 'rejected'`) != 1 {
		t.Fatal("那一条该记成没发出")
	}
}

// ───────────────────────── F4：旧连接迟到的终态不写库 ─────────────────────────

// 一条回复卡在腾讯那边时重连了；旧连接上的回复随后拿到 401/11244：换凭证再发时被挡住（不是当前连接），不记终态；
// 新连接照常在线，没有"长连接终态"的问题；通知放回去；重启后照样连。
func TestStaleTerminateAfterReloadIgnored(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.configure()
	e.channel()
	e.target(groupA)
	e.bind(groupA, memberX, "u")
	id := e.post("一条通知")
	gate := make(chan struct{})
	e.fake.set(func(f *fakeQQ) {
		f.onSend = func(n int) {
			if n == 1 {
				<-gate
			}
		}
		f.respond = func(n int, _ sentMsg) (int, string) {
			if n == 1 {
				return 401, `{"err_code":11244,"message":"token expired"}`
			}
			return 0, ""
		}
	})
	e.at(groupA, memberX, "member", "帮助")
	e.eventually("回复发出、卡住", func() bool { return len(e.fake.snapshot()) == 1 })
	if err := e.rt.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.waitOnline(e.rt)
	close(gate)
	e.eventually("旧连接上那条记成没发出", func() bool {
		return e.count(`SELECT COUNT(*) FROM qq_replies WHERE seq = 1 AND status = 'rejected' AND code IS NULL`) == 1
	})
	e.idle()
	if n := e.count(`SELECT COUNT(*) FROM qq_gateway WHERE app_id = ? AND terminal IS NOT NULL`, testAppID); n != 0 {
		t.Fatal("旧连接的终态写进了库")
	}
	if st := e.status(); st.State != qqbot.StateOnline || e.rt.current() == nil || e.hasProblem(notify.QQProblemTerminal) {
		t.Fatalf("%s %+v", st.State, e.rt.Problems())
	}
	for _, m := range e.fake.snapshot()[1:] {
		if m.seq == 1 {
			t.Fatalf("旧连接换凭证后又发了：%+v", m)
		}
	}
	// 通知放回去了：存着，或者已经被新连接用锚点的下一个序号带出
	if status, _, review, _ := e.delivery(id); review || (status != "held" && status != "sent") {
		t.Fatalf("%s %v", status, review)
	}
	e.rt.Stop()
	conns := e.fake.conns()
	rt2 := e.newRuntime()
	e.rt = rt2
	e.start(rt2)
	if e.fake.conns() != conns+1 {
		t.Fatal("重启后应该照样连")
	}
}

// 时序：qqbot 报终态（回调另起写库的 goroutine）和 Reload 清终态谁先谁后，清过之后库里都不能留下旧连接的终态。
func TestTerminalPersistRacesReloadClear(t *testing.T) {
	e := newEnv(t)
	for i := range 100 {
		l := &link{appID: testAppID}
		e.rt.mu.Lock()
		e.rt.cur = l
		e.rt.mu.Unlock()
		e.rt.onState(l, qqbot.Status{State: qqbot.StateTerminal, Reason: "关闭码 4915", CloseCode: 4915})
		if err := e.rt.clearTerminal(e.ctx, testAppID); err != nil {
			t.Fatal(err)
		}
		e.rt.bg.Wait()
		if n := e.count(`SELECT COUNT(*) FROM qq_gateway WHERE terminal IS NOT NULL`); n != 0 {
			t.Fatalf("第 %d 次：清过之后还有终态", i)
		}
	}
	// 没有清：当前连接的终态照记
	l := &link{appID: testAppID}
	e.rt.mu.Lock()
	e.rt.cur = l
	e.rt.mu.Unlock()
	e.rt.onState(l, qqbot.Status{State: qqbot.StateTerminal, Reason: "关闭码 4915", CloseCode: 4915})
	e.rt.bg.Wait()
	if n := e.count(`SELECT COUNT(*) FROM qq_gateway WHERE terminal IS NOT NULL`); n != 1 {
		t.Fatal("当前连接的终态没记")
	}
	// 不是当前连接报来的：不理
	e.rt.onState(&link{appID: testAppID}, qqbot.Status{State: qqbot.StateTerminal, Reason: "x"})
	e.rt.bg.Wait()
}

// ───────────────────────── F5：只有 AppID、AppSecret、启用改了才重连 ─────────────────────────

func TestUnrelatedSettingsDoNotReconnect(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.configure()
	e.target(groupA)
	e.bind(groupA, memberX, "u")
	conns, d0 := e.fake.conns(), len(dials(t, e))
	on, off := true, false
	for i := range 8 {
		in := BotInput{AppID: testAppID}
		switch i % 4 {
		case 0:
			in.ActiveSend = &on
		case 1:
			in.ActiveSend = &off
		case 2:
			n := 6 + i
			in.MaxReplies = &n
		case 3:
			in.Secret = testSecret // 填了和原来一样的 AppSecret：不算改
		}
		if _, err := e.rt.SaveConfig(e.ctx, in, Actor{Username: "admin"}); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(200 * time.Millisecond)
	if e.fake.conns() != conns || len(dials(t, e)) != d0 || e.status().State != qqbot.StateOnline {
		t.Fatalf("改了无关的设置却重连了：连接 %d → %d，拨号 %d → %d", conns, e.fake.conns(), d0, len(dials(t, e)))
	}
	// 序号上限就地生效：之后的 @ 按新的上限记锚点
	m := e.at(groupA, memberX, "member", "帮助")
	e.waitSends(1)
	if n := e.count(`SELECT max_seq FROM qq_anchors WHERE msg_id = ?`, m); n != 12 {
		t.Fatalf("锚点的序号上限：%d", n)
	}
	// 启用改了：重连（停用断开，启用再连）
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Enabled: &off}, Actor{Username: "admin"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Enabled: &on}, Actor{Username: "admin"}); err != nil {
		t.Fatal(err)
	}
	e.waitOnline(e.rt)
	if e.fake.conns() != conns+1 {
		t.Fatalf("启用改了该重连：%d → %d", conns, e.fake.conns())
	}
}

// ───────────────────────── F6：队列满时丢下这条 @、计数、连接保持 ─────────────────────────

type blockCmd struct {
	gate  chan struct{}
	calls atomic.Int64
}

func (c *blockCmd) Handle(ctx context.Context, m qqcmd.Message) (qqcmd.Result, error) {
	c.calls.Add(1)
	select {
	case <-c.gate:
	case <-ctx.Done():
		return qqcmd.Result{}, ctx.Err()
	}
	return qqcmd.Result{Reply: "OK"}, nil
}

func TestBusyQueueDropsAndKeepsConnection(t *testing.T) {
	e := newEnv(t)
	cmd := &blockCmd{gate: make(chan struct{})}
	e.rt.d.Commands = cmd
	e.user("u", false)
	e.configure()
	e.target(groupA)
	d0, conns := len(dials(t, e)), e.fake.conns()

	for range defaultWorkers + defaultQueueSize {
		e.at(groupA, memberX, "member", "帮助")
	}
	e.eventually("队列满了", func() bool { return len(e.rt.tasks) == cap(e.rt.tasks) && cmd.calls.Load() == int64(defaultWorkers) })
	lost1 := e.at(groupA, memberX, "member", "第 67 条")
	lost2 := e.at(groupA, memberX, "member", "第 68 条")
	e.eventually("计数", func() bool { return e.status().Counts.Busy == 2 })
	time.Sleep(100 * time.Millisecond)
	e.fake.mu.Lock()
	resumes := len(e.fake.resumes)
	e.fake.mu.Unlock()
	if resumes != 0 || !e.fake.online() || e.fake.conns() != conns || len(dials(t, e)) != d0 {
		t.Fatalf("队列满时断开重来了：恢复 %d 次，连接 %d → %d", resumes, conns, e.fake.conns())
	}
	if n := strings.Count(e.logs.String(), "工作队列已满"); n != 1 {
		t.Fatalf("队列满的日志 %d 行（应限频成 1 行）", n)
	}
	close(cmd.gate)
	e.eventually("前 66 条都处理完", func() bool { return len(e.fake.snapshot()) >= defaultWorkers+defaultQueueSize })
	e.idle()
	for _, m := range e.fake.snapshot() {
		if m.msgID == lost1 || m.msgID == lost2 {
			t.Fatal("丢下的那条被回复了")
		}
	}
	if len(e.fake.snapshot()) != defaultWorkers+defaultQueueSize {
		t.Fatalf("%d", len(e.fake.snapshot()))
	}
	// 连接还是原来那条：之后的 @ 照常回
	m := e.at(groupA, memberX, "member", "之后")
	e.eventually("之后的 @", func() bool {
		s := e.fake.snapshot()
		return s[len(s)-1].msgID == m
	})
}

// ───────────────────────── F2：主动发送失败后暂停、不把通知记成失败 ─────────────────────────

// 场景 a：主动消息回一个不认识的码。主动发送记受限、留下码，进 Problems（active_stopped）；那条通知放回去存着，之后的通知不再
// 走主动；有人 @ 时全部带出。手动重试后问题消失。
func TestActiveUnknownCodePausesAndKeepsNotifications(t *testing.T) {
	e := newEnv(t)
	boss := e.user("boss", false)
	e.user("u", false)
	e.target(groupA)
	e.channel()
	e.bind(groupA, memberX, "u")
	e.fake.set(func(f *fakeQQ) {
		f.botState = grantReply(true)
		f.respond = func(_ int, m sentMsg) (int, string) {
			if m.msgID == "" {
				return 400, `{"err_code":40034999,"message":"some new active-message limit"}`
			}
			return 0, ""
		}
	})
	e.configureActive(true)
	e.eventually("已授权", func() bool { return e.grant().State == GrantAllowed })
	var ids []int64
	for i := range 3 {
		ids = append(ids, e.post(fmt.Sprintf("第%d条", i)))
		e.idle()
	}
	if n := len(e.fake.snapshot()); n != 1 {
		t.Fatalf("受限后还在试主动：%d", n)
	}
	for _, id := range ids {
		if status, reply, review, _ := e.delivery(id); status != "held" || reply != 0 || review {
			t.Fatalf("%d：%s %d %v", id, status, reply, review)
		}
	}
	st := e.status()
	if st.Active.State != ActiveRestricted || st.Active.Code != 40034999 || st.LastError == nil || st.LastError.Code != 40034999 {
		t.Fatalf("%+v %+v", st.Active, st.LastError)
	}
	p, ok := e.problem(ProblemActiveStopped)
	if !ok || p.Reason != "错误码 40034999" || p.Since == 0 {
		t.Fatalf("%+v", e.rt.Problems())
	}
	m := e.at(groupA, memberX, "member", "帮助")
	s := e.waitSends(2)
	if s[1].msgID != m || !strings.Contains(s[1].content, "第0条") || !strings.Contains(s[1].content, "第2条") {
		t.Fatalf("%+v", s[1])
	}
	e.idle()
	for _, id := range ids {
		if status, _, _, _ := e.delivery(id); status != "sent" {
			t.Fatalf("%d：%s", id, status)
		}
	}
	if err := e.rt.RetryActive(e.ctx, Actor{UserID: boss, Username: "boss"}); err != nil {
		t.Fatal(err)
	}
	if e.hasProblem(ProblemActiveStopped) {
		t.Fatal("手动重试之后问题还在")
	}
}

// 场景 b：接口故障（5xx）。主动消息结果不明的那一条记待核，主动发送退避（1 分钟起、连续一次翻一倍）；退避期间的通知存着，
// 不再一条条变成待核。恢复后成功一次，退避清零。
func TestActiveOutageBacksOff(t *testing.T) {
	e := newEnv(t)
	e.target(groupA)
	e.channel()
	e.fake.set(func(f *fakeQQ) {
		f.botState = grantReply(true)
		f.respond = func(_ int, m sentMsg) (int, string) { return 502, `{}` }
	})
	e.configureActive(true)
	e.eventually("已授权", func() bool { return e.grant().State == GrantAllowed })
	for i := range 3 {
		e.post(fmt.Sprintf("故障期间%d", i))
		e.idle()
	}
	st := e.status()
	if n := len(e.fake.snapshot()); n != 1 || st.Review != 1 || st.Held != 2 || st.Active.State != ActiveBackoffing ||
		st.Active.RetryAt.Sub(e.clock.Now()) != ActiveFaultBackoff {
		t.Fatalf("发了 %d 条，待核 %d，存着 %d，%+v", n, st.Review, st.Held, st.Active)
	}
	e.clock.Advance(ActiveFaultBackoff + time.Second)
	e.rt.Wake()
	e.waitSends(2)
	e.idle()
	st = e.status()
	if st.Review != 3 || st.Held != 0 || st.Active.State != ActiveBackoffing || st.Active.RetryAt.Sub(e.clock.Now()) != 2*ActiveFaultBackoff {
		t.Fatalf("第二次：待核 %d，存着 %d，%+v", st.Review, st.Held, st.Active)
	}
	e.fake.set(func(f *fakeQQ) { f.respond = nil })
	e.clock.Advance(2*ActiveFaultBackoff + time.Second)
	id := e.post("恢复之后")
	e.waitSends(3)
	e.idle()
	if status, _, _, _ := e.delivery(id); status != "sent" {
		t.Fatal(status)
	}
	if st := e.status(); st.Active.State != ActiveOK {
		t.Fatalf("%+v", st.Active)
	}
	e.rt.mu.Lock()
	faults := e.rt.activeFaults
	e.rt.mu.Unlock()
	if faults != 0 {
		t.Fatalf("成功之后退避没清零：%d", faults)
	}
}

// 场景 c：机器人在目标群被禁言（40054002）。目标群记成不可用，之后不再做主动尝试（唤醒多少次都一样）；通知存着，被动回复
// 成功一次后目标群回到已确认。
func TestUnavailableTargetStopsActive(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.target(groupA)
	e.channel()
	e.bind(groupA, memberX, "u")
	e.fake.set(func(f *fakeQQ) {
		f.botState = grantReply(true)
		f.respond = func(_ int, m sentMsg) (int, string) {
			if m.msgID == "" {
				return 400, `{"err_code":40054002,"message":"muted"}`
			}
			return 0, ""
		}
	})
	e.configureActive(true)
	e.eventually("已授权", func() bool { return e.grant().State == GrantAllowed })
	id := e.post("禁言期间的通知")
	e.eventually("第一次主动尝试", func() bool { return len(e.fake.snapshot()) >= 1 })
	e.idle()
	for range 6 {
		e.clock.Advance(time.Minute)
		e.rt.Wake()
		time.Sleep(40 * time.Millisecond)
	}
	e.idle()
	if n := len(e.fake.snapshot()); n != 1 || e.status().Target.State != TargetUnavailable {
		t.Fatalf("目标群不可用时还在试主动：%d", n)
	}
	if status, _, _, _ := e.delivery(id); status != "held" {
		t.Fatal(status)
	}
	e.at(groupA, memberX, "member", "帮助")
	s := e.waitSends(2)
	if !strings.Contains(s[1].content, "禁言期间的通知") {
		t.Fatalf("%+v", s[1])
	}
	e.idle()
	if e.status().Target.State != TargetConfirmed {
		t.Fatal("被动回复成功后应回到已确认")
	}
}

// ───────────────────────── F8、F9：授权状态 ─────────────────────────

// 进程启动：第一次查询回来之前不试主动；查到未授权就不试（主动发送的状态不变，通知存着），结果存进库。
func TestNoActiveBeforeFirstGrantQuery(t *testing.T) {
	e := newEnv(t)
	e.target(groupA)
	e.channel()
	held := e.post("启动前存着的通知")
	latency := make(chan struct{})
	time.AfterFunc(300*time.Millisecond, func() { close(latency) })
	e.fake.set(func(f *fakeQQ) {
		f.botState = grantReply(false)
		f.botGate = latency
		f.respond = func(_ int, m sentMsg) (int, string) { return 400, `{"err_code":40034105,"message":"no permission"}` }
	})
	e.configureActive(true)
	e.eventually("查到未授权", func() bool { return e.grant().State == GrantDenied })
	e.idle()
	st := e.status()
	if n := len(e.fake.snapshot()); n != 0 || st.Active.State != ActiveUnknown {
		t.Fatalf("查询之前试了主动：%d %+v", n, st.Active)
	}
	if status, _, _, _ := e.delivery(held); status != "held" {
		t.Fatal(status)
	}
	if n := e.count(`SELECT COUNT(*) FROM qq_target WHERE grant_state = 'denied' AND grant_checked_at > 0 AND grant_denied_since > 0`); n != 1 {
		t.Fatal("授权结果没存进库")
	}
}

// 查询失败（5xx）时保留上一次确定的结果，只记原因：未授权的问题不消失。Health 读库出错时沿用上一次的结论。进程重启后、
// 查询回来之前先用库里的结果：问题还在，从什么时候开始的也不变。
func TestProactiveProblemSurvivesFailureAndRestart(t *testing.T) {
	e := newEnv(t)
	e.target(groupA)
	e.channel()
	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(false) })
	e.configureActive(true)
	e.waitQueries(1)
	e.eventually("问题", func() bool { return e.hasProblem(ProblemProactiveDenied) })
	first, _ := e.problem(ProblemProactiveDenied)
	e.post("存着的通知")

	e.fake.set(func(f *fakeQQ) { f.botState = func(int, string) (int, string) { return 500, `{}` } })
	e.clock.Advance(GrantRecheck + time.Minute)
	e.rt.Wake()
	e.waitQueries(2)
	e.eventually("记下了失败的原因", func() bool { return strings.Contains(e.grant().Error, "HTTP 500") })
	if g := e.grant(); g.State != GrantDenied || g.DeniedSince.IsZero() {
		t.Fatalf("查询失败改了确定的结果：%+v", g)
	}
	if p, ok := e.problem(ProblemProactiveDenied); !ok || p.Since != first.Since {
		t.Fatalf("查询失败后问题变了：%+v", e.rt.Problems())
	}

	// 读库出错：沿用上一次的结论
	e.exec(`ALTER TABLE qq_target RENAME TO qq_target_moved`)
	if !e.hasProblem(ProblemProactiveDenied) {
		t.Fatal("读库出错时问题消失了")
	}
	e.exec(`ALTER TABLE qq_target_moved RENAME TO qq_target`)

	// 重启：查询卡住，问题照旧（库里的结果）
	e.rt.Stop()
	gate := make(chan struct{})
	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(false); f.botGate = gate })
	t.Cleanup(func() { close(gate) })
	rt2 := e.newRuntime()
	e.rt = rt2
	e.start(rt2)
	e.eventually("查询卡住", func() bool { return e.fake.queries() >= 3 })
	p, ok := e.problem(ProblemProactiveDenied)
	if !ok || p.Since != first.Since {
		t.Fatalf("重启后：%+v", rt2.Problems())
	}
	if g := e.grant(); g.State != GrantDenied || !g.QueriedAt.IsZero() && g.CheckedAt.IsZero() {
		t.Fatalf("%+v", g)
	}
	if n := len(e.fake.snapshot()); n != 0 {
		t.Fatalf("未授权还发了：%d", n)
	}
}

// 没配置、没有目标群时 queryable 是 true（腾讯回 11253 之后才是 false）。
func TestGrantQueryableByDefault(t *testing.T) {
	e := newEnv(t)
	if g := e.grant(); g.State != GrantUnknown || !g.Queryable {
		t.Fatalf("没配置：%+v", g)
	}
	on := true
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Secret: testSecret, Enabled: &on}, Actor{Username: "admin"}); err != nil {
		t.Fatal(err)
	}
	if g := e.grant(); g.State != GrantUnknown || !g.Queryable {
		t.Fatalf("没有目标群：%+v", g)
	}
}

// ───────────────────────── F7：卡在发出中 ─────────────────────────

// 记发送次数失败：不发、放回去（下一条 @ 带出）。记结果也失败、停在发出中：状态里有发出中的条数；停了 stuckAfter 之后定期
// 按启动时的规则处理（锚点还能用：同一个序号重发同一段文字）。
func TestStuckSendingIsRecovered(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.configure()
	e.channel()
	e.target(groupA)
	e.bind(groupA, memberX, "u")
	id := e.post("会卡住的通知")
	e.exec(`CREATE TABLE fail_flag (attempts INTEGER NOT NULL, status INTEGER NOT NULL)`)
	e.exec(`INSERT INTO fail_flag VALUES (1, 0)`)
	e.exec(`CREATE TRIGGER fail_attempts BEFORE UPDATE OF attempts ON qq_replies WHEN (SELECT attempts FROM fail_flag) = 1
		BEGIN SELECT RAISE(ABORT, 'injected busy'); END`)
	e.exec(`CREATE TRIGGER fail_status BEFORE UPDATE OF status ON qq_replies WHEN (SELECT status FROM fail_flag) = 1
		BEGIN SELECT RAISE(ABORT, 'injected busy'); END`)
	e.at(groupA, memberX, "member", "帮助")
	e.eventually("放回去", func() bool {
		return e.count(`SELECT COUNT(*) FROM qq_replies WHERE status = 'rejected'`) >= 1
	})
	e.idle()
	if status, reply, review, _ := e.delivery(id); status != "held" || reply != 0 || review || e.status().Held != 1 {
		t.Fatalf("%s %d %v", status, reply, review)
	}
	if n := len(e.fake.snapshot()); n != 0 {
		t.Fatalf("记不下发送次数还发了：%d", n)
	}
	// 库好了：下一次机会（锚点还能用，马上带出）照样带出
	e.exec(`UPDATE fail_flag SET attempts = 0`)
	e.rt.Wake()
	s := e.waitSends(1)
	if !strings.Contains(s[0].content, "会卡住的通知") {
		t.Fatalf("%+v", s[0])
	}
	e.idle()

	// 记发送次数和记结果都失败：停在发出中（锚点还能用，新通知马上带出，卡住）
	e.exec(`UPDATE fail_flag SET attempts = 1, status = 1`)
	id2 := e.post("又卡住的通知")
	e.eventually("发出中", func() bool { return e.status().Sending == 1 })
	time.Sleep(100 * time.Millisecond)
	if status, reply, _, _ := e.delivery(id2); status != "held" || reply == 0 {
		t.Fatalf("%s %d", status, reply)
	}
	e.exec(`UPDATE fail_flag SET attempts = 0, status = 0`)
	e.clock.Advance(stuckAfter - time.Minute) // 不到 stuckAfter：不动
	e.rt.Wake()
	time.Sleep(150 * time.Millisecond)
	if e.status().Sending != 1 || len(e.fake.snapshot()) != 1 {
		t.Fatal("没到时间就处理了")
	}
	e.clock.Advance(2 * time.Minute)
	e.rt.Wake()
	s = e.waitSends(2)
	if !strings.Contains(s[1].content, "又卡住的通知") {
		t.Fatalf("%+v", s[1])
	}
	e.idle()
	if status, _, _, _ := e.delivery(id2); status != "sent" || e.status().Sending != 0 {
		t.Fatalf("%s", status)
	}
}

// ───────────────────────── L1–L5 ─────────────────────────

// L1：回调另起的写库 goroutine 在 Stop 的等待里；Stop 之后不再起。
func TestStopWaitsForCallbackWrites(t *testing.T) {
	e := newEnv(t)
	e.configure()
	var done atomic.Bool
	e.rt.spawn(func() {
		time.Sleep(150 * time.Millisecond)
		done.Store(true)
	})
	e.rt.Stop()
	if !done.Load() {
		t.Fatal("Stop 没等回调另起的 goroutine")
	}
	var after atomic.Bool
	e.rt.spawn(func() { after.Store(true) })
	time.Sleep(50 * time.Millisecond)
	if after.Load() {
		t.Fatal("Stop 之后还起了")
	}
}

// L2：主动消息的发送账本保留 AnchorRetention：过期的、不占着通知的清掉；换 AppID 时旧机器人的一起清。
func TestPruneActiveReplies(t *testing.T) {
	e := newEnv(t)
	e.configure()
	e.channel()
	e.target(groupA)
	id := e.post("待核的")
	old := e.clock.Now().Add(-AnchorRetention - time.Hour).Unix()
	e.exec(`INSERT INTO qq_replies (id, app_id, group_id, anchor_id, seq, purpose, text, status, created_at, updated_at)
		VALUES (1, ?, ?, NULL, 0, 'active', 'a', 'sent', ?, ?), (2, ?, ?, NULL, 0, 'active', 'b', 'unknown', ?, ?),
		       (3, ?, ?, NULL, 0, 'active', 'c', 'sent', ?, ?)`,
		testAppID, groupA, old, old, testAppID, groupA, old, old, testAppID, groupA, e.clock.Now().Unix(), e.clock.Now().Unix())
	e.exec(`UPDATE notify_deliveries SET qq_reply_id = 2, needs_review = 1 WHERE notification_id = ?`, id)
	if err := e.rt.prune(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM qq_replies WHERE id IN (2, 3)`); n != 2 || e.count(`SELECT COUNT(*) FROM qq_replies WHERE id = 1`) != 0 {
		t.Fatal("清错了")
	}
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: "102000002", Secret: testSecret}, Actor{Username: "admin"}); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM qq_replies WHERE app_id = ?`, testAppID); n != 0 {
		t.Fatalf("换 AppID 后旧机器人的发送账本还有 %d 行", n)
	}
}

// L3：一条回复发出去时换了目标群，结果是"放回去"（限频）：旧群的通知记过期，不被新群带出。
func TestReleaseAfterTargetChangeExpires(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.configure()
	e.channel()
	e.target(groupA)
	e.bind(groupA, memberX, "u")
	id := e.post("旧群的通知")
	gate := make(chan struct{})
	e.fake.set(func(f *fakeQQ) {
		f.onSend = func(n int) {
			if n == 1 {
				<-gate
			}
		}
		f.respond = func(n int, _ sentMsg) (int, string) {
			if n == 1 {
				return 429, `{}`
			}
			return 0, ""
		}
	})
	e.at(groupA, memberX, "member", "帮助")
	e.eventually("发出、卡住", func() bool { return len(e.fake.snapshot()) == 1 })
	e.target(groupB)
	close(gate)
	e.idle()
	if status, reply, _, note := e.delivery(id); status != "expired" || reply != 0 || !strings.Contains(note, "目标群已更换") {
		t.Fatalf("%s %d %q", status, reply, note)
	}
}

// L4：取通知和占用通知用同一个时刻（notify 的测试里另有边界的情形），这里只看过期前最后一秒带出的照样带出。
func TestCarryAtLastSecond(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.configure()
	e.channel()
	e.target(groupA)
	e.bind(groupA, memberX, "u")
	id := e.post("最后一秒")
	e.exec(`UPDATE notify_deliveries SET expires_at = ? WHERE notification_id = ?`, e.clock.Now().Unix()+1, id)
	e.at(groupA, memberX, "member", "帮助")
	if s := e.waitSends(1); !strings.Contains(s[0].content, "最后一秒") {
		t.Fatalf("%+v", s[0])
	}
}

// L5："确认群"只认完整的形式；别的说法不是确认群的指令，不算猜错。
func TestConfirmOnlyFullForm(t *testing.T) {
	for _, c := range []struct {
		text, code string
		ok         bool
	}{
		{"确认群 12345678", "12345678", true},
		{" /确认群　１２３４５６７８ ", "12345678", true},
		{"／确认群\t12345678", "12345678", true},
		{"确认群12345678", "", false},
		{"确认群里有人吗", "", false},
		{"确认群 1234567", "", false},
		{"确认群 123456789", "", false},
		{"确认群 1234 5678", "", false},
		{"确认群 abcdefgh", "", false},
		{"请确认群 12345678", "", false},
	} {
		if code, ok := parseConfirm(c.text); code != c.code || ok != c.ok {
			t.Errorf("%q：%q %v", c.text, code, ok)
		}
	}

	e := newEnv(t)
	boss := e.user("boss", false)
	e.configure()
	code, err := e.rt.NewTargetCode(e.ctx, Actor{UserID: boss, Username: "boss"})
	if err != nil {
		t.Fatal(err)
	}
	for i := range TargetCodeFailures + 2 {
		e.at(groupB, memberOwn, "owner", fmt.Sprintf("确认群里第 %d 句", i))
	}
	e.eventually("计数", func() bool { return e.status().Counts.OtherGroup == TargetCodeFailures+2 })
	if n := len(e.fake.snapshot()); n != 0 {
		t.Fatalf("别的说法回了：%d", n)
	}
	e.at(groupB, memberOwn, "owner", "确认群 "+code.Code)
	if s := e.waitSends(1); s[0].content != textTargetRouted {
		t.Fatalf("%+v", s[0])
	}
}

// ───────────────────────── 凭证失效：换一个凭证再试一次 ─────────────────────────

func TestTokenRejectedRetriesOnce(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.target(groupA)
	e.channel()
	e.bind(groupA, memberX, "u")
	e.fake.set(func(f *fakeQQ) {
		f.botState = func(n int, _ string) (int, string) {
			if n == 1 {
				return 401, `{"code":11244,"message":"token expired"}`
			}
			return 200, `{"allow_proactive_msg":true}`
		}
		f.respond = func(n int, _ sentMsg) (int, string) {
			if n == 1 {
				return 401, `{}`
			}
			return 0, ""
		}
	})
	on, off := true, false
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Secret: testSecret, Enabled: &on, ActiveSend: &off}, Actor{Username: "admin"}); err != nil {
		t.Fatal(err)
	}
	e.start(e.rt)
	e.waitQueries(2)
	e.eventually("已授权", func() bool { return e.grant().State == GrantAllowed })
	tokens := e.fake.tokens()
	id := e.post("凭证轮换时的通知")
	m := e.at(groupA, memberX, "member", "帮助")
	s := e.waitSends(2)
	if s[0].msgID != m || s[1].msgID != m || s[0].seq != s[1].seq {
		t.Fatalf("%+v", s)
	}
	e.idle()
	if status, _, _, _ := e.delivery(id); status != "sent" {
		t.Fatal(status)
	}
	if st := e.status(); st.State != qqbot.StateOnline || e.hasProblem(notify.QQProblemTerminal) || e.fake.tokens() != tokens+1 {
		t.Fatalf("%s %+v，换凭证 %d → %d", st.State, e.rt.Problems(), tokens, e.fake.tokens())
	}
}

// ───────────────────────── 测试渠道 ─────────────────────────

// 主动发送开着、目标群已授权：真发一条固定的测试消息（不带业务内容），结果照实回答；未授权、主动发送关着：passive_only。
func TestChannelTestSendsWhenAuthorized(t *testing.T) {
	e := newEnv(t)
	e.target(groupA)
	ch := e.channel()
	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(true) })
	e.configureActive(true)
	e.eventually("已授权", func() bool { return e.grant().State == GrantAllowed })
	res, err := e.notify.TestChannel(e.ctx, ch, "admin")
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	s := e.waitSends(1)
	if s[0].content != testText || s[0].msgID != "" || s[0].group != groupA {
		t.Fatalf("%+v", s[0])
	}
	if e.count(`SELECT COUNT(*) FROM qq_replies`) != 0 {
		t.Fatal("测试消息不进发送账本")
	}
	e.fake.set(func(f *fakeQQ) { f.respond = func(int, sentMsg) (int, string) { return 400, `{"err_code":40034006}` } })
	if res, _ := e.notify.TestChannel(e.ctx, ch, "admin"); res.OK || res.Code != "rejected" || !strings.Contains(res.Error, "40034006") {
		t.Fatalf("%+v", res)
	}
	off := false
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, ActiveSend: &off}, Actor{Username: "admin"}); err != nil {
		t.Fatal(err)
	}
	if res, _ := e.notify.TestChannel(e.ctx, ch, "admin"); res.OK || res.Code != "passive_only" {
		t.Fatalf("主动发送关着：%+v", res)
	}
	if n := len(e.fake.snapshot()); n != 2 {
		t.Fatalf("%d", n)
	}
}

func TestChannelTestPassiveWhenDenied(t *testing.T) {
	e := newEnv(t)
	e.target(groupA)
	ch := e.channel()
	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(false) })
	e.configureActive(true)
	e.eventually("未授权", func() bool { return e.grant().State == GrantDenied })
	if res, err := e.notify.TestChannel(e.ctx, ch, "admin"); err != nil || res.OK || res.Code != "passive_only" {
		t.Fatalf("%+v %v", res, err)
	}
	if n := len(e.fake.snapshot()); n != 0 {
		t.Fatalf("%d", n)
	}
}

// ───────────────────────── 设置页对着真后端发现的 ─────────────────────────

// 机器人停用、AppSecret 解不开时不生成群确认码（码不可能被确认），什么都不写；AppSecret 解不开时保存配置必须给新的。
func TestTargetCodeNeedsRunningBot(t *testing.T) {
	e := newEnv(t)
	boss := e.user("boss", false)
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Secret: testSecret}, Actor{Username: "admin"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.rt.NewTargetCode(e.ctx, Actor{UserID: boss, Username: "boss"}); !isAppCode(err, "qq_not_running") {
		t.Fatalf("停用时：%v", err)
	}
	on := true
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Enabled: &on}, Actor{Username: "admin"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.rt.NewTargetCode(e.ctx, Actor{UserID: boss, Username: "boss"}); err != nil {
		t.Fatal(err)
	}
	e.exec(`DELETE FROM qq_target_codes`)
	e.exec(`UPDATE qq_bot SET secret_enc = 'not-decryptable'`)
	if _, err := e.rt.NewTargetCode(e.ctx, Actor{UserID: boss, Username: "boss"}); !isAppCode(err, "qq_not_running") {
		t.Fatalf("AppSecret 解不开时：%v", err)
	}
	if n := e.count(`SELECT COUNT(*) FROM qq_target_codes`); n != 0 {
		t.Fatal("不该写")
	}
	six := 6
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, MaxReplies: &six}, Actor{Username: "admin"}); !isAppCode(err, "bad_secret") {
		t.Fatalf("AppSecret 解不开时不给新的：%v", err)
	}
	if cfg, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Secret: testSecret, MaxReplies: &six}, Actor{Username: "admin"}); err != nil ||
		!cfg.SecretSet || cfg.MaxReplies != 6 {
		t.Fatalf("%+v %v", cfg, err)
	}
}

func isAppCode(err error, code string) bool {
	ae, ok := err.(*apperr.Error)
	return ok && ae.Code == code
}

// ───────────────────────── 评审查过、没问题的（保留） ─────────────────────────

// 反复 Reload 绕不过本地的拨号上限（每小时 6、每天 48）。
func TestReloadSpamRespectsDialCap(t *testing.T) {
	e := newEnv(t)
	e.configure()
	for range 20 {
		e.fake.set(func(f *fakeQQ) { f.sessions = map[string]*fakeSession{} })
		if err := e.rt.Reload(e.ctx); err != nil {
			t.Fatal(err)
		}
		e.waitOnline(e.rt)
	}
	ds := dials(t, e)
	worst := 0
	for i := range ds {
		n := 0
		for j := i; j < len(ds) && ds[j].Sub(ds[i]) < time.Hour; j++ {
			n++
		}
		worst = max(worst, n)
	}
	if worst > 6 {
		t.Fatalf("一小时里拨了 %d 次", worst)
	}
}

// 主动消息停在 sending 时进程重启：不重发，记待核。
func TestActiveSendingOnRestartGoesToReview(t *testing.T) {
	e := newEnv(t)
	e.configure()
	e.channel()
	e.target(groupA)
	id := e.post("主动发到一半")
	e.rt.Stop()
	e.exec(`INSERT INTO qq_replies (id, app_id, group_id, anchor_id, seq, purpose, text, status, created_at, updated_at)
		VALUES (77, ?, ?, NULL, 0, 'active', '冻结的主动报文', 'sending', 0, 0)`, testAppID, groupA)
	e.exec(`UPDATE notify_deliveries SET qq_reply_id = 77 WHERE notification_id = ?`, id)
	e.rt = e.newRuntime()
	e.start(e.rt)
	e.idle()
	status, _, review, _ := e.delivery(id)
	if n := len(e.fake.snapshot()); n != 0 || status != "held" || !review {
		t.Fatalf("发了 %d 条；%s %v", n, status, review)
	}
}

// Stop 在收消息、发回复、Reload 同时进行时按时返回，返回之后不再写库。
func TestStopUnderLoad(t *testing.T) {
	e := newEnv(t)
	for i := range 4 {
		e.user(fmt.Sprintf("u%d", i), false)
	}
	e.configure()
	e.channel()
	e.target(groupA)
	for i, m := range []string{memberX, memberY, memberOwn} {
		e.bind(groupA, m, fmt.Sprintf("u%d", i))
	}
	e.fake.set(func(f *fakeQQ) { f.onSend = func(int) { time.Sleep(40 * time.Millisecond) } })
	for i := range 30 {
		e.post(fmt.Sprintf("N%d", i))
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 3 {
			_ = e.rt.Reload(e.ctx)
			e.rt.Wake()
			time.Sleep(30 * time.Millisecond)
		}
	}()
	for i := range 12 {
		e.fake.emit(func(s int) string {
			return fmt.Sprintf(`{"op":0,"id":"EVENT-SECRET-L%d","s":%d,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":"MSG-SECRET-L%d","group_openid":%q,`+
				`"author":{"member_openid":%q,"member_role":"member","bot":false},"content":"帮助","timestamp":%q}}`,
				i, s, i, groupA, []string{memberX, memberY, memberOwn}[i%3], e.clock.Now().Format(time.RFC3339))
		})
		time.Sleep(10 * time.Millisecond)
	}
	wg.Wait()
	done := make(chan struct{})
	go func() { e.rt.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("Stop 卡住")
	}
	snap := func() string {
		var a, b, c int
		_ = e.conn.QueryRow(`SELECT COUNT(*), COALESCE(SUM(attempts),0), COALESCE(SUM(status='sending'),0) FROM qq_replies`).Scan(&a, &b, &c)
		var d int
		_ = e.conn.QueryRow(`SELECT COUNT(*) FROM notify_deliveries WHERE status = 'sent'`).Scan(&d)
		var g string
		_ = e.conn.QueryRow(`SELECT COALESCE(gap_from, 0) || '/' || COALESCE(terminal, '') FROM qq_gateway`).Scan(&g)
		return fmt.Sprint(a, b, c, d, g)
	}
	before := snap()
	time.Sleep(400 * time.Millisecond)
	if after := snap(); before != after {
		t.Fatalf("Stop 之后还在写库：%s → %s", before, after)
	}
}
