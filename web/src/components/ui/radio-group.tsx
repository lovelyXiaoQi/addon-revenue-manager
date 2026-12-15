import { Radio as RadioPrimitive } from '@base-ui/react/radio'
import { RadioGroup as RadioGroupPrimitive } from '@base-ui/react/radio-group'
import { cn } from 'cn'

/*
 * 单选组（例如拉取设置里的「跟随全局默认 / 自定义间隔」）。16px 圆点，选中时强调色实心点；
 * 每一项要配一个 <label>，点文字也能选中。组本身要有 aria-labelledby 或 aria-label。
 */

function RadioGroup({ className, ...props }: RadioGroupPrimitive.Props) {
  return <RadioGroupPrimitive data-slot="radio-group" className={cn('grid gap-2', className)} {...props} />
}

function RadioGroupItem({ className, ...props }: RadioPrimitive.Root.Props) {
  return (
    <RadioPrimitive.Root
      data-slot="radio-group-item"
      className={cn(
        'peer relative inline-flex size-4 shrink-0 items-center justify-center rounded-full border border-line2 bg-surf transition-colors duration-(--dur-fast) outline-none hover:border-ink3 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-acc disabled:cursor-not-allowed disabled:opacity-50 aria-invalid:border-bad data-checked:border-acc',
        className,
      )}
      {...props}
    >
      <RadioPrimitive.Indicator data-slot="radio-group-indicator" className="size-2 rounded-full bg-acc" />
    </RadioPrimitive.Root>
  )
}

export { RadioGroup, RadioGroupItem }
