import { useSuspenseQueries } from '@tanstack/react-query'
import { Suspense } from 'react'
import type * as React from 'react'

import { componentFlowsQuery } from '@/api/queries/flow'
import { useBalances } from '@/api/queries/members'
import { useAccess } from '@/app/access'
import { BlockBoundary } from '@/components/app/block-boundary'
import { Stat, StatSkeleton, StatStrip } from '@/components/app/stat-strip'
import { StatusTag } from '@/components/app/status-tag'
import {
  PLACEHOLDER,
  changeBps,
  formatBps,
  formatDeltaBps,
  formatDiamonds,
  formatMonthDay,
  formatYuan,
  ratioBps,
} from '@/lib/format'
import type { ComponentFlow, FlowQuery } from '@/types/flow'
import type { PeriodSummary } from '@/types/periods'

import type { OverviewRange } from './overview-range'

const sumOf = (rows: readonly ComponentFlow[], pick: (r: ComponentFlow) => number) =>
  rows.reduce((total, row) => total + pick(row), 0)

/** 还没开始的结算期：没有流水可查，数字格写「—」和哪天开始。 */
const notStartedNote = (range: OverviewRange) => `${formatMonthDay(range.start)} 开始`

/** 账号没有绑定成员（只看自己的数据都是空的）。 */
const unbound = <StatusTag status="setupRequired">未绑定成员</StatusTag>

/** 净钻石（已剔除退款，标签即口径）：结束了的结算期和上一期比，进行中的显示第几天。 */
function NetDiamondsStat({ range, flow }: { range: OverviewRange; flow: Pick<FlowQuery, 'from' | 'to'> }) {
  const [current, previous] = useSuspenseQueries({
    queries: [componentFlowsQuery(flow), componentFlowsQuery(range.previous)],
  })
  const net = sumOf(current.data, (r) => r.totals.net_diamonds)
  const change = changeBps(net, sumOf(previous.data, (r) => r.totals.net_diamonds))
  let note: string | undefined
  if (range.phase === 'open') note = `第 ${range.elapsedDays}/${range.totalDays} 天`
  else if (change !== null) note = `较上期 ${formatDeltaBps(change)}`
  return <Stat label="净钻石" value={formatDiamonds(net)} note={note} changed={net} />
}

/** 订单数（含退款的）和退款率（退款单数 ÷ 订单数）。 */
function OrdersStat({ flow }: { flow: Pick<FlowQuery, 'from' | 'to'> }) {
  const [rows] = useSuspenseQueries({ queries: [componentFlowsQuery(flow)] })
  const orders = sumOf(rows.data, (r) => r.totals.order_count)
  const rate = ratioBps(
    sumOf(rows.data, (r) => r.totals.refund_count),
    orders,
  )
  return (
    <Stat
      label="订单"
      value={formatDiamonds(orders)}
      note={rate === null ? undefined : `退款率 ${formatBps(rate)}`}
      changed={orders}
    />
  )
}

/**
 * 已录入的到账（只有能看全部流水的人）：按网易账号数，一个账号两个平台都录了才算录完。数字取自结算期列表
 * （bank_total_fen、progress），不用再取一次详情。
 */
function BankStat({ period, range }: { period: PeriodSummary; range: OverviewRange }) {
  const { accounts, accounts_entered: entered } = period.progress
  let note: React.ReactNode
  if (range.phase !== 'ended') note = <StatusTag status="inProgress" />
  else if (accounts > 0) note = `账号 ${entered}/${accounts}`
  return <Stat label="已录入到账（元）" value={formatYuan(period.bank_total_fen ?? 0)} note={note} changed={period.bank_total_fen} />
}

/** 只看自己的账号：自己在这个结算期已计算的应得（结算期列表的 my_earned_fen）。 */
function MyShareStat({ period, range }: { period: PeriodSummary; range: OverviewRange }) {
  if (period.my_earned_fen === null) return <Stat label="本期应得（元）" value={PLACEHOLDER} note={unbound} />
  let note: React.ReactNode = '试算'
  if (range.phase !== 'ended') note = <StatusTag status="inProgress" />
  else if (period.status === 'settled') note = <StatusTag status="settled" />
  return <Stat label="本期应得（元）" value={formatYuan(period.my_earned_fen)} note={note} changed={period.my_earned_fen} />
}

/** 能看全部成员：待付结余合计、几位临近打款日。 */
function TeamBalanceStat() {
  const balances = useBalances()
  const total = balances.reduce((sum, b) => sum + b.balance_fen, 0)
  const due = balances.filter((b) => b.overdue_soon).length
  return (
    <Stat
      label="待付结余（元）"
      value={formatYuan(total)}
      changed={total}
      note={due > 0 ? `${balances.length} 位成员 · ${due} 位临近打款日` : `${balances.length} 位成员`}
    />
  )
}

/** 只看自己：自己的结余和下次打款日。 */
function MyBalanceStat() {
  const [mine] = useBalances()
  if (!mine) return <Stat label="我的结余（元）" value={PLACEHOLDER} note={unbound} />
  let note = '不提醒打款'
  if (mine.next_deadline) note = `下次打款 ${formatMonthDay(mine.next_deadline)}`
  else if (mine.payout_cycle_days !== null) note = '未打过款'
  return <Stat label="我的结余（元）" value={formatYuan(mine.balance_fen)} note={note} changed={mine.balance_fen} />
}

/** 统计条的一格：各自加载，读不出来时这一格写「读取失败（代号）」和重试，别的格照常。 */
function StatBlock({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <BlockBoundary what={label} as="stat">
      <Suspense fallback={<StatSkeleton label={label} />}>{children}</Suspense>
    </BlockBoundary>
  )
}

/**
 * 总览顶部的统计条（稿 A），每格各自取数据，互不等待，各自出错。period：选中的结算期（列表里的那一项）；
 * 按结算日规则推算的那一期没有结算期记录，不显示到账和应得。
 */
export function OverviewStats({ range, period }: { range: OverviewRange; period: PeriodSummary | undefined }) {
  const can = useAccess()
  const { flow } = range
  // 每格都要是 StatStrip 的直接子元素（它按个数排列数，不能包在 Fragment 里）
  return (
    <StatStrip label="本结算期概况">
      {flow ? (
        <StatBlock label="净钻石">
          <NetDiamondsStat range={range} flow={flow} />
        </StatBlock>
      ) : (
        <Stat label="净钻石" value={PLACEHOLDER} note={notStartedNote(range)} />
      )}
      {flow ? (
        <StatBlock label="订单">
          <OrdersStat flow={flow} />
        </StatBlock>
      ) : (
        <Stat label="订单" value={PLACEHOLDER} note={notStartedNote(range)} />
      )}
      {period &&
        (can('incomeAll') ? <BankStat period={period} range={range} /> : <MyShareStat period={period} range={range} />)}
      {can('balanceAll') ? (
        <StatBlock label="待付结余（元）">
          <TeamBalanceStat />
        </StatBlock>
      ) : can('balanceAny') ? (
        <StatBlock label="我的结余（元）">
          <MyBalanceStat />
        </StatBlock>
      ) : null}
    </StatStrip>
  )
}

/** 没有流水权限、但能看结余的账号：只有结余这一格。 */
export function BalanceOnlyStats() {
  const can = useAccess()
  return (
    <StatStrip label="账目概况">
      {can('balanceAll') ? (
        <StatBlock label="待付结余（元）">
          <TeamBalanceStat />
        </StatBlock>
      ) : (
        <StatBlock label="我的结余（元）">
          <MyBalanceStat />
        </StatBlock>
      )}
    </StatStrip>
  )
}
