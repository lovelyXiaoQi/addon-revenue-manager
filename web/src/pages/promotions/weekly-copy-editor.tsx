import { ChevronDownIcon, ChevronUpIcon } from 'lucide-react'
import { useId, useState } from 'react'

import { StateLine } from '@/components/app/empty-state'
import { FormField } from '@/components/app/form-field'
import { StatusTag } from '@/components/app/status-tag'
import { Button } from '@/components/ui/button'
import { CollapsePanel } from '@/components/ui/collapse'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Textarea } from '@/components/ui/textarea'
import { customized } from '@/lib/promotion-copy'
import type { MaterialDraft, WeekText } from '@/types/promotions'

import { copyWeekChoices, MAX_WEEKS, updateWeek, weekTitle } from './display-weeks'

type Props = {
  draft: MaterialDraft
  first: string
  preferred: string[]
  edit: (change: Partial<MaterialDraft>) => void
}

export function WeeklyCopyEditor({ draft, first, preferred, edit }: Props) {
  const [open, setOpen] = useState(false)
  const [picked, setPicked] = useState('')
  const labelId = useId()
  const panelId = useId()
  const modified = draft.overrides.filter(customized)
  const choices = copyWeekChoices(draft, first, preferred)
  const week = [picked, modified[0]?.week, first].find((v) => v && choices.includes(v)) ?? choices[0]
  const current = draft.overrides.find((item) => item.week === week)
  const full = !current && modified.length >= MAX_WEEKS
  function change(fields: Partial<Pick<WeekText, 'activity' | 'update'>>) {
    if (!week) return
    setPicked(week)
    edit({ overrides: updateWeek(draft, week, fields) })
  }
  return (
    <div className="mt-4 rounded-lg border border-line">
      <button type="button" className="flex w-full flex-wrap items-center gap-2 rounded-lg px-3 py-2.5 text-left hover:bg-hover"
        aria-expanded={open} aria-controls={panelId} onClick={() => setOpen(!open)}>
        <span className="font-medium">单独修改某周文案</span>
        <span className="text-xs text-ink3">可选</span>
        <span className="ml-auto text-sm text-ink2">{modified.length ? modified.length + ' 周有改动' : '全部沿用默认文案'}</span>
        {open ? <ChevronUpIcon className="size-4" /> : <ChevronDownIcon className="size-4" />}
      </button>
      {/* 展开、收起时高度过渡（--dur-fast），对话框跟着长、下面的内容不跳 */}
      <CollapsePanel open={open} id={panelId} className="flex flex-col gap-3 border-t border-line p-3">
        {!week ? <StateLine className="px-0">未选展示周</StateLine> : <>
          <div className="flex max-w-full min-w-0 flex-wrap items-center gap-2 text-sm">
            <span id={labelId}>展示周</span>
            <Select<string> value={week} onValueChange={(v) => { if (v) setPicked(v) }}>
              <SelectTrigger aria-labelledby={labelId} className="w-auto max-w-full tabular-nums">
                <SelectValue>{(v: string) => weekTitle(v)}</SelectValue>
              </SelectTrigger>
              <SelectContent>
                {choices.map((v) => <SelectItem key={v} value={v} className="tabular-nums">{weekTitle(v)}{modified.some((m) => m.week === v) ? ' · 已修改' : ''}</SelectItem>)}
              </SelectContent>
            </Select>
          </div>
          {modified.length > 0 && <div className="flex flex-wrap items-center gap-1 text-xs text-ink2">
            已修改
            {modified.map((m) => choices.includes(m.week)
              ? <Button size="xs" variant={week === m.week ? 'primary' : 'default'} key={m.week} onClick={() => setPicked(m.week)}>{m.week}</Button>
              : <span className="text-warn" key={m.week}>{m.week}（范围外）</span>)}
          </div>}
          {full ? <p className="text-sm text-warn">最多可单独修改 {MAX_WEEKS} 周。请先选一周恢复为默认文案。</p>
            : <div className="grid gap-3 md:grid-cols-2">
              <OverrideField label="当周联动或活动" value={current?.activity ?? ''} base={draft.activity} onChange={(activity) => change({ activity })} />
              <OverrideField label="当周更新说明" value={current?.update ?? ''} base={draft.update} onChange={(update) => change({ update })} />
            </div>}
        </>}
      </CollapsePanel>
    </div>
  )
}

function OverrideField({ label, value, base, onChange }: { label: string; value: string; base: string; onChange: (value: string) => void }) {
  const own = !!value.trim()
  return (
    <FormField label={label} labelAside={own
      ? <Button size="xs" variant="link" onClick={() => onChange('')}>恢复默认</Button>
      : <StatusTag tone={base.trim() ? 'neutral' : 'warn'}>{base.trim() ? '沿用默认' : '缺少默认文案'}</StatusTag>}>
      {(aria) => <Textarea {...aria} className="max-h-40 resize-y max-sm:text-lg" value={value}
        placeholder={base.trim() || '填写当周内容，或补充上方默认文案'} onChange={(e) => onChange(e.target.value)} />}
    </FormField>
  )
}
