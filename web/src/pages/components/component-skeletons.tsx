import { cn } from 'cn'

import { PageContent } from '@/components/app/page'
import { StatSkeleton, StatStrip } from '@/components/app/stat-strip'
import { Skeleton } from '@/components/ui/skeleton'

/*
 * 加载时的占位，与加载完的版面一致（尺寸照稿 C），换成真内容时不跳动。
 * 外层带 aria-busy 和一句看不见的「正在加载」，占位块本身对读屏软件隐藏。
 */

/** 列表一行：名称 + 平台标签、账号 · 负责人 + 数字（稿 C 的 .li，10px 16px）。 */
function RowSkeleton() {
  return (
    <div className="flex flex-col gap-[3px] border-b border-line px-(--panel-x) py-2.5">
      <span className="flex items-center gap-1.5">
        <Skeleton className="my-0.5 h-4 w-20" />
        <Skeleton className="h-[22px] w-7 rounded-sm" />
      </span>
      <span className="flex justify-between">
        <Skeleton className="my-0.5 h-3.5 w-24" />
        <Skeleton className="my-0.5 h-3.5 w-14" />
      </span>
    </div>
  )
}

/** 列表那一栏：标题、搜索框、账号按钮、几行。 */
export function ListSkeleton() {
  return (
    <div aria-hidden className="flex flex-col">
      <div className="flex flex-col gap-2.5 border-b border-line px-(--panel-x) pt-3.5 pb-3">
        <div className="flex h-7 items-center gap-2">
          <Skeleton className="h-5 w-10" />
          <Skeleton className="h-[22px] w-7 rounded-sm" />
        </div>
        <Skeleton className="h-8" />
        <div className="flex gap-1.5">
          {[44, 56, 56, 56].map((w, i) => (
            <Skeleton key={i} className="h-[26px]" style={{ width: w }} />
          ))}
        </div>
      </div>
      {[0, 1, 2, 3, 4, 5].map((i) => (
        <RowSkeleton key={i} />
      ))}
    </div>
  )
}

/** 统计格 + 每日柱的占位（流水标签的上半部分）。 */
export function FlowSkeleton({ chartHeight }: { chartHeight: number }) {
  return (
    <>
      <StatStrip label="正在加载">
        <StatSkeleton label="本期净钻石" />
        <StatSkeleton label="订单" />
        <StatSkeleton label="本期分得" />
      </StatStrip>
      <ChartPanelSkeleton chartHeight={chartHeight} />
    </>
  )
}

/** 每日柱那块面板的占位：标题行、图。 */
export function ChartPanelSkeleton({ chartHeight }: { chartHeight: number }) {
  return (
    <div aria-busy="true" className="rounded-lg border border-line bg-surf">
      <div className="flex items-center justify-between gap-3 border-b border-line px-(--panel-x) py-3">
        <Skeleton className="h-5 w-56" />
        <Skeleton className="h-7 w-32" />
      </div>
      <div className="flex gap-2.5 px-(--panel-x) pt-4 pb-3">
        <div className="w-9 shrink-0" />
        <div className="flex min-w-0 flex-1 flex-col gap-1.5">
          <Skeleton className="rounded-sm" style={{ height: chartHeight }} />
          <div className="h-4" />
        </div>
      </div>
    </div>
  )
}

/** 一块面板的占位：标题行和几行内容。 */
export function PanelSkeleton({ rows = 3, className }: { rows?: number; className?: string }) {
  return (
    <div aria-busy="true" className={cn('min-w-0 rounded-lg border border-line bg-surf', className)}>
      <div className="border-b border-line px-(--panel-x) py-3">
        <Skeleton className="h-5 w-24" />
      </div>
      <div className="flex flex-col gap-3 px-(--panel-x) py-4">
        {Array.from({ length: rows }, (_, i) => (
          <Skeleton key={i} className="h-5" />
        ))}
      </div>
    </div>
  )
}

/** 详情那一栏：页头（标题、状态、按钮、元信息、标签条）和流水标签的轮廓。 */
export function DetailSkeleton() {
  return (
    <div aria-busy="true">
      <output className="sr-only">正在加载组件</output>
      <div className="flex flex-col gap-3 border-b border-line bg-surf px-(--page-x) pt-4 shell:px-(--page-x-shell)">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2.5">
            <Skeleton className="h-6 w-28" />
            <Skeleton className="h-[22px] w-16 rounded-sm" />
          </div>
          <div className="flex gap-2">
            <Skeleton className="h-8 w-16" />
            <Skeleton className="h-8 w-24" />
          </div>
        </div>
        <div className="flex flex-wrap gap-x-7 gap-y-1.5">
          <Skeleton className="h-5 w-40" />
          <Skeleton className="h-5 w-24" />
          <Skeleton className="h-5 w-56" />
        </div>
        <div className="flex gap-[22px] pb-2.5">
          {[0, 1, 2, 3].map((i) => (
            <Skeleton key={i} className="h-5 w-10" />
          ))}
        </div>
      </div>
      <PageContent>
        <FlowSkeleton chartHeight={180} />
      </PageContent>
    </div>
  )
}

/** 整个工作台第一次加载：宽屏列表和详情并排；窄屏只画当前那一步。 */
export function WorkbenchSkeleton({ selected }: { selected: boolean }) {
  return (
    <div aria-busy="true" className="split:flex split:items-start">
      <output className="sr-only">正在加载组件</output>
      <div
        className={cn(
          'p-(--page-x) shell:p-(--page-x-shell) split:sticky split:top-14 split:h-[calc(100dvh-3.5rem)] split:w-[300px] split:shrink-0 split:p-0',
          selected && 'hidden split:block',
        )}
      >
        <div className="h-full overflow-hidden rounded-lg border border-line bg-surf split:rounded-none split:border-0 split:border-r">
          <ListSkeleton />
        </div>
      </div>
      <div className={cn('min-w-0 flex-1', !selected && 'hidden split:block')}>
        {selected ? (
          <DetailSkeleton />
        ) : (
          <div className="p-6">
            <Skeleton className="h-56 rounded-lg" />
          </div>
        )}
      </div>
    </div>
  )
}
