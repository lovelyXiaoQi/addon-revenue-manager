import { cn } from 'cn'
import { useState } from 'react'
import type * as React from 'react'

/*
 * 折叠区的内容：展开、收起时高度过渡 --dur-fast，不再直接出现、直接消失。纯 CSS（grid-template-rows 从 0fr 到 1fr），不加 JS
 * 依赖，首屏不变大。展开时才挂上（新挂上的从 0fr 长出来，@starting-style），收起的过渡放完才拿掉；收起的过程中 inert。
 * 开关照旧由外面的按钮管（aria-expanded、aria-controls 指向这里的 id），这里只要 open：
 *
 *   <button aria-expanded={open} aria-controls={id} onClick={() => setOpen((v) => !v)}>…</button>
 *   <CollapsePanel open={open} id={id}>…</CollapsePanel>
 *
 * 原生的 <details> 不用它，见 styles/motion.css（motion-details）。减少动态效果时 base.css 的全局规则把过渡压到 0.01ms。
 * 表格里展开的明细行用下面的 CollapseRow（<tr> 收不了高度）。
 */
export function CollapsePanel({
  open,
  id,
  className,
  appear = false,
  onClosed,
  children,
}: {
  open: boolean
  id?: string
  /** 里面那一层（内容）的样式。 */
  className?: string
  /** 挂上时就展开着的也从 0 长出来（外面跟着点开才挂上它的，如 CollapseRow）。 */
  appear?: boolean
  /** 收起的过渡放完、内容拿掉了。 */
  onClosed?: () => void
  children: React.ReactNode
}) {
  const [shown, setShown] = useState(open)
  // 一开始就展开着的不从 0 长出来（页面打开时不动），之后点开的才长
  const [grow, setGrow] = useState(appear)
  if (open && !shown) {
    setShown(true)
    setGrow(true)
  }
  if (!shown) return null
  return (
    <div
      id={id}
      inert={!open}
      className={cn(
        'grid overflow-hidden transition-[grid-template-rows] duration-(--dur-fast) ease-(--ease-enter)',
        open ? 'grid-rows-[1fr]' : 'grid-rows-[0fr]',
        grow && 'starting:grid-rows-[0fr]',
      )}
      onTransitionEnd={(event) => {
        if (open || event.target !== event.currentTarget) return
        setShown(false)
        onClosed?.()
      }}
    >
      {/* 能收到 0 的这一层不能带内边距、边框（grid 的行收不到比它们还小），样式放在里面一层 */}
      <div className="min-h-0">{className ? <div className={className}>{children}</div> : children}</div>
    </div>
  )
}

/**
 * 表格里展开的明细（占一整行，colSpan）：<tr> 收不了高度，这一格不留内边距、不定行高，里面的内容做高度过渡；收起的过渡放完
 * 才把这一行拿掉。id 给这一行（展开按钮的 aria-controls 指向它）；bodyClassName 是原来那一格的底色、内边距。
 */
export function CollapseRow({
  open,
  id,
  colSpan,
  bodyClassName,
  children,
}: {
  open: boolean
  id?: string
  colSpan: number
  bodyClassName?: string
  children: React.ReactNode
}) {
  const [shown, setShown] = useState(open)
  const [grow, setGrow] = useState(false)
  if (open && !shown) {
    setShown(true)
    setGrow(true)
  }
  if (!shown) return null
  const panel = (
    <CollapsePanel open={open} appear={grow} className={bodyClassName} onClosed={() => setShown(false)}>
      {children}
    </CollapsePanel>
  )
  return (
    <tr id={id}>
      <td colSpan={colSpan} className={cn('border-b p-0', open ? 'border-line' : 'border-transparent')}>
        {panel}
      </td>
    </tr>
  )
}
