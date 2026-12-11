package qqbot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// msg_type 的取值（官方“发送群聊消息”页）：0 纯文本、2 Markdown、7 富媒体、8 图文卡片；单聊另有 6 输入中状态。
const (
	msgTypeText     = 0
	msgTypeMarkdown = 2
	// TODO: 7 富媒体（先上传到 /v2/groups/{group_openid}/files 拿 file_info）、8 图文卡片、按钮（keyboard）没做。
)

// Message 是要发的一条消息。
type Message struct {
	Markdown bool   // 为真时 Content 按 Markdown 发（msg_type=2，2026-04-23 起群和单聊不用申请模板），否则是纯文本
	Content  string // 群里写 <qqbot-at-everyone /> 可以 @全体成员（机器人要是群管理员，每群每天 1 次）
	// 被动回复：ReplyTo 是触发的那条消息的编号（事件 d.id），Seq 是对它的第几次回复（从 1 起；同一编号加同一序号
	// 重复发送会被当成重复，40054005）。群里 60 分钟内最多回 5 次（开发者是群主或管理员时 50 次），单聊 4 次。
	// 都不填就是主动消息（群里要群主打开“机器人主动在群聊内发言”）。
	ReplyTo string
	Seq     int
	// EventID 是用事件编号（事件最外层的 id）回复，和 ReplyTo 二选一。群：GROUP_ADD_ROBOT、GROUP_MSG_RECEIVE、
	// INTERACTION_CREATE；单聊：FRIEND_ADD、C2C_MSG_RECEIVE、INTERACTION_CREATE。
	EventID string
}

// Sent 是发送成功后腾讯给的回执。
type Sent struct {
	ID        string // 消息编号（撤回用）
	Timestamp string // 发送时间原文（官方：RFC3339，东八区）
}

type messageBody struct {
	MsgType  int           `json:"msg_type"`
	Content  string        `json:"content,omitempty"`
	Markdown *markdownBody `json:"markdown,omitempty"`
	MsgID    string        `json:"msg_id,omitempty"`
	MsgSeq   int           `json:"msg_seq,omitempty"`
	EventID  string        `json:"event_id,omitempty"`
}

type markdownBody struct {
	Content string `json:"content"`
}

// SendGroup 往群里发一条消息。
func (c *Client) SendGroup(ctx context.Context, groupOpenID string, m Message) (*Sent, error) {
	return c.sendMessage(ctx, "/v2/groups/", groupOpenID, m)
}

// SendC2C 给一个用户发单聊消息。ReplyTo 也可以是群消息的编号：私聊回复那条群消息的发送者（要是好友，
// 次数和群里的回复共用）。
func (c *Client) SendC2C(ctx context.Context, userOpenID string, m Message) (*Sent, error) {
	return c.sendMessage(ctx, "/v2/users/", userOpenID, m)
}

func (c *Client) sendMessage(ctx context.Context, prefix, openID string, m Message) (*Sent, error) {
	body, err := m.body()
	if err != nil {
		return nil, err
	}
	if openID == "" || strings.ContainsAny(openID, "/?#") {
		return nil, &APIError{Kind: KindOther, Message: "接收方编号不对"}
	}
	var r struct {
		ID        string          `json:"id"`
		Timestamp json.RawMessage `json:"timestamp"`
	}
	if err := c.call(ctx, http.MethodPost, prefix+url.PathEscape(openID)+"/messages", body, &r); err != nil {
		return nil, err
	}
	if r.ID == "" || !validID(r.ID) {
		// 官方：要有有效回执才算发出去了。没有消息编号的 2xx 是“已受理、结果待核”：不能当成已送达，也不能换序号重发。
		return nil, &APIError{HTTPStatus: http.StatusOK, Kind: KindUnconfirmed, Message: "回复里没有消息编号"}
	}
	ts := stringValue(r.Timestamp)
	if ts == "" && len(r.Timestamp) > 0 && r.Timestamp[0] != 'n' {
		ts = string(r.Timestamp) // 有的回复把时间写成数字
	}
	return &Sent{ID: r.ID, Timestamp: ts}, nil
}

func (m Message) body() (*messageBody, error) {
	switch {
	case strings.TrimSpace(m.Content) == "":
		return nil, &APIError{Kind: KindOther, Message: "消息内容是空的"}
	case m.ReplyTo != "" && m.EventID != "":
		return nil, &APIError{Kind: KindOther, Message: "消息编号和事件编号只能用一个"}
	case m.Seq < 0 || (m.Seq > 0 && m.ReplyTo == ""):
		return nil, &APIError{Kind: KindOther, Message: "回复序号只能和消息编号一起用，从 1 起"}
	}
	b := &messageBody{MsgType: msgTypeText, Content: m.Content, MsgID: m.ReplyTo, EventID: m.EventID}
	if m.Markdown {
		// 官方：填了 markdown 后 content 必须为空。
		b.MsgType, b.Content, b.Markdown = msgTypeMarkdown, "", &markdownBody{Content: m.Content}
	}
	if m.ReplyTo != "" {
		b.MsgSeq = max(m.Seq, 1)
	}
	return b, nil
}

// Gateway 是 GET /gateway/bot 的回复：长连接的地址和建会话的配额。
type Gateway struct {
	URL               string
	Shards            int           // 建议的分片数
	SessionsTotal     int           // 每 24 小时能建多少次会话
	SessionsRemaining int           // 现在还能建多少次
	ResetAfter        time.Duration // 多久后重置计数
	MaxConcurrency    int           // 每 5 秒能建几个
}

// GatewayBot 取长连接的地址和会话配额（官方“获取带分片 WSS 接入点”）。
func (c *Client) GatewayBot(ctx context.Context) (*Gateway, error) {
	var r struct {
		URL    string `json:"url"`
		Shards int    `json:"shards"`
		Limit  struct {
			Total          int   `json:"total"`
			Remaining      int   `json:"remaining"`
			ResetAfter     int64 `json:"reset_after"` // 毫秒
			MaxConcurrency int   `json:"max_concurrency"`
		} `json:"session_start_limit"`
	}
	if err := c.call(ctx, http.MethodGet, "/gateway/bot", nil, &r); err != nil {
		return nil, err
	}
	if r.URL == "" {
		return nil, &APIError{HTTPStatus: http.StatusOK, Kind: KindOther, Message: "网关地址的回复里没有 url"}
	}
	// reset_after 是毫秒；超出 30 天的当作不合规（-1），免得乘法溢出成负数或把等待拉得很长。
	reset := time.Duration(-1)
	if ms := r.Limit.ResetAfter; ms >= 0 && ms <= int64(30*24*time.Hour/time.Millisecond) {
		reset = time.Duration(ms) * time.Millisecond
	}
	return &Gateway{
		URL: r.URL, Shards: r.Shards, SessionsTotal: r.Limit.Total, SessionsRemaining: r.Limit.Remaining,
		ResetAfter: reset, MaxConcurrency: r.Limit.MaxConcurrency,
	}, nil
}
