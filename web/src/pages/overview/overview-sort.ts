/*
 * 总览两块表格排序时每一列取的值（纯函数，node --test 直接加载）。规则见 components/app/sort.ts。
 */
import type { SortColumns, SortValue } from '@/components/app/sort'
import type { ComponentFlow } from '@/types/flow'

export type OverviewFlowSortKey = 'name' | 'account' | 'platform' | 'net' | 'orders' | 'share' | 'synced'

export const OVERVIEW_FLOW_COLUMNS: SortColumns<OverviewFlowSortKey> = {
  name: 'asc',
  account: 'asc',
  platform: 'asc',
  net: 'desc',
  orders: 'desc',
  share: 'desc',
  synced: 'desc',
}

/**
 * 「上次拉取」一格显示的时刻：有平台连续失败的是失败的时刻；否则是各平台里最早的那次成功；没拉过的平台（0）让整行是空值。
 * 同 flow-panel 里 LastSync 的写法。
 */
export function lastSyncAt(row: Pick<ComponentFlow, 'platforms'>): number | null {
  const failing = row.platforms.find((p) => p.sync && p.sync.failures > 0)
  if (failing?.sync) return failing.sync.last_attempt_at
  const oldest = Math.min(...row.platforms.map((p) => p.sync?.last_success_at ?? 0))
  return oldest > 0 ? oldest : null
}

/** 组件净钻石一行的值：名字没有时是作品 ID；平台按「PE PC」这样的写法；占比和净钻石同一个顺序。 */
export function overviewFlowSortValue(row: ComponentFlow, key: OverviewFlowSortKey): SortValue {
  switch (key) {
    case 'name':
      return row.name || row.item_id
    case 'account':
      return row.account_label
    case 'platform':
      return row.platforms.map((p) => p.platform.toUpperCase()).join(' ')
    case 'net':
    case 'share':
      return row.totals.net_diamonds
    case 'orders':
      return row.totals.order_count
    case 'synced':
      return lastSyncAt(row)
  }
}
