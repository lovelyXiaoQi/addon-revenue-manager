package qqchan

// 第二轮修复：复现用的 New / Old 测试改成断言修好之后的表现，加上每一条修复
// 自己的测试。

import (
	"database/sql"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/qqbot"
	"arris/internal/qqcmd"
)

// failure 是通知在 QQ 渠道上的失败原因和腾讯的码。
func (e *env) failure(id int64) (string, int64) {
	e.t.Helper()
	var reason sql.NullString
	var code sql.NullInt64
	if err := e.conn.QueryRow(`SELECT last_error, provider_code FROM notify_deliveries WHERE notification_id = ? AND channel_id = ?`, id, e.chID).
		Scan(&reason, &code); err != nil {
		e.t.Fatal(err)
	}
	return reason.String, code.Int64
}

// poison：带"违规词"的消息腾讯判内容违规（40034006），别的照常。
func poison(_ int, m sentMsg) (int, string) {
	if strings.Contains(m.content, "违规词") {
		return 400, `{"err_code":40034006,"message":"content"}`
	}
	return 0, ""
}

// ───────────────────────── N1：被判内容违规的通知不卡住主动发送、不连累别的通知 ─────────────────────────

// 评审的场景：一条违规的通知单独发出被拒：记失败（原因写明是腾讯判内容不合规、带码），不再发；不退避，它后面的通知照常主动
// 发出；有人 @ 时也不再带它，同一条回复里别的通知不受连累。
func TestPoisonedNotificationDoesNotBlockActive(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.target(groupA)
	e.channel()
	e.bind(groupA, memberX, "u")
	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(true); f.respond = poison })
	e.configureActive(true)
	e.eventually("已授权", func() bool { return e.grant().State == GrantAllowed })
	bad := e.post("违规词组件")
	e.eventually("第 1 次主动", func() bool { return len(e.fake.snapshot()) == 1 })
	e.idle()
	if status, _, _, _ := e.delivery(bad); status != "failed" {
		t.Fatal(status)
	}
	if reason, code := e.failure(bad); !strings.Contains(reason, "不合规") || code != 40034006 {
		t.Fatalf("%q %d", reason, code)
	}
	if st := e.status(); st.Active.State == ActiveBackoffing || st.Active.State == ActiveRestricted {
		t.Fatalf("内容被拒不该退避、暂停：%+v", st.Active)
	}
	good := e.post("无辜的通知")
	s := e.waitSends(2)
	if strings.Contains(s[1].content, "违规词") || !strings.Contains(s[1].content, "无辜的通知") {
		t.Fatalf("%+v", s[1])
	}
	e.idle()
	if status, _, _, _ := e.delivery(good); status != "sent" {
		t.Fatal(status)
	}
	for range 5 {
		e.clock.Advance(16 * time.Minute)
		e.rt.Wake()
		time.Sleep(30 * time.Millisecond)
	}
	m := e.at(groupA, memberX, "member", "帮助")
	s = e.waitSends(3)
	if s[2].msgID != m || strings.Contains(s[2].content, "违规词") {
		t.Fatalf("违规的又被带出了：%+v", s[2])
	}
	for _, x := range e.fake.snapshot()[1:] {
		if strings.Contains(x.content, "违规词") {
			t.Fatalf("违规的又发了：%+v", x)
		}
	}
}

// 主动：几条装在一起被拒，拆开逐条发：违规的那条记失败，别的发出；不退避。
func TestActiveBatchSplitOnContentReject(t *testing.T) {
	e := newEnv(t)
	e.target(groupA)
	e.channel()
	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(true); f.respond = poison })
	e.configureActive(false)
	e.eventually("已授权", func() bool { return e.grant().State == GrantAllowed })
	var ids []int64
	for _, label := range []string{"甲", "违规词乙", "丙"} {
		ids = append(ids, e.post(label))
		e.clock.Advance(time.Second)
	}
	on := true
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, ActiveSend: &on}, Actor{Username: "admin"}); err != nil {
		t.Fatal(err)
	}
	s := e.waitSends(4)
	if !strings.Contains(s[0].content, "甲") || !strings.Contains(s[0].content, "丙") {
		t.Fatalf("第一条应装着三条：%+v", s[0])
	}
	for i, want := range []string{"甲", "违规词乙", "丙"} {
		if c := s[i+1].content; !strings.Contains(c, want) || strings.Count(c, "【作品从网易作品列表消失】") != 1 {
			t.Fatalf("第 %d 条应只带%s：%q", i+2, want, c)
		}
	}
	e.idle()
	for i, want := range []string{"sent", "failed", "sent"} {
		if status, _, review, _ := e.delivery(ids[i]); status != want || review {
			t.Fatalf("%d：%s %v", i, status, review)
		}
	}
	if st := e.status(); st.Active.State != ActiveOK {
		t.Fatalf("%+v", st.Active)
	}
}

// 被动：指令的回答连同带出的通知被拒：先单独把回答发出去，带出的通知再逐条判定；序号不够时没判定到的存着（没有被证明有问题）。
func TestPassiveSplitKeepsAnswer(t *testing.T) {
	for _, c := range []struct {
		name       string
		maxReplies int
		sends      int
		want       []string
	}{
		{"序号够用", 5, 5, []string{"sent", "failed", "sent"}},
		{"序号不够", 3, 3, []string{"sent", "held", "held"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.user("u", false)
			e.configure()
			n := c.maxReplies
			if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, MaxReplies: &n}, Actor{Username: "admin"}); err != nil {
				t.Fatal(err)
			}
			e.channel()
			e.target(groupA)
			e.bind(groupA, memberX, "u")
			var ids []int64
			for _, label := range []string{"甲", "违规词乙", "丙"} {
				ids = append(ids, e.post(label))
				e.clock.Advance(time.Second)
			}
			e.fake.set(func(f *fakeQQ) { f.respond = poison })
			e.idle() // 新通知叫醒的马上带出先跑完（那时还没有锚点），免得和这条 @ 的回复抢同一个锚点
			m := e.at(groupA, memberX, "member", "帮助")
			s := e.waitSends(c.sends)
			if s[1].content != qqcmd.TextNoCommands || s[1].msgID != m || s[1].seq != 2 {
				t.Fatalf("回答应单独发出：%+v", s[1])
			}
			for i, x := range s {
				if x.seq != i+1 {
					t.Fatalf("序号：%+v", s)
				}
			}
			e.idle()
			for i, want := range c.want {
				if status, reply, review, _ := e.delivery(ids[i]); status != want || review || (want == "held" && reply != 0) {
					t.Fatalf("%d：%s %d %v", i, status, reply, review)
				}
			}
		})
	}
}

// 一次发送里被拒最多 ContentRejectLimit 次：到了就停，剩下的存着，下一次机会重新装在一起再拆开判定（不是接着一条一条地发）；
// 判定完之后别的通知照常发出。
func TestContentRejectLimit(t *testing.T) {
	e := newEnv(t)
	e.target(groupA)
	e.channel()
	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(true); f.respond = poison })
	e.configureActive(false)
	e.eventually("已授权", func() bool { return e.grant().State == GrantAllowed })
	var ids []int64
	for i := range 4 {
		ids = append(ids, e.post(fmt.Sprintf("违规词%d", i)))
		e.clock.Advance(time.Second)
	}
	on := true
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, ActiveSend: &on}, Actor{Username: "admin"}); err != nil {
		t.Fatal(err)
	}
	e.eventually("第一次的 3 条", func() bool { return len(e.fake.snapshot()) >= ContentRejectLimit })
	e.idle()
	e.rt.Wake()
	s := e.waitSends(2 * ContentRejectLimit)
	count := func(c string) int { return strings.Count(c, "【作品从网易作品列表消失】") }
	// 第一次：4 条装在一起、0、1 单独（3 次被拒，停）；第二次：2、3 装在一起、2、3 单独
	if count(s[0].content) != 4 || count(s[1].content) != 1 || count(s[2].content) != 1 || count(s[3].content) != 2 ||
		!strings.Contains(s[3].content, "违规词2") || !strings.Contains(s[3].content, "违规词3") {
		t.Fatalf("%+v", s)
	}
	e.idle()
	for i, id := range ids {
		if status, _, _, _ := e.delivery(id); status != "failed" {
			t.Fatalf("%d：%s", i, status)
		}
	}
	good := e.post("正常的通知")
	s = e.waitSends(2*ContentRejectLimit + 1)
	if !strings.Contains(s[len(s)-1].content, "正常的通知") {
		t.Fatalf("%+v", s[len(s)-1])
	}
	e.idle()
	if status, _, _, _ := e.delivery(good); status != "sent" {
		t.Fatal(status)
	}
}

// ───────────────────────── N5：被动回复结果不明之后，除了明确成功一律记待核 ─────────────────────────

// 评审的场景：第一次 5xx（可能已经发出去了），同一序号重发时 429：记待核，不放回；下一次 @ 不再带出（群里不会看到两遍）。
func TestUncertainThenRejectedGoesToReview(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.configure()
	e.channel()
	e.target(groupA)
	e.bind(groupA, memberX, "u")
	id := e.post("可能发过的通知")
	e.fake.set(func(f *fakeQQ) {
		f.respond = func(n int, _ sentMsg) (int, string) {
			switch n {
			case 1:
				return 502, `{}`
			case 2:
				return 429, `{}`
			}
			return 0, ""
		}
	})
	e.at(groupA, memberX, "member", "帮助")
	e.waitSends(2)
	e.idle()
	if status, _, review, _ := e.delivery(id); status != "held" || !review {
		t.Fatalf("%s %v", status, review)
	}
	if n := e.count(`SELECT COUNT(*) FROM qq_replies WHERE status = 'unknown'`); n != 1 {
		t.Fatal("那一条回复应记成结果不明")
	}
	e.clock.Advance(time.Minute)
	e.at(groupA, memberX, "member", "帮助")
	if s := e.waitSends(3); strings.Contains(s[2].content, "可能发过的通知") {
		t.Fatal("待核的又被带出了")
	}
}

// ───────────────────────── N3：渠道测试看主动发送的退避、暂停和授权结果 ─────────────────────────

// 评审的场景：退避中连点 12 次测试，一条都不真发，回答 active_backoff；暂停中 active_paused；未授权 passive_only。
func TestChannelTestRespectsActiveState(t *testing.T) {
	e := newEnv(t)
	boss := e.user("boss", false)
	e.target(groupA)
	ch := e.channel()
	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(true) })
	e.configureActive(true)
	e.eventually("已授权", func() bool { return e.grant().State == GrantAllowed })
	e.exec(`UPDATE qq_bot SET active_state = 'backoff', active_code = 40034100, active_retry_at = ?`, e.clock.Now().Add(ActiveBackoff).Unix())
	for range 12 {
		if res, err := e.notify.TestChannel(e.ctx, ch, "boss"); err != nil || res.OK || res.Code != TestActiveBackoff {
			t.Fatalf("%+v %v", res, err)
		}
	}
	e.exec(`UPDATE qq_bot SET active_state = 'restricted', active_code = 40034999, active_retry_at = NULL`)
	if res, _ := e.notify.TestChannel(e.ctx, ch, "boss"); res.OK || res.Code != TestActivePaused {
		t.Fatalf("%+v", res)
	}
	if n := len(e.fake.snapshot()); n != 0 {
		t.Fatalf("退避、暂停时真发了 %d 条", n)
	}
	e.exec(`UPDATE qq_bot SET active_state = 'unknown', active_code = NULL`)
	if res, _ := e.notify.TestChannel(e.ctx, ch, "boss"); !res.OK {
		t.Fatalf("%+v", res)
	}
	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(false) })
	e.clock.Advance(GrantMinGap + time.Minute)
	if err := e.rt.RetryActive(e.ctx, Actor{UserID: boss, Username: "boss"}); err != nil {
		t.Fatal(err)
	}
	e.eventually("未授权", func() bool { return e.grant().State == GrantDenied })
	if res, _ := e.notify.TestChannel(e.ctx, ch, "boss"); res.OK || res.Code != "passive_only" {
		t.Fatalf("%+v", res)
	}
	if n := len(e.fake.snapshot()); n != 1 {
		t.Fatalf("%d", n)
	}
}

// 这次运行还没查到授权结果（查询卡着）：库里存着已授权也不真发，回答 grant_unchecked。
func TestChannelTestBeforeGrantSettled(t *testing.T) {
	e := newEnv(t)
	e.target(groupA)
	ch := e.channel()
	e.exec(`UPDATE qq_target SET grant_state = 'allowed', grant_checked_at = 1`)
	gate := make(chan struct{})
	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(true); f.botGate = gate })
	t.Cleanup(func() { close(gate) })
	e.configureActive(true)
	e.eventually("查询卡住", func() bool { return e.fake.queries() == 1 })
	if res, err := e.notify.TestChannel(e.ctx, ch, "boss"); err != nil || res.OK || res.Code != TestGrantUnchecked || !res.Retryable {
		t.Fatalf("%+v %v", res, err)
	}
	if n := len(e.fake.snapshot()); n != 0 {
		t.Fatalf("%d", n)
	}
}

// ───────────────────────── 旧问题：查到已授权却被 40034105 拒发 ─────────────────────────

// 进问题列表（active_stopped，原因带码）；不到 ActiveRefusedRetry 不再试，满了之后有通知要发时再试一次，成功了自动恢复。
func TestRefusedWhileAllowedRetriesAndReports(t *testing.T) {
	e := newEnv(t)
	e.target(groupA)
	e.channel()
	e.fake.set(func(f *fakeQQ) {
		f.botState = grantReply(true)
		f.respond = func(int, sentMsg) (int, string) { return 400, `{"err_code":40034105,"message":"no permission"}` }
	})
	e.configureActive(true)
	e.eventually("已授权", func() bool { return e.grant().State == GrantAllowed })
	id := e.post("已授权却被拒")
	e.waitSends(1)
	e.idle()
	p, ok := e.problem(ProblemActiveStopped)
	if !ok || !strings.Contains(p.Reason, "40034105") || !strings.Contains(p.Reason, "已授权") {
		t.Fatalf("%+v", e.rt.Problems())
	}
	if e.hasProblem(ProblemProactiveDenied) {
		t.Fatal("已授权时不报未授权")
	}
	e.fake.set(func(f *fakeQQ) { f.respond = nil })
	e.clock.Advance(ActiveRefusedRetry - time.Minute)
	e.rt.Wake()
	time.Sleep(150 * time.Millisecond)
	if n := len(e.fake.snapshot()); n != 1 {
		t.Fatalf("没到时间就再试了：%d", n)
	}
	e.clock.Advance(2 * time.Minute)
	e.rt.Wake()
	e.waitSends(2)
	e.idle()
	if status, _, _, _ := e.delivery(id); status != "sent" {
		t.Fatal(status)
	}
	if st := e.status(); st.Active.State != ActiveOK || e.hasProblem(ProblemActiveStopped) {
		t.Fatalf("%+v %+v", st.Active, e.rt.Problems())
	}
}

// ───────────────────────── 评审没能证实的怀疑：第一次授权查询没出门 ─────────────────────────

// 本进程第一次授权查询在换凭证时碰上重连（请求没出门、没有结果）：不被 GrantMinGap 挡掉，新连接上线就再查；查到已授权后
// 主动发送照常。
func TestFirstGrantQueryLostToReloadIsRetried(t *testing.T) {
	e := newEnv(t)
	e.target(groupA)
	e.channel()
	block := make(chan struct{})
	var tokens atomic.Int32
	var blocked atomic.Bool
	e.fake.set(func(f *fakeQQ) {
		f.botState = func(n int, _ string) (int, string) {
			if n == 1 {
				return 401, `{}` // 凭证失效：换一个再查
			}
			return 200, `{"allow_proactive_msg":true}`
		}
		f.tokenGate = func() {
			if tokens.Add(1) == 2 { // 第 1 次是长连接取网关，第 2 次是查询换凭证
				blocked.Store(true)
				<-block
			}
		}
	})
	t.Cleanup(func() {
		select {
		case <-block:
		default:
			close(block)
		}
	})
	e.configureActive(true)
	e.eventually("换凭证卡住", func() bool { return blocked.Load() })
	if err := e.rt.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.waitOnline(e.rt)
	close(block)
	e.eventually("新连接查到已授权", func() bool { return e.grant().State == GrantAllowed })
	id := e.post("重连之后的通知")
	s := e.waitSends(1)
	if s[0].msgID != "" {
		t.Fatalf("%+v", s[0])
	}
	e.idle()
	if status, _, _, _ := e.delivery(id); status != "sent" {
		t.Fatal(status)
	}
}

// ───────────────────────── 评审核对过的（保留） ─────────────────────────

// 401 换凭证只多试一次、不拨号，之后才进终态。
func TestToken401RetriesOnceNoDial(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.configure()
	e.channel()
	e.target(groupA)
	e.bind(groupA, memberX, "u")
	e.post("通知")
	e.waitQueries(1) // 上线时的授权查询先查完（它和发送共用调用凭证）
	e.idle()
	d0, tok0 := len(dials(t, e)), e.fake.tokens()
	e.fake.set(func(f *fakeQQ) { f.respond = func(int, sentMsg) (int, string) { return 401, `{}` } })
	e.at(groupA, memberX, "member", "帮助")
	e.eventually("终态", func() bool { return e.status().State == qqbot.StateTerminal })
	time.Sleep(200 * time.Millisecond)
	if n := len(e.fake.snapshot()); n != 2 || e.fake.tokens()-tok0 != 1 || len(dials(t, e)) != d0 {
		t.Fatalf("发 %d 次，换凭证 %d 次，拨号 %d → %d", n, e.fake.tokens()-tok0, d0, len(dials(t, e)))
	}
}
