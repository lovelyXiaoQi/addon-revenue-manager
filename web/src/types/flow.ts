import type { Day, Platform, UnixSeconds } from './common'

/** 一段时间内付费钻石订单的汇总（internal/flow 的 Totals）。gross 含已退款的，net = gross − refund。 */
export type Totals = {
  /** 订单数，含已退款的。 */
  order_count: number
  refund_count: number
  gross_diamonds: number
  refund_diamonds: number
  net_diamonds: number
}

/** 每日序列里的一天；没有数据的日子是全 0。 */
export type DayPoint = Totals & { day: Day }

/** 一个组件在一个平台上的拉取状态（internal/flow 的 State）。0 / 空字符串 = 从未。 */
export type SyncState = {
  component_id: number
  platform: Platform
  last_attempt_at: UnixSeconds
  last_success_at: UnixSeconds
  last_error: string
  /**
   * last_error 的代号（同接口出错时的 code），界面按它分支：netease_orders_incomplete 网易给的订单不完整或自相矛盾、
   * netease_orders_invalid 网易给的订单数值有问题、netease_error 网易出错或连不上（别的业务错误照它自己的 code）；
   * 没有错误、这个错误没有代号（平台的程序错误、比库里少的流水记成了争议）、拉取成功时 last_error 写着的「几天待核对」、
   * 或者是升级之前记下的错误时为空字符串。
   */
  last_error_code: string
  /** 连续失败次数。 */
  failures: number
  next_due_at: UnixSeconds
  /** 拉过的最早日期（只说拉过，中间可能有没拉全的日子）。 */
  synced_from: Day
  /** 拉过的最晚日期（不代表之前每天都拉全了）。 */
  synced_to: Day
  /** 最近 62 天（含今天）里从第一天起连续拉全到的日期；今天拉过就算到今天；有没裁决的争议的日子不打断它；第一天就没拉全的是空字符串。 */
  covered_through: Day
  /** 最近 62 天里（不含今天）没拉全的天数；有没裁决的流水争议的日子不算在里面（另见 recent_disputed_days）；0 = 没有缺口。 */
  recent_missing_days: number
  /** 最近 62 天里（含今天）有没裁决的流水争议的天数：这些日子只能裁决，不算缺失。 */
  recent_disputed_days: number
}

/** 拉取计划的全局设置（internal/flow 的 Settings，JSON 字段名照抄它的标签）。 */
export type FlowSettings = {
  /** 关掉后只响应手动拉取。 */
  enabled: boolean
  /** 没有单独设置的组件多久拉一次。 */
  default_interval_minutes: number
  /** 每日回补重拉最近多少天（修正退款）。 */
  backfill_days: number
  /** 每天几点（北京时间）之后回补。 */
  backfill_hour: number
  /** 多久刷新一次各账号的作品列表（字段名沿用 Go 的现有标签）。 */
  listings_refresh_minutes: number
}

/**
 * 查流水的条件：北京日期，含两端，最多跨 366 天。不给 component_id 时是当前账号能看到的全部组件；
 * 不给 platform 时是两个平台合计（稿 C 的「合计 / PE / PC」就是换这个参数）；account_id 只看这个网易账号下的组件。
 */
export type FlowQuery = {
  from: Day
  to: Day
  component_id?: number
  platform?: Platform
  account_id?: number
}

/** 组件在一个平台上一段时间内的流水和拉取状态。 */
export type PlatformFlow = {
  platform: Platform
  totals: Totals
  /** 不拉流水的平台为 null。 */
  sync: SyncState | null
}

/** 组件在一段时间内的流水：各平台分开列出，totals 是各平台合计。总览的「组件流水」表、流水页按组件合计都用它。 */
export type ComponentFlow = {
  component_id: number
  /** 网易侧的作品名，可能为空：界面退回显示 item_id。 */
  name: string
  /** 组件的主 ID（见 Component.item_id）。 */
  item_id: string
  account_id: number
  account_label: string
  /** 只含要拉流水的平台，顺序 pe 在前。 */
  platforms: PlatformFlow[]
  totals: Totals
  /** 这段时间的最后一天有生效的分成比例；没有的话它的流水对应的到账留在公账。 */
  has_shares: boolean
}

// ───────────────────────── 流水争议（internal/api/routes_disputes.go）─────────────────────────

/** 争议的裁决：keep 保留库里的、accept 采用上游的、superseded 没裁决之前上游又给了不少于库里的数（系统了结）。 */
export type DisputeResolution = 'keep' | 'accept' | 'superseded'

/**
 * 一批争议的一个关联日（movedDayView）：同一个「组件 × 平台」在被争议的日子上一次核对无误之后订单变多过、照常写进了流水的那一天
 * （可能在别的结算期）。那批争议裁决之前，这一天所在的期也可能多算，同样拦默认计算。
 */
export type MovedDay = {
  component_id: number
  /** 网易侧的作品名，可能为空（界面退回显示 item_id）。 */
  name: string
  item_id: string
  platform: Platform
  day: Day
  /** 这一天所在的结算期（如 2026-12）；不在任何结算期里为空字符串。 */
  period: string
  /** 这一天变多之前（被争议的日子上一次核对无误之后第一次变多之前）的订单数。 */
  old_orders: number
  /** 这一天此刻的订单数（比 old_orders 多）。 */
  new_orders: number
  old_net_diamonds: number
  new_net_diamonds: number
}

/**
 * 一条流水争议（disputeView）：重拉时网易给的某一天比库里少，库里的值保留、这一天只算争议（不算缺失），等人裁决。
 * 没裁决的拦默认计算。
 */
export type FlowDispute = {
  id: number
  component_id: number
  /** 网易侧的作品名，可能为空（界面退回显示 item_id）。 */
  component_name: string
  /** 这个平台上的作品自己的 ID。 */
  item_id: string
  account_id: number
  account_label: string
  platform: Platform
  day: Day
  /**
   * lead_zero 开头一段变成零单、empty 整段为空、shrunk 这一天订单数变少、untrusted 相邻日不可信（这一天没拉全，同一段里相邻日的
   * 上游值被否过，上游给的未采信；只能采用上游的）。
   */
  kind: 'lead_zero' | 'empty' | 'shrunk' | 'untrusted'
  /** 属于哪一批（同一批的可以整组裁决：跨日的更正要整组采用，不然会重复计入）。 */
  batch: string
  /** 上游候选值的版本（候选值每变一次加一）；裁决时放进 seen。 */
  version: number
  /** 库里没有这一天（只有 untrusted）：stored 为全 0、stored_fetched_at 为 0。 */
  stored_missing: boolean
  /** 库里的值（计算按它）。 */
  stored: Totals
  /** 库里那一行原来的取数时刻；0 = 不明。 */
  stored_fetched_at: UnixSeconds
  /** 上游最近一次给的值。 */
  upstream: Totals
  /** 上游候选值那一次的取数开始时刻：之后上游的变化要重拉才看得到。 */
  upstream_fetched_at: UnixSeconds
  first_seen_at: UnixSeconds
  last_seen_at: UnixSeconds
  /** null = 没裁决。 */
  resolution: DisputeResolution | null
  /** 裁决人；没裁决的、系统了结的为 null。 */
  resolved_by: number | null
  /** 裁决人现在的显示名；resolved_by 为 null 或账号已删除时为 null。 */
  resolved_by_name: string | null
  /** 裁决人的账号已删除（resolved_by 为 null）；没裁决的、系统了结的为 false。 */
  resolved_by_deleted: boolean
  resolved_at: UnixSeconds | null
  /** 没裁决的：这批争议的关联日（这批争议挂着期间订单变多过的日子，可能在别的结算期）；已裁决的、没有时为空数组。 */
  linked_days: MovedDay[]
}

/** GET /api/flow/disputes 的筛选。period_id 是这个结算期的日期（含两端），与 from、to 一起给时取交集。 */
export type DisputeQuery = {
  period_id?: number
  account_id?: number
  component_id?: number
  platform?: Platform
  from?: Day
  to?: Day
  /** open 只列没裁决的（默认），all 连裁决过的一起列。 */
  status?: 'open' | 'all'
}

/**
 * POST /api/flow/disputes/resolve 的请求：decision 加一种选法——ids，或 batch（同一批的全部），或 component_id + platform
 * 加可选的 from、to；给了几样就同时满足几样。kind 为 untrusted 的只能 accept（keep 选中了它回 400 bad_decision）。
 */
export type ResolveDisputesInput = {
  decision: 'keep' | 'accept'
  /**
   * 预览时看到的每一条的编号和版本（按批次、按日期段选的也要带上整组的每一条）：选中的、此刻还没裁决的各条要和它一条不差，
   * 否则整组不做，409 dispute_changed，错误体的 current 是此刻的各条（可能为空：选中的已经全部了结）。
   */
  seen: { id: number; version: number }[]
  ids?: number[]
  batch?: string
  component_id?: number
  platform?: Platform
  from?: Day
  to?: Day
}

/** 裁决了的一条争议：裁决之后的样子，和那一天的流水裁决前后的值。 */
export type ResolvedDispute = FlowDispute & {
  before: Totals
  after: Totals
  complete_before: boolean
  complete_after: boolean
}

export type ResolveDisputesResult = { resolved: ResolvedDispute[] }
