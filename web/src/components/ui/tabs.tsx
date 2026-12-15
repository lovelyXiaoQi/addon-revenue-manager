import { Tabs as TabsPrimitive } from '@base-ui/react/tabs'
import { cn } from 'cn'
import { useEffect, useRef } from 'react'

/*
 * 下划线标签页（稿 B、稿 C 的「概览 / 组件明细 …」「流水 / 分成 / 拉取」）：
 * 标签之间 22px，选中的标签下面 2px 强调色线、文字加粗。方向键在标签之间移动，Enter / 空格才切换
 * （activateOnFocus 默认关闭，免得用键盘经过时就加载每个标签的数据）。
 * 值要放进地址栏时用 components/app/url-tabs。
 *
 * 标签条不折行：放不下时一行横滑（不显示滚动条，被遮住的一侧渐隐），选中的那个总在看得见的地方（切换、改变宽度时自动滑过去）。
 */

/** 标签条横滑：两侧有被遮住的标签时打上 data-fade-start / data-fade-end（渐隐）；选中的标签滑进可见范围。 */
function useTabStrip() {
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const el = ref.current
    if (!el) return
    const fade = () => {
      el.toggleAttribute('data-fade-start', el.scrollLeft > 1)
      el.toggleAttribute('data-fade-end', el.scrollWidth - el.clientWidth - el.scrollLeft > 1)
    }
    const reveal = () => {
      const active = el.querySelector<HTMLElement>('[data-active]')
      if (active && el.scrollWidth > el.clientWidth) {
        // 留出渐隐的宽度，选中的不被盖住
        const edge = 24
        const box = el.getBoundingClientRect()
        const tab = active.getBoundingClientRect()
        if (tab.left < box.left + edge) el.scrollLeft -= box.left + edge - tab.left
        else if (tab.right > box.right - edge) el.scrollLeft += tab.right - (box.right - edge)
      }
      fade()
    }
    reveal()
    el.addEventListener('scroll', fade, { passive: true })
    const resize = new ResizeObserver(reveal)
    resize.observe(el)
    const switched = new MutationObserver(reveal)
    switched.observe(el, { subtree: true, attributes: true, attributeFilter: ['data-active'] })
    return () => {
      el.removeEventListener('scroll', fade)
      resize.disconnect()
      switched.disconnect()
    }
  }, [])
  return ref
}

function Tabs({ className, ...props }: TabsPrimitive.Root.Props) {
  return <TabsPrimitive.Root data-slot="tabs" className={cn('flex flex-col', className)} {...props} />
}

function TabsList({ className, ...props }: TabsPrimitive.List.Props) {
  const ref = useTabStrip()
  return (
    <TabsPrimitive.List
      ref={ref}
      data-slot="tabs-list"
      className={cn(
        'flex min-w-0 flex-nowrap items-end gap-x-[22px] overflow-x-auto overflow-y-hidden overscroll-x-contain [scrollbar-width:none] [&::-webkit-scrollbar]:hidden',
        'data-fade-end:[mask-image:linear-gradient(to_right,#000_calc(100%-1.5rem),transparent)] data-fade-start:[mask-image:linear-gradient(to_left,#000_calc(100%-1.5rem),transparent)] data-fade-start:data-fade-end:[mask-image:linear-gradient(to_right,transparent,#000_1.5rem,#000_calc(100%-1.5rem),transparent)]',
        className,
      )}
      {...props}
    />
  )
}

function TabsTrigger({ className, ...props }: TabsPrimitive.Tab.Props) {
  return (
    <TabsPrimitive.Tab
      data-slot="tabs-trigger"
      className={cn(
        "inline-flex shrink-0 items-center gap-1.5 border-b-2 border-transparent py-[9px] text-base whitespace-nowrap text-ink2 transition-colors duration-(--dur-fast) outline-none select-none hover:text-ink focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-acc disabled:pointer-events-none disabled:opacity-50 data-active:border-acc data-active:font-medium data-active:text-ink [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-4",
        className,
      )}
      {...props}
    />
  )
}

function TabsContent({ className, ...props }: TabsPrimitive.Panel.Props) {
  return (
    <TabsPrimitive.Panel
      data-slot="tabs-content"
      className={cn('outline-none focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-acc', className)}
      {...props}
    />
  )
}

export { Tabs, TabsContent, TabsList, TabsTrigger }
