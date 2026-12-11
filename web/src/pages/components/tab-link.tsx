import type * as React from 'react'
import { Link, useSearchParams } from 'react-router'

import { DETAIL_TABS, type DetailTab } from './component-model'

/**
 * 切到标签后把焦点放到选中的那个标签上：链接所在的面板随着换标签消失了，焦点不能丢在页面开头。
 * 路由换地址是异步的，等到标签真的换过去（最多等 20 帧）再聚焦。
 */
function focusSelectedTab(label: string, framesLeft = 20) {
  const selected = document.querySelector<HTMLElement>('[data-slot="tabs-list"] [aria-selected="true"]')
  if (selected?.textContent?.startsWith(label)) {
    selected.focus()
    return
  }
  if (framesLeft > 0) requestAnimationFrame(() => focusSelectedTab(label, framesLeft - 1))
}

/** 面板里去别的标签的链接（稿 C「查看历史」「修改」）：保留地址栏里的其它参数（筛选、时间范围）。 */
export function TabLink({ tab, children, className }: { tab: DetailTab; children: React.ReactNode; className?: string }) {
  const [params] = useSearchParams()
  const next = new URLSearchParams(params)
  if (tab === DETAIL_TABS[0].value) next.delete('tab')
  else next.set('tab', tab)
  const search = next.toString()
  const label = DETAIL_TABS.find((t) => t.value === tab)?.label ?? ''
  return (
    <Link
      to={{ search: search ? `?${search}` : '' }}
      replace
      preventScrollReset
      onClick={() => requestAnimationFrame(() => focusSelectedTab(label))}
      className={className ?? 'text-link text-sm'}
    >
      {children}
    </Link>
  )
}
