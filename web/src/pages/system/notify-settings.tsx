import { useId, useState } from 'react'
import { toast } from 'sonner'

import { errorMessage, isApiError } from '@/api/http'
import { useSaveNotifySettings } from '@/api/queries/notify'
import { Panel, PanelHeader } from '@/components/app/panel'
import { StatusTag } from '@/components/app/status-tag'
import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { FormError } from '@/components/app/form-field'
import { useUnsavedGuard } from '@/components/app/use-unsaved-guard'
import type { NotifySettings, NotifySettingsInput } from '@/types/notify'

import {
  HOURS,
  hourText,
  settingsChanged,
  settingsErrorField,
  settingsInputOf,
  settingsProblem,
  type SettingsProblem,
} from './notify-model'

function HourSelect({ value, onChange, label, disabled }: { value: number; onChange: (hour: number) => void; label: string; disabled?: boolean }) {
  return (
    <Select<number> value={value} onValueChange={(next) => next !== null && onChange(next)} disabled={disabled}>
      <SelectTrigger aria-label={label} className="h-8 w-[6.5rem] tabular-nums">
        <SelectValue>{(v: number) => hourText(v)}</SelectValue>
      </SelectTrigger>
      <SelectContent>
        {HOURS.map((h) => (
          <SelectItem key={h} value={h} className="tabular-nums">
            {hourText(h)}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
}

/** 一行：名称、启用、时刻（跨夜的结束写「次日」）、这一项的错误。 */
const ROW = 'flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line py-2 text-sm'

/** 发送计划：安静时段（北京时间，可跨夜）和每日汇总的时刻；保存后马上生效。 */
export function SettingsPanel({ settings, className }: { settings: NotifySettings; className?: string }) {
  const saved = settingsInputOf(settings)
  const [form, setForm] = useState<NotifySettingsInput>(saved)
  const [synced, setSynced] = useState(settings)
  // 服务端的设置变了（保存成功、别人改了）：表单跟着换
  if (settings !== synced) {
    setSynced(settings)
    setForm(settingsInputOf(settings))
  }
  const [problem, setProblem] = useState<{ field: SettingsProblem['field'] | null; message: string } | null>(null)
  const quietId = useId()
  const digestId = useId()
  const save = useSaveNotifySettings({
    onError: (error) => {
      const field = isApiError(error) ? settingsErrorField(error.code) : null
      setProblem({ field, message: errorMessage(error, '保存失败') })
    },
  })
  const change = (next: Partial<NotifySettingsInput>) => {
    setForm((f) => ({ ...f, ...next }))
    setProblem(null)
  }
  const dirty = settingsChanged(form, saved)
  // 改过没保存：跳页、换标签页、刷新先问
  useUnsavedGuard({ dirty })

  const submit = () => {
    const local = settingsProblem(form)
    if (local) {
      setProblem(local)
      return
    }
    save.mutate(form, { onSuccess: () => toast.success('发送计划已保存') })
  }

  const errorOf = (field: 'quiet' | 'digest') =>
    problem?.field === field ? (
      <span role="alert" className="basis-full text-xs text-bad sm:basis-auto">
        {problem.message}
      </span>
    ) : null

  return (
    <Panel className={className}>
      <PanelHeader title="发送计划" description="北京时间" />
      <div className="flex flex-col px-(--panel-x) pb-3">
        <div className={ROW}>
          <label htmlFor={quietId} className="flex w-24 items-center gap-2 text-ink select-none">
            <input
              id={quietId}
              type="checkbox"
              checked={form.quiet_enabled}
              disabled={save.isPending}
              onChange={(event) => change({ quiet_enabled: event.target.checked })}
              className="size-4 shrink-0 accent-acc"
            />
            安静时段
          </label>
          <HourSelect label="安静时段开始" value={form.quiet_from_hour} disabled={!form.quiet_enabled || save.isPending} onChange={(h) => change({ quiet_from_hour: h })} />
          <span className="text-ink3">至</span>
          <HourSelect label="安静时段结束" value={form.quiet_to_hour} disabled={!form.quiet_enabled || save.isPending} onChange={(h) => change({ quiet_to_hour: h })} />
          {form.quiet_to_hour < form.quiet_from_hour && <span className="text-ink3">次日</span>}
          {errorOf('quiet')}
        </div>
        <div className={ROW}>
          <label htmlFor={digestId} className="flex w-24 items-center gap-2 text-ink select-none">
            <input
              id={digestId}
              type="checkbox"
              checked={form.digest_enabled}
              disabled={save.isPending}
              onChange={(event) => change({ digest_enabled: event.target.checked })}
              className="size-4 shrink-0 accent-acc"
            />
            每日汇总
          </label>
          <HourSelect label="每日汇总时刻" value={form.digest_hour} disabled={!form.digest_enabled || save.isPending} onChange={(h) => change({ digest_hour: h })} />
          {errorOf('digest')}
        </div>
        <div className={ROW}>
          <span className="w-24 text-ink">消息链接</span>
          {settings.links_enabled ? <StatusTag status="enabled">带链接</StatusTag> : <StatusTag tone="warn">不带链接（未配置对外地址）</StatusTag>}
        </div>
        <FormError className="mt-3" message={problem && problem.field === null ? problem.message : null} />
        <div className="mt-3 flex flex-wrap items-center gap-2">
          <Button variant="primary" loading={save.isPending} disabled={!dirty || save.isPending} onClick={submit}>
            保存
          </Button>
          {dirty && !save.isPending && (
            <Button
              variant="ghost"
              onClick={() => {
                setForm(saved)
                setProblem(null)
              }}
            >
              还原
            </Button>
          )}
        </div>
      </div>
    </Panel>
  )
}
