import { useSuspenseQueries } from '@tanstack/react-query'
import { cn } from 'cn'
import { Suspense, useDeferredValue, useId, useState } from 'react'
import type * as React from 'react'
import { useSearchParams } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { useComponentShares } from '@/api/queries/components'
import { componentFlowsQuery, flowDailyQuery } from '@/api/queries/flow'
import { usePeriod, usePeriods } from '@/api/queries/periods'
import { useAccess } from '@/app/access'
import { DailyBars } from '@/components/app/daily-bars'
import { StateLine } from '@/components/app/empty-state'
import { StatusTag } from '@/components/app/status-tag'
import { Panel, PanelBody, PanelHeader } from '@/components/app/panel'
import { Stat, StatSkeleton, StatStrip } from '@/components/app/stat-strip'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { dayOf, type YearMonth } from '@/lib/bjtime'
import { PLACEHOLDER, formatBps, formatClock, formatDiamonds, formatInteger, formatYuan, ratioBps } from '@/lib/format'
import type { Platform } from '@/types/common'
import type { Component } from '@/types/components'
import { DisputesEntry } from '@/pages/periods/disputes-entry'
import type { FlowQuery } from '@/types/flow'

import {
  componentEarned,
  componentName,
  defaultFlowRange,
  flowRangeOptions,
  platformLabel,
  platformName,
  resolveFlowRange,
  syncedPlatforms,
  type FlowRange,
} from './component-model'
import { FlowSkeleton, PanelSkeleton } from './component-skeletons'
import { SharesPanel } from './shares-tab'
import { SyncSummaryPanel } from './sync-tab'
import { TabLink } from './tab-link'

/** 稿 C 的每日柱是 180px 高。 */
const CHART_HEIGHT = 180

type PlatformChoice = 'all' | Platform

/** 「本期分得」：这个组件在这一期分给成员的金额（只有能看全部流水的人有）。先找到这一期，再取它的详情。 */
function EarnedValue({ periodId, componentId }: { periodId: number; componentId: number }) {
  const detail = usePeriod(periodId)
  const sets = useComponentShares(componentId)
  const registered = sets.some((s) => s.effective_from <= detail.period.end_day)
  const earned = componentEarned(detail, componentId, dayOf(liveNowSeconds()), registered)
  return <Stat label="本期分得（元）" value={earned.fen === null ? PLACEHOLDER : formatYuan(earned.fen)} note={earned.note} />
}

function EarnedStat({ componentId, ym }: { componentId: number; ym: YearMonth }) {
  const periods = usePeriods()
  const period = periods.find((p) => p.year === ym.year && p.month === ym.month)
  if (!period) return <Stat label="本期分得（元）" value={PLACEHOLDER} note="未建结算期" />
  return <EarnedValue periodId={period.id} componentId={componentId} />
}

type FlowContentProps = {
  component: Component
  /** 正在显示的范围和平台（换的时候先留着旧的，新数据到了再换）。 */
  range: FlowRange
  platform: PlatformChoice
  /** 切换按钮上选中的平台（立刻跟着点击变）。 */
  pressed: PlatformChoice
  onPlatform: (next: PlatformChoice) => void
}

/** 统计格（去掉了广告收益）和每日柱。两份数据用同一个时间范围，数字对得上。 */
function FlowContent({ component, range, platform, pressed, onPlatform }: FlowContentProps) {
  const can = useAccess()
  const synced = syncedPlatforms(component)
  const two = synced.length > 1
  const shown: PlatformChoice = two ? platform : 'all'
  const query: FlowQuery = {
    from: range.from,
    to: range.to,
    component_id: component.id,
    ...(shown === 'all' ? {} : { platform: shown }),
  }
  const [flows, daily] = useSuspenseQueries({
    queries: [componentFlowsQuery({ from: range.from, to: range.to }), flowDailyQuery(query)],
  })
  const today = dayOf(liveNowSeconds())
  const flow = flows.data.find((f) => f.component_id === component.id)
  const orders = flow?.totals.order_count ?? 0
  const net = flow?.totals.net_diamonds ?? 0
  const rate = ratioBps(flow?.totals.refund_count ?? 0, orders)
  const netOf = (p: Platform) => flow?.platforms.find((x) => x.platform === p)?.totals.net_diamonds ?? 0
  const only = synced[0]
  const platformText = !two
    ? `只有${only ? platformName(only.platform) : '一个平台'}`
    : shown === 'all'
      ? 'PE 与 PC 合计'
      : `只看 ${platformLabel(shown)}`
  const latest = Math.max(0, ...component.platforms.map((p) => p.sync?.last_success_at ?? 0))
  const isPeriod = range.kind === 'period'

  // 只看自己的账号：接口只给与自己有关的组件的流水（负责的、今天有分成的、单独授权的），这个组件不在里面就是看不到
  if (!flow && !can('incomeAll')) {
    return (
      <Panel>
        <PanelHeader title="每日净钻石" />
        <StateLine>无此组件流水的查看权限</StateLine>
      </Panel>
    )
  }

  return (
    <>
      <DisputesEntry query={{ component_id: component.id, from: range.from, to: range.to }} />
      <StatStrip label={`${range.label}的流水概况`}>
        <Stat
          label={isPeriod ? '本期净钻石' : '净钻石'}
          value={formatDiamonds(net)}
          note={two ? `PE ${formatDiamonds(netOf('pe'))} · PC ${formatDiamonds(netOf('pc'))}` : undefined}
        />
        <Stat label="订单" value={formatInteger(orders)} note={rate === null ? undefined : `退款率 ${formatBps(rate)}`} />
        {isPeriod && range.ym && can('incomeAll') && (
          <Suspense fallback={<StatSkeleton label="本期分得（元）" />}>
            <EarnedStat componentId={component.id} ym={range.ym} />
          </Suspense>
        )}
      </StatStrip>
      <Panel>
        <PanelHeader
          title="每日净钻石"
          description={<span className="tabular-nums">{`${range.label} ${range.span} · ${platformText}`}</span>}
          actions={
            two && (
              <ToggleGroup aria-label="看哪个平台" value={pressed} onValueChange={onPlatform}>
                <ToggleGroupItem value="all">合计</ToggleGroupItem>
                <ToggleGroupItem value="pe">PE</ToggleGroupItem>
                <ToggleGroupItem value="pc">PC</ToggleGroupItem>
              </ToggleGroup>
            )
          }
        />
        <PanelBody className="pt-4 pb-3">
          <DailyBars
            label={`${componentName(component)} ${range.label}每日净钻石（${platformText}）`}
            height={CHART_HEIGHT}
            data={daily.data.map((d) => ({ day: d.day, value: d.net_diamonds }))}
            dayNote={(day) => (day === today && latest > 0 ? `今天截至 ${formatClock(latest)}` : undefined)}
            emptyText="这段时间没有流水"
          />
        </PanelBody>
      </Panel>
    </>
  )
}

/** 时间范围：今天所在的结算期、之前 6 个结算期、近 90 天。存在地址栏 ?range=（默认值不写）。 */
function RangePicker({ value, onChange }: { value: FlowRange; onChange: (value: string) => void }) {
  const labelId = useId()
  const options = flowRangeOptions(dayOf(liveNowSeconds()))
  return (
    <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1.5">
      <span id={labelId} className="text-sm text-ink2">
        时间范围
      </span>
      <Select<string> value={value.value} onValueChange={(next) => next !== null && onChange(next)}>
        <SelectTrigger aria-labelledby={labelId} className="h-[30px] w-auto min-w-52 gap-3">
          <SelectValue>{(v: string) => options.find((o) => o.value === v)?.label ?? value.label}</SelectValue>
        </SelectTrigger>
        <SelectContent>
          {options.map((o) => (
            <SelectItem key={o.value} value={o.value} className="tabular-nums">
              {o.label}
              <span className="ml-2 text-ink3">{o.span}</span>
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      <span className="text-sm text-ink3 tabular-nums">{value.span}</span>
    </div>
  )
}

/** 稿 C 下面那两块：分成结构、拉取设置，各自加载。 */
function Summaries({ component }: { component: Component }) {
  return (
    <div className="flex flex-wrap items-start gap-5">
      <Suspense fallback={<PanelSkeleton rows={3} className="flex-[1_1_320px]" />}>
        <SharesSummary component={component} />
      </Suspense>
      <Suspense fallback={<PanelSkeleton rows={5} className="flex-[1_1_320px]" />}>
        <SyncSummaryPanel component={component} className="min-w-0 flex-[1_1_320px]" />
      </Suspense>
    </div>
  )
}

function SharesSummary({ component }: { component: Component }) {
  const history = useComponentShares(component.id)
  return <SharesPanel component={component} history={history} variant="summary" className="flex-[1_1_320px]" />
}

/**
 * 「流水」标签（稿 C 的主视图）：时间范围、统计格、每日净钻石（合计 / PE / PC），下面是分成结构和拉取设置。
 * 换范围、换平台时旧的数字淡一点留着，新数据到了再换，不闪骨架。
 */
export function FlowTab({ component }: { component: Component }) {
  const can = useAccess()
  const [params, setParams] = useSearchParams()
  const today = dayOf(liveNowSeconds())
  const range = resolveFlowRange(params.get('range'), today)
  const [platform, setPlatform] = useState<PlatformChoice>('all')
  const shownRangeValue = useDeferredValue(range.value)
  const shownPlatform = useDeferredValue(platform)
  const stale = shownRangeValue !== range.value || shownPlatform !== platform
  const synced = syncedPlatforms(component)

  const setRange = (value: string) =>
    setParams(
      (prev) => {
        const next = new URLSearchParams(prev)
        if (value === defaultFlowRange(today).value) next.delete('range')
        else next.set('range', value)
        return next
      },
      { replace: true, preventScrollReset: true },
    )

  let main: React.ReactNode
  if (!can('flow')) {
    main = (
      <Panel>
        <PanelHeader title="流水" />
        <StateLine>无流水的查看权限</StateLine>
      </Panel>
    )
  } else if (synced.length === 0) {
    main = (
      <Panel>
        <PanelHeader title="每日净钻石" />
        <StateLine action={<TabLink tab="sync">拉取</TabLink>}>
          <StatusTag status="skipConfigured" />
        </StateLine>
      </Panel>
    )
  } else {
    main = (
      <>
        <RangePicker value={range} onChange={setRange} />
        <div
          aria-busy={stale || undefined}
          className={cn('flex flex-col gap-5 transition-opacity duration-(--dur-fast)', stale && 'opacity-60')}
        >
          <Suspense fallback={<FlowSkeleton chartHeight={CHART_HEIGHT} />}>
            <FlowContent
              component={component}
              range={resolveFlowRange(shownRangeValue, today)}
              platform={shownPlatform}
              pressed={platform}
              onPlatform={setPlatform}
            />
          </Suspense>
        </div>
      </>
    )
  }

  return (
    <div className="flex flex-col gap-5">
      {main}
      <Summaries component={component} />
    </div>
  )
}
