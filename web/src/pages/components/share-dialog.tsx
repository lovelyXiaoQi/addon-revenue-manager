import { useQuery, useQueryClient } from '@tanstack/react-query'
import { cn } from 'cn'
import { Plus, XIcon } from 'lucide-react'
import { useId, useRef, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage, isApiError } from '@/api/http'
import { useSetComponentShares } from '@/api/queries/components'
import { memberKeys } from '@/api/queries/members'
import { periodsQuery } from '@/api/queries/periods'
import { useAccess } from '@/app/access'
import { DatePicker } from '@/components/app/date-picker'
import { Hint } from '@/components/app/hint'
import { IconAlert, IconCheck } from '@/components/app/icons'
import { GuardedDialog } from '@/components/app/unsaved-guard'
import { formChanged, useDialogForm } from '@/components/app/use-unsaved-guard'
import { Button } from '@/components/ui/button'
import {
  DialogBody,
  DialogClose,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { dayOf, isDay } from '@/lib/bjtime'
import { dayShortcuts } from '@/lib/calendar'
import type { Component, ShareSet } from '@/types/components'

import { componentName } from './component-model'
import {
  MAX_SHARE_NOTE,
  MAX_SHARE_ROWS,
  TOTAL_BPS,
  bpsToPercentText,
  checkShareRows,
  defaultEffectiveDate,
  defaultShareRows,
  describeEntries,
  describePlan,
  effectPlan,
  shareErrorField,
  totalStatus,
  type PlanNote,
  type ShareErrorField,
  type ShareRow,
} from './share-model'
import { useMemberOptions } from './use-member-options'

type ServerError = { field: ShareErrorField; message: string }

/** 服务端的拒绝落到哪里（share-model 的 shareErrorField）：比例不对 → 合计那一行；日期 → 日期下面；说明 → 说明下面；其余写在底部。 */
function serverError(error: unknown): ServerError {
  if (isApiError(error)) {
    const field = shareErrorField(error.code, error.message)
    // 「成员不存在」：手里的成员名单过时了，重新取一次再选
    const hint = error.code === 'bad_ratios' && error.message === '成员不存在' ? '：选的成员已经不在名单里了，请重新选择' : ''
    return { field, message: `${error.message}${hint}` }
  }
  return { field: 'form', message: errorMessage(error, '保存失败') }
}

/** 日期（2026-11-22、2026-11、11-22）在文字里不要从连字符处折行。 */
const DATE_TOKEN = /(\d{4}-\d{2}-\d{2}|\d{4}-\d{2}|\d{2}-\d{2})/

function KeepDates({ text }: { text: string }) {
  return text
    .split(DATE_TOKEN)
    .map((part, i) =>
      i % 2 === 1 ? (
        <span key={`${i}-${part}`} className="whitespace-nowrap">
          {part}
        </span>
      ) : (
        part
      ),
    )
}

/** 提醒框：浅提醒色底，图标 + 文字（不只靠颜色）。 */
function Callout({ note, onFix }: { note: PlanNote; onFix: (date: string) => void }) {
  return (
    <div className="flex gap-2 rounded-md bg-warnbg px-3 py-2 text-sm text-warn">
      <IconAlert className="mt-0.5 size-3.5" />
      <p className="min-w-0">
        <KeepDates text={note.text} />
        {note.fix && (
          <button type="button" onClick={() => onFix(note.fix?.date ?? '')} className="ml-1 font-medium underline underline-offset-3">
            {note.fix.label}
          </button>
        )}
      </p>
    </div>
  )
}

type Save = ReturnType<typeof useSetComponentShares>

type ShareFormProps = {
  component: Component
  history: readonly ShareSet[]
  save: Save
  error: ServerError | null
  onError: (error: ServerError | null) => void
  onDone: () => void
  /** 打开时聚焦的输入框（第一行的比例）。 */
  firstInput: React.RefObject<HTMLInputElement | null>
}

function ShareForm({ component, history, save, error, onError, onDone, firstInput }: ShareFormProps) {
  const can = useAccess()
  const rowSeq = useRef(0)
  const today = dayOf(liveNowSeconds())
  const periodsQueryResult = useQuery({ ...periodsQuery(), enabled: can('periods') })
  const periods = can('periods') ? (periodsQueryResult.data ?? null) : null
  const firstTime = history.length === 0

  const known = [
    ...history.flatMap((s) => s.entries.map((e) => ({ id: e.member_id, name: e.member_name }))),
    ...(component.owner_member_id === null
      ? []
      : [{ id: component.owner_member_id, name: component.owner_member_name ?? `成员 ${component.owner_member_id}` }]),
  ]
  const members = useMemberOptions(known)

  const [initialRows] = useState<ShareRow[]>(() => defaultShareRows(history, component.owner_member_id))
  const [rows, setRows] = useState<ShareRow[]>(initialRows)
  const [date, setDate] = useState(() => defaultEffectiveDate({ today, history, periods }))
  const [dateTouched, setDateTouched] = useState(false)
  // 结算期列表在对话框打开后才到：日期还没动过就按它重新给默认值
  const [periodsSeen, setPeriodsSeen] = useState(periods !== null)
  if (!periodsSeen && periods !== null) {
    setPeriodsSeen(true)
    if (!dateTouched) setDate(defaultEffectiveDate({ today, history, periods }))
  }
  const [note, setNote] = useState('')
  const [touched, setTouched] = useState<ReadonlySet<string>>(new Set())
  const [submitted, setSubmitted] = useState(false)
  useDialogForm({ dirty: dateTouched || note !== '' || formChanged(initialRows, rows), busy: save.isPending })

  const ids = { date: useId(), plan: useId(), note: useId(), noteCount: useId(), total: useId(), rowsLegend: useId() }
  const dateInput = useRef<HTMLButtonElement>(null)
  const noteInput = useRef<HTMLInputElement>(null)
  const rowsBox = useRef<HTMLFieldSetElement>(null)

  const check = checkShareRows(rows)
  const status = totalStatus(check)
  const dateOk = isDay(date)
  const plan = dateOk ? effectPlan(date, history) : null
  const planNotes = plan ? describePlan(plan, { today, periods, firstTime }) : []
  const noteLength = [...note.trim()].length
  const noteOver = noteLength - MAX_SHARE_NOTE
  const ready = check.ok && dateOk && noteOver <= 0

  const nameOf = (id: number) => members.options.find((m) => m.id === id)?.name ?? `成员 ${id}`
  const used = new Set(rows.map((r) => r.memberId).filter((id): id is number => id !== null))
  const available = members.options.filter((m) => m.active && !used.has(m.id))

  const clearServer = (field: ServerError['field']) => {
    if (error?.field === field || error?.field === 'form') onError(null)
  }
  const updateRow = (key: string, patch: Partial<ShareRow>) => {
    setRows((current) => current.map((r) => (r.key === key ? { ...r, ...patch } : r)))
    clearServer('rows')
  }
  const touch = (key: string) => setTouched((current) => new Set(current).add(key))

  const addRow = () => {
    // 新的一行先填上还差的比例：合计正好补到 100%
    const rest = TOTAL_BPS - check.total
    rowSeq.current += 1
    const key = `new-${rowSeq.current}`
    setRows((current) => [...current, { key, memberId: null, percent: check.incomplete === 0 && rest > 0 ? bpsToPercentText(rest) : '' }])
    clearServer('rows')
    requestAnimationFrame(() => {
      rowsBox.current?.querySelector<HTMLElement>(`[data-row="${key}"] [data-slot="select-trigger"]`)?.focus()
    })
  }
  const removeRow = (key: string, index: number) => {
    setRows((current) => current.filter((r) => r.key !== key))
    clearServer('rows')
    // 焦点放到下一行（没有就上一行）的比例上，不丢在页面开头
    requestAnimationFrame(() => {
      const inputs = rowsBox.current?.querySelectorAll<HTMLInputElement>('input[data-percent]')
      inputs?.[Math.min(index, (inputs?.length ?? 1) - 1)]?.focus()
    })
  }

  /** 提交不了时把焦点放到第一个要改的地方。 */
  const focusProblem = () => {
    const firstBad = check.rows.findIndex((r) => r.memberError !== null || r.percentError !== null)
    if (firstBad >= 0) {
      const row = rowsBox.current?.querySelectorAll<HTMLElement>('[data-row]')[firstBad]
      const target = check.rows[firstBad]?.memberError
        ? row?.querySelector<HTMLElement>('[data-slot="select-trigger"]')
        : row?.querySelector<HTMLElement>('input[data-percent]')
      target?.focus()
    } else if (!check.ok) {
      const inputs = rowsBox.current?.querySelectorAll<HTMLInputElement>('input[data-percent]')
      inputs?.[inputs.length - 1]?.focus()
    } else if (!dateOk) dateInput.current?.focus()
    else noteInput.current?.focus()
  }

  const submit = (event: React.FormEvent) => {
    event.preventDefault()
    if (save.isPending) return
    setSubmitted(true)
    if (!ready || !plan) {
      focusProblem()
      return
    }
    onError(null)
    const replaced = plan.replaces !== null
    save.mutate(
      { effective_from: date, note: note.trim(), entries: check.entries },
      {
        onSuccess: (set) => {
          toast.success(`已保存${componentName(component)}的分成比例`, {
            description: `${plan.first.label} 起 · ${describeEntries(set.entries)}${replaced ? ' · 已覆盖同日的一套' : ''}`,
          })
          onDone()
        },
      },
    )
  }

  return (
    <form noValidate onSubmit={submit} className="contents">
      <DialogHeader>
        <DialogTitle>调整「{componentName(component)}」的分成比例</DialogTitle>
      </DialogHeader>
      <DialogBody className="flex flex-col gap-5">
        <fieldset ref={rowsBox} className="flex min-w-0 flex-col gap-2" aria-describedby={ids.total}>
          <legend id={ids.rowsLegend} className="mb-2 text-sm font-medium text-ink">
            成员与比例
          </legend>
          {rows.map((row, index) => {
            const result = check.rows[index]
            const show = submitted || touched.has(row.key)
            // 重复的成员马上提示；没选、没填的等离开这一行或提交时再说
            const memberError = result?.memberError && (show || row.memberId !== null) ? result.memberError : null
            const percentError = show && result?.percentError ? result.percentError : null
            const rowName = row.memberId === null ? `第 ${index + 1} 行` : nameOf(row.memberId)
            const errorId = `${ids.rowsLegend}-err-${row.key}`
            const options = members.options.filter((m) => m.id === row.memberId || (m.active && !used.has(m.id)))
            return (
              <div key={row.key} data-row={row.key} className="flex flex-col gap-1">
                <div className="flex items-center gap-2">
                  <Select<number>
                    value={row.memberId}
                    onValueChange={(next) => {
                      if (next !== null) updateRow(row.key, { memberId: next })
                    }}
                  >
                    <SelectTrigger
                      aria-label={`第 ${index + 1} 行的成员`}
                      aria-invalid={memberError ? true : undefined}
                      aria-describedby={memberError ? errorId : undefined}
                      onBlur={() => touch(row.key)}
                      className="min-w-0 flex-1"
                    >
                      <SelectValue>
                        {(value: number | null) =>
                          value === null ? <span className="text-ink3">选择成员</span> : nameOf(value)
                        }
                      </SelectValue>
                    </SelectTrigger>
                    <SelectContent>
                      {options.length === 0 ? (
                        <p className="px-2 py-1.5 text-sm text-ink3">没有别的成员可选了</p>
                      ) : (
                        options.map((m) => (
                          <SelectItem key={m.id} value={m.id}>
                            {m.active ? m.name : `${m.name}（已停用）`}
                          </SelectItem>
                        ))
                      )}
                    </SelectContent>
                  </Select>
                  <div className="relative w-28 shrink-0">
                    <Input
                      ref={index === 0 ? firstInput : undefined}
                      data-percent
                      value={row.percent}
                      inputMode="decimal"
                      autoComplete="off"
                      spellCheck={false}
                      placeholder="0"
                      readOnly={save.isPending}
                      aria-label={`${rowName}的比例（百分比）`}
                      aria-invalid={percentError ? true : undefined}
                      aria-describedby={percentError ? errorId : undefined}
                      onChange={(event) => updateRow(row.key, { percent: event.target.value })}
                      onBlur={() => touch(row.key)}
                      className="pr-7 text-right tabular-nums"
                    />
                    <span aria-hidden className="pointer-events-none absolute inset-y-0 right-2.5 flex items-center text-sm text-ink3">
                      %
                    </span>
                  </div>
                  <Button
                    variant="ghost"
                    size="icon"
                    aria-label={`去掉${rowName}`}
                    disabled={rows.length === 1 || save.isPending}
                    onClick={() => removeRow(row.key, index)}
                  >
                    <XIcon aria-hidden />
                  </Button>
                </div>
                {(memberError || percentError) && (
                  <p id={errorId} className="text-xs text-bad">
                    {[memberError, percentError].filter(Boolean).join('；')}
                  </p>
                )}
              </div>
            )
          })}
          <div className="mt-1 flex flex-wrap items-center justify-between gap-x-3 gap-y-2">
            <Button
              variant="ghost"
              size="sm"
              className="-ml-2.5"
              onClick={addRow}
              disabled={available.length === 0 || rows.length >= MAX_SHARE_ROWS || save.isPending}
            >
              <Plus aria-hidden />
              加一位成员
            </Button>
            <p
              id={ids.total}
              aria-live="polite"
              className={cn('flex items-center gap-1.5 text-sm font-medium tabular-nums', status.ok ? 'text-ok' : 'text-warn')}
            >
              {status.ok ? <IconCheck className="size-3.5" /> : <IconAlert className="size-3.5" />}
              {status.text}
            </p>
          </div>
          {error?.field === 'rows' && (
            <p role="alert" className="text-sm text-bad">
              {error.message}
            </p>
          )}
          {!members.complete && !members.loading && (
            <p className="flex items-center gap-1.5 text-xs text-ink3">
              仅可选已有成员
              <Hint label="为什么只能选已有成员">看不到完整的成员名单</Hint>
            </p>
          )}
        </fieldset>

        <div className="flex flex-col gap-1.5">
          <Label htmlFor={ids.date}>生效日期</Label>
          <DatePicker
            buttonRef={dateInput}
            aria={{
              id: ids.date,
              'aria-invalid': (submitted && !dateOk) || error?.field === 'date' ? true : undefined,
              'aria-describedby': ids.plan,
            }}
            value={date}
            today={today}
            shortcuts={dayShortcuts(today, ['today', 'periodStart', 'nextPeriodStart'], {}, periods)}
            label="生效日期"
            disabled={save.isPending}
            className="w-44 justify-start"
            onChange={(next) => {
              setDate(next)
              setDateTouched(true)
              clearServer('date')
            }}
          />
          <div id={ids.plan} aria-live="polite" className="flex flex-col gap-1.5">
            {!dateOk && <p className="text-xs text-bad">请选择生效日期</p>}
            {error?.field === 'date' && (
              <p role="alert" className="text-xs text-bad">
                {error.message}
              </p>
            )}
            {planNotes.map((n, i) =>
              n.tone === 'warn' ? (
                <Callout
                  key={n.text}
                  note={n}
                  onFix={(day) => {
                    setDate(day)
                    setDateTouched(true)
                  }}
                />
              ) : (
                // 第一句（从哪一期开始用）是要点，用正文色；补充说明用次要色
                <p key={n.text} className={cn('text-sm', i === 0 ? 'text-ink' : 'text-ink2')}>
                  <KeepDates text={n.text} />
                </p>
              ),
            )}
          </div>
        </div>

        <div className="flex flex-col gap-1.5">
          <Label htmlFor={ids.note}>
            备注<span className="font-normal text-ink3">（可选）</span>
          </Label>
          <Input
            id={ids.note}
            ref={noteInput}
            value={note}
            readOnly={save.isPending}
            onChange={(event) => {
              setNote(event.target.value)
              clearServer('note')
            }}
            aria-invalid={noteOver > 0 || error?.field === 'note' ? true : undefined}
            aria-describedby={ids.noteCount}
          />
          <p id={ids.noteCount} className={cn('text-xs tabular-nums', noteOver > 0 || error?.field === 'note' ? 'text-bad' : 'text-ink3')}>
            {error?.field === 'note' ? `${error.message} ` : noteOver > 0 ? `超出 ${noteOver} 字 ` : ''}
            {noteLength} / {MAX_SHARE_NOTE}
          </p>
        </div>

        {error?.field === 'form' && (
          <p role="alert" className="text-sm text-bad">
            {error.message}
          </p>
        )}
      </DialogBody>
      <DialogFooter>
        <DialogClose render={<Button disabled={save.isPending} />}>取消</DialogClose>
        <Button
          type="submit"
          variant="primary"
          loading={save.isPending}
          disabled={!ready}
          focusableWhenDisabled
          aria-describedby={!check.ok ? ids.total : undefined}
        >
          保存这套比例
        </Button>
      </DialogFooter>
    </form>
  )
}

type ShareDialogProps = {
  component: Component
  history: readonly ShareSet[]
  open: boolean
  onOpenChange: (open: boolean) => void
}

/**
 * 「调整比例」：每位成员一行（选成员、填百分比），可以加人、去掉人；合计必须正好 100%，不是时说清差多少、不能提交。
 * 百分比按字符串解析成万分比的整数（share-model.parsePercent），不经过浮点。
 * 生效日期下面实时说明这套比例从哪一期开始用、落在一期中间时整期都按它、会不会覆盖同一天的那套。
 * 保存失败时对话框不关，输入的内容都留着，错误写在对应的地方。
 */
export function ShareDialog({ component, history, open, onOpenChange }: ShareDialogProps) {
  const [error, setError] = useState<ServerError | null>(null)
  const client = useQueryClient()
  const save = useSetComponentShares(component.id, {
    onError: (e) => {
      setError(serverError(e))
      if (isApiError(e) && e.code === 'bad_ratios' && e.message === '成员不存在') {
        void client.invalidateQueries({ queryKey: memberKeys.list() })
      }
    },
  })
  const firstInput = useRef<HTMLInputElement>(null)
  return (
    <GuardedDialog
      open={open}
      onClose={() => {
        setError(null)
        onOpenChange(false)
      }}
    >
      <DialogContent className="max-w-xl" initialFocus={firstInput}>
        <ShareForm
          component={component}
          history={history}
          save={save}
          error={error}
          onError={setError}
          onDone={() => onOpenChange(false)}
          firstInput={firstInput}
        />
      </DialogContent>
    </GuardedDialog>
  )
}
