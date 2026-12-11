import { createContext } from 'react'

/** 顶栏里留给页面填的两个位置的 DOM 节点（由外壳提供，见 topbar-slots.tsx）。 */
export type TopbarSlots = {
  period: HTMLElement | null
  actions: HTMLElement | null
}

export const TopbarSlotContext = createContext<TopbarSlots>({ period: null, actions: null })
