package qqchan

// 第三轮修复的收尾：复现用的 New / Probe 测试改成断言修好之后的表现。

import (
	"strings"
	"testing"
	"time"

	"arris/internal/qqcmd"
)

// setupBound 是已配置、有 QQ 渠道、目标群 A、成员 X 已绑定的环境。
func setupBound(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.user("u", false)
	e.configure()
	e.channel()
	e.target(groupA)
	e.bind(groupA, memberX, "u")
	return e
}

// A：每条 @ 的回复条数下限是 3：保存 1、2 回 400 bad_max_replies，什么都不改。
func TestMaxRepliesFloor(t *testing.T) {
	e := newEnv(t)
	for _, n := range []int{0, 1, 2, 51} {
		if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Secret: testSecret, MaxReplies: &n}, Actor{Username: "admin"}); !isAppCode(err, "bad_max_replies") {
			t.Fatalf("%d：%v", n, err)
		}
	}
	if n := e.count(`SELECT COUNT(*) FROM qq_bot`); n != 0 {
		t.Fatal("不该写")
	}
	three := 3
	if cfg, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Secret: testSecret, MaxReplies: &three}, Actor{Username: "admin"}); err != nil ||
		cfg.MaxReplies != 3 {
		t.Fatalf("%+v %v", cfg, err)
	}
}

// A：库里早先存的 2（下限提到 3 之前）按 3 用：评审的场景——违规的那条在第一次 @ 就单独判定、记失败，第二次 @ 把无辜的带出；
// 不会每次 @ 都带着它再被拒。
func TestStoredTwoRepliesActsAsThree(t *testing.T) {
	e := setupBound(t)
	e.exec(`UPDATE qq_bot SET max_replies = 2`)
	if err := e.rt.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.waitOnline(e.rt)
	if cfg, err := e.rt.Config(e.ctx); err != nil || cfg.MaxReplies != 3 {
		t.Fatalf("%+v %v", cfg, err)
	}
	bad := e.post("违规词组件")
	e.clock.Advance(time.Second)
	good := e.post("无辜的通知")
	e.fake.set(func(f *fakeQQ) { f.respond = poison })
	e.idle()
	e.at(groupA, memberX, "member", "帮助")
	s := e.waitSends(3)
	if s[1].content != qqcmd.TextNoCommands || !strings.Contains(s[2].content, "违规词") || strings.Contains(s[2].content, "无辜") {
		t.Fatalf("%+v", s)
	}
	e.idle()
	if status, _, _, _ := e.delivery(bad); status != "failed" {
		t.Fatal(status)
	}
	e.clock.Advance(time.Minute)
	m := e.at(groupA, memberX, "member", "帮助")
	s = e.waitSends(4)
	if s[3].msgID != m || !strings.Contains(s[3].content, "无辜的通知") || strings.Contains(s[3].content, "违规词") {
		t.Fatalf("%+v", s[3])
	}
	e.idle()
	if status, _, _, _ := e.delivery(good); status != "sent" {
		t.Fatal(status)
	}
	rejected := 0
	for _, x := range e.fake.snapshot() {
		if strings.Contains(x.content, "违规词") {
			rejected++
		}
	}
	if rejected != 2 {
		t.Fatalf("违规内容发了 %d 次", rejected)
	}
}

// A：库里早先存的 1 按 3 用：已绑定的人问什么都收得到回答（评审的场景里 3 次 @ 一次回答都没有）。
func TestStoredOneReplyStillAnswers(t *testing.T) {
	e := setupBound(t)
	e.exec(`UPDATE qq_bot SET max_replies = 1`)
	if err := e.rt.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.waitOnline(e.rt)
	e.post("违规词组件")
	e.fake.set(func(f *fakeQQ) { f.respond = poison })
	e.idle()
	for range 3 {
		e.at(groupA, memberX, "member", "帮助")
		time.Sleep(100 * time.Millisecond)
		e.idle()
		e.clock.Advance(time.Minute)
	}
	answered := 0
	for _, x := range e.fake.snapshot() {
		if x.content == qqcmd.TextNoCommands {
			answered++
		}
	}
	if answered != 3 {
		t.Fatalf("3 次 @ 收到 %d 次回答：%+v", answered, e.fake.snapshot())
	}
}

// C：被动回复拆开判定的整个过程和马上带出排开（新通知刚叫醒马上带出时 @ 就到了，不等它跑完）：12 遍里回答次次单独发出恰好
// 一次，序号不重、都在上限之内，违规的记失败，无辜的不记失败、最多发出一次，每一遍最多被拒 ContentRejectLimit 次。
func TestPassiveSplitNotRacedByPush(t *testing.T) {
	for i := range 12 {
		e := setupBound(t)
		bad := e.post("违规词组件")
		gs := []int64{e.post("无辜一"), e.post("无辜二")}
		e.fake.set(func(f *fakeQQ) { f.respond = poison })
		m := e.at(groupA, memberX, "member", "帮助")
		// 等到这次 @ 处理到底（回答发了、违规的那条记成失败）再看：@ 只是写进了长连接，机器忙时它还在路上，idle 看不见（工作
		// 队列空、没有发出中的消息）——以前睡 300 毫秒就看，全量测试时偶发"一条都没发"（b96）。
		e.eventually("回答发出、违规的记失败", func() bool {
			heads := 0
			for _, x := range e.fake.snapshot() {
				if x.content == qqcmd.TextNoCommands {
					heads++
				}
			}
			s, _, _, _ := e.delivery(bad)
			return heads >= 1 && s == "failed"
		})
		e.idle()
		seen := map[int]bool{}
		okTimes := map[string]int{}
		heads, rejected := 0, 0
		for _, x := range e.fake.snapshot() {
			if x.msgID != m || seen[x.seq] || x.seq < 1 || x.seq > DefaultMaxReplies {
				t.Fatalf("第 %d 遍：序号的账不对：%+v", i, e.fake.snapshot())
			}
			seen[x.seq] = true
			if x.content == qqcmd.TextNoCommands {
				heads++
			}
			if strings.Contains(x.content, "违规词") {
				rejected++
				continue
			}
			for _, w := range []string{"无辜一", "无辜二"} {
				if strings.Contains(x.content, w) {
					okTimes[w]++
				}
			}
		}
		if sb, _, _, _ := e.delivery(bad); sb != "failed" || heads != 1 || okTimes["无辜一"] > 1 || okTimes["无辜二"] > 1 || rejected > ContentRejectLimit {
			t.Fatalf("第 %d 遍：%s heads=%d %v rejected=%d：%+v", i, sb, heads, okTimes, rejected, e.fake.snapshot())
		}
		for _, g := range gs {
			if s, _, _, _ := e.delivery(g); s == "failed" {
				t.Fatalf("第 %d 遍：无辜的记了失败", i)
			}
		}
	}
}

// 主动，4 条都违规（评审的探针）：每次唤醒最多被拒 ContentRejectLimit 次，几次唤醒内全部记失败，之后不再发违规内容。
func TestActiveManyPoisonsConverge(t *testing.T) {
	e := newEnv(t)
	e.target(groupA)
	e.channel()
	e.fake.set(func(f *fakeQQ) { f.botState = grantReply(true); f.respond = poison })
	e.configureActive(false)
	e.eventually("已授权", func() bool { return e.grant().State == GrantAllowed })
	var ids []int64
	for i := range 4 {
		ids = append(ids, e.post("违规词"+string(rune('甲'+i))))
	}
	on := true
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, ActiveSend: &on}, Actor{Username: "admin"}); err != nil {
		t.Fatal(err)
	}
	e.idle()
	for range 3 {
		e.clock.Advance(time.Minute)
		e.rt.Wake()
		time.Sleep(80 * time.Millisecond)
		e.idle()
	}
	for _, id := range ids {
		if s, _, _, _ := e.delivery(id); s != "failed" {
			t.Fatal(s)
		}
	}
	if n := len(e.fake.snapshot()); n > 2*ContentRejectLimit {
		t.Fatalf("发了 %d 条", n)
	}
}
