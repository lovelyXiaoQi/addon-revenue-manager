package main

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/qqbot"
)

// --proactive-only：假腾讯上跑一遍短流程。人只做一件事：带口令 @机器人，终端问时输入 y。

func onlyHuman(h *human, before func()) func() {
	p := h.p
	return func() {
		_ = h.on("继续输入 y 回车", func() { h.say("y") }) && h.bind() &&
			h.on("等待中", func() {
				if before != nil {
					before()
				}
				p.f.at("A1", fakeText+" 探测 "+h.code, "", 0)
			}) && h.confirmBind()
	}
}

// stateLog 是 bot_state 的请求（路径、请求时已经收到几条消息）和 /gateway/bot 的次数。
func (f *fakeTencent) stateLog() ([]string, []int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.stateCalls...), append([]int(nil), f.stateAt...), f.gatewayN
}

func mustContain(t *testing.T, what, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("%s里缺“%s”：\n%s", what, want, text)
		}
	}
}

func mustNotContain(t *testing.T, what, text string, list ...string) {
	t.Helper()
	for _, s := range list {
		if strings.Contains(text, s) {
			t.Errorf("%s里不该有“%s”：\n%s", what, s, text)
		}
	}
}

// 主动消息成功：群内状态写三个字段，主动一条（不带消息编号、序号）、被动对照一条（回复 A1、序号 1），
// 建连 1 次，预检之外不再取网关；报告只有这个模式的几节。
func TestProactiveOnlySucceeds(t *testing.T) {
	p := newProbeRun(t)
	h := &human{t: t, p: p}
	p.act(onlyHuman(h, nil))
	code := p.run(context.Background(), "--proactive-only")
	text, term := p.report(t), p.term.String()
	sends, conns := p.f.snapshot()
	if code != exitOK {
		t.Errorf("退出码 %d", code)
	}
	assertSends(t, sends, 2, 2)
	if len(sends) != 2 || sends[0].content != "【探测 1/2】主动消息" || sends[0].msgID != "" || sends[0].seq != 0 ||
		sends[1].content != "【探测 2/2】被动回复对照" || sends[1].msgID != "MSG-ID-SECRET-A1" || sends[1].seq != 1 {
		t.Fatalf("发的不对：%+v", sends)
	}
	if conns != 1 {
		t.Errorf("建连 %d 次", conns)
	}
	calls, at, gw := p.f.stateLog()
	if len(calls) != 1 || calls[0] != "/v2/groups/"+fakeGroup+"/bot_state" || at[0] != 0 {
		t.Errorf("群内状态：%v，请求时已收到 %v 条", calls, at)
	}
	if gw != 2 {
		t.Errorf("取网关 %d 次（应只有预检的 2 次）", gw)
	}
	mustContain(t, "报告", text, "模式：只测主动消息（--proactive-only）",
		"| 5 | 确认 |  | 已确认 |", "| 6 | 建长连接（意图 1<<25） | P01 P04 | 成功 |",
		"| 7 | 在要测的群里 @机器人，带上终端显示的口令 | P01 P05 P09 | 已绑定 |",
		"| 8 | 获取机器人群内状态 GET /v2/groups/{group_openid}/bot_state | P06 | 成功 |",
		"| 9 | 主动消息（不带消息编号） | P06 | 成功 |", "| 10 | 被动回复对照（回复绑定用的那条 @） | P07 | 成功 |",
		"、群内状态（P06）\n", "| allow_proactive_msg | false |", "| recv_msg_setting | only_mention |", "| member_role | member |",
		"、主动消息和被动对照（P06、P07）\n", "| 1 | 主动消息 | 不带 | 成功 |  |  |  |", "| 2 | 被动回复对照 | 带（序号 1） | 成功 |  |  |  |",
		"、上限\n- 建长连接：用了 1 次，上限 2\n- 往群里发：发了 2 条，上限 2\n", "脱敏复查：替换 0 处")
	mustNotContain(t, "报告", text, "追踪编号", "长连接（P01、P04）", "入站消息", "会话配额", "断线恢复", "长度和链接", "被动回复（P07）",
		"- 留存：", "没测的", "P11 按钮", "joined_at", "member_openid")
	mustContain(t, "终端", term, "往群里发        最多 2 条", "建长连接        最多 2 次", "每条开头        【探测 n/2】",
		"[8/10] 获取机器人群内状态", "       成功  allow_proactive_msg=false  recv_msg_setting=only_mention  member_role=member",
		"[9/10] 主动消息（不带消息编号）", "【探测 1/2】主动消息  成功\n       主动消息：成功（带回执）\n", "[10/10] 被动回复对照")
	if t.Failed() || testing.Verbose() {
		t.Logf("报告：\n%s\n终端：\n%s", text, term)
	}
	assertClean(t, "报告", text)
	assertClean(t, "终端", term)
	assertClean(t, "标准输出", p.out.String())
	if strings.Contains(text, h.code) {
		t.Error("口令进了报告")
	}
}

// 主动消息被 40034105 拒绝：报告里有 HTTP 状态码、业务码、类别和追踪编号（回复头或回复体），没有远端的 message；
// 被动对照照常发出。没权限不是停止类的失败，这一次算测完。
func TestProactiveOnlyRejected(t *testing.T) {
	for _, tc := range []struct{ name, header, trace string }{
		{"回复头", "7f3a9c2e-5b1d4e8f", "7f3a9c2e-5b1d4e8f"},
		{"回复体", "", "TRACE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProbeRun(t)
			p.f.push, p.f.failMessage, p.f.traceHeader = false, "REMOTE-MESSAGE 主动消息发送失败，无权限", tc.header
			h := &human{t: t, p: p}
			p.act(onlyHuman(h, nil))
			code := p.run(context.Background(), "--proactive-only")
			text, term := p.report(t), p.term.String()
			sends, _ := p.f.snapshot()
			if code != exitOK || len(sends) != 2 {
				t.Errorf("退出码 %d，发了 %d 条", code, len(sends))
			}
			mustContain(t, "报告", text, "| 9 | 主动消息（不带消息编号） | P06 | 失败 | 400 | 40034105 | no_permission |",
				"| 1 | 主动消息 | 不带 | 失败 | 400 | 40034105 | no_permission |", "| 2 | 被动回复对照 | 带（序号 1） | 成功 |",
				"\n- 主动消息的追踪编号："+tc.trace+"（提工单时把这一行给腾讯）\n", "- 往群里发：发了 2 条，上限 2")
			mustContain(t, "终端", term, "【探测 1/2】主动消息  失败 40034105\n       主动消息：被拒（40034105）\n")
			mustNotContain(t, "报告", text, "REMOTE-MESSAGE", "无权限", "停止：")
			mustNotContain(t, "终端", term, "REMOTE-MESSAGE", "无权限", tc.trace)
			if t.Failed() || testing.Verbose() {
				t.Logf("报告：\n%s\n终端：\n%s", text, term)
			}
			assertClean(t, "报告", text)
			assertClean(t, "终端", term)
		})
	}
}

// 群内状态没权限（11253）：如实记“无权查询（11253）”，不算失败、不停止（HTTP 401 也不停），主动和被动照常发。
func TestProactiveOnlyBotStateNoPermission(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusUnauthorized} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			p := newProbeRun(t)
			p.f.stateStatus, p.f.stateBody = status, `{"code":11253,"message":"REMOTE-MESSAGE no permission","trace_id":"t1"}`
			h := &human{t: t, p: p}
			p.act(onlyHuman(h, nil))
			code := p.run(context.Background(), "--proactive-only")
			text, term := p.report(t), p.term.String()
			sends, _ := p.f.snapshot()
			if code != exitOK || len(sends) != 2 {
				t.Errorf("退出码 %d，发了 %d 条", code, len(sends))
			}
			mustContain(t, "报告", text, fmt.Sprintf("| 获取机器人群内状态 GET /v2/groups/{group_openid}/bot_state | P06 | 无权查询（11253） | %d | 11253 |", status),
				"| 9 | 主动消息（不带消息编号） | P06 | 成功 |", "| 10 | 被动回复对照（回复绑定用的那条 @） | P07 | 成功 |")
			mustContain(t, "终端", term, "       无权查询（11253）\n", "主动消息：成功（带回执）")
			mustNotContain(t, "报告", text, "群内状态（P06）", "停止：", "REMOTE-MESSAGE", "不在本包的分类表里", "没测的")
		})
	}
}

// 群内状态的字段缺失、类型不对：取值写成固定的说法，问题记进“不符”，不写原文。
func TestProactiveOnlyBotStateOddFields(t *testing.T) {
	p := newProbeRun(t)
	p.f.stateStatus, p.f.stateBody = 200, `{"allow_proactive_msg":"REMOTE-TRUE","recv_msg_setting":"REMOTE-SETTING","member_role":7}`
	h := &human{t: t, p: p}
	p.act(onlyHuman(h, nil))
	p.run(context.Background(), "--proactive-only")
	text := p.report(t)
	mustContain(t, "报告", text, "| allow_proactive_msg | （没有布尔值） |", "| recv_msg_setting | 其他 |", "| member_role | 其他 |",
		"- 群内状态解析问题：allow_proactive_msg 类型不对（string）", "- 群内状态解析问题：member_role 是数字")
	mustNotContain(t, "报告", text, "REMOTE-")
}

// 预检遇到停止类的失败：0 发送、0 建连、不查群内状态，也不请人确认。
func TestProactiveOnlyPreflightStop(t *testing.T) {
	p := newProbeRun(t)
	newClient := p.app.newClient
	p.app.newClient = func(id, sec string) *qqbot.Client {
		c := newClient(id, sec)
		base, hc := c.HTTP.Transport, *c.HTTP
		hc.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/old/gateway/bot" {
				return reply(http.StatusTooManyRequests, `{"err_code":0}`), nil
			}
			return base.RoundTrip(r)
		})
		c.HTTP = &hc
		return c
	}
	h := &human{t: t, p: p}
	p.act(onlyHuman(h, nil))
	if code := p.run(context.Background(), "--proactive-only"); code != exitIncomplete {
		t.Errorf("退出码 %d", code)
	}
	sends, conns := p.f.snapshot()
	calls, _, _ := p.f.stateLog()
	if len(sends) != 0 || conns != 0 || len(calls) != 0 {
		t.Fatalf("预检停止之后：发了 %d 条、连了 %d 次、查了 %d 次群内状态", len(sends), conns, len(calls))
	}
	text := p.report(t)
	mustContain(t, "报告", text, "模式：只测主动消息（--proactive-only）", "停止：取网关 GET /gateway/bot（旧域名 （其他主机））：限频（HTTP 429）",
		"- 长连接和群里的各项：预检时已停止，没有建长连接，也没有往群里发")
	if strings.Contains(p.term.String(), "继续输入 y 回车") {
		t.Error("预检停止之后不该再请人确认")
	}
}

// 绑定时两个来源带同一个口令：作废，0 发送，也不查群内状态。
func TestProactiveOnlyTwoSourcesSendNothing(t *testing.T) {
	for _, order := range []string{"别的群先到", "按 y 之后才到"} {
		t.Run(order, func(t *testing.T) {
			p := newProbeRun(t)
			p.timing.settle = humanWait // 晚到的第二个来源一到就作废，不会等满
			h := &human{t: t, p: p}
			p.act(func() {
				_ = h.on("继续输入 y 回车", func() { h.say("y") }) && h.bind() && h.on("等待中", func() {
					if order == "别的群先到" {
						p.f.atFrom(otherGroup, otherUser, false, "O1", "探测 "+h.code, "", 0, "")
					}
					p.f.at("A1", "探测 "+h.code, "", 0)
				}) && h.on("是你刚发的那条吗", func() { h.say("y") }) && order == "按 y 之后才到" && h.on("核对有没有别的来源", func() {
					p.f.atFrom(otherGroup, otherUser, false, "O1", "探测 "+h.code, "", 0, "")
				})
			})
			if code := p.run(context.Background(), "--proactive-only"); code != exitIncomplete {
				t.Errorf("退出码 %d", code)
			}
			sends, _ := p.f.snapshot()
			calls, _, _ := p.f.stateLog()
			if len(sends) != 0 || len(calls) != 0 {
				t.Fatalf("口令出现在两个来源：发了 %d 条、查了 %d 次群内状态", len(sends), len(calls))
			}
			text := p.report(t)
			mustContain(t, "报告", text, "| P01 P05 P09 | 作废（口令出现在多个来源） |", "| P06 | 已跳过（没有绑定群） |",
				"| P07 | 已跳过（没有绑定群） |", "- 往群里发：发了 0 条，上限 2")
			mustContain(t, "终端", p.term.String(), "主动消息：已跳过（没有绑定群）")
		})
	}
}

// 现有的停止逻辑在这个模式下同样生效：限频（群内状态回 429）、绑定之后口令冲突、长连接终态。
func TestProactiveOnlyStops(t *testing.T) {
	t.Run("群内状态回429", func(t *testing.T) {
		p := newProbeRun(t)
		p.f.stateStatus, p.f.stateBody = http.StatusTooManyRequests, `{}`
		h := &human{t: t, p: p}
		p.act(onlyHuman(h, nil))
		if code := p.run(context.Background(), "--proactive-only"); code != exitIncomplete {
			t.Errorf("退出码 %d", code)
		}
		if sends, _ := p.f.snapshot(); len(sends) != 0 {
			t.Fatalf("限频之后还发了 %d 条", len(sends))
		}
		mustContain(t, "报告", p.report(t), "| 获取机器人群内状态 GET /v2/groups/{group_openid}/bot_state | P06 | 失败 | 429 |  | rate_limited |",
			"| 主动消息（不带消息编号） | P06 | 因限频跳过 |", "| 被动回复对照（回复绑定用的那条 @） | P07 | 因限频跳过 |", "停止：限频（HTTP 429）")
		mustContain(t, "终端", p.term.String(), "       失败 HTTP 429\n", "主动消息：停止（限频（HTTP 429））")
	})

	t.Run("绑定之后口令冲突", func(t *testing.T) {
		p := newProbeRun(t)
		h := &human{t: t, p: p}
		processed := make(chan struct{})
		var once sync.Once
		hook := p.app.streamHook
		p.app.streamHook = func(o *qqbot.StreamOptions) {
			hook(o)
			handle := o.Handler
			o.Handler = func(ctx context.Context, ev *qqbot.Event) error {
				err := handle(ctx, ev)
				if ev.Message != nil && ev.Message.ID == "MSG-ID-SECRET-LATE" {
					once.Do(func() { close(processed) })
				}
				return err
			}
		}
		p.f.onSend = func(n int) { // 主动消息到了假腾讯：别的群带着同一个口令 @，等探测处理完才回这一条
			if n != 1 {
				return
			}
			p.f.emitLocked(func(s int) string {
				return fmt.Sprintf(`{"op":0,"id":"EVENT-ID-SECRET-LATE","s":%d,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":"MSG-ID-SECRET-LATE",`+
					`"group_openid":%q,"author":{"member_openid":%q,"bot":false},"content":"探测 %s","timestamp":%q}}`,
					s, otherGroup, otherUser, h.code, time.Now().Format(time.RFC3339))
			})
			select {
			case <-processed:
			case <-time.After(humanWait):
				t.Error("探测没处理冲突的那条")
			}
		}
		p.act(onlyHuman(h, nil))
		if code := p.run(context.Background(), "--proactive-only"); code != exitIncomplete {
			t.Errorf("退出码 %d", code)
		}
		if sends, _ := p.f.snapshot(); len(sends) != 1 {
			t.Fatalf("口令冲突之后还发了 %d 条", len(sends)-1)
		}
		mustContain(t, "报告", p.report(t), "停止：口令出现在多个来源（绑定之后）", "在这之前已往绑定的群发出 1 条",
			"| 被动回复对照（回复绑定用的那条 @） | P07 | 因口令冲突跳过 |", "- 往群里发：发了 1 条，上限 2")
	})

	t.Run("等绑定时长连接终态", func(t *testing.T) {
		p := newProbeRun(t)
		h := &human{t: t, p: p}
		p.act(func() {
			_ = h.on("继续输入 y 回车", func() { h.say("y") }) && h.bind() && h.on("等待中", func() {
				p.f.mu.Lock()
				c := p.f.live.c
				p.f.mu.Unlock()
				_ = c.Close(4915, "")
			})
		})
		if code := p.run(context.Background(), "--proactive-only"); code != exitIncomplete {
			t.Errorf("退出码 %d", code)
		}
		sends, conns := p.f.snapshot()
		calls, _, _ := p.f.stateLog()
		if len(sends) != 0 || conns != 1 || len(calls) != 0 {
			t.Fatalf("终态之后：发了 %d 条、连了 %d 次、查了 %d 次群内状态", len(sends), conns, len(calls))
		}
		mustContain(t, "报告", p.report(t), "| 获取机器人群内状态 GET /v2/groups/{group_openid}/bot_state | P06 | 因终态跳过 |",
			"| 主动消息（不带消息编号） | P06 | 因终态跳过 |", "停止：长连接终态：关闭码 4915：机器人被封禁")
		mustContain(t, "终端", p.term.String(), "主动消息：停止（长连接终态：关闭码 4915：机器人被封禁）")
	})
}

// 上限：一直断线时建连不超过 2 次；步骤重复跑也只发得出 2 条。
func TestProactiveOnlyCaps(t *testing.T) {
	p := newProbeRun(t)
	h := &human{t: t, p: p}
	p.act(func() {
		_ = h.on("继续输入 y 回车", func() { h.say("y") }) && h.bind() && h.on("等待中", func() { h.keepDropping(6) })
	})
	p.run(context.Background(), "--proactive-only")
	if sends, conns := p.f.snapshot(); conns > 2 || len(sends) != 0 {
		t.Fatalf("确认时说最多建连 2 次：实际 %d 次，发了 %d 条", conns, len(sends))
	}
	mustContain(t, "报告", p.report(t), "- 建长连接：用了 2 次，上限 2")

	// 发送条数：主动、被动对照、群内状态三步各跑三遍，实际只发出 2 条
	p = newProbeRun(t)
	c := p.app.newClient(testAppID, testSecret)
	c.APIBase, c.TokenURL = p.f.srv.URL+"/new", p.f.srv.URL+"/new/app/getAppAccessToken"
	f := newFlow(p.app, &report{}, c, p.timing, flowOptions{proactiveOnly: true}, 10)
	f.lines = make(chan string)
	f.group, f.operator = fakeGroup, fakeMember
	f.keep("A1", &got{at: time.Now(), typ: qqbot.EventGroupAtMessage,
		msg: &msgInfo{id: "MSG-ID-SECRET-A1", group: fakeGroup, sender: fakeMember, ts: time.Now()}})
	ctx := context.Background()
	for range 3 {
		f.botStateStep(ctx)
		f.proactiveOnce(ctx)
		f.passiveControl(ctx)
	}
	sends, _ := p.f.snapshot()
	assertSends(t, sends, 2, 2)
	if len(sends) != 2 || f.sentN != 2 || f.sendCap != 2 {
		t.Fatalf("发了 %d 条（计数 %d，上限 %d）", len(sends), f.sentN, f.sendCap)
	}
	if got := f.brief[len(f.brief)-1].res.text; got != "已跳过（超出确认的条数）" {
		t.Errorf("第三遍：%s", got)
	}
}

// 和别的可选参数同时给：参数错误，不发请求、不写报告。只给 --proactive-only 时照常预检，确认时显示 2 条、2 次。
func TestProactiveOnlyFlags(t *testing.T) {
	for _, other := range []string{"--long-resume", "--reply-window", "--stale-resume"} {
		for _, args := range [][]string{{"--proactive-only", other}, {other, "--proactive-only"}} {
			tr := newTestRun(t)
			tr.env = map[string]string{envAppID: testAppID, envAppSecret: testSecret}
			if code := tr.run(t, context.Background(), args...); code != exitUsage {
				t.Errorf("%v：退出码 %d", args, code)
			}
			if !strings.Contains(tr.stderr.String(), "--proactive-only 不能和 --long-resume、--reply-window、--stale-resume 一起用") {
				t.Errorf("%v：%s", args, tr.stderr.String())
			}
			if list, _ := filepath.Glob(filepath.Join(tr.dir, "qqprobe-*.txt")); len(list) != 0 || len(tr.fake.calls) != 0 {
				t.Errorf("%v：不该发请求、写报告", args)
			}
		}
	}
	tr := newTestRun(t)
	tr.env = map[string]string{envAppID: testAppID, envAppSecret: testSecret}
	if code := tr.run(t, context.Background(), "--proactive-only"); code != exitIncomplete { // 没人确认
		t.Fatalf("%d %s", code, tr.stderr.String())
	}
	text := tr.report(t)
	mustContain(t, "报告", text, "模式：只测主动消息（--proactive-only）", "| 5 | 确认 |  | 未确认 |", "- 长连接和群里的各项：没有确认",
		"- 建长连接：用了 0 次，上限 2", "- 往群里发：发了 0 条，上限 2")
	mustNotContain(t, "报告", text, "会话配额", "P11 按钮", "与本包现有假设不符的地方")
	mustContain(t, "终端", tr.stderr.String(), "[5/10] 确认", "往群里发        最多 2 条", "建长连接        最多 2 次", "要人配合        在群里带口令 @机器人 一次")

	tr = newTestRun(t)
	if code := tr.app.run(context.Background(), []string{"--help"}); code != exitOK || !strings.Contains(tr.stdout.String(), "--proactive-only") {
		t.Errorf("帮助里缺 --proactive-only：%s", tr.stdout.String())
	}
}

func TestTraceAndRecvLabels(t *testing.T) {
	for in, want := range map[string]string{
		"": "回复里没有", "0a1b2c3d4e5f": "0a1b2c3d4e5f", "7f3a9c2e-5b1d:4e8f/AB+c=": "7f3a9c2e-5b1d:4e8f/AB+c=",
		"has space": "（格式不认识，没写）", "追踪": "（格式不认识，没写）", "a|b": "（格式不认识，没写）", strings.Repeat("a", 65): "（格式不认识，没写）",
	} {
		if got := traceLabel(in); got != want {
			t.Errorf("%q：%s", in, got)
		}
	}
	for in, want := range map[string]string{"all": "all", "only_mention": "only_mention", "mention_and_context": "mention_and_context",
		"": "缺", "everything": "其他"} {
		if got := recvLabel(in); got != want {
			t.Errorf("%q：%s", in, got)
		}
	}
}
