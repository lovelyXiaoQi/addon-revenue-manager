import { cn } from 'cn'
import { Suspense, useId, useState, useTransition } from 'react'

import { liveNowSeconds } from '@/api/clock'
import { useFlowDaily } from '@/api/queries/flow'
import { useAccess } from '@/app/access'
import { BlockBoundary } from '@/components/app/block-boundary'
import { DailyBars } from '@/components/app/daily-bars'
import { StateLine } from '@/components/app/empty-state'
import { Hint } from '@/components/app/hint'
import { Num } from '@/components/app/num'
import { Panel, PanelBody, PanelHeader } from '@/components/app/panel'
import { Stat, StatSkeleton, StatStrip } from '@/components/app/stat-strip'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { useTableSort } from '@/components/app/use-table-sort'
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableHeader,
  TableRow,
  TableRowHeader,
} from '@/components/ui/table'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { dayOf, daysBetween } from '@/lib/bjtime'
import {
  divRound,
  formatBps,
  formatDayWithWeekday,
  formatDaySpan,
  formatDiamonds,
  formatInteger,
  ratioBps,
} from '@/lib/format'
import { periodName } from '@/lib/period'
import type { Platform } from '@/types/common'
import type { FlowQuery } from '@/types/flow'
import type { PeriodDetail } from '@/types/periods'

import { componentName } from './period-model'
import { DAILY_COLUMNS, dailySortValue } from './period-sort'

type PlatformFilter = 'all' | Platform
type Measure = 'net' | 'orders'
type View = 'chart' | 'table'

const CHART_HEIGHT = 220

const MEASURE_LABEL: Record<Measure, string> = { net: '净钻石', orders: '订单' }

/** 这个筛选下的每日数据：统计格、柱状图或逐日表，三者用同一份数据，数字一定对得上。 */
type DailyContentProps = {
  query: FlowQuery
  measure: Measure
  view: View
  title: string
  /** 这一期有已经定格的账号：提醒每日数字是实时的。 */
  frozenNote: boolean
}

function DailyContent({ query, measure, view, title, frozenNote }: DailyContentProps) {
  const daily = useFlowDaily(query)
  const sum = daily.reduce(
    (t, d) => ({
      net: t.net + d.net_diamonds,
      orders: t.orders + d.order_count,
      refunds: t.refunds + d.refund_count,
      refundDiamonds: t.refundDiamonds + d.refund_diamonds,
    }),
    { net: 0, orders: 0, refunds: 0, refundDiamonds: 0 },
  )
  const rate = ratioBps(sum.refunds, sum.orders)
  const days = daily.length
  const value = (d: (typeof daily)[number]) => (measure === 'net' ? d.net_diamonds : d.order_count)
  const format = measure === 'net' ? formatDiamonds : (v: number) => `${formatInteger(v)} 单`
  // 表：默认新的日子在前
  const sort = useTableSort('daily_sort', DAILY_COLUMNS, { key: 'day', dir: 'desc' })

  return (
    <>
      <StatStrip label={`${title}的合计`}>
        <Stat label="净钻石" value={formatDiamonds(sum.net)} />
        <Stat label="订单" value={formatInteger(sum.orders)} note={rate === null ? undefined : `退款率 ${formatBps(rate)}`} />
        <Stat label="退款钻石" value={formatDiamonds(sum.refundDiamonds)} note={`${formatInteger(sum.refunds)} 单退款`} />
        <Stat
          label="日均净钻石"
          value={days > 0 ? formatDiamonds(divRound(sum.net, days)) : '—'}
          note={`共 ${days} 天`}
        />
      </StatStrip>
      <Panel>
        <PanelHeader
          title={`每日${MEASURE_LABEL[measure]}`}
          description={frozenNote ? `${title} · 实时流水` : title}
          actions={frozenNote && <Hint label="实时流水">已计算的账号按计算时定格的流水分成，见组件明细</Hint>}
        />
        {view === 'chart' ? (
          <PanelBody className="pt-4 pb-3">
            <DailyBars
              label={`${title}每日${MEASURE_LABEL[measure]}`}
              height={CHART_HEIGHT}
              data={daily.map((d) => ({ day: d.day, value: value(d) }))}
              formatValue={format}
              emptyText="无流水"
            />
          </PanelBody>
        ) : (
          <>
            <SortBar by={sort} labels={{ day: '日期', orders: '订单', refunds: '退款单', refundDiamonds: '退款钻石', net: '净钻石' }} />
            <Table density="compact" stickyHeader>
              <TableCaption>{`${title}每天的订单、退款和净钻石`}</TableCaption>
              <TableHeader>
                <TableRow>
                  <SortHead by={sort} col="day">
                    日期
                  </SortHead>
                  <SortHead by={sort} col="orders" numeric>
                    订单
                  </SortHead>
                  <SortHead by={sort} col="refunds" numeric>
                    退款单
                  </SortHead>
                  <SortHead by={sort} col="refundDiamonds" numeric>
                    退款钻石
                  </SortHead>
                  <SortHead by={sort} col="net" numeric>
                    净钻石
                  </SortHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {sort.apply(daily, dailySortValue).map((d) => (
                  <TableRow key={d.day}>
                    <TableRowHeader className="font-normal tabular-nums">{formatDayWithWeekday(d.day)}</TableRowHeader>
                    <TableCell numeric>
                      <Num value={d.order_count} />
                    </TableCell>
                    <TableCell numeric>
                      <Num value={d.refund_count} />
                    </TableCell>
                    <TableCell numeric>
                      <Num value={d.refund_diamonds} kind="diamonds" />
                    </TableCell>
                    <TableCell numeric>
                      <Num value={d.net_diamonds} kind="diamonds" negative="bad" />
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </>
        )}
      </Panel>
    </>
  )
}

function DailySkeleton() {
  return (
    <>
      <StatStrip label="正在加载">
        <StatSkeleton label="净钻石" />
        <StatSkeleton label="订单" />
        <StatSkeleton label="退款钻石" />
        <StatSkeleton label="日均净钻石" />
      </StatStrip>
      <div className="rounded-lg border border-line bg-surf px-(--panel-x) py-4">
        <Skeleton className="rounded-sm" style={{ height: CHART_HEIGHT }} />
      </div>
    </>
  )
}

/**
 * 「每日趋势」：这一期每天的流水。筛选（组件、平台、看什么、图或表）放在一行、在所有数字上面，
 * 统计格和图跟着同一组筛选走；换筛选时旧图淡一点留着，新数据到了再换，不闪骨架。
 */
export function DailyTab({ detail }: { detail: PeriodDetail }) {
  const can = useAccess()
  const { period } = detail
  const today = dayOf(liveNowSeconds())
  const [component, setComponent] = useState<number | 'all'>('all')
  const [platform, setPlatform] = useState<PlatformFilter>('all')
  const [measure, setMeasure] = useState<Measure>('net')
  const [view, setView] = useState<View>('chart')
  const [switching, startTransition] = useTransition()
  const componentLabelId = useId()

  if (today < period.start_day) {
    return (
      <Panel>
        <PanelHeader title="每日趋势" />
        <StateLine>{`本期 ${period.start_day} 开始`}</StateLine>
      </Panel>
    )
  }

  const to = period.end_day < today ? period.end_day : today
  const components = [...new Map(detail.records.map((r) => [r.component_id, componentName(r)])).entries()]
  const platformsOf = (id: number | 'all') =>
    new Set(detail.records.filter((r) => id === 'all' || r.component_id === id).map((r) => r.platform))
  const available = platformsOf(component)
  const query: FlowQuery = {
    from: period.start_day,
    to,
    ...(component === 'all' ? {} : { component_id: component }),
    ...(platform === 'all' ? {} : { platform }),
  }
  const allScope = can('incomeAll') ? '全部组件' : '与你有关的组件'
  const scope = component === 'all' ? allScope : (components.find(([id]) => id === component)?.[1] ?? '')
  const platformText = platform === 'all' ? '' : ` · ${platform === 'pe' ? '手机版' : '电脑版'}`
  const span = `${formatDaySpan(period.start_day, to)}${to < period.end_day ? ` · 截至今天，共 ${daysBetween(period.start_day, period.end_day) + 1} 天` : ''}`
  const title = `${periodName(period)} 结算期 ${scope}${platformText}`

  return (
    <div className="flex flex-col gap-5">
      <fieldset className="flex min-w-0 flex-wrap items-center gap-x-5 gap-y-2.5">
        <legend className="sr-only">筛选</legend>
        <div className="flex items-center gap-2">
          <span id={componentLabelId} className="text-sm text-ink2">
            组件
          </span>
          <Select<number | 'all'>
            value={component}
            onValueChange={(next) => {
              if (next === null) return
              startTransition(() => {
                setComponent(next)
                if (platform !== 'all' && !platformsOf(next).has(platform)) setPlatform('all')
              })
            }}
          >
            <SelectTrigger aria-labelledby={componentLabelId} className="h-[30px] w-44">
              <SelectValue>
                {(value: number | 'all') =>
                  value === 'all' ? '全部组件' : (components.find(([id]) => id === value)?.[1] ?? '')
                }
              </SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">全部组件</SelectItem>
              {components.map(([id, name]) => (
                <SelectItem key={id} value={id}>
                  {name}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        <ToggleGroup
          aria-label="平台"
          value={platform}
          onValueChange={(next) => startTransition(() => setPlatform(next))}
        >
          <ToggleGroupItem value="all">合计</ToggleGroupItem>
          <ToggleGroupItem value="pe" disabled={!available.has('pe')}>
            PE
          </ToggleGroupItem>
          <ToggleGroupItem value="pc" disabled={!available.has('pc')}>
            PC
          </ToggleGroupItem>
        </ToggleGroup>
        <ToggleGroup aria-label="看什么" value={measure} onValueChange={setMeasure}>
          <ToggleGroupItem value="net">净钻石</ToggleGroupItem>
          <ToggleGroupItem value="orders">订单</ToggleGroupItem>
        </ToggleGroup>
        <ToggleGroup aria-label="显示方式" value={view} onValueChange={setView}>
          <ToggleGroupItem value="chart">图</ToggleGroupItem>
          <ToggleGroupItem value="table">逐日表</ToggleGroupItem>
        </ToggleGroup>
        <span className="text-sm text-ink3 tabular-nums">{span}</span>
      </fieldset>
      <div
        aria-busy={switching || undefined}
        className={cn('flex flex-col gap-5 transition-opacity duration-(--dur-fast)', switching && 'opacity-60')}
      >
        <BlockBoundary what="每日数据" panel header={<PanelHeader title={title} />}>
          <Suspense fallback={<DailySkeleton />}>
            <DailyContent
              query={query}
              measure={measure}
              view={view}
              title={title}
              frozenNote={detail.records.some((r) => r.frozen)}
            />
          </Suspense>
        </BlockBoundary>
      </div>
    </div>
  )
}
