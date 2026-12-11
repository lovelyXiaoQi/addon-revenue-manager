import { cn } from 'cn'
import type * as React from 'react'

/* 通知设置里 QQ 机器人、模糊指令识别两块共用的小件：空值、代号、一组状态和其中的一行（时刻用 components/app/stamp）。 */

export const Dash = () => <span className="text-ink3">—</span>

export function Code({ children }: { children: React.ReactNode }) {
  return <code className="font-mono text-xs text-ink3">{children}</code>
}

/** 一组状态：小标题（可带一个动作）和若干行；after 是行下面的东西（能展开的清单）。 */
export function Group({ title, action, after, children }: { title: string; action?: React.ReactNode; after?: React.ReactNode; children: React.ReactNode }) {
  return (
    <section className="flex min-w-0 flex-col">
      <h3 className="flex min-h-7 items-center justify-between gap-2 border-b border-line2 pb-1 text-xs font-medium text-ink2">
        {title}
        {action}
      </h3>
      <dl className="flex flex-col">{children}</dl>
      {after}
    </section>
  )
}

export function Row({ term, children, className }: { term: string; children: React.ReactNode; className?: string }) {
  return (
    <div className="flex min-h-8 items-baseline gap-3 border-b border-line py-1.5 text-sm last:border-b-0">
      <dt className="w-[4.5rem] shrink-0 text-ink3">{term}</dt>
      <dd className={cn('flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-1 break-words text-ink tabular-nums', className)}>{children}</dd>
    </div>
  )
}
