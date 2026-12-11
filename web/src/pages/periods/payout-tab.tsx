import { useQuery } from '@tanstack/react-query'
import { Link } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { balancesQuery } from '@/api/queries/members'
import { useAccess } from '@/app/access'
import { StateLine } from '@/components/app/empty-state'
import { Hint } from '@/components/app/hint'
import { Num } from '@/components/app/num'
import { Panel, PanelHeader } from '@/components/app/panel'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { Skeleton } from '@/components/ui/skeleton'
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableFooter,
  TableHead,
  TableHeader,
  TableRow,
  TableRowHeader,
} from '@/components/ui/table'
import { dayOf } from '@/lib/bjtime'
import { PLACEHOLDER } from '@/lib/format'
import { periodName } from '@/lib/period'
import type { PeriodDetail } from '@/types/periods'

import { BalanceAmount } from '../payments/balance-cells'
import { HiddenPayout, PendingRow } from './member-shares'
import { PAYOUT_HIDDEN_NOTE, SHARE_STATUS_TAG, payoutTotals, payoutVisible, shareStatus, sharesNote } from './period-model'
import { payoutColumns, payoutSortValue } from './period-sort'

/** 合计行里的已付、未付：有人看不到时不合计（只加看得到的几个人会被当成全部）。 */
function TotalAmount({ fen }: { fen: number | null }) {
  if (fen !== null) return <Num value={fen} kind="fen" />
  return (
    <span className="font-normal text-ink3" title="含无查看权限的成员，不合计">
      {PLACEHOLDER}
      <span className="sr-only">（含无查看权限的成员，不合计）</span>
    </span>
  )
}

/**
 * 「打款」标签：这一期算出来的应得打了没有。已付、未付是服务端按「先打的款先抵最早的应得」分摊出来的
 * （member_shares 的 paid_fen、unpaid_fen），页面不再按日期估，口径放在一个 Hint 里。能看结余的人多一列当前结余（不分期的总账）。
 * 已付、未付只给对那位成员有打款或账目查看权限的人（否则为 null）：谁的都看不到时整张表不出；
 * 看得到一部分人的，别人那几格是「—」，合计里的已付、未付也不合计。
 */
export function PayoutTab({ detail }: { detail: PeriodDetail }) {
  const can = useAccess()
  const all = can('incomeAll')
  const today = dayOf(liveNowSeconds())
  const balances = useQuery({ ...balancesQuery(), enabled: can('balanceAny') })
  const shares = detail.member_shares.filter((s) => s.earned_fen !== 0)
  const note = sharesNote(detail, today)
  const totals = payoutTotals(shares)
  const visible = shares.some(payoutVisible)
  const hidden = visible && shares.some((s) => !payoutVisible(s))
  const columns = 5 + (can('balanceAny') ? 1 : 0) + (can('managePayments') ? 1 : 0)
  const sort = useTableSort('payout_sort', payoutColumns(can('balanceAny')))
  const lines = sort.apply(
    shares.map((share) => ({ share, balance: balances.data?.find((b) => b.member_id === share.member_id)?.balance_fen ?? null })),
    payoutSortValue,
    (l) => l.share.member_id,
  )

  let body
  if (detail.progress.calculated === 0) {
    body = <StateLine>{today <= detail.period.end_day && note ? note : '未计算'}</StateLine>
  } else if (shares.length === 0) {
    body = <StateLine>{all ? '无应付' : '无应得'}</StateLine>
  } else if (!visible) {
    body = <StateLine>无打款的查看权限</StateLine>
  } else {
    body = (
      <>
        <SortBar by={sort} labels={{ name: '成员', earned: '本期应得（元）', paid: '已付（元）', unpaid: '未付（元）', balance: '当前结余（元）', status: '状态' }} />
        <Table density="compact">
          <TableCaption>{`${periodName(detail.period)} 结算期每人的应得、已付和未付`}</TableCaption>
          <TableHeader>
            <TableRow>
              <SortHead by={sort} col="name">
                成员
              </SortHead>
              <SortHead by={sort} col="earned" numeric>
                本期应得（元）
              </SortHead>
              <SortHead by={sort} col="paid" numeric>
                已付（元）
              </SortHead>
              <SortHead by={sort} col="unpaid" numeric>
                未付（元）
              </SortHead>
              {can('balanceAny') && (
                <SortHead by={sort} col="balance" numeric>
                  当前结余（元）
                </SortHead>
              )}
              <SortHead by={sort} col="status">
                状态
              </SortHead>
              {can('managePayments') && (
                <TableHead className="text-right">
                  <span className="sr-only">操作</span>
                </TableHead>
              )}
            </TableRow>
          </TableHeader>
          <TableBody>
            {lines.map(({ share }) => {
              const state = shareStatus(share)
              const status = state ? SHARE_STATUS_TAG[state] : null
              const balance = balances.data?.find((b) => b.member_id === share.member_id)
              return (
                <TableRow key={share.member_id}>
                  <TableRowHeader>
                    {can('members') ? (
                      <Link to={`/members/${share.member_id}`} className="rounded-sm hover:underline">
                        {share.member_name}
                      </Link>
                    ) : (
                      share.member_name
                    )}
                  </TableRowHeader>
                  <TableCell numeric>
                    <Num value={share.earned_fen} kind="fen" negative="bad" />
                  </TableCell>
                  <TableCell numeric className="text-ink2">
                    {share.paid_fen === null ? <HiddenPayout /> : <Num value={share.paid_fen} kind="fen" />}
                  </TableCell>
                  <TableCell numeric className="font-medium">
                    {share.unpaid_fen === null ? <HiddenPayout /> : <Num value={share.unpaid_fen} kind="fen" />}
                  </TableCell>
                  {can('balanceAny') && (
                    <TableCell numeric>
                      {balance ? (
                        <BalanceAmount fen={balance.balance_fen} />
                      ) : balances.isPending ? (
                        <Skeleton className="ml-auto h-4 w-20" />
                      ) : (
                        <span className="text-ink3">{PLACEHOLDER}</span>
                      )}
                    </TableCell>
                  )}
                  <TableCell>{status ? <StatusTag tone={status.tone}>{status.label}</StatusTag> : <HiddenPayout />}</TableCell>
                  {can('managePayments') && (
                    <TableCell className="text-right">
                      <Link
                        to={`/payments?member=${share.member_id}`}
                        aria-label={`给${share.member_name}记打款`}
                        className="text-link text-sm"
                      >
                        记打款
                      </Link>
                    </TableCell>
                  )}
                </TableRow>
              )
            })}
            {note && <PendingRow text={note} colSpan={columns} />}
          </TableBody>
          {shares.length > 1 && (
            <TableFooter>
              <TableRow className="hover:bg-transparent">
                <TableRowHeader>合计</TableRowHeader>
                <TableCell numeric>
                  <Num value={totals.earned} kind="fen" negative="bad" />
                </TableCell>
                <TableCell numeric>
                  <TotalAmount fen={totals.paid} />
                </TableCell>
                <TableCell numeric>
                  <TotalAmount fen={totals.unpaid} />
                </TableCell>
                {can('balanceAny') && <TableCell />}
                <TableCell />
                {can('managePayments') && <TableCell />}
              </TableRow>
            </TableFooter>
          )}
        </Table>
      </>
    )
  }

  return (
    <Panel>
      <PanelHeader
        title="本期打款"
        actions={
          <>
            <Hint label="已付、未付的口径">打款按先后依次抵扣最早的应得，多打的不记到任何一期</Hint>
            {hidden && <Hint label="已付、未付为「—」">{PAYOUT_HIDDEN_NOTE}</Hint>}
            {can('payments') && (
              <Link to="/payments" className="text-link">
                {all ? '全部打款记录' : '我的打款记录'}
              </Link>
            )}
          </>
        }
      />
      {body}
    </Panel>
  )
}
