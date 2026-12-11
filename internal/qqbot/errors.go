package qqbot

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// Kind 是失败的类别，给上层决定怎么办：没权限、超额、回复窗口过了的通知先存着，等有人 @机器人 时在回复里带出；
// 凭证失效要告诉管理员；限频、网络错误过一会儿重试。
type Kind string

const (
	KindNoPermission Kind = "no_permission"    // 没权限：群主没开主动发言、用户关了主动消息、不是好友、机器人不在群里或被禁言
	KindQuota        Kind = "quota"            // 主动消息额度用完
	KindReplyExpired Kind = "reply_expired"    // 被动回复超过 60 分钟或次数，或消息、事件编号失效：只能改成主动发
	KindDuplicate    Kind = "duplicate"        // 同一 msg_id + msg_seq 已经发过：不换序号重发；之前有成功回执就算送达，否则结果待核
	KindContent      Kind = "content_rejected" // 内容被拒：违规、太长
	KindURL          Kind = "url_not_allowed"  // 不允许带链接
	KindAuth         Kind = "auth"             // AppID / AppSecret 不对、调用凭证失效、机器人被封禁或已下线
	KindRateLimited  Kind = "rate_limited"     // 接口限频
	KindNetwork      Kind = "network"          // 没拿到回复（原因的类别见 NetworkClass）
	KindRedirect     Kind = "redirect"         // 接口回了 3xx：不跟随（换凭证的正文有 AppSecret，发消息的目的地不能被改）
	KindUnconfirmed  Kind = "unconfirmed"      // 2xx 但没有有效回执（消息编号）：结果待核，不能当成已送达，也不能换序号重发
	KindOther        Kind = "other"
)

// NetworkClass 把没拿到回复的原因归成固定的几类（可以原样写进报告：不含地址、主机名和底层错误的原文）。
func NetworkClass(err error) string {
	var (
		dns       *net.DNSError
		ne        net.Error
		unknownCA x509.UnknownAuthorityError
		hostErr   x509.HostnameError
		invalid   x509.CertificateInvalidError
		verifyErr *tls.CertificateVerificationError
		recordErr tls.RecordHeaderError
	)
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "已取消"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "超时"
	case errors.As(err, &dns):
		return "域名解析失败"
	case errors.As(err, &unknownCA), errors.As(err, &hostErr), errors.As(err, &invalid), errors.As(err, &verifyErr):
		return "TLS 证书校验失败"
	case errors.As(err, &recordErr):
		return "TLS 握手失败"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "连接被拒绝"
	case errors.Is(err, syscall.ECONNRESET):
		return "连接被重置"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "连接被关闭"
	}
	return "其他网络错误"
}

// codeKinds 是错误码到类别。出处：官方“发送群聊消息”“发送单聊消息”页的错误码表（2026-11-27）、
// “API 调用指南”的通用错误码表（2026-09-17）、“获取访问凭证”页的业务错误码（2026-09-16）。
// 标了“社区”的是官方表里没有、社区项目报告过的码。
var codeKinds = map[int64]Kind{
	40034105: KindNoPermission, // 主动消息发送失败，无权限
	40034102: KindNoPermission, // 社区：单聊回复报“主动消息失败, 无权限”
	40054004: KindNoPermission, // 无好友关系
	40054006: KindNoPermission, // 验证好友关系失败
	40054013: KindNoPermission, // 用户拒收消息
	40034101: KindNoPermission, // 机器人非群成员
	40054003: KindNoPermission, // 机器人不是群成员
	40054002: KindNoPermission, // 机器人被禁言

	40034100: KindQuota, // 主动消息发送超过频控限制
	40034122: KindQuota, // 召回消息已达区间上限

	40034005: KindReplyExpired, // 回复消息 msg_id 已过期
	304103:   KindReplyExpired, // 消息 ID 已过期，不能回复
	40034128: KindReplyExpired, // 被动回复时间或次数超限
	40034026: KindReplyExpired, // 请求参数 event_id 已过期

	40054005: KindDuplicate, // 消息被去重（同一 msg_id 带同一 msg_seq 重发）

	40034006: KindContent, // 消息内容违规
	40054007: KindContent, // 消息长度超限
	40054018: KindContent, // 消息过长或异常

	40054010: KindURL, // 不允许发送 URL

	11241:    KindAuth, // 参数中缺少 token
	11243:    KindAuth, // token 校验不通过
	11244:    KindAuth, // 社区：token 不存在或已过期
	11251:    KindAuth, // appid 无效
	11261:    KindAuth, // 缺少 appid
	11275:    KindAuth, // 缺少 appid
	11265:    KindAuth, // 机器人被封禁
	40054016: KindAuth, // 机器人已下线
	100007:   KindAuth, // 换凭证：appid 无效或机器人状态不正常（封禁、删除）
	100016:   KindAuth, // 换凭证：AppID 或 ClientSecret 不对
	10004:    KindAuth, // 换凭证：机器人不存在

	100001: KindRateLimited, // 换凭证：请求过于频繁

	// 依据不足：官方错误码页（2026-12-08 查过）里没有这个码。真实探测里刚建完长连接马上取一次网关（GET /gateway/bot）
	// 时出现过一次，多半是这个接口的频率限制，先归"稍后重试"（限频）；有官方说法再改。
	40023001: KindRateLimited,
}

func kindOf(code int64, status int) Kind {
	if k, ok := codeKinds[code]; ok {
		return k
	}
	switch status {
	case http.StatusUnauthorized:
		return KindAuth
	case http.StatusTooManyRequests:
		return KindRateLimited
	}
	return KindOther
}

// AuthFailure：腾讯回的错误码、HTTP 状态说的是凭据或机器人状态不对（同 Kind 为 KindAuth：AppID、AppSecret 不对，调用凭证缺失、
// 校验不过、过期，机器人被封禁、下线，HTTP 401）。给只存了码和状态、没存 Kind 的地方用。
func AuthFailure(code int64, status int) bool { return kindOf(code, status) == KindAuth }

// APIError 是调用 QQ 开放平台失败。Message、TraceID 和 Unwrap 出来的底层错误里可能有对方的原文、地址甚至凭据的片段：
// 不能原样发布（报告、群消息、给别人看的日志）；往外写只用 Kind、Code、HTTPStatus、Shape 和 NetworkClass。
type APIError struct {
	HTTPStatus int    // 0 表示没拿到回复
	Code       int64  // 腾讯的错误码（err_code，没有时取 code）；0 表示回复里没有
	Kind       Kind   // 类别，见 Kind
	TraceID    string // 腾讯的 trace_id（向腾讯报障时用）
	Message    string // 腾讯的 message（官方说只供人工排查、随时会变，不要据此判断）或本包的说明
	// Shape 是 2xx 却解不出该有的东西时回复的形状（replyShape：顶层的键名和 JSON 类型，不含任何值），诊断用；别的错误为空。
	Shape string
	err   error
	peer  bool // Message、TraceID 取自腾讯的回复（codeOnly 去掉它们）
}

// 回复形状的上限。
const (
	maxShapeKeys   = 12
	maxShapeKeyLen = 32
)

// replyShape 是一段回复的形状，诊断"2xx 却解不出该有的东西"用：顶层是对象时写"键名:JSON 类型"（object、array、string、number、
// bool、null），按键名排好、逗号隔开，最多 maxShapeKeys 个（多出来的写"…+N"）；空对象是 {}。顶层不是对象时是它的类型，解不开是
// invalid，没有内容是 empty。不含任何值；键名是对方给的文字，只留 ASCII 字母、数字、下划线，截到 maxShapeKeyLen 个字符（洗完是空的
// 写 ?），可以写进日志。
func replyShape(raw []byte) string {
	raw = bytes.TrimSpace(raw)
	switch {
	case len(raw) == 0:
		return "empty"
	case !json.Valid(raw):
		return "invalid"
	case raw[0] != '{':
		return jsonKind(raw)
	}
	var o map[string]json.RawMessage
	if json.Unmarshal(raw, &o) != nil {
		return "invalid"
	}
	if len(o) == 0 {
		return "{}"
	}
	type field struct{ key, kind string }
	fields := make([]field, 0, len(o))
	for k, v := range o {
		fields = append(fields, field{shapeKey(k), jsonKind(v)})
	}
	sort.Slice(fields, func(i, j int) bool {
		if fields[i].key != fields[j].key {
			return fields[i].key < fields[j].key
		}
		return fields[i].kind < fields[j].kind
	})
	parts := make([]string, 0, min(len(fields), maxShapeKeys)+1)
	for _, f := range fields[:min(len(fields), maxShapeKeys)] {
		parts = append(parts, f.key+":"+f.kind)
	}
	if n := len(fields) - maxShapeKeys; n > 0 {
		parts = append(parts, "…+"+strconv.Itoa(n))
	}
	return strings.Join(parts, ",")
}

// shapeKey 是写进形状的键名：只留 ASCII 字母、数字、下划线，最多 maxShapeKeyLen 个；一个都不剩时是 ?。
func shapeKey(k string) string {
	var b strings.Builder
	for i := 0; i < len(k) && b.Len() < maxShapeKeyLen; i++ {
		if c := k[i]; c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return "?"
	}
	return b.String()
}

func (e *APIError) Error() string {
	switch {
	case e.Code != 0 && e.Message != "":
		return fmt.Sprintf("QQ 开放平台返回错误 %d：%s", e.Code, e.Message)
	case e.Code != 0:
		return fmt.Sprintf("QQ 开放平台返回错误 %d", e.Code)
	case e.HTTPStatus != 0 && e.Message == "":
		return fmt.Sprintf("QQ 开放平台请求失败（HTTP %d）", e.HTTPStatus)
	}
	return e.Message
}

// Unwrap 返回网络错误、取消等底层原因。
func (e *APIError) Unwrap() error { return e.err }

// KindOf 返回错误的类别；不是 *APIError 时是 KindOther。
func KindOf(err error) Kind {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Kind
	}
	return KindOther
}
