import { cn } from 'cn'
import { Suspense, useState } from 'react'
import { Link } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { usePeriodEvents } from '@/api/queries/periods'
import { useAccess } from '@/app/access'
import { BlockBoundary } from '@/components/app/block-boundary'
import { StateLine } from '@/components/app/empty-state'
import { Panel, PanelHeader } from '@/components/app/panel'
import { Skeleton } from '@/components/ui/skeleton'
import { dayOf } from '@/lib/bjtime'
import { formatDateTime, formatShortDateTime } from '@/lib/format'
import type { UnixSeconds } from '@/types/common'
import type { AccountRow } from '@/types/periods'

import { describeEvents, multiPlatformAccounts } from './period-model'

/** 先列这么多条，多的点一下再展开。 */
const VISIBLE = 5

/** 稿 B 的写法「12-07 13:10」；不是今年的带上年份。 */
function stamp(at: UnixSeconds, now: UnixSeconds): string {
  return dayOf(at).slice(0, 4) === dayOf(now).slice(0, 4) ? formatShortDateTime(at) : formatDateTime(at)
}

function EventList({ periodId, accounts }: { periodId: number; accounts: readonly AccountRow[] }) {
  const events = usePeriodEvents(periodId)
  const [expanded, setExpanded] = useState(false)
  const lines = describeEvents(events, multiPlatformAccounts(accounts))
  const now = liveNowSeconds()
  if (lines.length === 0) {
    return <StateLine>没有记录</StateLine>
  }
  const hidden = lines.length - VISIBLE
  const shown = expanded || hidden <= 0 ? lines : lines.slice(0, VISIBLE)
  return (
    <>
      <ul className="flex flex-col px-(--panel-x) py-1">
        {shown.map((line) => (
          <li key={line.key} className="flex flex-col gap-0.5 border-b border-line py-[9px] last:border-b-0">
            <span className="text-xs text-ink3 tabular-nums">
              {stamp(line.at, now)} · {line.actor}
            </span>
            <span className={cn('text-sm tabular-nums', line.tone === 'bad' ? 'text-bad' : 'text-ink')}>{line.text}</span>
            {line.notes.length > 0 && (
              // 拉取没拉全的原因：哪个网易账号不可用、为什么，失败的原因
              <ul className="flex flex-col gap-0.5 text-xs break-words text-ink2">
                {line.notes.map((note) => (
                  <li key={note}>{note}</li>
                ))}
              </ul>
            )}
          </li>
        ))}
      </ul>
      {hidden > 0 && (
        <div className="border-t border-line px-(--panel-x) py-2">
          <button type="button" aria-expanded={expanded} onClick={() => setExpanded((v) => !v)} className="text-link text-sm">
            {expanded ? `只显示最近 ${VISIBLE} 条` : `显示更早 ${hidden} 条`}
          </button>
        </div>
      )}
    </>
  )
}

/** 稿 B 右下「本期记录」：谁在什么时候录入了到账、算了分成，以及流水的拉取。只有能看全部流水的人看得到。 */
export function EventsPanel({
  periodId,
  accounts,
  className,
}: {
  periodId: number
  accounts: readonly AccountRow[]
  className?: string
}) {
  const can = useAccess()
  return (
    <Panel className={className}>
      <PanelHeader
        title="本期记录"
        actions={
          can('audit') && (
            <Link to="/system/audit" className="text-link">
              审计日志
            </Link>
          )
        }
      />
      <BlockBoundary what="本期记录">
        <Suspense
          fallback={
            <div aria-busy="true" className="flex flex-col gap-3 px-(--panel-x) py-3">
              {[0, 1, 2].map((i) => (
                <div key={i} className="flex flex-col gap-1.5">
                  <Skeleton className="h-3.5 w-28" />
                  <Skeleton className="h-4 w-4/5" />
                </div>
              ))}
            </div>
          }
        >
          <EventList periodId={periodId} accounts={accounts} />
        </Suspense>
      </BlockBoundary>
    </Panel>
  )
}
