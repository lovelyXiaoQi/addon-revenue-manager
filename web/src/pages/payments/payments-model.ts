/*
 * 打款页的纯逻辑：地址栏里的筛选和页码、分页、年份下拉、记一笔打款的表单检查与核对提示、请求编号、服务端错误的落点、
 * 结余的写法。本文件只用相对路径 + .ts 导入运行时代码，node --test 可以直接加载。
 */
import type { Day, Fen } from '@/types/common'
import type { Balance, Member } from '@/types/members'
import type { Payment, PaymentInput, PaymentTotals } from '@/types/payments'

import { addDays, daysBetween, isDay } from '../../lib/bjtime.ts'
import { formatFen, formatInteger, formatMonthDay, formatYuan, parseYuan } from '../../lib/format.ts'

/** 一页多少笔。 */
export const PAGE_SIZE = 20
/** 金额上限（与 ledger 的 maxFen 一致）：绝对值小于 10 亿元。 */
export const MAX_PAYMENT_FEN = 100_000_000_000
/** 备注最多多少个字（ledger.CreatePayment）。 */
export const MAX_PAYMENT_NOTES = 500
/** 打款日期的范围（ledger.CreatePayment）：不早于 2000-01-01，不晚于今天之后 7 天。 */
export const EARLIEST_PAYMENT_DAY = '2000-01-01'
const PAYMENT_DAYS_AHEAD = 7

/** 打款日期最晚能填哪天（今天之后 7 天，北京日期）。 */
export function latestPaymentDay(today: Day): Day {
  return addDays(today, PAYMENT_DAYS_AHEAD)
}

// ───────────────────────── 地址栏 ─────────────────────────

export type PaymentsView = {
  /** 只看这位成员的；null = 全部。待处理事项「记一笔打款」链过来时带着 ?member=。 */
  member: number | null
  /** 只看这一年（按打款日期）；null = 全部年份。 */
  year: number | null
  /** 第几页，从 1 开始。 */
  page: number
}

const positiveInt = (value: string | null): number | null => {
  if (value === null || !/^\d+$/.test(value)) return null
  const n = Number(value)
  return Number.isSafeInteger(n) && n > 0 ? n : null
}

export function readPaymentsView(params: URLSearchParams): PaymentsView {
  const year = positiveInt(params.get('year'))
  return {
    member: positiveInt(params.get('member')),
    // 只挡明显写错的年份（1000–2100 以外）
    year: year !== null && year >= 1000 && year <= 2100 ? year : null,
    page: positiveInt(params.get('page')) ?? 1,
  }
}

/** 写回地址栏：换了成员或年份就回到第 1 页；默认值（全部、第 1 页）不写。 */
export function writePaymentsView(prev: URLSearchParams, change: Partial<PaymentsView>): URLSearchParams {
  const next = new URLSearchParams(prev)
  const set = (key: string, value: number | null) => (value === null ? next.delete(key) : next.set(key, String(value)))
  if (change.member !== undefined) set('member', change.member)
  if (change.year !== undefined) set('year', change.year)
  if (change.member !== undefined || change.year !== undefined) next.delete('page')
  if (change.page !== undefined) set('page', change.page > 1 ? change.page : null)
  return next
}

/**
 * 年份下拉：以实际的数据为准（GET /api/years：有结算期或打款的年份，只能看自己的人只有和自己有关的），加上今年，新的在前；
 * 还没取到时只有今年。地址里是别的年份时也列上（链接里带过来的）。打款日期最晚可以是今天之后 7 天，所以跨年前几天也可能有明年的。
 */
export function paymentYearOptions(years: readonly number[] | null, today: Day, selected: number | null): number[] {
  const set = new Set([...(years ?? []), Number(today.slice(0, 4))])
  if (selected !== null) set.add(selected)
  return [...set].toSorted((a, b) => b - a)
}

// ───────────────────────── 分页 ─────────────────────────

export type PageInfo = {
  /** 这一页是第几笔到第几笔（从 1 数）；没有记录时都是 0。 */
  first: number
  last: number
  pages: number
  hasPrev: boolean
  hasNext: boolean
}

/** 第 page 页（已经用 clampPage 收进范围）的位置。 */
export function pageInfo(page: number, total: number, size = PAGE_SIZE): PageInfo {
  const pages = Math.max(1, Math.ceil(total / size))
  const first = total === 0 ? 0 : (page - 1) * size + 1
  const last = Math.min(page * size, total)
  return { first, last, pages, hasPrev: page > 1, hasNext: page * size < total }
}

/** 页码超出了（例如删掉最后一页的最后一笔）时该去的页。 */
export function clampPage(page: number, total: number, size = PAGE_SIZE): number {
  return Math.min(page, Math.max(1, Math.ceil(total / size)))
}

// ───────────────────────── 打款记录的排序 ─────────────────────────
/*
 * 接口按打款日期倒序（同一天后记的在前）一页页给。按这个先后看时照常一页页要；按别的列排时先把符合条件的全部取回来
 * （api/queries/payments.ts 的 useAllPayments），排好再按 PAGE_SIZE 分页：排的是全部记录，不是眼前这一页。
 */

export type PaymentSortKey = 'date' | 'member' | 'amount' | 'postTax' | 'created'

/** 名字第一次点升序，日期、金额、时间第一次点降序。 */
export const PAYMENT_SORT_COLUMNS = { date: 'desc', member: 'asc', amount: 'desc', postTax: 'desc', created: 'desc' } as const

/** 页面默认的先后（就是接口的先后）。 */
export const PAYMENT_DEFAULT_SORT = { key: 'date', dir: 'desc' } as const satisfies { key: PaymentSortKey; dir: 'asc' | 'desc' }

/** 是不是接口自己的先后（打款日期倒序）：是的话照常按页向接口要。 */
export function serverOrdered(sort: { key: PaymentSortKey; dir: 'asc' | 'desc' } | null): boolean {
  return sort === null || (sort.key === PAYMENT_DEFAULT_SORT.key && sort.dir === PAYMENT_DEFAULT_SORT.dir)
}

/** 一笔打款在某一列上用来比较的值：没填税后的是空值（不论升降都排在最后）。日期同一天的按记录编号定先后。 */
export function paymentSortValue(p: Payment, key: PaymentSortKey): string | number | null {
  switch (key) {
    case 'date':
      return p.payment_date
    case 'member':
      return p.member_name
    case 'amount':
      return p.amount_fen
    case 'postTax':
      return p.post_tax_fen
    case 'created':
      return p.created_at
  }
}

/** 排好的全部记录里的第 page 页。 */
export function slicePage<T>(rows: readonly T[], page: number, size = PAGE_SIZE): T[] {
  return rows.slice((page - 1) * size, page * size)
}

// ───────────────────────── 记一笔打款 ─────────────────────────

export type PaymentDraft = {
  member: number | null
  /** 税前金额，用户输入的元。 */
  amount: string
  /** 税后金额（元），可以不填。 */
  postTax: string
  date: string
  notes: string
}

export type DraftField = 'member' | 'amount' | 'postTax' | 'date' | 'notes'
export type DraftErrors = Partial<Record<DraftField, string>>

function parseAmount(input: string, what: string): { fen: Fen } | { error: string } {
  const fen = parseYuan(input)
  if (fen === null) return { error: `${what}格式应为 2864.50，最多两位小数` }
  if (Math.abs(fen) >= MAX_PAYMENT_FEN) return { error: `${what}超出上限 ${formatFen(MAX_PAYMENT_FEN - 1)}` }
  return { fen }
}

/**
 * 检查表单，通过时给出请求体（备注去掉首尾空白，税后不填是 null）。打款日期的范围与服务端相同：
 * 2000-01-01 到今天之后 7 天（填错一位年份的挡在这里，不用等服务端说）。
 */
export function checkDraft(draft: PaymentDraft, today: Day): { ok: true; input: PaymentInput } | { ok: false; errors: DraftErrors } {
  const errors: DraftErrors = {}
  if (draft.member === null) errors.member = '请选择成员'

  let amount: Fen | null = null
  if (draft.amount.trim() === '') errors.amount = '请填写税前金额'
  else {
    const parsed = parseAmount(draft.amount, '金额')
    if ('error' in parsed) errors.amount = parsed.error
    else if (parsed.fen === 0) errors.amount = '金额不能为 0'
    else amount = parsed.fen
  }

  let postTax: Fen | null = null
  if (draft.postTax.trim() !== '') {
    const parsed = parseAmount(draft.postTax, '税后金额')
    if ('error' in parsed) errors.postTax = parsed.error
    else postTax = parsed.fen
  }

  const latest = latestPaymentDay(today)
  if (!isDay(draft.date)) errors.date = '请选择打款日期'
  else if (draft.date < EARLIEST_PAYMENT_DAY || draft.date > latest) {
    errors.date = `应在 ${EARLIEST_PAYMENT_DAY} 至 ${latest} 之间`
  }
  const notes = draft.notes.trim()
  const over = [...notes].length - MAX_PAYMENT_NOTES
  if (over > 0) errors.notes = `最多 ${MAX_PAYMENT_NOTES} 字，超出 ${over} 字`

  if (Object.keys(errors).length > 0 || draft.member === null || amount === null) return { ok: false, errors }
  return { ok: true, input: { member_id: draft.member, amount_fen: amount, post_tax_fen: postTax, payment_date: draft.date, notes } }
}

/**
 * 核对这一步要特别提醒的事（不拦着，只是让人看清楚），每条是一个事实：记完超付多少、日期在今天之后或者 90 天以前、
 * 给已停用的成员打款、税后比税前多。冲正不在这里：核对格的金额行标「冲正」，结余前后写在同一格里。
 */
export function reviewWarnings(
  input: PaymentInput,
  context: { today: Day; member: Pick<Member, 'name' | 'is_active'> | undefined; balance: Pick<Balance, 'balance_fen'> | undefined },
): string[] {
  const out: string[] = []
  const { today, member, balance } = context
  if (input.amount_fen > 0 && balance && input.amount_fen > balance.balance_fen) {
    out.push(`记下后超付 ${formatFen(input.amount_fen - balance.balance_fen)}`)
  }
  if (input.payment_date > today) out.push('打款日期晚于今天')
  else {
    const ago = daysBetween(input.payment_date, today)
    if (ago > 90) out.push(`打款日期在 ${formatInteger(ago)} 天前`)
  }
  if (member && !member.is_active) out.push(`${member.name}已停用`)
  const postTax = input.post_tax_fen ?? null
  if (postTax !== null && input.amount_fen > 0 && postTax > input.amount_fen) out.push('税后高于税前')
  return out
}

/**
 * 「记一笔」的请求编号（POST /api/payments 的 request_id）：每次打开对话框生成一个新的，同一次提交失败后重试用同一个，
 * 服务端靠它认出重复提交（网络重试、连点）只记一笔。1–64 个字母、数字或 -_.:；不用 crypto.randomUUID（只在 HTTPS 下有）。
 */
export function newRequestId(fill: (bytes: Uint8Array<ArrayBuffer>) => void = (b) => void crypto.getRandomValues(b)): string {
  const bytes = new Uint8Array(16)
  fill(bytes)
  return `pay-${[...bytes].map((b) => b.toString(16).padStart(2, '0')).join('')}`
}

/**
 * 服务端的错误落到哪里：金额、日期、备注、成员不存在回到表单对应的格子下面；request_id_conflict（这个编号记过另一笔）、
 * payment_deleted（这个编号记过的那一笔已经删了）同一种处理：写服务端原话，提供「作为另一笔登记」（换新编号）；
 * 连不上、服务器出错时不知道记下了没有（unknown），可以原样重试（同一个编号只会记一笔）；其余写在对话框底部。
 */
export function paymentErrorTarget(code: string, status: number): DraftField | 'conflict' | 'unknown' | 'form' {
  switch (code) {
    case 'bad_amount':
      return 'amount'
    case 'bad_date':
      return 'date'
    case 'bad_notes':
      return 'notes'
    case 'not_found':
      return 'member'
    case 'request_id_conflict':
    case 'payment_deleted':
      return 'conflict'
  }
  if (status === 0 || status >= 500) return 'unknown'
  return 'form'
}

/**
 * 一组打款的合计（接口的 totals，不受分页影响）：「税前 ¥… · 税后 ¥…（N 笔未填税后）」。
 * 一笔税后都没填时不写税后合计（写 ¥0.00 会被看成税后是 0）。
 */
export function paymentTotalsText(totals: PaymentTotals): string {
  const parts = [`税前 ${formatFen(totals.amount_fen)}`]
  const postTax = postTaxTotal(totals)
  if (postTax !== null) parts.push(`税后 ${formatFen(postTax.fen)}${postTax.missing > 0 ? `（${formatInteger(postTax.missing)} 笔未填税后）` : ''}`)
  return parts.join(' · ')
}

/** 税后合计：一笔税后都没填时是 null（不写 0，免得看成税后是 0）；missing 是没填税后的笔数。 */
export function postTaxTotal(totals: PaymentTotals): { fen: Fen; missing: number } | null {
  if (totals.post_tax_missing >= totals.count) return null
  return { fen: totals.post_tax_fen, missing: totals.post_tax_missing }
}

/** 删除一笔打款的后果：删正数的一笔结余增加，删冲正（负数）结余减少。 */
export function deletePaymentEffect(payment: Pick<Payment, 'member_name' | 'amount_fen'>): string {
  const direction = payment.amount_fen > 0 ? '增加' : '减少'
  return `删除这笔记录后，${payment.member_name}的结余将${direction} ${formatYuan(Math.abs(payment.amount_fen))} 元。`
}

// ───────────────────────── 结余 ─────────────────────────

/** 上次打款、下次打款的日期：今年的只写月日（"12-16"），别的年份写全（"2025-01-09"），免得把一年多以前的看成今年的。 */
export function shortDay(day: Day, today: Day): string {
  return day.slice(0, 4) === today.slice(0, 4) ? formatMonthDay(day) : day
}

/** 结余的状态：为负是多打了，为 0 是结清了，为正是还欠着。 */
export function balanceState(fen: Fen): 'over' | 'settled' | 'owed' {
  if (fen < 0) return 'over'
  return fen === 0 ? 'settled' : 'owed'
}

/** 结余列表里的已停用成员为什么还在：还有结余（欠他、或超付），或者还在某个组件当前的分成比例里。 */
export function inactiveReason(balance: Pick<Balance, 'is_active' | 'balance_fen' | 'in_current_shares'>): string | null {
  if (balance.is_active) return null
  const reasons = ['已停用']
  if (balance.balance_fen > 0) reasons.push('有结余')
  else if (balance.balance_fen < 0) reasons.push('超付未扣回')
  if (balance.in_current_shares) reasons.push('在分成比例中')
  return reasons.join(' · ')
}

// ───────────────────────── 结余表的排序 ─────────────────────────

export type BalanceSortKey = 'name' | 'earned' | 'paid' | 'balance' | 'last' | 'next'

/** 成员结余能排的列（总览的「成员结余」只有成员、结余、下次打款三列，传进来的列少一些）。 */
export const BALANCE_COLUMNS = { name: 'asc', earned: 'desc', paid: 'desc', balance: 'desc', last: 'desc', next: 'desc' } as const

/** 成员结余一行的值：上次打款按日期（没打过的是空值）；下次打款按截止日（不提醒、还没打过款的是空值）。 */
export function balanceSortValue(b: Balance, key: BalanceSortKey): string | number | null {
  switch (key) {
    case 'name':
      return b.name
    case 'earned':
      return b.earned_fen
    case 'paid':
      return b.paid_fen
    case 'balance':
      return b.balance_fen
    case 'last':
      return b.last_payment_date || null
    case 'next':
      return b.payout_cycle_days === null || !b.next_deadline ? null : b.next_deadline
  }
}
