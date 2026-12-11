import { cn } from 'cn'
import type * as React from 'react'

/** 稿 C 的 .kv 列表（「拉取设置」面板）：一行一对「名称 / 内容」，名称 76px 宽、辅助色，行间细线。 */
export function KvList({ className, children }: { className?: string; children: React.ReactNode }) {
  return <dl className={cn('flex flex-col', className)}>{children}</dl>
}

export function Kv({ term, children, className }: { term: React.ReactNode; children: React.ReactNode; className?: string }) {
  return (
    <div className={cn('flex items-baseline gap-3 border-b border-line py-[9px] text-sm last:border-b-0', className)}>
      <dt className="w-[76px] shrink-0 text-ink3">{term}</dt>
      <dd className="min-w-0 flex-1 text-ink">{children}</dd>
    </div>
  )
}
