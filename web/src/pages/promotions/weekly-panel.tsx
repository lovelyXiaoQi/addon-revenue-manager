import { useMutation } from '@tanstack/react-query'
import { CalendarClockIcon, PauseIcon, Settings2Icon } from 'lucide-react'
import { useState } from 'react'

import { liveNowSeconds } from '@/api/clock'
import { pauseSchedule } from '@/api/endpoints/promotion-schedule'
import { errorMessage } from '@/api/http'
import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { Panel, PanelHeader } from '@/components/app/panel'
import { StatusTag } from '@/components/app/status-tag'
import { GuardedDialog } from '@/components/app/unsaved-guard'
import { Button } from '@/components/ui/button'
import { formatDateTime } from '@/lib/format'
import type { MaterialSummary, PromotionPreview, SlotTarget, WeeklySchedule } from '@/types/promotions'

import type { HoldView } from './application-model'
import { ScheduleForm } from './schedule-form'
import { assignSlots, eligibleForGrant, immediateTarget, staleGrants, weekdayNames } from './schedule-model'
import { SlotList } from './slot-list'

type Props = {
  schedule: WeeklySchedule
  materials: MaterialSummary[]
  label: string
  preview?: PromotionPreview
  canEnable: boolean
  canPause: boolean
  changed: (current?: WeeklySchedule) => void
  prepare: () => void
  /** 页面顶上周卡片选中的展示周：时段卡片只看这一周。 */
  target: number | null
  onReview?: (target: SlotTarget) => void
  /** 「立即申请」此刻不能点的原因；为空时可以点。 */
  lock?: string | null
  /** 有一笔申请占着账号：状态标签、「下次」和待执行时段按它写，不再显示「已启用 · 下次 …」。 */
  hold?: HoldView | null
}

// 暂停全部账号在页面右上的「⋯」里（全局的操作不挂在单个账号上），这里只管本账号。
export function WeeklyPanel({ schedule: s, materials, label, preview, canEnable, canPause, changed, prepare, target, onReview, lock, hold }: Props) {
  const [editing, setEditing] = useState(false)
  const [pause, setPause] = useState(false)
  const stop = useMutation({
    mutationFn: async () => { await pauseSchedule(s.account_id, false) }, retry: false, meta: { quiet: true },
    onSuccess: () => { setPause(false); changed() },
  })
  const now = liveNowSeconds()
  const ready = materials.filter(eligibleForGrant).length
  const stale = canEnable && s.enabled ? staleGrants(s, materials) : []
  const next = s.slots.find((v) => v.state === 'scheduled' && v.end_at > now)
  const weeks = [...new Map(s.slots.map((slot) => [slot.start_time, slot])).values()]
  const selected = weeks.find((w) => w.start_time === target)?.execution_week
  const slots = selected !== undefined ? assignSlots(s, preview, selected, now) : []
  const status = !s.enabled ? { label: s.revision ? '已暂停' : '未启用', tone: 'neutral' as const } : hold?.schedule ?? { label: '已启用', tone: 'ok' as const }
  const body = s.enabled || !!s.reason
  return (
    <Panel>
      <PanelHeader className={body ? undefined : 'border-b-0'} title={<span className="flex items-center gap-2"><CalendarClockIcon className="size-4 text-acc" />每周自动申请</span>}
        description={<StatusTag tone={status.tone}>{status.label}</StatusTag>}
        actions={<div className="flex flex-wrap gap-1.5">
          {canPause && s.enabled && <Button size="sm" onClick={() => setPause(true)}><PauseIcon />暂停本账号</Button>}
          {canEnable && (ready || s.enabled
            ? <Button size="sm" variant={s.enabled ? 'default' : 'primary'} onClick={() => setEditing(true)}><Settings2Icon />{s.enabled ? '调整授权' : '设置自动申请'}</Button>
            : <Button size="sm" variant="primary" onClick={prepare}>先准备素材</Button>)}
        </div>} />
      {body && <div className="flex flex-col gap-3 px-(--panel-x) py-3 text-sm">
        {!s.enabled ? <span className="text-warn">{s.reason}</span> : <>
          <div className="flex flex-wrap items-center gap-x-4 gap-y-2 text-ink2 tabular-nums">
            <strong className="font-medium text-ink">每{weekdayNames[s.rule.weekday - 1]} {s.rule.run_time} – {s.end_time}（北京时间）</strong>
            <span>提前 {s.rule.lead_weeks} 周</span><span>每周最多 {s.rule.weekly_cap} 件</span>
            <span>授权 {s.materials.length} 件，至 {s.through}</span>
            {hold ? <span className={hold.schedule.tone === 'warn' ? 'text-warn' : 'text-ink2'}>{hold.next}</span>
              : <span className="text-acc">{next ? '下次 ' + formatDateTime(next.run_at) : '近期无待执行时段'}</span>}
          </div>
          {stale.length > 0 && <div className="text-warn">{stale.length} 件素材已变更，更新授权前会跳过</div>}
          {slots.length > 0
            ? <SlotList slots={slots} immediate={(slot) => immediateTarget(s, slot, now)} onReview={onReview} lock={lock} waiting={hold?.slot} />
            : <span className="text-ink3">这一周没有自动提交时段</span>}
        </>}
      </div>}
      {editing && <GuardedDialog open onClose={() => setEditing(false)}>
        <ScheduleForm schedule={s} materials={materials} label={label} onSaved={(v) => { setEditing(false); changed(v) }} />
      </GuardedDialog>}
      {pause && <ConfirmDialog open title={'暂停「' + label + '」的自动申请'}
        consequence="停止还没发出的申请，保留网易已收到的申请。再次启用需重新授权。"
        confirmLabel="暂停" pending={stop.isPending} error={stop.isError ? errorMessage(stop.error) : null}
        onCancel={() => { setPause(false); stop.reset() }} onConfirm={() => stop.mutate()} />}
    </Panel>
  )
}
