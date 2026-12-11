import { PageContent } from '@/components/app/page'
import { Skeleton } from '@/components/ui/skeleton'

/** 面板里一张表加载时的样子：几行占位条。 */
export function TableSkeleton({ rows = 4 }: { rows?: number }) {
  return (
    <div aria-busy="true" className="flex flex-col gap-3 px-(--panel-x) py-4">
      {Array.from({ length: rows }, (_, i) => (
        <Skeleton key={i} className="h-5" />
      ))}
    </div>
  )
}

/** 结算期列表加载时：一块面板的轮廓。 */
export function PeriodsSkeleton() {
  return (
    <PageContent aria-busy="true">
      <output className="sr-only">正在加载结算期</output>
      <div className="rounded-lg border border-line bg-surf">
        <div className="border-b border-line px-(--panel-x) py-3">
          <Skeleton className="h-5 w-32" />
        </div>
        <TableSkeleton rows={5} />
      </div>
    </PageContent>
  )
}

/** 结算期详情加载时：页头（标题、四步、标签条）和两列面板的轮廓，与加载完的版面一致，不跳动。 */
export function PeriodDetailSkeleton() {
  return (
    <div aria-busy="true">
      <output className="sr-only">正在加载结算期</output>
      <div className="flex flex-col gap-3.5 border-b border-line bg-surf px-(--page-x) pt-4 shell:px-(--page-x-shell)">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2.5">
            <Skeleton className="size-8" />
            <Skeleton className="h-6 w-36" />
            <Skeleton className="size-8" />
            <Skeleton className="h-[22px] w-20 rounded-sm" />
          </div>
          <div className="flex gap-2">
            <Skeleton className="h-8 w-24" />
            <Skeleton className="h-8 w-24" />
            <Skeleton className="h-8 w-20" />
          </div>
        </div>
        <div className="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-2.5">
          {[0, 1, 2, 3].map((i) => (
            <Skeleton key={i} className="h-[52px] rounded-lg" />
          ))}
        </div>
        <div className="flex gap-[22px] pb-2.5">
          {[0, 1, 2, 3, 4].map((i) => (
            <Skeleton key={i} className="h-5 w-14" />
          ))}
        </div>
      </div>
      <PageContent>
        <div className="flex flex-wrap items-start gap-5">
          <Skeleton className="h-72 min-w-0 flex-[3_1_640px] rounded-lg" />
          <Skeleton className="h-72 min-w-0 flex-[1_1_300px] rounded-lg" />
        </div>
      </PageContent>
    </div>
  )
}
