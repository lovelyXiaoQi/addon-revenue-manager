import { useSuspenseQuery } from '@tanstack/react-query'
import { Suspense, useId, useRef, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage, isApiError } from '@/api/http'
import { syncSettingsQuery, useSaveSyncSettings } from '@/api/queries/sync'
import { FormError } from '@/components/app/form-field'
import { Panel, PanelHeader } from '@/components/app/panel'
import { useUnsavedGuard } from '@/components/app/use-unsaved-guard'
import { Button } from '@/components/ui/button'
import { UnitInput } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'

import {
  SETTINGS_FIELDS,
  listingsFastText,
  parseSettingsForm,
  settingsChanged,
  settingsErrorField,
  settingsToForm,
  type SettingsField,
  type SettingsForm,
} from './sync-model'

type Problem = { field: SettingsField | null; message: string }

/** 一行：标签（带单位或时区）、框（单位在框尾）、改过时的已存值、一行错误。 */
const ROW = 'grid grid-cols-[minmax(0,1fr)_8rem] items-center gap-x-4 gap-y-1 border-b border-line py-2 sm:grid-cols-[12rem_8rem_minmax(0,1fr)]'

/** 此刻加快刷新的账号会变（结果出来、过了一小时）：开着这一页时每分钟再取一次。 */
const REFRESH_MS = 60_000

function SettingsFormBody({ accountLabel }: { accountLabel: (id: number) => string }) {
  const saved = useSuspenseQuery({ ...syncSettingsQuery(), refetchInterval: REFRESH_MS }).data
  const [form, setForm] = useState<SettingsForm>(() => settingsToForm(saved))
  const [base, setBase] = useState(saved)
  const [problem, setProblem] = useState<Problem | null>(null)
  const inputs = useRef<Partial<Record<SettingsField, HTMLInputElement | null>>>({})
  const enabledId = useId()
  const idPrefix = useId()
  const dirty = settingsChanged(form, saved)
  // 改过没保存：跳页、换标签页、刷新先问
  useUnsavedGuard({ dirty })

  // 别处改了设置（重新取到了新的）：没在改的表单跟着换成新的
  if (saved !== base) {
    setBase(saved)
    if (!settingsChanged(form, base)) setForm(settingsToForm(saved))
  }

  const save = useSaveSyncSettings({
    onError: (error) => {
      const field = isApiError(error) ? settingsErrorField(error.code, error.message) : null
      setProblem({ field, message: errorMessage(error, '保存失败') })
      if (field) inputs.current[field]?.focus()
    },
  })

  const submit = (event: React.FormEvent) => {
    event.preventDefault()
    if (save.isPending) return
    const parsed = parseSettingsForm(form)
    if (!parsed.ok) {
      setProblem({ field: parsed.field, message: parsed.message })
      inputs.current[parsed.field]?.focus()
      return
    }
    setProblem(null)
    save.mutate(parsed.settings, {
      onSuccess: (next) => {
        setForm(settingsToForm(next))
        toast.success('拉取计划已保存')
      },
    })
  }

  const edit = (field: SettingsField, value: string) => {
    setForm((f) => ({ ...f, [field]: value }))
    if (problem?.field === field) setProblem(null)
  }

  return (
    <form noValidate onSubmit={submit} aria-busy={save.isPending || undefined} className="flex flex-col px-(--panel-x) pb-3">
      <div className={ROW}>
        <label htmlFor={enabledId} className="text-sm text-ink">
          定时拉取
        </label>
        <span className="flex h-8 items-center gap-2">
          <input
            id={enabledId}
            type="checkbox"
            checked={form.enabled}
            disabled={save.isPending}
            onChange={(event) => setForm((f) => ({ ...f, enabled: event.target.checked }))}
            className="size-4 shrink-0 accent-acc"
          />
          <span className="text-sm text-ink2">{form.enabled ? '已启用' : '已停用'}</span>
        </span>
        {form.enabled !== saved.enabled && <span className="text-xs text-ink3">已存 {saved.enabled ? '启用' : '停用'}</span>}
      </div>
      {SETTINGS_FIELDS.map(({ field, label, unit, note, min, max }) => {
        const id = `${idPrefix}-${field}`
        const error = problem?.field === field ? problem.message : null
        const changed = form[field].trim() !== String(saved[field])
        // 作品列表：此刻按 5 分钟在刷的账号（不看这里的间隔）
        const fast = field === 'listings_refresh_minutes' ? saved.listings_fast : []
        return (
          <div key={field} className={ROW}>
            <label htmlFor={id} className="text-sm text-ink">
              {label}（{note}）
            </label>
            <UnitInput
              ref={(el) => {
                inputs.current[field] = el
              }}
              id={id}
              unit={unit}
              value={form[field]}
              inputMode="numeric"
              min={min}
              max={max}
              autoComplete="off"
              readOnly={save.isPending}
              aria-invalid={error ? true : undefined}
              aria-describedby={error ? `${id}-error` : undefined}
              onChange={(event) => edit(field, event.target.value)}
              className={unit.length > 1 ? 'pr-12! text-right' : 'text-right'}
            />
            <span className="col-span-2 flex flex-wrap gap-x-3 text-xs sm:col-span-1">
              {changed && (
                <span className="text-ink3 tabular-nums">
                  已存 {saved[field]} {unit}
                </span>
              )}
              {error && (
                <span id={`${id}-error`} role="alert" className="text-bad">
                  {error}
                </span>
              )}
              {fast.map((f) => (
                <span key={f.account_id} className="text-ink2 tabular-nums">
                  {listingsFastText(f, accountLabel, liveNowSeconds())}
                </span>
              ))}
            </span>
          </div>
        )
      })}
      <FormError className="mt-3" message={problem && problem.field === null ? problem.message : null} />
      <div className="mt-3 flex flex-wrap items-center gap-2">
        <Button type="submit" variant="primary" loading={save.isPending} disabled={!dirty}>
          保存
        </Button>
        {dirty && !save.isPending && (
          <Button
            onClick={() => {
              setForm(settingsToForm(saved))
              setProblem(null)
            }}
          >
            撤销修改
          </Button>
        )}
      </div>
    </form>
  )
}

function SettingsSkeleton() {
  return (
    <div aria-busy="true" className="flex flex-col gap-3 px-(--panel-x) py-3">
      <span className="sr-only">正在加载拉取计划</span>
      {[0, 1, 2, 3, 4].map((i) => (
        <div key={i} aria-hidden className="flex items-center gap-4">
          <Skeleton className="h-4 w-40" />
          <Skeleton className="h-8 w-32" />
        </div>
      ))}
    </div>
  )
}

/**
 * 计划：定时拉取的开关、默认间隔、每日回补天数和时间、作品列表刷新间隔（旁边是此刻按 5 分钟在刷的账号）。
 * 超出范围时服务端的说明写在对应的框后面。
 */
export function SettingsPanel({ className, accountLabel }: { className?: string; accountLabel: (id: number) => string }) {
  return (
    <Panel className={className}>
      <PanelHeader title="计划" />
      <Suspense fallback={<SettingsSkeleton />}>
        <SettingsFormBody accountLabel={accountLabel} />
      </Suspense>
    </Panel>
  )
}
