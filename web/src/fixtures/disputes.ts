import type { Day, Platform, UnixSeconds } from '@/types/common'
import type { DisputeResolution, FlowDispute, MovedDay, Totals } from '@/types/flow'
import type { DisputeDay } from '@/types/periods'

import { addDays, periodOfDay, startOfDay } from '../lib/bjtime.ts'
import { COMPONENTS } from './components.ts'
import { flowRowOn, replaceFlowDay } from './flow.ts'
import { NOW, TODAY } from './now.ts'

/*
 * 流水争议（flow_disputes）的示例数据：重拉 2026-11 结算期时网易给的几天比库里少，库里的值保留、那几天只算争议（不算缺失），等人裁决
 * （internal/flow/disputes.go）。只在开发服务器的示例身份下用；裁决会改这里和 fixtures/flow 的流水（刷新页面复原）。
 *
 * - 齿轮工坊手机版 11-14、11-15：同一次拉取（整组），订单各少 3 单——这 6 单在同一次拉取里记到了 12-01（关联日，在 2026-12 期）；
 * - 像素画框 11-03：订单少 1 单，候选值变过一次（版本 2）；示例里第一次裁决它时候选值又变一次（版本 3），回答 dispute_changed；
 * - 迷你农场 10-23（那次拉取的第一天）：开头一段变成零单；
 * - 像素旗帜电脑版 11-21：相邻日不可信（untrusted，单独一批）——那一段里相邻日的上游值被否过（保留了库里的），这一天库里没有、
 *   上游给了 2 单没被采信，只能采用上游的；采用之后这一天算拉全。
 * 都在已经算过的账号下：没裁决之前重新计算要确认；采用上游的之后，那几行的实时流水就和定格的不一样了。
 * 保留库里的之前，争议所在的「组件 × 平台」要在候选值那一次之后拉到过今天（flow.notPulledToday）：示例里齿轮工坊手机版那一批
 * 是今天早些时候拉出来的、那次没拉到今天，第一次保留回 keep_needs_pull；立即拉取齿轮工坊之后再保留就成。
 * 关联日（同一个「组件 × 平台」在被争议的日子上一次核对无误之后订单变多过的日子）带变多之前和此刻的值。
 */

type DisputeRecord = Omit<FlowDispute, 'component_name' | 'item_id' | 'account_label' | 'linked_days'>

const ZERO: Totals = { order_count: 0, refund_count: 0, gross_diamonds: 0, refund_diamonds: 0, net_diamonds: 0 }

/** 少了 orders 单（按 price 钻一单，退款不变）的上游值。 */
function fewer(stored: Totals, orders: number, price: number): Totals {
  const gross = stored.gross_diamonds - orders * price
  return { ...stored, order_count: stored.order_count - orders, gross_diamonds: gross, net_diamonds: gross - stored.refund_diamonds }
}

const totalsOf = (t: Totals): Totals => ({
  order_count: t.order_count,
  refund_count: t.refund_count,
  gross_diamonds: t.gross_diamonds,
  refund_diamonds: t.refund_diamonds,
  net_diamonds: t.net_diamonds,
})

let nextId = 1

function seed(
  componentId: number,
  platform: Platform,
  day: Day,
  kind: FlowDispute['kind'],
  batch: string,
  upstream: (stored: Totals) => Totals,
  seenAt: UnixSeconds,
  version = 1,
): DisputeRecord {
  const component = COMPONENTS.find((c) => c.id === componentId)
  const stored = totalsOf(flowRowOn(componentId, platform, day) ?? ZERO)
  return {
    id: nextId++,
    component_id: componentId,
    account_id: component?.account_id ?? 0,
    platform,
    day,
    kind,
    batch,
    version,
    stored_missing: false,
    stored,
    // 库里那一行是那天结束以后的第二天早上拉的
    stored_fetched_at: startOfDay(day) + 86_400 + 2 * 3600,
    upstream: upstream(stored),
    upstream_fetched_at: seenAt,
    first_seen_at: seenAt,
    last_seen_at: seenAt,
    resolution: null,
    resolved_by: null,
    resolved_by_name: null,
    resolved_by_deleted: false,
    resolved_at: null,
  }
}

/** 相邻日不可信、库里没有这一天的一条（同一段里相邻日的上游值被否过之后，这一天上游给的未采信）。 */
function seedUntrusted(componentId: number, platform: Platform, day: Day, batch: string, upstream: Totals, seenAt: UnixSeconds): DisputeRecord {
  return { ...seed(componentId, platform, day, 'untrusted', batch, () => upstream, seenAt), stored_missing: true, stored: { ...ZERO }, stored_fetched_at: 0 }
}

const SEEN = NOW - 25 * 60
const SEEN_EARLIER = NOW - 20 * 3600

const GEARS_BATCH = '7c1e9a40d2b35f86'
const PIXEL_BATCH = '2f84b1c09e6d7a35'

const disputes: DisputeRecord[] = [
  seed(8, 'pe', '2026-10-23', 'lead_zero', 'e05d6b2a91c4f378', () => ({ ...ZERO }), SEEN_EARLIER),
  seed(7, 'pe', '2026-11-03', 'shrunk', PIXEL_BATCH, (s) => fewer(s, 1, 330), SEEN_EARLIER, 2),
  seed(1, 'pe', '2026-11-14', 'shrunk', GEARS_BATCH, (s) => fewer(s, 3, 340), SEEN),
  seed(1, 'pe', '2026-11-15', 'shrunk', GEARS_BATCH, (s) => fewer(s, 3, 340), SEEN),
  seedUntrusted(14, 'pc', '2026-11-21', '9b3f0c27e8a14d65', { order_count: 2, refund_count: 0, gross_diamonds: 600, refund_diamonds: 0, net_diamonds: 600 }, SEEN_EARLIER),
  // 已裁决（保留库里的）、裁决人的账号后来删掉了
  { ...seed(2, 'pe', '2026-09-12', 'shrunk', '4d1a7e0b9c3f2865', (s) => fewer(s, 1, 330), SEEN_EARLIER - 30 * 86_400), resolution: 'keep', resolved_by_deleted: true, resolved_at: SEEN_EARLIER - 29 * 86_400 },
]

/**
 * 各批次的关联日（flow_dispute_links）：同一个「组件 × 平台」在被争议的日子上一次核对无误之后订单变多过的日子。齿轮工坊那一批
 * 少的 6 单记到了 12-01：那一天的流水里已经有它们，那批争议裁决之前 2026-12 期也可能多算。
 */
const LINKS: readonly { batch: string; component_id: number; platform: Platform; day: Day; orders: number; net: number }[] = [
  { batch: GEARS_BATCH, component_id: 1, platform: 'pe', day: '2026-12-01', orders: 6, net: 6 * 340 },
]

/**
 * 候选值那一次之后还没拉到过今天的「组件 × 平台」（sync_state.reached_today_at 早于候选值的取数时刻）：保留库里的要先拉。
 * 立即拉取这个组件（拉成了）之后去掉（markSamplePulledToday）。
 */
const BEHIND = new Set<string>(['1:pe'])

/** 这个「组件 × 平台」刚拉到了今天（示例的立即拉取拉成了）。 */
export function markSamplePulledToday(componentId: number, platform: Platform): void {
  BEHIND.delete(`${componentId}:${platform}`)
}

/** 示例里候选值还会再变一次的那一条（像素画框 11-03）：第一次裁决它时变成版本 3。 */
let pixelWillChange = true

/**
 * 采用上游的写进了库里原来没有的那一天（相邻日不可信、库里没有的那种）：这一天之后算拉全。
 */
export function acceptedMissingDay(componentId: number, platform: Platform, day: Day): boolean {
  return disputes.some((d) => d.resolution === 'accept' && d.stored_missing && d.component_id === componentId && d.platform === platform && d.day === day)
}

/** 没裁决的争议在 [from, to] 里的日子（这个「组件 × 平台」）：只算争议、不算缺失。 */
export function openDisputeDays(componentId: number, platform: Platform, from: Day, to: Day): Day[] {
  return disputes
    .filter((d) => d.resolution === null && d.component_id === componentId && d.platform === platform && d.day >= from && d.day <= to)
    .map((d) => d.day)
}

/**
 * 拉取状态的 recent_disputed_days（flow.RecentCoverageDisputesApart）：最近 62 天（含今天）里这个「组件 × 平台」有没裁决的
 * 争议的天数。裁决之后跟着变。
 */
export function withRecentDisputes<T extends { component_id: number; platform: Platform; recent_disputed_days: number }>(state: T): T {
  const days = new Set(openDisputeDays(state.component_id, state.platform, addDays(TODAY, -61), TODAY))
  return { ...state, recent_disputed_days: days.size }
}

/** 一天所在的结算期的写法（「2026-12」）。示例的结算期从 2026-09 到 2026-12，更早、更晚的日子不在任何一期里。 */
function periodLabelOf(day: Day): string {
  const { year, month } = periodOfDay(day)
  const label = `${year}-${String(month).padStart(2, '0')}`
  return label >= '2026-09' && label <= '2026-12' ? label : ''
}

const batchOpen = (batch: string) => disputes.some((d) => d.batch === batch && d.resolution === null)

function movedDay(link: (typeof LINKS)[number]): MovedDay {
  const component = COMPONENTS.find((c) => c.id === link.component_id)
  const now = flowRowOn(link.component_id, link.platform, link.day)
  const newOrders = now?.order_count ?? link.orders
  const newNet = now?.net_diamonds ?? link.net
  return {
    component_id: link.component_id,
    name: component?.name ?? '',
    item_id: component?.platforms.find((p) => p.platform === link.platform)?.item_id ?? '',
    platform: link.platform,
    day: link.day,
    period: periodLabelOf(link.day),
    old_orders: newOrders - link.orders,
    new_orders: newOrders,
    old_net_diamonds: newNet - link.net,
    new_net_diamonds: newNet,
  }
}

/** 一批争议的关联日（flow.DisputeLinksOf）：批次里已经没有没裁决的争议时为空。 */
function batchLinks(batch: string): MovedDay[] {
  return batchOpen(batch) ? LINKS.filter((k) => k.batch === batch).map(movedDay) : []
}

/** 这一期里的关联日（ledger 的 LinkGap）：[from, to] 里、所属那批争议还没裁决完的，带那批争议还没裁决的日子和所在的期。 */
export function openLinks(f: { accountId: number; platform: Platform; from: Day; to: Day }): (MovedDay & { batch: string; disputes: DisputeDay[] })[] {
  return LINKS.filter((k) => {
    const account = COMPONENTS.find((c) => c.id === k.component_id)?.account_id
    return account === f.accountId && k.platform === f.platform && k.day >= f.from && k.day <= f.to && batchOpen(k.batch)
  }).map((k) => ({
    ...movedDay(k),
    batch: k.batch,
    disputes: disputes
      .filter((d) => d.batch === k.batch && d.resolution === null)
      .toSorted((a, b) => (a.day < b.day ? -1 : a.day > b.day ? 1 : a.id - b.id))
      .map((d) => ({ id: d.id, version: d.version, day: d.day, period: periodLabelOf(d.day) })),
  }))
}

/** 接口的样子：带上组件名、这个平台的作品 ID、账号名，没裁决的带这批争议的关联日。 */
export function disputeView(d: DisputeRecord, accountLabel: (id: number) => string): FlowDispute {
  const component = COMPONENTS.find((c) => c.id === d.component_id)
  return {
    ...d,
    stored: { ...d.stored },
    upstream: { ...d.upstream },
    component_name: component?.name ?? '',
    item_id: component?.platforms.find((p) => p.platform === d.platform)?.item_id ?? '',
    account_label: accountLabel(d.account_id),
    linked_days: d.resolution === null ? batchLinks(d.batch) : [],
  }
}

/** 结算期详情里一条争议带的关联日（同 disputeView）。 */
export function linkedDaysOf(batch: string): MovedDay[] {
  return batchLinks(batch)
}

/** 删账号（迁移 0027）：他裁决的争议 resolved_by、resolved_by_name 置空，标上 resolved_by_deleted。 */
export function markDisputeResolverDeleted(userId: number): void {
  for (const d of disputes) {
    if (d.resolved_by === userId) Object.assign(d, { resolved_by: null, resolved_by_name: null, resolved_by_deleted: true })
  }
}

/** GET /api/flow/disputes 的筛选（已经把结算期换成日期）。 */
export type DisputeFilter = {
  accountId?: number
  componentId?: number
  platform?: Platform
  from?: Day
  to?: Day
  openOnly: boolean
}

const PLATFORM_ORDER: Record<Platform, number> = { pe: 0, pc: 1 }

/** 按网易账号、平台（手机版在前）、组件、日期排（routes_disputes.go 的 listDisputes）。 */
export function listDisputes(f: DisputeFilter): DisputeRecord[] {
  return disputes
    .filter(
      (d) =>
        (!f.openOnly || d.resolution === null) &&
        (f.accountId === undefined || d.account_id === f.accountId) &&
        (f.componentId === undefined || d.component_id === f.componentId) &&
        (f.platform === undefined || d.platform === f.platform) &&
        (f.from === undefined || d.day >= f.from) &&
        (f.to === undefined || d.day <= f.to),
    )
    .toSorted(
      (a, b) =>
        a.account_id - b.account_id ||
        PLATFORM_ORDER[a.platform] - PLATFORM_ORDER[b.platform] ||
        a.component_id - b.component_id ||
        (a.day < b.day ? -1 : a.day > b.day ? 1 : 0),
    )
}

/** 选法（flow.DisputeSelection）：给了几样就同时满足几样，只裁决没裁决的。 */
export type DisputeSelection = { ids?: readonly number[]; batch?: string; componentId?: number; platform?: Platform; from?: Day; to?: Day }

export type Resolution = { dispute: DisputeRecord; before: Totals; after: Totals; complete_before: boolean; complete_after: boolean }

/** 候选值变了一次（示例）：上游又少了一单，版本加一、取数时刻换成现在。 */
function changeCandidate(d: DisputeRecord, now: UnixSeconds): void {
  d.upstream = fewer(d.upstream, 1, 330)
  d.version += 1
  d.upstream_fetched_at = now
  d.last_seen_at = now
}

/**
 * 裁决（flow.ResolveDisputesSeenIn）：keep 保留库里的（这一天重新算拉全），accept 采用上游的（写进上游的值）。
 * seen 是预览时看到的编号和版本：选中的、此刻还没裁决的各条要和它一条不差，否则什么都不做，返回 { changed: 此刻的各条 }
 * （可能为空）。什么都没选时返回 'empty'；保留库里的选中了相邻日不可信的，返回 { badDecision: 那一天 }；保留库里的选中的里有
 * 候选值之后还没拉到今天的，返回 { needsPull: 那几条 }（都是什么都不做；先后同 flow.ResolveDisputesSeenIn：先核对版本）。
 */
export function resolveDisputes(
  sel: DisputeSelection,
  decision: Exclude<DisputeResolution, 'superseded'>,
  by: { id: number; name: string },
  now: UnixSeconds,
  seen: ReadonlyMap<number, number>,
): Resolution[] | 'empty' | { changed: DisputeRecord[] } | { badDecision: Day } | { needsPull: DisputeRecord[] } {
  if ((sel.ids?.length ?? 0) === 0 && !sel.batch && sel.componentId === undefined) return 'empty'
  const chosen = disputes.filter(
    (d) =>
      d.resolution === null &&
      (sel.ids === undefined || sel.ids.length === 0 || sel.ids.includes(d.id)) &&
      (sel.batch === undefined || d.batch === sel.batch) &&
      (sel.componentId === undefined || (d.component_id === sel.componentId && d.platform === sel.platform)) &&
      (sel.from === undefined || d.day >= sel.from) &&
      (sel.to === undefined || d.day <= sel.to),
  )
  // 示例：像素画框 11-03 第一次被裁决时，上游候选值刚好又变了一次
  const pixel = chosen.find((d) => d.batch === PIXEL_BATCH)
  if (pixel && pixelWillChange) {
    pixelWillChange = false
    changeCandidate(pixel, now)
  }
  const same = chosen.length === seen.size && chosen.every((d) => seen.get(d.id) === d.version)
  if (!same) return { changed: chosen }
  if (decision === 'keep') {
    const untrusted = chosen.find((d) => d.kind === 'untrusted')
    if (untrusted) return { badDecision: untrusted.day }
    const behind = chosen.filter((d) => BEHIND.has(`${d.component_id}:${d.platform}`))
    if (behind.length > 0) return { needsPull: behind }
  }
  return chosen
    .toSorted((a, b) => a.component_id - b.component_id || PLATFORM_ORDER[a.platform] - PLATFORM_ORDER[b.platform] || (a.day < b.day ? -1 : 1))
    .map((d) => {
      const before = { ...d.stored }
      const after = decision === 'accept' ? { ...d.upstream } : { ...d.stored }
      if (decision === 'accept') replaceFlowDay(d.component_id, d.platform, d.day, after)
      Object.assign(d, { resolution: decision, resolved_by: by.id, resolved_by_name: by.name, resolved_by_deleted: false, resolved_at: now })
      return { dispute: d, before, after, complete_before: false, complete_after: true }
    })
}
