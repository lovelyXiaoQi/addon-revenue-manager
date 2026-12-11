import { cn } from 'cn'
import type * as React from 'react'

/**
 * 加载占位块：底轨色、缓慢呼吸（减弱动效时不动，见 styles/base.css）。
 * 只用来占住内容的位置，读屏软件不必读它；加载状态由外层的 aria-busy 说明。
 */
function Skeleton({ className, ...props }: React.ComponentProps<'div'>) {
  return (
    <div
      data-slot="skeleton"
      aria-hidden
      className={cn('animate-pulse rounded-md bg-track', className)}
      {...props}
    />
  )
}

export { Skeleton }
