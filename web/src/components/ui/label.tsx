import { cn } from 'cn'
import type * as React from 'react'

/** 表单标签。htmlFor 必填：标签总要指向一个控件，读屏软件和点击聚焦都靠它。 */
type LabelProps = React.ComponentProps<'label'> & { htmlFor: string }

function Label({ className, htmlFor, children, ...props }: LabelProps) {
  return (
    <label
      data-slot="label"
      htmlFor={htmlFor}
      className={cn(
        'inline-flex items-center gap-2 text-sm font-medium text-ink select-none peer-disabled:cursor-not-allowed peer-disabled:opacity-50',
        className,
      )}
      {...props}
    >
      {children}
    </label>
  )
}

export { Label }
