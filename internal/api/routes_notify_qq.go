package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/apperr"
	"arris/internal/notify"
	"arris/internal/qqbot"
	"arris/internal/qqchan"
)

// 通知设置里的 QQ 机器人（接口组「通知」，运行时在 internal/qqchan）：机器人的配置和状态、手动重连、群确认码、主动发送的
// 重试、指令面板的重新同步、结果待核的送达记录。全部要 settings.notify（特权节点，要双因素身份认证）和完整会话。
//
// 保存机器人配置、生成群确认码要身份确认（同通知渠道改接收地址：偷来的会话不能把通知换到别的机器人、别的群上），检查在任何
// 写入、任何对外连接之前：没确认时 403 reauth_required、什么都没改。重连、重试主动发送、重新同步指令面板、处理待核记录不要。
// 重连只在需要时真的重连（每次重连是一次拨号，本地每小时最多 6 次）：已在线、没有终态时什么都不做。
//
// 回答里没有 AppSecret（只说设没设）、调用凭证、群和人的编号（目标群只给编号的末 4 位）、指令面板的编号；群确认码的明文只在
// 生成的那一次回答里出现。审计由运行时、通知写（动作沿用它们的：settings.notify_qq_bot_updated、
// settings.notify_qq_target_code_created、settings.notify_qq_active_retried、settings.notify_qq_panel_synced、
// settings.notify_qq_review_resolved；群里确认成功的是 qq.target_confirmed）。

func (s *Server) routesNotifyQQ(api huma.API) {
	manage := need("settings.notify")
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/notify/qq", Summary: "QQ 机器人", Tags: []string{groupNotify},
		Description: "机器人的配置和此刻的状态：长连接、可能漏收的时段、会话配额、目标群、可用的回复锚点、存着和待核的条数、主动发送、" +
			"目标群有没有授权机器人主动发言（grant）、指令面板（panel：同步到哪了、这一版的面板项）、停在发出中的条数、" +
			"最近一次不认识的错误码、只计数不回复的消息、现在的问题。没配置过时 configured 为 false，其余是零值（grant.queryable 为 true，" +
			"panel.state 为 off、照样列出面板项）。",
	}, manage), s.getQQ)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPut, Path: "/api/notify/qq/bot", Summary: "保存 QQ 机器人", Tags: []string{groupNotify},
		Description: "app_id、AppSecret、enabled 改了才按新的配置重连（启用且 AppSecret 可用时连长连接，停用时断开）；max_replies、" +
			"active_send 就地生效、不重连。app_secret 不传或空字符串是沿用原来的，填了和原来一样的不算改；" +
			"第一次保存、换 app_id、原来的 AppSecret 已被清掉或解不开（secret_set 为 false）时必须给。换了 app_id：旧机器人的目标群、群确认码、回复锚点、" +
			"发送账本、长连接的记账都作废，QQ 渠道上存着的通知（旧机器人确认过目标群时）记过期。enabled、max_replies、active_send 不传" +
			"或 null 是不改（第一次保存时默认停用、5、开：目标群未授权机器人主动发言时不会去试，见 grant）。什么都没变时不写审计、不重连。回答是保存后的状态（同 GET /api/notify/qq）。" +
			"要身份确认。错误：403 reauth_required；400 bad_app_id（不是 1–20 位数字）、bad_secret（不是 1–128 个可见 ASCII 字符，" +
			"或者该给没给）、bad_max_replies（不在 3–50）。",
	}, manage), s.saveQQBot)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/notify/qq/reconnect", Summary: "重连 QQ 机器人", Tags: []string{groupNotify},
		Description: "按库里现在的配置断开重连，同时清掉记着的长连接终态（凭据不对、封禁……处理好之后用它）。已在线、没有终态时什么都不做" +
			"（不断开、不拨号），回答现在的状态；没配置时什么都不做；停用时只清终态、不连。回答是重连发起后的状态（长连接是异步建立的，过一会儿再看）。",
	}, manage), s.reconnectQQ)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/notify/qq/target-code", Summary: "生成群确认码", Tags: []string{groupNotify},
		Description: "8 位数字，5 分钟有效，只在这一次回答里给出；同一时间只有一个，再生成一次上一个立即作废；在群里猜错 5 次作废。" +
			"群主或管理员在要接收通知的群里 @机器人 发「确认群 <码>」，那个群就成为目标群（换目标群也是这样，旧群存着的通知记过期）。" +
			"确认成功的那一刻如果还没有 QQ 通知渠道，就在同一个事务里自动建一个（启用、默认类别、名字「QQ 群」，重名时加序号；审计" +
			" settings.notify_channel_created 的详情带 auto: qq_target_confirmed）；已经有的不动；服务启动时不补建。" +
			"expires_in 是回答时还剩的秒数（向下取整），倒计时按它算。要身份确认。错误：403 reauth_required；409 qq_not_configured、" +
			"qq_not_running（机器人停用了，或者 AppSecret 解不开：这时码不可能被确认；什么都不写）。",
	}, manage), s.newQQTargetCode)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/notify/qq/active/retry", Summary: "重试主动发送", Tags: []string{groupNotify},
		Description: "主动发送受限（restricted）或退避中（backoff）时恢复尝试（回到 unknown，写审计）；别的状态不改主动发送、不写审计。" +
			"不管主动发送是什么状态，长连接在线、有目标群时都马上重查一次目标群的授权（grant，不受两次查询至少隔 60 秒的限制），" +
			"再看一眼有没有要发的。回答是之后的状态（重查是异步的，结果过一会儿在 grant 里看）。错误：409 qq_not_configured。",
	}, manage), s.retryQQActive)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/notify/qq/panel/sync", Summary: "重新同步指令面板", Tags: []string{groupNotify},
		Description: "马上把指令面板（群里 ＠机器人 时弹出的那一排指令，内容见 panel.items）同步到腾讯：正在跑的自动同步先做完，" +
			"这一次做完再回答；腾讯那边已经是最新的也照做一遍。腾讯那边失败不是这个接口的错误：回答照常是之后的状态（同 GET " +
			"/api/notify/qq），结果看 panel（state、error、code、http_status、retry_at、retry_on_online）。写审计 settings.notify_qq_panel_synced" +
			"（详情：trigger、version、result）。错误：409 qq_not_configured；qq_not_running（停用了、AppSecret 用不了、长连接进了终态，" +
			"或者同步途中重连了：什么都没调）；qq_target_unconfirmed（没有目标群）。",
	}, manage), s.syncQQPanel)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/notify/qq/reviews/{notification_id}", Summary: "处理结果待核的记录", Tags: []string{groupNotify},
		Description: "QQ 渠道上结果待核的送达记录（回复发出去了却没拿到回执，见送达记录的 needs_review）：在群里核实之后，delivered 为 true " +
			"记成已送达；为 false 放回去存着（有效期重新算 7 天），下一次有人 @机器人 时再带出。待核的记录可以用 " +
			"GET /api/notify/notifications?review=true 列出。成功时 204。错误：404 not_found（没有 QQ 渠道，或这条通知在 QQ 渠道上" +
			"没有待核的记录）。",
	}, manage), s.resolveQQReview)
}

// ───────────────────────── 状态 ─────────────────────────

// qqView 是 QQ 机器人的配置和状态（qqchan.BotConfig、qqchan.Status、Problems）。时间都是 Unix 秒，没有时为 null。
type qqView struct {
	Configured bool   `json:"configured" doc:"保存过机器人的配置"`
	AppID      string `json:"app_id" doc:"机器人的 AppID；没配置时为空字符串"`
	SecretSet  bool   `json:"secret_set" doc:"AppSecret 已设置且解得开（被 reset-encrypted 清掉、服务器密钥换过时为 false：要重新填）"`
	Enabled    bool   `json:"enabled" doc:"设置里的启用"`
	Running    bool   `json:"running" doc:"运行时在用这份配置：启用了、AppSecret 可用（是否连上看 connection.state）"`
	MaxReplies int    `json:"max_replies" doc:"每条 @ 最多用几个回复序号（3–50；早先存的 1、2 按 3 用、按 3 显示）"`
	ActiveSend bool   `json:"active_send" doc:"主动发送（没有可用的回复锚点时试主动消息）"`
	UpdatedAt  *int64 `json:"updated_at" doc:"配置最近一次保存的时间"`
	ChannelID  *int64 `json:"channel_id" doc:"QQ 通知渠道的编号（处理待核记录、筛送达记录用）；还没建时为 null"`

	Connection qqConnectionView `json:"connection"`
	Gap        *qqGapView       `json:"gap" doc:"最近一次可能漏收 @ 的时段（断开到重新上线；腾讯恢复连接时不补发漏掉的消息）；没有时为 null"`
	Sessions   qqSessionsView   `json:"sessions"`
	Target     qqTargetView     `json:"target"`
	Anchor     *qqAnchorView    `json:"anchor" doc:"最近一个能拿来马上带出新通知的回复锚点；没有时为 null（新通知先存着，等有人 @）"`
	Held       int              `json:"held" doc:"QQ 渠道上存着、等着带出的通知条数"`
	Review     int              `json:"review" doc:"结果待核的条数（要人核实，见 POST /api/notify/qq/reviews/{notification_id}）"`
	Sending    int              `json:"sending" doc:"停在发出中的消息条数（正在发的；停了 5 分钟以上的每 2 分钟按结果不明处理一遍：锚点还能用的同一个序号重发，不能用的记待核）"`
	Active     qqActiveView     `json:"active"`
	Grant      qqGrantView      `json:"grant"`
	Panel      qqPanelView      `json:"panel"`
	LastError  *qqLastErrorView `json:"last_error" doc:"最近一次腾讯回了运行时不认识的错误码（那一批停下、留下码和时间）；没有时为 null"`
	Counts     qqCountsView     `json:"counts"`
	Problems   []qqProblemView  `json:"problems" doc:"现在的问题（同总览待处理事项的 qq_problem）；没配置、停用时为空数组"`
}

type qqConnectionView struct {
	State         string `json:"state" enum:"offline,connecting,resuming,online,waiting_quota,terminal" doc:"offline 没连（没配置、停用、断线后等下次拨号）；connecting 正在建立；resuming 正在恢复；online 在线；waiting_quota 建会话的配额用到头了、等窗口；terminal 终态：不能自动恢复，要人处理后重连"`
	Reason        string `json:"reason" doc:"终态或最近一次断线的原因（固定的说法、关闭码、错误码）；没有时为空字符串"`
	CloseCode     int    `json:"close_code" doc:"最近一次断线时腾讯给的关闭码；0 = 没有"`
	Since         *int64 `json:"since" doc:"进入现在这个状态的时间"`
	NextAttemptAt *int64 `json:"next_attempt_at" doc:"offline、waiting_quota 时：下一次拨号的时间"`
	LastReadyAt   *int64 `json:"last_ready_at" doc:"最近一次新建会话上线"`
	LastResumedAt *int64 `json:"last_resumed_at" doc:"最近一次恢复会话上线"`
	LastAckAt     *int64 `json:"last_ack_at" doc:"最近一次心跳回执"`
	AckLatencyMS  int64  `json:"ack_latency_ms" doc:"最近一次心跳的往返毫秒数；0 = 没有"`
}

type qqGapView struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
}

type qqSessionsView struct {
	Remaining *int   `json:"remaining" doc:"腾讯最近一次给的剩余建会话次数；没取到过时为 null"`
	Total     *int   `json:"total" doc:"总数（每 24 小时）；没取到过时为 null"`
	ResetAt   *int64 `json:"reset_at" doc:"配额重置的时间；不知道时为 null"`
}

type qqTargetView struct {
	State       string `json:"state" enum:"none,confirmed,unavailable,removed" doc:"none 没确认过；confirmed 已确认；unavailable 腾讯说机器人不在群里或被禁言（再有一次成功的回复就回到 confirmed）；removed 机器人被移出了群，要重新确认"`
	GroupTail   string `json:"group_tail" doc:"目标群编号的末 4 位（分辨用）；none 时为空字符串"`
	ConfirmedAt *int64 `json:"confirmed_at"`
	Problem     string `json:"problem" doc:"unavailable、removed 的原因；没有时为空字符串"`
	ProblemCode *int64 `json:"problem_code" doc:"腾讯的错误码；没有时为 null"`
	ProblemAt   *int64 `json:"problem_at"`
}

type qqAnchorView struct {
	RemainingSeconds int64 `json:"remaining_seconds" doc:"还能用多少秒（向下取整）"`
	SeqLeft          int   `json:"seq_left" doc:"还剩几个回复序号"`
}

type qqActiveView struct {
	State    string `json:"state" enum:"off,unknown,ok,restricted,backoff" doc:"off 没打开；unknown 还没试过或刚恢复尝试；ok 最近一次成功；restricted 暂停尝试：没有权限（40034105、40034102），或者腾讯回了不认识的错误码（code 是那个码，问题里有 active_stopped），等手动重试、查到目标群已授权（grant 变成 allowed），或者收到群消息推送开关的事件而查到的不是未授权；grant 已经是 allowed 而仍被 40034105、40034102 拒发的也进 active_stopped，之后有通知要发时每 60 分钟再试一次，成功了回到 ok；backoff 退避，retry_at 之后再试：超频（40034100）等 30 分钟，结果不明、限频从 1 分钟起连续一次翻一倍、最多 30 分钟，成功一次清零。grant 是 denied、本次运行还没查过授权、目标群不可用时都不做主动尝试，这里保持原样。主动消息没成功时：结果不明的记待核；腾讯判内容不合规的不算故障（不退避、不暂停），只带一条通知的那条记失败、带几条的拆开逐条发逐条判定；别的放回去等被动带出"`
	LastOKAt *int64 `json:"last_ok_at" doc:"最近一次主动发送成功"`
	Code     *int64 `json:"code" doc:"最近一次被拒的错误码；没有时为 null"`
	At       *int64 `json:"at" doc:"最近一次被拒的时间"`
	RetryAt  *int64 `json:"retry_at" doc:"backoff 时：什么时候再试"`
}

// qqGrantView 是目标群有没有授权机器人主动发言（qqchan.GrantStatus：查"机器人群内状态"的 allow_proactive_msg；最近一次确定的结果
// 存库，重启后先用它，上线时重查）。主动发送关着时也查：设置页据此显示"开了也发不出去"还是"可以开"。
type qqGrantView struct {
	State       string `json:"state" enum:"unknown,allowed,denied" doc:"最近一次确定的结果：allowed 已授权（群主打开了机器人主动在群聊内发言）；denied 未授权（主动发送开着时不去试，问题里有 proactive_denied）；unknown 这个目标群从来没查到过结果（没查过、一直查不到、应用无权查，见 queryable），或者没有目标群。之后查询失败不改它，只更新 error"`
	CheckedAt   *int64 `json:"checked_at" doc:"查到这个结果（allowed 或 denied）的时间"`
	DeniedSince *int64 `json:"denied_since" doc:"denied：从什么时候开始未授权（连续查到未授权时不变；同 proactive_denied 问题的 since）；不是 denied 时为 null"`
	QueriedAt   *int64 `json:"queried_at" doc:"这次运行里最近一次查询的时间（服务重启后为 null，直到再查）"`
	Queryable   bool   `json:"queryable" doc:"应用能不能查：腾讯回 11253（无权查）之后为 false，直到再次查到（之后只在手动重试主动发送、重新上线时再查）；没查过时为 true"`
	Error       string `json:"error" doc:"最近一次查询没查到结果的原因（固定的说法、错误码）；最近一次查到了为空字符串"`
}

// qqPanelView 是指令面板（qqchan.PanelStatus）：群里 ＠机器人 时弹出的那一排指令，由平台调腾讯的接口设——目标群确认之后、
// 长连接上线时（腾讯那边不是这一版、不是现在的目标群）、手动重新同步时。
type qqPanelView struct {
	State         string            `json:"state" enum:"off,pending,ok,failed" doc:"off 没有目标群，或者机器人没在跑（没配置、停用、AppSecret 用不了、长连接终态）：不同步；pending 正在同步，或者还没同步上这一版、这个目标群（没同步过、版本或目标群变了）；ok 腾讯那边是这一版、关联着现在的目标群（换目标群时 del 旧群只是尽力而为，没 del 掉也是 ok）；failed 最近一次同步这一版、这个目标群失败了，原因看 error、code、http_status，什么时候再试看 retry_at、retry_on_online"`
	Error         string            `json:"error" doc:"failed 的类别：rejected 腾讯回了错误码（看 code）；http 腾讯回了 HTTP 错误、没有错误码（看 http_status：401 认证失败、429 超频、5xx 腾讯出错）；timeout 超时；network 连接失败或断开；bad_reply 腾讯的回复缺了该有的东西。不是 failed 时为空字符串"`
	Code          *int64            `json:"code" doc:"failed：腾讯的错误码（11253 应用没有这个接口的权限、40030020 内容有安全风险、40030013 超出数量限制（每个机器人最多 20 个面板）、40030009 操作进行中、40030006 面板不存在、11243 凭证校验不过……）；没有时为 null"`
	HTTPStatus    *int              `json:"http_status" doc:"failed：腾讯回的 HTTP 状态码（有错误码时也给）；没拿到回复时为 null"`
	OKAt          *int64            `json:"ok_at" doc:"最近一次同步成功的时间"`
	AttemptAt     *int64            `json:"attempt_at" doc:"最近一次同步（有结果的）的时间"`
	RetryAt       *int64            `json:"retry_at" doc:"failed：下一次按时间自动重试的时间（临时失败按 1 分钟、5 分钟、30 分钟、之后每小时退避）；null = 不按时间重试：retry_on_online 为 true 时长连接下一次上线时再试，否则等手动重新同步，或者面板内容、目标群变了"`
	RetryOnOnline bool              `json:"retry_on_online" doc:"failed 而且是凭据一类的失败（HTTP 401、11243 凭证校验不过、AppSecret 不对、机器人被封禁或下线……）：长连接下一次上线时自动再试一次（能上线说明凭证已经能用了）"`
	Current       bool              `json:"current" doc:"腾讯那边是这一版的面板项、关联着现在的目标群（旧群没 del 掉不影响；失败、off 时也照实给）"`
	Version       int               `json:"version" doc:"这一版面板项的版本号（面板项改了就加 1）"`
	Items         []qqPanelItemView `json:"items" doc:"这一版的面板项，顺序即面板上的顺序"`
}

type qqPanelItemView struct {
	Name string `json:"name" doc:"面板上显示的文字，点了填进输入框"`
	Desc string `json:"desc" doc:"说明"`
}

func qqPanel(p qqchan.PanelStatus) qqPanelView {
	v := qqPanelView{State: p.State, Error: p.Error, Code: nonZero(p.Code), OKAt: unixOrNil(p.OKAt), AttemptAt: unixOrNil(p.AttemptAt),
		RetryAt: unixOrNil(p.RetryAt), RetryOnOnline: p.RetryOnOnline, Current: p.Current, Version: p.Version,
		Items: make([]qqPanelItemView, 0, len(p.Items))}
	if v.State == "" {
		v.State = qqchan.PanelOff
	}
	if p.HTTPStatus != 0 {
		status := p.HTTPStatus
		v.HTTPStatus = &status
	}
	for _, it := range p.Items {
		v.Items = append(v.Items, qqPanelItemView{Name: it.Name, Desc: it.Desc})
	}
	return v
}

type qqLastErrorView struct {
	Code   int64  `json:"code"`
	Reason string `json:"reason"`
	At     int64  `json:"at"`
}

// qqCountsView 是这次运行以来不回复、只计数的消息（只在内存里，服务重启从零数起）。
type qqCountsView struct {
	OtherGroup int `json:"other_group" doc:"别的群里的 @（不是「确认群」）"`
	C2C        int `json:"c2c" doc:"单聊"`
	FromBot    int `json:"from_bot" doc:"机器人发的"`
	Duplicate  int `json:"duplicate" doc:"重复投递、去重挡掉的"`
	Busy       int `json:"busy" doc:"处理不过来（工作队列满了）丢下的，没有回复（连接保持）"`
}

// qqProblemView 是 QQ 机器人现在的一类问题。
type qqProblemView struct {
	Problem string `json:"problem" enum:"terminal,target,offline,proactive_denied,active_stopped,channel_missing,channel_disabled" doc:"channel_missing 目标群已确认却没有 QQ 通知渠道、channel_disabled QQ 通知渠道停用了（这两类通知不会发到群里，是配置不是故障：不往别的渠道发告警）；terminal 长连接终态（凭据不对、封禁、下线……）；target 目标群不可用或机器人被移出；offline 长连接断开超过 2 分钟；proactive_denied 主动发送开着、目标群未授权机器人主动发言；active_stopped 主动发送暂停了、而不是因为目标群未授权：腾讯回了不认识的错误码（reason「错误码 N」，没有码时「未识别的回复」），或者 grant 是 allowed 却仍被 40034105、40034102 拒发（reason「已授权仍被拒（错误码 N）」，每 60 分钟自动再试一次）；恢复尝试后消失"`
	Reason  string `json:"reason" doc:"原因（固定的说法、错误码）；没有时为空字符串"`
	Since   int64  `json:"since" doc:"从什么时候开始（Unix 秒）"`
}

// qqProblemCode 是问题类别的对外代号。
func qqProblemCode(id int64) string {
	switch id {
	case notify.QQProblemTerminal:
		return "terminal"
	case notify.QQProblemTarget:
		return "target"
	case qqchan.ProblemProactiveDenied:
		return "proactive_denied"
	case qqchan.ProblemActiveStopped:
		return "active_stopped"
	case qqchan.ProblemChannelMissing:
		return "channel_missing"
	case qqchan.ProblemChannelDisabled:
		return "channel_disabled"
	}
	return "offline"
}

func qqProblemViews(list []qqchan.Problem) []qqProblemView {
	out := make([]qqProblemView, 0, len(list))
	for _, p := range list {
		out = append(out, qqProblemView{Problem: qqProblemCode(p.ID), Reason: p.Reason, Since: p.Since})
	}
	return out
}

// unixOrNil：零时间是"没有"。
func unixOrNil(t time.Time) *int64 {
	if t.IsZero() {
		return nil
	}
	v := t.Unix()
	return &v
}

func (s *Server) qqView(ctx context.Context) (*qqView, error) {
	cfg, err := s.deps.QQ.Config(ctx)
	if err != nil {
		return nil, err
	}
	st, err := s.deps.QQ.Status(ctx)
	if err != nil {
		return nil, err
	}
	v := &qqView{Configured: st.Configured, AppID: st.AppID, SecretSet: st.SecretSet, Running: st.Enabled, MaxReplies: st.MaxReplies,
		Held: st.Held, Review: st.Review, Sending: st.Sending, Problems: qqProblemViews(s.deps.QQ.Problems())}
	if cfg != nil {
		v.Enabled, v.ActiveSend, v.UpdatedAt = cfg.Enabled, cfg.ActiveSend, nonZero(cfg.UpdatedAt)
	}
	if id, _, ok, err := notify.QQChannel(ctx, s.deps.Catalog.DB); err != nil {
		return nil, err
	} else if ok {
		v.ChannelID = &id
	}
	state := st.State
	if state == "" {
		state = qqbot.StateOffline
	}
	v.Connection = qqConnectionView{State: string(state), Reason: st.Reason, CloseCode: st.CloseCode, Since: unixOrNil(st.Since),
		NextAttemptAt: unixOrNil(st.NextAttempt), LastReadyAt: unixOrNil(st.LastReady), LastResumedAt: unixOrNil(st.LastResumed),
		LastAckAt: unixOrNil(st.LastAck), AckLatencyMS: st.AckLatency.Milliseconds()}
	if st.Gap != nil {
		v.Gap = &qqGapView{From: st.Gap.From.Unix(), To: st.Gap.To.Unix()}
	}
	if st.SessionsRemaining >= 0 {
		remaining := st.SessionsRemaining
		v.Sessions.Remaining = &remaining
	}
	if st.SessionsTotal >= 0 {
		total := st.SessionsTotal
		v.Sessions.Total = &total
	}
	v.Sessions.ResetAt = unixOrNil(st.QuotaResetAt)
	tgt := st.Target
	if tgt.State == "" {
		tgt.State = qqchan.TargetNone
	}
	v.Target = qqTargetView{State: tgt.State, GroupTail: tgt.GroupTail, ConfirmedAt: unixOrNil(tgt.ConfirmedAt), Problem: tgt.Problem,
		ProblemCode: nonZero(tgt.ProblemCode), ProblemAt: unixOrNil(tgt.ProblemAt)}
	if st.Anchor != nil {
		v.Anchor = &qqAnchorView{RemainingSeconds: max(int64(st.Anchor.Remaining/time.Second), 0), SeqLeft: st.Anchor.SeqLeft}
	}
	active := st.Active
	if active.State == "" {
		active.State = qqchan.ActiveOff
	}
	v.Active = qqActiveView{State: active.State, LastOKAt: unixOrNil(active.LastOKAt), Code: nonZero(active.Code), At: unixOrNil(active.At),
		RetryAt: unixOrNil(active.RetryAt)}
	grant := st.Grant
	if grant.State == "" {
		grant.State = qqchan.GrantUnknown
	}
	v.Grant = qqGrantView{State: grant.State, CheckedAt: unixOrNil(grant.CheckedAt), DeniedSince: unixOrNil(grant.DeniedSince),
		QueriedAt: unixOrNil(grant.QueriedAt), Queryable: grant.Queryable, Error: grant.Error}
	v.Panel = qqPanel(st.Panel)
	if st.LastError != nil {
		v.LastError = &qqLastErrorView{Code: st.LastError.Code, Reason: st.LastError.Reason, At: st.LastError.At.Unix()}
	}
	c := st.Counts
	v.Counts = qqCountsView{OtherGroup: c.OtherGroup, C2C: c.C2C, FromBot: c.FromBot, Duplicate: c.Duplicate, Busy: c.Busy}
	return v, nil
}

func (s *Server) getQQ(ctx context.Context, _ *struct{}) (*body[qqView], error) {
	v, err := s.qqView(ctx)
	if err != nil {
		return nil, err
	}
	return respond(*v), nil
}

// qqChanActor 是发起请求的人（运行时写审计用）。
func qqChanActor(ctx context.Context) qqchan.Actor {
	p := principalOf(ctx)
	return qqchan.Actor{UserID: p.UserID, Username: p.Username, IP: p.Client.IP}
}

// ───────────────────────── 配置、重连、确认码、主动发送 ─────────────────────────

type saveQQBotInput struct {
	Body struct {
		AppID      string `json:"app_id" maxLength:"64" doc:"机器人的 AppID（QQ 开放平台给的数字）"`
		AppSecret  string `json:"app_secret,omitempty" maxLength:"256" doc:"机器人的 AppSecret，1–128 个可见 ASCII 字符；不传或空字符串是沿用原来的。不会出现在任何响应、日志和审计里"`
		Enabled    *bool  `json:"enabled,omitempty" nullable:"true" doc:"启用；不传或 null 是不改（第一次保存时停用）"`
		MaxReplies *int   `json:"max_replies,omitempty" nullable:"true" doc:"每条 @ 最多用几个回复序号，3–50（内容被拒时一条 @ 要用三个序号：合在一起被拒的那条、单独发的回答、单独判定的通知）；不传或 null 是不改（第一次保存时 5）"`
		ActiveSend *bool  `json:"active_send,omitempty" nullable:"true" doc:"主动发送；不传或 null 是不改（第一次保存时开：目标群未授权机器人主动发言时不会去试）"`
	}
}

func (s *Server) saveQQBot(ctx context.Context, in *saveQQBotInput) (*body[qqView], error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	b := in.Body
	if _, err := s.deps.QQ.SaveConfig(ctx, qqchan.BotInput{AppID: b.AppID, Secret: b.AppSecret, Enabled: b.Enabled, MaxReplies: b.MaxReplies,
		ActiveSend: b.ActiveSend}, qqChanActor(ctx)); err != nil {
		return nil, err
	}
	return s.getQQ(ctx, nil)
}

// reconnectQQ 只在需要时重连：已在线、没有终态（Status 的 State 已经并上了库里记着的终态）时什么都不做。
func (s *Server) reconnectQQ(ctx context.Context, _ *struct{}) (*body[qqView], error) {
	st, err := s.deps.QQ.Status(ctx)
	if err != nil {
		return nil, err
	}
	if !st.Enabled || st.State != qqbot.StateOnline {
		if err := s.deps.QQ.Reload(ctx); err != nil {
			return nil, err
		}
	}
	return s.getQQ(ctx, nil)
}

// qqTargetCodeView 是刚生成的群确认码。
type qqTargetCodeView struct {
	Code      string `json:"code" doc:"8 位数字；只在这一次回答里给出"`
	ExpiresAt int64  `json:"expires_at" doc:"过期时刻（Unix 秒，服务器时钟）"`
	ExpiresIn int64  `json:"expires_in" doc:"还剩多少秒（按服务器回答时的时钟算，向下取整，最少 0）；倒计时用它"`
}

func (s *Server) newQQTargetCode(ctx context.Context, _ *struct{}) (*body[qqTargetCodeView], error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	c, err := s.deps.QQ.NewTargetCode(ctx, qqChanActor(ctx))
	if err != nil {
		return nil, err
	}
	return respond(qqTargetCodeView{Code: c.Code, ExpiresAt: c.ExpiresAt, ExpiresIn: max(c.ExpiresAt-s.now().Unix(), 0)}), nil
}

func (s *Server) retryQQActive(ctx context.Context, _ *struct{}) (*body[qqView], error) {
	if err := s.deps.QQ.RetryActive(ctx, qqChanActor(ctx)); err != nil {
		return nil, err
	}
	return s.getQQ(ctx, nil)
}

// syncQQPanel 同步做完才回答：结果在回答的 panel 里。
func (s *Server) syncQQPanel(ctx context.Context, _ *struct{}) (*body[qqView], error) {
	if err := s.deps.QQ.SyncPanel(ctx, qqChanActor(ctx)); err != nil {
		return nil, err
	}
	return s.getQQ(ctx, nil)
}

// ───────────────────────── 结果待核 ─────────────────────────

type resolveQQReviewInput struct {
	NotificationID int64 `path:"notification_id"`
	Body           struct {
		Delivered bool `json:"delivered" doc:"true：核实群里已经收到，记成已送达；false：没收到，放回去等下一次 @ 时带出"`
	}
}

// resolveQQReview 成功时没有响应体（204）。
func (s *Server) resolveQQReview(ctx context.Context, in *resolveQQReviewInput) (*struct{}, error) {
	id, _, ok, err := notify.QQChannel(ctx, s.deps.Catalog.DB)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, apperr.NotFound("待核的送达记录")
	}
	if err := s.deps.Notify.ResolveQQReview(ctx, id, in.NotificationID, in.Body.Delivered); err != nil {
		return nil, err
	}
	return nil, nil
}

// errQQTargetUnconfirmed：QQ 渠道要先有确认过的目标群（不然存着的通知没有地方带出）。
func errQQTargetUnconfirmed() error {
	return apperr.New(http.StatusConflict, "qq_target_unconfirmed", "QQ 目标群未确认")
}

// checkQQChannelReady 是新建 QQ 渠道之前的检查，按这个先后：还没有 QQ 渠道（一个部署只有一个）、机器人配置过、目标群已确认。
func (s *Server) checkQQChannelReady(ctx context.Context) error {
	if _, _, exists, err := notify.QQChannel(ctx, s.deps.Catalog.DB); err != nil {
		return err
	} else if exists {
		return apperr.New(http.StatusConflict, "qq_channel_exists", "已有 QQ 渠道")
	}
	st, err := s.deps.QQ.Status(ctx)
	if err != nil {
		return err
	}
	if !st.Configured {
		return apperr.New(http.StatusConflict, "qq_not_configured", "未配置 QQ 机器人")
	}
	if st.Target.State != qqchan.TargetConfirmed {
		return errQQTargetUnconfirmed()
	}
	return nil
}
