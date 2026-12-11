package qqbot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

// CodeNoAPIPermission 是“这个应用无权调用这个接口”（官方通用错误码表：11253）。查机器人群内状态时它只说明
// 应用不在白名单里，不说明群里的开关是什么状态。
const CodeNoAPIPermission = 11253

// BotState 是“获取机器人群内状态”的回复里本包用到的几项。
type BotState struct {
	AllowProactiveMsg    bool     // 群里允许机器人主动发言
	HasAllowProactiveMsg bool     // 回复里有布尔值的 allow_proactive_msg（没有时 AllowProactiveMsg 不能当成 false）
	RecvMsgSetting       string   // 机器人能收到哪些群消息（官方：all / only_mention / mention_and_context），原样
	MemberRole           string   // 机器人在群里的角色，原样
	Problems             []string // 字段缺失、类型不对：只有字段名和类型，不含取值
}

// GroupBotState 取机器人在一个群里的状态（官方“获取机器人群内状态”，GET /v2/groups/{group_openid}/bot_state，
// 每分钟 30 次）。官方标明仅白名单机器人可用：没有权限时回 CodeNoAPIPermission。
func (c *Client) GroupBotState(ctx context.Context, groupOpenID string) (*BotState, error) {
	if groupOpenID == "" || strings.ContainsAny(groupOpenID, "/?#") {
		return nil, &APIError{Kind: KindOther, Message: "群编号不对"}
	}
	var raw json.RawMessage
	if err := c.call(ctx, http.MethodGet, "/v2/groups/"+url.PathEscape(groupOpenID)+"/bot_state", nil, &raw); err != nil {
		return nil, err
	}
	o, ok := asObject(raw)
	if !ok {
		return nil, &APIError{HTTPStatus: http.StatusOK, Kind: KindOther, Message: "群内状态的回复不是 JSON 对象"}
	}
	p := &fieldParser{}
	s := &BotState{}
	if botStateField(p, o, "allow_proactive_msg") {
		s.AllowProactiveMsg, s.HasAllowProactiveMsg = p.boolean(o, "allow_proactive_msg", "allow_proactive_msg")
	}
	if botStateField(p, o, "recv_msg_setting") {
		s.RecvMsgSetting = p.str(o, "recv_msg_setting", "recv_msg_setting")
	}
	if botStateField(p, o, "member_role") {
		s.MemberRole = p.str(o, "member_role", "member_role")
	}
	s.Problems = p.problems
	return s, nil
}

// botStateField：字段在、不是 null；缺失或 null 时记一条问题。
func botStateField(p *fieldParser, o jobj, key string) bool {
	switch jsonKind(o[key]) {
	case "":
		p.add("缺 " + key)
		return false
	case "null":
		p.add(key + " 是 null")
		return false
	}
	return true
}
