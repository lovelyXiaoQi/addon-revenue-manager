import { cn } from 'cn'

import { formatNumber, type NumberKind } from '@/lib/format'

/**
 * 一个数：等宽数字、不折行，按种类格式化（lib/format 的 formatNumber）。单位写在表头或标签上，这里只写数。
 *
 *   <Num value={row.net_diamonds} kind="diamonds" />          4,268,000
 *   <Num value={row.amount_fen} kind="fen" signed />          +13,282.17
 *   <Num value={share.ratio_bps} kind="share" />              45.27%
 *
 * 没有值（null）时是淡色的「—」。negative="bad"：负数标红（差额、退款）。
 */
export function Num({
  value,
  kind = 'int',
  signed = false,
  negative,
  className,
}: {
  value: number | null | undefined
  kind?: NumberKind
  signed?: boolean
  negative?: 'bad'
  className?: string
}) {
  const missing = value === null || value === undefined
  return (
    <span
      className={cn(
        'whitespace-nowrap tabular-nums',
        missing && 'text-ink3',
        negative === 'bad' && !missing && value < 0 && 'text-bad',
        className,
      )}
    >
      {formatNumber(value, kind, { signed })}
    </span>
  )
}
