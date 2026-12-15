import { cn } from 'cn'
import { Children } from 'react'
import type * as React from 'react'

import { useHighlightOnChange } from '@/components/motion/highlight'
import { Skeleton } from '@/components/ui/skeleton'

/*
 * 统计条：一排数字格，格与格之间 1px 细线（稿 A、稿 C 顶部的「本期净钻石 / 订单 / …」）。
 * 语义是一个 <dl>：每格的名称是 dt，数值和下面的小字是 dd。
 *
 *   <StatStrip label="本结算期概况">
 *     <Stat label="本期净钻石" value="4,463,800" note="已剔除退款 · 较上期 +8.2%" />
 *     <Suspense fallback={<StatSkeleton label="订单" />}><OrdersStat /></Suspense>   ← 每格可以各自取数据
 *   </StatStrip>
 *
 * 列数按容器宽度变化（容器查询）：4 格时 1 → 2（≥320px）→ 4（≥848px）列，
 * 不会出现「3 + 1」那种最后一行空出格子的情况。
 */

const COLUMNS: Record<number, string> = {
  1: 'grid-cols-1',
  2: 'grid-cols-1 @[20rem]:grid-cols-2',
  3: 'grid-cols-1 @[40rem]:grid-cols-3',
  4: 'grid-cols-1 @[20rem]:grid-cols-2 @[53rem]:grid-cols-4',
}

type StatStripProps = {
  /** 整条的名字，读屏软件用（如「本结算期概况」）。 */
  label: string
  /** <Stat>（或者外面包了 Suspense 的、最终渲染出 <Stat> 的组件）。 */
  children: React.ReactNode
  className?: string
}

function StatStrip({ label, children, className }: StatStripProps) {
  const count = Children.toArray(children).length
  const columns = COLUMNS[count] ?? 'grid-cols-[repeat(auto-fit,minmax(min(210px,100%),1fr))]'
  return (
    <section aria-label={label} className={cn('@container', className)}>
      <dl className={cn('grid gap-px overflow-hidden rounded-lg border border-line bg-line', columns)}>{children}</dl>
    </section>
  )
}

type StatProps = {
  label: React.ReactNode
  value: React.ReactNode
  /** 数值下面的小字：对比、说明。 */
  note?: React.ReactNode
  /** 数值本身（金额、计数）：刷新后变了，数值的底色闪一次。不给就不闪（换结算期、换条件时整格重新加载，不算）。 */
  changed?: number | string | null
}

/** 统计条里的一格。 */
function Stat({ label, value, note, changed }: StatProps) {
  const ref = useHighlightOnChange<HTMLElement>(changed, 'value')
  return (
    <div className="flex min-w-0 flex-col gap-0.5 bg-surf px-4 py-3.5">
      <dt className="text-xs text-ink3">{label}</dt>
      <dd ref={ref} className="-mx-1 self-start rounded-sm px-1 text-2xl font-semibold text-ink tabular-nums">
        {value}
      </dd>
      {note && <dd className="text-xs text-ink2">{note}</dd>}
    </div>
  )
}

/** 一格在加载时的样子：名称照常显示，数值和小字是占位块。 */
function StatSkeleton({ label }: { label: React.ReactNode }) {
  return (
    <div aria-busy="true" className="flex min-w-0 flex-col gap-0.5 bg-surf px-4 py-3.5">
      <dt className="text-xs text-ink3">{label}</dt>
      <dd>
        <Skeleton className="my-1 h-5 w-28" />
      </dd>
      <dd>
        <Skeleton className="my-0.5 h-3.5 w-36" />
      </dd>
    </div>
  )
}

export { Stat, StatSkeleton, StatStrip }
