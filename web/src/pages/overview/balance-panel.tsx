import { Suspense } from 'react'
import { Link } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { useBalances } from '@/api/queries/members'
import { useAccess } from '@/app/access'
import { BlockBoundary } from '@/components/app/block-boundary'
import { StateLine } from '@/components/app/empty-state'
import { Num } from '@/components/app/num'
import { Panel, PanelHeader } from '@/components/app/panel'
import { SortHead } from '@/components/app/sort-head'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCaption, TableCell, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { daysBetween, dayOf } from '@/lib/bjtime'
import { formatDaysLeft, formatMonthDay } from '@/lib/format'
import type { Balance } from '@/types/members'
import { balanceSortValue } from '@/pages/payments/payments-model'

/** 「下次打款」一格：不提醒 / 日期 / 临近或已过（带提醒标签）。 */
function NextPayout({ balance }: { balance: Balance }) {
  if (balance.payout_cycle_days === null) return <span className="text-ink2">不提醒</span>
  if (!balance.next_deadline) return <StatusTag tone="warn">未打过款</StatusTag>
  if (balance.overdue_soon) {
    const days = daysBetween(dayOf(liveNowSeconds()), balance.next_deadline)
    return (
      <StatusTag tone={days < 0 ? 'bad' : 'warn'}>
        {`${formatMonthDay(balance.next_deadline)} · ${formatDaysLeft(days)}`}
      </StatusTag>
    )
  }
  return <span className="text-ink2 tabular-nums">{formatMonthDay(balance.next_deadline)}</span>
}

function BalanceTable() {
  const can = useAccess()
  const list = useBalances()
  const sort = useTableSort('balance_sort', { name: 'asc', balance: 'desc', next: 'desc' })
  const balances = sort.apply(list, balanceSortValue, (b) => b.member_id)
  if (balances.length === 0) {
    // 只看自己的账号拿到空列表，是因为账号没有绑定成员（接口对它只给绑定的那一位）
    return can('balanceAll') ? (
      <StateLine>没有成员</StateLine>
    ) : (
      <StateLine>
        <StatusTag status="setupRequired">未绑定成员</StatusTag>
      </StateLine>
    )
  }
  return (
    <Table density="compact">
      <TableCaption>成员的结余和下次打款日</TableCaption>
      <TableHeader>
        <TableRow>
          <SortHead by={sort} col="name">
            成员
          </SortHead>
          <SortHead by={sort} col="balance" numeric>
            结余（元）
          </SortHead>
          <SortHead by={sort} col="next">
            下次打款
          </SortHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {balances.map((b) => (
          <TableRow key={b.member_id}>
            {/* 停用了的成员：只看自己的人看得到自己（停用了也看得到）；后端修复以后，看全部的人也会看到还欠着钱的停用成员 */}
            <TableRowHeader>
              <span className="flex items-center gap-2">
                {b.name}
                {!b.is_active && <StatusTag status="disabled" />}
              </span>
            </TableRowHeader>
            <TableCell numeric>
              <Num value={b.balance_fen} kind="fen" negative="bad" />
            </TableCell>
            <TableCell>
              <NextPayout balance={b} />
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}

/** 稿 A「成员结余」；只能看自己的账号显示「我的结余」。 */
export function BalancePanel({ className }: { className?: string }) {
  const can = useAccess()
  return (
    <Panel className={className}>
      <PanelHeader
        title={can('balanceAll') ? '成员结余' : '我的结余'}
        actions={
          can('members') && (
            <Link to="/members" className="text-link text-sm">
              全部成员
            </Link>
          )
        }
      />
      <BlockBoundary what="结余">
        <Suspense
          fallback={
            <div aria-busy="true" className="flex flex-col gap-3 px-(--panel-x) py-4">
              {[0, 1, 2].map((i) => (
                <Skeleton key={i} className="h-5" />
              ))}
            </div>
          }
        >
          <BalanceTable />
        </Suspense>
      </BlockBoundary>
    </Panel>
  )
}
