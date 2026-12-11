import { cn } from 'cn'
import type * as React from 'react'

import { IconAlert } from '@/components/app/icons'

const TONES = {
  warn: 'bg-warnbg text-warn',
  bad: 'bg-badbg text-bad',
  neutral: 'bg-track text-ink2',
} as const

/**
 * 提醒框：浅色底、图标 + 文字（不只靠颜色）。结算期、打款页的对话框和面板里用：流水没拉全、会作废算好的分成、
 * 还没结束这类按下去之前要看清的事。
 */
export function Callout({
  tone = 'warn',
  title,
  children,
  className,
}: {
  tone?: keyof typeof TONES
  /** 加粗的第一句。 */
  title?: React.ReactNode
  children?: React.ReactNode
  className?: string
}) {
  return (
    <div className={cn('flex gap-2 rounded-md px-3 py-2 text-sm', TONES[tone], className)}>
      <IconAlert className="mt-0.5 size-3.5 shrink-0" />
      <div className="flex min-w-0 flex-col gap-1">
        {title && <p className="font-medium">{title}</p>}
        {children}
      </div>
    </div>
  )
}
