import type { Day, UnixSeconds } from '@/types/common'
import type { Balance, Member } from '@/types/members'
import type { Payment, PaymentTotals, YearRow } from '@/types/payments'

import { addDays, daysBetween, startOfDay } from '../lib/bjtime.ts'
import { divRound } from '../lib/format.ts'
import { COMPONENTS, shareSetOn } from './components.ts'
import { MEMBERS } from './members.ts'
import { TODAY } from './now.ts'
import { PERIOD_DETAILS } from './periods.ts'

/*
 * 打款记录、结余与年终结算。结余 = 各结算期已计算的应得 − 打款（税前），与 internal/ledger 的 Balances 一致。
 * 打款金额是倒推出来的，让结余正好等于稿 A 的数字：甲 3,920.00、乙 2,864.50、丙 1,728.00、丁 800.00。
 * 示例数据模式下记一笔、删一笔会改这里的内存（刷新页面复原）；校验在 src/api/endpoints/payments.ts。
 */

/** 稿 A「成员结余」的目标值（分）。 */
const BALANCE_TARGETS: Record<number, number> = { 1: 392_000, 2: 286_450, 3: 172_800, 4: 80_000 }

/** 每位成员的两次打款日。乙上次打款是 11-09、周期 30 天，所以 12-09 到期、剩 2 天。 */
const PAYMENT_DAYS: Record<number, readonly [Day, Day]> = {
  1: ['2026-10-13', '2026-11-12'],
  2: ['2026-10-10', '2026-11-09'],
  3: ['2026-10-21', '2026-11-20'],
  4: ['2026-10-16', '2026-11-15'],
}

/** 与 internal/ledger.RemindDaysBefore 一致：距上次打款 ≥ 周期 − 2 天就提醒。 */
const REMIND_DAYS_BEFORE = 2

/** 各结算期已计算的应得合计（period_shares）。year 给了只算这一年（按结算期的年份）的。 */
function earnedOf(memberId: number, year?: number): number {
  let total = 0
  for (const detail of PERIOD_DETAILS) {
    if (year !== undefined && detail.period.year !== year) continue
    for (const share of detail.member_shares) if (share.member_id === memberId) total += share.earned_fen
  }
  return total
}

/** 新的在前：按打款日期、id 倒序（与 ledger.ListPayments 一致）。 */
const newestFirst = (a: Payment, b: Payment) =>
  a.payment_date === b.payment_date ? b.id - a.id : a.payment_date < b.payment_date ? 1 : -1

function buildPayments(): Payment[] {
  const out: Payment[] = []
  for (const member of MEMBERS) {
    const days = PAYMENT_DAYS[member.id]
    const target = BALANCE_TARGETS[member.id]
    if (!days || target === undefined) continue
    const paid = earnedOf(member.id) - target
    // 第一笔取整到元，第二笔补齐
    const first = divRound(paid * 45, 100 * 100) * 100
    const amounts = [first, paid - first]
    days.forEach((day, i) => {
      const amount = amounts[i] ?? 0
      out.push({
        id: out.length + 1,
        member_id: member.id,
        member_name: member.name,
        amount_fen: amount,
        post_tax_fen: member.id === 1 && i === 1 ? divRound(amount * 92, 100) : null,
        payment_date: day,
        notes: i === 0 ? '2026-09 结算期分成' : '2026-10 结算期分成',
        created_at: startOfDay(day) + 20 * 3600,
      })
    })
  }
  // 成员己：一笔预支（没有应得、也不在分成比例里，只有打款）
  out.push({
    id: out.length + 1,
    member_id: 6,
    member_name: '成员己',
    amount_fen: 50_000,
    post_tax_fen: null,
    payment_date: '2026-11-25',
    notes: '预支',
    created_at: startOfDay('2026-11-25') + 15 * 3600,
  })
  return out.toSorted(newestFirst)
}

const payments: Payment[] = buildPayments()

/** 全部打款记录，新的在前（只读视图；写操作见下面的函数）。 */
export const PAYMENTS: readonly Payment[] = payments

/** 一组打款的合计（ledger.SumPayments）：笔数、税前合计（冲正照减）、填了税后的那些笔的税后合计、没填税后的笔数。 */
export function paymentTotals(list: readonly Payment[]): PaymentTotals {
  const totals: PaymentTotals = { count: list.length, amount_fen: 0, post_tax_fen: 0, post_tax_missing: 0 }
  for (const p of list) {
    totals.amount_fen += p.amount_fen
    if (p.post_tax_fen === null) totals.post_tax_missing++
    else totals.post_tax_fen += p.post_tax_fen
  }
  return totals
}

/** 还在某个组件今天生效的分成比例里（停用了也照样在分钱）。 */
function inCurrentShares(memberId: number): boolean {
  return COMPONENTS.some((c) => shareSetOn(c.id, TODAY)?.entries.some((e) => e.member_id === memberId) ?? false)
}

/** 一位成员的账目（ledger.Balances 的一行），不论在职与否。「上次打款」只看正数的打款（冲正不算）。 */
export function balanceOf(member: Member): Balance {
  const mine = payments.filter((p) => p.member_id === member.id)
  const earned = earnedOf(member.id)
  const paid = mine.reduce((a, p) => a + p.amount_fen, 0)
  const last = mine.filter((p) => p.amount_fen > 0).map((p) => p.payment_date).reduce<Day>((a, d) => (d > a ? d : a), '')
  const cycle = member.payout_cycle_days
  const daysSince = last ? daysBetween(last, TODAY) : 0
  return {
    member_id: member.id,
    name: member.name,
    is_active: member.is_active,
    earned_fen: earned,
    paid_fen: paid,
    balance_fen: earned - paid,
    last_payment_date: last,
    days_since_payment: daysSince,
    next_deadline: last && cycle !== null ? addDays(last, cycle) : '',
    payout_cycle_days: cycle,
    overdue_soon: cycle !== null && (last === '' || daysSince >= cycle - REMIND_DAYS_BEFORE),
    in_current_shares: inCurrentShares(member.id),
  }
}

const balances: Balance[] = []

/**
 * 结余列表（balance.view.all 看到的名单），按 id：在职成员，以及结余不为 0、或还在某个组件今天生效的比例里的已停用成员
 * （ledger.Balances）。只读视图；打款、成员、结算期变了之后调用 refreshBalances 就地更新。
 */
export const BALANCES: readonly Balance[] = balances

/** 按现在的成员、打款和各结算期的应得重算结余（就地更新 BALANCES，总览的待处理也读它）。 */
export function refreshBalances(): void {
  const list = MEMBERS.map(balanceOf).filter((b) => b.is_active || b.balance_fen !== 0 || b.in_current_shares)
  balances.splice(0, balances.length, ...list)
}

refreshBalances()

type PaymentFields = Pick<Payment, 'member_id' | 'member_name' | 'amount_fen' | 'post_tax_fen' | 'payment_date' | 'notes'>

/**
 * 带请求编号记下的打款：编号 → 当时记下的那一笔和它的内容（ledger.CreatePayment 的防重复提交，payment_requests）。
 * 打款删了这一条还在。
 */
const byRequestId = new Map<string, { payment_id: number; fields: Omit<PaymentFields, 'member_name'> }>()

/**
 * 同一个请求编号再来一次：内容不一样时返回 'conflict'；一样、那一笔还在时返回它，已经删了时返回 'deleted'；没用过返回 null。
 */
export function paymentByRequestId(
  requestId: string,
  input: Omit<PaymentFields, 'member_name'>,
): Payment | 'conflict' | 'deleted' | null {
  const recorded = byRequestId.get(requestId)
  if (recorded === undefined) return null
  // 编号和当时记下的内容独立保留（payment_requests）：打款删了，这一条还在
  const same =
    recorded.fields.member_id === input.member_id &&
    recorded.fields.amount_fen === input.amount_fen &&
    recorded.fields.post_tax_fen === input.post_tax_fen &&
    recorded.fields.payment_date === input.payment_date &&
    recorded.fields.notes === input.notes
  if (!same) return 'conflict'
  return payments.find((p) => p.id === recorded.payment_id) ?? 'deleted'
}

/** 记一笔打款（调用方先校验），返回新记录。带了请求编号的记下来，重复提交时认得出。 */
export function addPayment(input: PaymentFields, createdAt: UnixSeconds, requestId = ''): Payment {
  const payment: Payment = { ...input, id: Math.max(0, ...payments.map((p) => p.id)) + 1, created_at: createdAt }
  payments.push(payment)
  payments.sort(newestFirst)
  if (requestId) {
    const { member_id, amount_fen, post_tax_fen, payment_date, notes } = input
    byRequestId.set(requestId, { payment_id: payment.id, fields: { member_id, amount_fen, post_tax_fen, payment_date, notes } })
  }
  refreshBalances()
  return payment
}

/** 删除一笔打款，返回被删的记录；不存在时返回 undefined。 */
export function removePayment(id: number): Payment | undefined {
  const index = payments.findIndex((p) => p.id === id)
  const [removed] = index >= 0 ? payments.splice(index, 1) : []
  refreshBalances()
  return removed
}

/**
 * 把打款合计依次抵扣到各期的应得上（从早到晚），返回每一期算作已付的金额（ledger.allocate）：
 * 应得为负的一期算作已付等于它的应得、未付为 0，并拿去抵其它期；应得为正的从早到晚用「打款合计（不是正数时当作 0）
 * + 各负数期的绝对值」依次抵；应得为 0 的已付 0。多付的部分不记到任何一期上。
 */
export function allocate(earned: readonly number[], paid: number): number[] {
  let left = Math.max(paid, 0)
  for (const e of earned) if (e < 0) left -= e
  return earned.map((e) => {
    if (e < 0) return e
    if (e > 0 && left > 0) {
      const take = Math.min(e, left)
      left -= take
      return take
    }
    return 0
  })
}

/** 一位成员在各结算期的已付、未付（ledger.Payouts）：结算期 id → {paid, unpaid}。 */
export function payoutsOf(memberId: number): Map<number, { paid: number; unpaid: number }> {
  const rows = PERIOD_DETAILS.flatMap((d) => {
    const share = d.member_shares.find((s) => s.member_id === memberId)
    return share ? [{ period: d.period, earned: share.earned_fen }] : []
  }).toSorted((a, b) => a.period.year - b.period.year || a.period.month - b.period.month)
  const paid = payments.filter((p) => p.member_id === memberId).reduce((a, p) => a + p.amount_fen, 0)
  const allocated = allocate(
    rows.map((r) => r.earned),
    paid,
  )
  return new Map(rows.map((r, i) => [r.period.id, { paid: allocated[i] ?? 0, unpaid: r.earned - (allocated[i] ?? 0) }]))
}

/**
 * 年终结算（ledger.YearEnd）：应得是这一年各结算期（按结算期的年份）的，已付是打款日期在这一年内的。
 * memberId 为 null 时列出全部在职成员，以及这一年有过应得或打款的已停用成员；否则只列这一位。
 */
export function yearEnd(year: number, memberId: number | null): YearRow[] {
  const from = `${String(year).padStart(4, '0')}-01-01`
  const to = `${String(year + 1).padStart(4, '0')}-01-01`
  const rows: YearRow[] = []
  for (const m of MEMBERS) {
    if (memberId !== null && m.id !== memberId) continue
    const earned = earnedOf(m.id, year)
    const paid = payments
      .filter((p) => p.member_id === m.id && p.payment_date >= from && p.payment_date < to)
      .reduce((a, p) => a + p.amount_fen, 0)
    if (memberId === null && !m.is_active && earned === 0 && paid === 0) continue
    rows.push({ member_id: m.id, name: m.name, is_active: m.is_active, earned_fen: earned, paid_fen: paid, surplus_fen: earned - paid })
  }
  return rows
}
