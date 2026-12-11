/*
 * 流水争议（GET /api/flow/disputes、POST /api/flow/disputes/resolve）在界面上的部分里不涉及 React 的：种类的短词、按批分组、
 * 勾选、保留库里的能不能用、裁决确认的文字和要带的版本（seen）、版本变了之后哪几条变了（候选值还是关联日）、保留之前要先拉的组件、
 * 关联日的说法、流水页上的入口。node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { Day, Platform } from '@/types/common'
import type { ComponentPlatform } from '@/types/components'
import type { FlowDispute, MovedDay } from '@/types/flow'
import type { Period, PeriodDetail } from '@/types/periods'

import { addDays, dayOf } from '../../lib/bjtime.ts'
import { formatInteger, formatMonthDay, formatNumber } from '../../lib/format.ts'

/** 争议的种类（短词）。 */
export const DISPUTE_KIND_LABEL: Record<FlowDispute['kind'], string> = {
  lead_zero: '开头零单',
  empty: '整段为空',
  shrunk: '单数变少',
  // 这一天没拉全，同一段里相邻日的上游值被否过（保留了库里的）：上游给的未采信，只能采用上游的
  untrusted: '相邻日不可信',
}

/**
 * 选中的里能不能「保留库里的」：相邻日不可信（untrusted）的只能采用上游的（服务端回 400 bad_decision）。不能时给原因，能时为 null。
 */
export function keepBlock(list: readonly Pick<FlowDispute, 'id' | 'kind'>[], ids: Iterable<number>): string | null {
  const chosen = new Set(ids)
  const n = list.filter((d) => chosen.has(d.id) && d.kind === 'untrusted').length
  return n === 0 ? null : `${DISPUTE_KIND_LABEL.untrusted} ${formatInteger(n)} 天，只能采用上游的`
}

/** 详情里这一期没裁决的流水争议一共几天（各「账号 × 平台」的 disputed_days 之和）。 */
export function periodDisputedDays(detail: Pick<PeriodDetail, 'accounts'>): number {
  return detail.accounts.reduce((n, a) => n + (a.coverage?.disputed_days ?? 0), 0)
}

/** 同一批（同一个 batch）的争议：一组。 */
export type DisputeGroup = { batch: string; lines: FlowDispute[] }

/**
 * 按批分组，保持接口的顺序（账号、平台、组件、日期）：同一批的几天排在一起，组的先后按它第一天出现的位置。
 */
export function disputeGroups(list: readonly FlowDispute[]): DisputeGroup[] {
  const groups: DisputeGroup[] = []
  const byBatch = new Map<string, DisputeGroup>()
  for (const d of list) {
    let group = byBatch.get(d.batch)
    if (!group) {
      group = { batch: d.batch, lines: [] }
      byBatch.set(d.batch, group)
      groups.push(group)
    }
    group.lines.push(d)
  }
  return groups
}

/** 一组的日子：「11-14 至 11-15」，不连续的照样只写头尾；只有一天写那一天。 */
export function groupDaysText(group: DisputeGroup, year: number): string {
  const days = group.lines.map((d) => d.day).toSorted()
  const short = (day: Day) => (day.slice(0, 4) === String(year) ? formatMonthDay(day) : day)
  const first = days[0] ?? ''
  const last = days.at(-1) ?? ''
  return first === last ? short(first) : `${short(first)} 至 ${short(last)}`
}

/** 勾选：一组全选了、选了一部分、一个没选。 */
export function groupSelection(group: DisputeGroup, selected: ReadonlySet<number>): 'all' | 'some' | 'none' {
  const n = group.lines.filter((d) => selected.has(d.id)).length
  if (n === 0) return 'none'
  return n === group.lines.length ? 'all' : 'some'
}

/** 勾上或去掉一整组。 */
export function toggleGroup(group: DisputeGroup, selected: ReadonlySet<number>): Set<number> {
  const next = new Set(selected)
  const on = groupSelection(group, selected) !== 'all'
  for (const d of group.lines) {
    if (on) next.add(d.id)
    else next.delete(d.id)
  }
  return next
}

/** 只留还在列表里的（裁决之后、刷新之后已经不在的去掉）。 */
export function keepListed(selected: ReadonlySet<number>, list: readonly FlowDispute[]): Set<number> {
  const ids = new Set(list.map((d) => d.id))
  return new Set([...selected].filter((id) => ids.has(id)))
}

export type DisputeDecision = 'keep' | 'accept'

/** 「采用上游的」会把这一天改成什么：前后的单数和净钻石。 */
export type DisputeChange = { dispute: FlowDispute; before: { orders: number; net: number }; after: { orders: number; net: number } }

export type ResolvePlan = {
  decision: DisputeDecision
  ids: number[]
  /** 预览时看到的每一条的编号和版本（裁决时原样带上；服务端核对，对不上回答 dispute_changed）。 */
  seen: { id: number; version: number }[]
  title: string
  /** 一句后果（全站界面规范第 6 节）。 */
  consequence: string
  confirm: string
  danger: boolean
  /** 采用上游的：将被改写的日子和前后值（保留库里的为空）。 */
  changes: DisputeChange[]
  /** 采用上游的：选中的几批争议的关联日（这批争议挂着期间订单变多过的日子，这批更正的另一半）；保留库里的为空。 */
  linked: MovedDay[]
}

/**
 * 裁决的确认：标题写动作和天数，一句后果，按钮写实际动作。采用上游的列出将被改写的日子和前后值；同一批只选了一部分时，
 * 后果里写上没选的天数会让跨日挪动的订单重复计入（跨日的更正要整组采用）。
 */
export function resolvePlan(list: readonly FlowDispute[], ids: readonly number[], decision: DisputeDecision): ResolvePlan {
  const chosen = list.filter((d) => ids.includes(d.id))
  const n = chosen.length
  const seen = chosen.map((d) => ({ id: d.id, version: d.version }))
  const left = disputeGroups(list)
    .filter((g) => g.lines.some((d) => ids.includes(d.id)))
    .reduce((total, g) => total + g.lines.filter((d) => !ids.includes(d.id)).length, 0)
  if (decision === 'keep') {
    return {
      decision,
      ids: chosen.map((d) => d.id),
      seen,
      title: `保留库里的 ${formatInteger(n)} 天`,
      consequence: `这 ${formatInteger(n)} 天按库里的值算拉全，上游再给同样的值不再报。`,
      confirm: '保留库里的',
      danger: false,
      changes: [],
      linked: [],
    }
  }
  const diff = chosen.reduce((total, d) => total + d.upstream.net_diamonds - d.stored.net_diamonds, 0)
  const partial = left > 0 ? `同一批另有 ${formatInteger(left)} 天未选，跨日挪动的订单会重复计入。` : ''
  return {
    decision,
    ids: chosen.map((d) => d.id),
    seen,
    title: `采用上游的 ${formatInteger(n)} 天`,
    consequence: `这 ${formatInteger(n)} 天的流水将改成上游的值，净钻石 ${formatNumber(diff, 'diamonds', { signed: true })}，结算期按新值判断拉全和计算。${partial}`,
    confirm: '采用上游的',
    danger: true,
    changes: chosen.map((d) => ({
      dispute: d,
      before: { orders: d.stored.order_count, net: d.stored.net_diamonds },
      after: { orders: d.upstream.order_count, net: d.upstream.net_diamonds },
    })),
    linked: batchLinkedDays(chosen),
  }
}

/** 几条争议所在各批次的关联日（同一批的各条带的是同一份），去重，按日子。 */
export function batchLinkedDays(list: readonly Pick<FlowDispute, 'batch' | 'linked_days'>[]): MovedDay[] {
  const out = new Map<string, MovedDay>()
  for (const d of list) {
    for (const m of d.linked_days) out.set(`${m.component_id}:${m.platform}:${m.day}`, m)
  }
  return [...out.values()].toSorted((a, b) => (a.day < b.day ? -1 : a.day > b.day ? 1 : a.component_id - b.component_id))
}

/**
 * 409 dispute_changed 之后哪几条变了：此刻的各条（current）里版本和预览时看到的不一样的、预览时没有的。
 * 预览时有、此刻没有的已经了结（别人裁决了，或上游恢复了），从表里消失，不用标。
 */
export function changedDisputes(seen: readonly { id: number; version: number }[], current: readonly Pick<FlowDispute, 'id' | 'version'>[]): Set<number> {
  const before = new Map(seen.map((v) => [v.id, v.version]))
  return new Set(current.filter((d) => before.get(d.id) !== d.version).map((d) => d.id))
}

/**
 * 409 dispute_changed 之后每条变了什么（给「已变化」的标签用）：版本变了的，比较预览时的那一条和此刻的——上游候选值（单数、钻石、
 * 取数时刻）变了是「候选值已变化」，这批的关联日（新挂上、量变了、不再是）变了是「关联日已变化」，都变了两样都写；预览时没有的、
 * 版本变了却看不出哪样变了的写「已变化」。
 */
export function changeMarks(
  before: readonly FlowDispute[],
  seen: readonly { id: number; version: number }[],
  current: readonly FlowDispute[],
): Map<number, string> {
  const prev = new Map(before.map((d) => [d.id, d]))
  const versions = new Map(seen.map((v) => [v.id, v.version]))
  const out = new Map<number, string>()
  for (const d of current) {
    if (versions.get(d.id) === d.version) continue
    const was = prev.get(d.id)
    if (!was || !versions.has(d.id)) {
      out.set(d.id, '已变化')
      continue
    }
    const candidate = totalsKey(was.upstream) !== totalsKey(d.upstream) || was.upstream_fetched_at !== d.upstream_fetched_at
    const links = linksKey(was.linked_days) !== linksKey(d.linked_days)
    out.set(d.id, candidate && links ? '候选值、关联日已变化' : links ? '关联日已变化' : candidate ? '候选值已变化' : '已变化')
  }
  return out
}

const totalsKey = (t: FlowDispute['upstream']) => [t.order_count, t.refund_count, t.gross_diamonds, t.refund_diamonds, t.net_diamonds].join(',')
const linksKey = (list: readonly MovedDay[]) =>
  list
    .map((m) => `${m.component_id}:${m.platform}:${m.day}:${m.old_orders}:${m.new_orders}:${m.old_net_diamonds}:${m.new_net_diamonds}`)
    .toSorted()
    .join('|')

/** 保留被 keep_needs_pull 拦下的一个「组件 × 平台」：选中的各条里它最早的那一天（补拉要从它拉起）、所属的网易账号。 */
export type PullTarget = { componentId: number; name: string; accountId: number; platform: Platform; day: Day }

/** 保留库里的被拒（409 keep_needs_pull）时选中的各条涉及的「组件 × 平台」：去重（取最早的一天）、按出现的先后。 */
export function pullTargets(
  list: readonly Pick<FlowDispute, 'id' | 'component_id' | 'component_name' | 'item_id' | 'account_id' | 'platform' | 'day'>[],
  ids: readonly number[],
): PullTarget[] {
  const out = new Map<string, PullTarget>()
  for (const d of list) {
    if (!ids.includes(d.id)) continue
    const key = `${d.component_id}:${d.platform}`
    const had = out.get(key)
    if (!had) out.set(key, { componentId: d.component_id, name: d.component_name || d.item_id, accountId: d.account_id, platform: d.platform, day: d.day })
    else if (d.day < had.day) had.day = d.day
  }
  return [...out.values()]
}

/** 补拉已消失的平台一次最多拉几天（同 POST /api/components/{id}/sync-vanished）。 */
const VANISHED_MAX_DAYS = 120

/**
 * 保留之前拉取的入口：立即拉取这个组件（还在作品列表里的平台，只拉最近「回补天数」那么长）、重新拉取这一期（从头拉、接着拉到今天），
 * 或者补拉一个已消失的平台（争议那天的后一天拉到消失那天）。
 */
export type PullEntry =
  | { kind: 'pull'; componentId: number; name: string }
  | { kind: 'period' }
  | { kind: 'vanished'; componentId: number; name: string; platform: Platform; from: Day; to: Day }

/** 立即拉取一个组件拉的那一段（拉取设置的回补天数，含今天）：回补天数拿不到时为 null。 */
export type PullWindow = { backfillDays: number | null; today: Day }

/**
 * 保留被 keep_needs_pull 拦下之后的拉取入口。服务端要的是被争议那天的后一天到今天（已消失的到消失那天）每一天都在候选值之后
 * 重新拉过。只用前端确实拿得到的数据判断，拿不准的不给入口（只显示服务端的说明，不解析它）：
 *   - 组件的平台信息没拿到（platformsOf 回 undefined）、所属网易账号启没启用不知道的不给；账号停用、平台设了跳过拉取的拉不了，不给；
 *   - 已消失的（missing_since）给补拉，日期段从这一平台最早的争议日的后一天拉到消失那天（最多 120 天，到消失那天为止）；
 *   - 还在列表里的：最早的争议日在立即拉取的窗口（今天往前回补天数那么长）之内，给「拉取 组件名」（一个组件一个）；
 *     落在窗口之外、或者回补天数拿不到，立即拉取拉完也不够，给「重新拉取这一期」（整张表只给一个）。
 */
export function pullEntries(
  targets: readonly PullTarget[],
  platformsOf: (componentId: number) => readonly Pick<ComponentPlatform, 'platform' | 'skip_sync' | 'missing_since'>[] | undefined,
  accountActive: (accountId: number, platform: Platform) => boolean | undefined,
  window: PullWindow,
): PullEntry[] {
  const out: PullEntry[] = []
  const windowFrom = window.backfillDays === null ? null : addDays(window.today, -(window.backfillDays - 1))
  for (const t of targets) {
    const p = platformsOf(t.componentId)?.find((x) => x.platform === t.platform)
    if (!p || p.skip_sync || accountActive(t.accountId, t.platform) !== true) continue
    if (p.missing_since !== null) {
      const to = dayOf(p.missing_since)
      const earliest = addDays(to, -(VANISHED_MAX_DAYS - 1))
      const next = addDays(t.day, 1)
      const from = next > to ? to : next < earliest ? earliest : next
      out.push({ kind: 'vanished', componentId: t.componentId, name: t.name, platform: t.platform, from, to })
    } else if (windowFrom === null || t.day < windowFrom) {
      if (!out.some((e) => e.kind === 'period')) out.push({ kind: 'period' })
    } else if (!out.some((e) => e.kind === 'pull' && e.componentId === t.componentId)) {
      out.push({ kind: 'pull', componentId: t.componentId, name: t.name })
    }
  }
  return out
}

/** 保留库里的之前要先拉到今天（409 keep_needs_pull，detail 是服务端写好的一句）。 */
export const KEEP_NEEDS_PULL = 'keep_needs_pull'

/**
 * 把 dispute_changed 带回来的此刻的各条并进列表：选中的里此刻还没裁决的换成新的样子，此刻已经没有的（了结了）去掉，别的不动。
 */
export function mergeCurrent(list: readonly FlowDispute[], seen: readonly { id: number }[], current: readonly FlowDispute[]): FlowDispute[] {
  const now = new Map(current.map((d) => [d.id, d]))
  const chosen = new Set(seen.map((v) => v.id))
  const out = list.filter((d) => !chosen.has(d.id) || now.has(d.id)).map((d) => now.get(d.id) ?? d)
  for (const d of current) if (!out.some((x) => x.id === d.id)) out.push(d)
  return out
}

/** 关联日多了几单：「多 6 单」（变多之前和此刻的订单数之差）。 */
export function movedText(m: Pick<MovedDay, 'old_orders' | 'new_orders'>): string {
  return `多 ${formatInteger(m.new_orders - m.old_orders)} 单`
}

/** 关联日多出来的量：「多 6 单 · 净钻石 +2,040」。 */
export function movedAmountText(m: Pick<MovedDay, 'old_orders' | 'new_orders' | 'old_net_diamonds' | 'new_net_diamonds'>): string {
  return `${movedText(m)} · 净钻石 ${formatNumber(m.new_net_diamonds - m.old_net_diamonds, 'diamonds', { signed: true })}`
}

/** 流水页、组件流水页签上的入口：争议按所在的结算期数天数（找不到结算期的不算），结算期新的在前。 */
export function disputesByPeriod(
  list: readonly Pick<FlowDispute, 'day'>[],
  periods: readonly Pick<Period, 'id' | 'year' | 'month' | 'start_day' | 'end_day'>[],
): { period: Pick<Period, 'id' | 'year' | 'month'>; days: number }[] {
  const counts = new Map<number, number>()
  for (const d of list) {
    const p = periods.find((x) => d.day >= x.start_day && d.day <= x.end_day)
    if (p) counts.set(p.id, (counts.get(p.id) ?? 0) + 1)
  }
  return periods
    .filter((p) => counts.has(p.id))
    .toSorted((a, b) => b.year - a.year || b.month - a.month)
    .map((p) => ({ period: { id: p.id, year: p.year, month: p.month }, days: counts.get(p.id) ?? 0 }))
}

/** 跳到结算期详情的流水检查，争议那一张表（?disputes=1）。 */
export function disputesLink(periodId: number): string {
  return `/periods/${periodId}?disputes=1`
}
