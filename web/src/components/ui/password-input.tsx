import { cn } from 'cn'
import { Eye, EyeOff } from 'lucide-react'
import { useState } from 'react'
import type * as React from 'react'

import { Input } from '@/components/ui/input'

type PasswordInputProps = Omit<React.ComponentProps<'input'>, 'type'> & {
  /** 给外层（框 + 开关）的类名。限制宽度要写在这里：写在 className 上只会让框变窄，开关还在原来的最右边。 */
  containerClassName?: string
}

/**
 * 密码框：右侧一个「显示密码」开关（aria-pressed 表示当前是否显示）。登录页也用它，所以只依赖基础控件。
 *
 * - autoComplete 由调用方给：登录和身份确认用 current-password，新密码用 new-password，密码管理器靠它分辨。
 * - 关掉 Edge 自带的显示按钮（::-ms-reveal），否则会出现两只眼睛。
 * - 显示与否只影响这一个框；切换时焦点留在开关上，读屏会读出新的按下状态。
 */
function PasswordInput({ className, containerClassName, disabled, ...props }: PasswordInputProps) {
  const [visible, setVisible] = useState(false)
  const Icon = visible ? EyeOff : Eye
  return (
    <div data-slot="password-input" className={cn('relative', containerClassName)}>
      <Input
        type={visible ? 'text' : 'password'}
        autoCapitalize="none"
        autoCorrect="off"
        spellCheck={false}
        disabled={disabled}
        className={cn('pr-9 [&::-ms-reveal]:hidden', className)}
        {...props}
      />
      <button
        type="button"
        aria-label="显示密码"
        aria-pressed={visible}
        title={visible ? '隐藏密码' : '显示密码'}
        disabled={disabled}
        onClick={() => setVisible((v) => !v)}
        className="absolute inset-y-0 right-0 grid w-9 place-items-center rounded-r-md text-ink3 transition-colors duration-(--dur-fast) hover:text-ink disabled:pointer-events-none disabled:opacity-50 focus-visible:outline-offset-[-2px]"
      >
        <Icon aria-hidden className="size-4" />
      </button>
    </div>
  )
}

export { PasswordInput }
