import { useCallback } from 'react'
import { Link, useSearchParams } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { usePeriods } from '@/api/queries/periods'
import { useAccess } from '@/app/access'
import { TopbarActions, TopbarPeriod } from '@/app/shell/topbar-slots'
import { StateLine } from '@/components/app/empty-state'
import { PageContent } from '@/components/app/page'
import { PeriodPicker } from '@/components/app/period-picker'
import { StatusTag } from '@/components/app/status-tag'
import { dayOf } from '@/lib/bjtime'
import { formatDaySpan } from '@/lib/format'
import { periodName } from '@/lib/period'
import { ProfitMonthPanel } from '@/pages/periods/profit-cards'
import { profitMonths } from '@/pages/periods/profit-model'
import type { Day } from '@/types/common'
import type { PeriodSummary } from '@/types/periods'

import { BalancePanel } from './balance-panel'
import { DailyPanel } from './daily-panel'
import { FlowPanel } from './flow-panel'
import { defaultPeriod, overviewRange, resolvePeriod, type OverviewRange } from './overview-range'
import { BalanceOnlyStats, OverviewStats } from './overview-stats'
import { OverviewSyncButton } from './sync-button'
import { TodoPanel } from './todo-panel'

/**
 * 选中的结算期存在地址栏 ?period=2026-11；选回默认的那一期时地址里不写参数（默认见 overview-range 的 defaultPeriod）。
 */
function useSelectedPeriod(periods: readonly PeriodSummary[], today: Day) {
  const [params, setParams] = useSearchParams()
  const fallback = defaultPeriod(periods, today)
  const selected = resolvePeriod(periods, params.get('period'), today)

  const select = useCallback(
    (id: number) => {
      const next = periods.find((p) => p.id === id)
      if (!next) return
      setParams(
        (prev) => {
          const updated = new URLSearchParams(prev)
          if (next.id === fallback?.id) updated.delete('period')
          else updated.set('period', periodName(next))
          return updated
        },
        { replace: true, preventScrollReset: true },
      )
    },
    [periods, fallback, setParams],
  )

  return [selected, select] as const
}

/**
 * 没有可选的结算期时（建立的都还没开始，或者一期都没有），按结算日规则推算今天所在的那一期：顶栏写出期号和起止，
 * 标「推算期间」；能建结算期、又一期都没有时给一个入口。
 */
function EstimatedPeriod({ range, today, canCreate }: { range: OverviewRange; today: Day; canCreate: boolean }) {
  return (
    <span className="flex flex-wrap items-center gap-2 text-sm">
      <span className="text-ink2 tabular-nums">{`${range.name} · ${formatDaySpan(range.start, range.end, today)}`}</span>
      <StatusTag>推算期间</StatusTag>
      {canCreate && (
        <Link to="/periods" className="text-link">
          建立结算期
        </Link>
      )}
    </span>
  )
}

/** 能看流水的账号：稿 A 的完整总览，按顶栏选中的结算期。 */
function PeriodOverview() {
  const can = useAccess()
  const today = dayOf(liveNowSeconds())
  const periods = usePeriods()
  const [selected, select] = useSelectedPeriod(periods, today)
  const range = overviewRange(selected, today)

  return (
    <>
      {(periods.length > 0 || range.estimated) && (
        <TopbarPeriod>
          <span className="flex flex-wrap items-center gap-2">
            {periods.length > 0 && <PeriodPicker periods={periods} value={selected?.id ?? -1} onChange={select} today={today} />}
            {range.estimated && <EstimatedPeriod range={range} today={today} canCreate={can('manageIncome') && periods.length === 0} />}
          </span>
        </TopbarPeriod>
      )}
      {can('runSync') && (
        <TopbarActions>
          <OverviewSyncButton />
        </TopbarActions>
      )}
      <PageContent>
        <OverviewStats range={range} period={selected} />
        {/* 收益速算（预估）：本月，每月 1–15 日另有上月，下月那一期开始后另有下月；不跟顶栏选的结算期走 */}
        {profitMonths(today).map((m) => (
          <ProfitMonthPanel key={m.key} month={m} periodId={periods.find((p) => periodName(p) === m.label)?.id} />
        ))}
        <div className="flex flex-wrap items-stretch gap-(--page-gap)">
          <DailyPanel range={range} className="min-w-0 flex-[2_1_560px]" />
          <TodoPanel className="min-w-0 flex-[1_1_300px]" />
        </div>
        <div className="flex flex-wrap items-start gap-(--page-gap)">
          <FlowPanel range={range} className="min-w-0 flex-[2_1_560px]" />
          {can('balanceAny') && <BalancePanel className="min-w-0 flex-[1_1_300px]" />}
        </div>
      </PageContent>
    </>
  )
}

/** 看不到流水的账号：只有待处理和（如果有权限）结余。 */
function BasicOverview() {
  const can = useAccess()
  return (
    <PageContent>
      {can('balanceAny') && <BalanceOnlyStats />}
      <div className="flex flex-wrap items-start gap-(--page-gap)">
        <TodoPanel className="min-w-0 flex-[1_1_300px]" />
        {can('balanceAny') && <BalancePanel className="min-w-0 flex-[1_1_300px]" />}
      </div>
      {!can('balanceAny') && (
        <div className="rounded-lg border border-line bg-surf">
          <StateLine>无流水和账目的查看权限</StateLine>
        </div>
      )}
    </PageContent>
  )
}

/** 总览（稿 A）：统计条、收益速算（本月 / 上月 / 下月）、每日净钻石、待处理、组件流水、成员结余。各块按权限出现，各自加载。 */
export function OverviewPage() {
  const can = useAccess()
  return can('periods') ? <PeriodOverview /> : <BasicOverview />
}
