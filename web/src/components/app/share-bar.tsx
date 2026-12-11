import { cn } from 'cn'

import { formatSharePercent } from '@/lib/format'
import type { Bps } from '@/types/common'

type ShareBarProps = {
  /** 比例，万分比（0–10000），超出范围按两端截断。 */
  bps: Bps
  /** 在条的右边显示百分比文字（稿 A 的「占比」列）。 */
  showValue?: boolean
  /** 条本身的类名，用来定宽：默认 72px（稿 A）；稿 C 的分成结构里用 flex-1。 */
  className?: string
}

/**
 * 占比细条：6px 高的底轨上一段图表主色（稿里的 .mb）。条是装饰，数值一定要有文字：
 * 要么 showValue，要么旁边自己写百分比（例如稿 C 右对齐 48px 宽的一列）。
 */
function ShareBar({ bps, showValue = false, className }: ShareBarProps) {
  const clamped = Math.min(Math.max(Math.trunc(bps), 0), 10_000)
  const width = `${Math.trunc(clamped / 100)}.${String(clamped % 100).padStart(2, '0')}%`
  const bar = (
    <span aria-hidden className={cn('block h-1.5 w-[72px] overflow-hidden rounded-[3px] bg-track', className)}>
      <span className="block h-full rounded-[3px] bg-mark" style={{ width }} />
    </span>
  )
  if (!showValue) return bar
  return (
    <span className="flex items-center gap-2">
      {bar}
      <span className="tabular-nums">{formatSharePercent(bps)}</span>
    </span>
  )
}

export { ShareBar }
