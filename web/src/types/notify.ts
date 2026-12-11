import type { Platform, UnixSeconds } from './common'

/*
 * 通知（internal/api/routes_notify.go，全部要 settings.notify）：安静时段和每日汇总的设置、通知渠道（现在只有飞书群机器人）、
 * 最近的通知和各渠道的送达情况、手动重发。字段与 Go 的 JSON 标签一致。规则全文见 internal/notify/doc.go。
 */

/** 一个通知类别（渠道按类别订阅）。名字和说明都用后端给的，前端不另写一份。 */
export type NotifyCategory = {
  key: string
  label: string
  description: string
  /** 新建渠道不指定类别时订不订它（打款提醒不订）；新建渠道的表单按它预先勾选。 */
  default: boolean
}

/** 能配置的渠道种类：feishu 飞书群机器人、qq QQ 机器人。 */
export type NotifyChannelType = { type: string; label: string }

/** 五项一起提交的那部分（PUT /api/notify/settings）。钟点都是北京时间 0–23。 */
export type NotifySettingsInput = {
  /** 安静时段：这期间不往外发，攒到时段结束再发（手动重发、测试消息不受影响）。 */
  quiet_enabled: boolean
  /** 从几点开始（含）。 */
  quiet_from_hour: number
  /** 到几点结束（不含）；比开始早表示跨过午夜。开着时不能和开始相同。 */
  quiet_to_hour: number
  /** 每日汇总：每天一条，列出提醒过、还没处理的事；没有就不发。 */
  digest_enabled: boolean
  /** 每天几点之后发。 */
  digest_hour: number
}

/** GET /api/notify/settings：设置，加上设置页要列的类别和渠道种类。 */
export type NotifySettings = NotifySettingsInput & {
  /** 消息里带不带平台的链接（服务配置了对外地址才带）；只读。 */
  links_enabled: boolean
  /** 全部通知类别，按设置页里的顺序。 */
  categories: NotifyCategory[]
  channel_types: NotifyChannelType[]
}

/** 一个通知渠道（GET /api/notify/channels 的一项）。凭据只有脱敏的样子。 */
export type NotifyChannel = {
  id: number
  /**
   * 渠道种类：feishu 飞书群机器人；qq QQ 机器人（没有地址和密钥：webhook 为空、secret_set 为 false，凭据在 QQ 机器人的设置里；
   * 一个部署只有一个；通知先存着，在群里有人 @机器人 时的回复里带出）。
   */
  type: string
  name: string
  /** false = 停用：不发，已经排着的等它重新启用或过期。 */
  is_active: boolean
  /** 订了哪几类（类别的键）。 */
  categories: string[]
  /** 脱敏的 Webhook 地址（令牌只留头尾几个字符）；没有配置或解不开时为空字符串。 */
  webhook: string
  /** 设了签名密钥。 */
  secret_set: boolean
  /** 保存的配置用不了的原因（例如服务器密钥换过、解不开了）；正常时为空字符串。 */
  config_error: string
  /** 最近一次成功发出的时间。 */
  last_sent_at: UnixSeconds | null
  /** 比最近一次成功更晚的那次失败的原因；没有时为空字符串。 */
  last_error: string
  last_error_at: UnixSeconds | null
  created_at: UnixSeconds
  updated_at: UnixSeconds
}

/**
 * POST /api/notify/channels 的请求体。webhook_url、secret 只出现在请求体里：不进查询缓存的键、不打日志、
 * 出错提示里也不回显。不传 categories 是默认的那几类（类别的 default 为真的），不传 is_active 是启用。
 * QQ 渠道不带 webhook_url、secret（带了 400 bad_type）；要先配置机器人、确认目标群，一个部署只有一个：
 * 409 qq_not_configured、qq_target_unconfirmed、qq_channel_exists。
 */
export type NotifyChannelInput = {
  type: string
  name: string
  is_active?: boolean
  categories?: string[]
  /** 飞书必填；QQ 不带。 */
  webhook_url?: string
  secret?: string
}

/**
 * PATCH /api/notify/channels/{id}：只带要改的项。webhook_url、secret 不传（或空字符串）是沿用原值；
 * 去掉签名密钥用 remove_secret。
 */
export type NotifyChannelPatch = {
  name?: string
  is_active?: boolean
  categories?: string[]
  webhook_url?: string
  secret?: string
  remove_secret?: boolean
}

/** 测试消息的失败代号（internal/notify 的 SendError.Code）。 */
export type NotifyTestCode =
  | 'bad_config'
  | 'network'
  | 'timeout'
  | 'redirect'
  | 'too_large'
  | 'bad_response'
  | 'http_status'
  | 'rate_limited'
  | 'sign_mismatch'
  | 'ip_not_allowed'
  | 'keyword_mismatch'
  | 'bad_request'
  | 'rejected'
  /** QQ 渠道：主动发送关着、目标群未授权、长连接没连上、没有目标群时回答它（只在群里有人 @机器人 时回复）。真发了时照实回答 ok、rejected、network、timeout、http_status、rate_limited。 */
  | 'passive_only'
  /** QQ：这次运行还没查到目标群的授权结果，没有真发（retryable）。 */
  | 'grant_unchecked'
  /** QQ：主动发送暂停中（active.state 是 restricted），没有真发。 */
  | 'active_paused'
  /** QQ：主动发送退避中（还没到 retry_at），没有真发（retryable）。 */
  | 'active_backoff'

/** POST /api/notify/channels/{id}/test：等发完才回答，总是 200。 */
export type NotifyTestResult = {
  /** 对方确认收到了。 */
  ok: boolean
  /** 失败时的代号；成功时为空字符串。 */
  code: NotifyTestCode | ''
  /** 失败时给人看的原因（只写事实）；成功时为空字符串。 */
  error: string
  /** 失败时：过一会儿再试可能就好了（网络、超时、限频）。 */
  retryable: boolean
}

/**
 * 一条通知在一个渠道上的送达情况：pending 等着发（含等重试、安静时段推迟）；sending 正在发；sent 对方确认收到了；
 * failed 不再自动重试（可以手动重发）；held 渠道现在发不出去、先存着（QQ 渠道：等群里有人 @机器人；needs_review 为真时是
 * 结果待核）；expired 过期没发出去。
 */
export type NotifyDeliveryStatus = 'pending' | 'sending' | 'sent' | 'failed' | 'held' | 'expired'

export type NotifyDelivery = {
  channel_id: number
  channel_name: string
  channel_type: string
  status: NotifyDeliveryStatus
  /** 发了几次（手动重发后从 0 算起）。 */
  attempts: number
  /** pending 时：什么时候发（或再试）。 */
  next_attempt_at: UnixSeconds | null
  last_attempt_at: UnixSeconds | null
  sent_at: UnixSeconds | null
  /** 过了这个时间还没发出去就不发了。 */
  expires_at: UnixSeconds
  /** 最近一次失败的原因；没有时为空字符串。 */
  last_error: string
  /** 后端写好的现状说明（安静时段推迟到几点、手动重发……），原样显示；没有时为空字符串。 */
  note: string
  /** 有人手动重发、还没发出去（不等安静时段）。 */
  manual: boolean
  /**
   * QQ 渠道：结果待核（回复发出去了却没拿到回执；不再自动带出、不过期），要人核实后处理
   * （POST /api/notify/qq/reviews/{notification_id}）；别的渠道总是 false。
   */
  needs_review: boolean
  /** QQ 渠道：腾讯最近一次给的错误码；没有时为 null。 */
  provider_code: number | null
  /** QQ 渠道：带出它的（sent）或正占着它的（held）那条 QQ 回复的编号，同 note 里「在 QQ 回复 #N 中带出」的 N；没有时为 null。 */
  qq_reply_id: number | null
}

/** 结构化的内容：合并在这条通知里的一件事（internal/notify 的 Item）。用不到的字段不出现；没有任何金额。 */
export type NotifyItem = {
  kind?: string
  account_id?: number
  account_label?: string
  component_id?: number
  component_name?: string
  item_id?: string
  platform?: Platform
  period_id?: number
  period_label?: string
  period_start?: string
  period_end?: string
  member_id?: number
  member_name?: string
  /** 原因（网易、系统给的原文；审核意见的邮箱、金额已打码）；后台程序错误（program_fault）时是哪一处。 */
  reason?: string
  has_password?: boolean
  failures?: number
  since?: UnixSeconds
  status?: string
  status_from?: string
  new_component?: boolean
  /** 到账已按结算单填入（bank_filled）：这一期是这次按结算单新建出来的。 */
  new_period?: boolean
  free?: boolean
  account_labels?: string[]
  cycle_days?: number
  last_payment?: string
  deadline?: string
  days_left?: number
  from?: string
  to?: string
  orders?: number
  reason_at?: UnixSeconds
  review_code?: number
  mail_type?: string
  mail_title?: string
  /** 站内消息数量异常（mailbox_flood）：这一轮没见过的消息数。 */
  mail_count?: number
  /** QQ 机器人（qq_down、qq_recovered）：哪一类问题（固定的说法）。 */
  problem?: string
  /**
   * 上传审批（submission_pending、submission_approved、submission_returned、submission_sent；send_unknown、send_failed、
   * send_commit_waiting、uncertain_create_open 也用 submission_id、title）：哪份提交、种类、作品名、提交人；退回的带审批意见。
   */
  submission_id?: number
  submission_kind?: string
  title?: string
  submitter?: string
  note?: string
  mail_time?: UnixSeconds
  mail_accounts?: string[]
  news_title?: string
  news_summary?: string
  news_link?: string
  /** 发往网易失败、作品操作结果不明：平台的代号（error_code）。 */
  code?: string
  /** 发往网易失败、网易明确拒绝时：网易指出的字段名（不带网易的文案）。 */
  fields?: string[]
  /** 文件传完等确认（send_commit_waiting）：回执在这之前确认有效。 */
  valid_until?: UnixSeconds
  /** 未了结的新建（uncertain_create_open）：这个账号名下几条。 */
  count?: number
  /** 作品操作结果不明（work_op_unknown）：作品操作的种类（apply_review、attach_master、online……；以它为准）、编号。 */
  op_kind?: string
  /** 同 op_kind 的旧名（留着给已有的读法）。 */
  operation?: string
  operation_id?: number
}

/** 一条通知（GET /api/notify/notifications 的一项）。 */
export type Notification = {
  id: number
  /** 种类，如 account_expired、sync_failed、mailbox_flood（站内消息数量异常）、program_fault（通知后台处理程序错误）。 */
  kind: string
  /** 类别的键。 */
  category: string
  /** 发给谁：group = 团队群。 */
  audience: string
  created_at: UnixSeconds
  title: string
  /** 正文，每件事一行。 */
  lines: string[]
  /** 整条末尾的一行，现在只有网易结算单（statement_new）有：「开票；录入新结算期」；别的种类为空字符串。 */
  action: string
  /** 平台里对应页面的完整地址；没有配置对外地址时为空字符串。 */
  link: string
  items: NotifyItem[]
  /** 各渠道的送达情况；发通知时没有任何渠道可发的为空数组。 */
  deliveries: NotifyDelivery[]
  /** 发通知时没有渠道可发，24 小时之内配上（或启用）订这一类的渠道会补发过去。 */
  waiting_for_channel: boolean
}

/** GET /api/notify/notifications 的查询参数。 */
export type NotificationQuery = {
  /** 1–100，默认 20。 */
  limit?: number
  /** 只看 id 比它小的（翻页游标）。 */
  before_id?: number
  category?: string
  kind?: string
  channel_id?: number
  /** 只看有渠道发送失败或过期没发出去的（和 channel_id 一起用时只看这个渠道的）。 */
  failed?: boolean
  /** 只看 QQ 渠道上有结果待核的送达记录的（可以和 channel_id 一起用）。 */
  review?: boolean
}

export type NotificationPage = {
  items: Notification[]
  /** 不为 null 时还有更早的，把它作为下一页的 before_id。 */
  next_before_id: number | null
  /** 符合筛选条件的总条数（不看 before_id）。 */
  total: number
}

/** 排着的通知在等什么：confirm 要持续一阵才算数、reason 被驳回的作品在等取原因、gather 等一会儿合并同种的事、cooldown 同一种两条之间的间隔（网易结算单 2 分钟，别的 30 分钟；说明在 note 里）。 */
export type PendingWaiting = 'confirm' | 'reason' | 'gather' | 'cooldown'

/**
 * 已经发现、还没建成通知的同一种事（GET /api/notify/pending 的一项，预计先发的在前）。
 * 时间是 Unix 秒：send_at 预计建成通知（对照每分钟一次，实际可能晚一点），deliver_at 预计送到渠道（安静时段里推迟到时段结束）。
 */
export type PendingNotification = {
  kind: string
  category: string
  /** 攒着几件。 */
  count: number
  /** 后端以后可能加别的，不认识的原样显示。 */
  waiting: PendingWaiting | (string & {})
  /** 后端写好的说明（因为什么、几点发、安静时段几点送到），原样显示。 */
  note: string
  send_at: UnixSeconds
  deliver_at: UnixSeconds
  title: string
  lines: string[]
  /** 同 Notification.action。 */
  action: string
}

// ───────────────────────── QQ 机器人（internal/api/routes_notify_qq.go）─────────────────────────

/** 长连接的状态：offline 没连；connecting 正在建立；resuming 正在恢复；online 在线；waiting_quota 建会话的配额用到头了、等窗口；terminal 终态（要人处理后重连）。 */
export type QqConnectionState = 'offline' | 'connecting' | 'resuming' | 'online' | 'waiting_quota' | 'terminal'

/** 目标群：none 没确认过；confirmed 已确认；unavailable 腾讯说机器人不在群里或被禁言；removed 机器人被移出了群，要重新确认。 */
export type QqTargetState = 'none' | 'confirmed' | 'unavailable' | 'removed'

/**
 * 主动发送：off 没打开；unknown 还没试过或刚恢复尝试；ok 最近一次成功；restricted 暂停尝试（没有权限，或腾讯回了不认识的错误码，
 * code 是那个码）；backoff 退避（超频、结果不明、限频、内容被拒、接口故障），retry_at 之后再试。
 */
export type QqActiveState = 'off' | 'unknown' | 'ok' | 'restricted' | 'backoff'

/**
 * 目标群有没有授权机器人主动发言（最近一次确定的结果）：allowed 已授权；denied 未授权；unknown 这个目标群从来没查到过结果
 * （没查过、一直查不到、应用无权查），或者没有目标群。之后查询失败不改它，原因在 error 里。
 */
export type QqGrantState = 'unknown' | 'allowed' | 'denied'

/**
 * 现在的一类问题：terminal 长连接终态；target 目标群不可用或机器人被移出；offline 长连接断开超过 2 分钟；proactive_denied 主动发送开着、
 * 目标群未授权；active_stopped 主动发送因为不认识的错误码暂停（reason 形如「错误码 40034999」）；channel_missing 机器人启用着、
 * 目标群已确认，却没有 QQ 渠道（since 是确认的时刻）；channel_disabled QQ 渠道停用了（since 是渠道最近一次修改）。后两类通知不会
 * 发到群里，reason 为空字符串。
 */
export type QqProblemKind = 'terminal' | 'target' | 'offline' | 'proactive_denied' | 'active_stopped' | 'channel_missing' | 'channel_disabled'

export type QqProblem = {
  /** 后端以后加的类别原样显示。 */
  problem: QqProblemKind | (string & {})
  /** 原因（固定的说法、错误码）；没有时为空字符串。 */
  reason: string
  since: UnixSeconds
}

/**
 * 指令面板（群里 ＠机器人 时弹出的那一排可点的指令，平台调腾讯的接口设）的同步状态：off 没有目标群，或者机器人没在跑（没配置、
 * 停用、AppSecret 用不了、长连接终态）：不同步；pending 正在同步，或者还没同步上这一版、这个目标群；ok 腾讯那边是这一版、
 * 关联着现在的目标群；failed 最近一次同步这一版、这个目标群失败了。
 */
export type QqPanelState = 'off' | 'pending' | 'ok' | 'failed'

/**
 * failed 的类别：rejected 腾讯回了错误码（看 code）；http 腾讯回了 HTTP 错误、没有错误码（看 http_status）；timeout 超时；
 * network 连接失败或断开；bad_reply 腾讯的回复缺了该有的东西。
 */
export type QqPanelError = 'rejected' | 'http' | 'timeout' | 'network' | 'bad_reply'

export type QqPanel = {
  state: QqPanelState | (string & {})
  /** failed 时的类别；别的状态为空字符串。后端以后加的原样给出。 */
  error: QqPanelError | '' | (string & {})
  /** failed：腾讯的错误码；没有时为 null。 */
  code: number | null
  /** failed：腾讯回的 HTTP 状态码（有错误码时也给）；没拿到回复时为 null。 */
  http_status: number | null
  /** 最近一次同步成功。 */
  ok_at: UnixSeconds | null
  /** 最近一次同步（有结果的）。 */
  attempt_at: UnixSeconds | null
  /** failed：下一次按时间自动重试；null = 不按时间重试（retry_on_online 为真时长连接下一次上线时再试，否则等手动重新同步，或者面板内容、目标群变了）。 */
  retry_at: UnixSeconds | null
  /** failed 而且是凭证一类的失败（HTTP 401、11243……）：长连接下一次上线时自动再试一次。后端还没给时没有这个键（当 false）。 */
  retry_on_online?: boolean
  /** 腾讯那边是这一版的面板项、关联着现在的目标群（失败、off 时也照实给）。 */
  current: boolean
  /** 这一版面板项的版本号。 */
  version: number
  /** 这一版的面板项，顺序即面板上的顺序（off 时也照样列出）。 */
  items: { name: string; desc: string }[]
}

export type QqGrant = {
  state: QqGrantState
  /** 查到这个结果（allowed 或 denied）的时间。 */
  checked_at: UnixSeconds | null
  /** denied：从什么时候开始未授权（同 proactive_denied 问题的 since）；不是 denied 时为 null。 */
  denied_since: UnixSeconds | null
  /** 这次运行里最近一次查询的时间（服务重启后为 null）。 */
  queried_at: UnixSeconds | null
  /** 应用能不能查：腾讯回「无权查」之后为 false；没查过时为 true。 */
  queryable: boolean
  /** 最近一次查询没查到结果的原因（固定的说法、错误码）；最近一次查到了为空字符串。 */
  error: string
}

/**
 * GET /api/notify/qq：机器人的配置和此刻的状态。没配置过时 configured 为 false，其余是零值。时间都是 Unix 秒，没有时为 null。
 * 回答里没有 AppSecret（只说设没设）、群和人的编号（目标群只给末 4 位）。
 */
export type QqBot = {
  configured: boolean
  /** 没配置时为空字符串。 */
  app_id: string
  /** AppSecret 已设置且解得开（被清掉、服务器密钥换过时为 false：要重新填）。 */
  secret_set: boolean
  /** 设置里的启用。 */
  enabled: boolean
  /** 运行时在用这份配置：启用了、AppSecret 可用（连没连上看 connection.state）。 */
  running: boolean
  /** 每条 @ 最多用几个回复序号（3–50；库里已有的 1、2 按 3 返回）。 */
  max_replies: number
  /** 主动发送（没有可用的回复锚点时试主动消息；目标群未授权时不去试，见 grant）。 */
  active_send: boolean
  updated_at: UnixSeconds | null
  /** QQ 通知渠道的编号；还没建时为 null。 */
  channel_id: number | null
  connection: {
    state: QqConnectionState
    /** 终态或最近一次断线的原因；没有时为空字符串。 */
    reason: string
    /** 最近一次断线时腾讯给的关闭码；0 = 没有。 */
    close_code: number
    since: UnixSeconds | null
    /** offline、waiting_quota 时：下一次拨号的时间。 */
    next_attempt_at: UnixSeconds | null
    last_ready_at: UnixSeconds | null
    last_resumed_at: UnixSeconds | null
    last_ack_at: UnixSeconds | null
    /** 最近一次心跳的往返毫秒数；0 = 没有。 */
    ack_latency_ms: number
  }
  /** 最近一次可能漏收 @ 的时段（断开到重新上线）；没有时为 null。 */
  gap: { from: UnixSeconds; to: UnixSeconds } | null
  /** 建会话的配额（每 24 小时）；没取到过时为 null。 */
  sessions: { remaining: number | null; total: number | null; reset_at: UnixSeconds | null }
  target: {
    state: QqTargetState
    /** 目标群编号的末 4 位；none 时为空字符串。 */
    group_tail: string
    confirmed_at: UnixSeconds | null
    /** unavailable、removed 的原因；没有时为空字符串。 */
    problem: string
    problem_code: number | null
    problem_at: UnixSeconds | null
  }
  /** 最近一个能拿来马上带出新通知的回复锚点；没有时为 null。 */
  anchor: { remaining_seconds: number; seq_left: number } | null
  /** QQ 渠道上存着、等着带出的条数。 */
  held: number
  /** 结果待核的条数。 */
  review: number
  /** 停在发出中的条数（停了 5 分钟以上的每 2 分钟按结果不明处理一遍）。 */
  sending: number
  active: {
    state: QqActiveState
    last_ok_at: UnixSeconds | null
    /** 最近一次被拒的错误码。 */
    code: number | null
    at: UnixSeconds | null
    /** backoff 时：什么时候再试。 */
    retry_at: UnixSeconds | null
  }
  /** 目标群有没有授权主动发言（主动发送关着时也查）。 */
  grant: QqGrant
  /** 指令面板的同步状态（POST /api/notify/qq/panel/sync 重新同步）。后端还没给时没有这个键。 */
  panel?: QqPanel
  /** 最近一次腾讯回了运行时不认识的错误码；没有时为 null。 */
  last_error: { code: number; reason: string; at: UnixSeconds } | null
  /** 这次运行以来不回复、只计数的消息（服务重启从零数起）。 */
  counts: { other_group: number; c2c: number; from_bot: number; duplicate: number; busy: number }
  /** 现在的问题；没配置、停用时为空数组。 */
  problems: QqProblem[]
}

/**
 * PUT /api/notify/qq/bot（要身份确认）。app_secret 不传或空是沿用；第一次保存、换 app_id、secret_set 为 false 时必须给。
 * enabled、max_replies、active_send 不传是不改（第一次保存时停用、5、开）。
 */
export type QqBotInput = {
  app_id: string
  app_secret?: string
  enabled?: boolean
  /** 3–50。 */
  max_replies?: number
  active_send?: boolean
}

/** POST /api/notify/qq/target-code（要身份确认）：8 位数字，5 分钟有效，明文只在这一次回答里。 */
export type QqTargetCode = {
  code: string
  expires_at: UnixSeconds
  /** 回答时还剩的秒数（按服务器的时钟，向下取整）：倒计时按它算。 */
  expires_in: number
}

// ───────────────────────── 模糊指令识别（internal/api/routes_notify_qq_ai.go）─────────────────────────

/** 思考模式：default 服务默认；deepseek_disabled DeepSeek · 停用思考。 */
export type QqAiThinking = 'default' | 'deepseek_disabled'

/** 输出上限用的参数名。 */
export type QqAiTokenParam = 'max_tokens' | 'max_completion_tokens'

/** 运行状态：off 不调用（停用、没配置齐、当前配置没测过）；ok 正常；paused 暂停（code 是原因）；cooldown 冷却到 until。 */
export type QqAiRuntimeState = 'off' | 'ok' | 'paused' | 'cooldown'

/** 测试连接、调用失败的本地代号（不是上游的原文）；运行时另有 local_limit、circuit。 */
export type QqAiCode =
  | 'ok'
  | 'bad_config'
  | 'blocked_address'
  | 'redirect'
  | 'dns'
  | 'tls'
  | 'unreachable'
  | 'timeout'
  | 'auth'
  | 'forbidden'
  | 'billing'
  | 'model_not_found'
  | 'endpoint_or_model'
  | 'rate_limited'
  | 'quota_or_rate_unknown'
  | 'overloaded'
  | 'unsupported'
  | 'upstream_error'
  | 'bad_response'
  | 'truncated'
  | 'invalid_intent'
  | 'key_unreadable'
  | 'local_limit'
  | 'circuit'

/** 最近一次测试连接。 */
export type QqAiLastTest = {
  at: UnixSeconds
  ok: boolean
  /** 后端以后加的代号原样给出。 */
  code: QqAiCode | (string & {})
  /** 上游的 HTTP 状态码；没拿到时为 null。 */
  upstream_status: number | null
  elapsed_ms: number
  /** 测的是哪个版本的配置。 */
  revision: number
  /** 测的就是现在这份配置（之后改过地址、密钥、模型、思考模式、输出上限、超时的为 false）。 */
  current: boolean
}

/**
 * GET /api/notify/qq/ai：配置（不含 API 密钥，只说设没设）、版本号、最近一次测试连接、此刻的运行状态、这次运行以来的计数。
 * 没保存过时 configured 为 false、revision 为 0，其余是默认值。
 */
export type QqAi = {
  configured: boolean
  /** 保存、测试时带着它（expected_revision）。 */
  revision: number
  enabled: boolean
  /** 规整后的基础地址；没填时为空字符串。 */
  base_url: string
  model: string
  thinking: QqAiThinking
  token_param: QqAiTokenParam
  /** 64–256。 */
  max_tokens: number
  /** 1–8。 */
  timeout_seconds: number
  /** API 密钥设了、解得开、对得上现在的地址。 */
  has_api_key: boolean
  /** 当前这份配置有一次测试连接通过（可以启用）。 */
  tested: boolean
  updated_at: UnixSeconds | null
  last_test: QqAiLastTest | null
  runtime: {
    state: QqAiRuntimeState
    /** paused、cooldown 的原因；别的状态为空字符串。 */
    code: string
    since: UnixSeconds | null
    /** cooldown 到什么时候。 */
    until: UnixSeconds | null
    /** 这份配置最近一次调用失败的代号；没有时为空字符串。 */
    last_failure: string
    last_failure_at: UnixSeconds | null
  }
  /** 这次运行以来的计数（服务重启从零数起）。calls = recognized + unrecognized + failed。 */
  counts: { calls: number; recognized: number; unrecognized: number; failed: number; filtered: number; unavailable: number }
}

/**
 * PUT /api/notify/qq/ai（要身份确认）：expected_revision 必带，其余不传是不改。api_key 只写，和 clear_api_key 互斥；
 * 改了服务地址而原来有密钥时必须二选一。
 */
export type QqAiInput = {
  expected_revision: number
  enabled?: boolean
  base_url?: string
  model?: string
  thinking?: QqAiThinking
  token_param?: QqAiTokenParam
  max_tokens?: number
  timeout_seconds?: number
  api_key?: string
  clear_api_key?: boolean
}

/** POST /api/notify/qq/ai/test（要身份确认）：实际执行了的测试连接。 */
export type QqAiTestResult = {
  ok: boolean
  code: QqAiCode | (string & {})
  upstream_status: number | null
  elapsed_ms: number
  revision: number
}
