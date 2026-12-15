import { cn } from 'cn'
import { PlayIcon, RotateCwIcon } from 'lucide-react'

import { LockHint } from '@/components/app/hint'
import { StatusTag } from '@/components/app/status-tag'
import { useHighlightOnChange } from '@/components/motion/highlight'
import { Button } from '@/components/ui/button'
import { formatDateTime } from '@/lib/format'
import type { ScheduleSlot, SlotTarget } from '@/types/promotions'

import { OPERATION_STATES } from './application-model'

const SLOT_TAGS = {
  ...OPERATION_STATES,
  scheduled: { label: '待执行', tone: 'neutral' },
  missed: { label: '已错过', tone: 'warn' },
  skipped: { label: '跳过', tone: 'neutral' },
} as const

type Props = {
  slots: ScheduleSlot[]
  immediate?: (slot: ScheduleSlot) => SlotTarget | null
  onReview?: (target: SlotTarget) => void
  /** 「立即申请」此刻不能点的原因（账号被一笔申请占着、进度没读到……）：按钮照样露出、不可点，旁边是锁。 */
  lock?: string | null
  /** 账号被占着时待执行时段的状态（「等待核实」），取代「待执行」。 */
  waiting?: string
}

export function SlotList({ slots, immediate, onReview, lock, waiting }: Props) {
  return <ol className="grid gap-2 sm:grid-cols-[repeat(auto-fit,minmax(132px,1fr))]" aria-label="分时提交计划">
    {slots.map((slot) => <SlotCard key={slot.ordinal + '/' + slot.run_at} slot={slot} target={immediate?.(slot)} onReview={onReview} lock={lock} waiting={waiting} />)}
  </ol>
}

type CardProps = Pick<Props, 'onReview' | 'lock' | 'waiting'> & { slot: ScheduleSlot; target?: SlotTarget | null }

function SlotCard({ slot, target, onReview, lock, waiting }: CardProps) {
  const tag = SLOT_TAGS[slot.state]
  const action = target?.retry_operation_id ? '重新申请' : '立即申请'
  const status = slot.state === 'failed' && !slot.sent_at ? '未提交'
    : slot.state === 'scheduled' ? waiting ?? (slot.component_id ? tag.label : '待递补') : tag.label
  // 轮询、刷新后这个时段的状态或选中的组件变了：整张卡片底色闪一次（--sel 渐隐）；没变的不闪。
  const ref = useHighlightOnChange<HTMLLIElement>(status + '\n' + slot.component_id)
  return (
    <li ref={ref} className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1.5 rounded-lg border border-line bg-side px-3 py-2.5 text-sm sm:flex-col sm:items-start">
      <div className="flex flex-wrap items-center justify-between gap-2 sm:w-full">
        <time className="text-lg font-semibold text-ink tabular-nums">{formatDateTime(slot.run_at).slice(-5)}</time>
        <StatusTag tone={tag.tone}>{status}</StatusTag>
      </div>
      <div className={cn('min-w-0 flex-1 break-all sm:w-full sm:flex-none', target && onReview && 'max-sm:order-last max-sm:basis-full')}>
        {slot.item_name && <span className="font-medium">{slot.item_name} <span className="text-xs text-ink3">v{slot.version}</span></span>}
        {slot.manual && !slot.retryable && <div className="text-xs text-acc tabular-nums">{slot.sent_at ? '手动提交 ' + formatDateTime(slot.sent_at) : '手动执行'}</div>}
        {slot.reason && <div className="text-xs text-ink2">{slot.reason}</div>}
        {target?.retry_operation_id && onReview && <div className="mt-1 text-xs text-acc tabular-nums">可重试至 {formatDateTime(slot.end_at).slice(5)}</div>}
        {!slot.item_name && !slot.reason && <span className="text-ink3">到时选件</span>}
      </div>
      {target && onReview && <div className="flex items-center gap-1.5 max-sm:ml-auto sm:mt-auto sm:w-full">
        <Button size="sm" className="text-acc sm:flex-1" disabled={!!lock}
          aria-label={action + ' · ' + slot.item_name} onClick={() => { if (!lock) onReview(target) }}>
          {target.retry_operation_id ? <RotateCwIcon aria-hidden /> : <PlayIcon aria-hidden />}{action}
        </Button>
        {lock && <LockHint what={action} reason={lock} />}
      </div>}
    </li>
  )
}
