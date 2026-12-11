import type { Day, Platform, UnixSeconds } from './common'
import type { FlowSettings } from './flow'

/*
 * 拉取（internal/api/routes_sync.go）：拉取计划的设置、各「组件 × 平台」的拉取状态、拉取记录、
 * 正在后台跑的拉取任务，以及由人发起的拉取。字段与 Go 的 JSON 标签一致。
 */

/** 拉取计划的五项（PUT /api/sync/settings 的请求体只带这五项）。与 FlowSettings 是同一个形状。 */
export type SyncSettings = FlowSettings

/**
 * 作品列表为什么按 5 分钟加快刷新：awaiting_result 有上架项在等网易出结果（审核准备中、审核中、自测准备中；自测中不算）；
 * recent_operation 平台一小时内提审、申请自测过（网易接受了或结果不明）；recent_apply_review 镜像到的提审时间（apply_review_time）
 * 在一小时内（在网易网页上提审的也算）。后端以后可能加别的，不认识的原样显示。
 */
export type ListingsFastReason = 'awaiting_result' | 'recent_operation' | 'recent_apply_review'

/** 此刻作品列表加快刷新的一个账号（拉取计划回答里 listings_fast 的一项，flow.ListingsFast）。 */
export type ListingsFast = {
  account_id: number
  /** 此刻按几分钟刷新（5）；刷新失败时照常退避，不按它。 */
  every_minutes: number
  /** 为什么加快，按 awaiting_result、recent_operation、recent_apply_review 的顺序。 */
  reasons: (ListingsFastReason | (string & {}))[]
  /** 在等网易出结果的上架项件数。 */
  awaiting: number
  /** 只因刚提审、申请自测而加快时，加快到什么时候；有在等结果的上架项时为 null（等到结果出来）。 */
  until: UnixSeconds | null
}

/**
 * GET / PUT /api/sync/settings 的回答：五项设置，加上此刻作品列表按 5 分钟加快刷新的账号（按账号编号；只给有 sync.manage 的人，
 * 别的为空数组）。
 */
export type SyncSettingsView = SyncSettings & { listings_fast: ListingsFast[] }

/** 拉取状态页的一行：一个「组件 × 平台」（含跳过拉取的）。0 / 空字符串 = 从未。 */
export type SyncStateRow = {
  component_id: number
  /** 网易侧的作品名，可能为空：界面退回显示 item_id。 */
  component_name: string
  /** 这个平台上的作品自己的 ID（电脑版的和手机版的不同），拿去网易查这一行用它。 */
  item_id: string
  account_id: number
  platform: Platform
  /** 这个平台设成了跳过拉取。 */
  skip_sync: boolean
  /** 网易作品列表里看不到它的起始时间；null = 还在。看不到的不再拉取。 */
  missing_since: UnixSeconds | null
  /** 这个平台从未上架（同组件列表的 platforms[].never_listed）。 */
  never_listed: boolean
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
  /** 拉过的最晚日期（今天拉过一次就是今天，不代表之前每天都拉全了）。 */
  synced_to: Day
  /**
   * 最近 62 天（含今天）里从第一天起连续拉全到的日期；今天拉过就算到今天；有没裁决的争议的日子不打断它；第一天就没拉全的是空字符串。
   * 「已拉全到」看它，不看 synced_to。
   */
  covered_through: Day
  /** 最近 62 天里（不含今天）没拉全的天数；0 = 没有缺口。一天结束以后拉过才算拉全；有没裁决的流水争议的日子不算（另见 recent_disputed_days）。 */
  recent_missing_days: number
  /** 最近 62 天里（含今天）有没裁决的流水争议的天数：这些日子只能裁决（GET /api/flow/disputes），不算缺失。 */
  recent_disputed_days: number
}

/** schedule 定时、backfill 每日回补、manual 手动、listings 刷新作品列表。 */
export type SyncRunKind = 'schedule' | 'backfill' | 'manual' | 'listings'

/** 一次拉取的记录（GET /api/sync/runs，新的在前）。一批拉取按网易账号各记一条。 */
export type SyncRun = {
  id: number
  kind: SyncRunKind
  /** 哪个网易账号；null = 不限账号。 */
  account_id: number | null
  /** 手动发起的平台账号 id；null = 系统（或发起的账号已删除）。 */
  requested_by: number | null
  /** 发起人现在的显示名；requested_by 为 null 时为 null。 */
  requested_by_name: string | null
  /** 发起人的账号已删除（requested_by 为 null）；系统发起的为 false。 */
  requested_by_deleted: boolean
  /** 由人发起的拉取所属的后台任务编号（GET /api/sync/jobs/{job_id}）；定时的、每日回补的为 null。 */
  job_id: string | null
  started_at: UnixSeconds
  /** null = 还在跑。 */
  finished_at: UnixSeconds | null
  /** 要拉的「组件 × 平台」个数（刷新作品列表时是平台数）。账号不可用而没拉的算在这里，不算成功也不算失败。 */
  total: number
  succeeded: number
  failed: number
  /** 有代表性的一条错误；没有时为空字符串。被服务退出打断的是「已中止」。 */
  error: string
}

/** all 全部、account 某个网易账号、period 某个结算期、component 一个组件、listings 刷新一个账号的作品列表。 */
export type SyncJobScope = 'all' | 'account' | 'period' | 'component' | 'listings'

/** running 还在跑（含排队等账号空出来）、finished 已结束（结果在 result）。 */
export type SyncJobStatus = 'running' | 'finished'

/** 因为网易账号不可用（没登录、会话失效）没拉的一个账号。 */
export type SyncUnavailable = {
  account_id: number
  /** 账号在平台里的名字；账号已删除时为空字符串。 */
  account_label: string
  /** 不可用的原因，如「网易账号还没有登录」。 */
  reason: string
  /** 这个账号下没拉的「组件 × 平台」个数。 */
  skipped: number
}

/** 一个任务结束以后的结果摘要（GET /api/sync/jobs/{id} 的 result）。 */
export type SyncJobResult = {
  /** 要拉的「组件 × 平台」个数；刷新作品列表是读了几个平台的列表。 */
  total: number
  succeeded: number
  failed: number
  /** 没拉的个数（total − succeeded − failed）：账号不可用的（见 unavailable）、被中止时剩下的。 */
  skipped: number
  unavailable: SyncUnavailable[]
  /** 失败、没拉的原因（每个账号最多一条有代表性的）。 */
  errors: string[]
  /** 服务退出、任务被取消，没做完（已经做了的算数）。 */
  aborted: boolean
  /** 整个任务没能做下去的原因；没有时为空字符串。 */
  error: string
  /**
   * error 的代号（同接口出错时的 code，如 netease_list_incomplete 网易作品列表不完整、netease_error 网易出错、
   * internal 服务器内部错误）；error 为空时为空字符串。界面按它分支，不看 error 的文字。
   */
  error_code: string
  /** 这个任务写下的拉取记录（GET /api/sync/runs 的 id）。 */
  run_ids: number[]
  /** 刷新作品列表的结果（两个平台合计）；别的任务为 null。 */
  listings: Omit<ListingsRefresh, 'done'> | null
}

/**
 * 一个由人发起的拉取任务。GET /api/sync/jobs 列出还在跑的（结束了就不在列表里）；GET /api/sync/jobs/{id} 按编号查一个，
 * 结束后带结果摘要（结束了的只在内存里留 24 小时、最多 200 个，服务重启后查不到）；发起一批拉取时 202 的响应体也是它。
 */
export type SyncJob = {
  /** 任务编号（16 位十六进制）：拉取记录里的 job_id 就是它。 */
  id: string
  status: SyncJobStatus
  scope: SyncJobScope
  /** scope 为 account、listings 时是哪个网易账号；component 时是组件所属的账号；否则为 null。 */
  account_id: number | null
  /** scope 为 period 时是哪个结算期，否则为 null。 */
  period_id: number | null
  /** scope 为 period 时是结算期的名字（如 2026-11），否则为 null。 */
  period_label: string | null
  /** scope 为 component 时是哪个组件，否则为 null。 */
  component_id: number | null
  /** scope 为 component 时是组件名（发起时的，可能为空字符串）和主 ID，否则为 null。 */
  component_name: string | null
  component_item_id: string | null
  /** 拉哪段日期（北京日期，含两端）；刷新作品列表没有日期，为空字符串。 */
  from: Day
  to: Day
  /** 发起的时间。这之后开始的拉取记录就是它的进度。 */
  started_at: UnixSeconds
  /** 结束的时间；还在跑时为 null。 */
  finished_at: UnixSeconds | null
  requested_by: number
  /** 发起人发起时的显示名。 */
  requested_by_name: string
  /** 结束以后的结果摘要；还在跑时为 null。 */
  result: SyncJobResult | null
}

/** POST /api/sync/run 的请求体：不带 account_id 是全部账号。 */
export type SyncRunInput = { account_id?: number }

/**
 * 刷新一个账号作品列表做完了的结果（200，两个平台合计）。等不及转到后台时回答的是 202 和任务本身（SyncJob），
 * 见 ListingsRefreshOutcome。
 */
export type ListingsRefresh = {
  /** 200 时总是 true。 */
  done: true
  /** 新发现的组件。 */
  new_components: number
  /** 作品新出现在某个平台上的（含新组件的）。 */
  added: number
  /** 已经在列表里、刷新了网易侧信息的（含消失后又出现的）。 */
  updated: number
  /** 网易侧改了名、组件名跟着改了的。 */
  renamed: number
  /** 这次起从网易作品列表里消失的。 */
  missing: number
  /** 这次完整的列表里没有、还没记消失的（连续两次完整的列表里都没有才记消失）。 */
  unseen: number
  /** 没能按关联字段（relate_item_id）并入对应组件的电脑版作品。 */
  mismatched: number
}

/**
 * POST /api/sync/accounts/{id}/listings 的两种正常回答，按状态码分：200 做完了（结果）；202 这个账号手上有别的拉取、
 * 等了 90 秒还没轮到，已转到后台（任务本身，结果按任务编号查）。
 */
export type ListingsRefreshOutcome = { kind: 'done'; result: ListingsRefresh } | { kind: 'background'; job: SyncJob }
