// Package qqbot 是腾讯官方 QQ 机器人开放接口的客户端（群和单聊）：HTTPS 接口和事件长连接。
//
// 协议以官方文档 bot.q.qq.com/wiki/develop/api-v2/ 为准（各处注释写了出处页面）。要点：
//
//   - 调用凭证：POST {TokenURL}，请求体 {"appId","clientSecret"}，回复 {"access_token","expires_in"}；
//     失败时 HTTP 也是 200，看回复里的 code。expires_in 官方表格写数字、示例却是字符串，两种都认。
//   - 其他接口：请求头 Authorization: QQBot {access_token}；失败的回复体是 {"err_code","message","trace_id"}
//     （有的接口只给 code），见 APIError 和 Kind。所有请求（含 WebSocket 拨号）都不跟随重定向（KindRedirect）：
//     换凭证的正文里有 AppSecret，发消息的目的地不能被改。
//   - 发消息：POST /v2/groups/{group_openid}/messages、/v2/users/{user_openid}/messages，见 SendGroup、SendC2C；
//     2xx 但没有消息编号的回复不算发出去（KindUnconfirmed）。
//   - 网关地址：GET /gateway/bot，见 GatewayBot；地址必须是 qq.com 下的 wss://（ValidGatewayURL），新取的、缓存的都查。
//   - 指令面板（群里 ＠机器人 时弹出的一排指令）：/v2/panels 的列表、创建、修改、增删关联的群、删除，见 panel.go。这几个调用
//     的错误只带码（错误码、HTTP 状态、网络的类别），没有腾讯的 message。
//   - 长连接：见 Stream（gateway.go、gateway_conn.go）。取网关 → 拨号 → Hello → Identify / Resume → READY / RESUMED →
//     心跳 → 收事件；握手按阶段收（新建的会话只认 READY，恢复的只认 RESUMED），READY、RESUMED 在 Handler 成功之后才
//     公布。断线后按关闭码决定 Resume、重新 Identify 还是停下（4001、4002、4005、4010～4014、4914、4915 停下，原因在
//     Status）；有的码、op 9、握手错误同一个原因连续出现（中间没有稳定在线 5 分钟）也停下。
//   - 会话配额（quota.go）：几个 Stream 共用一份记账（QuotaStore.UpdateQuota 在一把锁或一个事务里检查并预扣），拨号前
//     先存；本地另有每 5 秒 1 次、每小时 6 次、每天 48 次的上限，给人工恢复留 min(10, total/10) 次；可选的 DialBudget
//     是几个 Stream 共用的建连总数上限。
//   - 事件：见 Event（events.go）。按 t 解成本包的类型；字段缺失、类型不对记进 Event.Problems，不断连接、不 panic；
//     编号字段只收字符串。被动回复要的消息编号、序号、时效见 ReplyAnchor。
//
// # 回调
//
// Handler 收到的 ctx 在 Stop 时取消，必须尽快返回；OnState、Trace 不要阻塞。回调里停止长连接用 RequestStop（或 Stop：
// 本包认得出是自己的回调在调，只发停止请求、不等待）。
//
// # 安全
//
// 只有设置了 StreamOptions.Logger 才记日志，日志里只有阶段、关闭码、等待时长。AppSecret、调用凭证不出现在错误信息、
// 日志、Status、Trace 里；网络错误去掉了 *url.Error 的外壳，再把这两个值抹掉，要往外写时用 NetworkClass 归成固定的类别。
// Trace 只写本包认识的事件名、固定的说法、数字和类型。Client 打印、写日志时只显示 AppID。Event.Raw 是 d 的原文
// （消息原文、昵称、各种编号），不要写日志。
package qqbot
