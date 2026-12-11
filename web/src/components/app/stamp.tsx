import { cn } from 'cn'
import { createContext, use } from 'react'
import type * as React from 'react'

import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { dayOf } from '@/lib/bjtime'
import { formatDayStamp, formatFullDateTime, formatStamp } from '@/lib/format'
import type { UnixSeconds } from '@/types/common'

import { useToggleTip } from './use-toggle-tip'

const InControl = createContext(false)

/**
 * 包住本身就是一个按钮或链接的一块（手机列表里可以点的一项）：里面的 Stamp 只是文字（按钮、链接里不能再放按钮），
 * 完整时间放在 title 里，点进去（展开、详情）能看到。
 */
export function InsideControl({ children }: { children: React.ReactNode }) {
  return <InControl value>{children}</InControl>
}

/**
 * 列表里的紧凑时间（formatStamp 的写法：今天「13:10」、今年「12-06 21:04」、别的年份带年）。悬停、键盘聚焦出现到秒的
 * 北京时间，触屏点一下出现、再点收起；读屏一并读出完整时间。全站的紧凑时间都用它，不再自己拼 title。
 * day：只写日子（「12-06」，别的年份带年），完整时间照样到秒。
 */
export function Stamp({ at, now, day = false, className }: { at: UnixSeconds; now: UnixSeconds; day?: boolean; className?: string }) {
  const inControl = use(InControl)
  const tip = useToggleTip()
  if (!Number.isInteger(at)) return <span className={className}>{formatStamp(at, now)}</span>
  const short = day ? formatDayStamp(dayOf(at), dayOf(now)) : formatStamp(at, now)
  const full = `${formatFullDateTime(at)} 北京时间`
  const iso = new Date(at * 1000).toISOString()
  if (inControl) {
    return (
      <time dateTime={iso} title={full} className={cn('tabular-nums', className)}>
        {short}
      </time>
    )
  }
  return (
    <Tooltip open={tip.open} onOpenChange={tip.onOpenChange}>
      <TooltipTrigger
        closeOnClick={false}
        render={
          <button
            type="button"
            // 读屏读紧凑写法加完整时间（看得见的字在名字里，语音操作照样点得到）
            aria-label={`${short}（${full}）`}
            {...tip.trigger}
            className={cn('cursor-default rounded-sm text-left tabular-nums', className)}
          />
        }
      >
        <time dateTime={iso}>{short}</time>
      </TooltipTrigger>
      <TooltipContent className="tabular-nums">{full}</TooltipContent>
    </Tooltip>
  )
}
