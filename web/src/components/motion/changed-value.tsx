import type * as React from 'react'

import { useHighlightOnChange, type HighlightKind } from './highlight'

/**
 * 一个值刷新后变了：它的底色闪一次。只包住这个值本身，左右各留一点底色的边（不占版面）。数字（金额、计数）用 value；
 * 轮询带来的状态变化（不在表格行里的，如详情页标题旁的状态）用 row。
 *
 *   <ChangedValue signal={b.balance_fen}><BalanceAmount fen={b.balance_fen} /></ChangedValue>
 */
export function ChangedValue({ signal, kind = 'value', children }: { signal: unknown; kind?: HighlightKind; children: React.ReactNode }) {
  const ref = useHighlightOnChange<HTMLSpanElement>(signal, kind)
  return (
    <span ref={ref} className="-mx-1 rounded-sm px-1">
      {children}
    </span>
  )
}
