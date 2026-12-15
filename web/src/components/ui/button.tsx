import { Button as ButtonPrimitive } from '@base-ui/react/button'
import { mergeProps } from '@base-ui/react/merge-props'
import { useRender } from '@base-ui/react/use-render'
import { cva, type VariantProps } from 'class-variance-authority'
import { cn } from 'cn'
import { LoaderCircle } from 'lucide-react'

import { TOUCH_TARGET } from './touch'

const buttonVariants = cva(
  [TOUCH_TARGET, "inline-flex shrink-0 items-center justify-center gap-1.5 rounded-md border whitespace-nowrap select-none transition-colors duration-(--dur-fast) disabled:pointer-events-none disabled:opacity-50 data-disabled:pointer-events-none data-disabled:opacity-50 aria-busy:cursor-progress [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-4"],
  {
    variants: {
      variant: {
        default:
          'border-line2 bg-surf text-ink hover:bg-hover active:bg-track aria-expanded:bg-hover data-popup-open:bg-hover',
        primary:
          'border-brandhov bg-brand font-medium text-brandink hover:bg-brandhov active:bg-brandhov',
        ghost:
          'border-transparent bg-transparent text-ink2 hover:bg-hover hover:text-ink active:bg-track aria-expanded:bg-hover data-popup-open:bg-hover',
        danger: 'border-line2 bg-surf text-bad hover:bg-badbg active:bg-badbg',
        link: 'h-auto rounded-sm border-transparent bg-transparent px-0 text-acc underline-offset-3 hover:underline',
      },
      size: {
        md: 'h-8 px-3 text-base',
        sm: 'h-7 px-2.5 text-base',
        xs: 'h-[26px] px-[9px] text-sm',
        icon: 'size-8 p-0',
        'icon-sm': 'size-7 p-0',
      },
    },
    compoundVariants: [{ variant: 'link', className: 'h-auto px-0' }],
    defaultVariants: { variant: 'default', size: 'md' },
  },
)

type ButtonProps = ButtonPrimitive.Props &
  VariantProps<typeof buttonVariants> & {
    /** 提交中：显示转圈、禁用按钮，并告诉读屏软件正在忙。 */
    loading?: boolean
  }

function Button({
  className,
  variant,
  size,
  loading = false,
  disabled,
  children,
  ...props
}: ButtonProps) {
  return (
    <ButtonPrimitive
      data-slot="button"
      className={cn(buttonVariants({ variant, size }), className)}
      disabled={disabled || loading}
      aria-busy={loading || undefined}
      {...props}
    >
      {loading && <LoaderCircle aria-hidden className="animate-spin" />}
      {children}
    </ButtonPrimitive>
  )
}

type ButtonLinkProps = useRender.ComponentProps<'a'> & VariantProps<typeof buttonVariants>

/**
 * 长得像按钮的链接（去别的页面用它，不要用 Button 包链接：那样会被标成 role="button"）。
 * 路由链接用 render 传进来：<ButtonLink render={<Link to="/" />}>回到总览</ButtonLink>。
 */
function ButtonLink({ className, variant, size, render, ...props }: ButtonLinkProps) {
  return useRender({
    defaultTagName: 'a',
    render,
    props: mergeProps<'a'>({ className: cn(buttonVariants({ variant, size }), className) }, props),
  })
}

export { Button, ButtonLink }
