import { useQuery } from '@tanstack/react-query'
import { Link } from 'react-router'

import { disputesQuery } from '@/api/queries/disputes'
import { periodsQuery } from '@/api/queries/periods'
import { useAccess } from '@/app/access'
import { formatInteger } from '@/lib/format'
import type { Platform } from '@/types/common'

import { disputesByPeriod, disputesLink } from './dispute-model'

/**
 * 拉取状态里的「争议 N 天」（recent_disputed_days：最近 62 天里有没裁决的流水争议的天数，这些日子不算缺失）。
 * 看得了争议的人（income.manage 或 income.view.all）点进去是有这个「组件 × 平台」争议的最近一期结算期的流水检查（那里裁决）；
 * 看不了、找不到所在的结算期时只显示数字。0 时什么都不显示。
 */
export function DisputedDays({ componentId, platform, days }: { componentId: number; platform: Platform; days: number }) {
  const can = useAccess()
  const allowed = days > 0 && (can('manageIncome') || can('incomeAll'))
  const disputes = useQuery({ ...disputesQuery({ component_id: componentId, platform }), enabled: allowed })
  const periods = useQuery({ ...periodsQuery(), enabled: allowed && (disputes.data?.length ?? 0) > 0 })
  if (days <= 0) return null
  const text = `争议 ${formatInteger(days)} 天`
  const target = disputes.data && periods.data ? disputesByPeriod(disputes.data, periods.data)[0] : undefined
  if (!target) return <span className="text-warn">{text}</span>
  return (
    <Link to={disputesLink(target.period.id)} className="rounded-sm text-warn underline decoration-dotted underline-offset-2 hover:decoration-solid">
      {text}
    </Link>
  )
}
