import { Dialog as DialogPrimitive } from '@base-ui/react/dialog'
import { cn } from 'cn'
import { XIcon } from 'lucide-react'
import { useEffect, useRef } from 'react'
import type * as React from 'react'

import { Button } from '@/components/ui/button'
import { DismissToasts } from '@/components/ui/dismiss-toasts'

function Dialog(props: DialogPrimitive.Root.Props) {
  return <DialogPrimitive.Root data-slot="dialog" {...props} />
}

function DialogTrigger(props: DialogPrimitive.Trigger.Props) {
  return <DialogPrimitive.Trigger data-slot="dialog-trigger" {...props} />
}

function DialogClose(props: DialogPrimitive.Close.Props) {
  return <DialogPrimitive.Close data-slot="dialog-close" {...props} />
}

/*
 * forceRender：外壳的窄屏导航抽屉（ui/sheet，也是 Base UI Dialog）的 Root 包着整个页面，
 * 页面里打开的对话框在 Base UI 看来都是「嵌套」的，默认不画遮罩。这里强制画出来。
 */
function DialogOverlay({ className, ...props }: DialogPrimitive.Backdrop.Props) {
  return (
    <DialogPrimitive.Backdrop
      data-slot="dialog-overlay"
      forceRender
      className={cn(
        'fixed inset-0 z-50 bg-scrim transition-opacity duration-(--dur-fast) data-ending-style:opacity-0 data-starting-style:opacity-0',
        className,
      )}
      {...props}
    />
  )
}

/**
 * 手机宽度（< 640）下铺满屏幕的对话框跟着可见区域走：键盘弹起时可见区域变矮（iOS 上布局视口不变，只有 visualViewport 变），
 * 把对话框的高度和上沿设成可见区域的，主按钮留在键盘上方；正在输入的框滚到看得见。只在对话框开着时挂着。
 */
function ViewportSync() {
  const ref = useRef<HTMLSpanElement>(null)
  useEffect(() => {
    const popup = ref.current?.closest<HTMLElement>('[data-slot="dialog-content"]')
    const view = window.visualViewport
    if (!popup || !view) return
    const update = () => {
      popup.style.setProperty('--dialog-vh', `${view.height}px`)
      popup.style.setProperty('--dialog-top', `${view.offsetTop}px`)
    }
    let timer = 0
    const reveal = (event: FocusEvent) => {
      const target = event.target
      if (!(target instanceof HTMLElement) || !target.matches('input, textarea, select, [contenteditable]')) return
      window.clearTimeout(timer)
      // 等键盘弹完、可见区域变好了再滚
      timer = window.setTimeout(() => target.scrollIntoView({ block: 'nearest' }), 300)
    }
    update()
    view.addEventListener('resize', update)
    view.addEventListener('scroll', update)
    popup.addEventListener('focusin', reveal)
    return () => {
      window.clearTimeout(timer)
      view.removeEventListener('resize', update)
      view.removeEventListener('scroll', update)
      popup.removeEventListener('focusin', reveal)
    }
  }, [])
  return <span ref={ref} hidden />
}

/** 手机宽度下铺满屏幕：顶上标题和关闭，DialogBody 自己滚，DialogFooter 吸在底部（高度跟着可见区域，见 ViewportSync）。 */
const FULL_ON_MOBILE =
  'max-sm:top-0 max-sm:left-0 max-sm:h-[var(--dialog-vh,100dvh)] max-sm:max-h-none max-sm:w-full max-sm:max-w-none max-sm:translate-x-0 max-sm:translate-y-[var(--dialog-top,0px)] max-sm:rounded-none max-sm:border-0'

/**
 * compact：只有一句话的确认（ConfirmDialog、放弃未保存的修改之类），手机上也照旧居中；别的（带输入、带内容的）手机宽度下铺满屏幕。
 */
function DialogContent({
  className,
  children,
  showCloseButton = true,
  compact = false,
  ...props
}: DialogPrimitive.Popup.Props & { showCloseButton?: boolean; compact?: boolean }) {
  return (
    <DialogPrimitive.Portal>
      <DialogOverlay />
      <DialogPrimitive.Popup
        data-slot="dialog-content"
        className={cn(
          'fixed top-1/2 left-1/2 z-50 flex max-h-[calc(100dvh-2rem)] w-[calc(100%-2rem)] max-w-md -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-lg border border-line2 bg-surf text-ink shadow-overlay outline-none transition-[opacity,scale] duration-(--dur-fast) ease-(--ease-enter) data-ending-style:scale-[0.98] data-ending-style:opacity-0 data-starting-style:scale-[0.98] data-starting-style:opacity-0',
          !compact && FULL_ON_MOBILE,
          className,
        )}
        data-compact={compact || undefined}
        {...props}
      >
        <DismissToasts />
        {!compact && <ViewportSync />}
        {children}
        {showCloseButton && (
          <DialogPrimitive.Close
            data-slot="dialog-close"
            aria-label="关闭"
            render={<Button variant="ghost" size="icon-sm" className="absolute top-3 right-3" />}
          >
            <XIcon aria-hidden />
          </DialogPrimitive.Close>
        )}
      </DialogPrimitive.Popup>
    </DialogPrimitive.Portal>
  )
}

function DialogHeader({ className, ...props }: React.ComponentProps<'div'>) {
  return (
    <div
      data-slot="dialog-header"
      className={cn('flex flex-col gap-1 border-b border-line px-5 pt-4 pb-3 pr-12', className)}
      {...props}
    />
  )
}

function DialogBody({ className, ...props }: React.ComponentProps<'div'>) {
  return (
    <div
      data-slot="dialog-body"
      className={cn('min-h-0 flex-1 overflow-y-auto px-5 py-4', className)}
      {...props}
    />
  )
}

function DialogFooter({ className, ...props }: React.ComponentProps<'div'>) {
  return (
    <div
      data-slot="dialog-footer"
      className={cn(
        'flex flex-wrap items-center justify-end gap-2 border-t border-line px-5 py-3 max-sm:pb-[max(0.75rem,env(safe-area-inset-bottom))]',
        className,
      )}
      {...props}
    />
  )
}

function DialogTitle({ className, ...props }: DialogPrimitive.Title.Props) {
  return (
    <DialogPrimitive.Title
      data-slot="dialog-title"
      className={cn('text-md font-semibold text-ink', className)}
      {...props}
    />
  )
}

function DialogDescription({ className, ...props }: DialogPrimitive.Description.Props) {
  return (
    <DialogPrimitive.Description
      data-slot="dialog-description"
      className={cn('text-sm text-ink2', className)}
      {...props}
    />
  )
}

export {
  Dialog,
  DialogBody,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogOverlay,
  DialogTitle,
  DialogTrigger,
}
