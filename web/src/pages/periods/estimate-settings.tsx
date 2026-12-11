import { useSuspenseQuery } from '@tanstack/react-query'
import { Suspense, useId, useRef, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { errorMessage, isApiError } from '@/api/http'
import { estimateSettingsQuery, useUpdateEstimateSettings } from '@/api/queries/estimate'
import { FormError } from '@/components/app/form-field'
import { Panel, PanelHeader } from '@/components/app/panel'
import { useUnsavedGuard } from '@/components/app/use-unsaved-guard'
import { Button } from '@/components/ui/button'
import { UnitInput } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import type { EstimateSettings, EstimateSettingsInput, StatementWindow } from '@/types/estimate'

import { WINDOW_LABEL, formatPpm, parsePercentPpm, ppmToPercentInput } from './estimate-model'

type Mode = 'auto' | 'manual'

type Form = { window: StatementWindow; mode: Mode; percent: string }

const formOf = (s: EstimateSettings): Form => ({
  window: s.window,
  mode: s.eco_rate_ppm === null ? 'auto' : 'manual',
  percent: s.eco_rate_ppm === null ? '' : ppmToPercentInput(s.eco_rate_ppm),
})

const savedRate = (s: EstimateSettings) => (s.eco_rate_ppm === null ? '自动' : formatPpm(s.eco_rate_ppm))

/** 表单和已存的设定不一样的项（PUT 只带它们）；手动的费率填得不对时 ok 为假。 */
function changesOf(form: Form, saved: EstimateSettings): { ok: true; input: EstimateSettingsInput } | { ok: false } {
  const input: EstimateSettingsInput = {}
  if (form.window !== saved.window) input.window = form.window
  if (form.mode === 'auto') {
    if (saved.eco_rate_ppm !== null) input.eco_rate_ppm = null
  } else {
    const ppm = parsePercentPpm(form.percent)
    if (ppm === null) return { ok: false }
    if (ppm !== saved.eco_rate_ppm) input.eco_rate_ppm = ppm
  }
  return { ok: true, input }
}

/** 一行：标签、控件、改过时的已存值或错误。 */
const ROW = 'grid grid-cols-1 items-center gap-x-4 gap-y-1.5 border-b border-line py-2 sm:grid-cols-[10rem_auto_minmax(0,1fr)]'

function SettingsForm() {
  const saved = useSuspenseQuery(estimateSettingsQuery()).data
  const [form, setForm] = useState<Form>(() => formOf(saved))
  const [base, setBase] = useState(saved)
  const [error, setError] = useState<{ field: 'rate' | null; message: string } | null>(null)
  const rateInput = useRef<HTMLInputElement>(null)
  const rateId = useId()

  // 别处改了设定（重新取到了新的）：没在改的表单跟着换成新的
  if (saved !== base) {
    setBase(saved)
    const pending = changesOf(form, base)
    if (pending.ok && Object.keys(pending.input).length === 0) setForm(formOf(saved))
  }

  const save = useUpdateEstimateSettings({
    onError: (e) => {
      const field = isApiError(e) && e.code === 'bad_eco_rate' ? 'rate' : null
      setError({ field, message: errorMessage(e, '保存失败') })
      if (field) rateInput.current?.focus()
    },
  })
  const changes = changesOf(form, saved)
  const dirty = !changes.ok || Object.keys(changes.input).length > 0
  // 改过没保存：跳页、换标签页、刷新先问
  useUnsavedGuard({ dirty })

  const submit = (event: React.FormEvent) => {
    event.preventDefault()
    if (save.isPending) return
    if (!changes.ok) {
      setError({ field: 'rate', message: '0–100 之间，最多 4 位小数' })
      rateInput.current?.focus()
      return
    }
    setError(null)
    save.mutate(changes.input, {
      onSuccess: (next) => {
        setForm(formOf(next))
        toast.success('预估设定已保存')
      },
    })
  }

  const rateError = error?.field === 'rate' ? error.message : null
  const rateChanged = changes.ok ? 'eco_rate_ppm' in changes.input : true

  return (
    <form noValidate onSubmit={submit} aria-busy={save.isPending || undefined} className="flex flex-col px-(--panel-x) pb-3">
      <div className={ROW}>
        <span className="text-sm text-ink">结算单月份对应</span>
        <ToggleGroup
          size="sm"
          aria-label="结算单月份对应"
          value={form.window}
          onValueChange={(window) => setForm((f) => ({ ...f, window }))}
          disabled={save.isPending}
        >
          <ToggleGroupItem value="period">{WINDOW_LABEL.period}</ToggleGroupItem>
          <ToggleGroupItem value="natural">{WINDOW_LABEL.natural}</ToggleGroupItem>
        </ToggleGroup>
        <span className="text-xs text-ink3">{form.window !== saved.window && `已存 ${WINDOW_LABEL[saved.window]}`}</span>
      </div>
      <div className={ROW}>
        <span className="text-sm text-ink">生态费率</span>
        <span className="flex flex-wrap items-center gap-2">
          <ToggleGroup
            size="sm"
            aria-label="生态费率"
            value={form.mode}
            onValueChange={(mode) => {
              setForm((f) => ({ ...f, mode }))
              if (error?.field === 'rate') setError(null)
              if (mode === 'manual') requestAnimationFrame(() => rateInput.current?.focus())
            }}
            disabled={save.isPending}
          >
            <ToggleGroupItem value="auto">自动</ToggleGroupItem>
            <ToggleGroupItem value="manual">手动</ToggleGroupItem>
          </ToggleGroup>
          {form.mode === 'manual' && (
            <>
              <label htmlFor={rateId} className="sr-only">
                手动的生态费率（%）
              </label>
              <UnitInput
                ref={rateInput}
                id={rateId}
                unit="%"
                value={form.percent}
                inputMode="decimal"
                autoComplete="off"
                placeholder="30"
                readOnly={save.isPending}
                aria-invalid={rateError ? true : undefined}
                aria-describedby={rateError ? `${rateId}-error` : undefined}
                onChange={(event) => {
                  setForm((f) => ({ ...f, percent: event.target.value }))
                  if (error?.field === 'rate') setError(null)
                }}
                containerClassName="w-28"
                className="h-[26px] text-right text-sm"
              />
            </>
          )}
        </span>
        <span className="flex flex-wrap gap-x-3 text-xs">
          {rateChanged && !rateError && <span className="text-ink3 tabular-nums">{`已存 ${savedRate(saved)}`}</span>}
          {rateError && (
            <span id={`${rateId}-error`} role="alert" className="text-bad">
              {rateError}
            </span>
          )}
        </span>
      </div>
      <FormError className="mt-3" message={error && error.field === null ? error.message : null} />
      <div className="mt-3 flex flex-wrap items-center gap-2">
        <Button type="submit" variant="primary" loading={save.isPending} disabled={!dirty}>
          保存
        </Button>
        {dirty && !save.isPending && (
          <Button
            onClick={() => {
              setForm(formOf(saved))
              setError(null)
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
      <span className="sr-only">正在加载预估设定</span>
      {[0, 1].map((i) => (
        <div key={i} aria-hidden className="flex items-center gap-4">
          <Skeleton className="h-4 w-32" />
          <Skeleton className="h-7 w-40" />
        </div>
      ))}
    </div>
  )
}

/** 预估设定（income.manage）：结算单的月份对哪段日子、生态费率自动还是手动。保存要先完成身份确认（请求层弹出）。 */
export function EstimateSettingsPanel({ className }: { className?: string }) {
  return (
    <Panel className={className}>
      <PanelHeader title="预估设定" />
      <Suspense fallback={<SettingsSkeleton />}>
        <SettingsForm />
      </Suspense>
    </Panel>
  )
}
