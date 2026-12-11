import { useQuery } from '@tanstack/react-query'

import { liveNowSeconds } from '@/api/clock'
import { estimateQuery } from '@/api/queries/estimate'
import { useAccess } from '@/app/access'
import { BlockError } from '@/components/app/block-boundary'
import { StateLine } from '@/components/app/empty-state'
import { Panel, PanelHeader } from '@/components/app/panel'
import { StatusTag } from '@/components/app/status-tag'
import { Skeleton } from '@/components/ui/skeleton'
import { dayOf } from '@/lib/bjtime'
import { periodName } from '@/lib/period'
import type { PeriodDetail } from '@/types/periods'

import { estimateRangeText, ownEstimate } from './estimate-model'
import { EstimateMembersTable, EstimateTitle } from './estimate-parts'
import { OwnProfitCard } from './profit-cards'
import { incomeHref } from './profit-model'

/*
 * 结算期详情里的每人预估应得（还没结清的期；按账号的收益速算卡片见 profit-cards）。和定格的「成员分成」分开放，标题带「预估」徽标。
 */

function Loading({ rows = 3 }: { rows?: number }) {
  return (
    <div aria-busy="true" className="flex flex-col gap-3 px-(--panel-x) py-3">
      <span className="sr-only">正在加载收益预估</span>
      {Array.from({ length: rows }, (_, i) => (
        <Skeleton key={i} className="h-5" />
      ))}
    </div>
  )
}

/** 每人预估应得；只看自己的人是自己的预估应得和各组件的分项（没绑定成员时写明）。 */
export function EstimateMembersPanel({ detail, className }: { detail: PeriodDetail; className?: string }) {
  const can = useAccess()
  const all = can('incomeAll')
  const today = dayOf(liveNowSeconds())
  const name = periodName(detail.period)
  const query = useQuery(estimateQuery(name))
  const estimate = query.data
  const own = estimate && !all ? ownEstimate(estimate) : null
  return (
    <Panel className={className}>
      <PanelHeader
        title={<EstimateTitle>{all ? '每人应得 · 手机版' : '我的应得 · 手机版'}</EstimateTitle>}
        description={estimate && !all ? estimateRangeText(estimate, today) : undefined}
      />
      {query.isError && !estimate ? (
        <BlockError what="收益预估" error={query.error} onRetry={() => void query.refetch()} retrying={query.isFetching} />
      ) : !estimate ? (
        <Loading rows={2} />
      ) : all ? (
        estimate.members.length === 0 && estimate.company_fen === 0 ? (
          <StateLine>无应得</StateLine>
        ) : (
          <EstimateMembersTable estimate={estimate} caption={`${name} 结算期每人预估应得，可以展开看来自哪些组件`} />
        )
      ) : own ? (
        <div className="p-(--panel-x)">
          <OwnProfitCard title={`${name} 应得`} member={own} href={incomeHref(name)} defaultOpen />
        </div>
      ) : estimate.members.length === 0 ? (
        <StateLine>
          <StatusTag status="setupRequired">未绑定成员</StatusTag>
        </StateLine>
      ) : (
        <StateLine>无应得</StateLine>
      )}
    </Panel>
  )
}
