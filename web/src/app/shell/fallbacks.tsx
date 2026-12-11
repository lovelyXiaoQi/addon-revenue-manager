import { PageContent } from '@/components/app/page'
import { Skeleton } from '@/components/ui/skeleton'

/** 账号信息到手之前：只画出外壳的轮廓（侧栏底色、顶栏），不闪任何文字。 */
export function ShellFallback() {
  return (
    <div className="flex min-h-dvh bg-bg" aria-busy="true">
      <div className="hidden w-[232px] shrink-0 border-r border-line bg-side shell:block" />
      <div className="flex min-w-0 flex-1 flex-col">
        <div className="h-14 border-b border-line bg-surf" />
        <output className="sr-only">正在加载</output>
      </div>
    </div>
  )
}

/** 页面数据加载时的占位：一条统计格、两块面板的轮廓。 */
export function PageFallback() {
  return (
    <PageContent aria-busy="true">
      <output className="sr-only">正在加载</output>
      <Skeleton className="h-[86px] rounded-lg" />
      <div className="flex flex-wrap gap-5">
        <Skeleton className="h-72 min-w-0 flex-[2_1_560px] rounded-lg" />
        <Skeleton className="h-72 min-w-0 flex-[1_1_300px] rounded-lg" />
      </div>
    </PageContent>
  )
}
