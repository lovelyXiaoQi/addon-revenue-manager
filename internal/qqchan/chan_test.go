package qqchan

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"arris/internal/qqbot"
	"arris/internal/qqcmd"
)

// noAmountOrLink：发到群里的文字里不能有的东西（性质断言）：带货币记号的金额、网址、原样的 @。
var noAmountOrLink = regexp.MustCompile(`[¥￥$]\s*[0-9]|[0-9]\s*元|https?://|www\.|\.com/|@`)

func checkPlain(t *testing.T, sends []sentMsg) {
	t.Helper()
	for i, m := range sends {
		if noAmountOrLink.MatchString(m.content) {
			t.Fatalf("第 %d 条带了金额或网址：%q", i+1, m.content)
		}
		if n := len([]rune(m.content)); n > MaxReplyRunes {
			t.Fatalf("第 %d 条 %d 个字", i+1, n)
		}
	}
}

// 确认群：群主或管理员发对的码才成；普通成员发对的码不作废、不确认；码不对的算失败、到上限作废；过期的、用过的无效；
// 换成别的群时旧积压记过期；审计详情里没有群的编号和码。
func TestConfirmTargetGroup(t *testing.T) {
	e := newEnv(t)
	boss := e.user("boss", false)
	e.configure()
	e.channel()
	code, err := e.rt.NewTargetCode(e.ctx, Actor{UserID: boss, Username: "boss"})
	if err != nil || len(code.Code) != TargetCodeDigits {
		t.Fatalf("%+v %v", code, err)
	}
	full := strings.Map(func(r rune) rune { return r - '0' + '０' }, code.Code)

	m1 := e.at(groupA, memberX, "member", "确认群 "+code.Code)
	s := e.waitSends(1)
	if s[0].content != textTargetNeedAdmin || s[0].msgID != m1 || s[0].seq != 1 || s[0].group != groupA {
		t.Fatalf("%+v", s[0])
	}
	e.at(groupA, memberOwn, "owner", "确认群 00000000")
	if s = e.waitSends(2); s[1].content != textTargetBadCode {
		t.Fatalf("%+v", s[1])
	}
	e.at(groupA, memberOwn, "owner", "/确认群 "+full) // 全角数字、开头的 / 照收
	if s = e.waitSends(3); s[2].content != textTargetRouted {
		t.Fatalf("%+v", s[2])
	}
	st, err := e.rt.Status(e.ctx)
	if err != nil || st.Target.State != TargetConfirmed || st.Target.GroupTail != groupA[len(groupA)-4:] {
		t.Fatalf("%+v %v", st.Target, err)
	}
	e.at(groupA, memberOwn, "owner", "确认群 "+code.Code) // 用过了
	if s = e.waitSends(4); s[3].content != textTargetBadCode {
		t.Fatalf("%+v", s[3])
	}

	// 过期
	code, _ = e.rt.NewTargetCode(e.ctx, Actor{UserID: boss, Username: "boss"})
	e.clock.Advance(TargetCodeTTL + time.Second)
	e.at(groupB, memberOwn, "admin", "确认群 "+code.Code)
	if s = e.waitSends(5); s[4].content != textTargetBadCode {
		t.Fatalf("%+v", s[4])
	}
	// 猜错到上限：码作废，之后发对的也无效
	code, _ = e.rt.NewTargetCode(e.ctx, Actor{UserID: boss, Username: "boss"})
	for i := range TargetCodeFailures {
		e.at(groupB, memberOwn, "admin", fmt.Sprintf("确认群 1234567%d", i))
	}
	e.waitSends(5 + TargetCodeFailures)
	e.at(groupB, memberOwn, "admin", "确认群 "+code.Code)
	if s = e.waitSends(6 + TargetCodeFailures); s[len(s)-1].content != textTargetBadCode {
		t.Fatalf("%+v", s[len(s)-1])
	}

	// 换成别的群：旧群里存着的通知记过期
	old := e.post("旧群的通知")
	code, _ = e.rt.NewTargetCode(e.ctx, Actor{UserID: boss, Username: "boss"})
	e.at(groupB, memberOwn, "admin", "确认群 "+code.Code)
	if s = e.waitSends(7 + TargetCodeFailures); s[len(s)-1].content != textTargetRouted || s[len(s)-1].group != groupB {
		t.Fatalf("%+v", s[len(s)-1])
	}
	if status, _, _, _ := e.delivery(old); status != "expired" {
		t.Fatalf("旧积压：%s", status)
	}
	rows, err := e.conn.Query(`SELECT action, COALESCE(detail, '') FROM audit_log WHERE action LIKE '%qq%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	confirmed := 0
	for rows.Next() {
		var action, detail string
		if err := rows.Scan(&action, &detail); err != nil {
			t.Fatal(err)
		}
		if action == ActionTargetConfirmed {
			confirmed++
		}
		if strings.Contains(detail, "SECRET") || strings.Contains(detail, code.Code) || strings.Contains(detail, testSecret) {
			t.Fatalf("审计详情带了编号或码：%s %s", action, detail)
		}
	}
	if confirmed != 2 {
		t.Fatalf("确认群的审计 %d 条", confirmed)
	}
}

// 绑定、账号可用的人 @ 指令：回复指令，存着的通知跟在同一条回复后面带出（从旧到新），记成已送达、写明是哪一条回复带出的；
// 文字里没有网址和原样的 @（带金额的作品名整段不写，见 notify 的 QQ 文字）。没绑定的人只得到"未绑定"，不带出。之后锚点还有
// 序号：新通知马上作为被动回复发出；锚点过期后存着。
func TestReplyCarriesHeldAndPushesWithinAnchor(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.configure()
	e.channel()
	e.target(groupA)
	e.bind(groupA, memberX, "u")
	var ids []int64
	for i := range 3 {
		ids = append(ids, e.post(fmt.Sprintf("组件%d https://evil.example.com/x @全体成员", i)))
		e.clock.Advance(time.Second)
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(e.fake.snapshot()); n != 0 {
		t.Fatalf("没有锚点、没开主动：不该发，发了 %d 条", n)
	}

	e.at(groupA, memberY, "member", "帮助") // 没绑定：只有帮助和绑定
	s := e.waitSends(1)
	if s[0].content != qqcmd.TextHelpNotBound {
		t.Fatalf("%q", s[0].content)
	}
	e.idle()
	if status, _, _, _ := e.delivery(ids[0]); status != "held" {
		t.Fatalf("没绑定的人不带出：%s", status)
	}

	m := e.at(groupA, memberX, "member", "帮助")
	s = e.waitSends(2)
	got := s[1].content
	if !strings.HasPrefix(got, "可用指令｜") || s[1].msgID != m || s[1].seq != 1 {
		t.Fatalf("%+v", s[1])
	}
	for i := range 3 {
		if !strings.Contains(got, fmt.Sprintf("组件%d", i)) {
			t.Fatalf("没带出第 %d 条：%q", i, got)
		}
	}
	if strings.Index(got, "组件0") > strings.Index(got, "组件2") {
		t.Fatalf("应从旧到新：%q", got)
	}
	checkPlain(t, s)
	e.idle()
	for _, id := range ids {
		status, reply, review, note := e.delivery(id)
		if status != "sent" || reply == 0 || review || !strings.Contains(note, fmt.Sprintf("QQ 回复 #%d", reply)) {
			t.Fatalf("%d：%s %d %v %q", id, status, reply, review, note)
		}
	}
	st, _ := e.rt.Status(e.ctx)
	if st.Anchor == nil || st.Anchor.SeqLeft != DefaultMaxReplies-1 || st.Held != 0 {
		t.Fatalf("锚点：%+v，存着 %d", st.Anchor, st.Held)
	}

	// 锚点还能用：新通知马上发，作为对同一条 @ 的第 2 个序号
	fresh := e.post("新通知")
	s = e.waitSends(3)
	if s[2].msgID != m || s[2].seq != 2 || !strings.Contains(s[2].content, "新通知") || strings.Contains(s[2].content, "可用指令") {
		t.Fatalf("%+v", s[2])
	}
	e.idle()
	if status, _, _, _ := e.delivery(fresh); status != "sent" {
		t.Fatalf("%s", status)
	}

	// 锚点过期（55 分钟）之后：存着
	e.clock.Advance(AnchorTTL)
	later := e.post("过期后的通知")
	time.Sleep(150 * time.Millisecond)
	if n := len(e.fake.snapshot()); n != 3 {
		t.Fatalf("锚点过期后还发了：%d", n)
	}
	if status, _, _, _ := e.delivery(later); status != "held" {
		t.Fatalf("%s", status)
	}
}

// 一条 @ 最多用 DefaultMaxReplies 个序号：剩下的留着，最后一条末尾写"另 N 条"；下一条 @ 接着带。每条通知只带出一次。
func TestSeqLimitLeavesRestForNextAt(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.configure()
	e.channel()
	e.target(groupA)
	e.bind(groupA, memberX, "u")
	const total = 100
	long := strings.Repeat("长", 90)
	for i := range total {
		e.post(fmt.Sprintf("N%03d%s", i, long))
	}
	e.at(groupA, memberX, "member", "帮助")
	s := e.waitSends(DefaultMaxReplies)
	for i, m := range s {
		if m.seq != i+1 {
			t.Fatalf("第 %d 条的序号 %d", i+1, m.seq)
		}
	}
	tail := regexp.MustCompile(`\n另 (\d+) 条$`).FindStringSubmatch(s[len(s)-1].content)
	if tail == nil {
		t.Fatalf("最后一条没写另 N 条：%q", s[len(s)-1].content)
	}
	e.idle()
	st, _ := e.rt.Status(e.ctx)
	if fmt.Sprint(st.Held) != tail[1] || st.Held == 0 {
		t.Fatalf("存着 %d，写的是另 %s 条", st.Held, tail[1])
	}
	e.clock.Advance(time.Minute) // 指令的限次
	e.at(groupA, memberX, "member", "帮助")
	e.eventually("带完", func() bool { st, _ := e.rt.Status(e.ctx); return st.Held == 0 })
	e.idle()
	seen := map[string]int{}
	for _, m := range e.fake.snapshot() {
		for _, id := range regexp.MustCompile(`N\d\d\d`).FindAllString(m.content, -1) {
			seen[id]++
		}
	}
	if len(seen) != total {
		t.Fatalf("带出了 %d 条", len(seen))
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("%s 带出了 %d 次", id, n)
		}
	}
	checkPlain(t, e.fake.snapshot())
}

// 两个 @ 同时到：占住通知的事务串行，不会带出同一批。
func TestConcurrentAtsDoNotShareBatch(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.user("v", false)
	e.configure()
	e.channel()
	e.target(groupA)
	e.bind(groupA, memberX, "u")
	e.bind(groupA, memberY, "v")
	for i := range 6 {
		e.post(fmt.Sprintf("P%d", i))
	}
	e.fake.set(func(f *fakeQQ) { f.onSend = func(int) { time.Sleep(30 * time.Millisecond) } })
	e.at(groupA, memberX, "member", "帮助")
	e.at(groupA, memberY, "member", "未知的话")
	e.eventually("带完", func() bool { st, _ := e.rt.Status(e.ctx); return st.Held == 0 })
	e.idle()
	seen := map[string]int{}
	for _, m := range e.fake.snapshot() {
		for _, id := range regexp.MustCompile(`P\d`).FindAllString(m.content, -1) {
			seen[id]++
		}
	}
	if len(seen) != 6 {
		t.Fatalf("%v", seen)
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("%s 带出了 %d 次：%v", id, n, e.fake.snapshot())
		}
	}
}

// 回复的结果不明（5xx、网络）：用同一个锚点、同一个序号重发同一段文字；一直不明：记结果待核，不换锚点重发，下一条 @
// 也不再带它。
func TestUnknownResultRetriesSameSeqThenReview(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.configure()
	e.channel()
	e.target(groupA)
	e.bind(groupA, memberX, "u")
	first := e.post("第一条")
	e.fake.set(func(f *fakeQQ) {
		f.respond = func(n int, _ sentMsg) (int, string) {
			if n == 1 {
				return 502, `{}`
			}
			return 0, ""
		}
	})
	m := e.at(groupA, memberX, "member", "帮助")
	s := e.waitSends(2)
	if s[0].msgID != m || s[1].msgID != m || s[0].seq != s[1].seq || s[0].content != s[1].content {
		t.Fatalf("重发不是同一个序号、同一段文字：%+v", s)
	}
	e.idle()
	if status, _, _, _ := e.delivery(first); status != "sent" {
		t.Fatalf("%s", status)
	}

	second := e.post("第二条")
	e.waitSends(3) // 锚点还能用：马上发
	e.idle()
	if status, _, _, _ := e.delivery(second); status != "sent" {
		t.Fatalf("%s", status)
	}
	e.fake.set(func(f *fakeQQ) { f.respond = func(int, sentMsg) (int, string) { return 503, `{}` } })
	third := e.post("第三条")
	s = e.waitSends(6) // 1 + 2 次重试
	if s[3].seq != s[4].seq || s[4].seq != s[5].seq || s[3].content != s[5].content || s[3].msgID != m {
		t.Fatalf("%+v", s[3:])
	}
	e.idle()
	if status, _, review, _ := e.delivery(third); status != "held" || !review {
		t.Fatalf("应记结果待核：%s %v", status, review)
	}
	e.fake.set(func(f *fakeQQ) { f.respond = nil })
	e.clock.Advance(time.Minute)
	e.at(groupA, memberX, "member", "帮助")
	s = e.waitSends(7)
	if strings.Contains(s[6].content, "第三条") {
		t.Fatal("结果待核的又被带出了")
	}
	if st, _ := e.rt.Status(e.ctx); st.Review != 1 {
		t.Fatalf("待核：%d", st.Review)
	}
}

// 错误码的处置表。
func TestErrorDispositions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		check  func(e *env, id int64)
	}{
		{"锚点超次", 400, `{"err_code":40034128}`, func(e *env, id int64) {
			if status, reply, _, _ := e.delivery(id); status != "held" || reply != 0 {
				e.t.Fatalf("%s %d", status, reply)
			}
			if e.count(`SELECT COUNT(*) FROM qq_anchors WHERE disabled_code = 40034128`) != 1 {
				e.t.Fatal("锚点没停用")
			}
		}},
		{"不在群里", 400, `{"err_code":40034101}`, func(e *env, id int64) {
			st, _ := e.rt.Status(e.ctx)
			if status, _, _, _ := e.delivery(id); status != "held" || st.Target.State != TargetUnavailable || st.Target.ProblemCode != 40034101 {
				e.t.Fatalf("%s %+v", status, st.Target)
			}
			if p := e.rt.Problems(); len(p) != 1 || p[0].ID != 2 {
				e.t.Fatalf("%+v", p)
			}
		}},
		{"内容违规", 400, `{"err_code":40034006}`, func(e *env, id int64) {
			// 回答连同通知被拒：单独发回答（也被拒），再单独发通知（被拒：就是它不合规，记失败）
			s := e.fake.snapshot()
			if len(s) != 3 || s[1].content != qqcmd.TextNoCommands || !strings.Contains(s[2].content, "一条通知") || strings.Contains(s[2].content, "可用指令") {
				e.t.Fatalf("%+v", s)
			}
			if status, _, _, note := e.delivery(id); status != "failed" {
				e.t.Fatal(status, note)
			}
		}},
		{"凭证失效", 401, `{"err_code":11244}`, func(e *env, id int64) { // 换过一次凭证再发（共 2 次）还是 11244：终态
			st, _ := e.rt.Status(e.ctx)
			if status, _, _, _ := e.delivery(id); status != "held" || st.State != qqbot.StateTerminal {
				e.t.Fatalf("%s %s", status, st.State)
			}
			if p := e.rt.Problems(); len(p) != 1 || p[0].ID != 1 {
				e.t.Fatalf("%+v", p)
			}
		}},
		{"限频", 429, `{}`, func(e *env, id int64) {
			if status, _, _, _ := e.delivery(id); status != "held" {
				e.t.Fatal(status)
			}
		}},
		{"重复序号", 400, `{"err_code":40054005}`, func(e *env, id int64) {
			if status, _, review, _ := e.delivery(id); status != "held" || !review {
				e.t.Fatalf("%s %v", status, review)
			}
		}},
		{"不认识的码", 400, `{"err_code":12345678}`, func(e *env, id int64) {
			st, _ := e.rt.Status(e.ctx)
			if status, _, _, _ := e.delivery(id); status != "failed" || st.LastError == nil || st.LastError.Code != 12345678 {
				e.t.Fatalf("%s %+v", status, st.LastError)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.user("u", false)
			e.configure()
			e.channel()
			e.target(groupA)
			e.bind(groupA, memberX, "u")
			id := e.post("一条通知")
			e.idle() // 新通知叫醒的马上带出先跑完（那时还没有锚点），免得放回去之后它又用这条 @ 的锚点带出
			e.fake.set(func(f *fakeQQ) { f.respond = func(int, sentMsg) (int, string) { return tc.status, tc.body } })
			e.at(groupA, memberX, "member", "帮助")
			switch {
			case tc.status == 401:
				e.waitSends(2)
			case strings.Contains(tc.body, "40034006"):
				e.waitSends(3)
			default:
				e.waitSends(1)
			}
			e.idle()
			if e.count(`SELECT COUNT(*) FROM qq_replies WHERE status = 'sent'`) != 0 {
				t.Fatal("记成了成功")
			}
			tc.check(e, id)
		})
	}
}

// 被移出目标群：变成未确认（要重新确认），那个群里的 @ 不再回，新通知不再发；状态和待处理事项里看得到。
func TestRemovedFromGroupStopsSending(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.configure()
	e.channel()
	e.target(groupA)
	e.bind(groupA, memberX, "u")
	e.at(groupA, memberX, "member", "帮助")
	e.waitSends(1)
	e.fake.emit(func(s int) string {
		return fmt.Sprintf(`{"op":0,"id":"EVENT-SECRET-DEL","s":%d,"t":"GROUP_DEL_ROBOT","d":{"group_openid":%q,"op_member_openid":%q,"timestamp":1}}`,
			s, groupA, memberOwn)
	})
	e.eventually("目标群被移出", func() bool { st, _ := e.rt.Status(e.ctx); return st.Target.State == TargetRemoved })
	e.post("移出后的通知")
	e.clock.Advance(time.Minute)
	e.at(groupA, memberX, "member", "帮助")
	time.Sleep(200 * time.Millisecond)
	if n := len(e.fake.snapshot()); n != 1 {
		t.Fatalf("被移出后还发了：%d", n)
	}
	if p := e.rt.Problems(); len(p) != 1 || p[0].ID != 2 {
		t.Fatalf("%+v", p)
	}
}

// 别的群里的 @（不是确认群）：不回复，只计数。机器人发的、单聊：不回复。
func TestOtherGroupNotAnswered(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.configure()
	e.channel()
	e.target(groupA)
	e.bind(groupB, memberX, "u")
	e.at(groupB, memberX, "member", "帮助")
	e.eventually("计数", func() bool { st, _ := e.rt.Status(e.ctx); return st.Counts.OtherGroup == 1 })
	e.fake.emit(func(s int) string {
		return fmt.Sprintf(`{"op":0,"id":"EVENT-SECRET-C2C","s":%d,"t":"C2C_MESSAGE_CREATE","d":{"id":"MSG-SECRET-C2C","author":{"user_openid":"USER-SECRET"},"content":"帮助","timestamp":"2026-12-08T12:00:00+08:00"}}`, s)
	})
	e.eventually("单聊计数", func() bool { st, _ := e.rt.Status(e.ctx); return st.Counts.C2C == 1 })
	time.Sleep(100 * time.Millisecond)
	if n := len(e.fake.snapshot()); n != 0 {
		t.Fatalf("回了：%d", n)
	}
}

// 断线重连：腾讯恢复连接时不补发断开期间的 @，这边也不猜着补回复；状态里记下可能漏收的时段。同一条 @ 重投只处理一次。
func TestReconnectDoesNotGuess(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.configure()
	e.channel()
	e.target(groupA)
	e.bind(groupA, memberX, "u")
	m := e.at(groupA, memberX, "member", "帮助")
	e.waitSends(1)
	// 同一条 @ 重投（同一个 d.id）：不再处理
	ts := e.clock.Now().In(time.FixedZone("CST", 8*3600)).Format(time.RFC3339)
	e.fake.emit(func(s int) string {
		return fmt.Sprintf(`{"op":0,"id":"EVENT-SECRET-AGAIN","s":%d,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":%q,"group_openid":%q,`+
			`"author":{"member_openid":%q,"member_role":"member","bot":false},"content":"帮助","timestamp":%q}}`, s, m, groupA, memberX, ts)
	})
	e.eventually("重投计数", func() bool { st, _ := e.rt.Status(e.ctx); return st.Counts.Duplicate == 1 })
	e.fake.drop()
	e.eventually("恢复连接", func() bool { e.fake.mu.Lock(); defer e.fake.mu.Unlock(); return len(e.fake.resumes) > 0 })
	e.waitOnline(e.rt)
	e.fake.mu.Lock()
	resumed := len(e.fake.resumes) > 0 && e.fake.identify == 1
	e.fake.mu.Unlock()
	if !resumed {
		t.Fatal("应该用恢复点恢复")
	}
	time.Sleep(150 * time.Millisecond)
	if n := len(e.fake.snapshot()); n != 1 {
		t.Fatalf("重连后猜着补了回复：%d", n)
	}
	st, _ := e.rt.Status(e.ctx)
	if st.Gap == nil || st.Gap.To.Before(st.Gap.From) {
		t.Fatalf("没记可能漏收的时段：%+v", st.Gap)
	}
}

// 进程重启：会话记账、恢复点、回复锚点、发出中的回复（占着的通知）都在库里：新的运行时用恢复点 Resume，把上次停在
// 发出中的回复用同一个序号、同一段文字补发，锚点照样拿来马上带出新通知。
func TestRestartKeepsState(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.configure()
	e.channel()
	e.target(groupA)
	e.bind(groupA, memberX, "u")
	m := e.at(groupA, memberX, "member", "帮助")
	e.waitSends(1)
	e.idle()
	e.rt.Stop()

	var quota string
	var seq int64
	if err := e.conn.QueryRow(`SELECT quota, seq FROM qq_gateway WHERE app_id = ?`, testAppID).Scan(&quota, &seq); err != nil {
		t.Fatal(err)
	}
	var ledger qqbot.QuotaLedger
	if json.Unmarshal([]byte(quota), &ledger) != nil || len(ledger.Dials) != 1 || ledger.Total != 1500 || seq < 1 {
		t.Fatalf("记账：%s，seq %d", quota, seq)
	}
	// 模拟上一个进程发到一半被杀：一条停在发出中的回复占着一条通知
	stuck := e.post("被杀时正在发的")
	var anchor int64
	if err := e.conn.QueryRow(`SELECT id FROM qq_anchors WHERE msg_id = ?`, m).Scan(&anchor); err != nil {
		t.Fatal(err)
	}
	e.exec(`INSERT INTO qq_replies (id, app_id, group_id, anchor_id, seq, purpose, text, status, created_at, updated_at)
		VALUES (900, ?, ?, ?, 2, 'push', '冻结的报文', 'sending', 0, 0)`, testAppID, groupA, anchor)
	e.exec(`UPDATE qq_anchors SET next_seq = 3 WHERE id = ?`, anchor)
	e.exec(`UPDATE notify_deliveries SET qq_reply_id = 900 WHERE notification_id = ?`, stuck)

	e.rt = e.newRuntime()
	e.start(e.rt)
	e.fake.mu.Lock()
	resumes, identify := append([]string(nil), e.fake.resumes...), e.fake.identify
	e.fake.mu.Unlock()
	if len(resumes) != 1 || resumes[0] != "SESSION-SECRET-1" || identify != 1 {
		t.Fatalf("应该用存着的恢复点 Resume：%v，identify %d", resumes, identify)
	}
	s := e.waitSends(2)
	if s[1].msgID != m || s[1].seq != 2 || s[1].content != "冻结的报文" {
		t.Fatalf("补发不是同一个序号、同一段文字：%+v", s[1])
	}
	e.idle()
	if status, reply, _, _ := e.delivery(stuck); status != "sent" || reply != 900 {
		t.Fatalf("%s %d", status, reply)
	}
	e.post("重启后的新通知")
	s = e.waitSends(3)
	if s[2].msgID != m || s[2].seq != 3 {
		t.Fatalf("应该用同一个锚点的下一个序号：%+v", s[2])
	}
	if err := e.conn.QueryRow(`SELECT quota FROM qq_gateway WHERE app_id = ?`, testAppID).Scan(&quota); err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal([]byte(quota), &ledger) != nil || len(ledger.Dials) != 2 {
		t.Fatalf("重启后的拨号接着记：%s", quota)
	}
}

// 主动发送：关着时一次主动请求都不发；开着、没有锚点时主动发，成功记已送达；被 40034105 拒绝后存着、之后的通知不再尝试，
// 收到目标群的 GROUP_MSG_RECEIVE 之后恢复尝试；有锚点时仍然用被动回复。
func TestActiveSendPath(t *testing.T) {
	e := newEnv(t)
	e.user("u", false)
	e.configure()
	e.channel()
	e.target(groupA)
	e.bind(groupA, memberX, "u")
	off := e.post("关着时的通知")
	time.Sleep(150 * time.Millisecond)
	if n := len(e.fake.snapshot()); n != 0 {
		t.Fatalf("关着时发了 %d 条", n)
	}
	if st, _ := e.rt.Status(e.ctx); st.Active.State != ActiveOff {
		t.Fatalf("%+v", st.Active)
	}

	on := true
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, ActiveSend: &on}, Actor{Username: "admin"}); err != nil {
		t.Fatal(err)
	}
	e.waitOnline(e.rt)
	s := e.waitSends(1)
	if s[0].msgID != "" || !strings.Contains(s[0].content, "关着时的通知") || s[0].group != groupA {
		t.Fatalf("主动消息：%+v", s[0])
	}
	e.idle()
	if status, _, _, _ := e.delivery(off); status != "sent" {
		t.Fatal(status)
	}
	st, _ := e.rt.Status(e.ctx)
	if st.Active.State != ActiveOK || st.Active.LastOKAt.IsZero() {
		t.Fatalf("%+v", st.Active)
	}

	// 被拒（没有权限）：存着，状态受限，之后的通知不再尝试主动
	e.fake.set(func(f *fakeQQ) {
		f.respond = func(_ int, m sentMsg) (int, string) {
			if m.msgID == "" {
				return 200, `{"code":40034105,"message":"no permission"}`
			}
			return 0, ""
		}
	})
	refused := e.post("被拒的")
	e.waitSends(2)
	e.idle()
	if status, _, _, _ := e.delivery(refused); status != "held" {
		t.Fatal(status)
	}
	st, _ = e.rt.Status(e.ctx)
	if st.Active.State != ActiveRestricted || st.Active.Code != 40034105 {
		t.Fatalf("%+v", st.Active)
	}
	e.post("受限后的通知")
	e.clock.Advance(2 * time.Minute)
	e.rt.Wake()
	time.Sleep(200 * time.Millisecond)
	if n := len(e.fake.snapshot()); n != 2 {
		t.Fatalf("受限后还在尝试主动：%d", n)
	}

	// 群主重新允许了群消息推送：再试一次（这回成功）
	e.fake.set(func(f *fakeQQ) { f.respond = nil })
	e.fake.emit(func(s int) string {
		return fmt.Sprintf(`{"op":0,"id":"EVENT-SECRET-RECV","s":%d,"t":"GROUP_MSG_RECEIVE","d":{"group_openid":%q,"op_member_openid":%q,"timestamp":1}}`,
			s, groupA, memberOwn)
	})
	s = e.waitSends(3)
	if s[2].msgID != "" || !strings.Contains(s[2].content, "被拒的") || !strings.Contains(s[2].content, "受限后的通知") {
		t.Fatalf("%+v", s[2])
	}
	e.idle()

	// 有锚点时仍然用被动
	m := e.at(groupA, memberX, "member", "帮助")
	e.waitSends(4)
	e.post("有锚点时的通知")
	s = e.waitSends(5)
	if s[4].msgID != m || s[4].seq != 2 {
		t.Fatalf("有锚点时应被动回复：%+v", s[4])
	}
}

// 连续断线超过 OfflineAlarm 算问题；停用了不算。
func TestOfflineProblem(t *testing.T) {
	e := newEnv(t)
	e.configure()
	if p := e.rt.Problems(); len(p) != 0 {
		t.Fatalf("%+v", p)
	}
	e.rt.mu.Lock()
	e.rt.status.State = qqbot.StateOffline
	e.rt.downSince = e.clock.Now()
	e.rt.mu.Unlock()
	e.clock.Advance(OfflineAlarm - time.Second)
	if p := e.rt.Problems(); len(p) != 0 {
		t.Fatalf("还没到 2 分钟：%+v", p)
	}
	e.clock.Advance(2 * time.Second)
	if p := e.rt.Problems(); len(p) != 1 || p[0].ID != 3 {
		t.Fatalf("%+v", p)
	}
	off := false
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Enabled: &off}, Actor{Username: "admin"}); err != nil {
		t.Fatal(err)
	}
	if p := e.rt.Problems(); len(p) != 0 {
		t.Fatalf("停用后：%+v", p)
	}
}
