import { cn } from 'cn'

import { CopyCell } from '@/components/app/copy-cell'
import { Button } from '@/components/ui/button'
import { PLACEHOLDER } from '@/lib/format'

export function WorkName({ row, muted = false }: { row: { item_id: string; item_name: string; appliedWeeks?: string }; muted?: boolean }) {
  return (
    <div className="min-w-0 py-1.5 text-left">
      <div className={cn('max-w-80 font-medium whitespace-normal break-all', muted ? 'text-ink2' : 'text-ink')}>{row.item_name || PLACEHOLDER}</div>
      {row.item_id && <span className="text-xs font-normal text-ink3 tabular-nums"><CopyCell label="作品 ID" value={row.item_id}>{row.item_id}</CopyCell></span>}
      {row.appliedWeeks && <div className="text-xs font-normal whitespace-normal text-warn">已申请展示周 · {row.appliedWeeks}</div>}
    </div>
  )
}

export const SIZE = 25
export function Pager({ count, page, setPage }: { count: number; page: number; setPage: (p: number) => void }) {
  if (count <= SIZE) return null
  return (
    <div className="flex items-center justify-end gap-3 border-t border-line px-(--panel-x) py-2">
      <Button size="sm" disabled={page === 0} onClick={() => setPage(page - 1)}>上一页</Button>
      <span className="text-sm text-ink2 tabular-nums">{page + 1} / {Math.ceil(count / SIZE)}</span>
      <Button size="sm" disabled={(page + 1) * SIZE >= count} onClick={() => setPage(page + 1)}>下一页</Button>
    </div>
  )
}
