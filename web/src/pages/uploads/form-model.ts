/*
 * 资料表单里接上网易配置的那几项（form_schema 2）和更新类的提交「现状与对照」——不涉及 React 的部分：键、值怎么比、
 * 怎么写成给人看的字、推荐标签和模组标签的规则（同服务端 internal/submissions 的 rules.go，前端自己算、不解析 409 的 detail）、
 * 现状读到之后怎么和没保存的改动合并、对照哪些项。node --test 直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { Day } from '@/types/common'
import type { IdTitle, SubmissionForm, SubmissionFormOptions, SubmissionNeteaseBase, SubmissionPCOptions, SubmissionTag } from '@/types/submissions'

/** 对照、写成字时用到的现状里的作品（主包、副包、前置组件的名字）。 */
type BaseWorks = Pick<SubmissionNeteaseBase, 'dlc' | 'prerequisites'> | null | undefined

import { addDays, dayOf, startOfDay } from '../../lib/bjtime.ts'
import { formatMonthDay } from '../../lib/format.ts'
import { imageSources, parseRich, serializeRich } from '../../lib/rich-text.ts'

// ───────────────────────── 键 ─────────────────────────

export type TextKey = 'item_name' | 'info' | 'update_summary' | 'review_note' | 'pc_item_name' | 'pc_brief' | 'pc_info'
export type OptionKey = 'sub_type' | 'mod_second_type' | 'mod_version' | 'label_type_list' | 'tags' | 'price_type' | 'price' | 'price_rank' | 'discount' | 'is_original'
/** 同步生成电脑版的那一组（只对手机版 add-ons 起作用）。 */
export type PCKey = 'sync_pc' | 'pc_item_name' | 'pc_sub_type' | 'pc_tags' | 'pc_brief' | 'pc_info'
/** 前置组件与主包 / 副包（只对手机版 add-ons 起作用）。 */
export type DLCKey = 'dlc_type' | 'dlc_master' | 'prerequisite_item_ids'
export type FormKey = TextKey | OptionKey | PCKey | DLCKey

export const TEXT_KEYS: readonly TextKey[] = ['item_name', 'info', 'update_summary', 'review_note', 'pc_item_name', 'pc_brief', 'pc_info']
export const OPTION_KEYS: readonly OptionKey[] = ['sub_type', 'mod_second_type', 'mod_version', 'label_type_list', 'tags', 'price_type', 'price', 'price_rank', 'discount', 'is_original']
export const PC_KEYS: readonly PCKey[] = ['sync_pc', 'pc_item_name', 'pc_sub_type', 'pc_tags', 'pc_brief', 'pc_info']
export const DLC_KEYS: readonly DLCKey[] = ['dlc_type', 'dlc_master', 'prerequisite_item_ids']
export const FORM_KEYS: readonly FormKey[] = [...new Set<FormKey>([...TEXT_KEYS, ...OPTION_KEYS, ...PC_KEYS, ...DLC_KEYS])]

/** 保存时服务端说哪个键的类型不对（400 bad_<键名>）：落到对应的框上。 */
export function fieldOfCode(code: string): FormKey | null {
  if (!code.startsWith('bad_')) return null
  const key = code.slice(4)
  return (FORM_KEYS as readonly string[]).includes(key) ? (key as FormKey) : null
}

/** 模组标签、推荐标签的上限（同服务端 MaxTags、MaxTagRunes、MaxLabels）。 */
export const MAX_TAGS = 20
export const MAX_TAG_CHARS = 20
export const MAX_LABELS = 16

// ───────────────────────── 网易的图片地址 ─────────────────────────

/** 网易文件服务器上能直接显示的图、视频所在的主机（同服务端 submissions.MediaHosts、内容安全策略的 img-src）。 */
export const MEDIA_HOSTS: readonly string[] = ['x19.fp.ps.netease.com']

/** 是网易文件服务器上的地址：https、主机在白名单里、没有端口和用户名、没有空白和反斜杠（同服务端 AllowedMediaURL）。 */
export function isNeteaseMediaUrl(u: string): boolean {
  if (u.length > 2048 || !u.startsWith('https://') || /[\s\\]/.test(u)) return false
  try {
    const p = new URL(u)
    return p.protocol === 'https:' && p.username === '' && p.password === '' && p.port === '' && MEDIA_HOSTS.includes(p.hostname) && u.startsWith(`https://${p.hostname}/`)
  } catch {
    return false
  }
}

/**
 * 详情里认的外部图片地址：这份提交的网易现状正文（手机版的详情、电脑版的介绍）里出现过的网易图片地址（只放开这几个，不放开整个
 * 主机；两个正文共用一份，复制手机版详情到电脑版介绍时原有的图照样认）。
 */
export function baseImageSet(base: Pick<SubmissionNeteaseBase, 'form'> | undefined): ReadonlySet<string> {
  const texts = [base?.form?.info, base?.form?.pc_info].filter((t): t is string => typeof t === 'string')
  return new Set(texts.flatMap((t) => imageSources(t).filter(isNeteaseMediaUrl)))
}

// ───────────────────────── 值的比较 ─────────────────────────

const isTag = (t: unknown): t is SubmissionTag => typeof t === 'object' && t !== null && typeof (t as SubmissionTag).name === 'string'

/** 一份资料里的模组标签（形状不对的项不要）。 */
export function tagsOf(value: unknown): SubmissionTag[] {
  return Array.isArray(value) ? value.filter(isTag) : []
}

/** 一份资料里的推荐标签。 */
export function labelsOf(value: unknown): number[] {
  return Array.isArray(value) ? value.filter((n): n is number => typeof n === 'number' && Number.isInteger(n)) : []
}

/**
 * 比较「改没改」用的写法：详情按收敛后的写法（external 是认的外部图片地址），作品名去掉首尾空白，模组标签只比名字
 * （source 由服务端定），别的按 JSON。没有这个键写成空串。
 */
export function comparable(key: FormKey | 'pri_type', value: unknown, external: ReadonlySet<string> = new Set()): string {
  // 主包 / 副包：没有这个键是不设；前置组件：没有和空数组一样（去重后按原来的先后）
  if (key === 'dlc_type') return typeof value === 'string' && value !== '' ? value : 'off'
  if (key === 'prerequisite_item_ids') return JSON.stringify([...new Set(workIdsOf(value))])
  if (value === undefined || value === null) return ''
  if (key === 'info' || key === 'pc_info') return typeof value === 'string' ? serializeRich(parseRich(value, { external })) : ''
  if (key === 'item_name' || key === 'pc_item_name') return typeof value === 'string' ? value.trim() : ''
  // 开关：没有这个键和关一样（新建按关；更新类没有的键是照网易上的，见 effectiveForm）
  if (key === 'sync_pc') return value === true ? 'true' : ''
  if (key === 'tags') return JSON.stringify(tagsOf(value).map((t) => t.name))
  // 折扣：没有和空数组一样（加了又去掉不算改）；只比四个数
  if (key === 'discount') {
    const spans = discountsOf(value)
    return spans.length === 0 ? '' : JSON.stringify(sortedDiscounts(spans).map((d) => [d.begin_at, d.end_at, d.discount]))
  }
  if (typeof value === 'string') return value
  return JSON.stringify(value)
}

/**
 * 框里显示的资料：更新类的提交里没有的键是「照网易上的」，用网易现状的值（只有现状里有的那些键）；不动就不发这个键。
 * 新建作品、现状还没读到时就是资料本身。
 */
export function effectiveForm(detail: { kind: string; form: SubmissionForm; base?: Pick<SubmissionNeteaseBase, 'form'> }): SubmissionForm {
  const was = detail.kind === 'update' ? detail.base?.form : null
  return was ? { ...was, ...detail.form } : detail.form
}

/**
 * 现状读到之后（服务端预填了没动过的键，revision 加 1）、或者别处改了资料：手上没保存的改动怎么办。
 * 改动和之前看到的服务端的值一样（改了又改回去）的丢掉，让新的值显示出来；真改了的留着，不让服务端的资料盖掉用户正在改的。
 * 没有一处要丢时原样返回（同一个对象）。
 */
export function rebaseEdits<E extends Partial<Record<FormKey, unknown>>>(edits: E, before: SubmissionForm, after: SubmissionForm, external: ReadonlySet<string> = new Set()): E {
  let changed = false
  const out: Partial<Record<FormKey, unknown>> = {}
  for (const [k, v] of Object.entries(edits) as [FormKey, unknown][]) {
    if (v === undefined) continue
    const mine = comparable(k, v, external)
    if (mine === comparable(k, before[k], external) || mine === comparable(k, after[k], external)) {
      changed = true
      continue
    }
    out[k] = v
  }
  return changed ? (out as E) : edits
}

// ───────────────────────── 限时折扣 ─────────────────────────
// 资料的 discount：[{begin_at, end_at, discount, vip_discount}]，最多 options.discount.max_segments 段（internal/submissions 的
// discount.go）。vip_discount 不用传（服务端取同 discount）；空数组是不打折，null 是删掉这个键（更新类里没有这个键是照网易上的）。

/** 编辑中的一段折扣：框里可能还没填全（null）。存进资料的就是它（服务端查形状，400 bad_discount）。 */
export type DiscountDraft = { begin_at: number | null; end_at: number | null; discount: number | null }

const numOrNull = (v: unknown) => (typeof v === 'number' && Number.isSafeInteger(v) ? v : null)

/** 资料里的折扣（形状不对的项不要；数字不是整数的当成没填；vip_discount 不管）。 */
export function discountsOf(value: unknown): DiscountDraft[] {
  if (!Array.isArray(value)) return []
  return value
    .filter((d): d is Record<string, unknown> => typeof d === 'object' && d !== null)
    .map((d) => ({ begin_at: numOrNull(d.begin_at), end_at: numOrNull(d.end_at), discount: numOrNull(d.discount) }))
}

/** 排好的写法（同服务端 encodeDiscounts：按开始、结束、折扣）：比较「改没改」用。 */
const orNeg = (v: number | null) => v ?? -1

function sortedDiscounts(list: readonly DiscountDraft[]): DiscountDraft[] {
  return list.toSorted((a, b) => orNeg(a.begin_at) - orNeg(b.begin_at) || orNeg(a.end_at) - orNeg(b.end_at) || orNeg(a.discount) - orNeg(b.discount))
}

const DIGITS = ['零', '一', '二', '三', '四', '五', '六', '七', '八', '九']

/** 原价的百分数写成几折：60 → 六折，85 → 八五折，99 → 九九折。不是 10–99 的整数时写百分数。 */
export function zheText(discount: number): string {
  if (!Number.isInteger(discount) || discount < 10 || discount > 99) return `${discount}%`
  const tens = DIGITS[Math.floor(discount / 10)] ?? ''
  const units = discount % 10
  return `${tens}${units === 0 ? '' : (DIGITS[units] ?? '')}折`
}

/** 折后价：price × discount ÷ 100 向下取整。 */
export const discountedPrice = (price: number, discount: number) => Math.floor((price * discount) / 100)

/** 一段折扣的起止（北京日期）；没填的为空串。 */
export function discountDays(d: Pick<DiscountDraft, 'begin_at' | 'end_at'>): { from: Day | ''; to: Day | '' } {
  return { from: d.begin_at === null ? '' : dayOf(d.begin_at), to: d.end_at === null ? '' : dayOf(d.end_at) }
}

/** 起止日期（北京日期，空串是没填）写回资料：开始那天 0 点、结束那天 23:59:59。 */
export function discountSpan(from: Day | '', to: Day | '', discount: number | null): DiscountDraft {
  return { begin_at: from ? startOfDay(from) : null, end_at: to ? startOfDay(to) + 86_399 : null, discount }
}

/** 新加的一段（参考实现的默认）：今天到 7 天后，九折。 */
export function newDiscount(today: Day): DiscountDraft {
  return discountSpan(today, addDays(today, 7), 90)
}

/** 一段折扣写成字：「六折 12-20～12-31（360）」；不知道价格时不写折后价。 */
export function discountText(d: DiscountDraft, price?: number): string {
  const { from, to } = discountDays(d)
  const span = from || to ? `${from ? formatMonthDay(from) : '—'}～${to ? formatMonthDay(to) : '—'}` : ''
  const rate = d.discount === null ? '' : zheText(d.discount)
  const after = d.discount !== null && typeof price === 'number' ? `（${discountedPrice(price, d.discount)}）` : ''
  return [rate, `${span}${after}`].filter(Boolean).join(' ')
}

/** 几段折扣写成一项（列表、审批视角的定价里）：第一段，多段时加「等 N 段」。 */
export function discountsText(list: readonly DiscountDraft[], price?: number): string {
  const [first] = sortedDiscounts(list)
  if (!first) return ''
  return list.length > 1 ? `${discountText(first, price)}等 ${list.length} 段` : discountText(first, price)
}

type Rank = SubmissionFormOptions['price_ranks'][number]

/** 能不能打折：钻石定价、选的档位 can_use_discount；能时给出那一档。 */
export function discountRank(form: Pick<SubmissionForm, 'price_type' | 'price_rank'>, options: Pick<SubmissionFormOptions, 'price_ranks'>): Rank | null {
  if (form.price_type !== 'diamond') return null
  const r = options.price_ranks.find((x) => x.rank === form.price_rank)
  return r?.can_use_discount ? r : null
}

/** 折扣的问题：整块的（不能打折）和每一段的短话（贴在那一段上），同服务端 discountProblems 的说法。 */
export type DiscountCheck = { block: string | null; segments: string[][] }

const sameSegment = (a: DiscountDraft, b: DiscountDraft) => a.begin_at === b.begin_at && a.end_at === b.end_at && a.discount === b.discount

/**
 * 照服务端 discountProblems 判（前端能先判的都在这里）：price 是框里的定价（更新类没改的是现状的），base 是现状里的那些段
 * （新建作品为空）——和现状一模一样的段不查、开始日和现状某一段相同的可以在过去；todayBegin 是服务端给的今天 0 点。
 */
export function checkDiscounts(
  list: readonly DiscountDraft[],
  price: Pick<SubmissionForm, 'price_type' | 'price' | 'price_rank'>,
  options: Pick<SubmissionFormOptions, 'price_ranks' | 'discount'>,
  base: readonly DiscountDraft[],
  update: boolean,
): DiscountCheck {
  const none: DiscountCheck = { block: null, segments: list.map(() => []) }
  if (list.length === 0 || price.price_type === undefined) return none
  if (price.price_type === 'free') return { ...none, block: '免费不能打折' }
  if (price.price_type !== 'diamond') return { ...none, block: '只有钻石定价能打折' }
  const tier = options.price_ranks.find((x) => x.rank === price.price_rank)
  if (!tier) return update ? { ...none, block: '这一档不能打折' } : none
  if (!tier.can_use_discount) return { ...none, block: '这一档不能打折' }
  const amount = typeof price.price === 'number' ? price.price : tier.price
  const max = options.discount.max
  const today = options.discount.today_begin_at
  const segments = list.map((): string[] => [])
  const valid = list.map(() => false)
  const onBase = (d: DiscountDraft) => base.some((b) => sameSegment(b, d))
  const note = (i: number, m: string) => {
    const at = segments[i]
    if (at && !at.includes(m)) at.push(m)
  }
  list.forEach((d, i) => {
    if (onBase(d)) {
      valid[i] = true
      return
    }
    if (d.discount === null) note(i, '没填折扣')
    else if (d.discount < tier.min_discount) note(i, `最低 ${tier.min_discount}`)
    else if (d.discount > max) note(i, `最高 ${max}`)
    else if (discountedPrice(amount, d.discount) < tier.min_diamond) note(i, `折后最低 ${tier.min_diamond} 钻石`)
    if (d.begin_at === null || d.end_at === null) note(i, '没填日期')
    else if (d.begin_at > d.end_at) note(i, '开始晚于结束')
    else {
      valid[i] = true
      if (d.end_at < today) note(i, '已经结束')
      else if (d.begin_at < today && !base.some((b) => b.begin_at === d.begin_at)) note(i, '开始早于今天')
    }
  })
  for (let i = 0; i < list.length; i++) {
    for (let j = i + 1; j < list.length; j++) {
      const a = list[i]
      const b = list[j]
      if (!a || !b || !valid[i] || !valid[j] || (onBase(a) && onBase(b))) continue
      if ((a.begin_at ?? 0) <= (b.end_at ?? 0) && (b.begin_at ?? 0) <= (a.end_at ?? 0)) {
        note(i, '时间重叠')
        note(j, '时间重叠')
      }
    }
  }
  return { block: null, segments }
}

/** 有没有问题。 */
export const discountBad = (c: DiscountCheck) => c.block !== null || c.segments.some((s) => s.length > 0)

// ───────────────────────── 写成给人看的字 ─────────────────────────

const titleIn = (items: readonly IdTitle[], id: unknown) => (typeof id === 'number' ? (items.find((x) => x.id === id)?.title ?? `#${id}`) : '')

/** 定价的说法：「钻石 300 · 档位 0」「钻石 600 · 档位 1 · 六折 12-20～12-31（360）等 2 段」「免费」；没有时为空串。 */
export function priceText(form: Pick<SubmissionForm, 'price_type' | 'price' | 'price_rank' | 'discount'>): string {
  const t = form.price_type
  if (t === undefined) return ''
  if (t === 'free') return '免费'
  const head = t === 'diamond' ? '钻石' : t
  const price = typeof form.price === 'number' ? form.price : undefined
  return [
    price !== undefined ? `${head} ${price}` : head,
    typeof form.price_rank === 'number' && t === 'diamond' ? `档位 ${form.price_rank}` : '',
    t === 'diamond' ? discountsText(discountsOf(form.discount), price) : '',
  ]
    .filter(Boolean)
    .join(' · ')
}

/** 一个钻石档位在选项里的写法：「300 钻石」，能打折的写上最低多少。 */
export function rankLabel(r: SubmissionFormOptions['price_ranks'][number]): string {
  return r.can_use_discount && r.min_diamond < r.price ? `${r.price} 钻石（折后不低于 ${r.min_diamond}）` : `${r.price} 钻石`
}

/** 资料里一项的值写成字（对照用）；没有时为空串。base 是网易现状（主包、前置组件已不在候选里时从它取名字）。 */
export function valueText(key: FormKey | 'pri_type' | 'price' | 'dlc', form: SubmissionForm, options: SubmissionFormOptions, base?: BaseWorks): string {
  switch (key) {
    case 'dlc':
    case 'dlc_type':
    case 'dlc_master':
      return dlcText(form, workNames(options, base), base, key === 'dlc_master')
    case 'prerequisite_item_ids': {
      const names = workNames(options, base)
      const ids = workIdsOf(form.prerequisite_item_ids)
      return ids.length === 0 ? '无' : ids.map((id) => workLabel(id, names)).join('、')
    }
    case 'sync_pc':
      return form.sync_pc === undefined ? '' : form.sync_pc ? '开' : '关'
    case 'pc_sub_type':
      return titleIn(options.pc?.sub_types ?? [], form.pc_sub_type)
    case 'pc_tags':
      return labelsOf(form.pc_tags)
        .map((id) => titleIn(options.pc?.tags ?? [], id))
        .join('、')
    case 'sub_type':
      return titleIn(options.sub_types, form.sub_type)
    case 'mod_second_type':
      return titleIn(options.mod_second_types, form.mod_second_type)
    case 'label_type_list':
      return labelsOf(form.label_type_list)
        .map((id) => titleIn(options.label_groups.flatMap((g) => g.items), id))
        .join('、')
    case 'tags':
      return tagsOf(form.tags)
        .map((t) => t.name)
        .join('、')
    case 'is_original':
      return form.is_original === undefined ? '' : form.is_original ? '是' : '否'
    case 'price':
    case 'price_type':
    case 'price_rank':
      return priceText(form)
    case 'discount':
      return discountsText(discountsOf(form.discount), typeof form.price === 'number' ? form.price : undefined)
    case 'pri_type':
      return form.pri_type === 2 ? 'add_ons' : form.pri_type === undefined ? '' : `#${String(form.pri_type)}`
    default: {
      const v = form[key]
      return typeof v === 'string' ? v : v === undefined ? '' : JSON.stringify(v)
    }
  }
}

// ───────────────────────── 推荐标签、模组标签 ─────────────────────────

/** 推荐标签的情况：各组选了几个、合计几个、问题（同服务端 labelProblem 的说法，没有问题时为空）。 */
export function labelState(options: Pick<SubmissionFormOptions, 'label_groups' | 'label_limit'>, ids: readonly number[]) {
  const groupOf = new Map<number, number>()
  for (const g of options.label_groups) for (const it of g.items) groupOf.set(it.id, g.group)
  const seen = new Set<number>()
  const counts = new Map<number, number>()
  const unknown: number[] = []
  let dup = false
  for (const id of ids) {
    if (seen.has(id)) {
      dup = true
      continue
    }
    seen.add(id)
    const g = groupOf.get(id)
    if (g === undefined) unknown.push(id)
    else counts.set(g, (counts.get(g) ?? 0) + 1)
  }
  const problems: string[] = []
  if (unknown.length > 0) problems.push(`${unknown.join('、')} 不在可选的里面`)
  if (dup) problems.push('有重复')
  // 只有玩法、主题两组必选（同服务端）
  for (const g of options.label_groups) {
    if ((g.group === 1 || g.group === 2) && g.items.length > 0 && !counts.get(g.group)) problems.push(`${g.title || `第 ${g.group} 组`}至少选 1 个`)
  }
  const total = seen.size
  if (options.label_limit > 0 && total > options.label_limit) problems.push(`合计最多 ${options.label_limit} 个`)
  return { counts, total, full: options.label_limit > 0 && total >= options.label_limit, problems }
}

/** 加一个模组标签之前先查（同服务端：1–20 个字、没有空白和控制字符、不重名、最多 limit 个——options.tag_limit）；能加时为 null。 */
export function tagProblem(name: string, tags: readonly SubmissionTag[], limit = MAX_TAGS): string | null {
  const max = Math.min(MAX_TAGS, limit > 0 ? limit : MAX_TAGS)
  if (name === '') return '标签不能是空的'
  if (/[\s\p{Cc}]/u.test(name)) return '标签里不能有空白'
  if (Array.from(name).length > MAX_TAG_CHARS) return `标签最多 ${MAX_TAG_CHARS} 个字`
  if (tags.some((t) => t.name === name)) return '已经有这个标签'
  if (tags.length >= max) return `模组标签最多 ${max} 个`
  return null
}

/** 默认标签表里按输入筛出来的候选（不含已经选了的），最多 limit 个；输入为空时给表里的前几个。 */
export function tagSuggestions(table: readonly string[], query: string, chosen: readonly SubmissionTag[], limit = 12): string[] {
  const q = query.trim().toLowerCase()
  const taken = new Set(chosen.map((t) => t.name))
  const out: string[] = []
  for (const t of table) {
    if (taken.has(t) || (q !== '' && !t.toLowerCase().includes(q))) continue
    out.push(t)
    if (out.length >= limit) break
  }
  return out
}

// ───────────────────────── 提交时的检查用到的 ─────────────────────────

/** 新建作品的定价问题（同服务端 priceProblem；没有时为空串）。 */
export function priceProblem(form: SubmissionForm, options: Pick<SubmissionFormOptions, 'price_ranks'>): string {
  if (form.price_type === undefined) return '没选定价方式'
  if (form.price_type === 'free') {
    if (form.price !== undefined && form.price !== 0) return '免费的价格要是 0'
    // 免费不带档位（同服务端）
    return form.price_rank !== undefined ? '免费的不选档位（去掉 price_rank）' : ''
  }
  if (form.price_type !== 'diamond') return '定价方式只能是免费或钻石'
  if (options.price_ranks.length === 0) return ''
  const hit = options.price_ranks.find((r) => r.rank === form.price_rank)
  if (!hit) return '钻石定价要选一个档位'
  if (form.price !== hit.price) return `价格要和档位一致：档位 ${hit.rank} 是 ${hit.price} 钻石`
  return ''
}

// ───────────────────────── 对照 ─────────────────────────

/** 对照的一项：说法、现状、这次（写成字）；long 的（正文）不并排写，给展开。 */
export type FormDiff = { key: FormKey | 'pri_type' | 'price' | 'dlc'; label: string; before: string; after: string; long: boolean }

/** 电脑版那一组的说法（对照、问题汇总、截断的提示）。 */
export const PC_LABEL: Record<PCKey, string> = {
  sync_pc: '同步生成电脑版',
  pc_item_name: '电脑版名称',
  pc_sub_type: '电脑版次类别',
  pc_tags: '电脑版标签',
  pc_brief: '电脑版简介',
  pc_info: '电脑版介绍',
}

const DIFF_KEYS: readonly { key: FormKey | 'pri_type' | 'price' | 'dlc'; label: string; keys: readonly (FormKey | 'pri_type')[] }[] = [
  { key: 'item_name', label: '作品名', keys: ['item_name'] },
  { key: 'info', label: '详情', keys: ['info'] },
  { key: 'pri_type', label: '主类别', keys: ['pri_type'] },
  { key: 'sub_type', label: '次类别', keys: ['sub_type'] },
  { key: 'mod_second_type', label: '模组类别', keys: ['mod_second_type'] },
  { key: 'mod_version', label: 'modAPI 版本', keys: ['mod_version'] },
  { key: 'label_type_list', label: '推荐标签', keys: ['label_type_list'] },
  { key: 'tags', label: '模组标签', keys: ['tags'] },
  { key: 'price', label: '定价', keys: ['price_type', 'price', 'price_rank', 'discount'] },
  { key: 'is_original', label: '是否原创', keys: ['is_original'] },
  { key: 'dlc', label: '主包 / 副包', keys: ['dlc_type', 'dlc_master'] },
  { key: 'prerequisite_item_ids', label: '前置组件', keys: ['prerequisite_item_ids'] },
  ...PC_KEYS.map((k) => ({ key: k, label: PC_LABEL[k], keys: [k] })),
]

/**
 * 资料里和网易现状不一样的项（更新类的提交；现状还没读到时为空）。资料里没有的键是「照网易上的」，不算不一样。
 * external 是认的外部图片地址（比正文时用）。
 */
export function formDiffs(form: SubmissionForm, base: SubmissionNeteaseBase | undefined, options: SubmissionFormOptions, external: ReadonlySet<string> = new Set()): FormDiff[] {
  const was = base?.form
  if (!was) return []
  const out: FormDiff[] = []
  for (const d of DIFF_KEYS) {
    const changed = d.keys.some((k) => form[k] !== undefined && comparable(k as FormKey, form[k], external) !== comparable(k as FormKey, was[k], external))
    if (!changed) continue
    const merged = { ...was, ...Object.fromEntries(d.keys.filter((k) => form[k] !== undefined).map((k) => [k, form[k]])) }
    out.push({
      key: d.key,
      label: d.label,
      before: valueText(d.key, was, options, base),
      after: valueText(d.key, merged, options, base),
      long: d.key === 'info' || d.key === 'pc_info' || d.key === 'pc_brief',
    })
  }
  return out
}

// ───────────────────────── 现状 ─────────────────────────

/** 网易给的时刻原文（2026-12-06T17:10:00.000000+08:00）换成 Unix 秒；认不出来时 null。 */
export function neteaseTime(text: string): number | null {
  if (!text) return null
  const ms = Date.parse(text.replace(/(\.\d{3})\d+/, '$1'))
  return Number.isFinite(ms) ? Math.floor(ms / 1000) : null
}

/** 现状在某个图位上的图（没有时 undefined）。 */
export function baseImageAt(base: SubmissionNeteaseBase | undefined, slot: number) {
  return base?.images.find((x) => x.slot === slot)
}

const TRUNCATED_LABEL: Readonly<Record<string, string>> = { item_name: '作品名', info: '详情', label_type_list: '推荐标签', tags: '模组标签', ...PC_LABEL }

/** 取现状时截过的键怎么写：「现状的详情、模组标签过长，已截断」。 */
export function truncatedText(keys: readonly string[]): string {
  return `现状的${keys.map((k) => TRUNCATED_LABEL[k] ?? k).join('、')}过长，已截断`
}

/** 现状要再等几秒才能要求重读（0：现在就能）。 */
export function refreshWait(base: Pick<SubmissionNeteaseBase, 'refresh_after'>, nowSeconds: number): number {
  return Math.max(0, base.refresh_after - nowSeconds)
}

/** 这份提交接上配置的那几项画不画、画成什么（不支持 / 配置没读到 / 能画）。 */
export function optionsMode(detail: { options: Pick<SubmissionFormOptions, 'supported' | 'status'> }): 'unsupported' | 'pending' | 'failed' | 'ready' {
  if (!detail.options.supported) return 'unsupported'
  return detail.options.status
}

// ───────────────────────── 前置组件与主包 / 副包 ─────────────────────────
//
// 只有手机版 add-ons 的提交有这一组（options.supported）。主包只会从网易现状预填出来（这一版不能由人设、也不能改）；候选出自平台
// 定时读的作品列表，现状里的主包、前置组件即使已经不在候选里，名字也从现状里取。

/** 资料里的作品编号数组（前置组件）：只要字符串。 */
export function workIdsOf(value: unknown): string[] {
  return Array.isArray(value) ? value.filter((x): x is string => typeof x === 'string' && x !== '') : []
}

/** 作品编号 → 名字：候选里的、现状里的主包、副包、前置组件。 */
export function workNames(options: Pick<SubmissionFormOptions, 'prerequisites' | 'dlc_masters'>, base?: BaseWorks): Map<string, string> {
  const names = new Map<string, string>()
  for (const w of base?.prerequisites ?? []) if (w.item_name) names.set(w.item_id, w.item_name)
  for (const w of [base?.dlc?.master, ...(base?.dlc?.slaves ?? [])]) if (w?.item_name) names.set(w.item_id, w.item_name)
  for (const o of [...(options.prerequisites ?? []), ...(options.dlc_masters ?? [])]) if (o.name) names.set(o.item_id, o.name)
  return names
}

/** 一件作品的叫法：有名字写名字，没有时写编号。 */
export function workLabel(id: string, names: ReadonlyMap<string, string>): string {
  return names.get(id) || id
}

/** 作品编号的后几位（候选里次要色那一段）。 */
export function workTail(id: string, n = 4): string {
  return id.length > n ? `…${id.slice(-n)}` : id
}

/** 资料里的主包 / 副包：没有这个键是不设。 */
export function dlcTypeOf(value: unknown): string {
  return typeof value === 'string' && value !== '' ? value : 'off'
}

const DLC_TYPE_LABEL: Readonly<Record<string, string>> = { off: '不设', slave: '副包', master: '主包' }

/**
 * 主包 / 副包写成字：「不设」「副包 · 齿轮工坊」「主包 · 副包 2 个」；onlyMaster 时只写主包的名字（副包时）。
 */
function dlcText(form: SubmissionForm, names: ReadonlyMap<string, string>, base: BaseWorks, onlyMaster: boolean): string {
  const t = dlcTypeOf(form.dlc_type)
  const master = typeof form.dlc_master === 'string' && form.dlc_master ? workLabel(form.dlc_master, names) : ''
  if (onlyMaster) return t === 'slave' ? master : ''
  if (t === 'slave') return master ? `副包 · ${master}` : '副包'
  if (t === 'master') {
    const n = base?.dlc?.type === 'master' ? base.dlc.slaves.length : 0
    return n > 0 ? `主包 · 副包 ${n} 个` : '主包'
  }
  return DLC_TYPE_LABEL[t] ?? t
}

// ───────────────────────── 同步生成电脑版 ─────────────────────────
//
// 只有手机版 add-ons 的提交有 options.pc（别的提交不显示开关和电脑版那一组）。开关显示的状态：资料里有 sync_pc 就用它（更新类
// 没有的键是照网易上的，effectiveForm 已经并进来了），都没有时用 locked_on（网易上已经同步的恒开）。

/** 开关现在是开还是关：value 是框里现在的 sync_pc（没有这个键时 undefined）。 */
export function pcSyncOn(pc: Pick<SubmissionPCOptions, 'locked_on'> | undefined, value: unknown): boolean {
  if (value === true) return true
  if (value === false) return false
  return pc?.locked_on ?? false
}

/**
 * 开关能不能动、不能时的短词：网易上已经同步的恒开、不能关（「已同步」；资料里被别处写成了关时还能打开）；配置没读到、读失败、
 * 网易不允许同步的不能打开（关着时禁用；已经开着的还能关）。on 是开关现在的状态。
 */
export function pcSwitch(pc: SubmissionPCOptions, on: boolean): { locked: boolean; disabled: boolean; reason: string | null } {
  if (pc.locked_on) return { locked: true, disabled: on, reason: null }
  let reason: string | null = null
  if (pc.status === 'pending') reason = '电脑版配置未读到'
  else if (pc.status === 'failed') reason = '电脑版配置读取失败'
  else if (!pc.can_enable) reason = pc.disabled_reason === 'pc_not_allowed' ? '网易不允许同步' : '电脑版配置未读到'
  return { locked: false, disabled: reason !== null && !on, reason }
}

/** 电脑版标签能不能再加：选满 tag_limit 个就不能再加（已有的超过上限时不裁、不报错，只是不能再加；去掉总是可以）。 */
export function pcTagsFull(selected: readonly number[], limit: number): boolean {
  return limit > 0 && new Set(selected).size >= limit
}

/** 电脑版标签的候选：按输入筛（名字包含，不分大小写），选中的排在前面，其余保持配置里的先后。 */
export function pcTagCandidates(tags: readonly IdTitle[], selected: readonly number[], query: string): IdTitle[] {
  const q = query.trim().toLowerCase()
  const on = new Set(selected)
  const hit = tags.filter((t) => q === '' || t.title.toLowerCase().includes(q))
  return [...hit.filter((t) => on.has(t.id)), ...hit.filter((t) => !on.has(t.id))]
}

/** 电脑版的标签差在哪（点过「提交审批」、服务端说 pc_tags 不对时框下那一句）；都没选时为 null（框标红就够了）。 */
export function pcTagsNote(pc: Pick<SubmissionPCOptions, 'tags' | 'tag_limit'>, value: unknown): string | null {
  const ids = labelsOf(value)
  if (ids.length === 0) return null
  if (new Set(ids).size < ids.length) return '有重复'
  if (ids.some((id) => !pc.tags.some((t) => t.id === id))) return '有不可选的'
  if (pc.tag_limit > 0 && ids.length > pc.tag_limit) return `最多 ${pc.tag_limit} 个`
  return null
}

/** 电脑版的主类别（固定 3，不让人选）。 */
export function pcPriTypeText(priType: number): string {
  return priType === 3 ? '功能组件' : `#${priType}`
}

/** 表单配置没读到时那几项的状态。 */
export const OPTIONS_STATUS: Record<'pending' | 'failed', { tone: 'neutral' | 'warn'; label: string }> = {
  pending: { tone: 'neutral', label: '表单配置未读到' },
  failed: { tone: 'warn', label: '表单配置读取失败' },
}
