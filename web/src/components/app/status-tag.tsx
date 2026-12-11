import { cn } from 'cn'
import type * as React from 'react'

import { Badge } from '@/components/ui/badge'

import { STATUS, type StatusKey } from './status'

export type StatusTone = 'neutral' | 'ok' | 'warn' | 'bad'

type StatusTagProps = {
  /** 全站统一的状态（见 status.ts）：给了就用它的颜色和措辞；children 可以覆盖文字（如「失败 · 12:40」）。 */
  status?: StatusKey
  tone?: StatusTone
  children?: React.ReactNode
  className?: string
}

/**
 * 状态标签：圆点 + 文字（稿里的 .tag + .dot）。颜色只是辅助，文字本身要把状态说清楚，不能只靠颜色区分。
 * 不带圆点的普通标签（PE、二期、示例数据）直接用 ui/badge。
 */
function StatusTag({ status, tone, children, className }: StatusTagProps) {
  const preset = status ? STATUS[status] : null
  return (
    <Badge tone={tone ?? preset?.tone ?? 'neutral'} className={cn('tabular-nums', className)}>
      <span aria-hidden className="size-1.5 shrink-0 rounded-full bg-current" />
      {children ?? preset?.label}
    </Badge>
  )
}

export { StatusTag }
