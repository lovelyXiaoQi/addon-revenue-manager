/*
 * 账号名下未了结的新建：不涉及 React 的部分——多久了怎么写、不能了结的原因的短词、哪些原因两种了结都有、认法的标签、能选中的作品
 * （同名的在前）。node --test 直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { SendCheckItem, UncertainBlocker, UncertainCreate } from '@/types/submissions'

export type Tone = 'neutral' | 'ok' | 'warn' | 'bad'

/** 离第一次写多久：「12 分钟」「5 小时 20 分钟」「3 天 2 小时」。 */
export function ageText(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds))
  const m = Math.floor(s / 60)
  if (m < 60) return `${m} 分钟`
  const h = Math.floor(m / 60)
  if (h < 24) return m % 60 === 0 ? `${h} 小时` : `${h} 小时 ${m % 60} 分钟`
  const d = Math.floor(h / 24)
  return h % 24 === 0 ? `${d} 天` : `${d} 天 ${h % 24} 小时`
}

const BLOCKS: Readonly<Record<string, string>> = {
  already_resolved: '已了结',
  submission_open: '那份提交还没定结论',
  resolve_too_soon: '未满 24 小时',
  list_incomplete: '作品列表不完整',
  same_name_found: '有同名的新作品，可能是那次建成的：只能选中它',
  same_found: '认出了那次建成的作品：只能选中它',
  nothing_found: '没有能选的作品',
}

/** 不能了结的原因的短词；不认识的原样。 */
export function blockLabel(code: string): string {
  return BLOCKS[code] ?? code
}

/** 两种了结都有的原因摆一行，各自的摆在各自那一行。 */
export function splitBlockers(item: Pick<UncertainCreate, 'can' | 'blockers'>): { common: UncertainBlocker[]; notCreated: UncertainBlocker[]; matched: UncertainBlocker[] } {
  const nc = item.can.not_created ? [] : item.blockers.not_created
  const mt = item.can.matched ? [] : item.blockers.matched
  const both = new Set(nc.filter((b) => mt.some((x) => x.code === b.code)).map((b) => b.code))
  return { common: nc.filter((b) => both.has(b.code)), notCreated: nc.filter((b) => !both.has(b.code)), matched: mt.filter((b) => !both.has(b.code)) }
}

/** 平台认的结果：就是它（凭文件地址）、可能是它（只凭资源包 md5：也可能是有人用同一个资源包另建的）、认不出、不是它（平台自己发过的）。 */
export function matchTag(match: string, by = ''): { tone: Tone; label: string } {
  if (match === 'same' && by === 'md5') return { tone: 'warn', label: '可能是它' }
  if (match === 'same') return { tone: 'ok', label: '就是它' }
  if (match === 'different') return { tone: 'neutral', label: '不是它' }
  return { tone: 'warn', label: '认不出' }
}

const rank = (x: SendCheckItem) => (x.same_name ? 0 : x.match === 'same' ? 1 : 2)

/** 基线之后新出现的作品：同名的在前，其次就是它的，别的照原来的先后。 */
export function orderedFound(found: readonly SendCheckItem[]): SendCheckItem[] {
  return found.map((x, i) => ({ x, i })).toSorted((a, b) => rank(a.x) - rank(b.x) || a.i - b.i).map(({ x }) => x)
}

/** 「就是这一件」能选的（不是平台自己发过的），同名的在前。 */
export function selectableFound(found: readonly SendCheckItem[]): SendCheckItem[] {
  return orderedFound(found).filter((x) => x.match !== 'different')
}

/** 凭文件地址认出了那次建成的作品（同 recognized，b119）：有它时只能选它，别的（含只凭资源包 md5 的）都不能选。 */
const urlMatched = (found: readonly SendCheckItem[]) => found.find((x) => x.match === 'same' && x.match_by !== 'md5') ?? null

/** 「就是这一件」里这一件不能选的短词：已经凭文件地址认出了另一件；能选时空串。 */
export function choiceBlock(found: readonly SendCheckItem[], x: Pick<SendCheckItem, 'item_id'>): string {
  const url = urlMatched(found)
  return url && url.item_id !== x.item_id ? '已凭地址认出另一件' : ''
}

/** 「就是这一件」默认选哪件：凭地址认出来的那件；没有时同名的、就是它的优先；没有能选的时 null。 */
export function defaultPick(found: readonly SendCheckItem[]): string | null {
  return urlMatched(found)?.item_id ?? selectableFound(found)[0]?.item_id ?? null
}

/**
 * 「就是这一件」选中一件时的门槛：认出来的、或同名的直接能选；别的要勾确认（confirmed_same_work），并且离最后一次写满 24 小时
 * （resolvable_at）、这次读到的作品列表完整。after 是最早能选的时刻。只凭资源包 md5 认出来的（可能是另建的）另要勾「在网易的网页上
 * 看过，确实是那次建的」（needsPlatform，confirmed_platform_created）。
 */
export function matchGate(
  chosen: Pick<SendCheckItem, 'match' | 'same_name' | 'match_by'>,
  item: Pick<UncertainCreate, 'resolvable_at'>,
  listComplete: boolean,
  now: number,
): { needsConfirm: boolean; needsPlatform: boolean; tooSoon: boolean; allowed: boolean; after: number } {
  const direct = chosen.match === 'same' || chosen.same_name
  const tooSoon = !direct && now < item.resolvable_at
  return { needsConfirm: !direct, needsPlatform: chosen.match === 'same' && chosen.match_by === 'md5', tooSoon, allowed: direct || (!tooSoon && listComplete), after: item.resolvable_at }
}

/** 不能了结成没建成的 same_found：有凭地址认出来的照旧（只能选它）；只凭资源包 md5 的另说（一件、几件）。 */
export function sameFoundLabel(found: readonly Pick<SendCheckItem, 'match' | 'match_by'>[]): string {
  const same = found.filter((x) => x.match === 'same')
  if (same.length === 0 || same.some((x) => x.match_by !== 'md5')) return blockLabel('same_found')
  return same.length > 1 ? `有 ${same.length} 件只凭资源包 md5 认出来的：确认后选中一件` : '有只凭资源包 md5 认出来的：确认后选中它'
}

/** 作品列表里的建立时刻原文（2026-12-07T04:21:07.512000+00:00）→ Unix 秒；空的、认不出时 null。 */
export function createTimeOf(raw: string): number | null {
  if (!raw) return null
  const ms = Date.parse(raw.replace(/(\.\d{3})\d+/, '$1'))
  return Number.isFinite(ms) ? Math.floor(ms / 1000) : null
}
