import { cn } from 'cn'
import type * as React from 'react'

/** 多行输入（备注之类）。外观与 input 一致；高度随内容增长，最少两行半。 */
function Textarea({ className, ...props }: React.ComponentProps<'textarea'>) {
  return (
    <textarea
      data-slot="textarea"
      className={cn(
        'field-sizing-content min-h-16 w-full min-w-0 rounded-md border border-line2 bg-surf px-2.5 py-1.5 text-base text-ink transition-colors duration-(--dur-fast) outline-none placeholder:text-ink3 hover:border-ink3 focus-visible:border-acc focus-visible:outline-1 focus-visible:outline-offset-0 focus-visible:outline-acc disabled:cursor-not-allowed disabled:bg-track disabled:text-ink3 aria-invalid:border-bad aria-invalid:focus-visible:outline-bad read-only:bg-track',
        className,
      )}
      {...props}
    />
  )
}

export { Textarea }
