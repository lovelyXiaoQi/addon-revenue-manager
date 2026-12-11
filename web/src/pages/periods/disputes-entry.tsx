import { useQuery } from '@tanstack/react-query'
import { Link } from 'react-router'

import { disputesQuery } from '@/api/queries/disputes'
import { periodsQuery } from '@/api/queries/periods'
import { useAccess } from '@/app/access'
import { StatusTag } from '@/components/app/status-tag'
import { formatInteger } from '@/lib/format'
import { periodName } from '@/lib/period'
import type { DisputeQuery } from '@/types/flow'

import { disputesByPeriod, disputesLink } from './dispute-model'

/**
 * 流水页、组件流水页签上的入口：当前范围里有没裁决的流水争议时，一行带数量的入口，按结算期分别链到那一期的流水检查
 * （?disputes=1，那里裁决），不另做一套裁决界面。看不了争议（没有 income.manage 也没有 income.view.all）、没有争议时什么都不显示。
 */
export function DisputesEntry({ query }: { query: DisputeQuery }) {
  const can = useAccess()
  const allowed = can('manageIncome') || can('incomeAll')
  const disputes = useQuery({ ...disputesQuery(query), enabled: allowed })
  const found = disputes.data?.length ?? 0
  const periods = useQuery({ ...periodsQuery(), enabled: allowed && found > 0 })
  if (!allowed || found === 0 || !disputes.data || !periods.data) return null
  const byPeriod = disputesByPeriod(disputes.data, periods.data)
  if (byPeriod.length === 0) return null
  const total = byPeriod.reduce((n, p) => n + p.days, 0)
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5 rounded-lg border border-line bg-surf px-(--panel-x) py-2 text-sm">
      <StatusTag tone="warn">{`流水争议 ${formatInteger(total)} 天`}</StatusTag>
      {byPeriod.map(({ period, days }) => (
        <Link key={period.id} to={disputesLink(period.id)} className="text-link tabular-nums">
          {`${periodName(period)} 结算期 · ${formatInteger(days)} 天`}
        </Link>
      ))}
    </div>
  )
}
