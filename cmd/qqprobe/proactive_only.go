package main

import (
	"context"
	"errors"
	"fmt"

	"arris/internal/qqbot"
)

// --proactive-only：只测主动消息的短流程。预检、确认、建连、口令绑定和默认流程是同一套（停止的判断、发送的出口、
// 两个上限也是）；绑定之后查一次群内状态，往绑定的群发一条主动消息，再回复绑定用的那条 @ 作对照。最多发 2 条、
// 建连 2 次。用来在群主改了开关之后反复复测。

const (
	msgOnlyProactive = 1
	msgOnlyPassive   = 2
)

var proactiveOnlyPlan = []msgSpec{{what: "主动消息"}, {what: "被动回复对照"}}

// botStateStep 查机器人群内状态（官方标明仅白名单机器人可用）。没权限（11253）如实记下，不算失败、不停止。
func (f *flow) botStateStep(ctx context.Context) {
	s := f.begin(ctx, "获取机器人群内状态 GET /v2/groups/{group_openid}/bot_state", "P06")
	if !f.readyToSend(ctx, s) {
		return
	}
	gate := func() error { // 和发送一样：取到凭证之后、请求出门之前再查一次停止状态
		f.latch()
		if ctx.Err() != nil || f.stop != "" {
			return errNotSent
		}
		return nil
	}
	sctx, cancel := f.sendContext(ctx)
	st, err := f.c.GroupBotState(qqbot.WithGate(sctx, gate), f.group)
	cancel()
	var ae *qqbot.APIError
	if !errors.As(err, &ae) {
		ae = nil
	}
	switch {
	case err == nil:
		s.Result = "成功"
		allow := "（没有布尔值）"
		if st.HasAllowProactiveMsg {
			allow = fmt.Sprint(st.AllowProactiveMsg)
		}
		recv, role := recvLabel(st.RecvMsgSetting), roleLabel(st.MemberRole)
		f.botState = []string{"| 字段 | 取值 |", "|---|---|", "| allow_proactive_msg | " + allow + " |",
			"| recv_msg_setting | " + recv + " |", "| member_role | " + role + " |"}
		for _, p := range st.Problems {
			f.r.mismatch("群内状态解析问题：" + p)
		}
		f.status(fmt.Sprintf("成功  allow_proactive_msg=%s  recv_msg_setting=%s  member_role=%s", allow, recv, role))
		return
	case ae != nil && ae.Code == qqbot.CodeNoAPIPermission:
		s.Result = fmt.Sprintf("无权查询（%d）", ae.Code)
		s.HTTPStatus, s.Code, s.Kind = ae.HTTPStatus, ae.Code, ae.Kind
	case errors.Is(err, errNotSent) || ctx.Err() != nil:
		f.latch()
		s.Result = "已中止"
		if f.stop != "" {
			s.Result = f.stopResult
		}
	default:
		s.fail(ctx, err)
		if ae != nil {
			if ae.Kind == qqbot.KindOther && ae.Code != 0 {
				f.r.mismatch(fmt.Sprintf("错误码 %d 不在本包的分类表里（获取机器人群内状态）", ae.Code))
			}
			f.stopErr(ae)
		}
		if f.latch(); f.stop != "" && (ae == nil || ae.Kind == qqbot.KindNetwork) {
			s.Result = f.stopResult // 停止时取消了这次请求：不是接口的失败
		}
	}
	if ctx.Err() == nil {
		f.status(stepStatus(s))
	}
}

// recvLabel 只认官方的三个取值，别的写“其他”，缺失写“缺”。
func recvLabel(v string) string {
	switch v {
	case "all", "only_mention", "mention_and_context":
		return v
	case "":
		return "缺"
	}
	return "其他"
}

func stepStatus(s *step) string {
	switch {
	case s.Code != 0 && s.Result == "失败":
		return fmt.Sprintf("%s %d", s.Result, s.Code)
	case s.HTTPStatus != 0 && s.Result == "失败":
		return fmt.Sprintf("%s HTTP %d", s.Result, s.HTTPStatus)
	}
	return s.Result
}

// proactiveOnce 往绑定的群发一条主动消息（不带消息编号、事件编号、序号），终端上直接打出结论。
func (f *flow) proactiveOnce(ctx context.Context) {
	s := f.begin(ctx, "主动消息（不带消息编号）", "P06")
	var res sendResult
	if f.readyToSend(ctx, s) {
		row := f.send(ctx, msgOnlyProactive, nil, 0)
		f.brief = append(f.brief, row)
		res = row.res
		s.Result, s.HTTPStatus, s.Code, s.Kind = res.text, res.http, res.code, res.kind
	} else {
		res.text = s.Result
	}
	if ctx.Err() == nil {
		f.endPending()
		fmt.Fprintln(f.a.stderr, "       主动消息："+f.proactiveVerdict(res))
	}
}

// proactiveVerdict：成功（带回执）/ 被拒（码）/ 停止（原因）；别的照结果写。
func (f *flow) proactiveVerdict(r sendResult) string {
	switch {
	case r.text == "成功": // send 只在回复里有有效的消息编号时记成功
		return "成功（带回执）"
	case r.text == "失败" && r.code != 0:
		return fmt.Sprintf("被拒（%d）", r.code)
	case r.text == "失败" && r.http != 0:
		return fmt.Sprintf("被拒（HTTP %d）", r.http)
	case r.text == "待核":
		return "待核（发出后没拿到有效回执）"
	case f.stop != "" && !r.sent():
		return "停止（" + f.stop + "）"
	}
	return r.text
}

// passiveControl 回复绑定用的那条 @（序号 1）：确认机器人在群里、能发。
func (f *flow) passiveControl(ctx context.Context) {
	s := f.begin(ctx, "被动回复对照（回复绑定用的那条 @）", "P07")
	if !f.readyToSend(ctx, s) {
		return
	}
	a1 := f.anchorFor("A1")
	if a1 == nil {
		s.Result = "已跳过（没有可用的锚点）"
		f.status(s.Result)
		return
	}
	a1.used++
	row := f.send(ctx, msgOnlyPassive, a1, a1.used)
	f.brief = append(f.brief, row)
	s.Result, s.HTTPStatus, s.Code, s.Kind = row.res.text, row.res.http, row.res.code, row.res.kind
}

// traceLabel 是腾讯回复里的追踪编号（不透明的编号，提工单时腾讯用它查日志）：报告的白名单为它单独放行，但只放行
// 字母、数字和 - _ . : / + =，最长 64 个字符；别的不写原文。
func traceLabel(s string) string {
	if s == "" {
		return "回复里没有"
	}
	ok := len(s) <= 64
	for i := 0; ok && i < len(s); i++ {
		c := s[i]
		ok = c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '_' || c == '.' ||
			c == ':' || c == '/' || c == '+' || c == '='
	}
	if !ok {
		return "（格式不认识，没写）"
	}
	return s
}

// buildProactiveOnly 是这个模式的报告：群内状态、主动消息和被动对照、上限；没测完的步骤列进“没测的”。
func (f *flow) buildProactiveOnly() {
	f.r.section("群内状态（P06）", f.botState...)
	if len(f.brief) > 0 {
		lines := []string{"| # | 测什么 | 消息编号 | 结果 | HTTP | 错误码 | 类别 |", "|---|---|---|---|---|---|---|"}
		for _, r := range f.brief {
			ref := "不带"
			if r.seq > 0 {
				ref = fmt.Sprintf("带（序号 %d）", r.seq)
			}
			lines = append(lines, fmt.Sprintf("| %d | %s | %s | %s | %s | %s | %s |", r.n, r.what, ref, r.res.text, httpText(r.res.http),
				code(r.res.code), r.res.kind))
		}
		if p := f.brief[0]; p.n == msgOnlyProactive && p.res.text == "失败" {
			label := traceLabel(p.res.trace)
			l := "- 主动消息的追踪编号：" + label
			if label == p.res.trace {
				l += "（提工单时把这一行给腾讯）"
			}
			lines = append(lines, "", l)
		}
		f.r.section("主动消息和被动对照（P06、P07）", lines...)
	}
	f.r.section("上限", fmt.Sprintf("- 建长连接：用了 %d 次，上限 %d", f.dial.Used(), dialBudget(f.o, f.t)),
		fmt.Sprintf("- 往群里发：发了 %d 条，上限 %d", f.sentN, f.sendCap))
	for i, s := range f.r.steps {
		if incomplete(s.Result) {
			f.r.skip(fmt.Sprintf("第 %d 步 %s：%s", i+1, s.Name, s.Result))
		}
	}
}
