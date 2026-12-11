import type { Tooltip } from '@base-ui/react/tooltip'
import { useRef, useState } from 'react'
import type * as React from 'react'

/**
 * 能点开的提示（Hint、LockHint、Stamp 共用）：悬停、键盘聚焦照常出现；点一下切换（触屏靠它）。
 * 触屏没有悬停：手指抬起时浏览器会报一次「离开」，不能因此把刚点开的收起来——只有再点一下、点别处、Esc 才收。
 */
export function useToggleTip() {
  const [open, setOpen] = useState(false)
  const touch = useRef(false)
  const onOpenChange = (next: boolean, details: Tooltip.Root.ChangeEventDetails) => {
    if (!next && touch.current && details.reason === 'trigger-hover') return
    setOpen(next)
  }
  const trigger = {
    'aria-expanded': open,
    onPointerDown: (event: React.PointerEvent) => {
      touch.current = event.pointerType !== 'mouse'
    },
    onClick: (event: React.MouseEvent) => {
      // 放在 <summary> 里时不让它跟着展开、收起
      event.preventDefault()
      setOpen((v) => !v)
    },
  }
  return { open, onOpenChange, trigger }
}
