import type { Day, Platform, UnixSeconds } from '@/types/common'
import type { ShareEntry } from '@/types/components'
import type { Totals } from '@/types/flow'
import type {
  AccountRow,
  CalcResult,
  Coverage,
  CoverageGap,
  DisputeGap,
  Drift,
  ItemListCheck,
  LinkGap,
  MemberShare,
  MemberShareItem,
  Period,
  PeriodConfirm,
  PeriodDetail,
  PeriodEvent,
  PeriodEventBody,
  PeriodProgress,
  PeriodStatus,
  PeriodSyncedEvent,
  PeriodSyncState,
  RecordRow,
  RowCoverage,
} from '@/types/periods'
import type { SyncJobResult } from '@/types/sync'

import { addDays, dayOf, dayRange, daysBetween, periodRange, settlementDay, startOfDay, type YearMonth } from '../lib/bjtime.ts'
import { divRound } from '../lib/format.ts'
import { ACCOUNTS, accountById, accountLabel } from './accounts.ts'
import { COMPONENTS, platformNeverListed, shareSetOn } from './components.ts'
import { SettleError, settle, settleErrorDetail, type DeductionAmount, type SampleDeduction, type SettleRow, type SettledRow } from './deductions.ts'
import { acceptedMissingDay, linkedDaysOf, listDisputes, openDisputeDays, openLinks } from './disputes.ts'
import { distribute } from './distribute.ts'
import { FIRST_FLOW_DAY, FLOW_ROWS, SKIPPED_FLOW_ROWS, ZERO_TOTALS, addTotals, syncStateOf } from './flow.ts'
import { memberName } from './members.ts'
import { NOW, TODAY } from './now.ts'

/*
 * 结算期的示例数据，放在内存里、可以改：示例数据模式下录入到账、计算分成、改备注、新建结算期、重新拉取都会改这里，
 * 页面重新取数据就能看到结果（刷新页面回到初始状态）。只在开发服务器的示例身份下用。
 *
 * 详情的拼法、计算和录入到账的口径照搬 internal/ledger（Detail、CalculateWith、SetBankAmount、coverage.go）：
 * - 计算时把当时的流水、比例和每人应得定格下来，之后详情里用定格的数字；
 * - 已计算的「账号 × 平台」改到账：在定格的钻石和比例上按新金额重新分配，这一行一直是已计算；清除到账才作废计算；
 *   金额没变什么都不做；
 * - 计算前把关（按顺序）：要算的「账号 × 平台」有拦计算的缺口、没裁决的流水争议或关联日时拒绝（flow_incomplete），这一期还没
 *   结束时拒绝（period_not_ended），结束之后没拿到过完整的作品列表时拒绝（item_list_unverified）；确认照算要带详情里的待确认
 *   内容（confirm），和此刻的不一样时拒绝（confirm_stale，带此刻的）；
 * - 设了跳过拉取的平台：不查缺口，库里已有的流水照常计入（records[].skip_sync）；从未上架的不查；已经消失的，卖过的在消失
 *   那天及之前的缺口拦计算，别的只提醒；
 * - 待核对：没录到账、这一期一钻都没有，又有拦计算的缺口或没裁决的争议的行（accounts[].unverified），整期不算结清；
 * - 算过之后流水变了（补上了缺口、晚到的退款）标出来，不自动重算；
 * - 成员应得里的已付、未付在这里是 null，由 api/endpoints 按看的人的打款、账目权限补上（看不到的留 null）。
 *
 * 初始状态（「现在」是 2026-12-07 13:10）：
 * - 2026-09：已结算（录入、计算的记录不在本期记录里）。建平台那天、还没接入网易账号时点过一次「重新拉取这一期」：没有
 *   要拉的；
 * - 2026-10：已结算：账号 1 两个平台先算好，账号 2、3 后来录入、计算。计算时方块家具最后 3 天没拉全、确认后照算的；之后补上了，所以账号 3 · PE「现在的流水和计算时不一样」。
 *   算完后重新拉取过两次：一次被中止（服务重启），一次出错；
 * - 2026-11：稿 B——账号 1、2 已录入到账并计算，账号 3 还没录入；方块家具最后 2 天没拉全（账号 3 没有凭据，重新拉取也拉不到，
 *   要确认照算，本期记录里那次重新拉取写着账号 3 不可用），旧版材质包（今天从网易作品列表消失、卖过）最后 1 天没拉全（消失
 *   之前的缺口，照样拦计算）；账号 1、2 下有几天流水争议没裁决（fixtures/disputes），重新计算要确认；账号 2 · PC（像素旗帜）
 *   一钻都没有、最后 3 天没拉全，是「待核对」；账号 3 在这一期结束之后没拿到过完整的作品列表；
 * - 2026-12：还没结束；像素画框 12-03 没拉全（账号 1 正常，「重新拉取这一期」能补上）；机械臂工具箱电脑版设了跳过拉取，
 *   库里有设跳过之前的几天流水，照常计入；齿轮工坊手机版 12-01 是 2026-11 那批争议的关联日（那批裁决之前同样拦计算）。
 * 到账金额 = 该「账号 × 平台」全部净钻石 × 0.33 分（与稿 B 的数字吻合）。
 */

const PLATFORM_ORDER: Record<Platform, number> = { pe: 0, pc: 1 }

type RowKey = `${number}:${Platform}`
const keyOf = (accountId: number, platform: Platform): RowKey => `${accountId}:${platform}`
function parseKey(key: RowKey): { account_id: number; platform: Platform } {
  const [account, platform] = key.split(':')
  return { account_id: Number(account), platform: platform === 'pc' ? 'pc' : 'pe' }
}

/** 一个「组件 × 平台」（Go 的 listing）。 */
type Listing = {
  component_id: number
  account_id: number
  platform: Platform
  /** 这个平台上的作品自己的 ID。 */
  item_id: string
  name: string
  /** 已经从网易作品列表消失。 */
  vanished: boolean
  /** 消失的那一天（北京日期）；还在列表里时为 null。 */
  vanished_on: Day | null
  /** 卖过（库里有过它的订单）：已经消失的，消失那天及之前的缺口照样拦计算。 */
  sold: boolean
  /** 设了跳过拉取：不查缺口，库里已有的流水照常计入。 */
  skip: boolean
  /** 从未上架：不拉、不查。 */
  never_listed: boolean
}

/** 要查缺口的：没跳过拉取、上过架的（ledger 的 listingInfo.checked）。 */
const checked = (l: Listing) => !l.skip && !l.never_listed

const listingKey = (l: Pick<Listing, 'component_id' | 'platform'>) => `${l.component_id}:${l.platform}`

/** 计算时定格的一个「组件 × 平台」（period_records + 当时的比例）；allotted、component_cost 是分到的（扣组件成本之前）和扣的组件成本。 */
type FrozenRecord = {
  component_id: number
  totals: Totals
  shares: ShareEntry[]
  earned_fen: number | null
  allotted_fen: number | null
  component_cost_fen: number | null
}

/** 定格的一笔应得（period_shares）。 */
type FrozenShare = { component_id: number | null; member_id: number; bps: number | null; fen: number }

/** 计算时定格的一个「账号 × 平台」（period_accounts 的计算列 + period_shares）。 */
type Frozen = {
  calculated_at: UnixSeconds
  total: number
  registered: number
  distributable_fen: number
  company_fen: number
  records: FrozenRecord[]
  shares: FrozenShare[]
  /** 定格的扣除（period_accounts 的 tax_fen 等 + 各项扣了多少）；计算时用的扣除项和它的版本。 */
  tax_fen: number
  cost_fen: number
  component_cost_fen: number
  amounts: DeductionAmount[]
  items: SampleDeduction[]
  revision: number
}

/** 一行的到账：金额、来源（手动录的 / 按网易结算单填的）。 */
type Bank = { fen: number; set_at: UnixSeconds; source: 'manual' | 'statement'; statement_id: number | null }

type PeriodState = {
  period: Period
  bank: Map<RowKey, Bank>
  frozen: Map<RowKey, Frozen>
  /** 这一期的扣除项（按先后）和版本。 */
  deductions: { revision: number; items: SampleDeduction[] }
  /** 旧的在前。 */
  events: PeriodEvent[]
}

/** 示例数据里的拒绝（状态码、代号、说明与服务端一致），由 api/endpoints 换成 ApiError。 */
export class SampleRejection extends Error {
  readonly status: number
  readonly code: string
  /** 个别代号另带的内容（409 confirm_stale 的 confirm），同服务端的错误体。 */
  readonly extra: Readonly<Record<string, unknown>> | null
  constructor(status: number, code: string, detail: string, extra: Readonly<Record<string, unknown>> | null = null) {
    super(detail)
    this.status = status
    this.code = code
    this.extra = extra
  }
}

const accountOrder = new Map(ACCOUNTS.map((a) => [a.id, a.sort_order]))
const byAccountPlatform = (
  a: { account_id: number; platform: Platform },
  b: { account_id: number; platform: Platform },
) =>
  (accountOrder.get(a.account_id) ?? 0) - (accountOrder.get(b.account_id) ?? 0) ||
  a.account_id - b.account_id ||
  PLATFORM_ORDER[a.platform] - PLATFORM_ORDER[b.platform]

/** 全部「组件 × 平台」（含设了跳过拉取的），按账号、平台（手机版在前）、组件排（与 ledger.loadListings 一致）。 */
function listings(): Listing[] {
  const out: Listing[] = []
  for (const c of COMPONENTS) {
    for (const p of c.platforms) {
      const rows = p.skip_sync ? SKIPPED_FLOW_ROWS : FLOW_ROWS
      out.push({
        component_id: c.id,
        account_id: c.account_id,
        platform: p.platform,
        item_id: p.item_id,
        name: c.name,
        vanished: p.missing_since !== null,
        vanished_on: p.missing_since === null ? null : dayOf(p.missing_since),
        sold: rows.some((r) => r.component_id === c.id && r.platform === p.platform && r.order_count > 0),
        skip: p.skip_sync,
        never_listed: platformNeverListed(c.id, p),
      })
    }
  }
  return out.toSorted((a, b) => byAccountPlatform(a, b) || a.component_id - b.component_id)
}

/** 一段日期里的实时流水（设了跳过拉取的用库里已有的那几天）；except 里的日子不算（计算时那几天还没拉到）。 */
function liveTotals(l: Listing, period: Period, except?: ReadonlySet<Day>): Totals {
  let totals = ZERO_TOTALS
  for (const row of l.skip ? SKIPPED_FLOW_ROWS : FLOW_ROWS) {
    if (row.component_id !== l.component_id || row.platform !== l.platform) continue
    if (row.day < period.start_day || row.day > period.end_day || except?.has(row.day)) continue
    totals = addTotals(totals, row)
  }
  return totals
}

/** 结算期最后一天生效的比例（两个平台共用一套）。 */
const sharesOn = (componentId: number, period: Period): ShareEntry[] =>
  shareSetOn(componentId, period.end_day)?.entries ?? []

const sameTotals = (a: Totals, b: Totals) =>
  a.order_count === b.order_count &&
  a.refund_count === b.refund_count &&
  a.gross_diamonds === b.gross_diamonds &&
  a.refund_diamonds === b.refund_diamonds &&
  a.net_diamonds === b.net_diamonds

const isZero = (t: Totals) => sameTotals(t, ZERO_TOTALS)

// ───────────────────────── 流水拉全了没有（ledger 的 coverage.go）─────────────────────────

/**
 * 示例里「没拉全」的日子（这一天只在当天拉过、没在结束以后再拉）：方块家具 11-20、11-21（账号 3 没有凭据，补不上），
 * 旧版材质包 11-21（已经从网易作品列表消失，只提醒），像素画框 12-03（账号 1 正常，重新拉取能补上），像素旗帜电脑版 11-19 至 11-21
 * （11-21 是相邻日不可信的争议：没裁决之前只算争议，采用上游的之后算拉全）。
 * 示例流水从 FIRST_FLOW_DAY 才有，更早的日子都算没拉过。
 */
const GAPS = new Map<string, Set<Day>>([
  ['5:pe', new Set(['2026-11-20', '2026-11-21'])],
  ['9:pe', new Set(['2026-11-21'])],
  ['14:pc', new Set(['2026-11-19', '2026-11-20', '2026-11-21'])],
  ['7:pe', new Set(['2026-12-03'])],
])

/**
 * 某个「组件 × 平台」的某一天拉全了没有（今天拉过就算）。没裁决的流水争议那一天只算争议、不算缺失（ledger.loadCovers：
 * 拉全到哪天跨过它接着往后数），拦不拦计算由争议本身决定。
 */
function fetched(l: Pick<Listing, 'component_id' | 'platform'>, day: Day): boolean {
  if (day < FIRST_FLOW_DAY || day > TODAY) return false
  return !(GAPS.get(listingKey(l))?.has(day) ?? false) || acceptedMissingDay(l.component_id, l.platform, day)
}

type Cover = { missing: Day[]; through: Day }

/** 一个「组件 × 平台」在这一期里拉全了没有（ledger.loadCovers）：只看今天以前的日子；从第一天起连续拉全到哪天。 */
function coverOf(l: Listing, period: Period): Cover {
  const last = period.end_day < TODAY ? period.end_day : TODAY
  const out: Cover = { missing: [], through: '' }
  if (period.start_day > last) return out
  // 没裁决的争议那一天只算争议、不算缺失，拉全到哪天跨过它接着往后数
  const disputed = new Set(openDisputeDays(l.component_id, l.platform, period.start_day, last))
  let broken = false
  for (const day of dayRange(period.start_day, last)) {
    const good = fetched(l, day) || disputed.has(day)
    if (!good && day < TODAY) out.missing.push(day)
    if (good && !broken) out.through = day
    else broken = true
  }
  return out
}

/** 连续的日子合成一段：「开始~结束」，单独一天只写日期（rangeView）；详情里最多 10 段，待确认内容里不截断。 */
function rangeTexts(days: readonly Day[], max = 10): string[] {
  const ranges: { from: Day; to: Day }[] = []
  for (const day of days) {
    const last = ranges.at(-1)
    if (last && addDays(last.to, 1) === day) last.to = day
    else ranges.push({ from: day, to: day })
  }
  return ranges.slice(0, max).map((r) => (r.from === r.to ? r.from : `${r.from}~${r.to}`))
}

/** 这一期没裁决的流水争议（不论设没设跳过拉取、消没消失），按组件、日子（ledger.DisputeGap）。 */
function disputesOf(account_id: number, platform: Platform, period: Period): DisputeGap[] {
  return listDisputes({ accountId: account_id, platform, from: period.start_day, to: period.end_day, openOnly: true }).map((d) => {
    const l = listings().find((x) => x.component_id === d.component_id && x.platform === d.platform)
    return {
      id: d.id,
      component_id: d.component_id,
      name: l?.name ?? '',
      item_id: l?.item_id ?? '',
      day: d.day,
      kind: d.kind,
      batch: d.batch,
      stored_missing: d.stored_missing,
      stored_orders: d.stored.order_count,
      upstream_orders: d.upstream.order_count,
      stored_net_diamonds: d.stored.net_diamonds,
      upstream_net_diamonds: d.upstream.net_diamonds,
      version: d.version,
      upstream_fetched_at: d.upstream_fetched_at,
      linked_days: linkedDaysOf(d.batch),
    }
  })
}

/** 这一期里的关联日（ledger.LinkGap）：所属那批争议还没裁决完的，按组件、日子。 */
function linksOf(account_id: number, platform: Platform, period: Period): LinkGap[] {
  return openLinks({ accountId: account_id, platform, from: period.start_day, to: period.end_day }).toSorted(
    (a, b) => a.component_id - b.component_id || (a.day < b.day ? -1 : a.day > b.day ? 1 : 0),
  )
}

/**
 * 一个「账号 × 平台」的覆盖情况（ledger.coverageByKey + toCoverageView）：设了跳过拉取的、从未上架的不查；还在列表里的缺口都拦
 * 计算；已经消失的，卖过的在消失那天及之前的拦（blocking），别的只提醒——已经消失又卖过的可能有两项。拦计算的在前。
 * 另带这一期没裁决的流水争议和关联日。
 */
function coverageOf(key: RowKey, period: Period): Coverage {
  const { account_id, platform } = parseKey(key)
  const disputes = disputesOf(account_id, platform, period)
  const links = linksOf(account_id, platform, period)
  const c: Coverage = {
    components: 0,
    incomplete: 0,
    missing_days: 0,
    first_missing: '',
    vanished: 0,
    vanished_missing_days: 0,
    gaps: [],
    disputed_days: disputes.length,
    disputes,
    linked_days: links.length,
    links,
  }
  const reminders: CoverageGap[] = []
  for (const l of listings()) {
    if (l.account_id !== account_id || l.platform !== platform || !checked(l)) continue
    if (!l.vanished) c.components++
    const { blocking: blockingDays, remind: remindDays } = splitMissing(l, period)
    if (blockingDays.length === 0 && remindDays.length === 0) continue
    const gap = (days: Day[], blocking: boolean): CoverageGap => ({
      component_id: l.component_id,
      name: l.name,
      item_id: l.item_id,
      vanished: l.vanished,
      blocking,
      missing_days: days.length,
      ranges: rangeTexts(days),
    })
    if (blockingDays.length > 0) {
      c.incomplete++
      c.missing_days += blockingDays.length
      const first = blockingDays[0] ?? ''
      if (c.first_missing === '' || first < c.first_missing) c.first_missing = first
      c.gaps.push(gap(blockingDays, true))
    }
    if (remindDays.length > 0) {
      c.vanished++
      c.vanished_missing_days += remindDays.length
      reminders.push(gap(remindDays, false))
    }
  }
  c.gaps.push(...reminders)
  return c
}

/**
 * 一个「组件 × 平台」这一期没拉全的日子，分成拦计算的和只提醒的：还在列表里的都拦；已经消失的，卖过的在消失那天及之前的拦，
 * 别的只提醒。
 */
function splitMissing(l: Listing, period: Period): { blocking: Day[]; remind: Day[] } {
  const { missing } = coverOf(l, period)
  const vanishedOn = l.vanished_on
  const blocking = vanishedOn === null ? missing : l.sold ? missing.filter((d) => d <= vanishedOn) : []
  return { blocking, remind: missing.filter((d) => !blocking.includes(d)) }
}

/**
 * 计算要确认的内容（ledger.Confirmation，按 Normalize 的顺序）：只看要算的「账号 × 平台」（录了到账的）——
 * 拦计算的缺口（全部日子）、没裁决的流水争议（编号和版本）、关联日、还没到的天数、结束之后没拿到过完整作品列表的。
 */
function confirmOf(state: PeriodState): PeriodConfirm {
  const { period } = state
  const unfinished = unfinishedDays(period)
  const out: PeriodConfirm = { empty: true, gaps: [], disputes: [], links: [], unfinished_days: unfinished, item_lists: [] }
  const keys = [...state.bank.keys()]
  for (const key of keys) {
    const { account_id, platform } = parseKey(key)
    for (const l of listings()) {
      if (l.account_id !== account_id || l.platform !== platform || !checked(l)) continue
      const { blocking } = splitMissing(l, period)
      if (blocking.length > 0) out.gaps.push({ component_id: l.component_id, platform, ranges: rangeTexts(blocking, Number.POSITIVE_INFINITY) })
    }
    for (const d of disputesOf(account_id, platform, period)) out.disputes.push({ id: d.id, version: d.version })
    for (const k of linksOf(account_id, platform, period)) {
      out.links.push({
        batch: k.batch,
        component_id: k.component_id,
        platform: k.platform,
        day: k.day,
        old_orders: k.old_orders,
        new_orders: k.new_orders,
        old_net_diamonds: k.old_net_diamonds,
        new_net_diamonds: k.new_net_diamonds,
        disputes: k.disputes.map((d) => ({ id: d.id, version: d.version })),
      })
    }
    if (unfinished === 0 && !itemListAfterEnd(period, ITEM_LIST_AT.get(key) ?? 0)) out.item_lists.push({ account_id, platform })
  }
  out.gaps.sort((a, b) => a.component_id - b.component_id || PLATFORM_ORDER[a.platform] - PLATFORM_ORDER[b.platform])
  out.disputes.sort((a, b) => a.id - b.id)
  out.links.sort((a, b) => (a.batch < b.batch ? -1 : a.batch > b.batch ? 1 : 0) || a.component_id - b.component_id || PLATFORM_ORDER[a.platform] - PLATFORM_ORDER[b.platform] || (a.day < b.day ? -1 : 1))
  out.item_lists.sort((a, b) => a.account_id - b.account_id || PLATFORM_ORDER[a.platform] - PLATFORM_ORDER[b.platform])
  out.empty = out.gaps.length === 0 && out.disputes.length === 0 && out.links.length === 0 && unfinished === 0 && out.item_lists.length === 0
  return out
}

/** 待确认内容按固定顺序排好（ledger.Confirmation.Normalize），比较用；empty 不看。 */
const normalizedConfirm = (c: PeriodConfirm) =>
  JSON.stringify({
    gaps: c.gaps.map((g) => [g.component_id, g.platform, g.ranges.toSorted()]).toSorted(),
    disputes: c.disputes.map((d) => [d.id, d.version]).toSorted(),
    // 关联日的量、所属争议的版本变了也算不一样（带回时不给的当成 0 和空）
    links: c.links
      .map((k) => [
        k.batch,
        k.component_id,
        k.platform,
        k.day,
        k.old_orders ?? 0,
        k.new_orders ?? 0,
        k.old_net_diamonds ?? 0,
        k.new_net_diamonds ?? 0,
        (k.disputes ?? []).map((d) => [d.id, d.version]).toSorted(),
      ])
      .toSorted(),
    unfinished: c.unfinished_days,
    items: c.item_lists.map((l) => [l.account_id, l.platform]).toSorted(),
  })

/** 带回来的待确认内容和此刻的一样（ledger.Confirmation.Equal）。 */
function sameConfirm(seen: PeriodConfirm | undefined, now: PeriodConfirm): boolean {
  return seen !== undefined && normalizedConfirm(seen) === normalizedConfirm(now)
}

/** 拦计算：有拦计算的缺口、没裁决的流水争议或关联日（ledger.Coverage.Blocks）。 */
const blocks = (c: Coverage) => c.incomplete > 0 || c.disputed_days > 0 || c.linked_days > 0

/**
 * 各「账号 × 平台」最近一次拿到完整作品列表的时刻（item_list_checks）：账号 1、2 今天刷新过；账号 3 没有凭据，
 * 11-12 之后就没拿到过。
 */
const ITEM_LIST_AT = new Map<RowKey, UnixSeconds>([
  ['1:pe', NOW - 40 * 60],
  ['1:pc', NOW - 40 * 60],
  ['2:pe', NOW - 40 * 60],
  ['2:pc', NOW - 40 * 60],
  ['3:pe', startOfDay('2026-11-12') + 8 * 3600],
])

/** 最近一次拿到完整作品列表的时刻在这一期结束之后（ledger.itemListAfterEnd）。 */
const itemListAfterEnd = (period: Period, at: UnixSeconds) => at !== 0 && at >= startOfDay(addDays(period.end_day, 1))

/** 这一期里今天和以后的天数（ledger.unfinishedDays）。 */
function unfinishedDays(period: Period): number {
  if (period.end_day < TODAY) return 0
  const from = period.start_day > TODAY ? period.start_day : TODAY
  return daysBetween(from, period.end_day) + 1
}

// ───────────────────────── 计算（ledger.CalculateWith）─────────────────────────

let nextEventId = 1

function addEvent(state: PeriodState, event: { at: UnixSeconds; actor: string | null; actor_deleted?: boolean } & PeriodEventBody): void {
  state.events.push({ actor_deleted: false, ...event, id: nextEventId++ })
}

type CalcOptions = {
  /** 计算时还没拉到的日子（示例用：之后补上了，现在的流水和定格的就不一样了）。 */
  missingAtCalc?: ReadonlyMap<string, ReadonlySet<Day>>
}

/** 一个「账号 × 平台」现在的流水和结算日生效的比例（计算、预览扣除项用）。 */
type LiveRow = { key: RowKey; live: { l: Listing; totals: Totals; shares: ShareEntry[] }[]; total: number }

function liveRow(state: PeriodState, key: RowKey, options: CalcOptions = {}): LiveRow {
  const { account_id, platform } = parseKey(key)
  const live = listings()
    .filter((l) => l.account_id === account_id && l.platform === platform)
    .map((l) => ({
      l,
      totals: liveTotals(l, state.period, options.missingAtCalc?.get(listingKey(l))),
      shares: sharesOn(l.component_id, state.period),
    }))
  return { key, live, total: live.reduce((a, x) => a + x.totals.net_diamonds, 0) }
}

/** 交给 settle 的一行：参与分成的是设了比例的（distribute 的 key 是组件编号）。 */
function settleRowOf(row: LiveRow, bankFen: number): SettleRow {
  const { account_id, platform } = parseKey(row.key)
  return {
    account_id,
    platform,
    bank_fen: bankFen,
    total_diamonds: row.total,
    items: row.live
      .filter((x) => x.shares.length > 0)
      .map((x) => ({
        key: String(x.l.component_id),
        diamonds: x.totals.net_diamonds,
        ratios: x.shares.map((s) => ({ member_id: s.member_id, bps: s.ratio_bps })),
      })),
  }
}

/** 组件成本按哪个组件摊：distribute 的 key 就是组件编号。 */
const componentOfKeys = () => new Map(COMPONENTS.map((c) => [String(c.id), c.id]))

/** 这一期按现在的扣除项算这几行（计算、预览共用）；算不下去时抛 SettleError。 */
function settleState(state: PeriodState, rows: readonly LiveRow[]): SettledRow[] {
  const input = rows.map((r) => settleRowOf(r, state.bank.get(r.key)?.fen ?? 0))
  return settle(input, state.deductions.items, componentOfKeys()).rows
}

/** 按一行算好的结果定格（period_records、period_shares、period_accounts 的扣除列）。 */
function frozenOf(row: LiveRow, s: SettledRow, now: UnixSeconds, items: readonly SampleDeduction[], revision: number): Frozen {
  const earnedBy = new Map<number, number>()
  for (const sh of s.dist.shares) earnedBy.set(Number(sh.key), (earnedBy.get(Number(sh.key)) ?? 0) + sh.fen)
  const records: FrozenRecord[] = []
  for (const x of row.live) {
    const earned = earnedBy.get(x.l.component_id)
    if (isZero(x.totals) && earned === undefined) continue // 没有流水的不必定格
    const key = String(x.l.component_id)
    records.push({
      component_id: x.l.component_id,
      totals: x.totals,
      // 定格的比例只存参与了分成的（period_shares），与 ledger.loadFrozenShareEntries 一致
      shares: earned === undefined ? [] : x.shares,
      earned_fen: earned ?? null,
      allotted_fen: earned === undefined ? null : (s.allotted.get(key) ?? 0),
      component_cost_fen: earned === undefined ? null : (s.component_costs.get(key) ?? 0),
    })
  }
  return {
    calculated_at: now,
    total: row.total,
    registered: s.dist.registered_diamonds,
    distributable_fen: s.dist.distributable_fen,
    company_fen: s.dist.company_fen,
    records,
    shares: s.dist.shares.map((sh) => ({ component_id: Number(sh.key), member_id: sh.member_id, bps: sh.bps, fen: sh.fen })),
    tax_fen: s.tax_fen,
    cost_fen: s.cost_fen,
    component_cost_fen: s.component_cost_fen,
    amounts: s.amounts,
    items: [...items],
    revision,
  }
}

/** 这几行按现在的流水、比例、扣除项计算并定格；算不下去时 409（同 ledger 的 deductionAPIError）。 */
function freezeRows(state: PeriodState, keys: readonly RowKey[], now: UnixSeconds, options: CalcOptions = {}): Frozen[] {
  const rows = keys.map((key) => liveRow(state, key, options))
  let settled: SettledRow[]
  try {
    settled = settleState(state, rows)
  } catch (error) {
    if (error instanceof SettleError) {
      throw new SampleRejection(409, error.info.code, settleErrorDetail(error.info, accountLabel, componentLabel), { index: error.info.position })
    }
    throw error
  }
  return rows.map((row, i) => {
    const s = settled[i]
    if (!s) throw new Error('settle 少了一行')
    return frozenOf(row, s, now, state.deductions.items, state.deductions.revision)
  })
}

const componentLabel = (id: number) => COMPONENTS.find((c) => c.id === id)?.name ?? `#${id}`

/** 这一期算过的行里有没有定格了扣除的（改任何一行的到账都会让整期作废）。 */
const hasFrozenDeductions = (state: PeriodState) =>
  [...state.frozen.values()].some((f) => f.amounts.length > 0)

/** 在定格的数据上按新的到账重新分配（ledger.redistribute）：参与分成的条目、钻石、比例、全部钻石都用定格的。 */
function redistribute(frozen: Frozen, bankFen: number): void {
  const items: { key: string; diamonds: number; ratios: { member_id: number; bps: number }[] }[] = []
  for (const s of frozen.shares) {
    if (s.component_id === null || s.bps === null) continue
    const key = String(s.component_id)
    let item = items.find((i) => i.key === key)
    if (!item) {
      const record = frozen.records.find((r) => r.component_id === s.component_id)
      item = { key, diamonds: record?.totals.net_diamonds ?? 0, ratios: [] }
      items.push(item)
    }
    item.ratios.push({ member_id: s.member_id, bps: s.bps })
  }
  items.sort((a, b) => Number(a.key) - Number(b.key))
  for (const item of items) item.ratios.sort((a, b) => a.member_id - b.member_id)
  const dist = distribute(bankFen, frozen.total, items)
  frozen.distributable_fen = dist.distributable_fen
  frozen.company_fen = dist.company_fen
  for (const s of frozen.shares) s.fen = 0
  const byListing = new Map<number, number>()
  for (const d of dist.shares) {
    const share = frozen.shares.find((s) => s.component_id === Number(d.key) && s.member_id === d.member_id)
    if (share) share.fen = d.fen
    byListing.set(Number(d.key), (byListing.get(Number(d.key)) ?? 0) + d.fen)
  }
  for (const r of frozen.records) {
    if (r.earned_fen === null) continue
    r.earned_fen = byListing.get(r.component_id) ?? 0
    r.allotted_fen = r.earned_fen
    r.component_cost_fen = 0
  }
}

const PLATFORM_NAME: Record<Platform, string> = { pe: '手机版', pc: '电脑版' }

/** 「齿轮工坊 2026-11-20 至 2026-11-21」：段太多时只列前两段（ledger.gapText）。 */
function gapText(g: CoverageGap): string {
  const parts = g.ranges.slice(0, 2).map((r) => r.replace('~', ' 至 '))
  if (g.ranges.length > 2) parts.push(`等 ${g.ranges.length} 段`)
  return `${g.name || g.item_id} ${parts.join('、')}`
}

/** 「齿轮工坊 2026-11-14 库里 196 单、上游 193 单」；相邻日不可信的写「库里没有（没拉全）、上游 N 单（…未采信）」（ledger.disputeText）。 */
function disputeText(d: DisputeGap): string {
  if (d.kind === 'untrusted') {
    return `${d.name || d.item_id} ${d.day} 库里${d.stored_missing ? '没有' : '没拉全'}、上游 ${d.upstream_orders} 单（相邻日的上游值被否过，未采信）`
  }
  return `${d.name || d.item_id} ${d.day} 库里 ${d.stored_orders} 单、上游 ${d.upstream_orders} 单`
}

/** 「齿轮工坊 2026-12-01 多 6 单，对应的争议在 2026-11 期 2026-11-14、2026-11 期 2026-11-15」（ledger.linkText）。 */
function linkText(k: LinkGap): string {
  const days = k.disputes.map((d) => (d.period === '' ? d.day : `${d.period} 期 ${d.day}`))
  return `${k.name || k.item_id} ${k.day} 多 ${k.new_orders - k.old_orders} 单，对应的争议在 ${days.join('、')}`
}

type Blocked = { row: RowCoverage; coverage: Coverage }

/**
 * 有拦计算的缺口、没裁决的流水争议或关联日时拒绝计算的说明（ledger.errFlowIncomplete）：开头照实际有的写——流水没拉全、
 * 有没裁决的流水争议、有没裁决的流水争议的关联日，几样都有时用「，」连起来。
 */
function flowIncompleteMessage(rows: readonly Blocked[], itemLists: number, unfinished: number): string {
  const heads: string[] = []
  if (rows.some((r) => r.coverage.incomplete > 0)) heads.push('流水没拉全')
  if (rows.some((r) => r.coverage.disputed_days > 0)) heads.push('有没裁决的流水争议')
  if (rows.some((r) => r.coverage.linked_days > 0)) heads.push('有没裁决的流水争议的关联日')
  const parts: string[] = []
  for (const [i, { row, coverage }] of rows.entries()) {
    if (i === 3) {
      parts.push(`另有 ${rows.length - 3} 个「账号 × 平台」`)
      break
    }
    const facts: string[] = []
    if (coverage.incomplete > 0) {
      const items: string[] = []
      for (const g of coverage.gaps) {
        if (!g.blocking) break
        if (items.length === 3) {
          items.push(`共 ${coverage.incomplete} 个`)
          break
        }
        items.push(gapText(g))
      }
      facts.push(`${coverage.incomplete} 个组件缺 ${coverage.missing_days} 天（${items.join('；')}）`)
    }
    if (coverage.disputed_days > 0) {
      const items = coverage.disputes.slice(0, 3).map(disputeText)
      if (coverage.disputed_days > 3) items.push(`共 ${coverage.disputed_days} 天`)
      facts.push(`${coverage.disputed_days} 天流水有争议（${items.join('；')}）`)
    }
    if (coverage.linked_days > 0) {
      const items = coverage.links.slice(0, 3).map(linkText)
      if (coverage.linked_days > 3) items.push(`共 ${coverage.linked_days} 天`)
      facts.push(`${coverage.linked_days} 天是没裁决的流水争议的关联日（${items.join('；')}）`)
    }
    parts.push(`${row.account_label} ${PLATFORM_NAME[row.platform]}：${facts.join('，')}`)
  }
  let msg = `${heads.join('，')}：${parts.join('；')}。`
  if (itemLists > 0) msg += `另有 ${itemLists} 个「账号 × 平台」在这一期结束之后没有拿到过完整的作品列表。`
  if (unfinished > 0) msg += `这一期还有 ${unfinished} 天没到。`
  return msg
}

function calculate(state: PeriodState, now: UnixSeconds, confirm: boolean, seen?: PeriodConfirm): CalcResult {
  const keys = [...state.bank.keys()].toSorted((a, b) => byAccountPlatform(parseKey(a), parseKey(b)))
  if (keys.length === 0) throw new SampleRejection(400, 'no_bank_amount', '请先录入到账金额')
  const unfinished = unfinishedDays(state.period)
  // 这一期结没结束是单独的事实：要算的「账号 × 平台」下有没有在拉的作品都一样
  const notEnded = unfinished > 0
  const result: CalcResult = {
    rows: 0,
    distributable_fen: 0,
    company_fen: 0,
    by_member: [],
    incomplete: [],
    vanished: [],
    item_list_unverified: [],
    unfinished_days: 0,
  }
  const blocked: Blocked[] = []
  for (const key of keys) {
    const { account_id, platform } = parseKey(key)
    const label = accountLabel(account_id)
    // 作品列表只对已经结束的期查
    const listAt = ITEM_LIST_AT.get(key) ?? 0
    if (!notEnded && !itemListAfterEnd(state.period, listAt)) {
      result.item_list_unverified.push({ account_id, account_label: label, platform, complete_at: listAt } satisfies ItemListCheck)
    }
    const c = coverageOf(key, state.period)
    const row: RowCoverage = {
      account_id,
      account_label: label,
      platform,
      components: c.incomplete,
      missing_days: c.missing_days,
      first_missing: c.first_missing,
      disputed_days: c.disputed_days,
      linked_days: c.linked_days,
    }
    if (blocks(c)) blocked.push({ row, coverage: c })
    if (c.vanished > 0) {
      const first = c.gaps.filter((g) => !g.blocking).map((g) => (g.ranges[0] ?? '').slice(0, 10)).toSorted()[0] ?? ''
      result.vanished.push({ ...row, components: c.vanished, missing_days: c.vanished_missing_days, first_missing: first, disputed_days: 0, linked_days: 0 })
    }
  }
  if (confirm) {
    // 确认照算：带来的待确认内容要和此刻的一样（此刻没有要确认的时照常算）
    const current = confirmOf(state)
    if (!current.empty && !sameConfirm(seen, current)) {
      throw new SampleRejection(409, 'confirm_stale', '待确认的内容已有变化，没有计算', { confirm: current })
    }
  } else {
    if (blocked.length > 0) {
      throw new SampleRejection(409, 'flow_incomplete', flowIncompleteMessage(blocked, result.item_list_unverified.length, unfinished))
    }
    if (notEnded) throw new SampleRejection(409, 'period_not_ended', `这一期到 ${state.period.end_day} 结束，还有 ${unfinished} 天没到。`)
    if (result.item_list_unverified.length > 0) {
      const names = result.item_list_unverified.map((c) => `${c.account_label} ${PLATFORM_NAME[c.platform]}`)
      throw new SampleRejection(409, 'item_list_unverified', `这一期结束之后没有拿到过完整的作品列表：${names.join('、')}。`)
    }
  }
  result.incomplete = blocked.map((x) => x.row)
  if (notEnded) result.unfinished_days = unfinished
  const byMember = new Map<number, number>()
  const frozenRows = freezeRows(state, keys, now)
  for (const [i, key] of keys.entries()) {
    const frozen = frozenRows[i]
    if (!frozen) continue
    state.frozen.set(key, frozen)
    result.rows++
    result.distributable_fen += frozen.distributable_fen
    result.company_fen += frozen.company_fen
    for (const s of frozen.shares) byMember.set(s.member_id, (byMember.get(s.member_id) ?? 0) + s.fen)
  }
  result.by_member = [...byMember.entries()]
    .toSorted(([a], [b]) => a - b)
    .map(([id, fen]) => ({ member_id: id, member_name: memberName(id), earned_fen: fen }))
  return result
}

// ───────────────────────── 详情（ledger.Service.Detail + routes_periods.go）─────────────────────────

const ZERO_PROGRESS: PeriodProgress = {
  rows: 0,
  entered: 0,
  calculated: 0,
  unverified: 0,
  accounts: 0,
  accounts_entered: 0,
  calculated_at: 0,
}

/**
 * 进度（routes_periods.go 的 progressOf）：待核对的行算进 rows、单列个数，不算录入。
 */
function progressOf(accounts: readonly AccountRow[]): PeriodProgress {
  const progress = { ...ZERO_PROGRESS }
  const accountDone = new Map<number, boolean>()
  for (const r of accounts) {
    const entered = r.bank_amount_fen !== null
    if (!entered && r.total_diamonds <= 0 && !r.unverified) continue
    progress.rows++
    if (entered) progress.entered++
    if (r.unverified) progress.unverified++
    if (r.calculated) progress.calculated++
    progress.calculated_at = Math.max(progress.calculated_at, r.calculated_at)
    accountDone.set(r.account_id, (accountDone.get(r.account_id) ?? true) && entered)
  }
  progress.accounts = accountDone.size
  progress.accounts_entered = [...accountDone.values()].filter(Boolean).length
  return progress
}

/**
 * 结算期的状态（ledger.statusOf）：录了到账的看算没算，没录到账、这一期有流水的算缺到账。
 */
function statusOf(accounts: readonly AccountRow[]): PeriodStatus {
  let withBank = 0
  let uncalculated = 0
  let missingBank = 0
  for (const r of accounts) {
    if (r.bank_amount_fen !== null) {
      withBank++
      if (!r.calculated) uncalculated++
    } else if (r.total_diamonds > 0 || r.unverified) missingBank++
  }
  if (withBank === 0) return 'pending'
  return uncalculated > 0 || missingBank > 0 ? 'partial' : 'settled'
}

/** 连续失败这么多次才算「拉取失败」（pending.SyncFailuresToReport，与总览的待处理事项同一口径）。 */
const SYNC_FAILURES_TO_REPORT = 2

/**
 * 还在拉取的「组件 × 平台」：没跳过、作品列表里还在、上过架或者卖过、所在账号没停用（pending.PulledSold）。
 */
function pulled(componentId: number, platform: Platform): boolean {
  const component = COMPONENTS.find((c) => c.id === componentId)
  const listing = component?.platforms.find((p) => p.platform === platform)
  if (!component || !listing || listing.skip_sync || listing.missing_since !== null) return false
  if (platformNeverListed(componentId, listing)) return false
  return accountById(component.account_id)?.is_active ?? false
}

/** 这个「组件 × 平台」在 [from, to] 里没裁决的流水争议的天数。 */
const disputedDaysOf = (componentId: number, platform: Platform, from: Day, to: Day) => openDisputeDays(componentId, platform, from, to).length

/**
 * 这一期（看得到的那些行里）还在拉取的「组件 × 平台」的拉取情况（routes_periods.go 的 periodSync）：
 * 已拉全到的日期取各行「从第一天起连续拉全到」的最小值，有一行第一天就没拉全时是空字符串；
 * 连续失败够 SYNC_FAILURES_TO_REPORT 次的才算在失败（偶尔一次失败会自动重试）。
 */
export function periodSyncOf(records: readonly RecordRow[], period: Pick<Period, 'start_day' | 'end_day'>): PeriodSyncState {
  const out: PeriodSyncState = { last_success_at: 0, synced_to: '', failing: 0, incomplete: 0, missing_days: 0, disputed_days: 0, linked_days: 0 }
  const counted = new Set<string>()
  let uncovered = false
  let min: Day | null = null
  for (const r of records) {
    const key = listingKey(r)
    if (counted.has(key) || !pulled(r.component_id, r.platform)) continue
    counted.add(key)
    const st = syncStateOf(r.component_id, r.platform)
    out.last_success_at = Math.max(out.last_success_at, st?.last_success_at ?? 0)
    if ((st?.failures ?? 0) >= SYNC_FAILURES_TO_REPORT) out.failing++
    if (r.missing_days > 0) {
      out.incomplete++
      out.missing_days += r.missing_days
    }
    out.disputed_days += disputedDaysOf(r.component_id, r.platform, period.start_day, period.end_day)
    out.linked_days += openLinks({ accountId: r.account_id, platform: r.platform, from: period.start_day, to: period.end_day }).filter(
      (k) => k.component_id === r.component_id,
    ).length
    if (r.covered_through === '') uncovered = true
    else if (min === null || r.covered_through < min) min = r.covered_through
  }
  out.synced_to = uncovered || min === null ? '' : min
  return out
}

function buildDetail(state: PeriodState): PeriodDetail {
  const { period } = state
  const rowIndex = new Map<RowKey, AccountRow>()
  const ensureRow = (accountId: number, platform: Platform): AccountRow => {
    const key = keyOf(accountId, platform)
    const found = rowIndex.get(key)
    if (found) return found
    const row: AccountRow = {
      account_id: accountId,
      account_label: accountLabel(accountId),
      account_active: accountById(accountId)?.is_active ?? true,
      email_masked: accountById(accountId)?.email_masked ?? '',
      platform,
      total_diamonds: 0,
      registered_diamonds: 0,
      bank_amount_fen: state.bank.get(key)?.fen ?? null,
      distributable_fen: null,
      company_fen: null,
      calculated: false,
      calculated_at: 0,
      unverified: false,
      item_list_complete_at: 0,
      item_list_after_end: false,
      coverage: null,
      drift: null,
      // 网易的结算单、和它的对照由 api/endpoints 按看的人的权限补上（fixtures/estimate）
      statement: null,
      statements: [],
      bank_source: state.bank.get(key)?.source ?? null,
      bank_statement_id: state.bank.get(key)?.statement_id ?? null,
      statement_check: { state: 'none', reason: null, statement_id: null, amount_fen: null, count: 0 },
      tax_fen: null,
      cost_fen: null,
      after_tax_fen: null,
      net_fen: null,
      component_cost_fen: null,
      deductions: [],
      deductions_preview: false,
      unregistered_components: 0,
      shares_drift: null,
    }
    const frozen = state.frozen.get(key)
    if (frozen) {
      row.calculated = true
      row.calculated_at = frozen.calculated_at
      row.total_diamonds = frozen.total
      row.registered_diamonds = frozen.registered
      row.distributable_fen = frozen.distributable_fen
      row.company_fen = frozen.company_fen
    }
    rowIndex.set(key, row)
    return row
  }
  for (const key of new Set([...state.bank.keys(), ...state.frozen.keys()])) {
    const { account_id, platform } = parseKey(key)
    ensureRow(account_id, platform)
  }

  const all = listings()
  const records: RecordRow[] = []
  const unregistered = new Map<RowKey, Set<number>>()
  // 没设分成、不在明细里列的行：拉取情况照样算它们（同服务端，拉取情况不按列出的行算）
  const unlisted: RecordRow[] = []
  for (const l of all) {
    const key = keyOf(l.account_id, l.platform)
    // 设了跳过拉取的不查缺口；这一期没有流水的不列（routes_periods.go 的 records[].skip_sync）
    if (l.skip && isZero(liveTotals(l, period)) && !state.frozen.get(key)?.records.some((r) => r.component_id === l.component_id)) continue
    const cover = !checked(l) ? { missing: [], through: '' } : coverOf(l, period)
    const base = {
      component_id: l.component_id,
      account_id: l.account_id,
      account_label: accountLabel(l.account_id),
      platform: l.platform,
      item_id: l.item_id,
      name: l.name,
      skip_sync: l.skip,
      missing_days: cover.missing.length,
      covered_through: cover.through,
    }
    const frozen = state.frozen.get(key)?.records.find((r) => r.component_id === l.component_id)
    // 没设分成比例的组件不一行一行列出（钱留在公账，个数记在账号行上）
    const unregisteredIn = (row: AccountRow, totals: Totals) => {
      if (!isZero(totals)) unregistered.set(key, (unregistered.get(key) ?? new Set()).add(l.component_id))
      return row
    }
    if (frozen) {
      const row = ensureRow(l.account_id, l.platform)
      if (frozen.shares.length === 0) {
        unregisteredIn(row, frozen.totals)
        unlisted.push({ ...base, totals: frozen.totals, shares: [], earned_fen: null, frozen: true, live_net_diamonds: null, allotted_fen: null, component_cost_fen: null })
        continue
      }
      const live = row.calculated ? liveTotals(l, period).net_diamonds : null
      records.push({
        ...base,
        totals: frozen.totals,
        shares: frozen.shares,
        earned_fen: frozen.earned_fen,
        frozen: true,
        live_net_diamonds: live,
        allotted_fen: frozen.allotted_fen,
        component_cost_fen: frozen.component_cost_fen,
      })
      continue
    }
    const row = ensureRow(l.account_id, l.platform)
    // 所在账号已经算过、而这一行当时没有定格：当时它没有流水，不拿实时数字去改已经算好的结果
    if (row.calculated) continue
    const totals = liveTotals(l, period)
    const shares = sharesOn(l.component_id, period)
    row.total_diamonds += totals.net_diamonds
    if (shares.length > 0 && totals.net_diamonds > 0) row.registered_diamonds += totals.net_diamonds
    if (shares.length === 0) {
      unregisteredIn(row, totals)
      unlisted.push({ ...base, totals, shares, earned_fen: null, frozen: false, live_net_diamonds: null, allotted_fen: null, component_cost_fen: null })
      continue
    }
    records.push({ ...base, totals, shares, earned_fen: null, frozen: false, live_net_diamonds: null, allotted_fen: null, component_cost_fen: null })
  }

  const accounts = [...rowIndex.values()].toSorted(byAccountPlatform)
  const deductions = deductionsOf(state, accounts)
  let bankTotal = 0
  let companyTotal = 0
  for (const r of accounts) {
    const key = keyOf(r.account_id, r.platform)
    r.unregistered_components = unregistered.get(key)?.size ?? 0
    r.coverage = withUnregisteredGaps(coverageOf(key, period), state, key)
    if (r.calculated) r.drift = driftOf(state, key, all)
    r.item_list_complete_at = ITEM_LIST_AT.get(key) ?? 0
    r.item_list_after_end = itemListAfterEnd(period, r.item_list_complete_at)
    // 待核对：没录到账、这一期一钻都没有，又有拦计算的缺口、没裁决的争议或关联日（ledger.AccountRow.Unverified）
    r.unverified = r.bank_amount_fen === null && r.total_diamonds === 0 && blocks(r.coverage)
    fillDeductions(r, state, key, deductions.preview)
    // 合计只算录了到账的行（与 ledger.statusOf 一样）
    if (r.bank_amount_fen !== null) {
      bankTotal += r.bank_amount_fen
      if (r.calculated) companyTotal += r.company_fen ?? 0
    }
  }

  return {
    period,
    status: statusOf(accounts),
    progress: progressOf(accounts),
    sync: periodSyncOf([...records, ...unlisted], period),
    accounts,
    records,
    member_shares: memberSharesOf(state),
    bank_total_fen: bankTotal,
    company_fen: companyTotal,
    unfinished_days: unfinishedDays(period),
    confirm: confirmOf(state),
    deductions: deductions.view,
  }
}

// ───────────────────────── 扣除项（ledger 的 detailExtras）─────────────────────────

/** 这个组件在这一期算不算设了分成：算过的看定格的比例，没算的看结算日生效的。 */
function registeredIn(state: PeriodState, key: RowKey, componentId: number): boolean {
  const frozen = state.frozen.get(key)?.records.find((r) => r.component_id === componentId)
  if (frozen) return frozen.shares.length > 0
  return sharesOn(componentId, state.period).length > 0
}

/** 没设分成、流水不齐的组件照样列在缺口里，带 unregistered（拦计算）；另记个数。 */
function withUnregisteredGaps(c: Coverage, state: PeriodState, key: RowKey): Coverage {
  const gaps = c.gaps.map((g) => (registeredIn(state, key, g.component_id) ? g : { ...g, unregistered: true }))
  const blocking = new Set(gaps.filter((g) => g.unregistered && g.blocking).map((g) => g.component_id))
  return { ...c, gaps, unregistered_incomplete: blocking.size }
}

/** 几行上第 pos 项扣了多少的合计。 */
const sumAt = (amounts: readonly DeductionAmount[][], pos: number) => amounts.flat().reduce((t, a) => t + (a.position === pos ? a.amount_fen : 0), 0)

/** 范围是组件的扣除项的组件名（网易没给名字时为空字符串）。 */
const componentNameOf = (id: number | null) => (id === null ? null : (COMPONENTS.find((c) => c.id === id)?.name ?? ''))

type DeductionsState = {
  view: PeriodDetail['deductions']
  /** 没算过、录了到账的行的预览（算不下去时为空）。 */
  preview: Map<RowKey, SettledRow>
}

/**
 * 期一级的扣除项：版本、各项（带 applied：这一项这次有没有落到参与计算的行上）、算后改过没有、按现在的扣除项算不算得下去；
 * 顺便算出没算过、录了到账的行的预览。
 */
function deductionsOf(state: PeriodState, accounts: readonly AccountRow[]): DeductionsState {
  const { items, revision } = state.deductions
  const keys = accounts.filter((a) => a.bank_amount_fen !== null).map((a) => keyOf(a.account_id, a.platform))
  const preview = new Map<RowKey, SettledRow>()
  let error: { code: string; detail: string; index: number } | null = null
  if (items.length > 0) {
    const rows = keys.map((key) => liveRow(state, key))
    try {
      settleState(state, rows).forEach((s, i) => {
        const key = keys[i]
        if (key) preview.set(key, s)
      })
    } catch (e) {
      if (!(e instanceof SettleError)) throw e
      error = { code: e.info.code, detail: settleErrorDetail(e.info, accountLabel, componentLabel), index: e.info.position }
    }
  }
  const participates = (d: SampleDeduction) => {
    if (d.component_id !== null) return keys.some((key) => liveRow(state, key).live.some((x) => x.l.component_id === d.component_id && x.shares.length > 0 && x.totals.net_diamonds > 0))
    if (d.account_id !== null) return keys.includes(keyOf(d.account_id, d.platform ?? 'pe'))
    return keys.length > 0
  }
  const changed = [...state.frozen.values()].some((f) => f.revision !== revision)
  // 全期扣了多少：有算过的行、算后没改过时是定格的合计，别的是预览的合计；没落到行上、算不下去时为 null
  const frozenRows = [...state.frozen.values()]
  const amountOf = (pos: number, applied: boolean): number | null => {
    if (!applied || error) return null
    if (frozenRows.length > 0 && !changed) return sumAt(frozenRows.map((f) => f.amounts), pos)
    return sumAt([...preview.values()].map((s) => s.amounts), pos)
  }
  return {
    view: {
      revision,
      items: items.map((d, pos) => {
        const applied = participates(d)
        return { ...d, component_name: componentNameOf(d.component_id), applied, amount_fen: amountOf(pos, applied) }
      }),
      changed_after_calculation: changed,
      frozen: hasFrozenDeductions(state),
      error,
    },
    preview,
  }
}

/** 一行上各项扣了多少（组件成本合成一项，按先后）。 */
function rowDeductions(amounts: readonly DeductionAmount[], items: readonly SampleDeduction[]): AccountRow['deductions'] {
  const sums = new Map<number, number>()
  for (const a of amounts) sums.set(a.position, (sums.get(a.position) ?? 0) + a.amount_fen)
  return [...sums.entries()]
    .toSorted(([a], [b]) => a - b)
    .flatMap(([pos, fen]) => {
      const d = items[pos]
      return d ? [{ ...d, component_name: componentNameOf(d.component_id), amount_fen: fen }] : []
    })
}

/** 一行的税费、共有成本、组件成本：算过的是定格的，没算的、录了到账的是预览的，别的为 null。 */
function fillDeductions(r: AccountRow, state: PeriodState, key: RowKey, preview: ReadonlyMap<RowKey, SettledRow>): void {
  const frozen = state.frozen.get(key)
  const set = (tax: number, cost: number, component: number) => {
    r.tax_fen = tax
    r.cost_fen = cost
    r.component_cost_fen = component
    if (r.bank_amount_fen !== null) {
      r.after_tax_fen = r.bank_amount_fen - tax
      r.net_fen = r.after_tax_fen - cost
    }
  }
  if (r.calculated && frozen) {
    set(frozen.tax_fen, frozen.cost_fen, frozen.component_cost_fen)
    r.deductions = rowDeductions(frozen.amounts, frozen.items)
    r.shares_drift = sharesDriftOf(state, frozen)
    return
  }
  if (r.calculated || r.bank_amount_fen === null) return
  r.deductions_preview = true
  if (state.deductions.items.length === 0) {
    set(0, 0, 0)
    return
  }
  const s = preview.get(key)
  if (!s) return
  set(s.tax_fen, s.cost_fen, s.component_cost_fen)
  r.deductions = rowDeductions(s.amounts, state.deductions.items)
}

/** 算过之后分成设置变了的组件（ledger.sharesDrift）：只看定格了、净钻石大于 0 的。 */
function sharesDriftOf(state: PeriodState, frozen: Frozen): AccountRow['shares_drift'] {
  const changed = new Set<number>()
  for (const r of frozen.records) {
    if (r.totals.net_diamonds <= 0) continue
    const then = new Map(r.shares.map((s) => [s.member_id, s.ratio_bps]))
    const now = new Map(sharesOn(r.component_id, state.period).map((s) => [s.member_id, s.ratio_bps]))
    if (then.size !== now.size || [...then].some(([m, bps]) => now.get(m) !== bps)) changed.add(r.component_id)
  }
  if (changed.size === 0) return null
  const ids = [...changed].toSorted((a, b) => a - b)
  return { components: ids.length, component_ids: ids }
}

/** 已经计算的「账号 × 平台」现在的流水和定格的比较（ledger.driftOf）。 */
function driftOf(state: PeriodState, key: RowKey, all: readonly Listing[]): Drift {
  const { account_id, platform } = parseKey(key)
  const frozen = state.frozen.get(key)
  const drift: Drift = { live_total_diamonds: 0, diff_diamonds: 0, components: 0 }
  for (const l of all) {
    if (l.account_id !== account_id || l.platform !== platform) continue
    const now = liveTotals(l, state.period)
    drift.live_total_diamonds += now.net_diamonds
    const then = frozen?.records.find((r) => r.component_id === l.component_id)?.totals ?? ZERO_TOTALS
    if (!sameTotals(now, then)) drift.components++
  }
  drift.diff_diamonds = drift.live_total_diamonds - (frozen?.total ?? 0)
  return drift
}

/**
 * 各成员的应得：定格下来的每一笔，按成员汇总，明细按账号、平台、组件排（没有组件的排在后面）。
 * 已付、未付在这里是 null（打款在 fixtures/payments，它反过来要读这里，这里不能去读它）：由 api/endpoints 按打款分摊
 * （payoutsOf）、只给看得到那位成员打款或账目的人补上，与服务端一样。
 */
function memberSharesOf(state: PeriodState): MemberShare[] {
  const byMember = new Map<number, MemberShareItem[]>()
  for (const [key, frozen] of state.frozen) {
    const { account_id, platform } = parseKey(key)
    for (const s of frozen.shares) {
      const component = s.component_id === null ? undefined : COMPONENTS.find((c) => c.id === s.component_id)
      const items = byMember.get(s.member_id) ?? []
      items.push({
        component_id: s.component_id,
        name: component?.name ?? '',
        item_id: component?.platforms.find((p) => p.platform === platform)?.item_id ?? '',
        account_id,
        account_label: accountLabel(account_id),
        platform,
        ratio_bps: s.bps,
        earned_fen: s.fen,
      })
      byMember.set(s.member_id, items)
    }
  }
  return [...byMember.entries()]
    .toSorted(([a], [b]) => a - b)
    .map(([memberId, items]) => {
      const earned = items.reduce((a, i) => a + i.earned_fen, 0)
      return {
        member_id: memberId,
        member_name: memberName(memberId),
        earned_fen: earned,
        paid_fen: null,
        unpaid_fen: null,
        items: items.toSorted(
          (a, b) =>
            byAccountPlatform({ account_id: a.account_id ?? 0, platform: a.platform }, { account_id: b.account_id ?? 0, platform: b.platform }) ||
            Number(a.component_id === null) - Number(b.component_id === null) ||
            (a.component_id ?? 0) - (b.component_id ?? 0),
        ),
      }
    })
}

// ───────────────────────── 初始状态 ─────────────────────────

/** 示例里录入到账、计算分成的人（稿 B「本期记录」里的财务）。 */
const FINANCE = '成员乙（财务）'

const at = (day: string, hour: number, minute: number) => startOfDay(day) + hour * 3600 + minute * 60

function newState(id: number, ym: YearMonth, createdAt: UnixSeconds, actor: string): PeriodState {
  const { start, end } = periodRange(ym)
  const state: PeriodState = {
    period: {
      id,
      year: ym.year,
      month: ym.month,
      start_day: start,
      end_day: end,
      settlement_day: settlementDay(ym.year, ym.month),
      notes: '',
      created_at: createdAt,
    },
    bank: new Map(),
    frozen: new Map(),
    deductions: { revision: 0, items: [] },
    events: [],
  }
  addEvent(state, { kind: 'created', at: createdAt, actor })
  return state
}

const tax = (name: string, bps: number): SampleDeduction => ({ name, stage: 'tax', kind: 'percent', value: bps, account_id: null, platform: null, component_id: null })
const cost = (name: string, fen: number, scope: Partial<Pick<SampleDeduction, 'account_id' | 'platform' | 'component_id'>> = {}): SampleDeduction => ({
  name,
  stage: 'cost',
  kind: 'fixed',
  value: fen,
  account_id: scope.account_id ?? null,
  platform: scope.platform ?? null,
  component_id: scope.component_id ?? null,
})

/** 每个「账号 × 平台」的全部净钻石（录示例到账金额用：网易按实际的流水打款）。 */
function liveRowTotals(period: Period): Map<RowKey, number> {
  const out = new Map<RowKey, number>()
  for (const l of listings()) {
    const key = keyOf(l.account_id, l.platform)
    out.set(key, (out.get(key) ?? 0) + liveTotals(l, period).net_diamonds)
  }
  return out
}

function seedBank(state: PeriodState, accountIds: readonly number[], setAt: UnixSeconds, logged = true): void {
  for (const [key, total] of liveRowTotals(state.period)) {
    const { account_id, platform } = parseKey(key)
    if (total <= 0 || !accountIds.includes(account_id)) continue
    const fen = divRound(total * 33, 100)
    state.bank.set(key, { fen, set_at: setAt, source: 'manual', statement_id: null })
    if (!logged) continue
    addEvent(state, {
      kind: 'bank_set',
      at: setAt,
      actor: FINANCE,
      account_id,
      account_label: accountLabel(account_id),
      platform,
      amount_fen: fen,
    })
  }
}

/** 按录了的到账计算并定格（同 ledger.CalculateWith）。 */
function seedCalculation(state: PeriodState, calculatedAt: UnixSeconds, options: CalcOptions = {}, logged = true): void {
  let rows = 0
  let distributable = 0
  let company = 0
  const keys = [...state.bank.keys()].toSorted((a, b) => byAccountPlatform(parseKey(a), parseKey(b)))
  const frozenRows = freezeRows(state, keys, calculatedAt, options)
  for (const [i, key] of keys.entries()) {
    const frozen = frozenRows[i]
    if (!frozen) continue
    state.frozen.set(key, frozen)
    rows++
    distributable += frozen.distributable_fen
    company += frozen.company_fen
  }
  if (!logged || rows === 0) return
  addEvent(state, { kind: 'calculated', at: calculatedAt, actor: FINANCE, rows, distributable_fen: distributable, company_fen: company })
}

const MONTHS: readonly YearMonth[] = [
  { year: 2026, month: 9 },
  { year: 2026, month: 10 },
  { year: 2026, month: 11 },
  { year: 2026, month: 12 },
]

const ALL_ACCOUNTS = ACCOUNTS.map((a) => a.id)

/** 2026-10 计算时方块家具最后 3 天还没拉全（确认后照算的），之后补上了。 */
const OCT_MISSING_AT_CALC = new Map<string, ReadonlySet<Day>>([['5:pe', new Set(['2026-10-20', '2026-10-21', '2026-10-22'])]])

/** 本期记录里的一次拉取（kind: synced）：没给的字段是「什么都没有」，没拉的个数照服务端按 total − 成功 − 失败算。 */
function syncedBody(fields: Partial<Omit<PeriodSyncedEvent, 'kind' | 'skipped'>>): PeriodSyncedEvent {
  const body: Omit<PeriodSyncedEvent, 'kind' | 'skipped'> = {
    components: 0,
    failed: 0,
    total: 0,
    unavailable: [],
    errors: [],
    aborted: false,
    error: '',
    ...fields,
  }
  return { kind: 'synced', ...body, skipped: Math.max(0, body.total - body.components - body.failed) }
}

/** 网易账号没有凭据时拉不了的原因（与 fixtures/sync 的示例任务一样）。 */
const NOT_LOGGED_IN = '网易账号未登录'

const states: PeriodState[] = MONTHS.map((ym, index) => {
  const state = newState(index + 1, ym, startOfDay(periodRange(ym).start) + 10 * 3600, '管理员')
  const end = state.period.end_day
  const setAt = at(addDays(end, 15), 20, 30)
  if (index === 0) {
    // 录入、计算的记录不在本期记录里；建平台那天、还没接入网易账号时点过一次「重新拉取这一期」：没有要拉的
    seedBank(state, ALL_ACCOUNTS, setAt, false)
    seedCalculation(state, setAt + 600, {}, false)
    addEvent(state, { at: state.period.created_at + 5 * 60, actor: '管理员', ...syncedBody({}) })
  } else if (index === 1) {
    // 账号 1 两个平台先录入、算好，账号 2、3 后来录入、计算
    seedBank(state, [1], setAt - 86_400, false)
    seedCalculation(state, setAt - 86_400 + 600, {}, false)
    seedBank(state, [2, 3], setAt)
    // 账号 2 · PC 网易出了一张 0 元的结算单（编号 15）：期已存在，按结算单填了 0
    state.bank.set(keyOf(2, 'pc'), { fen: 0, set_at: setAt, source: 'statement', statement_id: 15 })
    seedCalculation(state, setAt + 600, { missingAtCalc: OCT_MISSING_AT_CALC })
    // 算完之后田园厨房的比例往回改过（成员乙 70% → 60%）：账号 2 · PE「分成已变」
    driftShares(state, keyOf(2, 'pe'), 2, [
      [2, 7000],
      [4, 3000],
    ])
    // 算完之后改过扣除项（版本 2）：「服务器」指向这一期没有的账号 3 · PC（没落到行上，未生效）；「宣传」超过星辉矿业分到的（算不下去）
    state.deductions = {
      revision: 2,
      items: [tax('增值税', 600), cost('服务器', 12_000, { account_id: 3, platform: 'pc' }), cost('宣传', 500_000, { component_id: 4 })],
    }
    // 改过备注的人的账号后来删掉了（actor 是当时的用户名，actor_deleted）
    addEvent(state, { kind: 'notes_updated', at: at('2026-11-07', 15, 10), actor: 'ren', actor_deleted: true })
    // 算完后重新拉取过两次：第一次服务重启、被中止了（已拉的算数），接着再拉一次又出错了
    addEvent(state, { at: at('2026-11-08', 9, 30), actor: '管理员', ...syncedBody({ total: 9, components: 4, aborted: true }) })
    addEvent(state, { at: at('2026-11-08', 9, 42), actor: '管理员', ...syncedBody({ total: 9, error: '服务器内部错误' }) })
  } else if (index === 2) {
    // 录入之前重新拉取过一次：账号 3 没有凭据，它下面的 3 个没拉（方块家具最后两天的缺口就是这么留下的）
    addEvent(state, {
      at: at('2026-12-06', 20, 40),
      actor: '管理员',
      ...syncedBody({
        total: 9,
        components: 6,
        unavailable: [{ account_id: 3, account_label: accountLabel(3), reason: NOT_LOGGED_IN, skipped: 3 }],
        errors: [NOT_LOGGED_IN],
      }),
    })
    // 稿 B 的「本期记录」：12-06 20:58 录入账号 1（PE、PC），21:04 录入账号 2，21:06 计算；账号 3 待录入
    seedBank(state, [1], at('2026-12-06', 20, 58))
    seedBank(state, [2], at('2026-12-06', 21, 4))
    seedCalculation(state, at('2026-12-06', 21, 6))
    // 算完之后设了扣除项（版本 1）：「算后改过」，重新计算才用上
    state.deductions = { revision: 1, items: [tax('增值税', 600), cost('广告费', 30_000), cost('宣传', 20_000, { component_id: 1 })] }
  } else if (index === 3) {
    // 新建时照抄了上一期按比例的税费
    state.deductions = { revision: 0, items: [tax('增值税', 600)] }
  }
  return state
})

/** 示例：算完之后某个组件的比例改过——定格的是改之前的比例（只改比例的写法，应得不动）。 */
function driftShares(state: PeriodState, key: RowKey, componentId: number, ratios: readonly (readonly [member: number, bps: number])[]): void {
  const frozen = state.frozen.get(key)
  const record = frozen?.records.find((r) => r.component_id === componentId)
  if (!frozen || !record) return
  record.shares = ratios.map(([member, bps]) => ({ member_id: member, member_name: memberName(member), ratio_bps: bps }))
  for (const s of frozen.shares) {
    if (s.component_id !== componentId) continue
    s.bps = ratios.find(([member]) => member === s.member_id)?.[1] ?? s.bps
  }
}

const periods: Period[] = states.map((s) => s.period)
const details: PeriodDetail[] = states.map(buildDetail)

/** 全部结算期，旧的在前（新建的追加在后面）。 */
export const PERIODS: readonly Period[] = periods

/** 各结算期的详情（全部数据，不分权限），与 PERIODS 一一对应；读的时候和写操作之后就地更新。 */
export const PERIOD_DETAILS: readonly PeriodDetail[] = details

function refresh(state: PeriodState): PeriodDetail {
  const index = states.indexOf(state)
  periods[index] = state.period
  const detail = buildDetail(state)
  details[index] = detail
  return detail
}

function stateOf(id: number): PeriodState | undefined {
  return states.find((s) => s.period.id === id)
}

function existing(id: number): PeriodState {
  const state = stateOf(id)
  if (!state) throw new SampleRejection(404, 'not_found', '结算期不存在')
  return state
}

// ───────────────────────── 给 src/api/endpoints/periods.ts 用的 ─────────────────────────

/** 全部结算期的详情，按现在的流水、比例、拉取状态重新拼（组件页改了比例、拉取补上了缺口，这里马上看得到）。 */
export function freshPeriodDetails(): readonly PeriodDetail[] {
  for (const state of states) refresh(state)
  return details
}

export function periodDetailById(id: number): PeriodDetail | undefined {
  const state = stateOf(id)
  return state ? refresh(state) : undefined
}

export function periodByMonth(year: number, month: number): Period | undefined {
  return periods.find((p) => p.year === year && p.month === month)
}

/**
 * 与这个结算期有关的记录，新的在前；结算期不存在时为 undefined。
 * 「自动拉取完成」只在这一期的流水都拉全了、而且今天的回补（最近 35 天）覆盖到这一期时列出（routes_periods.go 的 latestAutoSync）：
 * 这一轮失败的写上各自的出错说明；定时拉取不记不可用的账号。
 */
export function periodEvents(id: number): PeriodEvent[] | undefined {
  const state = stateOf(id)
  if (!state) return undefined
  const detail = refresh(state)
  const events = [...state.events]
  const complete = detail.accounts.every((a) => a.coverage !== null && !blocks(a.coverage))
  if (complete && state.period.end_day >= addDays(TODAY, -34) && state.period.start_day <= TODAY) {
    const counted = detail.records.filter((r) => pulled(r.component_id, r.platform))
    const failing = counted.flatMap((r) => {
      const st = syncStateOf(r.component_id, r.platform)
      return st && st.failures > 0 ? [st] : []
    })
    const errors = [...new Set(failing.map((st) => st.last_error).filter((e) => e !== ''))]
    events.push({
      id: -1,
      at: NOW,
      actor: null,
      actor_deleted: false,
      ...syncedBody({ total: counted.length, components: counted.length - failing.length, failed: failing.length, errors }),
    })
  }
  // 与服务端相同：新的在前，同一时刻的按编号倒序
  return events.toSorted((a, b) => b.at - a.at || b.id - a.id)
}

/** 新建结算期（调用方先确认这个月份还没有）。 */
export function createPeriod(ym: YearMonth, now: UnixSeconds, actor: string): Period {
  const id = Math.max(0, ...periods.map((p) => p.id)) + 1
  const state = newState(id, ym, now, actor)
  // 照抄最近的上一期按比例的税费、共有成本（固定金额、组件成本不抄）
  const before = states
    .filter((s) => s.period.year * 12 + s.period.month < ym.year * 12 + ym.month)
    .toSorted((a, b) => b.period.year * 12 + b.period.month - (a.period.year * 12 + a.period.month))[0]
  if (before) state.deductions = { revision: 0, items: before.deductions.items.filter((d) => d.kind === 'percent' && d.component_id === null) }
  states.push(state)
  periods.push(state.period)
  details.push(buildDetail(state))
  return state.period
}

/**
 * 录入、修改或清除（fen 为 null）到账金额（ledger.SetBankAmount）：金额没变什么都不做；已计算的改成另一个金额，在定格的数据上
 * 重新分配（一直是已计算）；清除时这一行的计算一并作废。
 */
export function setBankAmount(
  periodId: number,
  accountId: number,
  platform: Platform,
  fen: number | null,
  now: UnixSeconds,
  actor: string,
  from: { statement_id: number } | null = null,
): void {
  const state = existing(periodId)
  if (!accountById(accountId)) throw new SampleRejection(404, 'not_found', '网易账号不存在')
  const key = keyOf(accountId, platform)
  const before = state.bank.get(key)
  const previous = before?.fen ?? null
  const source = from ? 'statement' : 'manual'
  if (previous === fen) {
    // 金额没变：手动录的什么都不做；改回结算单的只换来源
    if (fen !== null && before && from && (before.source !== 'statement' || before.statement_id !== from.statement_id)) {
      state.bank.set(key, { ...before, source, statement_id: from.statement_id, set_at: now })
      refresh(state)
    }
    return
  }
  const frozen = state.frozen.get(key)
  // 定格了扣除的期：改、清的这一行本身算过时，这一期算过的行都作废（扣除按全期的占比摊，单改一行对不上）；
  // 给没算过的行录到账不影响别的行
  const wholePeriod = hasFrozenDeductions(state) && frozen !== undefined
  if (wholePeriod) {
    state.frozen.clear()
  }
  if (fen === null) {
    state.bank.delete(key)
    state.frozen.delete(key)
  } else {
    state.bank.set(key, { fen, set_at: now, source, statement_id: from?.statement_id ?? null })
    if (frozen && !wholePeriod) redistribute(frozen, fen)
  }
  addEvent(state, { kind: 'bank_set', at: now, actor, account_id: accountId, account_label: accountLabel(accountId), platform, amount_fen: fen })
  refresh(state)
}

/** 计算分成并定格（ledger.CalculateWith）；拒绝时抛 SampleRejection。 */
export function calculatePeriod(periodId: number, confirm: boolean, now: UnixSeconds, actor: string, seen?: PeriodConfirm): CalcResult {
  const state = existing(periodId)
  const result = calculate(state, now, confirm, seen)
  addEvent(state, {
    kind: 'calculated',
    at: now,
    actor,
    rows: result.rows,
    distributable_fen: result.distributable_fen,
    company_fen: result.company_fen,
  })
  refresh(state)
  return result
}

export function setPeriodNotes(periodId: number, notes: string, now: UnixSeconds, actor: string): Period {
  const state = existing(periodId)
  state.period = { ...state.period, notes }
  addEvent(state, { kind: 'notes_updated', at: now, actor })
  refresh(state)
  return state.period
}

/** 结束超过这么多天的结算期，重新拉取要确认（routes_sync.go 的 oldPeriodDays）。 */
const OLD_PERIOD_DAYS = 60

/**
 * 重新拉取这一期之前的检查（routes_sync.go 的 startPeriodSync）：还没开始 400；结束超过 60 天、没确认 409
 * （说明是给人看的，界面原样显示，文字同 errOldPeriodConfirm）。通过时返回要拉的日期范围（还没过完的只拉到今天）。
 */
export function periodSyncRange(periodId: number, confirmOld: boolean): { from: Day; to: Day; label: string } {
  const { period } = existing(periodId)
  if (period.start_day > TODAY) throw new SampleRejection(400, 'period_not_started', '这一期还没开始，没有流水可拉')
  const days = daysBetween(period.end_day, TODAY)
  if (days > OLD_PERIOD_DAYS && !confirmOld) {
    throw new SampleRejection(
      409,
      'old_period_confirm',
      `这一期 ${period.end_day} 结束，已经过去 ${days} 天。网易给的某一天订单比库里少时，保留库里的值，记成流水争议。`,
    )
  }
  const label = `${period.year}-${String(period.month).padStart(2, '0')}`
  return { from: period.start_day, to: period.end_day < TODAY ? period.end_day : TODAY, label }
}

/**
 * 示例的「补拉已消失的平台」拉完了：这个组件已经消失的平台在 [from, to] 里没拉全的日子补上（示例的流水数字不变）。
 * 调用方已经按每个平台消失的那一天截好了 to。
 */
export function fillVanishedGaps(componentId: number, platform: Platform, from: Day, to: Day): void {
  const gaps = GAPS.get(`${componentId}:${platform}`)
  for (const day of gaps ?? []) if (day >= from && day <= to) gaps?.delete(day)
  freshPeriodDetails()
}

/**
 * 示例的「重新拉取这一期」拉完了。result 是这个任务的结果摘要（fixtures/sync 的 startSampleJob 算的）：本期记录里记的那一条
 * 和它一样（服务端两处取自同一次拉取）——成功、失败、没拉的个数，哪个账号不可用、为什么。拉成了的（会话正常、没在连续失败的）
 * 把这段日期里没拉全的日子补上（示例的流水数字不变）；不可用的账号拉不到。
 */
export function finishPeriodSync(periodId: number, from: Day, to: Day, actor: string, finishedAt: UnixSeconds, result: SyncJobResult): void {
  const state = stateOf(periodId)
  if (!state) return
  if (!result.error && !result.aborted) {
    for (const l of listings()) {
      if (l.vanished) continue
      const account = accountById(l.account_id)
      if (!account?.is_active || account.session_state !== 'ok') continue
      if ((syncStateOf(l.component_id, l.platform)?.failures ?? 0) > 0) continue
      const gaps = GAPS.get(listingKey(l))
      for (const day of gaps ?? []) if (day >= from && day <= to) gaps?.delete(day)
    }
  }
  addEvent(state, {
    at: finishedAt,
    actor,
    ...syncedBody({
      total: result.total,
      components: result.succeeded,
      failed: result.failed,
      unavailable: result.unavailable.map((u) => ({ ...u })),
      errors: [...result.errors],
      aborted: result.aborted,
      error: result.error,
    }),
  })
  freshPeriodDetails()
}

// ───────────────────────── 扣除项（ledger.SetDeductions、DeductionsFor）─────────────────────────

const MAX_DEDUCTIONS = 40
const MAX_DEDUCTION_NAME = 30
const MAX_FEN = 100_000_000_000

/** 同服务端：控制字符、格式字符（零宽、方向控制）不能进名称。 */
function invisibleChar(ch: string): boolean {
  const c = ch.codePointAt(0) ?? 0
  return c < 0x20 || (c >= 0x7f && c <= 0x9f) || (c >= 0x200b && c <= 0x200f) || (c >= 0x2028 && c <= 0x202e) || (c >= 0x2060 && c <= 0x2064) || c === 0xfeff
}

/** 检查并整理要存的扣除项（ledger.normalizeDeductions + 账号、组件的检查）：错误都是 400，文案同服务端。 */
function normalizeDeductions(state: PeriodState, items: readonly SampleDeduction[]): SampleDeduction[] {
  if (items.length > MAX_DEDUCTIONS) throw new SampleRejection(400, 'too_many_deductions', `一期最多 ${MAX_DEDUCTIONS} 项扣除`)
  const seen = new Set<string>()
  return items.map((raw, i) => {
    // 错误体带 index：出错的是第几项（重名的指向后出现的那一项）
    const where = { index: i }
    const d = { ...raw, name: raw.name.trim() }
    const n = [...d.name].length
    if (n === 0 || n > MAX_DEDUCTION_NAME || [...d.name].some(invisibleChar)) {
      throw new SampleRejection(400, 'bad_deduction_name', `第 ${i + 1} 项的名称应是 1–${MAX_DEDUCTION_NAME} 个字`, where)
    }
    if (d.stage !== 'tax' && d.stage !== 'cost') throw new SampleRejection(400, 'bad_deduction_stage', `扣除项「${d.name}」的阶段只能是 tax（税费）或 cost（共有成本）`, where)
    const dup = `${d.stage}\u0000${d.name}`
    if (seen.has(dup)) throw new SampleRejection(400, 'duplicate_deduction_name', `扣除项「${d.name}」重名`, where)
    seen.add(dup)
    if (d.kind === 'percent') {
      if (!Number.isInteger(d.value) || d.value < 0 || d.value > 10_000) throw new SampleRejection(400, 'bad_deduction_value', `扣除项「${d.name}」的比例应在 0–100% 之间`, where)
    } else if (d.kind === 'fixed') {
      if (!Number.isSafeInteger(d.value) || d.value <= 0 || d.value >= MAX_FEN) throw new SampleRejection(400, 'bad_deduction_value', `扣除项「${d.name}」的金额应大于 0、小于 10 亿元`, where)
    } else {
      throw new SampleRejection(400, 'bad_deduction_kind', `扣除项「${d.name}」的种类只能是 percent 或 fixed`, where)
    }
    const scopeError = () => new SampleRejection(400, 'bad_deduction_scope', `扣除项「${d.name}」的范围应是全部、一个网易账号和平台（pe / pc），或者（只有共有成本）一个组件`, where)
    const all = d.account_id === null && d.platform === null && d.component_id === null
    const row = d.account_id !== null && (d.platform === 'pe' || d.platform === 'pc') && d.component_id === null
    const component = d.component_id !== null && d.account_id === null && d.platform === null && d.stage === 'cost'
    if (!all && !row && !component) throw scopeError()
    if (row && !accountById(d.account_id ?? 0)) throw scopeError()
    if (component) {
      if (!COMPONENTS.some((c) => c.id === d.component_id)) throw scopeError()
      if (!shareSetOn(d.component_id ?? 0, state.period.end_day)) {
        throw new SampleRejection(400, 'component_not_registered', `扣除项「${d.name}」的组件在这一期的结算日（${state.period.end_day}）没有生效的分成比例`, where)
      }
    }
    return d
  })
}

const sameDeductions = (a: readonly SampleDeduction[], b: readonly SampleDeduction[]) =>
  a.length === b.length &&
  a.every((x, i) => {
    const y = b[i]
    return !!y && x.name === y.name && x.stage === y.stage && x.kind === y.kind && x.value === y.value && x.account_id === y.account_id && x.platform === y.platform && x.component_id === y.component_id
  })

/**
 * 整表替换一期的扣除项（PUT /api/periods/{id}/deductions）：版本不对 409 deductions_stale；和现在一样什么都不做；改了版本加一，
 * 已经算过的行不受影响（详情里标「算后改过」）。返回改后的扣除项。
 */
export function setPeriodDeductions(periodId: number, revision: number, items: readonly SampleDeduction[]): NonNullable<PeriodDetail['deductions']> {
  const state = existing(periodId)
  if (revision !== state.deductions.revision) {
    throw new SampleRejection(409, 'deductions_stale', `扣除项已被改过（现在的版本是 ${state.deductions.revision}）`)
  }
  const norm = normalizeDeductions(state, items)
  if (!sameDeductions(norm, state.deductions.items)) state.deductions = { revision: state.deductions.revision + 1, items: norm }
  const view = refresh(state).deductions
  if (!view) throw new Error('扣除项缺失')
  return view
}

/**
 * 年月那一期的扣除项（ledger.DeductionsFor，预估用）：这一期建了就是它的；没建时是它建出来会照抄的那一份（最近的上一期按比例的
 * 税费、共有成本）。from 是来自哪一期，都没有时为空字符串。
 */
export function deductionsFor(ym: YearMonth): { items: SampleDeduction[]; from: string; exists: boolean } {
  const before = states
    .filter((s) => s.period.year * 12 + s.period.month <= ym.year * 12 + ym.month)
    .toSorted((a, b) => b.period.year * 12 + b.period.month - (a.period.year * 12 + a.period.month))[0]
  if (!before) return { items: [], from: '', exists: false }
  const from = `${before.period.year}-${String(before.period.month).padStart(2, '0')}`
  const exists = before.period.year === ym.year && before.period.month === ym.month
  if (exists) return { items: [...before.deductions.items], from, exists }
  return { items: before.deductions.items.filter((d) => d.kind === 'percent' && d.component_id === null), from, exists }
}

/** 这一期算过的行里有没有定格了扣除的（改任何一行的到账，整期都要重新计算）。 */
export function periodHasFrozenDeductions(periodId: number): boolean {
  const state = stateOf(periodId)
  return state ? hasFrozenDeductions(state) : false
}
