import { useEffect, useLayoutEffect, useRef, useSyncExternalStore } from 'react'
import { createPortal } from 'react-dom'
import { toast } from 'sonner'

import { manualCopyHint, manualCopyRows, placeManualCopy } from '@/lib/clipboard'

import { copyLayer, dismissManualCopy, manualCopySnapshot, subscribeManualCopy, type ManualCopy } from './clipboard'

/**
 * 复制不了的时候（剪贴板接口、旧办法都不行）：在按下的按钮旁边放一个只读的框，文字已经选中，下面一句按 Ctrl/⌘+C（触屏上长按）。
 * 复制了（框里触发了复制）、按 Esc、点到别处就收起。按钮在对话框里时放进对话框（外面的拿不到焦点）。挂在应用根上，全站一份。
 */
export function ManualCopyLayer() {
  const current = useSyncExternalStore(subscribeManualCopy, manualCopySnapshot, manualCopySnapshot)
  if (!current) return null
  return <ManualCopyField key={current.id} copy={current} />
}

function ManualCopyField({ copy }: { copy: ManualCopy }) {
  const { text, anchor } = copy
  const box = useRef<HTMLDivElement>(null)
  const field = useRef<HTMLTextAreaElement>(null)
  const layer = copyLayer(anchor)
  const inPage = layer === document.body

  // 摆好位置（量了自己的大小才知道放上面还是下面），再选中
  useLayoutEffect(() => {
    const el = box.current
    const area = field.current
    if (!el || !area) return
    const view = inPage ? { left: 0, top: 0, width: window.innerWidth, height: window.innerHeight } : layer.getBoundingClientRect()
    const at = anchor?.getBoundingClientRect() ?? { left: view.left + 8, top: view.top + 8, width: 0, height: 0 }
    const place = placeManualCopy(at, view, { width: el.offsetWidth, height: el.offsetHeight })
    el.style.left = `${place.left}px`
    el.style.top = `${place.top}px`
    el.style.visibility = 'visible'
    area.focus({ preventScroll: true })
    area.select()
  }, [anchor, inPage, layer])

  // 所在的对话框被代码直接卸掉、换了页面（按钮没了）：被移除的元素不一定触发 blur，盯着文档，不在了就收起，
  // 令牌、临时密码这类文字不留在状态里、也不往脱离文档的节点里渲染
  useEffect(() => {
    const gone = () => !layer.isConnected || (anchor !== null && !anchor.isConnected)
    if (gone()) {
      dismissManualCopy()
      return undefined
    }
    const observer = new MutationObserver(() => {
      if (gone()) dismissManualCopy()
    })
    observer.observe(document.body, { childList: true, subtree: true })
    return () => observer.disconnect()
  }, [anchor, layer])

  const close = (refocus: boolean) => {
    dismissManualCopy()
    if (refocus) anchor?.focus({ preventScroll: true })
  }

  const coarse = typeof window.matchMedia === 'function' && window.matchMedia('(pointer: coarse)').matches
  return createPortal(
    <div
      ref={box}
      data-slot="manual-copy"
      style={{ position: inPage ? 'fixed' : 'absolute', visibility: 'hidden' }}
      className="z-[60] flex w-[min(22rem,calc(100%-1rem))] flex-col gap-1 rounded-md border border-line2 bg-surf p-2 shadow-overlay"
    >
      <textarea
        ref={field}
        readOnly
        aria-label="要复制的内容"
        rows={manualCopyRows(text)}
        value={text}
        onCopy={() => {
          close(true)
          toast.success('已复制')
        }}
        onBlur={() => close(false)}
        onKeyDown={(event) => {
          if (event.key !== 'Escape') return
          // 别让外面的对话框跟着关
          event.stopPropagation()
          event.preventDefault()
          close(true)
        }}
        className="w-full resize-none rounded-sm border border-line bg-bg px-2 py-1 font-mono text-base break-all text-ink outline-none sm:text-xs"
      />
      <output className="text-xs text-ink3">{manualCopyHint(navigator.userAgent, coarse)}</output>
    </div>,
    layer,
  )
}
