import { useMutation } from '@tanstack/react-query'
import { cn } from 'cn'
import { ArrowRightIcon } from 'lucide-react'
import { useState } from 'react'

import { liveNowSeconds } from '@/api/clock'
import { enableSchedule, reviewSchedule } from '@/api/endpoints/promotion-schedule'
import { errorMessage, isReauthCancelled } from '@/api/http'
import { FormError, FormField } from '@/components/app/form-field'
import { SearchBox } from '@/components/app/search-box'
import { StatusTag } from '@/components/app/status-tag'
import { formChanged, useDialogForm } from '@/components/app/use-unsaved-guard'
import { DialogStepHeight } from '@/components/motion/dialog-step'
import { Button } from '@/components/ui/button'
import { DialogBody, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { addDays, dayOf } from '@/lib/bjtime'
import type { MaterialSummary, PromotionRule, ScheduleInput, ScheduleReview, WeeklySchedule } from '@/types/promotions'

import { filterMaterials, materialPeriod, MODE_NAMES } from './material-model'
import { daySpan } from './promotions-model'
import { Choice } from './choice'
import { CAP_OPTIONS, coveredWeeks, draftSchedule, eligibleForGrant, grantRows, LEAD_OPTIONS, matchesWeeks, scheduleProblem, WEEKDAY_OPTIONS, weekdayNames, weeksLabel, type GrantRow } from './schedule-model'
import { SlotList } from './slot-list'

type Props = {
  schedule: WeeklySchedule
  materials: MaterialSummary[]
  label: string
  onSaved: (schedule: WeeklySchedule) => void
}

export function ScheduleForm({ schedule, materials, label, onSaved }: Props) {
  const [initial] = useState(() => draftSchedule(schedule, materials, liveNowSeconds()))
  const [draft, setDraft] = useState(initial)
  const [recent, setRecent] = useState(false)
  const [repeat, setRepeat] = useState(false)
  const [confirmed, setConfirmed] = useState(false)
  const review = useMutation({
    mutationFn: () => reviewSchedule(schedule.account_id, draft), retry: false, meta: { quiet: true },
  })
  const save = useMutation({
    mutationFn: (v: ScheduleReview) => enableSchedule(schedule.account_id, {
      ticket: v.ticket, confirmed, accept_recent: recent, accept_repeat: repeat,
    }),
    retry: false, meta: { quiet: true }, onSuccess: onSaved,
  })
  const pending = review.isPending || save.isPending
  const { requestClose } = useDialogForm({ dirty: formChanged(initial, draft) || confirmed, busy: pending })
  const current = review.data
  const first = current?.slots[0]
  const weeks = coveredWeeks(draft, liveNowSeconds())
  const invalid = materials.find((m) => draft.materials.some((g) => g.component_id === m.component_id) && !matchesWeeks(m, weeks))
  const problem = scheduleProblem(draft, liveNowSeconds()) ?? (invalid ? '「' + invalid.name + '」不在适用期，调整时间或取消勾选' : null)
  const error = problem ?? (review.isError ? errorMessage(review.error) : save.isError && !isReauthCancelled(save.error) ? errorMessage(save.error) : null)
  function back() {
    setConfirmed(false)
    setRepeat(false)
    setRecent(false)
    review.reset()
    save.reset()
  }
  return (
    <DialogContent className="max-w-3xl" initialFocus={false}>
      {/* 第 1 步（时间和组件）和第 2 步（确认授权）之间对话框高度平滑过渡 */}
      <DialogStepHeight step={current ? 'confirm' : 'settings'}>
        <DialogHeader>
          <DialogTitle>{current ? '核对每周申请计划' : '设置每周自动申请'}</DialogTitle>
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-ink2">
            <span className="break-all font-medium text-ink">{label}</span>
            <span>手机版 · 资源中心</span><span>北京时间</span>
            <StatusTag tone="neutral">{current ? '2 / 2 确认授权' : '1 / 2 时间和组件'}</StatusTag>
          </div>
        </DialogHeader>
        <DialogBody key={current ? 'confirm' : 'settings'}>
          {!current ? <Setup draft={draft} materials={materials} disabled={pending} setDraft={(d) => { setDraft(d); review.reset() }} />
            : first ? <fieldset disabled={pending} className="flex min-w-0 flex-col gap-4">
              <div className="flex flex-wrap gap-x-4 gap-y-1 text-sm text-ink2 tabular-nums">
                <b className="font-medium text-ink">每{weekdayNames[draft.rule.weekday - 1]} {draft.rule.run_time} – {draft.end_time}</b>
                <span>每周最多 {draft.rule.weekly_cap} 件</span><span>每件间隔 ≥ 15 分钟</span><span>授权 {draft.materials.length} 件</span>
                <span>截止 {draft.through}</span>
              </div>
              <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-base font-medium tabular-nums">
                <span>{dayOf(first.run_at)} 提交</span><ArrowRightIcon className="size-4 text-ink3" />
                <span>{daySpan(first.start_time)} 展示</span>
              </div>
              <SlotList slots={current.slots} />
              <details className="motion-details rounded-md border border-line px-3 py-2 text-sm text-ink2">
                <summary className="cursor-pointer text-ink">授权期内共 {current.dates.length} 个提交日 · 查看全部日期</summary>
                <ul className="mt-2 max-h-48 divide-y divide-line overflow-auto tabular-nums">
                  {current.dates.map((day) => <li key={day.start_time} className="flex flex-wrap items-center gap-x-3 gap-y-1 py-2">
                    <span>{dayOf(day.run_at)} 提交</span>
                    <span>{daySpan(day.start_time)} 展示</span>
                    <span className="ml-auto">最多 {day.slots} 件</span>
                  </li>)}
                </ul>
              </details>
              <div className="flex flex-col gap-3 border-y border-line py-3">
                <div className="text-base font-medium">遇到网易提示时</div>
                {current.recent_tip && <Consent checked={recent} setChecked={setRecent} title="接受这条近期申请提示" text={current.recent_tip} />}
                <Consent checked={repeat} setChecked={setRepeat} title="同一周期申请多件时，允许继续一次" text={current.repeat_tip} />
              </div>
              <GrantList rows={grantRows(draft, materials, schedule.enabled ? schedule.materials : null, liveNowSeconds())} weeks={weeks} />
              <label className="flex items-start gap-2 text-base">
                <input type="checkbox" className="mt-1" checked={confirmed} onChange={(e) => setConfirmed(e.target.checked)} />
                我已核对「{current.label}」的组件和版本，授权每周上传宣传图并提交真实申请，使用对应名额。
              </label>
            </fieldset> : <p className="text-warn">截止日前已无可用时段，请调整时间。</p>}
        </DialogBody>
        <DialogFooter>
          <FormError className="mr-auto" message={error} />
          {current ? <>
            <Button disabled={pending} onClick={back}>返回修改</Button>
            <Button variant="primary" disabled={!first || !confirmed || pending || current.account_id !== schedule.account_id}
              loading={save.isPending} onClick={() => save.mutate(current)}>{schedule.enabled ? '确认更新授权' : '确认并启用'}</Button>
          </> : <>
            <Button disabled={pending} onClick={requestClose}>取消</Button>
            <Button variant="primary" loading={review.isPending} disabled={pending || !!problem} onClick={() => review.mutate()}>预览提交时间</Button>
          </>}
        </DialogFooter>
      </DialogStepHeight>
    </DialogContent>
  )
}

const CHANGE_TAGS = {
  added: { label: '新增', tone: 'ok' },
  changed: { label: '换版', tone: 'warn' },
  removed: { label: '去掉', tone: 'neutral' },
} as const

// 授权那一勾的对象：每件一行（名称、版本、参与方式、授权期内参加的周）。调整授权时差异在前，没变的折成一行。
function GrantList({ rows, weeks }: { rows: GrantRow[]; weeks: string[] }) {
  const diff = rows.some((r) => r.change)
  const shown = diff ? rows.filter((r) => r.change) : rows
  const same = diff ? rows.filter((r) => !r.change) : []
  const row = (r: GrantRow) => (
    <li key={r.component_id} className="flex flex-wrap items-center gap-x-3 gap-y-0.5 px-3 py-1.5 text-sm tabular-nums">
      <span className={cn('min-w-0 flex-1 basis-full font-medium break-all sm:basis-0', r.change === 'removed' && 'text-ink3 line-through')}>{r.name || '组件 ' + r.component_id}</span>
      <span className="text-ink2 sm:w-20">{r.from ? 'v' + r.from + ' → v' + r.version : 'v' + r.version}</span>
      <span className="text-ink2 sm:w-12">{r.mode ? MODE_NAMES[r.mode] : '—'}</span>
      <span className="text-ink2 sm:w-44">{r.change === 'removed' ? '—' : weeksLabel(r.weeks, weeks)}</span>
      {r.change && <StatusTag tone={CHANGE_TAGS[r.change].tone}>{CHANGE_TAGS[r.change].label}</StatusTag>}
    </li>
  )
  return (
    <ul aria-label="授权的组件" className="divide-y divide-line rounded-lg border border-line">
      {shown.map(row)}
      {same.length > 0 && <li>
        <details className="motion-details">
          <summary className="cursor-pointer px-3 py-1.5 text-sm text-ink2">其余 {same.length} 件不变</summary>
          <ul className="divide-y divide-line border-t border-line">{same.map(row)}</ul>
        </details>
      </li>}
    </ul>
  )
}

function Consent({ checked, setChecked, title, text }: {
  checked: boolean; setChecked: (v: boolean) => void; title: string; text: string
}) {
  return (
    <label className="flex items-start gap-2" aria-label={title}>
      <input type="checkbox" className="mt-1" checked={checked} onChange={(e) => setChecked(e.target.checked)} />
      <span className="flex flex-col gap-0.5 text-sm"><span>{title}</span><span className="break-all whitespace-pre-wrap text-ink3">{text}</span></span>
    </label>
  )
}

function Setup({ draft: d, materials, disabled, setDraft }: {
  draft: ScheduleInput; materials: MaterialSummary[]; disabled: boolean; setDraft: (v: ScheduleInput) => void
}) {
  const [q, setQ] = useState('')
  const today = dayOf(liveNowSeconds())
  const candidates = materials.filter(eligibleForGrant)
  const weeks = coveredWeeks(d, liveNowSeconds())
  const filtered = filterMaterials(candidates, 'all', q)
  const ids = new Set(d.materials.map((g) => g.component_id))
  const rule = (values: Partial<PromotionRule>) => setDraft({ ...d, rule: { ...d.rule, ...values } })
  function change(selected: Set<number>) {
    setDraft({ ...d, materials: candidates.filter((m) => selected.has(m.component_id)).map(({ component_id, version }) => ({ component_id, version })) })
  }
  return (
    <fieldset className="flex min-w-0 flex-col gap-3" disabled={disabled}>
      <Choice label="每周提交日" value={String(d.rule.weekday)} options={WEEKDAY_OPTIONS} onChange={(v) => rule({ weekday: Number(v) })} />
      <div className="grid grid-cols-2 gap-3">
        <FormField label="开始时间">{(aria) => <Input {...aria} type="time" value={d.rule.run_time} onChange={(e) => rule({ run_time: e.target.value })} />}</FormField>
        <FormField label="结束时间">{(aria) => <Input {...aria} type="time" value={d.end_time} onChange={(e) => setDraft({ ...d, end_time: e.target.value })} />}</FormField>
      </div>
      <div className="flex flex-wrap gap-x-6 gap-y-3">
        <Choice label="每周上限（含已有申请）" value={String(d.rule.weekly_cap)} options={CAP_OPTIONS} onChange={(v) => rule({ weekly_cap: Number(v) })} />
        <Choice label="申请哪一周展示（提交后）" value={String(d.rule.lead_weeks)} options={LEAD_OPTIONS} onChange={(v) => rule({ lead_weeks: Number(v) })} />
      </div>
      <FormField label="授权截止日" className="max-w-48">{(aria) => <Input {...aria} type="date" min={today} max={addDays(today, 365)}
        value={d.through} onChange={(e) => setDraft({ ...d, through: e.target.value })} />}</FormField>
      <div className="flex flex-wrap items-center justify-between gap-2 border-t border-line pt-3">
        <span className="text-base font-medium">授权素材　{d.materials.length} / {candidates.length} 件</span>
        <div className="flex flex-wrap items-center gap-1.5">
          <Button variant="ghost" size="xs" onClick={() => change(new Set(candidates.filter((m) => matchesWeeks(m, weeks)).map((m) => m.component_id)))}>全选可用</Button>
          <Button variant="ghost" size="xs" onClick={() => change(new Set())}>清空</Button>
          <SearchBox label="搜索授权组件" value={q} onChange={setQ} placeholder="搜索组件或作品 ID" />
        </div>
      </div>
      <div className="max-h-72 divide-y divide-line overflow-auto rounded-lg border border-line">
        {filtered.map((m) => (
          <label key={m.component_id} className="flex cursor-pointer items-center gap-3 px-3 py-2 text-sm hover:bg-hover">
            <input type="checkbox" checked={ids.has(m.component_id)} disabled={!ids.has(m.component_id) && !matchesWeeks(m, weeks)} onChange={(e) => {
              if (e.target.checked) ids.add(m.component_id)
              else ids.delete(m.component_id)
              change(ids)
            }} />
            <span className="flex min-w-0 flex-1 flex-col break-all">
              <span>{m.name} <span className="text-ink3">v{m.version}</span></span>
              <span className="text-xs text-ink3 tabular-nums">{m.item_id}</span>
              {m.week_scope === 'selected' && <span className="text-xs text-ink2">仅选 {m.weeks.length} 周 · {m.weeks.slice(0, 2).join('、')}{m.weeks.length > 2 ? ' 等' : ''}</span>}
              {!matchesWeeks(m, weeks) && <span className="text-xs text-warn">未覆盖授权期内的展示周</span>}
            </span>
            {m.week_scope !== 'selected' && <span className="max-w-36 text-xs text-ink2">{materialPeriod(m)}</span>}
            <StatusTag tone={m.mode === 'priority' ? 'ok' : 'neutral'}>{MODE_NAMES[m.mode]}</StatusTag>
          </label>
        ))}
        {!filtered.length && <p className="p-4 text-center text-sm text-ink3">没有符合条件的参与组件</p>}
      </div>
    </fieldset>
  )
}
