/*
 * 计算对话框里「要确认什么」：直接照详情里的待确认内容（confirm，服务端算的；确认照算时原样带回、服务端在计算的事务里比较）画，
 * 不从别的字段自己推——看到的和提交的是同一份。这里只把它的每一项配上名字（哪个账号哪个平台、组件名、争议是哪天），
 * 关联日多出来的量直接用待确认内容里的（变多之前和此刻的订单数、净钻石）；以及 409 confirm_stale 带回此刻的内容之后，
 * 标出和刚才不一样的地方（关联日的量、所属争议的版本变了也算变了）。
 * node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { Day, Platform, UnixSeconds } from '@/types/common'
import type { AccountRow, DisputeGap, LinkGap, PeriodConfirm, PeriodConfirmLink, RecordRow } from '@/types/periods'

import { gapRangeText, platformLabel } from './period-model.ts'

/** 和刚才（上一份待确认内容）比：新增的、变了的（同一项、内容不一样）；没有上一份时都是 null。 */
export type ConfirmMark = 'new' | 'changed' | null

/** 「组件 × 平台」在哪：账号 · 平台、组件名、作品 ID。 */
export type ListingWhere = { label: string; name: string; item_id: string }

export type ConfirmGapLine = { key: string; where: ListingWhere; ranges: string[]; mark: ConfirmMark }
export type ConfirmDisputeLine = { key: string; id: number; where: ListingWhere; dispute: DisputeGap | null; mark: ConfirmMark }
/** entry：待确认内容里的这一项（多出来的量从它算）；link：详情里配上的（对应的争议在哪一期哪天），找不到时为 null。 */
export type ConfirmLinkLine = { key: string; where: ListingWhere; day: Day; entry: PeriodConfirmLink; link: LinkGap | null; mark: ConfirmMark }
export type ConfirmItemListLine = { key: string; label: string; complete_at: UnixSeconds; mark: ConfirmMark }

export type ConfirmView = {
  gaps: ConfirmGapLine[]
  disputes: ConfirmDisputeLine[]
  links: ConfirmLinkLine[]
  itemLists: ConfirmItemListLine[]
  unfinished: { days: number; changed: boolean }
  /** 上一份里有、这一份里没有了的项数（补上了、裁决了、了结了）。 */
  removed: number
}

type Lookup = { accounts: readonly AccountRow[]; records: readonly RecordRow[] }

const gapKey = (g: { component_id: number; platform: Platform }) => `${g.component_id}:${g.platform}`
const linkKey = (k: { batch: string; component_id: number; platform: Platform; day: Day }) => `${k.batch}:${k.component_id}:${k.platform}:${k.day}`
const itemKey = (l: { account_id: number; platform: Platform }) => `${l.account_id}:${l.platform}`
/** 关联日的内容：量和所属争议的版本（同服务端的比较；带回时这些变了回答 confirm_stale）。 */
const linkContent = (k: PeriodConfirmLink) =>
  [k.old_orders, k.new_orders, k.old_net_diamonds, k.new_net_diamonds, ...(k.disputes ?? []).map((d) => `${d.id}@${d.version}`).toSorted()].join(',')

/** 一个「组件 × 平台」的名字：先看组件明细，再看各行的缺口、争议、关联日；都找不到时写组件编号。 */
export function listingWhere(detail: Lookup, componentId: number, platform: Platform): ListingWhere {
  const record = detail.records.find((r) => r.component_id === componentId && r.platform === platform)
  if (record) return { label: `${record.account_label} · ${platformLabel(platform)}`, name: record.name, item_id: record.item_id }
  for (const row of detail.accounts) {
    if (row.platform !== platform || !row.coverage) continue
    const c = row.coverage
    const hit =
      c.gaps.find((g) => g.component_id === componentId) ??
      c.disputes.find((d) => d.component_id === componentId) ??
      c.links.find((k) => k.component_id === componentId)
    if (hit) return { label: `${row.account_label} · ${platformLabel(platform)}`, name: hit.name, item_id: hit.item_id }
  }
  return { label: platformLabel(platform), name: `组件 ${componentId}`, item_id: '' }
}

function findDispute(detail: Lookup, id: number): { row: AccountRow; dispute: DisputeGap } | null {
  for (const row of detail.accounts) {
    const dispute = row.coverage?.disputes.find((d) => d.id === id)
    if (dispute) return { row, dispute }
  }
  return null
}

function findLink(detail: Lookup, k: PeriodConfirm['links'][number]): LinkGap | null {
  for (const row of detail.accounts) {
    if (row.platform !== k.platform) continue
    const link = row.coverage?.links.find((x) => x.batch === k.batch && x.component_id === k.component_id && x.day === k.day)
    if (link) return link
  }
  return null
}

const sameList = (a: readonly string[], b: readonly string[]) => a.length === b.length && a.every((x, i) => x === b[i])

/**
 * 待确认内容的每一项配上名字；给了上一份（confirm_stale 之前看到的）时标出新增的、变了的，数出少了几项。
 * 争议在详情里找不到（各行最多列 50 条）时只有编号。
 */
export function confirmView(confirm: PeriodConfirm, detail: Lookup, previous: PeriodConfirm | null = null): ConfirmView {
  const mark = (had: boolean, same: boolean): ConfirmMark => (previous === null ? null : !had ? 'new' : same ? null : 'changed')
  const prevGaps = new Map(previous?.gaps.map((g) => [gapKey(g), g.ranges.toSorted()]))
  const prevDisputes = new Map(previous?.disputes.map((d) => [d.id, d.version]))
  const prevLinks = new Map(previous?.links.map((k) => [linkKey(k), linkContent(k)]))
  const prevItems = new Set(previous?.item_lists.map(itemKey))

  const gaps = confirm.gaps.map((g) => {
    const key = gapKey(g)
    const before = prevGaps.get(key)
    return { key, where: listingWhere(detail, g.component_id, g.platform), ranges: g.ranges, mark: mark(before !== undefined, before !== undefined && sameList(before, g.ranges.toSorted())) }
  })
  const disputes = confirm.disputes.map((d) => {
    const found = findDispute(detail, d.id)
    const where: ListingWhere = found
      ? { label: `${found.row.account_label} · ${platformLabel(found.row.platform)}`, name: found.dispute.name, item_id: found.dispute.item_id }
      : { label: '', name: `争议 #${d.id}`, item_id: '' }
    return { key: String(d.id), id: d.id, where, dispute: found?.dispute ?? null, mark: mark(prevDisputes.has(d.id), prevDisputes.get(d.id) === d.version) }
  })
  const links = confirm.links.map((k) => {
    const key = linkKey(k)
    return {
      key,
      where: listingWhere(detail, k.component_id, k.platform),
      day: k.day,
      entry: k,
      link: findLink(detail, k),
      mark: mark(prevLinks.has(key), prevLinks.get(key) === linkContent(k)),
    }
  })
  const itemLists = confirm.item_lists.map((l) => {
    const key = itemKey(l)
    const row = detail.accounts.find((a) => a.account_id === l.account_id && a.platform === l.platform)
    return {
      key,
      label: row ? `${row.account_label} · ${platformLabel(l.platform)}` : `账号 ${l.account_id} · ${platformLabel(l.platform)}`,
      complete_at: row?.item_list_complete_at ?? 0,
      mark: mark(prevItems.has(key), true),
    }
  })
  let removed = 0
  if (previous) {
    const now = {
      gaps: new Set(confirm.gaps.map(gapKey)),
      disputes: new Set(confirm.disputes.map((d) => d.id)),
      links: new Set(confirm.links.map(linkKey)),
      items: new Set(confirm.item_lists.map(itemKey)),
    }
    removed =
      previous.gaps.filter((g) => !now.gaps.has(gapKey(g))).length +
      previous.disputes.filter((d) => !now.disputes.has(d.id)).length +
      previous.links.filter((k) => !now.links.has(linkKey(k))).length +
      previous.item_lists.filter((l) => !now.items.has(itemKey(l))).length
  }
  return {
    gaps,
    disputes,
    links,
    itemLists,
    unfinished: { days: confirm.unfinished_days, changed: previous !== null && previous.unfinished_days !== confirm.unfinished_days },
    removed,
  }
}

/** 缺的日子：「11-20 至 11-21、11-25」，段多时只写前几段。 */
export function confirmRangesText(ranges: readonly string[], year: number, max = 4): string {
  const parts = ranges.slice(0, max).map((r) => gapRangeText(r, year))
  return ranges.length > max ? `${parts.join('、')} 等 ${ranges.length} 段` : parts.join('、')
}

/** 关联日对应的争议在哪：「2026-11 期 11-14、11-15」（同一期的只写日子）。 */
export function linkDisputesText(link: Pick<LinkGap, 'disputes'>, period: string, year: number): string {
  const short = (day: Day) => (day.slice(0, 4) === String(year) ? day.slice(5) : day)
  const groups = new Map<string, string[]>()
  for (const d of link.disputes) groups.set(d.period, [...(groups.get(d.period) ?? []), short(d.day)])
  return [...groups.entries()].map(([p, days]) => (p === '' || p === period ? days.join('、') : `${p} 期 ${days.join('、')}`)).join('；')
}

/**
 * 一份待确认内容的指纹：勾选框是对着哪一份勾的。显示的内容换了（刷新了、confirm_stale 带回了新的）指纹就变，勾选跟着复位。
 * 按固定顺序排好再比（同服务端的 Normalize），empty 不看。
 */
export function confirmSignature(c: PeriodConfirm): string {
  return JSON.stringify({
    gaps: c.gaps.map((g) => [gapKey(g), ...g.ranges.toSorted()].join(',')).toSorted(),
    disputes: c.disputes.map((d) => `${d.id}:${d.version}`).toSorted(),
    links: c.links.map((k) => `${linkKey(k)}=${linkContent(k)}`).toSorted(),
    unfinished: c.unfinished_days,
    items: c.item_lists.map(itemKey).toSorted(),
  })
}
