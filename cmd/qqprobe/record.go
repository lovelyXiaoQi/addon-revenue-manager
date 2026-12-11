package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"arris/internal/qqbot"
)

// 留存：长连接交来的事件在 onEvent 里先路由，要留的只抽出报告和后续步骤要用的字段，做成一条小记录（got）；
// 解析结果（正文、附件、嵌套元素）和原文 d 在 onEvent 返回之后就不再被引用。记录的大小算进字节预算。
//   - 绑定之前：只留带口令的 @，而且只留确认要用的几项（群、人、消息编号、消息时间、群内角色、是不是机器人）。
//   - 绑定之后：只留绑定的群里操作人的 @（正文只留摘要，用来比“两条是不是同一句话”）、这个群的推送开关事件。
//   - READY / RESUMED 是握手结果，不受样本上限挡：有人在等它们。
//   - 别的只按类别计数。

const (
	maxKeptEvents = 2000
	maxKeptBytes  = 1 << 20
	maxSamples    = 8 // 结构样本（字段路径和类型）每类最多留几条
	recordBase    = 256
)

// got 是留存的一条事件。
type got struct {
	phase   int
	at      time.Time
	typ     string // 本包认识的事件名
	id      string // 外层 id
	seq     int64
	hasSeq  bool
	session string

	candidate bool          // 绑定之前带口令的 @
	problems  []string      // 解析问题（本包写好的说法，带已知的字段路径）
	fields    []qqbot.Field // 结构样本
	shape     string        // RESUMED 的 d 的形态
	msg       *msgInfo
	sw        *switchInfo
	ready     *readyInfo
}

type msgInfo struct {
	id, group, sender, authorID, role  string
	msgIdx, refIdx, msgSeq, msgSeqKind string
	contentSum                         string // 正文的摘要（只用来比相等）
	maybeBot                           bool
	ts                                 time.Time
	msgType                            int
	hasType                            bool
	elements                           int
}

type switchInfo struct{ group, op string }

type readyInfo struct {
	version         int
	shard           [2]int
	hasShard, isBot bool
}

// size 是这条记录引用的字节数（字符串、结构样本、问题，加固定开销）。
func (g *got) size() int {
	n := recordBase + len(g.typ) + len(g.id) + len(g.session) + len(g.shape)
	for _, p := range g.problems {
		n += len(p) + 16
	}
	for _, f := range g.fields {
		n += len(f.Path) + len(f.Type) + 32
	}
	if m := g.msg; m != nil {
		n += 128 + len(m.id) + len(m.group) + len(m.sender) + len(m.authorID) + len(m.role) + len(m.msgIdx) + len(m.refIdx) +
			len(m.msgSeq) + len(m.msgSeqKind) + len(m.contentSum)
	}
	if s := g.sw; s != nil {
		n += 32 + len(s.group) + len(s.op)
	}
	if g.ready != nil {
		n += 48
	}
	return n
}

// strs 是记录里的编号类字符串（收尾时在报告里再查一遍）。
func (g *got) strs() []string {
	out := []string{g.id, g.session}
	if m := g.msg; m != nil {
		out = append(out, m.id, m.group, m.sender, m.authorID, m.msgIdx, m.refIdx, m.msgSeq)
	}
	if s := g.sw; s != nil {
		out = append(out, s.group, s.op)
	}
	return out
}

func contentDigest(s string) string {
	sum := sha256.Sum256([]byte("qqprobe\x00" + s))
	return hex.EncodeToString(sum[:8])
}

func cap20(list []string) []string {
	if len(list) > 20 {
		list = list[:20]
	}
	return append([]string(nil), list...)
}

func newMsgInfo(m *qqbot.InboundMessage, full bool) *msgInfo {
	mi := &msgInfo{id: m.ID, group: m.GroupOpenID, sender: m.SenderID(), role: roleLabel(m.Author.MemberRole),
		maybeBot: m.Author.MaybeBot(), ts: m.Timestamp}
	if !full {
		return mi
	}
	mi.authorID = m.Author.ID
	mi.msgIdx, mi.refIdx = m.MsgIdx, m.RefMsgIdx
	mi.msgSeq, mi.msgSeqKind = m.MsgSeq, m.MsgSeqKind
	mi.contentSum = contentDigest(m.Content)
	mi.msgType, mi.hasType = m.MessageType, m.HasMessageType
	mi.elements = len(m.Elements)
	return mi
}

// roleLabel 只认 owner / admin / member，别的写“其他”，缺失写“缺”。
func roleLabel(r string) string {
	switch r {
	case "owner", "admin", "member":
		return r
	case "":
		return "缺"
	}
	return "其他"
}

// onEvent 是长连接的 Handler：路由、抽字段、按预算留存，原样的事件不往下传。
func (f *flow) onEvent(p int, ev *qqbot.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	g := &got{phase: p, at: time.Now(), typ: ev.Type, id: ev.ID, seq: ev.Seq, hasSeq: ev.HasSeq, session: ev.Session}
	ctrl := false
	m := ev.Message
	switch {
	case ev.Type == qqbot.EventReady || ev.Type == qqbot.EventResumed:
		ctrl = true
		if ev.Type == qqbot.EventResumed {
			g.shape = describeRaw(ev.Raw)
			break
		}
		if r := ev.Ready; r != nil {
			g.ready = &readyInfo{version: r.Version, shard: r.Shard, hasShard: r.HasShard, isBot: r.Bot}
		}
		if f.samples["READY"] < 2 {
			f.samples["READY"]++
			g.fields, g.problems = qqbot.Fields(ev.Raw), cap20(ev.Problems)
		}
	case ev.Type == qqbot.EventGroupAtMessage && m != nil:
		switch {
		case f.group == "":
			if f.bindCode == "" || m.Author.MaybeBot() || !hasCode(m.Content, f.bindCode) { // 机器人（或分不清）的不会是候选
				f.dropped["绑定之前的 @ 消息"]++
				return
			}
			g.candidate, g.msg = true, newMsgInfo(m, false) // 确认要用的几项，别的不留
		case f.boundCode != "" && !m.Author.MaybeBot() && hasCode(m.Content, f.boundCode) &&
			(m.GroupOpenID != f.group || m.SenderID() != f.operator):
			// 绑定之后别的群或别的人带着同一个口令：不管消息时间多早、什么时候送到，都停下（余下的发送全部跳过）
			f.dropped["绑定之后别的来源带口令的 @ 消息"]++
			f.haltAsync("因口令冲突跳过", reasonCodeConflict)
			return
		case m.GroupOpenID != f.group:
			f.dropped["别的群的 @ 消息"]++
			return
		case m.SenderID() != f.operator || m.Author.MaybeBot():
			f.dropped["同一个群别人或机器人的 @ 消息"]++
			return
		default:
			g.msg, g.problems = newMsgInfo(m, true), cap20(ev.Problems)
			if f.samples["at"] < maxSamples {
				f.samples["at"]++
				g.fields = qqbot.Fields(ev.Raw)
			}
		}
	case (ev.Type == qqbot.EventGroupMsgReject || ev.Type == qqbot.EventGroupMsgReceive) && ev.Group != nil:
		if f.group == "" || ev.Group.GroupOpenID != f.group {
			f.dropped["别的群或绑定之前的推送开关"]++
			return
		}
		g.sw, g.problems = &switchInfo{group: ev.Group.GroupOpenID, op: ev.Group.OpMemberOpenID}, cap20(ev.Problems)
		if f.samples["switch"] < maxSamples {
			f.samples["switch"]++
			g.fields = qqbot.Fields(ev.Raw)
		}
	default:
		f.dropped[dropCategory(ev.Type)]++
		return
	}
	size := g.size()
	if !ctrl && (len(f.events) >= maxKeptEvents || f.kept+size > maxKeptBytes) {
		f.dropped["超出留存上限"]++
		return
	}
	f.kept += size
	for _, s := range g.strs() {
		if utf8.RuneCountInString(s) >= 3 && len(f.secrets) < 20000 {
			f.secrets[s] = true
		}
	}
	f.events = append(f.events, g)
	select {
	case f.notify <- struct{}{}:
	default:
	}
}

// dropCategory 是没留存的事件的类别（固定的几个说法）。
func dropCategory(t string) string {
	switch t {
	case qqbot.EventC2CMessage:
		return "单聊消息"
	case qqbot.EventFriendAdd, qqbot.EventFriendDel, qqbot.EventC2CMsgReceive, qqbot.EventC2CMsgReject:
		return "好友和单聊推送"
	case qqbot.EventGroupAddRobot, qqbot.EventGroupDelRobot:
		return "群关系"
	case qqbot.EventInteraction:
		return "按钮互动"
	case qqbot.EventGroupAtMessage:
		return "解析不出的 @ 消息"
	case qqbot.EventGroupMsgReject, qqbot.EventGroupMsgReceive:
		return "别的群或绑定之前的推送开关"
	}
	return "不认识的类型"
}

// describeRaw 是 d 的类型（不写键名、不写取值）。
func describeRaw(raw json.RawMessage) string {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return "缺失"
	}
	fs := qqbot.Fields(raw)
	if len(fs) == 0 {
		return "缺失"
	}
	switch top := fs[0]; {
	case top.Type == "string" && top.Len == 0:
		return "空字符串"
	case top.Type == "object":
		return "对象（" + strconv.Itoa(top.Len) + " 个键）"
	case top.Type == "array":
		return "数组（" + strconv.Itoa(top.Len) + " 项）"
	default:
		return top.Type
	}
}
