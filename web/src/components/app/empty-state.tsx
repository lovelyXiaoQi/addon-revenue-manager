import { cn } from 'cn'
import type * as React from 'react'

import { IconInbox } from '@/components/app/icons'

type EmptyStateProps = {
  /** 默认是一个收件箱线条图标。 */
  icon?: React.ReactNode
  title: React.ReactNode
  /**
   * @deprecated 空状态是一行（StateLine）：标题说空的是什么，加一个操作；不写这里会出现什么、怎么做。
   * 只为还没改完的页面保留，改完的页面不再传它。
   */
  description?: React.ReactNode
  /** 下一步的入口：按钮或链接。 */
  action?: React.ReactNode
  /** 紧凑版：放在面板里、列表里时用，上下留白小一些。 */
  compact?: boolean
  className?: string
}

/**
 * 整页的空状态（图标 + 一句标题 + 操作）：只用在整页就是一个状态的地方（找不到页面、无权查看、发布单）。
 * 面板、表格里的空、加载、出错用下面的 StateLine。
 */
function EmptyState({ icon, title, description, action, compact = false, className }: EmptyStateProps) {
  return (
    <div
      data-slot="empty-state"
      className={cn(
        'flex flex-col items-center text-center',
        compact ? 'gap-1.5 px-4 py-8' : 'gap-2 px-6 py-14',
        className,
      )}
    >
      <span aria-hidden className="mb-1 grid size-10 place-items-center rounded-full bg-track text-ink3">
        {icon ?? <IconInbox className="size-[18px]" />}
      </span>
      <p className="text-md font-medium text-ink">{title}</p>
      {description && <p className="max-w-[46ch] text-sm text-ink2">{description}</p>}
      {action && <div className="mt-2 flex flex-wrap items-center justify-center gap-2">{action}</div>}
    </div>
  )
}

/**
 * 一行的状态（全站界面规范第 5 节）：空、加载、出错都是一行字，加至多一个下一步的操作，不加说明段落。
 * 放在面板里、表格的位置上；表格里的空行用 <TableCell colSpan> 包一个。
 *
 *   <StateLine action={<Button size="sm">记打款</Button>}>没有打款记录</StateLine>
 *   <StateLine action={<Button size="sm" onClick={clear}>清除筛选</Button>}>无匹配记录</StateLine>
 *   <StateLine kind="loading">正在读取打款记录…</StateLine>
 *   <StateLine kind="error" action={<Button size="sm" onClick={retry}>重试</Button>}>读取打款记录失败（http_502）</StateLine>
 *
 * 加载：role=status、aria-busy；出错：role=alert、红字。区分全量空、筛选空和无权限，只给有权限、能做的操作。
 */
function StateLine({
  kind = 'empty',
  children,
  action,
  className,
}: {
  kind?: 'empty' | 'loading' | 'error'
  children: React.ReactNode
  action?: React.ReactNode
  className?: string
}) {
  return (
    <div
      data-slot="state-line"
      role={kind === 'error' ? 'alert' : kind === 'loading' ? 'status' : undefined}
      aria-busy={kind === 'loading' || undefined}
      className={cn(
        'flex min-h-11 flex-wrap items-center gap-x-3 gap-y-1.5 px-(--panel-x) py-2 text-sm',
        kind === 'error' ? 'text-bad' : 'text-ink3',
        className,
      )}
    >
      <span className="min-w-0">{children}</span>
      {action}
    </div>
  )
}

export { EmptyState, StateLine }
