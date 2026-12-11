import type { Bps, Day, Platform, UnixSeconds } from './common'
import type { SyncState } from './flow'
import type { SyncJob } from './sync'

/*
 * 组件：网易上的一件作品。平台从各网易账号的作品列表里自动发现组件，管理员不新建、不删除、不改名、不关联；
 * 能改的只有负责人、拉取间隔、备注、分成比例，以及按平台设置是否跳过拉取。
 *
 * 同一件作品可以同时上架手机版（pe）和电脑版（pc）。网易那边两个平台是两条作品、各有自己的 item_id
 * （电脑版那条带一个字段指向手机版那条），平台自动把它们合成一个组件：每个平台的上架情况和 item_id
 * 放在 platforms 里。流水、拉取状态、结算记录都按「组件 × 平台」；分成比例每个组件一套、两个平台共用。
 *
 * 字段与 internal/api/routes_components.go 的 componentView 一致（snake_case）。
 */

/** 组件在一个平台上的上架情况（网易侧的信息由镜像维护）和这个平台的拉取状态。 */
export type ComponentPlatform = {
  platform: Platform
  /** 上架项编号（作品操作的接口用它）；后端还没给时没有这个键。 */
  listing_id: number
  /**
   * 这个平台上的作品自己的 item_id（19 位数字，按字符串处理），拿去网易查这个平台用它。只上架一个平台时与
   * Component.item_id 相同；两个平台都上架时，电脑版这一项和组件的主 ID 不同。
   */
  item_id: string
  /** 网易侧的上架状态原文：init、reviewing、online、offline…… */
  status: string
  /** 网易侧的计价方式原文，如 diamond / free。 */
  price_type: string
  /** 售价（钻石）。 */
  price: number
  /** 网易返回的上架时间原文，只作显示：它会被后来的时间覆盖（下架再上架、平台侧的批量操作），不决定从哪天起要拉全。 */
  online_time: string
  /**
   * 上架下限（北京日期）：平台亲眼看见它从未上架变成上架的那一次，定格成那时最后一次确认它还没上架的那一天，之后不变；
   * 这一天之前的日子不要求拉全。空字符串 = 没有下限（第一次见到就已经上架的、升级之前就上架了的），每天都要拉全。
   */
  listed_from: string
  /** 这个平台不拉流水、不查缺口（免费作品、前置模组等）；库里已有的流水照常计入结算。 */
  skip_sync: boolean
  /** 网易作品列表里已经看不到它的起始时间；null = 还在。看不到的平台不再拉取。 */
  missing_since: UnixSeconds | null
  /** 平台在网易上删掉了这件作品的那次作品操作的编号；没有时 null（这时 missing_since 不为 null 是网易上找不到、不是平台删的）。 */
  deleted_on_netease: number | null
  /** 这个平台从未上架：没有上架时间、状态不是 online、也从没确认上架过（见过一次上架或卖过就永远不是）。 */
  never_listed: boolean
  /** 这个平台免费（price_type 是 free）。 */
  free: boolean
  /** 这个平台的拉取状态；跳过拉取的平台为 null，从未拉过的是全 0。 */
  sync: SyncState | null
}

export type Component = {
  id: number
  /** 属于哪个网易账号。 */
  account_id: number
  /** 网易账号在平台里的名字，如「账号 1」。 */
  account_label: string
  /**
   * 组件的主 ID：有手机版时是手机版的 item_id，只在电脑版上架的就是电脑版的。19 位数字，一律当字符串处理。
   * 各平台自己的 ID 见 platforms[].item_id。
   */
  item_id: string
  /** 网易侧的作品名，可能为空（网易没给名字）：界面退回显示 item_id。 */
  name: string
  /** 负责人；null = 还没指定。 */
  owner_member_id: number | null
  owner_member_name: string | null
  /** 拉取间隔（分钟）；null = 跟随全局默认。 */
  sync_interval_minutes: number | null
  notes: string
  /** 上架了哪些平台，手机版在前；只上架一个平台的组件只有一项。 */
  platforms: ComponentPlatform[]
  /** 今天生效的分成比例；还没设过（或今天还没开始生效）时为 null。 */
  current_shares: ShareSet | null
  /** 每个平台都从未上架（一个平台都没有的不算）。 */
  never_listed: boolean
  /** 每个平台都免费（一个平台都没有的不算）。 */
  free: boolean
  /**
   * 要设分成比例：今天没有生效的比例、却有过流水（各平台净钻石合计大于 0，设了跳过拉取的平台库里已有的流水也算）。
   * 与待处理事项的「未设分成」同一口径。
   */
  needs_shares: boolean
}

/** 一个成员在一组分成比例里的份额。 */
export type ShareEntry = {
  member_id: number
  member_name: string
  /** 万分比，4000 = 40%。 */
  ratio_bps: Bps
}

/**
 * 组件从 effective_from 起生效的一组分成比例，直到同组件的下一组开始；合计正好 10000。
 * 结算时一期用结算日（这一期的最后一天）那天生效的一组，整期都按它算。
 */
export type ShareSet = {
  id: number
  component_id: number
  /** 北京日期，从这天起生效。 */
  effective_from: Day
  note: string
  created_at: UnixSeconds
  /** 设置它的平台账号 id。 */
  created_by: number | null
  /** 设置人现在的显示名；没记设置人（系统设置、旧数据）或账号已删除时为 null。 */
  created_by_name: string | null
  /** 设置人的账号已删除（created_by、created_by_name 为 null）；没记设置人的为 false。 */
  created_by_deleted: boolean
  entries: ShareEntry[]
}

// ───────────────────────── 写操作的请求体 ─────────────────────────

/**
 * PATCH /api/components/{id}：只改带了的字段。owner_member_id、sync_interval_minutes 传 null 是清除
 * （间隔清除后跟随全局默认），不传是不改；notes 传空字符串是清空。
 */
export type ComponentPatch = {
  owner_member_id?: number | null
  /** 5–1440 分钟。 */
  sync_interval_minutes?: number | null
  /** 最多 500 字。 */
  notes?: string
}

export type ShareInput = {
  member_id: number
  ratio_bps: Bps
}

/** POST /api/components/{id}/shares：从 effective_from 起生效；同一天已有一套时替换它。 */
export type ShareSetInput = {
  effective_from: Day
  /** 说明，最多 200 字；空字符串等于不写。 */
  note?: string
  /** 合计必须正好 10000，每位成员只能出现一次。 */
  entries: ShareInput[]
}

/**
 * 「立即拉取」一个组件拉完了的回答（200，routes_sync.go 的 componentSyncView）：total 是要拉的「组件 × 平台」个数
 * （跳过拉取的、网易作品列表里看不到的平台不拉），成功、失败各几个，errors 是失败的原因（最多一条有代表性的，没有时是空数组）。
 */
export type ComponentSyncResult = {
  /** 200 时总是 true。 */
  done: true
  total: number
  succeeded: number
  failed: number
  errors: string[]
}

/**
 * POST /api/components/{id}/sync 的两种正常回答，按状态码分：
 * - done（200）：拉完了，结果见 ComponentSyncResult；
 * - background（202）：这个网易账号手上正有别的拉取，这个组件排在后面，等了 90 秒还没轮到，已转到后台接着拉；
 *   回答的是任务本身，结果按任务编号查（GET /api/sync/jobs/{id}）。
 * 不是这两种的都是错误：409 netease_unavailable（账号停用、没登录、会话失效又没能自动重新登录，detail 是原因）、
 * 409 sync_running（同一个组件已经在拉）、503 shutting_down（服务正在退出）、404 组件不存在。
 */
export type ComponentSyncOutcome = { kind: 'done'; result: ComponentSyncResult } | { kind: 'background'; job: SyncJob }

/**
 * POST /api/components/{id}/sync-vanished 的请求：补拉已经从网易作品列表消失的平台。北京日期，含两端，最多 120 天；
 * 每个平台只拉到它消失的那一天。platform 不给时两个平台都看。
 */
export type SyncVanishedInput = { platform?: Platform; from: Day; to: Day }
