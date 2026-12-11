import { cn } from 'cn'
import { useId } from 'react'
import type * as React from 'react'

import { IconAlert } from '@/components/app/icons'
import { Label } from '@/components/ui/label'

/** 手机上输入框的字至少 16px，否则 iOS 聚焦时会放大页面；宽屏回到正文字号。 */
export const FIELD_INPUT_CLASS = 'text-lg sm:text-base'

/** 交给输入框的读屏属性：说明和错误都挂在 aria-describedby 上，出错时 aria-invalid。 */
export type FieldAria = {
  id: string
  'aria-invalid': true | undefined
  'aria-describedby': string | undefined
}

type FormFieldProps = {
  label: React.ReactNode
  /** 和标签排在同一行右边的操作（「使用恢复码」这类切换），是一个可以聚焦的按钮或链接。 */
  labelAside?: React.ReactNode
  /** 紧跟在标签后面的提示：框被锁住时的 LockHint、口径的 Hint。 */
  labelAfter?: React.ReactNode
  /** 选填：标签后面加「（可选）」。 */
  optional?: boolean
  /**
   * @deprecated 框下面的说明：新写的表单不用。规则只在不满足时以一行错误出现，格式示例写在占位里，单位用 UnitInput 放在框尾。
   * 只为还没改完的页面保留。
   */
  hint?: React.ReactNode
  /** 这个框的错误；有错误时显示在说明下面，读屏会读出来。 */
  error?: string | null
  className?: string
  children: (aria: FieldAria) => React.ReactNode
}

/**
 * 表单里的一项：标签在上，框，说明，错误。输入框用 render 函数拿到 id 和读屏属性：
 *
 *   <FormField label="新密码" error={error}>
 *     {(aria) => <PasswordInput {...aria} autoComplete="new-password" />}
 *   </FormField>
 */
export function FormField({ label, labelAside, labelAfter, optional = false, hint, error, className, children }: FormFieldProps) {
  const id = useId()
  const hintId = `${id}-hint`
  const errorId = `${id}-error`
  const describedBy = [hint ? hintId : '', error ? errorId : ''].filter(Boolean).join(' ') || undefined
  const labelEl = (
    <Label htmlFor={id}>
      {label}
      {optional && <span className="font-normal text-ink3">（可选）</span>}
    </Label>
  )
  const head = labelAfter ? (
    <span className="flex items-center gap-1.5">
      {labelEl}
      {labelAfter}
    </span>
  ) : (
    labelEl
  )
  return (
    <div className={cn('flex flex-col gap-1.5', className)}>
      {labelAside ? (
        <div className="flex items-baseline justify-between gap-3">
          {head}
          {labelAside}
        </div>
      ) : (
        head
      )}
      {children({ id, 'aria-invalid': error ? true : undefined, 'aria-describedby': describedBy })}
      {hint && (
        <p id={hintId} className="text-xs text-ink3">
          {hint}
        </p>
      )}
      {error && (
        <p id={errorId} role="alert" className="text-xs text-bad">
          {error}
        </p>
      )}
    </div>
  )
}

/**
 * 不属于哪个框的错误（被限次、连不上服务器）：按钮上方一行，红字，必要时带错误代号。
 * 提示区一直在页面上（读屏才会读出新出现的内容），没有错误时不占地方。
 */
export function FormError({ message, code, className }: { message: string | null; code?: string | null; className?: string }) {
  return (
    <div role="alert" className={className}>
      {message && (
        <p className="mb-3 flex items-start gap-1.5 text-sm text-bad">
          <IconAlert className="mt-0.5 size-3.5" />
          <span className="min-w-0">
            {message}
            {code && <code className="ml-2 font-mono text-xs text-ink3">{code}</code>}
          </span>
        </p>
      )}
    </div>
  )
}
