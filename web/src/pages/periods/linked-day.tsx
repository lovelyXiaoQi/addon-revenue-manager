import { useQuery } from '@tanstack/react-query'
import { Link } from 'react-router'

import { periodsQuery } from '@/api/queries/periods'
import { formatMonthDay } from '@/lib/format'
import { periodName } from '@/lib/period'
import type { MovedDay } from '@/types/flow'

import { movedText } from './dispute-model'
import { componentName } from './period-model'

/**
 * 「齿轮工坊 12-01 多 6 单 · 2026-12 期」：一批争议的一个关联日。在别的结算期的带期名，能找到那一期时可以点进去（那一期的流水检查
 * 里也列着它）；同一期的、不在任何一期里的只写日子。
 */
export function MovedDayText({ day: m, period, year }: { day: MovedDay; period: string; year: number }) {
  const periods = useQuery({ ...periodsQuery(), enabled: m.period !== '' && m.period !== period })
  const target = periods.data?.find((p) => periodName(p) === m.period)
  const short = m.day.slice(0, 4) === String(year) ? formatMonthDay(m.day) : m.day
  return (
    <span className="tabular-nums">
      {`${componentName(m)} ${short} ${movedText(m)}`}
      {m.period !== '' &&
        m.period !== period &&
        (target ? (
          <Link to={`/periods/${target.id}`} className="text-link ml-1">{`${m.period} 期`}</Link>
        ) : (
          <span className="ml-1">{`${m.period} 期`}</span>
        ))}
    </span>
  )
}

/** 「关联：…；…」：一批争议的关联日，一行。 */
export function LinkedDays({ days, period, year }: { days: readonly MovedDay[]; period: string; year: number }) {
  if (days.length === 0) return null
  return (
    <span className="text-xs text-ink2">
      <span className="text-ink3">关联：</span>
      {days.map((m, i) => (
        <span key={`${m.component_id}-${m.platform}-${m.day}`}>
          {i > 0 && '；'}
          <MovedDayText day={m} period={period} year={year} />
        </span>
      ))}
    </span>
  )
}
