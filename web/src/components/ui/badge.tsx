import { mergeProps } from '@base-ui/react/merge-props'
import { useRender } from '@base-ui/react/use-render'
import { cva, type VariantProps } from 'class-variance-authority'
import { cn } from 'cn'

/** 标签底座：22px 高、4px 圆角、12px 字。状态标签见 components/app/status-tag。 */
const badgeVariants = cva(
  'inline-flex h-[22px] w-fit shrink-0 items-center gap-[5px] rounded-sm px-[7px] text-xs leading-none whitespace-nowrap [&>svg]:pointer-events-none [&>svg]:size-3',
  {
    variants: {
      tone: {
        neutral: 'bg-track text-ink2',
        ok: 'bg-okbg text-ok',
        warn: 'bg-warnbg text-warn',
        bad: 'bg-badbg text-bad',
      },
    },
    defaultVariants: { tone: 'neutral' },
  },
)

function Badge({
  className,
  tone,
  render,
  ...props
}: useRender.ComponentProps<'span'> & VariantProps<typeof badgeVariants>) {
  return useRender({
    defaultTagName: 'span',
    props: mergeProps<'span'>({ className: cn(badgeVariants({ tone }), className) }, props),
    render,
    state: { slot: 'badge', tone },
  })
}

export { Badge }
