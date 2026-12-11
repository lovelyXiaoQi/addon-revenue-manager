package notify

import (
	"context"
	"errors"
	"time"
)

// 渠道。
//
// 一个渠道是管理员配置的一个发送目的地（一个飞书群机器人；以后一个 QQ 机器人）。库里存它的种类、名字、开关、
// 订阅的类别，凭据（地址、密钥）整个加密存着；发送时解密成一个 Sender。
//
// 以后接 QQ 渠道要做的：
//
//   - 实现 Sender：Send 返回 *SendError 说明为什么发不出去；QQ 群主没打开"主动发言"、额度用完这类"现在发不出去、
//     以后也许能带出"的，返回 Hold 为真的 SendError，送达记录就停在 held，等 QQ 那边有人 @机器人 时，由 QQ 渠道
//     调 Service.HeldFor 取出这些通知、在被动回复里带出，再调 Service.MarkDelivered 记成已送达；
//   - 在 senderFor、checkConfig、maskConfig 里加上 "qq" 这一种（配置的检查和脱敏）；
//   - 个人相关的内容：通知的收件人是 MemberAudience(成员 id) 时，只有 Supports 它的渠道才会建送达记录（飞书群机器人
//     不支持，所以永远进不了群）。成员和 QQ 用户的对应（openid 绑定）还得另外设计。

// Sender 是一个配置好了、能发消息的渠道。
type Sender interface {
	// Send 把 msg 发给 audience（AudienceGroup，或者 MemberAudience(id)）。对方确认收到了才返回 nil；
	// 失败返回 *SendError（返回别的错误按"网络问题、可以重试"处理）。不能把地址、密钥放进返回的错误里。
	Send(ctx context.Context, msg Message, audience string) error
	// Supports 说明这个渠道能不能发给 audience。
	Supports(audience string) bool
}

// SendError 是一次发送失败。
type SendError struct {
	// Code 是稳定的代号（给前端分支用）：bad_config 配置用不了；network 连不上；timeout 超时；redirect 对方要求跳转
	// （没有跟随）；too_large 回复太大；bad_response 回复看不懂；http_status 对方回答了 HTTP 错误；rate_limited 被限频；
	// sign_mismatch 签名不对；ip_not_allowed IP 不在白名单；keyword_mismatch 关键词不对；bad_request 请求格式不对；
	// rejected 对方因为别的原因拒绝了；unsupported_audience 这个渠道发不了给这个收件人。
	Code string
	// Reason 是给人看的中文原因：只写什么失败了（必要时带对方的代号或原话），不教怎么办；没有地址和密钥。
	Reason string
	// Retry 为真：过一会儿再试可能就好了（网络、超时、限频、对方服务出错）。为假时不再自动重试（改好配置后可以手动重发）。
	Retry bool
	// After：对方要求至少等这么久再试（限频）；0 = 按默认的间隔。
	After time.Duration
	// Hold 为真：渠道现在发不出去，但可以先存着、等渠道有机会时带出（以后的 QQ）。
	Hold bool
}

func (e *SendError) Error() string { return e.Reason }

// asSendError 把 Send 返回的错误统一成 *SendError：不是 *SendError 的按网络问题处理（可以重试），原因不用它的文字
// （别的错误里可能带着地址）。
func asSendError(err error) *SendError {
	var se *SendError
	if errors.As(err, &se) {
		return se
	}
	return &SendError{Code: "network", Reason: "网络错误", Retry: true}
}

// 渠道种类。
const (
	ChannelFeishu = "feishu"
)

// ChannelType 是一种渠道：给设置页列出来。
type ChannelType struct {
	Type  string
	Label string
}

// ChannelTypes 返回能配置的渠道种类。QQ 渠道（ChannelQQ，见 qq.go）的运行时由 cmd/arris 的 serve 装配（internal/qqchan）。
func ChannelTypes() []ChannelType {
	return []ChannelType{{Type: ChannelFeishu, Label: "飞书群机器人"}, {Type: ChannelQQ, Label: "QQ 机器人"}}
}

// PurposeChannel 是渠道配置（地址、签名密钥）用服务器密钥加密时的用途。cmd/arris 的密钥核对和 reset-encrypted
// 都要认得它。
const PurposeChannel = "notify-channel"
