import type * as React from 'react'
import { Link } from 'react-router'

import { useSampleDataInUse } from '@/api/sample'
import { NotificationsButton } from '@/app/shell/notifications'
import type { RouteHandle } from '@/app/route-handle'
import { IconArrowLeft } from '@/components/app/icons'
import { Badge } from '@/components/ui/badge'

type TopbarProps = {
  /** 页面标题（列表页、总览）；详情页给 back，标题由页面自己的 PageHeader 显示。 */
  title: string
  back?: RouteHandle['back']
  /** 窄屏时打开导航抽屉的按钮（由外壳传入，宽屏隐藏）。 */
  navTrigger: React.ReactNode
  /** 期间选择器、页面操作两个插槽的容器（见 topbar-slots.tsx）。 */
  periodSlotRef: (node: HTMLDivElement | null) => void
  actionsSlotRef: (node: HTMLDivElement | null) => void
}

/**
 * 顶栏（稿 A）：左边标题和「示例数据」，右边期间选择器、通知、页面操作。随页面滚动吸顶。
 * 「示例数据」只在开发服务器上选了示例身份时出现：正式构建里业务数据全部来自真接口，这个标签连同文字在构建时删掉。
 */
export function Topbar({ title, back, navTrigger, periodSlotRef, actionsSlotRef }: TopbarProps) {
  const sample = useSampleDataInUse()
  return (
    <header className="sticky top-0 z-30 flex min-h-14 flex-wrap items-center justify-between gap-x-3 gap-y-2 border-b border-line bg-surf px-4 py-2.5 shell:px-6">
      <div className="flex min-w-0 items-center gap-2.5">
        {navTrigger}
        {back ? (
          <Link to={back.to} className="inline-flex items-center gap-1.5 rounded-sm text-ink2 hover:text-ink">
            <IconArrowLeft />
            {back.label}
          </Link>
        ) : (
          <h1 className="truncate text-lg font-semibold text-ink">{title}</h1>
        )}
        {import.meta.env.DEV && sample && <Badge>示例数据</Badge>}
      </div>
      <div className="flex flex-wrap items-center gap-2">
        <div ref={periodSlotRef} className="contents" />
        <NotificationsButton />
        <div ref={actionsSlotRef} className="contents" />
      </div>
    </header>
  )
}
