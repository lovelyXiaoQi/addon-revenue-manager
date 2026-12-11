/*
 * 组件工作台里不涉及 React 的部分：列表的筛选和排序、每行的提示、上架状态、拉取状态的文字、
 * 流水的时间范围、拉取间隔的输入、「本期分得」。node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { Day, Fen, Platform, UnixSeconds } from '@/types/common'
import type { Component, ComponentPlatform, ComponentSyncResult } from '@/types/components'
import type { FlowSettings, SyncState } from '@/types/flow'
import type { PeriodDetail } from '@/types/periods'
import type { NeteaseAccount } from '@/types/system'
import type { SyncJobResult } from '@/types/sync'

import { addDays, periodLabel, periodOfDay, periodRange, previousMonth, type YearMonth } from '../../lib/bjtime.ts'
import { formatDaySpan, formatMinutes, formatMonthDay, formatShortDateTime } from '../../lib/format.ts'
import { coverageText } from '../system/sync-model.ts'

/** 与 components/app/status-tag 的 tone 相同（这里不能引用 .tsx）。 */
export type Tone = 'neutral' | 'ok' | 'warn' | 'bad'

/** 单个组件拉取间隔的范围（分钟），与 catalog.MinSyncIntervalMinutes / MaxSyncIntervalMinutes 一致。 */
export const MIN_INTERVAL_MINUTES = 5
export const MAX_INTERVAL_MINUTES = 24 * 60
/** 备注最多多少个字（catalog.cleanNotes，按字符数）。 */
export const MAX_NOTES_LENGTH = 500

/** 详情的标签页（稿 C），选中的存在地址栏 ?tab=；第一项是默认值，不写进地址。 */
export const DETAIL_TABS = [
  { value: 'flow', label: '流水' },
  { value: 'shares', label: '分成' },
  { value: 'sync', label: '拉取' },
  { value: 'release', label: '发布' },
] as const

export type DetailTab = (typeof DETAIL_TABS)[number]['value']

// ───────────────────────── 名字与平台 ─────────────────────────

/** 组件名；网易没给名字时退回作品 ID。 */
export function componentName(c: { name: string; item_id: string }): string {
  return c.name || c.item_id
}

const PLATFORM_LABEL: Record<Platform, string> = { pe: 'PE', pc: 'PC' }
const PLATFORM_NAME: Record<Platform, string> = { pe: '手机版', pc: '电脑版' }

export function platformLabel(platform: Platform): string {
  return PLATFORM_LABEL[platform]
}

export function platformName(platform: Platform): string {
  return PLATFORM_NAME[platform]
}

/** 要拉流水的平台：没跳过拉取的（网易列表里看不到的也算，它的历史流水还在）。 */
export function syncedPlatforms(c: Pick<Component, 'platforms'>): ComponentPlatform[] {
  return c.platforms.filter((p) => !p.skip_sync)
}

/** 「立即拉取」会去拉的平台：没跳过、网易列表里还看得到的（与 flow.Syncer.loadTargets 一致）。 */
export function pullablePlatforms(c: Pick<Component, 'platforms'>): ComponentPlatform[] {
  return c.platforms.filter((p) => !p.skip_sync && p.missing_since === null)
}

/**
 * 还要设分成比例：用接口给的 needs_shares（今天没有生效的比例、却有过流水，设了跳过拉取的平台库里已有的流水也算；
 * 与待处理事项的「未设分成」同一口径）。免费的、从未上架的没有流水，不提示；仍然可以设比例。
 */
export function needsShares(c: Pick<Component, 'needs_shares'>): boolean {
  return c.needs_shares
}

// ───────────────────────── 列表的筛选 ─────────────────────────

export type ListFilter = {
  /** 搜索：名称或作品 ID（任何一个平台的 ID 都算）。 */
  q: string
  /** 只看这个网易账号；null = 全部。 */
  account: number | null
  /** 只看还没设分成比例的。 */
  unshared: boolean
  /** 也显示从未上架的（默认不显示）。 */
  unlisted: boolean
}

/** 地址栏里的筛选：?q=…&account=2&filter=unshared（总览的待处理链到 /components?filter=unshared）。 */
export function readListFilter(params: URLSearchParams): ListFilter {
  const account = Number(params.get('account'))
  return {
    q: params.get('q') ?? '',
    account: Number.isSafeInteger(account) && account > 0 ? account : null,
    unshared: params.get('filter') === 'unshared',
    unlisted: params.get('unlisted') === '1',
  }
}

/** 把筛选写回地址栏的参数（其余参数如 tab、range 原样保留）；默认值不写。 */
export function writeListFilter(params: URLSearchParams, filter: ListFilter): URLSearchParams {
  const next = new URLSearchParams(params)
  const q = filter.q.trim() === '' ? '' : filter.q
  if (q) next.set('q', q)
  else next.delete('q')
  if (filter.account !== null) next.set('account', String(filter.account))
  else next.delete('account')
  if (filter.unshared) next.set('filter', 'unshared')
  else next.delete('filter')
  if (filter.unlisted) next.set('unlisted', '1')
  else next.delete('unlisted')
  return next
}

export function isFiltering(filter: ListFilter): boolean {
  return filter.q.trim() !== '' || filter.account !== null || filter.unshared
}

/** 全角数字换成半角、去掉空白（复制来的作品 ID 常带空格），比较时不分大小写。 */
function normalizeQuery(q: string): string {
  return q
    .replace(/[０-９]/g, (d) => String.fromCharCode(d.charCodeAt(0) - 0xfee0))
    .replace(/\s+/g, '')
    .toLowerCase()
}

export function matchesFilter(c: Component, filter: ListFilter): boolean {
  if (!filter.unlisted && c.never_listed) return false
  if (filter.account !== null && c.account_id !== filter.account) return false
  if (filter.unshared && !needsShares(c)) return false
  const q = normalizeQuery(filter.q)
  if (q === '') return true
  if (c.name.toLowerCase().replace(/\s+/g, '').includes(q)) return true
  return [c.item_id, ...c.platforms.map((p) => p.item_id)].some((id) => id.includes(q))
}

/** 默认不显示从未上架的组件时，有多少个从未上架的也符合其余条件（搜索时提示一句、给一个显示它们的操作）。 */
export function hiddenUnlisted(list: readonly Component[], filter: ListFilter): number {
  if (filter.unlisted) return 0
  return list.filter((c) => c.never_listed && matchesFilter(c, { ...filter, unlisted: true })).length
}

/**
 * 列表的顺序：有净钻石数字时按它从多到少（稿 C），全部跳过拉取的放最后；没有数字（看不到流水）时按 id。
 * 净钻石相同的按 id。
 */
export function sortForList(list: readonly Component[], net: ReadonlyMap<number, number> | null): Component[] {
  if (!net) return [...list]
  const rank = (c: Component) => (c.platforms.every((p) => p.skip_sync) ? -2 : (net.get(c.id) ?? -1))
  return list.toSorted((a, b) => rank(b) - rank(a) || a.id - b.id)
}

export type ListSortKey = 'name' | 'net'

/** 列表上面那一行能点的两项：名称第一次点升序，净钻石第一次点降序；看不到流水时只有名称。 */
export function listColumns(net: boolean) {
  return { name: 'asc', ...(net ? { net: 'desc' } : {}) } as const satisfies Partial<Record<ListSortKey, 'asc' | 'desc'>>
}

/**
 * 点了列表上面的「组件」「净钻石」之后每一项的值（没点时按 sortForList）：名称没有时是作品 ID；净钻石——全部跳过拉取的、
 * 看不到它的流水的（只看自己的人与自己无关的组件）是空值，排在最后；看得到全部的人没有流水的是 0。
 */
export function listSortValue(c: Component, key: ListSortKey, net: ReadonlyMap<number, number> | null, netComplete: boolean): string | number | null {
  if (key === 'name') return componentName(c)
  if (!net || c.platforms.every((p) => p.skip_sync)) return null
  return net.get(c.id) ?? (netComplete ? 0 : null)
}

/** 列表里出现过的网易账号（按 id），给「全部 / 账号 1 / 账号 2」用。 */
export function accountsOf(list: readonly Component[]): { id: number; label: string }[] {
  const seen = new Map<number, string>()
  for (const c of list) if (!seen.has(c.account_id)) seen.set(c.account_id, c.account_label)
  return [...seen.entries()].toSorted(([a], [b]) => a - b).map(([id, label]) => ({ id, label }))
}

// ───────────────────────── 每行的提示 ─────────────────────────

export type Hint = { tone: Tone; label: string }

/** 网易作品列表里已经看不到的平台。 */
export function missingPlatforms(c: Pick<Component, 'platforms'>): ComponentPlatform[] {
  return c.platforms.filter((p) => p.missing_since !== null)
}

/** 有平台正在连续失败（跳过拉取的不算）。 */
export function isFailing(c: Pick<Component, 'platforms'>): boolean {
  return c.platforms.some((p) => !p.skip_sync && p.missing_since === null && (p.sync?.failures ?? 0) > 0)
}

/**
 * 列表一行右上角的提示（稿 C 的「拉取失败」），按要紧程度排：拉取失败、未设分成、网易上找不到。
 * 两个平台只有一个找不到时带上平台。
 */
export function listHints(c: Component): Hint[] {
  const hints: Hint[] = []
  if (c.never_listed) return [{ tone: 'neutral', label: '未上架' }]
  if (isFailing(c)) hints.push({ tone: 'bad', label: '拉取失败' })
  if (needsShares(c)) hints.push({ tone: 'warn', label: '未设分成' })
  if (c.free) hints.push({ tone: 'neutral', label: '免费' })
  const unlisted = c.platforms.filter((p) => p.never_listed)
  if (unlisted.length > 0) hints.push({ tone: 'neutral', label: `${unlisted.map((p) => platformLabel(p.platform)).join('、')} 未上架` })
  const missing = missingPlatforms(c)
  const deleted = missing.filter((p) => p.deleted_on_netease !== null)
  const vanished = missing.filter((p) => p.deleted_on_netease === null)
  const prefix = (list: readonly ComponentPlatform[]) => (list.length < c.platforms.length ? `${list.map((p) => platformLabel(p.platform)).join('、')} ` : '')
  if (deleted.length > 0) hints.push({ tone: 'neutral', label: `${prefix(deleted)}已在网易删除` })
  if (vanished.length > 0) hints.push({ tone: 'neutral', label: `${prefix(vanished)}网易上找不到` })
  return hints
}

/**
 * 页头和列表上的上架情况徽标（components/app/status.ts 的键）：接口给的 never_listed 是「未上架」，free（每个平台都免费）是
 * 「免费」；从未上架的只标「未上架」。
 */
export function listingTags(c: Pick<Component, 'never_listed' | 'free'>): ('unlisted' | 'free')[] {
  if (c.never_listed) return ['unlisted']
  return c.free ? ['free'] : []
}

/**
 * 列表标题上的个数：total 是不加筛选时列表里有几个（默认不显示的从未上架的不算，打开「未上架」开关时算），
 * shown 是筛选之后的个数。
 */
export function listCount(list: readonly Component[], filter: ListFilter): { shown: number; total: number } {
  const base = { q: '', account: null, unshared: false, unlisted: filter.unlisted }
  return { shown: list.filter((c) => matchesFilter(c, filter)).length, total: list.filter((c) => matchesFilter(c, base)).length }
}

/** 全部平台都跳过拉取时，列表右下角代替数字的说明（稿 C「免费，不拉流水」）；否则 null。 */
export function skipText(c: Pick<Component, 'platforms'>): string | null {
  if (c.platforms.length === 0 || !c.platforms.every((p) => p.skip_sync)) return null
  return c.platforms.every((p) => p.price_type === 'free') ? '免费，不拉流水' : '不拉流水'
}

// ───────────────────────── 上架状态 ─────────────────────────

const STATUS: Record<string, Hint> = {
  online: { tone: 'ok', label: '已上架' },
  reviewing: { tone: 'warn', label: '审核中' },
  preparing: { tone: 'warn', label: '审核准备中' },
  reject: { tone: 'bad', label: '审核未通过' },
  accept: { tone: 'warn', label: '审核通过，待上架' },
  appoint_online: { tone: 'warn', label: '定时上架' },
  self_test: { tone: 'warn', label: '自测中' },
  self_test_prepare: { tone: 'warn', label: '自测准备中' },
  online_preparing: { tone: 'warn', label: '上架准备中' },
  init: { tone: 'neutral', label: '未提审' },
  offline: { tone: 'neutral', label: '已下架' },
  system_offline: { tone: 'bad', label: '系统下架' },
}

/**
 * 一个平台的上架状态：平台在网易上删掉了的写「作品已在网易删除」，网易列表里看不到的其次；其余按网易给的原文（init、reviewing、
 * accept、appoint_online、online、offline 等），不认识的原样。
 */
export function platformStatus(p: Pick<ComponentPlatform, 'status' | 'missing_since' | 'deleted_on_netease'>): Hint {
  if (p.deleted_on_netease !== null) return { tone: 'neutral', label: '作品已在网易删除' }
  if (p.missing_since !== null) return { tone: 'warn', label: '网易上找不到' }
  if (p.status === '') return { tone: 'neutral', label: '状态未知' }
  return STATUS[p.status] ?? { tone: 'neutral', label: p.status }
}

/**
 * 页头的上架状态：两个平台一样时只写一次（稿 C「已上架」），不一样时分平台写。
 * 从未上架的组件页头另有「未上架」徽标（listingTags），这里不再重复它的「未提审」。
 */
export function headerStatuses(c: Pick<Component, 'platforms' | 'never_listed'>): Hint[] {
  const neverListed = c.never_listed
  const each = c.platforms
    .filter((p) => !(neverListed && p.status === 'init' && p.missing_since === null))
    .map((p) => ({ platform: p.platform, hint: platformStatus(p) }))
  const first = each[0]
  if (first && each.every((e) => e.hint.label === first.hint.label)) return [first.hint]
  return each.map((e) => ({ tone: e.hint.tone, label: `${platformLabel(e.platform)} ${e.hint.label}` }))
}

// ───────────────────────── 拉取状态的文字 ─────────────────────────

/** 「上次拉取」（稿 C「12-07 13:10 · 成功」）：时间和结果；失败时带上连续几次和原因。 */
export function lastSyncText(sync: SyncState | null): { tone: Tone; text: string; error: string } {
  if (!sync || sync.last_attempt_at === 0) return { tone: 'neutral', text: '还没拉取过', error: '' }
  const at = formatShortDateTime(sync.last_attempt_at)
  if (sync.failures > 0) {
    const times = sync.failures > 1 ? `失败（连续 ${sync.failures} 次）` : '失败'
    return { tone: 'bad', text: `${at} · ${times}`, error: sync.last_error }
  }
  return { tone: 'ok', text: `${at} · 成功`, error: '' }
}

/**
 * 「下次拉取」：跳过拉取的、网易上找不到的不再拉；所在的网易账号停用了、没登录、登录失效、检查出错时，
 * 定时拉取不碰它（只拉会话正常的账号，与 flow.Syncer 的 OnlyReady 一致）；定时拉取关着时只能手动；
 * 已经到点的写「等待中」（调度器每分钟看一次）；失败过的说明是重试。
 * account：组件所在的网易账号（要 settings.netease 才拿得到）；拿不到时不看账号。
 */
export function nextSyncText(
  p: Pick<ComponentPlatform, 'skip_sync' | 'missing_since' | 'sync'>,
  settings: Pick<FlowSettings, 'enabled'>,
  now: UnixSeconds,
  account?: Pick<NeteaseAccount, 'is_active' | 'session_state'>,
): string {
  if (p.skip_sync) return '跳过拉取，不再拉流水'
  if (p.missing_since !== null) return '网易作品列表里已经看不到它，不再拉取'
  if (account && !account.is_active) return '网易账号已停用，不再定时拉取'
  if (account?.session_state === 'none') return '网易账号还没登录，定时拉取暂停'
  if (account?.session_state === 'expired') return '网易账号登录已失效，定时拉取暂停'
  if (account?.session_state === 'error') return '网易账号检查出错，定时拉取暂停'
  if (!settings.enabled) return '定时拉取已停用，只能手动拉取'
  const sync = p.sync
  if (!sync || sync.next_due_at === 0 || sync.next_due_at <= now) return '已到时间，排队等待拉取'
  const at = formatShortDateTime(sync.next_due_at)
  return sync.failures > 0 ? `${at}（失败后重试，间隔逐次加倍）` : at
}

/**
 * 「已拉全到」：这个平台最近 62 天里实际拉全到哪天、之后缺几天（拉取状态的 covered_through、recent_missing_days，
 * 写法同拉取计划页）。不看「拉过的范围」：中间没拉全的日子会被它藏起来。
 */
export function syncCoverageText(sync: SyncState | null, now: UnixSeconds): { tone: Tone; text: string } {
  if (!sync) return { tone: 'neutral', text: '跳过拉取' }
  if (sync.last_attempt_at === 0 && sync.covered_through === '') return { tone: 'neutral', text: '还没拉取过' }
  return coverageText(sync, now)
}

/** 拉取间隔一行：「每 30 分钟」加上是不是跟随全局默认。 */
export function intervalText(
  c: Pick<Component, 'sync_interval_minutes'>,
  settings: Pick<FlowSettings, 'default_interval_minutes'>,
): { text: string; following: boolean } {
  if (c.sync_interval_minutes === null) {
    return { text: `每 ${formatMinutes(settings.default_interval_minutes)}`, following: true }
  }
  return { text: `每 ${formatMinutes(c.sync_interval_minutes)}`, following: false }
}

export type ParsedInterval = { ok: true; minutes: number } | { ok: false; error: string }

/** 拉取间隔的输入（分钟，整数）。范围与后端一致：5 分钟到 24 小时。 */
export function parseInterval(text: string): ParsedInterval {
  const s = text
    .trim()
    .replace(/[０-９]/g, (d) => String.fromCharCode(d.charCodeAt(0) - 0xfee0))
    .replace(/\s*分钟$/, '')
  if (s === '') return { ok: false, error: '请填写间隔（分钟）' }
  if (!/^\d+$/.test(s)) return { ok: false, error: '间隔要填整数分钟，例如 60' }
  const minutes = s.length > 5 ? Number.POSITIVE_INFINITY : Number(s)
  if (minutes < MIN_INTERVAL_MINUTES || minutes > MAX_INTERVAL_MINUTES) {
    return { ok: false, error: '拉取间隔应在 5 分钟到 24 小时（1440 分钟）之间' }
  }
  return { ok: true, minutes }
}

// ───────────────────────── 流水的时间范围 ─────────────────────────

export type FlowRange = {
  /** 地址栏 ?range= 的值：结算期写 2026-11，近 90 天写 90d。 */
  value: string
  kind: 'period' | 'recent'
  /** 下拉里的名字。 */
  label: string
  /** 图和说明里的日期：「10-23 至 11-21」。 */
  span: string
  from: Day
  to: Day
  /** 结算期还没结束（数据截至今天）。 */
  open: boolean
  ym: YearMonth | null
}

/** 往前列几个已经结束的结算期。 */
const PAST_PERIODS = 6

function periodRangeOption(ym: YearMonth, today: Day): FlowRange {
  const { start, end } = periodRange(ym)
  const open = today <= end
  const to = open ? today : end
  const label = periodLabel(ym)
  return {
    value: label,
    kind: 'period',
    label: open ? `${label} 结算期（进行中）` : `${label} 结算期`,
    span: open ? `${formatDaySpan(start, to)}（截至今天）` : formatDaySpan(start, end),
    from: start,
    to,
    open,
    ym,
  }
}

/**
 * 时间范围的选项：今天所在的结算期（进行中）、之前的 6 个结算期、近 90 天。
 * 默认是最近一个已经结束的结算期——和总览一样，稿 A、稿 C 在 12-07 看的「本结算期」都是 2026-11。
 */
export function flowRangeOptions(today: Day): FlowRange[] {
  const current = periodOfDay(today)
  const options = [periodRangeOption(current, today)]
  let ym = current
  for (let i = 0; i < PAST_PERIODS; i++) {
    ym = previousMonth(ym)
    options.push(periodRangeOption(ym, today))
  }
  options.push({
    value: '90d',
    kind: 'recent',
    label: '近 90 天',
    span: formatDaySpan(addDays(today, -89), today),
    from: addDays(today, -89),
    to: today,
    open: true,
    ym: null,
  })
  return options
}

/** 默认的时间范围：最近一个已经结束的结算期。 */
export function defaultFlowRange(today: Day): FlowRange {
  return periodRangeOption(previousMonth(periodOfDay(today)), today)
}

/** 地址栏里的值 → 时间范围；不认识的值退回默认。 */
export function resolveFlowRange(value: string | null, today: Day): FlowRange {
  return flowRangeOptions(today).find((o) => o.value === value) ?? defaultFlowRange(today)
}

// ───────────────────────── 本期分得 ─────────────────────────

export type EarnedSummary = { fen: Fen | null; note: string }

/** 去重后用顿号连起来。 */
const unique = (list: readonly string[]) => [...new Set(list)].join('、')

/**
 * 一个组件在一个结算期里分给成员的金额（稿 C「本期分得 ¥ 7,739.16 · 账号 1 到账已录入」）：
 * 已计算的各平台分到的合计；还有没算的平台时说清差在哪（没录入到账 / 录了没算 / 没设比例）。
 * 只有 income.view.all 的人看得到（只看自己的人 earned_fen 一律为 null）。结算期详情不列没设分成的组件：registered 为 false
 * （结算日没有生效的比例）时它不在明细里是因为没设分成，而不是没有流水。
 */
export function componentEarned(
  detail: Pick<PeriodDetail, 'records' | 'accounts' | 'period'>,
  componentId: number,
  today: Day,
  registered = true,
): EarnedSummary {
  if (today <= detail.period.end_day) {
    return { fen: null, note: `进行中 · ${formatMonthDay(detail.period.end_day)} 结束` }
  }
  const records = detail.records.filter((r) => r.component_id === componentId)
  if (records.length === 0) return { fen: null, note: registered ? '无流水' : '未设分成 · 进公账' }
  const multi = new Set(records.map((r) => r.platform)).size > 1
  const label = (r: { account_label: string; platform: Platform }) =>
    multi ? `${r.account_label} ${platformLabel(r.platform)}` : r.account_label

  const frozen = records.filter((r) => r.frozen)
  const earned = frozen.reduce((total, r) => total + (r.earned_fen ?? 0), 0)
  const anyEarned = frozen.some((r) => r.earned_fen !== null)
  const pending = records.filter((r) => !r.frozen)

  if (pending.length === 0) {
    if (!anyEarned) return { fen: null, note: '未设分成 · 进公账' }
    return { fen: earned, note: `${unique(records.map((r) => r.account_label))} 已录入` }
  }
  if (pending.every((r) => r.shares.length === 0)) {
    return { fen: anyEarned ? earned : null, note: '未设分成 · 进公账' }
  }
  const bankOf = (r: { account_id: number; platform: Platform }) =>
    detail.accounts.find((a) => a.account_id === r.account_id && a.platform === r.platform)?.bank_amount_fen ?? null
  const missing = pending.filter((r) => bankOf(r) === null)
  const note =
    missing.length > 0
      ? `${unique(missing.map(label))} 待录入`
      : `${unique(pending.map(label))} 待计算`
  return { fen: anyEarned ? earned : null, note }
}

// ───────────────────────── 立即拉取的结果 ─────────────────────────

/**
 * 「立即拉取」一个组件之后界面上怎么说。kind：
 * - nothing / ok / partial / failed：拉完了（200，或者转到后台后按任务编号查到的结果），按成功、失败的个数；
 * - background：这个网易账号正忙，已转到后台（202），之后按任务编号盯着，结束了再刷新、再说结果；
 * - running：同一个组件已经在拉（409 sync_running），同样盯着那个任务；
 * - unavailable：账号不可用（409 netease_unavailable，或者后台任务的结果里写着没拉的账号），原因原样显示，引导去网易账号页；
 * - error：其余（服务正在退出 503、组件不存在 404、网络、后台任务没做下去……），给出服务端的说明。
 */
export type SyncOutcomeKind = 'nothing' | 'ok' | 'partial' | 'failed' | 'background' | 'running' | 'unavailable' | 'error'

export type SyncOutcome = { kind: SyncOutcomeKind; title: string; description: string }

/** 转到后台（202）时的那一句。 */
export function backgroundStartedOutcome(name: string): SyncOutcome {
  return {
    kind: 'background',
    title: `${name}已转到后台拉取`,
    description: '这个网易账号手上正有别的拉取，它排在后面，等了一会儿还没轮到。拉完后会提示结果，页面上的数字也会自动更新。',
  }
}

/** 拉完了（200）的回答。 */
export function syncResultOutcome(name: string, result: Pick<ComponentSyncResult, 'total' | 'succeeded' | 'failed' | 'errors'>): SyncOutcome {
  if (result.total === 0) {
    return {
      kind: 'nothing',
      title: `${name}没有要拉取的平台`,
      description: '跳过拉取的、网易作品列表里已经看不到的平台都不拉。',
    }
  }
  const reason = `${result.errors[0] ?? '网易开发者平台没有给出原因'}。之后会按计划自动重试，原因也记在「拉取」里。`
  if (result.failed > 0 && result.succeeded > 0) {
    return { kind: 'partial', title: `${name}：${result.succeeded} 个平台拉取成功，${result.failed} 个失败`, description: reason }
  }
  if (result.failed > 0) return { kind: 'failed', title: `${name}拉取失败`, description: reason }
  return {
    kind: 'ok',
    title: `已拉取${name}的流水`,
    description: `${result.succeeded > 1 ? `${result.succeeded} 个平台` : '最近的流水'}都已更新，页面上的数字已经刷新。`,
  }
}

/** 出错的回答（ApiError 的状态码、代号和服务端的说明）。 */
export function syncErrorOutcome(name: string, error: { status: number; code: string; message: string }): SyncOutcome {
  if (error.code === 'netease_unavailable') {
    return { kind: 'unavailable', title: `没能拉取${name}`, description: error.message }
  }
  if (error.code === 'sync_running') {
    return {
      kind: 'running',
      title: `${name}已经在拉取了`,
      description: `${error.message}。拉完后页面上的数字会自动更新。`,
    }
  }
  return { kind: 'error', title: `没能拉取${name}`, description: error.message }
}

/**
 * 后台拉取结束以后按任务编号查到的结果摘要（GET /api/sync/jobs/{id} 的 result）怎么说：整个任务没做下去、被中止、
 * 账号不可用没拉（原因原样给出）、拉完了（同 200 的说法）。查不到结果（服务重启过）时用 backgroundOutcome 按拉取状态推。
 */
export function componentJobOutcome(name: string, result: SyncJobResult): SyncOutcome {
  if (result.error) return { kind: 'error', title: `${name}的后台拉取没能做下去`, description: result.error }
  if (result.aborted) {
    return {
      kind: 'nothing',
      title: `${name}的后台拉取被中止了`,
      description: '服务重启或退出时被打断，没拉完的会在下一轮定时拉取时补上，也可以再拉一次。',
    }
  }
  const unavailable = result.unavailable[0]
  if (unavailable && result.succeeded === 0 && result.failed === 0) {
    return { kind: 'unavailable', title: `没能拉取${name}`, description: unavailable.reason }
  }
  return syncResultOutcome(name, result)
}

/**
 * 后台拉取结束、按编号却查不到结果时（服务重启过，结束了的任务只在内存里留一阵），按刷新后的拉取状态说结果：
 * 要拉的平台里有正在失败的就是失败（带上原因）；都在任务开始之后拉成功了就是成功；都看不出来就只说结束了。
 */
export function backgroundOutcome(
  name: string,
  platforms: readonly Pick<ComponentPlatform, 'skip_sync' | 'missing_since' | 'sync'>[],
  startedAt: UnixSeconds,
): SyncOutcome {
  const pulled = platforms.filter((p) => !p.skip_sync && p.missing_since === null)
  const failing = pulled.filter((p) => (p.sync?.failures ?? 0) > 0 && (p.sync?.last_attempt_at ?? 0) >= startedAt)
  if (failing.length > 0) {
    const reason = failing.find((p) => p.sync?.last_error)?.sync?.last_error ?? '网易开发者平台没有给出原因'
    return {
      kind: failing.length < pulled.length ? 'partial' : 'failed',
      title: `${name}的后台拉取没有全部成功`,
      description: `${reason}。之后会按计划自动重试，原因也记在「拉取」里。`,
    }
  }
  if (pulled.length > 0 && pulled.every((p) => (p.sync?.last_success_at ?? 0) >= startedAt)) {
    return { kind: 'ok', title: `${name}的后台拉取已完成`, description: '最近的流水都已更新，页面上的数字已经刷新。' }
  }
  return {
    kind: 'nothing',
    title: `${name}的后台拉取已结束`,
    description: '没看到新的拉取结果：可能是网易账号这时不可用。可以在「拉取」标签和拉取计划里看详情。',
  }
}
