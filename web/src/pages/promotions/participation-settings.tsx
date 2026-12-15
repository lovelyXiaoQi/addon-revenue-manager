import { cn } from 'cn'
import { CalendarDaysIcon, CheckIcon, ChevronLeftIcon, ChevronRightIcon } from 'lucide-react'
import { useState } from 'react'

import { liveNowSeconds } from '@/api/clock'
import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { FormField } from '@/components/app/form-field'
import { Hint } from '@/components/app/hint'
import { Button } from '@/components/ui/button'
import { CollapsePanel } from '@/components/ui/collapse'
import { Input } from '@/components/ui/input'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { addDays, dayOf, isDay } from '@/lib/bjtime'
import { formatMonthDay } from '@/lib/format'
import { customized } from '@/lib/promotion-copy'
import type { MaterialDraft, Participation, PromotionRule, WeekScope } from '@/types/promotions'

import { changeScope, MAX_WEEKS, monday, plannedDay, updateWeek, weekTitle } from './display-weeks'

type Props = {
  draft: MaterialDraft
  edit: (fields: Partial<MaterialDraft>) => void
  first: string
  rule: PromotionRule
}

export function ParticipationSettings({ draft: d, edit, first, rule }: Props) {
  return (
    // 选周的那块（只选几周、日期范围）展开收起时高度过渡（CollapsePanel，--dur-fast），下面的内容跟着走、不跳。
    // 间距放在折叠层里面（pt-3）：收起到 0 的过程中、拿掉的那一下都不留空隙。
    <section className="flex flex-col rounded-lg border border-line bg-side p-3" aria-label="参加设置">
      <div className="grid gap-3 md:grid-cols-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="inline-flex items-center gap-1.5 font-medium">参与方式<Hint label="排序规则">先排优先组再排轮换组，组内从未申请的在前，其余按上次申请从早到晚</Hint></span>
          <ToggleGroup<Participation> aria-label="参与方式" value={d.mode} onValueChange={(mode) => edit({ mode })}>
            <ToggleGroupItem value="priority">优先</ToggleGroupItem>
            <ToggleGroupItem value="rotate">轮换</ToggleGroupItem>
            <ToggleGroupItem value="off">不参与</ToggleGroupItem>
          </ToggleGroup>
        </div>
        <div className="flex flex-wrap items-center justify-between gap-2 md:border-l md:border-line md:pl-3">
          <span className="font-medium">参加哪些展示周</span>
          <ToggleGroup<WeekScope> aria-label="参加哪些展示周" value={d.week_scope} onValueChange={(scope) => edit(changeScope(scope, first))}>
            <ToggleGroupItem value="every">每周</ToggleGroupItem>
            <ToggleGroupItem value="selected">只选几周</ToggleGroupItem>
            <ToggleGroupItem value="range">日期范围</ToggleGroupItem>
          </ToggleGroup>
        </div>
      </div>
      <CollapsePanel open={d.week_scope === 'selected'} className="pt-3"><WeekPicker draft={d} edit={edit} first={first} rule={rule} /></CollapsePanel>
      <CollapsePanel open={d.week_scope === 'range'} className="grid gap-2 pt-3 sm:grid-cols-2">
        <FormField label="展示开始日期">{(aria) => <Input {...aria} type="date" value={d.valid_from} onChange={(e) => edit({ valid_from: e.target.value })} />}</FormField>
        <FormField label="展示结束日期">{(aria) => <Input {...aria} type="date" value={d.valid_until} onChange={(e) => edit({ valid_until: e.target.value })} />}</FormField>
      </CollapsePanel>
    </section>
  )
}

function WeekPicker({ draft: d, edit, first, rule }: Props) {
  const dates = d.overrides.map((w) => w.week)
  const [start, setStart] = useState(() => dates[0] ?? first)
  const [removing, setRemoving] = useState<string>()
  const days = Array.from({ length: 6 }, (_, i) => addDays(start, i * 7))
  const other = dates.filter((w) => !days.includes(w))
  const today = dayOf(liveNowSeconds())
  function remove(week: string) {
    edit({ overrides: d.overrides.filter((w) => w.week !== week) })
    setRemoving(undefined)
  }
  function toggle(week: string) {
    const row = d.overrides.find((w) => w.week === week)
    if (!row) edit({ overrides: updateWeek(d, week, {}) })
    else if (customized(row)) setRemoving(week)
    else remove(week)
  }
  return (
    <div className="flex min-w-0 flex-col gap-2 border-t border-line pt-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="flex items-center gap-1.5 text-sm">
          <CalendarDaysIcon className="size-4 text-ink3" />已选 {dates.length} / {MAX_WEEKS} 周
          <span className="text-xs text-ink3">当前规则提前 {rule.lead_weeks} 周提交</span>
        </span>
        <div className="flex max-w-full flex-wrap items-center gap-1">
          <Button size="icon-sm" aria-label="前六周" onClick={() => setStart(addDays(start, -42))}><ChevronLeftIcon /></Button>
          <Button size="xs" variant="ghost" onClick={() => setStart(first)}>最近展示周</Button>
          <Button size="icon-sm" aria-label="后六周" onClick={() => setStart(addDays(start, 42))}><ChevronRightIcon /></Button>
          <Input className="w-auto min-w-0" type="date" aria-label="跳转到日期所在周" value={start}
            onChange={(e) => { if (isDay(e.target.value)) setStart(monday(e.target.value)) }} />
        </div>
      </div>
      <div className="grid grid-cols-2 gap-2 md:grid-cols-3">
        {days.map((week) => {
          const selected = dates.includes(week)
          const submission = plannedDay(week, rule)
          const disabled = !selected && (dates.length >= MAX_WEEKS || week <= today)
          return (
            <button key={week} type="button" aria-pressed={selected} disabled={disabled} onClick={() => toggle(week)}
              className={cn('flex min-w-0 items-center gap-2 rounded-md border px-2.5 py-2 text-left focus-visible:outline-2 focus-visible:outline-acc disabled:opacity-50',
                selected ? 'border-acc bg-sel' : 'border-line2 bg-surf enabled:hover:bg-hover')}>
              <span className={cn('grid size-4 shrink-0 place-items-center rounded-sm border', selected ? 'border-brand bg-brand text-brandink' : 'border-line2')}>
                {selected && <CheckIcon className="size-3" aria-hidden />}
              </span>
              <span className="flex min-w-0 flex-col tabular-nums">
                <span className="text-sm font-medium" title={weekTitle(week)}>{formatMonthDay(week)} 周</span>
                <span className="text-xs text-ink2">{submission < today ? '提交日已过' : formatMonthDay(submission) + ' 提交'}</span>
              </span>
            </button>
          )
        })}
      </div>
      {!!other.length && <div className="flex flex-wrap items-center gap-1 text-xs text-ink2">
        其他已选周
        {other.map((w) => <Button size="xs" key={w} onClick={() => setStart(w)}>{w}</Button>)}
      </div>}
      {!!removing && <ConfirmDialog open title="取消这一周" consequence={'一并移除 ' + weekTitle(removing) + ' 的单周文案，默认文案保留。'}
        confirmLabel="取消这一周" onCancel={() => setRemoving(undefined)} onConfirm={() => remove(removing)} />}
    </div>
  )
}
