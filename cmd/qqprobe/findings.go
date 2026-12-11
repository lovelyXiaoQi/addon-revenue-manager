package main

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"arris/internal/qqbot"
)

// 本文件把探测中留存的记录写成报告的各节，并找出与 internal/qqbot 现有假设不符的地方。
// 白名单：字段只写本包认识的路径（不认识的只按类型计数），事件只写本包认识的名字，其余只有数字、类型和代号。

// 群 @ 消息 d 里本包认识的字段。msg_elements 可以嵌套，比较前去掉重复的前缀。
var messageFields = setOf("id", "author", "author.id", "author.member_openid", "author.user_openid", "author.union_openid",
	"author.username", "author.member_role", "author.member_nickname", "author.bot", "author.avatar", "group_openid",
	"union_group_openid", "content", "timestamp", "message_type", "msg_seq", "message_scene", "message_scene.source",
	"message_scene.ext", "message_scene.ext[]", "attachments", "attachments[]", "mentions", "mentions[]", "ark_data",
	"ark_data.prompt", "ark_data.ark_type", "ark_data.ark_name", "ark_data.fields", "msg_elements", "msg_elements[]")

var attachmentFields = setOf("url", "filename", "content_type", "size", "width", "height", "voice_wav_url", "asr_refer_text")
var mentionFields = setOf("id", "username", "member_openid", "member_role", "member_nickname", "scope", "bot", "is_you")
var elementFields = setOf("msg_idx", "message_type", "content", "attachments", "attachments[]", "ark_data", "ark_data.prompt",
	"ark_data.ark_type", "ark_data.ark_name", "ark_data.fields", "msg_elements", "msg_elements[]")

var readyFields = setOf("version", "session_id", "user", "user.id", "user.username", "user.bot", "shard", "shard[]")
var switchFields = setOf("timestamp", "group_openid", "op_member_openid", "union_group_openid")

func setOf(list ...string) map[string]bool {
	m := map[string]bool{}
	for _, s := range list {
		m[s] = true
	}
	return m
}

func knownMessageField(path string) bool {
	if messageFields[path] {
		return true
	}
	for _, sub := range []struct {
		prefix string
		set    map[string]bool
	}{{"attachments[].", attachmentFields}, {"mentions[].", mentionFields}} {
		if rest, ok := strings.CutPrefix(path, sub.prefix); ok {
			return sub.set[rest]
		}
	}
	if rest, ok := strings.CutPrefix(path, "msg_elements[]."); ok {
		for {
			next, more := strings.CutPrefix(rest, "msg_elements[].")
			if !more {
				break
			}
			rest = next
		}
		if elementFields[rest] {
			return true
		}
		if r, ok := strings.CutPrefix(rest, "attachments[]."); ok {
			return attachmentFields[r]
		}
	}
	return false
}

// knownFields 把结构样本分成认识的字段（路径、类型、长度）和不认识的（只按类型计数）。
func knownFields(all []qqbot.Field, known func(string) bool) (fields []qqbot.Field, unknown map[string]int) {
	unknown = map[string]int{}
	for _, f := range all {
		switch {
		case f.Path == ".":
		case known(f.Path):
			fields = append(fields, f)
		default:
			unknown[f.Type]++
		}
	}
	return fields, unknown
}

func countText(m map[string]int) string {
	var parts []string
	total := 0
	for k, n := range m {
		parts = append(parts, fmt.Sprintf("%s ×%d", k, n))
		total += n
	}
	sort.Strings(parts)
	if total == 0 {
		return ""
	}
	return fmt.Sprintf("%d 个（%s）", total, strings.Join(parts, "，"))
}

func formatKnown(fields []qqbot.Field) string {
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		parts = append(parts, f.Path+":"+f.Type)
	}
	return strings.Join(parts, ", ")
}

func (f *flow) build() {
	if f.o.proactiveOnly {
		f.buildProactiveOnly()
		return
	}
	f.mu.Lock()
	events := append([]*got(nil), f.events...)
	traces := append([]phaseTrace(nil), f.traces...)
	dropped := map[string]int{}
	for k, v := range f.dropped {
		dropped[k] = v
	}
	kept := f.kept
	f.mu.Unlock()
	f.buildConnections(events, traces)
	f.buildInbound(events, dropped)
	f.buildSends()
	if len(f.resumes) > 0 || len(f.replay) > 0 {
		lines := []string{"| 测试 | 断开→鉴权 | 鉴权→上线 | 会话 | 结果 | 期间操作人的新 @ 在 RESUMED 前到达 | RESUMED 的 d |", "|---|---|---|---|---|---|---|"}
		lines = append(lines, f.resumes...)
		if len(f.replay) > 0 {
			lines = append(lines, "", "| 旧游标恢复 | 结果 | 补发 | 一对一配上 | 有歧义 | d.id 相同 | 外层 id 相同 | msg_idx 相同 | s 相同 |",
				"|---|---|---|---|---|---|---|---|---|")
			lines = append(lines, f.replay...)
		}
		f.r.section("断线恢复（P02、P05、P15）", lines...)
	}
	if len(f.samplesQ) > 0 {
		lines := []string{"| 取样 | 距开始 | remaining | 之前拨号 | Identify | Resume |", "|---|---|---|---|---|---|"}
		f.r.section("会话配额（P03）", append(lines, f.samplesQ...)...)
	}
	f.r.section("上限", fmt.Sprintf("- 建长连接：用了 %d 次，上限 %d", f.dial.Used(), dialBudget(f.o, f.t)),
		fmt.Sprintf("- 往群里发：发了 %d 条，上限 %d", f.sentN, f.sendCap),
		fmt.Sprintf("- 留存：%d 条记录，%d 字节，上限 %d 条、%d 字节", len(events), kept, maxKeptEvents, maxKeptBytes))
	f.buildUntested()
}

type connKey struct{ phase, conn int }

// buildConnections：P01、P04。每条连接的时序、心跳回执、控制帧、关闭码、READY 和 RESUMED 的结构。
func (f *flow) buildConnections(events []*got, traces []phaseTrace) {
	type row struct {
		dial, hello, auth, online, firstBeat time.Time
		mode, beatD, end                     string
		interval                             time.Duration
		code                                 int
	}
	var order []connKey
	rows := map[connKey]*row{}
	var acks []time.Duration
	counts := map[qqbot.TraceKind]int{}
	var op9 []string
	var codes []int
	for _, t := range traces {
		counts[t.Kind]++
		if t.Kind == qqbot.TraceAck && t.Value == "unexpected" {
			counts["ack_unexpected"]++
		}
		if t.Conn == 0 {
			continue
		}
		k := connKey{t.phase, t.Conn}
		r := rows[k]
		if r == nil {
			r = &row{}
			rows[k] = r
			order = append(order, k)
		}
		switch t.Kind {
		case qqbot.TraceDial:
			r.dial, r.mode = t.At, t.Value
		case qqbot.TraceHello:
			if r.hello.IsZero() {
				r.hello, r.interval = t.At, t.Latency
			}
		case qqbot.TraceIdentify, qqbot.TraceResume:
			r.auth = t.At
		case qqbot.TraceOnline:
			r.online = t.At
		case qqbot.TraceHeartbeat:
			if r.firstBeat.IsZero() {
				r.firstBeat, r.beatD = t.At, t.Value
			}
		case qqbot.TraceAck:
			if t.Value != "unexpected" {
				acks = append(acks, t.Latency)
			}
		case qqbot.TraceClosed:
			r.end, r.code = t.Value, t.Code
			if t.Code != 0 {
				codes = append(codes, t.Code)
			}
		case qqbot.TraceInvalidSession:
			op9 = append(op9, t.Value)
		}
	}
	since := func(a, b time.Time) string {
		if a.IsZero() || b.IsZero() {
			return "—"
		}
		return ms(b.Sub(a))
	}
	lines := []string{"| 连接 | 用途 | 方式 | Hello 周期 | 拨号→Hello | 鉴权→上线 | 首拍距鉴权 | 首拍 d | 结束 |", "|---|---|---|---|---|---|---|---|---|"}
	for i, k := range order {
		r := rows[k]
		interval, beatD, end := "—", r.beatD, r.end
		if r.interval > 0 {
			interval = ms(r.interval)
		}
		switch beatD {
		case "":
			beatD = "—"
		case "null":
		default:
			beatD = "数字"
		}
		if r.code != 0 {
			end = fmt.Sprintf("关闭码 %d", r.code)
		}
		if end == "" {
			end = "—"
		}
		lines = append(lines, fmt.Sprintf("| %d | %s | %s | %s | %s | %s | %s | %s | %s |", i+1, f.kinds[k.phase], r.mode, interval,
			since(r.dial, r.hello), since(r.auth, r.online), since(r.auth, r.firstBeat), beatD, end))
	}
	lines = append(lines, "")
	if len(acks) > 0 {
		sort.Slice(acks, func(i, j int) bool { return acks[i] < acks[j] })
		lines = append(lines, fmt.Sprintf("- 心跳回执延迟：最小 %s，中位 %s，最大 %s（%d 次）", ms(acks[0]), ms(acks[len(acks)/2]), ms(acks[len(acks)-1]), len(acks)))
	} else if len(order) > 0 {
		lines = append(lines, "- 心跳回执：没有")
	}
	lines = append(lines, fmt.Sprintf("- 控制帧：腾讯主动发的 op 1 %d 次；op 7 %d 次；op 9 %d 次%s；不认识的 op %d 次；解不开的帧 %d 次；没在等的回执 %d 次",
		counts[qqbot.TraceServerHeartbeat], counts[qqbot.TraceReconnect], len(op9), listText(" d=", op9), counts[qqbot.TraceUnknownOp],
		counts[qqbot.TraceBadFrame], counts["ack_unexpected"]))
	lines = append(lines, fmt.Sprintf("- 序号：重复 %d 次；倒退 %d 次；隔离 %d 条；握手没走完时收到的 %d 条", counts[qqbot.TraceDuplicate],
		counts[qqbot.TraceRegression], counts[qqbot.TraceHandlerPanic], counts[qqbot.TraceEarly]))
	if counts[qqbot.TraceServerHeartbeat] > 0 {
		f.r.observe(fmt.Sprintf("收到腾讯主动发的 op 1（%d 次）：本包只记录、照常按周期心跳，不立刻回", counts[qqbot.TraceServerHeartbeat]))
	}
	if counts[qqbot.TraceEarly] > 0 {
		f.r.observe(fmt.Sprintf("新建会话的 READY 之前收到了 %d 条分发事件（没交出）", counts[qqbot.TraceEarly]))
	}
	for _, code := range dedupeInts(codes) {
		if _, known := qqbot.DescribeCloseCode(code); !known {
			f.r.mismatch(fmt.Sprintf("关闭码 %d 不在本包的决策表里", code))
		}
	}
	for _, g := range events {
		if g.typ != qqbot.EventReady || g.fields == nil {
			continue
		}
		fields, unknown := knownFields(g.fields, func(p string) bool { return readyFields[p] })
		lines = append(lines, "- READY 的 d："+formatKnown(fields))
		if u := countText(unknown); u != "" {
			lines = append(lines, "- READY 的 d 里本包不认识的字段："+u)
		}
		if r := g.ready; r != nil {
			shard := "没有"
			if r.hasShard {
				shard = fmt.Sprintf("[%d,%d]", r.shard[0], r.shard[1])
			}
			lines = append(lines, fmt.Sprintf("- READY：version %d；shard 回包 %s；user.bot %s；s %s", r.version, shard, yesNo(r.isBot), seqText(g)))
			if r.hasShard && r.shard != [2]int{0, 1} {
				f.r.observe(fmt.Sprintf("READY 回包的 shard 是 %s（请求的是 [0,1]；官方示例是 [0,0]）", shard))
			}
			if !r.isBot {
				f.r.mismatch("READY 的 user.bot 不是 true")
			}
		}
		for _, p := range g.problems {
			f.r.mismatch("READY 解析问题：" + p)
		}
		break
	}
	for _, g := range events {
		if g.typ == qqbot.EventResumed && g.shape != "空字符串" && g.shape != "null" && g.shape != "缺失" {
			f.r.mismatch("RESUMED 的 d 是 " + g.shape + "（规格：空字符串）")
		}
	}
	if len(order) > 0 {
		f.r.section("长连接（P01、P04）", lines...)
	}
}

func seqText(g *got) string {
	if !g.hasSeq {
		return "缺"
	}
	return fmt.Sprint(g.seq)
}

func listText(prefix string, list []string) string {
	if len(list) == 0 {
		return ""
	}
	return "（" + prefix + strings.Join(dedupe(list), "、") + "）"
}

func dedupeInts(list []int) []int {
	seen := map[int]bool{}
	var out []int
	for _, v := range list {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// buildInbound：P05、P09。绑定之后第一条 @ 的结构（认识的字段）、不认识的字段数、解析问题、各条之间的相等关系、开关事件、
// 没留存的事件的计数。
func (f *flow) buildInbound(events []*got, dropped map[string]int) {
	var lines []string
	var problems []string
	ats, msgSeqKinds, extraTotal, counted := 0, map[string]int{}, map[string]int{}, map[string]bool{}
	var skews []time.Duration
	tabled := false
	for _, g := range events {
		if g.typ != qqbot.EventGroupAtMessage || g.msg == nil || g.candidate {
			continue
		}
		ats++
		problems = append(problems, g.problems...)
		if k := g.msg.msgSeqKind; k != "" {
			msgSeqKinds[k]++
		}
		if !g.msg.ts.IsZero() {
			skews = append(skews, g.at.Sub(g.msg.ts))
		}
		if g.fields == nil {
			continue
		}
		fields, unknown := knownFields(g.fields, knownMessageField)
		if !counted[g.msg.id] { // 同一条消息补发的那份不重复计
			counted[g.msg.id] = true
			for k, n := range unknown {
				extraTotal[k] += n
			}
		}
		if !tabled {
			tabled = true
			lines = append(lines, "绑定之后第一条 @ 的 d：", "", "| d 下的路径 | 类型 | 最长 |", "|---|---|---|")
			for _, fl := range fields {
				size := "—"
				if fl.Type == "string" || fl.Type == "array" || fl.Type == "object" {
					size = fmt.Sprint(fl.Len)
				}
				lines = append(lines, fmt.Sprintf("| %s | %s | %s |", fl.Path, fl.Type, size))
			}
			lines = append(lines, "")
		}
	}
	if len(skews) > 0 {
		sort.Slice(skews, func(i, j int) bool { return skews[i] < skews[j] })
		lines = append(lines, fmt.Sprintf("- 收到时刻减消息时间：最小 %s，最大 %s（%d 条，含补发）", ms(skews[0]), ms(skews[len(skews)-1]), len(skews)))
		if skews[0] < -time.Minute {
			f.r.observe("有消息的时间比收到的时刻晚一分钟以上：本机和腾讯的时钟可能有偏差，被动回复的时效按消息时间算会偏")
		}
	}
	if u := countText(extraTotal); u != "" {
		f.r.mismatch("群 @ 消息里有本包没解析的字段：" + u)
	}
	for _, p := range dedupe(problems) {
		f.r.mismatch("群 @ 消息解析问题：" + p)
	}
	for k, n := range msgSeqKinds {
		f.r.mismatch(fmt.Sprintf("入站消息带 msg_seq（%s，%d/%d 条）：官方字段表里没有", k, n, ats))
	}

	rel := []string{"| 对照 | 结果 |", "|---|---|"}
	m := func(name string) *msgInfo {
		if g := f.msgs[name]; g != nil {
			return g.msg
		}
		return nil
	}
	if a2, a3 := m("A2"), m("A3"); a2 != nil && a3 != nil {
		g2, g3 := f.msgs["A2"], f.msgs["A3"]
		rel = append(rel,
			"| A2、A3 的 content | "+same(a2.contentSum, a3.contentSum)+" |",
			"| A2、A3 的 d.id | "+same(a2.id, a3.id)+" |",
			"| A2、A3 的外层 id | "+same(g2.id, g3.id)+" |",
			"| A2、A3 的 msg_idx | "+same(a2.msgIdx, a3.msgIdx)+" |",
			"| A2、A3 的入站 msg_seq | "+same(a2.msgSeq, a3.msgSeq)+" |")
		if a2.id == a3.id {
			f.r.observe("操作人连发的两条 d.id 相同（可能是同一条的重投，也可能是不同的消息共用编号）：按 d.id 去重要先弄清是哪种")
		}
	}
	if a4 := m("A4"); a4 != nil {
		mt := "缺"
		if a4.hasType {
			mt = fmt.Sprint(a4.msgType)
		}
		ref := "缺"
		if a4.refIdx != "" {
			ref = "都不是"
			for _, name := range []string{"A2", "A3"} {
				if x := m(name); x != nil && x.msgIdx != "" && x.msgIdx == a4.refIdx {
					ref = name
				}
			}
		}
		rel = append(rel, "| A4 的 message_type | "+mt+" |", "| A4 的 ref_msg_idx 指向 | "+ref+" |",
			fmt.Sprintf("| A4 的 msg_elements | %d 项 |", a4.elements))
		if a4.hasType && a4.msgType != 103 {
			f.r.observe(fmt.Sprintf("引用消息的 message_type 是 %d（文档：103）", a4.msgType))
		}
	}
	idEqual, total := 0, 0
	for _, name := range []string{"A2", "A3", "A4", "B", "C", "D"} {
		if x := m(name); x != nil {
			total++
			if x.authorID != "" && x.authorID == x.sender {
				idEqual++
			}
		}
	}
	if total > 0 {
		rel = append(rel, fmt.Sprintf("| author.id 等于 member_openid | %d/%d |", idEqual, total))
		if idEqual < total {
			f.r.observe(fmt.Sprintf("author.id 和 member_openid 不同（%d/%d 相同）：身份只用 member_openid", idEqual, total))
		}
	}
	for _, g := range f.switches {
		rel = append(rel, fmt.Sprintf("| %s 的操作人与操作人 | %s |", g.typ, same(g.sw.op, f.operator)))
		l := fmt.Sprintf("- %s：外层 id %s；s %s", g.typ, presence(g.id), seqText(g))
		if g.fields != nil {
			fields, unknown := knownFields(g.fields, func(p string) bool { return switchFields[p] })
			l = fmt.Sprintf("- %s 的 d：%s；外层 id %s；s %s", g.typ, formatKnown(fields), presence(g.id), seqText(g))
			if u := countText(unknown); u != "" {
				l += "；不认识的字段 " + u
			}
		}
		lines = append(lines, l)
		for _, p := range g.problems {
			f.r.mismatch(g.typ + " 解析问题：" + p)
		}
	}
	if len(dropped) > 0 {
		lines = append(lines, "- 没留存（只计数）："+countText(dropped))
	}
	if len(rel) > 2 {
		lines = append(lines, "")
		lines = append(lines, rel...)
	}
	if len(lines) > 0 {
		f.r.section("入站消息（P05、P09）", lines...)
	}
}

func presence(s string) string {
	if s == "" {
		return "缺"
	}
	return "有"
}

// buildSends：P07、P13、P06 的表格，以及明确与文档不符的和要结合条件看的。
func (f *flow) buildSends() {
	if len(f.replies) > 0 {
		lines := []string{"| # | 序号 | 测什么 | 结果 | HTTP | 错误码 | 类别 |", "|---|---|---|---|---|---|---|"}
		for _, r := range f.replies {
			lines = append(lines, fmt.Sprintf("| %d | %d | %s | %s | %s | %s | %s |", r.n, r.seq, r.what, r.res.text, httpText(r.res.http), code(r.res.code), r.res.kind))
		}
		f.r.section("被动回复（P07）", lines...)
		byN := map[int]sendRow{}
		for _, r := range f.replies {
			byN[r.n] = r
		}
		if dup, ok := byN[msgSeqFirst+1]; ok && byN[msgSeqFirst].res.text == "成功" {
			switch {
			case dup.res.text == "成功":
				f.r.mismatch("同一 msg_id 带同一序号重发没有被拒（文档：40054005）")
			case dup.res.text == "失败" && dup.res.code != 40054005:
				f.r.observe(fmt.Sprintf("同一 msg_id 带同一序号重发被拒的错误码是 %d（文档：40054005）", dup.res.code))
			}
		}
		firstFive := byN[msgSeqFirst].res.text == "成功"
		for n := msgSeqFirst + 2; n <= msgSeqFirst+5; n++ {
			if r, ok := byN[n]; !ok || r.res.text != "成功" {
				firstFive = false
				if ok && r.res.text == "失败" {
					f.r.observe(fmt.Sprintf("同一条消息的第 %d 次被动回复失败（错误码 %d）", r.seq, r.res.code))
				}
			}
		}
		if six, ok := byN[msgSeqFirst+6]; ok && firstFive {
			switch {
			case six.res.text == "成功":
				f.r.observe("同一条消息的第 6 次被动回复成功（文档：群里 5 次；机器人开发者是群主或管理员时 50 次，本次没核实）")
			case six.res.text == "失败" && six.res.kind != qqbot.KindReplyExpired:
				f.r.mismatch(fmt.Sprintf("第 6 次被动回复的错误码 %d 不在本包的“回复超时或超次”一类", six.res.code))
			}
		}
		if late, ok := byN[msgWindow+1]; ok && late.res.text == "成功" {
			f.r.mismatch("消息发出 61 分钟后被动回复仍然成功（文档：60 分钟）")
		}
		if early, ok := byN[msgWindow]; ok && early.res.text == "失败" {
			f.r.observe(fmt.Sprintf("消息发出 59 分钟时被动回复失败（错误码 %d）", early.res.code))
		}
	}
	if len(f.contents) > 0 {
		lines := []string{"| # | 测什么 | Markdown | 字数 | UTF-8 字节 | 结果 | HTTP | 错误码 | 类别 |", "|---|---|---|---|---|---|---|---|---|"}
		for _, r := range f.contents {
			lines = append(lines, fmt.Sprintf("| %d | %s | %s | %d | %d | %s | %s | %s | %s |", r.n, r.what, yesNo(r.markdown), r.runes, r.bytes,
				r.res.text, httpText(r.res.http), code(r.res.code), r.res.kind))
		}
		f.r.section("长度和链接（P13）", lines...)
	}
	if len(f.p06) > 0 {
		lines := []string{"| 步骤 | 事件 | 结果 | 码 |", "|---|---|---|---|"}
		f.r.section("主动消息和群推送开关（P06）", append(lines, f.p06...)...)
	}
}

func httpText(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprint(n)
}

func code(n int64) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprint(n)
}

// buildUntested：没做的实测项，以及这次跳过、超时、中止、因停止跳过的步骤。
func (f *flow) buildUntested() {
	if !f.o.longResume {
		f.r.skip("P02 1、5、10 分钟的恢复窗口（--long-resume）")
	}
	f.r.skip("P03 只拨号不鉴权是否扣配额；跨一次重置的取样")
	f.r.skip("P04 首个周期内提前发心跳；受控丢一次回执（本地逻辑已由假网关覆盖）")
	f.r.skip("P06 机器人群内状态接口（白名单）；“主动发言”和“通知”两个开关分开对照")
	if !f.o.replyWindow {
		f.r.skip("P07 59 / 61 分钟的回复时效（--reply-window）")
	}
	f.r.skip("P07 50 条上限（要机器人开发者是群主或管理员的群）；开发者的群角色")
	f.r.skip("P08 关系事件：加入 / 移出机器人、好友增删、单聊推送开关")
	f.r.skip("P09 第二个群、单聊里的身份对照")
	f.r.skip("P10 单聊与跨场景回复")
	f.r.skip("P11 按钮")
	f.r.skip("P12 事件回复（event_id）")
	f.r.skip("P13 平台出口 IP 的链接；群里是否可见、手机和电脑上能否点开（要人看）")
	f.r.skip("P14 长连接断开时的主动发送、次日、限流")
	if !f.o.staleResume {
		f.r.skip("P15 失效会话的 Resume（--stale-resume）")
	}
	f.r.skip("P15 自然发生的 4009、op 7")
	f.r.skip("P16 积压带出（依赖平台）")
	for i, s := range f.r.steps {
		if incomplete(s.Result) {
			f.r.skip(fmt.Sprintf("第 %d 步 %s：%s", i+1, s.Name, s.Result))
		}
	}
}

// incomplete：这一步没有测完（跳过、超时、中止、因停止跳过、没确认、没开始、没连上、作废、口令过期、取样没完成）。
func incomplete(result string) bool {
	for _, p := range []string{"已跳过", "跳过", "超时", "已中止", "因", "未确认", "未开始", "未完成", "没连上", "长连接已停止", "作废", "口令过期"} {
		if strings.HasPrefix(result, p) {
			return true
		}
	}
	return result == "" || strings.Contains(result, "（中止）")
}
