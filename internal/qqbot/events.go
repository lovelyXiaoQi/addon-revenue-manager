package qqbot

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// 分发事件（op 0）的 t。出处：官方各事件页（E1–E11，2026-07～11）、“WebSocket 方式”页（READY、RESUMED）。
const (
	EventReady           = "READY"
	EventResumed         = "RESUMED"
	EventGroupAtMessage  = "GROUP_AT_MESSAGE_CREATE"
	EventC2CMessage      = "C2C_MESSAGE_CREATE"
	EventGroupAddRobot   = "GROUP_ADD_ROBOT"
	EventGroupDelRobot   = "GROUP_DEL_ROBOT"
	EventGroupMsgReceive = "GROUP_MSG_RECEIVE"
	EventGroupMsgReject  = "GROUP_MSG_REJECT"
	EventFriendAdd       = "FRIEND_ADD"
	EventFriendDel       = "FRIEND_DEL"
	EventC2CMsgReceive   = "C2C_MSG_RECEIVE"
	EventC2CMsgReject    = "C2C_MSG_REJECT"
	EventInteraction     = "INTERACTION_CREATE"
)

// Scene 是消息的场景。
type Scene string

const (
	SceneGroup Scene = "group"
	SceneC2C   Scene = "c2c"
)

// 被动回复的时效和次数（官方“消息收发概述”“发送群聊消息”）：60 分钟；群 5 次（机器人开发者也是该群群主或管理员时
// 50 次，本包不知道这一点，按 5 次），单聊 4 次。
const (
	ReplyWindow     = 60 * time.Minute
	GroupMaxReplies = 5
	C2CMaxReplies   = 4
)

// Event 是一条分发事件。按 Type 解析，对应的指针不为 nil（d 不是对象时都为 nil）；
// 不认识的 Type 原样交出，只有 Raw。字段缺失、类型不对记在 Problems 里，不让连接断掉。
type Event struct {
	Type       string // t；大小写照原样，不认识的也给
	ID         string // 外层 id：事件回复的 event_id 取它（不能拿它代替消息的 d.id）；可能为空
	Seq        int64  // s
	HasSeq     bool
	Session    string // 收到它的会话（READY 的 session_id）；处理它的事务里可以一起存 Session、Seq 作恢复点
	AppID      string // 收到它的机器人（Stream 填；ParseDispatch 解出来的为空）
	ReceivedAt time.Time
	// Raw 是 d 的原文：含消息原文、昵称、各种编号。不要写日志。
	Raw json.RawMessage

	Ready       *Ready
	Message     *InboundMessage // GROUP_AT_MESSAGE_CREATE、C2C_MESSAGE_CREATE
	Group       *GroupEvent     // GROUP_ADD_ROBOT、GROUP_DEL_ROBOT、GROUP_MSG_RECEIVE、GROUP_MSG_REJECT
	Friend      *FriendEvent    // FRIEND_ADD、FRIEND_DEL、C2C_MSG_RECEIVE、C2C_MSG_REJECT
	Interaction *Interaction    // INTERACTION_CREATE

	// Problems：解析时发现的问题，每条一句，只有字段路径和类型，不含原文。最多 20 条。
	Problems []string
}

// Key 是事件的去重键：有外层 id 时是 AppID + t + id（同一个事件重投直接幂等）；没有外层 id 时为空，
// 关系事件按目标、操作、时间做幂等更新，消息用 MessageKey。
func (e *Event) Key() string {
	if e.ID == "" {
		return ""
	}
	return e.AppID + "\x00" + e.Type + "\x00" + e.ID
}

// MessageKey 是消息的去重键：AppID + InboundMessage.Key（几个机器人共用一个库时也不撞）。不是消息或缺要素时为空。
func (e *Event) MessageKey() string {
	if e.Message == nil || e.Message.Key() == "" {
		return ""
	}
	return e.AppID + "\x00" + e.Message.Key()
}

// KnownEventType：t 是本包认识的事件名。报告、Trace 里只写认识的名字，不认识的只计数。
func KnownEventType(t string) bool {
	switch t {
	case EventReady, EventResumed, EventGroupAtMessage, EventC2CMessage, EventGroupAddRobot, EventGroupDelRobot,
		EventGroupMsgReceive, EventGroupMsgReject, EventFriendAdd, EventFriendDel, EventC2CMsgReceive, EventC2CMsgReject,
		EventInteraction:
		return true
	}
	return false
}

// traceType 是 Trace 里写的事件名：认识的照写，不认识的写 unknown，缺失为空。
func traceType(t string) string {
	switch {
	case t == "":
		return ""
	case KnownEventType(t):
		return t
	}
	return "unknown"
}

// ReplyAnchor 返回用这条消息做被动回复要的东西；不是消息、缺 d.id 或缺回复对象时 ok 为假（缺 d.id 不回复）。
func (e *Event) ReplyAnchor() (a ReplyAnchor, ok bool) {
	m := e.Message
	if m == nil || m.ID == "" || m.Target() == "" {
		return ReplyAnchor{}, false
	}
	a = ReplyAnchor{Scene: m.Scene, Target: m.Target(), MsgID: m.ID, EventID: e.ID, MaxReplies: GroupMaxReplies}
	if m.Scene == SceneC2C {
		a.MaxReplies = C2CMaxReplies
	}
	// 时效从腾讯给的消息时间算，不用收到的时刻重置；腾讯的时间比收到的还晚（时钟偏差）时取收到的时刻。
	from := m.Timestamp
	if from.IsZero() || from.After(e.ReceivedAt) {
		from = e.ReceivedAt
		a.Estimated = m.Timestamp.IsZero()
	}
	a.Deadline = from.Add(ReplyWindow)
	return a, true
}

// ReplyAnchor 是被动回复的锚点。同一个 MsgID 的回复序号从 1 起各用一次（同号重发会被当成重复，40054005）；
// 超时重试要用原来的序号和原来的内容。
type ReplyAnchor struct {
	Scene      Scene
	Target     string    // 群：group_openid；单聊：author.user_openid
	MsgID      string    // 发送时填 Message.ReplyTo
	EventID    string    // 事件的外层 id（事件回复用，和 MsgID 二选一；时效、次数官方没写）
	Deadline   time.Time // 消息时间 + 60 分钟
	Estimated  bool      // 消息里没有时间，Deadline 是按收到的时刻算的（可能偏晚）
	MaxReplies int       // 群 5、单聊 4
}

// Message 用这个锚点组一条被动回复：seq 是对它的第几次回复（从 1 起）。
func (a ReplyAnchor) Message(content string, seq int) Message {
	return Message{Content: content, ReplyTo: a.MsgID, Seq: seq}
}

// Expired：到时效了，或者 seq 不在 1～MaxReplies 之间。
func (a ReplyAnchor) Expired(now time.Time, seq int) bool {
	return !now.Before(a.Deadline) || seq < 1 || seq > a.MaxReplies
}

// Ready 是 READY 的 d。
type Ready struct {
	SessionID string
	Version   int
	BotID     string
	BotName   string
	Bot       bool
	Shard     [2]int
	HasShard  bool // 回包带了 shard（官方示例给的是 [0,0]，和请求不一致；只记录，不拿来当下次的请求参数）
	// Replaced：这是一个新会话，取代了之前的（恢复点失效或被清掉）。GapFrom 到这次 READY 之间的事件可能漏收，
	// 不能靠补发找回。
	Replaced bool
	GapFrom  time.Time
}

// InboundMessage 是群里 @机器人 的消息（GROUP_AT_MESSAGE_CREATE）或单聊消息（C2C_MESSAGE_CREATE）。
type InboundMessage struct {
	Scene            Scene
	ID               string // d.id：被动回复填 Message.ReplyTo
	GroupOpenID      string // 只有群
	UnionGroupOpenID string // 机器人关联了第三方应用才有
	Author           Author
	Content          string    // 群里已经去掉了 @机器人 的前缀；两端可能有空格
	Timestamp        time.Time // 零值：没有或解不开
	MessageType      int       // 0 文本、3 ARK、101 并行、102 聊天记录、103 引用
	HasMessageType   bool
	Source           string   // message_scene.source（常见 default）
	MsgIdx           string   // message_scene.ext 里的 msg_idx：本消息的索引
	RefMsgIdx        string   // ext 里的 ref_msg_idx：引用的那条消息的索引
	ExtKeys          []string // ext 里出现过的键（auth_token 只记键名，值丢弃）
	// MsgSeq 是入站的 msg_seq（官方字段表和示例里都没有它，只是去重的提示里提到）：原文和 JSON 类型，
	// MsgSeqKind 为空表示没有这个字段。只用来辨别，不要和出站的 msg_seq、长连接的 s 混用。
	MsgSeq      string
	MsgSeqKind  string
	Attachments []Attachment
	Mentions    []Mention
	Ark         *Ark
	Elements    []Element
}

// Target 是回复的对象：群是 group_openid，单聊是 author.user_openid。
func (m *InboundMessage) Target() string {
	if m.Scene == SceneGroup {
		return m.GroupOpenID
	}
	return m.Author.UserOpenID
}

// SenderID 是发送人在这个场景里的匿名编号：群取 member_openid，单聊取 user_openid。没有时为空——
// 不用 author.id、昵称或 QQ 号补（缺专用编号时不做身份动作）。
func (m *InboundMessage) SenderID() string {
	if m.Scene == SceneGroup {
		return m.Author.MemberOpenID
	}
	return m.Author.UserOpenID
}

// Key 是消息的去重键：场景 + 目的地 + d.id。官方说同一条消息可能多投；每个键至多执行一次指令。
// 缺 d.id 或目的地时为空（这种消息不回复）。
func (m *InboundMessage) Key() string {
	if m.ID == "" || m.Target() == "" {
		return ""
	}
	return string(m.Scene) + "\x00" + m.Target() + "\x00" + m.ID
}

// Author 是消息的发送人。
type Author struct {
	ID             string // 官方说是 OpenID；示例和场景专用的字段相同，但没承诺恒等
	MemberOpenID   string // 群
	UserOpenID     string // 单聊
	UnionOpenID    string
	Username       string
	MemberRole     string // owner / admin / member；不据此给平台权限
	MemberNickname string
	Avatar         string // 头像地址（本包不下载）
	Bot            bool
	BotBad         bool // bot 有但不是布尔：分不清是不是机器人，按机器人对待（不做身份动作）
}

// MaybeBot：作者是机器人，或者分不清（bot 类型不对）。
func (a Author) MaybeBot() bool { return a.Bot || a.BotBad }

// Attachment 是消息附件。
type Attachment struct {
	URL, Filename, ContentType string
	Size, Width, Height        int64
	VoiceWavURL, ASRText       string
}

// Mention 是群消息里被 @ 的人（官方说不含机器人自己）。
type Mention struct {
	ID, Username, MemberOpenID, MemberRole, MemberNickname, Scope string
	Bot, IsYou                                                    bool
}

// Ark 是卡片消息的 ark_data。
type Ark struct {
	Prompt, Type, Name string
	Fields             map[string]string // fields 里的字符串值
}

// Element 是 msg_elements 的一项（可以嵌套，最多解 4 层）。
type Element struct {
	MsgIdx         string
	MessageType    int
	HasMessageType bool
	Content        string
	Attachments    []Attachment
	Ark            *Ark
	Elements       []Element
}

// GroupEvent 是群关系和群推送开关：GROUP_ADD_ROBOT（入群）、GROUP_DEL_ROBOT（被移出）、
// GROUP_MSG_RECEIVE（打开通知）、GROUP_MSG_REJECT（关闭通知）。
type GroupEvent struct {
	GroupOpenID      string
	OpMemberOpenID   string // 操作人；缺少时只按群更新状态
	UnionGroupOpenID string
	Timestamp        time.Time // Unix 秒；零值：没有（不要拿它覆盖更新的已知状态）
}

// FriendEvent 是好友关系和单聊推送开关：FRIEND_ADD、FRIEND_DEL、C2C_MSG_RECEIVE、C2C_MSG_REJECT。
type FriendEvent struct {
	OpenID      string
	Timestamp   time.Time
	Scene       int // 只有 FRIEND_ADD：1000 默认、1001/1002 搜索、1003 群、1004 空间、2001/2002 资料页分享、2003/2004 分享链接
	HasScene    bool
	SceneParam  string // 只有 FRIEND_ADD：分享链接的 callback_data
	ShortCode   string
	UnionOpenID string // author.union_openid
}

// Interaction 是按钮回调（INTERACTION_CREATE）。
type Interaction struct {
	ID                string // PUT /interactions/{id} 用它（不带前缀）
	Type              int    // 11 消息按钮、12 单聊快捷菜单要回应；其余不用
	Scene             string // guild / group / c2c
	ChatType          int    // 0 / 1 / 2
	HasChatType       bool
	ChatTypeBad       bool // chat_type 有但类型不对：场景按冲突算，不当成没给
	Timestamp         time.Time
	GroupOpenID       string
	GroupMemberOpenID string
	UserOpenID        string
	GuildID           string
	ChannelID         string
	Version           int // 没给时是官方说的默认值 1
	ApplicationID     string
	DataType          int
	HasDataType       bool
	ButtonID          string
	ButtonData        string
	UserID            string
	FeatureID         string
	MessageID         string
	FeedbackOpt       string
	Checked           int
	Action            string
	AuthorizeScene    string   // 仅 18/19：setting / dialog
	AuthorizeScope    string   // 仅 18/19：c2c_push / group_push
	ResolvedExtKeys   []string // 反馈（13）等的 resolved.message_scene.ext 里出现过的键（只记键名）
}

// NeedsAck：11、12 要在时限内 PUT 回应一次。
func (i *Interaction) NeedsAck() bool { return i.Type == 11 || i.Type == 12 }

// SceneConsistent：scene 和 chat_type 对得上（没给 chat_type 也算；给了但类型不对不算）。场景冲突时不执行命令。
func (i *Interaction) SceneConsistent() bool {
	want, ok := map[string]int{"guild": 0, "group": 1, "c2c": 2}[i.Scene]
	return ok && !i.ChatTypeBad && (!i.HasChatType || want == i.ChatType)
}

// ───────────────────────── 外层 ─────────────────────────

// frame 是长连接上的一帧：先解外层，d 留原文，再按 t 解（不把所有 d 预设成 map）。
type frame struct {
	Op   int
	S    int64
	HasS bool // s 存在且是非负整数；缺失不能当 0
	T    string
	ID   string
	D    json.RawMessage
	Size int
	// preAuth：读泵收到它时这条连接还没发出鉴权（按收到的时刻判断阶段，不按派发泵处理到它的时刻）。
	preAuth bool
}

// ParseDispatch 解一整帧分发事件（op 0），和长连接收到时一样（给测试、回放用）。不是 op 0 或外层解不开时 ok 为假。
func ParseDispatch(raw []byte, receivedAt time.Time) (ev *Event, ok bool) {
	f, ok := parseFrame(raw)
	if !ok || f.Op != opDispatch {
		return nil, false
	}
	return parseEvent(f, receivedAt), true
}

// parseFrame 解外层。op 必须是整数；s、t、id 类型不对时当没有。
func parseFrame(b []byte) (frame, bool) {
	f := frame{Size: len(b)}
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' {
		return f, false
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(b, &raw) != nil {
		return f, false
	}
	op, ok := jsonInt(raw["op"])
	if !ok || op < 0 || op > 1<<16 {
		return f, false
	}
	f.Op = int(op)
	if s, ok := jsonInt(raw["s"]); ok && s >= 0 {
		f.S, f.HasS = s, true
	}
	f.T = jsonString(raw["t"])
	f.ID = jsonString(raw["id"])
	f.D = raw["d"]
	return f, true
}

// jsonInt 解一个 JSON 整数（不收小数、指数和字符串）。
func jsonInt(raw json.RawMessage) (int64, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || !(raw[0] == '-' || raw[0] >= '0' && raw[0] <= '9') {
		return 0, false
	}
	v, err := strconv.ParseInt(string(raw), 10, 64)
	return v, err == nil
}

// jsonString 解一个 JSON 字符串；别的类型返回空。
func jsonString(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '"' {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// jsonKind 是 JSON 值的类型名；空表示没有这个字段。
func jsonKind(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	switch raw[0] {
	case '"':
		return "string"
	case '{':
		return "object"
	case '[':
		return "array"
	case 't', 'f':
		return "bool"
	case 'n':
		return "null"
	}
	return "number"
}

// ───────────────────────── 按 t 解 d ─────────────────────────

const maxProblems = 20

// parseEvent 按 t 解 d。不 panic；字段缺失、类型不对记进 Problems。
func parseEvent(f frame, now time.Time) *Event {
	p := &fieldParser{}
	ev := &Event{Seq: f.S, HasSeq: f.HasS, ReceivedAt: now, Raw: f.D}
	ev.Type = f.T
	if !validToken(f.T) {
		ev.Type = safeText(f.T, 64)
		p.add("t 不像事件名")
	}
	if f.T == "" {
		p.add("缺 t")
	}
	if f.ID != "" {
		if validID(f.ID) {
			ev.ID = f.ID
		} else {
			p.add("外层 id 不像编号")
		}
	}
	switch f.T {
	case EventReady:
		if o := p.root(f.D); o != nil {
			ev.Ready = parseReady(p, o)
		}
	case EventResumed:
		// d 允许是空字符串、null，不要求对象。
	case EventGroupAtMessage:
		if o := p.root(f.D); o != nil {
			ev.Message = parseMessage(p, o, SceneGroup)
		}
	case EventC2CMessage:
		if o := p.root(f.D); o != nil {
			ev.Message = parseMessage(p, o, SceneC2C)
		}
	case EventGroupAddRobot, EventGroupDelRobot, EventGroupMsgReceive, EventGroupMsgReject:
		if o := p.root(f.D); o != nil {
			ev.Group = parseGroupEvent(p, o)
		}
	case EventFriendAdd, EventFriendDel, EventC2CMsgReceive, EventC2CMsgReject:
		if o := p.root(f.D); o != nil {
			ev.Friend = parseFriendEvent(p, o, f.T == EventFriendAdd)
		}
	case EventInteraction:
		if o := p.root(f.D); o != nil {
			ev.Interaction = parseInteraction(p, o)
		}
	}
	ev.Problems = p.problems
	return ev
}

type jobj map[string]json.RawMessage

// fieldParser 按字段取值，把问题记下来（只记路径和类型）。
type fieldParser struct{ problems []string }

func (p *fieldParser) add(s string) {
	if len(p.problems) < maxProblems {
		p.problems = append(p.problems, s)
	}
}

func asObject(raw json.RawMessage) (jobj, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, false
	}
	var o jobj
	if json.Unmarshal(raw, &o) != nil {
		return nil, false
	}
	return o, true
}

func (p *fieldParser) root(raw json.RawMessage) jobj {
	o, ok := asObject(raw)
	if !ok {
		p.add("d 不是对象（" + orNone(jsonKind(raw)) + "）")
		return nil
	}
	return o
}

func orNone(kind string) string {
	if kind == "" {
		return "缺失"
	}
	return kind
}

// object 取一个对象字段；没有或 null 时 nil，类型不对时记问题。
func (p *fieldParser) object(o jobj, key, path string) jobj {
	raw, ok := o[key]
	if !ok {
		return nil
	}
	switch k := jsonKind(raw); k {
	case "null":
		return nil
	case "object":
		v, ok := asObject(raw)
		if !ok {
			p.add(path + " 解不开")
		}
		return v
	default:
		p.add(path + " 类型不对（" + k + "）")
		return nil
	}
}

// array 取一个数组字段。
func (p *fieldParser) array(o jobj, key, path string) []json.RawMessage {
	raw, ok := o[key]
	if !ok {
		return nil
	}
	switch k := jsonKind(raw); k {
	case "null":
		return nil
	case "array":
		var v []json.RawMessage
		if json.Unmarshal(raw, &v) != nil {
			p.add(path + " 解不开")
			return nil
		}
		return v
	default:
		p.add(path + " 类型不对（" + k + "）")
		return nil
	}
}

// str 取字符串字段。数字也收（照原文，不经过浮点），记一条问题；别的类型记问题、返回空。
func (p *fieldParser) str(o jobj, key, path string) string {
	raw, ok := o[key]
	if !ok {
		return ""
	}
	switch k := jsonKind(raw); k {
	case "string":
		return jsonString(raw)
	case "null":
		return ""
	case "number":
		p.add(path + " 是数字")
		if v := string(bytes.TrimSpace(raw)); utf8.ValidString(v) && len(v) <= 64 {
			return v
		}
		return ""
	default:
		p.add(path + " 类型不对（" + k + "）")
		return ""
	}
}

// id 取编号字段：只收 JSON 字符串，当不透明字符串收；数字（可能经过浮点、丢了精度）、带控制字符、空白或太长的不要，
// 记一条问题——发送、授权要用的编号不能是“猜出来的”。
func (p *fieldParser) id(o jobj, key, path string) string {
	raw, ok := o[key]
	if !ok {
		return ""
	}
	switch k := jsonKind(raw); k {
	case "string":
	case "null":
		return ""
	default:
		p.add(path + " 类型不对（" + k + "）")
		return ""
	}
	s := jsonString(raw)
	if s == "" {
		return ""
	}
	if !validID(s) {
		p.add(path + " 不像编号")
		return ""
	}
	return s
}

func validID(s string) bool {
	if len(s) > 256 || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x21 || r == 0x7f || r == utf8.RuneError || r == 0x2028 || r == 0x2029 || r == 0xfeff {
			return false
		}
	}
	return true
}

// validToken：事件名只有大写字母、数字、下划线。
func validToken(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if !('A' <= b && b <= 'Z' || '0' <= b && b <= '9' || b == '_') {
			return false
		}
	}
	return true
}

// integer 取整数字段；字符串里的整数也收，记一条问题。
func (p *fieldParser) integer(o jobj, key, path string) (int64, bool) {
	raw, ok := o[key]
	if !ok {
		return 0, false
	}
	switch k := jsonKind(raw); k {
	case "number":
		v, ok := jsonInt(raw)
		if !ok {
			p.add(path + " 不是整数")
		}
		return v, ok
	case "string":
		v, err := strconv.ParseInt(strings.TrimSpace(jsonString(raw)), 10, 64)
		if err != nil {
			p.add(path + " 类型不对（string）")
			return 0, false
		}
		p.add(path + " 是字符串")
		return v, true
	case "null":
		return 0, false
	default:
		p.add(path + " 类型不对（" + k + "）")
		return 0, false
	}
}

func (p *fieldParser) small(o jobj, key, path string) (int, bool) {
	v, ok := p.integer(o, key, path)
	if ok && (v < -1<<31 || v > 1<<31-1) {
		p.add(path + " 超出范围")
		return 0, false
	}
	return int(v), ok
}

func (p *fieldParser) boolean(o jobj, key, path string) (bool, bool) {
	raw, ok := o[key]
	if !ok {
		return false, false
	}
	switch k := jsonKind(raw); k {
	case "bool":
		return string(bytes.TrimSpace(raw)) == "true", true
	case "null":
		return false, false
	default:
		p.add(path + " 类型不对（" + k + "）")
		return false, false
	}
}

// rfc3339 取消息时间（RFC3339 字符串，带时区）。是数字时按 Unix 秒收，记一条问题。
func (p *fieldParser) rfc3339(o jobj, key, path string) time.Time {
	raw, ok := o[key]
	if !ok {
		p.add("缺 " + path)
		return time.Time{}
	}
	if jsonKind(raw) == "number" {
		p.add(path + " 是数字")
		return p.unix(o, key, path)
	}
	s := p.str(o, key, path)
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		p.add(path + " 不是 RFC3339")
		return time.Time{}
	}
	return t
}

// unix 取关系事件的时间（Unix 秒）。是 RFC3339 字符串时也收，记一条问题。
func (p *fieldParser) unix(o jobj, key, path string) time.Time {
	raw, ok := o[key]
	if !ok {
		return time.Time{}
	}
	if jsonKind(raw) == "string" {
		if t, err := time.Parse(time.RFC3339, jsonString(raw)); err == nil {
			p.add(path + " 是 RFC3339 字符串")
			return t
		}
	}
	v, ok := p.integer(o, key, path)
	if !ok {
		return time.Time{}
	}
	if v <= 0 || v > 1e11 {
		p.add(path + " 超出范围")
		return time.Time{}
	}
	return time.Unix(v, 0)
}

func parseReady(p *fieldParser, o jobj) *Ready {
	r := &Ready{}
	r.SessionID = p.id(o, "session_id", "d.session_id")
	if r.SessionID == "" {
		p.add("缺 d.session_id")
	}
	r.Version, _ = p.small(o, "version", "d.version")
	if u := p.object(o, "user", "d.user"); u != nil {
		r.BotID = p.id(u, "id", "d.user.id")
		r.BotName = p.str(u, "username", "d.user.username")
		r.Bot, _ = p.boolean(u, "bot", "d.user.bot")
	}
	if sh := p.array(o, "shard", "d.shard"); sh != nil {
		if len(sh) == 2 {
			a, okA := jsonInt(sh[0])
			b, okB := jsonInt(sh[1])
			if okA && okB && a >= 0 && b >= 0 && a < 1<<20 && b < 1<<20 {
				r.Shard, r.HasShard = [2]int{int(a), int(b)}, true
			}
		}
		if !r.HasShard {
			p.add("d.shard 不是两个整数")
		}
	}
	return r
}

func parseMessage(p *fieldParser, o jobj, scene Scene) *InboundMessage {
	m := &InboundMessage{Scene: scene}
	if m.ID = p.id(o, "id", "d.id"); m.ID == "" {
		p.add("缺 d.id")
	}
	if a := p.object(o, "author", "d.author"); a != nil {
		m.Author = Author{
			ID:             p.id(a, "id", "d.author.id"),
			MemberOpenID:   p.id(a, "member_openid", "d.author.member_openid"),
			UserOpenID:     p.id(a, "user_openid", "d.author.user_openid"),
			UnionOpenID:    p.id(a, "union_openid", "d.author.union_openid"),
			Username:       p.str(a, "username", "d.author.username"),
			MemberRole:     p.str(a, "member_role", "d.author.member_role"),
			MemberNickname: p.str(a, "member_nickname", "d.author.member_nickname"),
			Avatar:         p.str(a, "avatar", "d.author.avatar"),
		}
		if raw, has := a["bot"]; has {
			v, ok := p.boolean(a, "bot", "d.author.bot")
			m.Author.Bot, m.Author.BotBad = v, !ok && jsonKind(raw) != "null"
		}
	} else {
		p.add("缺 d.author")
	}
	m.GroupOpenID = p.id(o, "group_openid", "d.group_openid")
	m.UnionGroupOpenID = p.id(o, "union_group_openid", "d.union_group_openid")
	switch {
	case scene == SceneGroup && m.GroupOpenID == "":
		p.add("缺 d.group_openid")
	case scene == SceneGroup && m.Author.MemberOpenID == "":
		p.add("缺 d.author.member_openid")
	case scene == SceneC2C && m.Author.UserOpenID == "":
		p.add("缺 d.author.user_openid")
	}
	if _, ok := o["content"]; !ok {
		p.add("缺 d.content")
	}
	m.Content = p.str(o, "content", "d.content")
	m.Timestamp = p.rfc3339(o, "timestamp", "d.timestamp")
	m.MessageType, m.HasMessageType = p.small(o, "message_type", "d.message_type")
	if sc := p.object(o, "message_scene", "d.message_scene"); sc != nil {
		m.Source = p.str(sc, "source", "d.message_scene.source")
		for _, raw := range p.array(sc, "ext", "d.message_scene.ext") {
			s := jsonString(raw)
			if jsonKind(raw) != "string" {
				p.add("d.message_scene.ext 的元素不是字符串")
				continue
			}
			k, v := splitExt(s)
			if k == "" {
				continue
			}
			if len(m.ExtKeys) < 16 && !containsString(m.ExtKeys, k) {
				m.ExtKeys = append(m.ExtKeys, k)
			}
			switch k {
			case "msg_idx":
				m.MsgIdx = v
			case "ref_msg_idx":
				m.RefMsgIdx = v
			}
			// auth_token 是敏感值：只记键名，值丢掉。
		}
	}
	if raw, ok := o["msg_seq"]; ok {
		m.MsgSeqKind = orNone(jsonKind(raw))
		switch m.MsgSeqKind {
		case "string":
			m.MsgSeq = safeText(jsonString(raw), 64)
		case "number":
			if v := string(bytes.TrimSpace(raw)); len(v) <= 32 {
				m.MsgSeq = v
			}
		}
	}
	for i, raw := range p.array(o, "attachments", "d.attachments") {
		if i >= 32 {
			break
		}
		if a, ok := asObject(raw); ok {
			m.Attachments = append(m.Attachments, parseAttachment(p, a))
		} else {
			p.add("d.attachments 的元素不是对象")
		}
	}
	for i, raw := range p.array(o, "mentions", "d.mentions") {
		if i >= 64 {
			break
		}
		mo, ok := asObject(raw)
		if !ok {
			p.add("d.mentions 的元素不是对象")
			continue
		}
		mn := Mention{
			ID:             p.id(mo, "id", "d.mentions.id"),
			Username:       p.str(mo, "username", "d.mentions.username"),
			MemberOpenID:   p.id(mo, "member_openid", "d.mentions.member_openid"),
			MemberRole:     p.str(mo, "member_role", "d.mentions.member_role"),
			MemberNickname: p.str(mo, "member_nickname", "d.mentions.member_nickname"),
			Scope:          p.str(mo, "scope", "d.mentions.scope"),
		}
		mn.Bot, _ = p.boolean(mo, "bot", "d.mentions.bot")
		mn.IsYou, _ = p.boolean(mo, "is_you", "d.mentions.is_you")
		m.Mentions = append(m.Mentions, mn)
	}
	if ao := p.object(o, "ark_data", "d.ark_data"); ao != nil {
		m.Ark = parseArk(p, ao)
	}
	m.Elements = parseElements(p, p.array(o, "msg_elements", "d.msg_elements"), 1)
	return m
}

// splitExt 按第一个 = 拆 ext 的一项（值里可以有 =）。键只收 ASCII 标识符。
func splitExt(s string) (key, value string) {
	k, v, ok := strings.Cut(s, "=")
	if !ok || !validKey(k) {
		return "", ""
	}
	if !validID(v) {
		v = ""
	}
	return k, v
}

func validKey(k string) bool {
	if k == "" || len(k) > 40 {
		return false
	}
	for i := 0; i < len(k); i++ {
		b := k[i]
		if !('a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9' || b == '_' || b == '-' || b == '$') {
			return false
		}
	}
	return true
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func parseAttachment(p *fieldParser, a jobj) Attachment {
	at := Attachment{
		URL:         p.str(a, "url", "d.attachments.url"),
		Filename:    p.str(a, "filename", "d.attachments.filename"),
		ContentType: p.str(a, "content_type", "d.attachments.content_type"),
		VoiceWavURL: p.str(a, "voice_wav_url", "d.attachments.voice_wav_url"),
		ASRText:     p.str(a, "asr_refer_text", "d.attachments.asr_refer_text"),
	}
	at.Size, _ = p.integer(a, "size", "d.attachments.size")
	at.Width, _ = p.integer(a, "width", "d.attachments.width")
	at.Height, _ = p.integer(a, "height", "d.attachments.height")
	return at
}

func parseArk(p *fieldParser, o jobj) *Ark {
	ark := &Ark{
		Prompt: p.str(o, "prompt", "d.ark_data.prompt"),
		Type:   p.str(o, "ark_type", "d.ark_data.ark_type"),
		Name:   p.str(o, "ark_name", "d.ark_data.ark_name"),
	}
	if fo := p.object(o, "fields", "d.ark_data.fields"); fo != nil {
		ark.Fields = map[string]string{}
		for k, raw := range fo {
			if len(ark.Fields) >= 32 {
				break
			}
			if jsonKind(raw) == "string" {
				ark.Fields[safeText(k, 40)] = jsonString(raw)
			}
		}
	}
	return ark
}

const maxElementDepth = 4

func parseElements(p *fieldParser, list []json.RawMessage, depth int) []Element {
	if len(list) == 0 {
		return nil
	}
	if depth > maxElementDepth {
		p.add("d.msg_elements 嵌套太深")
		return nil
	}
	var out []Element
	for i, raw := range list {
		if i >= 32 {
			break
		}
		o, ok := asObject(raw)
		if !ok {
			p.add("d.msg_elements 的元素不是对象")
			continue
		}
		e := Element{
			MsgIdx:  p.str(o, "msg_idx", "d.msg_elements.msg_idx"),
			Content: p.str(o, "content", "d.msg_elements.content"),
		}
		e.MessageType, e.HasMessageType = p.small(o, "message_type", "d.msg_elements.message_type")
		for j, ar := range p.array(o, "attachments", "d.msg_elements.attachments") {
			if j >= 32 {
				break
			}
			if a, ok := asObject(ar); ok {
				e.Attachments = append(e.Attachments, parseAttachment(p, a))
			}
		}
		if ao := p.object(o, "ark_data", "d.msg_elements.ark_data"); ao != nil {
			e.Ark = parseArk(p, ao)
		}
		e.Elements = parseElements(p, p.array(o, "msg_elements", "d.msg_elements.msg_elements"), depth+1)
		out = append(out, e)
	}
	return out
}

func parseGroupEvent(p *fieldParser, o jobj) *GroupEvent {
	g := &GroupEvent{
		GroupOpenID:      p.id(o, "group_openid", "d.group_openid"),
		OpMemberOpenID:   p.id(o, "op_member_openid", "d.op_member_openid"),
		UnionGroupOpenID: p.id(o, "union_group_openid", "d.union_group_openid"),
		Timestamp:        p.unix(o, "timestamp", "d.timestamp"),
	}
	if g.GroupOpenID == "" {
		p.add("缺 d.group_openid")
	}
	return g
}

func parseFriendEvent(p *fieldParser, o jobj, add bool) *FriendEvent {
	fe := &FriendEvent{
		OpenID:    p.id(o, "openid", "d.openid"),
		Timestamp: p.unix(o, "timestamp", "d.timestamp"),
	}
	if fe.OpenID == "" {
		p.add("缺 d.openid")
	}
	if add {
		fe.Scene, fe.HasScene = p.small(o, "scene", "d.scene")
		fe.SceneParam = p.str(o, "scene_param", "d.scene_param")
		fe.ShortCode = p.str(o, "short_code", "d.short_code")
	}
	if a := p.object(o, "author", "d.author"); a != nil {
		fe.UnionOpenID = p.id(a, "union_openid", "d.author.union_openid")
	}
	return fe
}

func parseInteraction(p *fieldParser, o jobj) *Interaction {
	in := &Interaction{
		ID:                p.id(o, "id", "d.id"),
		Scene:             p.str(o, "scene", "d.scene"),
		GroupOpenID:       p.id(o, "group_openid", "d.group_openid"),
		GroupMemberOpenID: p.id(o, "group_member_openid", "d.group_member_openid"),
		UserOpenID:        p.id(o, "user_openid", "d.user_openid"),
		GuildID:           p.id(o, "guild_id", "d.guild_id"),
		ChannelID:         p.id(o, "channel_id", "d.channel_id"),
		ApplicationID:     p.id(o, "application_id", "d.application_id"),
	}
	if in.ID == "" {
		p.add("缺 d.id")
	}
	var ok bool
	if in.Type, ok = p.small(o, "type", "d.type"); !ok {
		p.add("缺 d.type")
	}
	in.ChatType, in.HasChatType = p.small(o, "chat_type", "d.chat_type")
	if raw, has := o["chat_type"]; has && !in.HasChatType && jsonKind(raw) != "null" {
		in.ChatTypeBad = true
	}
	if _, has := o["timestamp"]; has {
		in.Timestamp = p.rfc3339(o, "timestamp", "d.timestamp")
	}
	in.Version = 1
	if v, ok := p.small(o, "version", "d.version"); ok {
		in.Version = v
	}
	if data := p.object(o, "data", "d.data"); data != nil {
		in.DataType, in.HasDataType = p.small(data, "type", "d.data.type")
		if r := p.object(data, "resolved", "d.data.resolved"); r != nil {
			in.ButtonID = p.str(r, "button_id", "d.data.resolved.button_id")
			in.ButtonData = p.str(r, "button_data", "d.data.resolved.button_data")
			in.UserID = p.id(r, "user_id", "d.data.resolved.user_id")
			in.FeatureID = p.str(r, "feature_id", "d.data.resolved.feature_id")
			in.MessageID = p.id(r, "message_id", "d.data.resolved.message_id")
			in.FeedbackOpt = p.str(r, "feedback_opt", "d.data.resolved.feedback_opt")
			in.Checked, _ = p.small(r, "checked", "d.data.resolved.checked")
			in.Action = p.str(r, "action", "d.data.resolved.action")
			if sc := p.object(r, "message_scene", "d.data.resolved.message_scene"); sc != nil {
				for _, raw := range p.array(sc, "ext", "d.data.resolved.message_scene.ext") {
					if k, _ := splitExt(jsonString(raw)); k != "" && len(in.ResolvedExtKeys) < 16 && !containsString(in.ResolvedExtKeys, k) {
						in.ResolvedExtKeys = append(in.ResolvedExtKeys, k)
					}
				}
			}
			if ad := p.object(r, "authorize_data", "d.data.resolved.authorize_data"); ad != nil {
				in.AuthorizeScene = p.str(ad, "opt_scene", "d.data.resolved.authorize_data.opt_scene")
				in.AuthorizeScope = p.str(ad, "scope", "d.data.resolved.authorize_data.scope")
			}
		}
	}
	return in
}

// boolField 是 op 9 的 d：true / false / 其他（缺失、null、别的类型）。
func boolField(raw json.RawMessage) string {
	switch s := string(bytes.TrimSpace(raw)); s {
	case "true", "false":
		return s
	case "":
		return "缺失"
	}
	return jsonKind(raw)
}
