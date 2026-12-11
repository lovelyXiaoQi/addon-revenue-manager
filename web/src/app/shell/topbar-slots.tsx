import { use } from 'react'
import type * as React from 'react'
import { createPortal } from 'react-dom'

import { TopbarSlotContext } from '@/app/shell/topbar-slot-context'

/*
 * 页面往顶栏里放东西（稿 A 顶栏右侧：期间选择器、通知按钮、页面操作）。通知按钮由外壳自己放，
 * 另外两个位置由页面用下面的组件填，写在页面组件里任何地方都行，离开页面时自动消失：
 *
 *   <TopbarPeriod><PeriodPicker … /></TopbarPeriod>
 *   <TopbarActions>{can('runSync') && <Button variant="primary">立即拉取</Button>}</TopbarActions>
 *
 * 顺序固定为：期间选择器、通知、页面操作。窄屏时这些会换到标题下面一行。
 */

export function TopbarPeriod({ children }: { children: React.ReactNode }) {
  const { period } = use(TopbarSlotContext)
  return period ? createPortal(children, period) : null
}

export function TopbarActions({ children }: { children: React.ReactNode }) {
  const { actions } = use(TopbarSlotContext)
  return actions ? createPortal(children, actions) : null
}
