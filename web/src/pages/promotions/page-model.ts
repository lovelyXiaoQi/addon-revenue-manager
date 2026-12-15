import type { MaterialSummary, PromotionApplication, PromotionItem, PromotionOperation, ScheduleSlot } from '../../types/promotions.ts'

/** 三个标签页的值（地址栏 ?tab=）。组件与素材是默认的，旧链接的 tab=materials 也落到它。 */
export type PromotionTab = 'items' | 'preview' | 'records'

export type TabCounts = Record<PromotionTab, number | null>

type CountInput = {
  /** 网易给的候选组件（有推广位查看权限时才有）。 */
  items?: readonly PromotionItem[]
  /** 本地素材（能维护素材时才有）。 */
  library?: readonly MaterialSummary[]
  /** 本地申请（有申请权限时才有）。 */
  operations?: readonly PromotionOperation[]
  /** 自动申请的时段。 */
  slots?: readonly ScheduleSlot[]
  /** 网易的申请记录（两端）。 */
  applications?: readonly PromotionApplication[]
  now: number
}

// 标签上的数字。排期与申请、申请记录和侧栏「推广位」角标、总览待处理同口径（internal/promotions/pending.go）：
//   - 排期与申请：等待二次确认（含已过期）、结果不明的申请，加上确定没发出、时段还没结束的可重试时段；
//   - 申请记录：网易要求更正（to_modify）的记录；
//   - 组件与素材：网易受限或参与中素材待补的组件（同一件只算一次），是页面自己的数，不进角标。
// 读不到的那一块（没有权限、还没读到）给 null，页面不显示数字。
export function tabCounts({ items, library, operations, slots, applications, now }: CountInput): TabCounts {
  let parts: Set<string> | null = null
  if (items || library) {
    parts = new Set<string>()
    for (const item of items ?? []) if (item.reject_reason) parts.add(item.item_id)
    for (const m of library ?? []) if (m.mode !== 'off' && m.missing.length) parts.add(m.item_id || 'component:' + m.component_id)
  }
  let waiting: number | null = null
  if (operations || slots) {
    waiting = (operations ?? []).filter((op) => op.state === 'confirm' || op.state === 'unknown').length
      + (slots ?? []).filter((s) => s.state === 'failed' && s.retryable && !!s.operation_id && !s.sent_at && s.end_at > now).length
  }
  return {
    items: parts ? parts.size : null,
    preview: waiting,
    records: applications ? applications.filter((r) => r.status === 'to_modify').length : null,
  }
}
