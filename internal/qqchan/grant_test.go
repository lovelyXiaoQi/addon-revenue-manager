package qqchan

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// waitQueries 等假腾讯收到 n 次群内状态查询，再等一小会儿确认没有更多。
func (e *env) waitQueries(n int) {
	e.t.Helper()
	e.eventually(fmt.Sprintf("查了 %d 次群内状态", n), func() bool { return e.fake.queries() >= n })
	time.Sleep(80 * time.Millisecond)
	if got := e.fake.queries(); got != n {
		e.t.Fatalf("应查 %d 次，查了 %d 次", n, got)
	}
}

// configureActive 保存配置（启用、主动发送 active）并启动，等上线。
func (e *env) configureActive(active bool) {
	e.t.Helper()
	on := true
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Secret: testSecret, Enabled: &on, ActiveSend: &active}, Actor{Username: "admin"}); err != nil {
		e.t.Fatal(err)
	}
	e.start(e.rt)
}

func (e *env) grant() GrantStatus {
	e.t.Helper()
	st, err := e.rt.Status(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	return st.Grant
}

func (e *env) groupEvent(typ, group string) {
	e.t.Helper()
	e.fake.emit(func(s int) string {
		return fmt.Sprintf(`{"op":0,"id":"EVENT-SECRET-%s-%d","s":%d,"t":%q,"d":{"group_openid":%q,"op_member_openid":%q,"timestamp":1}}`,
			typ, s, s, typ, group, memberOwn)
	})
}

func (e *env) hasProblem(id int64) bool {
	for _, p := range e.rt.Problems() {
		if p.ID == id {
			return true
		}
	}
	return false
}

// 查询的时机：上线（1）、目标群刚确认（2）、手动重试（3，不受间隔限制）、目标群的 GROUP_MSG_RECEIVE / REJECT（4，别的群的
// 不算）、重新上线（1）；两次查询至少隔 GrantMinGap，被限制掉的直接用已知状态。
func TestGrantQueryTimings(t *testing.T) {
	e := newEnv(t)
	boss := e.user("boss", false)
	e.target(groupA)
	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(false) })
	e.configure()
	e.waitQueries(1) // 时机 1
	if g := e.grant(); g.State != GrantDenied || g.CheckedAt.IsZero() || !g.Queryable || g.Error != "" {
		t.Fatalf("%+v", g)
	}

	e.groupEvent("GROUP_MSG_RECEIVE", groupA) // 不到 60 秒：不查
	e.waitQueries(1)
	e.clock.Advance(GrantMinGap)
	e.groupEvent("GROUP_MSG_REJECT", groupA) // 时机 4
	e.waitQueries(2)
	e.clock.Advance(GrantMinGap)
	e.groupEvent("GROUP_MSG_RECEIVE", groupB) // 别的群：不查
	e.waitQueries(2)

	if err := e.rt.RetryActive(e.ctx, Actor{UserID: boss, Username: "boss"}); err != nil { // 时机 3：不受间隔限制
		t.Fatal(err)
	}
	e.waitQueries(3)
	if err := e.rt.RetryActive(e.ctx, Actor{UserID: boss, Username: "boss"}); err != nil {
		t.Fatal(err)
	}
	e.waitQueries(4)

	// 时机 2：换成别的群（换群后这个群的状态从头算）
	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(true) })
	code, err := e.rt.NewTargetCode(e.ctx, Actor{UserID: boss, Username: "boss"})
	if err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(GrantMinGap)
	e.at(groupB, memberOwn, "owner", "确认群 "+code.Code)
	e.waitQueries(5)
	e.fake.mu.Lock()
	last := e.fake.botQueries[len(e.fake.botQueries)-1]
	e.fake.mu.Unlock()
	if last != groupB {
		t.Fatal("应查新的目标群")
	}
	e.eventually("新群已授权", func() bool { return e.grant().State == GrantAllowed })

	// 时机 1：重新上线
	e.clock.Advance(GrantMinGap)
	e.fake.drop()
	e.waitQueries(6)
}

// 选项开着、查到未授权：不做主动尝试（不占频率额度、不留发送记录），问题立刻有一条；未授权、有存着的通知、满 30 分钟时
// 兜底复查（不满不查）；查到已授权后自动恢复，存着的通知马上主动发出，问题消失。
func TestGrantDeniedThenAllowed(t *testing.T) {
	e := newEnv(t)
	e.target(groupA)
	e.channel()
	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(false) })
	e.configureActive(true)
	e.waitQueries(1)
	e.eventually("问题", func() bool { return e.hasProblem(ProblemProactiveDenied) })
	for _, p := range e.rt.Problems() {
		if p.ID == ProblemProactiveDenied && (p.Problem != "目标群未授权机器人主动发言" || p.Since == 0 || strings.Contains(p.Problem, "SECRET")) {
			t.Fatalf("%+v", p)
		}
	}
	id := e.post("未授权时的通知")
	time.Sleep(150 * time.Millisecond)
	if n := len(e.fake.snapshot()); n != 0 {
		t.Fatalf("未授权还试了主动：%d", n)
	}
	if e.count(`SELECT COUNT(*) FROM qq_replies`) != 0 || len(e.rt.activeHits) != 0 {
		t.Fatal("未授权时不该留发送记录、占频率额度")
	}
	if status, _, _, _ := e.delivery(id); status != "held" {
		t.Fatal(status)
	}

	e.clock.Advance(GrantRecheck - time.Minute) // 不满 30 分钟：不复查
	e.rt.Wake()
	e.waitQueries(1)

	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(true) })
	e.clock.Advance(2 * time.Minute) // 时机 6
	e.rt.Wake()
	e.waitQueries(2)
	s := e.waitSends(1)
	if s[0].msgID != "" || !strings.Contains(s[0].content, "未授权时的通知") {
		t.Fatalf("授权后应主动发出：%+v", s[0])
	}
	e.idle()
	if status, _, _, _ := e.delivery(id); status != "sent" {
		t.Fatal(status)
	}
	if g := e.grant(); g.State != GrantAllowed {
		t.Fatalf("%+v", g)
	}
	if e.hasProblem(ProblemProactiveDenied) {
		t.Fatal("授权后问题还在")
	}
}

// 已授权：照常主动发。不明（查不到）：试发，被拒记受限并暂停，被拒之后查一次（时机 5）。
func TestGrantAllowedAndUnknown(t *testing.T) {
	t.Run("已授权", func(t *testing.T) {
		e := newEnv(t)
		e.target(groupA)
		e.channel()
		e.fake.set(func(f *fakeQQ) { f.botState = grantReply(true) })
		e.configureActive(true)
		e.eventually("已授权", func() bool { return e.grant().State == GrantAllowed })
		e.post("通知")
		if s := e.waitSends(1); s[0].msgID != "" {
			t.Fatalf("%+v", s[0])
		}
	})
	t.Run("不明", func(t *testing.T) {
		e := newEnv(t)
		e.target(groupA)
		e.channel()
		e.fake.set(func(f *fakeQQ) {
			f.botState = func(int, string) (int, string) { return 500, `{}` }
			f.respond = func(_ int, m sentMsg) (int, string) { return 400, `{"err_code":40034105}` }
		})
		e.configureActive(true)
		e.waitQueries(1)
		if g := e.grant(); g.State != GrantUnknown || !strings.Contains(g.Error, "查询失败") {
			t.Fatalf("%+v", g)
		}
		e.clock.Advance(GrantMinGap)
		e.post("通知")
		e.waitSends(1)   // 试发了
		e.waitQueries(2) // 时机 5：被拒之后查一次
		e.idle()
		st, _ := e.rt.Status(e.ctx)
		if st.Active.State != ActiveRestricted {
			t.Fatalf("%+v", st.Active)
		}
		if e.hasProblem(ProblemProactiveDenied) {
			t.Fatal("不明时不报未授权")
		}
	})
}

// GROUP_MSG_RECEIVE：先查——查到未授权不恢复受限的主动发送；查到已授权恢复，存着的通知主动发出。
func TestReceiveChecksBeforeResuming(t *testing.T) {
	e := newEnv(t)
	e.target(groupA)
	e.channel()
	e.fake.set(func(f *fakeQQ) {
		f.botState = func(int, string) (int, string) { return 500, `{}` }
		f.respond = func(_ int, m sentMsg) (int, string) { return 400, `{"err_code":40034105}` }
	})
	e.configureActive(true)
	e.waitQueries(1)
	e.clock.Advance(GrantMinGap)
	id := e.post("被拒的通知")
	e.waitSends(1)
	e.waitQueries(2)
	e.idle()

	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(false); f.respond = nil })
	e.clock.Advance(GrantMinGap)
	e.groupEvent("GROUP_MSG_RECEIVE", groupA)
	e.waitQueries(3)
	time.Sleep(150 * time.Millisecond)
	st, _ := e.rt.Status(e.ctx)
	if st.Active.State != ActiveRestricted || len(e.fake.snapshot()) != 1 {
		t.Fatalf("查到未授权还恢复了：%+v，发了 %d 条", st.Active, len(e.fake.snapshot()))
	}

	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(true) })
	e.clock.Advance(GrantMinGap)
	e.groupEvent("GROUP_MSG_RECEIVE", groupA)
	e.waitQueries(4)
	s := e.waitSends(2)
	if s[1].msgID != "" || !strings.Contains(s[1].content, "被拒的通知") {
		t.Fatalf("%+v", s[1])
	}
	e.idle()
	if status, _, _, _ := e.delivery(id); status != "sent" {
		t.Fatal(status)
	}
}

// 11253（应用无权查）：记成不明、查不了；之后不做兜底复查、被拒后也不查，只在手动重试、重新上线时再查。
func TestNoAccessStopsRecheck(t *testing.T) {
	e := newEnv(t)
	boss := e.user("boss", false)
	e.target(groupA)
	e.channel()
	e.fake.set(func(f *fakeQQ) {
		f.botState = func(int, string) (int, string) { return 400, `{"code":11253,"message":"x"}` }
		f.respond = func(_ int, m sentMsg) (int, string) { return 400, `{"err_code":40034105}` }
	})
	e.configureActive(true)
	e.waitQueries(1)
	if g := e.grant(); g.State != GrantUnknown || g.Queryable || !strings.Contains(g.Error, "11253") {
		t.Fatalf("%+v", g)
	}
	e.clock.Advance(GrantMinGap)
	e.post("通知")
	e.waitSends(1) // 不明：试发、被拒
	e.idle()
	e.clock.Advance(GrantRecheck + time.Minute)
	e.rt.Wake()
	e.waitQueries(1) // 被拒后、兜底复查都不查
	if err := e.rt.RetryActive(e.ctx, Actor{UserID: boss, Username: "boss"}); err != nil {
		t.Fatal(err)
	}
	e.waitQueries(2)
	e.clock.Advance(GrantMinGap)
	e.fake.drop()
	e.waitQueries(3) // 重新上线
}

// 查询卡住（或失败）时，处理 @、被动回复照常：不在那条路上等它。
func TestStuckGrantQueryDoesNotBlockReplies(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.target(groupA)
	e.channel()
	e.bind(groupA, memberX, "u")
	gate := make(chan struct{})
	e.fake.set(func(f *fakeQQ) { f.botGate = gate })
	t.Cleanup(func() { close(gate) }) // 先放开卡住的查询，假腾讯才能关
	e.configureActive(false)
	e.eventually("查询卡住", func() bool { return e.fake.queries() == 1 })
	e.post("一条通知")
	m := e.at(groupA, memberX, "member", "帮助")
	s := e.waitSends(1)
	if s[0].msgID != m || !strings.Contains(s[0].content, "一条通知") {
		t.Fatalf("%+v", s[0])
	}
}

// 选项关着：上线、开关事件照查（设置页要显示"开了也发不出去"），不报未授权的问题，不做兜底复查。
func TestGrantWhenActiveOff(t *testing.T) {
	e := newEnv(t)
	e.target(groupA)
	e.channel()
	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(false) })
	e.configureActive(false)
	e.waitQueries(1)
	e.eventually("未授权", func() bool { return e.grant().State == GrantDenied })
	if e.hasProblem(ProblemProactiveDenied) {
		t.Fatal("选项关着不报")
	}
	e.clock.Advance(GrantMinGap)
	e.groupEvent("GROUP_MSG_REJECT", groupA)
	e.waitQueries(2)
	e.post("通知")
	e.clock.Advance(GrantRecheck + time.Minute)
	e.rt.Wake()
	e.waitQueries(2)
	if n := len(e.fake.snapshot()); n != 0 {
		t.Fatalf("选项关着发了 %d 条", n)
	}
}

// 查群内状态时腾讯回凭据、封禁、下线这类终态：凭证失效的先换一个凭证再查一次，还是不行照发送时的处置走（长连接进终态，
// 问题里有长连接终态）。
func TestGrantAuthErrorIsTerminal(t *testing.T) {
	e := newEnv(t)
	e.target(groupA)
	e.fake.set(func(f *fakeQQ) {
		f.botState = func(int, string) (int, string) { return 401, `{"code":11244,"message":"x"}` }
	})
	on := true
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Secret: testSecret, Enabled: &on}, Actor{Username: "admin"}); err != nil {
		t.Fatal(err)
	}
	if err := e.rt.Start(e.ctx); err != nil { // 上线就查、查到就进终态：不等"在线"
		t.Fatal(err)
	}
	t.Cleanup(e.rt.Stop)
	e.waitQueries(2)
	e.eventually("终态", func() bool { st, _ := e.rt.Status(e.ctx); return st.State == "terminal" })
	if !e.hasProblem(1) {
		t.Fatalf("%+v", e.rt.Problems())
	}
}

// 第一次保存机器人配置、没说主动发送时默认开；已有的配置不动。
func TestActiveSendDefaultsOn(t *testing.T) {
	e := newEnv(t)
	cfg, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Secret: testSecret}, Actor{Username: "admin"})
	if err != nil || !cfg.ActiveSend || cfg.Enabled || cfg.MaxReplies != DefaultMaxReplies {
		t.Fatalf("%+v %v", cfg, err)
	}
	off := false
	if cfg, err = e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, ActiveSend: &off}, Actor{Username: "admin"}); err != nil || cfg.ActiveSend {
		t.Fatalf("%+v %v", cfg, err)
	}
	if cfg, err = e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID}, Actor{Username: "admin"}); err != nil || cfg.ActiveSend {
		t.Fatalf("不传是不改：%+v %v", cfg, err)
	}
}
