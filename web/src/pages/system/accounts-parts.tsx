import { cn } from 'cn'
import { LoaderCircle } from 'lucide-react'
import type * as React from 'react'

import { IconAlert } from '@/components/app/icons'

/*
 * 网易账号页、拉取计划页共用的几个小部件。
 */

/**
 * 写在对话框、表单底部的错误（网易拒绝的原因、服务端的说明，原样显示）。提示区一直在页面上（读屏才会读出
 * 新出现的内容），没有错误时不占地方；不要放进带 gap 的 flex 容器里，否则空的时候也会多出一段间距。
 */
export function ProblemBox({ message, title, className }: { message: string | null; title?: string; className?: string }) {
  return (
    <div role="alert" className={className}>
      {message && (
        <p className="mt-4 flex gap-2 rounded-md bg-badbg px-3 py-2 text-sm text-bad">
          <IconAlert className="mt-0.5 size-3.5 shrink-0" />
          <span className="min-w-0 break-words">
            {title && <span className="font-medium">{title}：</span>}
            {message}
          </span>
        </p>
      )}
    </div>
  )
}

/** 正在进行的一句话（转圈 + 文字），读屏会读出来（output 自带 status 角色）。 */
export function BusyNote({ children, className }: { children: React.ReactNode; className?: string }) {
  return (
    <output className={cn('flex items-start gap-2 rounded-md bg-track px-3 py-2 text-sm text-ink', className)}>
      <LoaderCircle aria-hidden className="mt-0.5 size-4 shrink-0 animate-spin text-ink3" />
      <span>{children}</span>
    </output>
  )
}

/** 名称 / 内容的一列（窄屏一列，宽屏按容器宽度排成两列）。 */
export function Facts({ className, children }: { className?: string; children: React.ReactNode }) {
  return <dl className={cn('grid grid-cols-1 gap-x-8 sm:grid-cols-2', className)}>{children}</dl>
}

export function Fact({ term, children, wide, className }: { term: React.ReactNode; children: React.ReactNode; wide?: boolean; className?: string }) {
  return (
    <div className={cn('flex items-baseline gap-3 border-b border-line py-2 text-sm', wide && 'sm:col-span-2', className)}>
      <dt className="w-[5.5rem] shrink-0 text-ink3">{term}</dt>
      <dd className="min-w-0 flex-1 break-words text-ink">{children}</dd>
    </div>
  )
}
