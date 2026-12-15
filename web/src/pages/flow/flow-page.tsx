import { useSuspenseQueries } from '@tanstack/react-query'
import { cn } from 'cn'
import { Download } from 'lucide-react'
import { Suspense, useDeferredValue } from 'react'
import { useSearchParams } from 'react-router'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage } from '@/api/http'
import { componentFlowsQuery, flowDailyQuery, useExportFlow } from '@/api/queries/flow'
import { useAccess } from '@/app/access'
import { TopbarActions } from '@/app/shell/topbar-slots'
import { DailyBars } from '@/components/app/daily-bars'
import { StateLine } from '@/components/app/empty-state'
import { PageContent } from '@/components/app/page'
import { Panel, PanelBody, PanelHeader } from '@/components/app/panel'
import { Stat, StatSkeleton, StatStrip } from '@/components/app/stat-strip'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { useListingFlags } from '@/pages/components/use-listing-flags'
import { DisputesEntry } from '@/pages/periods/disputes-entry'
import { dayOf } from '@/lib/bjtime'
import { divRound, formatBps, formatClock, formatDiamonds, formatInteger, formatShortDateTime, ratioBps } from '@/lib/format'

import { downloadUrl } from './download'
import {
  flowQueryOf,
  flowRows,
  latestSuccess,
  netByPlatform,
  readFlowFilter,
  sumRows,
  writeFlowFilter,
  type FlowFilter,
  type FlowFilterChange,
  type FlowRow,
} from './flow-model'
import { FlowTable } from './flow-table'
import { FlowToolbar } from './flow-toolbar'

const CHART_HEIGHT = 200

const PLATFORM_NAME = { all: '两个平台合计', pe: '手机版', pc: '电脑版' } as const

/** 导出进行中的那条提示（同一时间只有一条，结束时换成结果）。 */
const EXPORT_TOAST = 'flow-export'

/**
 * 顶栏的「导出 CSV」：按现在的筛选条件导出（每个「组件 × 平台」每天一行）。先把文件取回来再交给浏览器保存：
 * 进行中按钮转圈、右下角一条「正在导出」；会话失效回登录页；参数不对、没权限时那条提示换成「导出失败」
 * 和服务端的说明，不会存下一个装着错误内容的文件。
 */
function ExportButton({ filter }: { filter: FlowFilter }) {
  const exporting = useExportFlow({
    onError: (error) => toast.error('导出失败', { id: EXPORT_TOAST, description: errorMessage(error, '') || undefined }),
  })
  const run = () => {
    toast.loading(`正在导出 ${filter.range.span}`, { id: EXPORT_TOAST })
    exporting.mutate(flowQueryOf(filter), {
      onSuccess: (file) => {
        downloadUrl(file.url, file.file_name)
        toast.success(`已导出 ${file.file_name}`, { id: EXPORT_TOAST })
      },
    })
  }
  return (
    <Button onClick={run} loading={exporting.isPending}>
      {!exporting.isPending && <Download aria-hidden />}
      {exporting.isPending ? '正在导出' : '导出 CSV'}
    </Button>
  )
}

/** 统计条：净钻石、订单、退款钻石、日均。数字只算选中的组件和平台，与下面的图和表是同一份数据。 */
function FlowStats({ rows, filter }: { rows: readonly FlowRow[]; filter: FlowFilter }) {
  const total = sumRows(rows)
  const byPlatform = netByPlatform(rows)
  const rate = ratioBps(total.refund_count, total.order_count)
  const both = filter.platform === 'all' && byPlatform.pe > 0 && byPlatform.pc > 0
  return (
    <StatStrip label={`${filter.range.label}的流水概况`}>
      <Stat
        label="净钻石"
        value={formatDiamonds(total.net_diamonds)}
        note={both ? `PE ${formatDiamonds(byPlatform.pe)} · PC ${formatDiamonds(byPlatform.pc)}` : undefined}
      />
      <Stat
        label="订单"
        value={formatInteger(total.order_count)}
        note={rate === null ? undefined : `退款 ${formatInteger(total.refund_count)} 单 · 退款率 ${formatBps(rate)}`}
      />
      <Stat label="退款钻石" value={formatDiamonds(total.refund_diamonds)} note={`总钻石 ${formatDiamonds(total.gross_diamonds)}`} />
      <Stat
        label="日均净钻石"
        value={formatDiamonds(divRound(total.net_diamonds, filter.range.days))}
        note={`${filter.range.span} · ${filter.range.days} 天`}
      />
    </StatStrip>
  )
}

/** 选中的组件 / 平台（可见范围），图的标题小字和读屏用。 */
function scopeText(filter: FlowFilter, rows: readonly FlowRow[], all: boolean): string {
  const who =
    filter.component !== null
      ? rows[0]?.flow.name || rows[0]?.flow.item_id || '这个组件'
      : filter.account !== null
        ? `${rows[0]?.flow.account_label ?? '这个账号'}的组件`
        : all
          ? '全部组件'
          : '与你有关的组件'
  return `${who} · ${PLATFORM_NAME[filter.platform]}`
}

/** 这段时间一个能看的组件都没有：能看全部的是「没有组件」，只看自己的是「没有与你有关的组件」（可见范围）。 */
function NothingVisible({ all }: { all: boolean }) {
  return (
    <Panel>
      <PanelHeader title="按组件" />
      <StateLine>{all ? '没有组件' : '没有与你有关的组件'}</StateLine>
    </Panel>
  )
}

/** 筛选之后一个组件都不剩（选了没有这个平台的组件、这个账号下没有组件……）：清除筛选。 */
function NoMatch({ filter, onChange }: { filter: FlowFilter; onChange: (change: FlowFilterChange) => void }) {
  const platformOnly = filter.platform !== 'all'
  return (
    <Panel>
      <PanelHeader title="按组件" />
      <StateLine
        action={
          <>
            {platformOnly && (
              <Button size="sm" onClick={() => onChange({ platform: 'all' })}>
                两个平台合计
              </Button>
            )}
            <Button size="sm" onClick={() => onChange({ account: null, component: null, platform: 'all' })}>
              清除筛选
            </Button>
          </>
        }
      >
        {platformOnly ? `无匹配组件（${PLATFORM_NAME[filter.platform]}）` : '无匹配组件'}
      </StateLine>
    </Panel>
  )
}

/** 统计条、每日净钻石、按组件的表。三块用同一个时间范围和筛选，数字对得上。 */
function FlowContent({ filter, onChange }: { filter: FlowFilter; onChange: (change: FlowFilterChange) => void }) {
  const can = useAccess()
  const all = can('incomeAll')
  const flags = useListingFlags()
  const [flows, daily] = useSuspenseQueries({
    queries: [componentFlowsQuery({ from: filter.range.from, to: filter.range.to }), flowDailyQuery(flowQueryOf(filter))],
  })
  const now = liveNowSeconds()
  const today = dayOf(now)

  if (flows.data.length === 0) return <NothingVisible all={all} />
  // 从未上架的组件不列、不计数（组件列表的 never_listed）
  const rows = flowRows(flows.data, filter).filter((r) => !flags.unlisted.has(r.flow.component_id))
  if (rows.length === 0) return <NoMatch filter={filter} onChange={onChange} />

  const latest = latestSuccess(rows)
  const scope = scopeText(filter, rows, all)
  const total = sumRows(rows)
  // 选的日子里一单都没有：表里全是 0，不如直接说没有流水（组件还在，换个范围就有）
  const empty = total.order_count === 0 && total.gross_diamonds === 0 && total.refund_count === 0
  const query = flowQueryOf(filter)
  return (
    <>
      <DisputesEntry
        query={{ from: query.from, to: query.to, component_id: query.component_id, platform: query.platform, account_id: query.account_id }}
      />
      <FlowStats rows={rows} filter={filter} />
      <Panel>
        <PanelHeader
          title="每日净钻石"
          description={`${filter.range.span} · ${scope}${latest > 0 ? ` · 截至 ${formatShortDateTime(latest)}` : ''}`}
        />
        <PanelBody className="pt-4 pb-3">
          <DailyBars
            label={`${filter.range.label}每日净钻石（${scope}）`}
            height={CHART_HEIGHT}
            data={daily.data.map((d) => ({ day: d.day, value: d.net_diamonds }))}
            dayNote={(day) => (day === today && latest > 0 ? `今天截至 ${formatClock(latest)}` : undefined)}
            emptyText="无流水"
          />
        </PanelBody>
      </Panel>
      <Panel>
        <PanelHeader title="按组件" description={all ? `${rows.length} 个组件` : `与你有关的 ${rows.length} 个组件`} />
        {empty ? (
          <StateLine>{`${filter.range.span} 无流水`}</StateLine>
        ) : (
          <FlowTable rows={rows} range={filter.range} platform={filter.platform} now={now} />
        )}
      </Panel>
    </>
  )
}

function ContentSkeleton() {
  return (
    <>
      <StatStrip label="正在加载流水">
        <StatSkeleton label="净钻石" />
        <StatSkeleton label="订单" />
        <StatSkeleton label="退款钻石" />
        <StatSkeleton label="日均净钻石" />
      </StatStrip>
      <div aria-busy="true" className="rounded-lg border border-line bg-surf">
        <div className="border-b border-line px-(--panel-x) py-3">
          <Skeleton className="h-5 w-48" />
        </div>
        <div className="flex gap-2.5 px-(--panel-x) pt-4 pb-3">
          <div className="w-9 shrink-0" />
          <div className="flex min-w-0 flex-1 flex-col gap-1.5">
            <Skeleton className="rounded-sm" style={{ height: CHART_HEIGHT }} />
            <div className="h-4" />
          </div>
        </div>
      </div>
      <div aria-busy="true" className="rounded-lg border border-line bg-surf">
        <div className="border-b border-line px-(--panel-x) py-3">
          <Skeleton className="h-5 w-24" />
        </div>
        <div className="flex flex-col gap-3 px-(--panel-x) py-4">
          {[0, 1, 2, 3, 4].map((i) => (
            <Skeleton key={i} className="h-5" />
          ))}
        </div>
      </div>
    </>
  )
}

/**
 * 流水：一段日子里每天的净钻石（两个平台合计或单看一个平台）、按组件的合计，按网易账号、组件筛选，导出 CSV。
 * 筛选条件都在地址栏里。换条件时旧的数字淡一点留着，新数据到了再换，不闪骨架。
 * 只有「看自己的」权限的人，接口只给与他有关的组件（负责的、有分成的、单独授权的），页面上写明这个可见范围。
 * 链接里的日期不合法时按上期显示，并说一句。
 */
export function FlowPage() {
  const today = dayOf(liveNowSeconds())
  const [params, setParams] = useSearchParams()
  const search = params.toString()
  const shownSearch = useDeferredValue(search)
  const stale = shownSearch !== search
  const filter = readFlowFilter(params, today)
  const shown = readFlowFilter(new URLSearchParams(shownSearch), today)

  const update = (change: FlowFilterChange) =>
    setParams((prev) => writeFlowFilter(prev, change), { replace: true, preventScrollReset: true })

  return (
    <PageContent>
      <TopbarActions>
        <ExportButton filter={filter} />
      </TopbarActions>
      <FlowToolbar filter={filter} today={today} onChange={update} />
      {filter.rangeFallback && (
        <output className="block text-sm text-warn">
          日期无效，已显示上期
        </output>
      )}
      <div aria-busy={stale || undefined} className={cn('flex flex-col gap-(--page-gap) transition-opacity duration-(--dur-fast)', stale && 'opacity-60')}>
        <Suspense fallback={<ContentSkeleton />}>
          <FlowContent filter={shown} onChange={update} />
        </Suspense>
      </div>
    </PageContent>
  )
}
