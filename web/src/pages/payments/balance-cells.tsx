import { cn } from 'cn'

import { Num } from '@/components/app/num'
import { StatusTag } from '@/components/app/status-tag'
import { daysBetween } from '@/lib/bjtime'
import { formatDaysLeft } from '@/lib/format'
import type { Day, Fen } from '@/types/common'
import type { Balance } from '@/types/members'

import { shortDay } from './payments-model'

/**
 * 结余的金额（元，不带 ¥，单位写在表头或标签里）。为负时红字并标「已超付」，不只靠颜色；为正、为 0 照常显示。
 * 打款页、结算期的打款页签都用它。
 */
export function BalanceAmount({ fen, className }: { fen: Fen; className?: string }) {
  if (fen >= 0) return <Num value={fen} kind="fen" className={className} />
  return (
    <span className={cn('inline-flex items-center gap-1.5', className)}>
      <StatusTag status="overpaid" />
      <Num value={fen} kind="fen" negative="bad" />
    </span>
  )
}

/** 「下次打款」：不提醒 / 未打过款 / 日期；临近或已过截止日时是带剩几天的提醒标签。 */
export function NextPayout({ balance, today }: { balance: Balance; today: Day }) {
  if (balance.payout_cycle_days === null) return <span className="text-ink3">不提醒</span>
  if (!balance.next_deadline) return <StatusTag tone="warn">未打过款</StatusTag>
  if (balance.overdue_soon) {
    const days = daysBetween(today, balance.next_deadline)
    return (
      <StatusTag tone={days < 0 ? 'bad' : 'warn'}>{`${shortDay(balance.next_deadline, today)} · ${formatDaysLeft(days)}`}</StatusTag>
    )
  }
  return <span className="text-ink2 tabular-nums">{shortDay(balance.next_deadline, today)}</span>
}

/** 「上次打款」：日期和距今几天；从没打过款的写「未打过款」。 */
export function LastPayment({ balance, today }: { balance: Balance; today: Day }) {
  if (!balance.last_payment_date) return <span className="text-ink3">未打过款</span>
  return (
    <span className="text-ink2 tabular-nums">
      {shortDay(balance.last_payment_date, today)}
      <span className="ml-1.5 text-ink3">{balance.days_since_payment === 0 ? '今天' : `${balance.days_since_payment} 天前`}</span>
    </span>
  )
}
