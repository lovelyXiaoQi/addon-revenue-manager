import { Dialog as SheetPrimitive } from '@base-ui/react/dialog'
import { cn } from 'cn'
import { XIcon } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { DismissToasts } from '@/components/ui/dismiss-toasts'

/**
 * 抽屉：side=left 从左侧滑入（窄屏下的主导航）；side=bottom 从底部升起（手机上的「筛选」弹层）。焦点锁定、Esc 关闭由 Base UI Dialog 提供。
 */
function Sheet(props: SheetPrimitive.Root.Props) {
  return <SheetPrimitive.Root data-slot="sheet" {...props} />
}

function SheetTrigger(props: SheetPrimitive.Trigger.Props) {
  return <SheetPrimitive.Trigger data-slot="sheet-trigger" {...props} />
}

function SheetContent({
  className,
  children,
  side = 'left',
  closeLabel = '关闭导航',
  ...props
}: SheetPrimitive.Popup.Props & { side?: 'left' | 'bottom'; closeLabel?: string }) {
  return (
    <SheetPrimitive.Portal>
      <SheetPrimitive.Backdrop
        data-slot="sheet-overlay"
        className="fixed inset-0 z-50 bg-scrim transition-opacity duration-(--dur-base) data-ending-style:opacity-0 data-starting-style:opacity-0"
      />
      <SheetPrimitive.Popup
        data-slot="sheet-content"
        className={cn(
          'fixed z-50 flex flex-col text-ink shadow-overlay outline-none transition-transform duration-(--dur-base) ease-(--ease-enter)',
          side === 'left'
            ? 'inset-y-0 left-0 w-[min(280px,calc(100%-3rem))] border-r border-line bg-side data-ending-style:-translate-x-full data-starting-style:-translate-x-full'
            : 'inset-x-0 bottom-0 max-h-[85dvh] rounded-t-lg border-t border-line bg-surf pb-[env(safe-area-inset-bottom)] data-ending-style:translate-y-full data-starting-style:translate-y-full',
          className,
        )}
        {...props}
      >
        <DismissToasts />
        {children}
        <SheetPrimitive.Close
          data-slot="sheet-close"
          aria-label={closeLabel}
          render={<Button variant="ghost" size="icon-sm" className="absolute top-3.5 right-3" />}
        >
          <XIcon aria-hidden />
        </SheetPrimitive.Close>
      </SheetPrimitive.Popup>
    </SheetPrimitive.Portal>
  )
}

function SheetTitle(props: SheetPrimitive.Title.Props) {
  return <SheetPrimitive.Title data-slot="sheet-title" {...props} />
}

export { Sheet, SheetContent, SheetTitle, SheetTrigger }
