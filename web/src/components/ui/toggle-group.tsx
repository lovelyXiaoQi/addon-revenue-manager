import { Toggle as TogglePrimitive } from '@base-ui/react/toggle'
import { ToggleGroup as ToggleGroupPrimitive } from '@base-ui/react/toggle-group'
import { cn } from 'cn'
import { createContext, use } from 'react'

import { TOUCH_TARGET } from './touch'

/*
 * 分段切换（单选）：稿 A 的「本结算期 / 近 90 天」、稿 C 的「合计 / PE / PC」「全部 / 账号 1 …」。
 * 外观就是一排按钮，选中的那个是主按钮的样子。总有一项选中：再点一下已选中的项不会取消。
 * 每项是带 aria-pressed 的按钮，方向键在项之间移动；组要给 aria-label 说明在切换什么。
 */

type Size = 'md' | 'sm'

const SizeContext = createContext<Size>('md')

const sizeClassName: Record<Size, string> = {
  md: 'h-7 px-3 text-base',
  sm: 'h-[26px] px-[9px] text-sm',
}

type ToggleGroupProps<Value extends string> = Omit<
  ToggleGroupPrimitive.Props<Value>,
  'value' | 'defaultValue' | 'onValueChange' | 'multiple'
> & {
  value: Value
  onValueChange: (value: Value) => void
  size?: Size
  'aria-label': string
}

function ToggleGroup<Value extends string>({
  className,
  value,
  onValueChange,
  size = 'md',
  ...props
}: ToggleGroupProps<Value>) {
  return (
    <SizeContext value={size}>
      <ToggleGroupPrimitive<Value>
        data-slot="toggle-group"
        value={[value]}
        onValueChange={(next) => {
          const picked = next[0]
          if (picked !== undefined) onValueChange(picked)
        }}
        // 触屏上每项的命中区是 44 高：折成几行时行距留够，上下两行的命中区不重叠
        className={cn('flex flex-wrap items-center gap-1.5 pointer-coarse:gap-x-2 pointer-coarse:gap-y-[18px]', className)}
        {...props}
      />
    </SizeContext>
  )
}

function ToggleGroupItem<Value extends string>({ className, ...props }: TogglePrimitive.Props<Value>) {
  const size = use(SizeContext)
  return (
    <TogglePrimitive<Value>
      data-slot="toggle-group-item"
      className={cn(
        TOUCH_TARGET,
        "inline-flex shrink-0 items-center justify-center gap-1.5 rounded-md border border-line2 bg-surf whitespace-nowrap text-ink transition-colors duration-(--dur-fast) outline-none select-none not-data-pressed:hover:bg-hover focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-acc disabled:pointer-events-none disabled:opacity-50 data-pressed:border-brandhov data-pressed:bg-brand data-pressed:font-medium data-pressed:text-brandink data-pressed:hover:bg-brandhov [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-4",
        sizeClassName[size],
        className,
      )}
      {...props}
    />
  )
}

export { ToggleGroup, ToggleGroupItem }
