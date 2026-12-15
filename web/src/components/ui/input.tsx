import { Input as InputPrimitive } from '@base-ui/react/input'
import { cn } from 'cn'
import type * as React from 'react'

const inputClassName =
  'h-8 w-full min-w-0 rounded-md border border-line2 bg-surf px-2.5 text-base text-ink transition-colors duration-(--dur-fast) outline-none placeholder:text-ink3 hover:border-ink3 focus-visible:border-acc focus-visible:outline-1 focus-visible:outline-offset-0 focus-visible:outline-acc disabled:cursor-not-allowed disabled:bg-track disabled:text-ink3 aria-invalid:border-bad aria-invalid:focus-visible:outline-bad read-only:bg-track'

function Input({ className, type, ...props }: React.ComponentProps<'input'>) {
  return (
    <InputPrimitive
      type={type}
      data-slot="input"
      className={cn(inputClassName, className)}
      {...props}
    />
  )
}

/**
 * 带单位的输入框：单位固定在框的尾部（「元」「%」「分钟」）。框尾的单位只是给眼睛看的（aria-hidden），
 * 标签里也要写上单位（「金额（元）」），读屏才读得到。
 *
 *   <UnitInput unit="元" inputMode="decimal" placeholder="0.00" … />
 */
function UnitInput({ unit, className, containerClassName, ...props }: React.ComponentProps<'input'> & { unit: string; containerClassName?: string }) {
  return (
    <div data-slot="unit-input" className={cn('relative', containerClassName)}>
      <Input className={cn('pr-9 tabular-nums', className)} {...props} />
      <span aria-hidden className="pointer-events-none absolute inset-y-0 right-2.5 grid place-items-center text-sm text-ink3">
        {unit}
      </span>
    </div>
  )
}

export { Input, inputClassName, UnitInput }
