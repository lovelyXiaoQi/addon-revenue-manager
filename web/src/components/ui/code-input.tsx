import { cn } from 'cn'
import type * as React from 'react'

import { Input } from '@/components/ui/input'
import { normalizeCodeInput, type CodeKind } from '@/components/ui/one-time-code'

type CodeInputProps = Omit<React.ComponentProps<'input'>, 'type' | 'value' | 'onChange' | 'defaultValue'> & {
  /** totp：身份验证器应用上的 6 位数字；recovery：恢复码（abcde-fghjk）。 */
  kind: CodeKind
  value: string
  /** 收到的已经是规整过的值（见 one-time-code.ts）。 */
  onValueChange: (value: string) => void
}

/**
 * 动态验证码 / 恢复码的输入框。登录页也用它，所以只依赖基础控件。
 *
 * - 动态验证码：手机上弹数字键盘（inputMode=numeric + pattern），autoComplete=one-time-code 让系统能自动填入；
 *   输入时只留数字、最多 6 位，粘贴带空格的也行。不设 maxLength：粘贴「123 456」会先被截断再规整。
 * - 恢复码：普通键盘，不自动大写、不纠错。
 * - 等宽数字、加一点字距，方便和身份验证器应用上的数字逐位对照。
 */
function CodeInput({ kind, value, onValueChange, className, ...props }: CodeInputProps) {
  const totp = kind === 'totp'
  return (
    <Input
      type="text"
      inputMode={totp ? 'numeric' : 'text'}
      pattern={totp ? '[0-9]*' : undefined}
      autoComplete={totp ? 'one-time-code' : 'off'}
      autoCapitalize="none"
      autoCorrect="off"
      spellCheck={false}
      enterKeyHint="done"
      placeholder={totp ? '6 位' : 'abcde-fghjk'}
      value={value}
      onChange={(event) => onValueChange(normalizeCodeInput(kind, event.target.value))}
      className={cn('font-mono tracking-[0.12em] tabular-nums placeholder:font-sans placeholder:tracking-normal', className)}
      {...props}
    />
  )
}

export { CodeInput }
