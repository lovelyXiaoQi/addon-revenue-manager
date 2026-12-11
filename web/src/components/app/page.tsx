import { cn } from 'cn'
import type * as React from 'react'

/*
 * 页面骨架。外壳只给顶栏和侧栏，内容区的留白由页面自己用这两个组件决定：
 *
 * - 列表页、总览：<PageContent> 直接放面板（四周 --page-x，宽屏 --page-x-shell；面板之间 --page-gap）。页面标题在顶栏里。
 * - 详情页（结算期、组件、成员）：顶栏变成返回链接，页面先放 <PageHeader>（白底页头，h1 在这里），
 *   下面再放 <PageContent>。
 */

function PageContent({ className, ...props }: React.ComponentProps<'div'>) {
  return (
    <div
      data-slot="page-content"
      className={cn('flex min-w-0 flex-col gap-(--page-gap) p-(--page-x) shell:p-(--page-x-shell)', className)}
      {...props}
    />
  )
}

type PageHeaderProps = {
  /** 页面标题（h1）。 */
  title: React.ReactNode
  /** 标题前面的东西，例如稿 B 的「上一期」按钮。 */
  before?: React.ReactNode
  /** 标题后面同一行的东西：状态标签、下一期按钮、时间范围。 */
  after?: React.ReactNode
  /** 右侧的操作按钮。 */
  actions?: React.ReactNode
  /** 标题下面一行元信息（稿 C 的「网易账号 · 负责人 · 作品 ID」）。 */
  meta?: React.ReactNode
  /** 页头里再往下的内容，例如步骤条。 */
  children?: React.ReactNode
  /** 贴着页头底边的标签条（UrlTabsList）。 */
  tabs?: React.ReactNode
  className?: string
}

/** 详情页的页头：白底、底部细线，标题 18px（稿 B / 稿 C 的页头区）。 */
function PageHeader({ title, before, after, actions, meta, children, tabs, className }: PageHeaderProps) {
  return (
    <header
      data-slot="page-header"
      className={cn(
        'flex flex-col gap-3 border-b border-line bg-surf px-(--page-x) pt-4 shell:px-(--page-x-shell)',
        !tabs && 'pb-4',
        className,
      )}
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex min-w-0 flex-wrap items-center gap-2.5">
          {before}
          <h1 className="text-xl font-semibold text-ink">{title}</h1>
          {after}
        </div>
        {actions && <div className="flex flex-wrap items-center gap-2">{actions}</div>}
      </div>
      {meta && <div className="flex flex-wrap gap-x-7 gap-y-1.5 text-sm text-ink2">{meta}</div>}
      {children}
      {tabs}
    </header>
  )
}

export { PageContent, PageHeader }
