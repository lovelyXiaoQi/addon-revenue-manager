import { useSuspenseQueries } from '@tanstack/react-query'
import { cn } from 'cn'
import { Suspense, useState, useTransition } from 'react'

import { liveNowSeconds } from '@/api/clock'
import { componentFlowsQuery, flowDailyQuery } from '@/api/queries/flow'
import { syncSettingsQuery } from '@/api/queries/sync'
import { BlockBoundary } from '@/components/app/block-boundary'
import { DailyBars } from '@/components/app/daily-bars'
import { StateLine } from '@/components/app/empty-state'
import { Panel, PanelBody, PanelHeader } from '@/components/app/panel'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { dayOf } from '@/lib/bjtime'
import { formatClock, formatMinutes, formatMonthDay, formatShortDateTime } from '@/lib/format'
import type { ComponentFlow, FlowQuery } from '@/types/flow'

import { recentRange, type OverviewRange } from './overview-range'

type Mode = 'period' | 'recent'

const CHART_HEIGHT = 200

/** 这批组件最近一次拉取成功的时间（0 = 从未）。 */
function latestSync(rows: readonly ComponentFlow[]): number {
  let latest = 0
  for (const row of rows) for (const p of row.platforms) latest = Math.max(latest, p.sync?.last_success_at ?? 0)
  return latest
}

/**
 * 标题旁的小字：「截至 12-07 13:10 · 每 30 分钟拉取一次」。拉取时间取自流水接口里各组件的拉取状态
 * （还没开始的结算期没有流水可查，改看近 90 天的）；间隔读拉取计划（任何完整会话都能读）。
 */
function SyncNote({ query }: { query: Pick<FlowQuery, 'from' | 'to'> }) {
  const [flows, settings] = useSuspenseQueries({ queries: [componentFlowsQuery(query), syncSettingsQuery()] })
  const latest = latestSync(flows.data)
  const asOf = latest > 0 ? `截至 ${formatShortDateTime(latest)}` : '未拉取'
  const schedule = settings.data.enabled ? `每 ${formatMinutes(settings.data.default_interval_minutes)}` : '定时拉取已停用'
  return (
    <span className="tabular-nums">
      {asOf} · {schedule}
    </span>
  )
}

/**
 * query：画哪段日子；syncFrom：从哪一份「按组件的流水」里看最近一次拉取的时间（拉取状态与日期范围无关，
 * 用和统计条、组件表同一份，不多发请求）。
 */
function Chart({ query, syncFrom, label }: { query: Pick<FlowQuery, 'from' | 'to'>; syncFrom: Pick<FlowQuery, 'from' | 'to'>; label: string }) {
  const [daily, flows] = useSuspenseQueries({ queries: [flowDailyQuery(query), componentFlowsQuery(syncFrom)] })
  const today = dayOf(liveNowSeconds())
  const latest = latestSync(flows.data)
  return (
    <DailyBars
      label={label}
      height={CHART_HEIGHT}
      data={daily.data.map((d) => ({ day: d.day, value: d.net_diamonds }))}
      dayNote={(day) => (day === today && latest > 0 ? `今天截至 ${formatClock(latest)}` : undefined)}
      emptyText="无流水"
    />
  )
}

function ChartSkeleton() {
  return (
    <div aria-busy="true" className="flex gap-2.5">
      <div className="w-9 shrink-0" />
      <div className="flex min-w-0 flex-1 flex-col gap-1.5">
        <Skeleton className="rounded-sm" style={{ height: CHART_HEIGHT }} />
        <div className="h-4" />
      </div>
    </div>
  )
}

/**
 * 稿 A「每日净钻石」：本结算期 / 近 90 天。切换时旧图保留、淡一点，新数据到了再换，不闪骨架。
 * 选中的结算期还没开始时，「本结算期」那一面说明哪天开始，近 90 天照常能看。
 */
export function DailyPanel({ range, className }: { range: OverviewRange; className?: string }) {
  const [mode, setMode] = useState<Mode>('period')
  const [switching, startTransition] = useTransition()
  const today = dayOf(liveNowSeconds())
  const recent = recentRange(today)
  const query = mode === 'period' ? range.flow : recent
  const label = mode === 'period' ? `${range.name} 结算期每日净钻石` : '近 90 天每日净钻石'

  return (
    <Panel className={className}>
      <PanelHeader
        title="每日净钻石"
        description={
          <BlockBoundary what="拉取时间" as="none">
            <Suspense fallback={null}>
              <SyncNote query={range.flow ?? recent} />
            </Suspense>
          </BlockBoundary>
        }
        actions={
          <ToggleGroup
            aria-label="时间范围"
            value={mode}
            onValueChange={(next) => startTransition(() => setMode(next))}
          >
            <ToggleGroupItem value="period">本结算期</ToggleGroupItem>
            <ToggleGroupItem value="recent">近 90 天</ToggleGroupItem>
          </ToggleGroup>
        }
      />
      <PanelBody
        aria-busy={switching || undefined}
        className={cn('pt-4 pb-3 transition-opacity duration-(--dur-fast)', switching && 'opacity-60')}
      >
        {query ? (
          <BlockBoundary what="每日净钻石">
            <Suspense fallback={<ChartSkeleton />}>
              <Chart query={query} syncFrom={range.flow ?? recent} label={label} />
            </Suspense>
          </BlockBoundary>
        ) : (
          <div className="grid place-items-center" style={{ minHeight: CHART_HEIGHT }}>
            <StateLine
              action={
                <Button size="sm" onClick={() => startTransition(() => setMode('recent'))}>
                  近 90 天
                </Button>
              }
            >
              {`${range.name} 结算期 ${formatMonthDay(range.start)} 开始`}
            </StateLine>
          </div>
        )}
      </PanelBody>
    </Panel>
  )
}
