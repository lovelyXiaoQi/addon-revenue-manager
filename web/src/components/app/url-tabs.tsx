import { createContext, use } from 'react'
import type * as React from 'react'
import { useSearchParams } from 'react-router'

import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'

/*
 * 值存在地址栏里的标签页（?tab=…），刷新、分享链接、前进后退都还在同一个标签上。
 * 标签条和内容可以分开放（稿 B/C 的标签条在页头里、内容在下面），所以拆成三块：
 *
 *   <UrlTabs items={TABS}>                      ← 包住页头和内容
 *     <PageHeader title="…" tabs={<UrlTabsList aria-label="结算期内容" />} />
 *     <PageContent>
 *       <TabsContent value="overview">…</TabsContent>     ← 来自 components/ui/tabs
 *       <TabsContent value="components">…</TabsContent>
 *     </PageContent>
 *   </UrlTabs>
 *
 * 第一项是默认值，选中它时地址里不写 ?tab=。地址里的值不认识时也回到默认值。
 * 只有选中的那个 TabsContent 会渲染，没打开的标签不会去取数据。
 */

export type UrlTabItem = {
  value: string
  label: React.ReactNode
  disabled?: boolean
}

const ItemsContext = createContext<readonly UrlTabItem[]>([])

type UrlTabsProps = {
  items: readonly UrlTabItem[]
  /** 地址栏参数名，默认 tab；一页里有两组标签时换个名字。 */
  param?: string
  className?: string
  children: React.ReactNode
}

function UrlTabs({ items, param = 'tab', className, children }: UrlTabsProps) {
  const [params, setParams] = useSearchParams()
  const fallback = items[0]?.value ?? ''
  const requested = params.get(param)
  const value = items.some((i) => i.value === requested && !i.disabled) ? (requested ?? fallback) : fallback

  const onValueChange = (next: unknown) => {
    if (typeof next !== 'string') return
    setParams(
      (prev) => {
        const updated = new URLSearchParams(prev)
        if (next === fallback) updated.delete(param)
        else updated.set(param, next)
        return updated
      },
      { replace: true, preventScrollReset: true },
    )
  }

  return (
    <ItemsContext value={items}>
      <Tabs value={value} onValueChange={onValueChange} className={className}>
        {children}
      </Tabs>
    </ItemsContext>
  )
}

function UrlTabsList({ className, ...props }: { className?: string; 'aria-label': string }) {
  const items = use(ItemsContext)
  return (
    <TabsList className={className} {...props}>
      {items.map((item) => (
        <TabsTrigger key={item.value} value={item.value} disabled={item.disabled}>
          {item.label}
        </TabsTrigger>
      ))}
    </TabsList>
  )
}

export { UrlTabs, UrlTabsList }
