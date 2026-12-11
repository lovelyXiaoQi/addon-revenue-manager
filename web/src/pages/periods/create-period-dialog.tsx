import { useId, useState } from 'react'
import type * as React from 'react'
import { Link, useNavigate } from 'react-router'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage } from '@/api/http'
import { useCreatePeriod } from '@/api/queries/periods'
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
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { dayOf, parseDay } from '@/lib/bjtime'
import type { PeriodSummary } from '@/types/periods'

import { periodPreview, suggestNewPeriod, yearOptions } from './period-model'

const MONTHS = Array.from({ length: 12 }, (_, i) => i + 1)

/** 对话框里的表单。每次打开都重新挂载，默认选中还没建的那个月。 */
function CreatePeriodForm({ periods, onCreated }: { periods: readonly PeriodSummary[]; onCreated: () => void }) {
  const navigate = useNavigate()
  const today = dayOf(liveNowSeconds())
  const [suggested] = useState(() => suggestNewPeriod(periods, today))
  const [ym, setYm] = useState(suggested)
  const [error, setError] = useState<string | null>(null)
  const yearLabel = useId()
  const monthLabel = useId()
  const create = useCreatePeriod({ onError: (e) => setError(errorMessage(e, '新建结算期失败')) })
  useDialogForm({ dirty: formChanged(suggested, ym), busy: create.isPending })

  const preview = periodPreview(ym)
  const end = parseDay(preview.end)
  const existing = periods.find((p) => p.year === ym.year && p.month === ym.month)

  const submit = (event: React.FormEvent) => {
    event.preventDefault()
    if (existing || create.isPending) return
    setError(null)
    create.mutate(ym, {
      onSuccess: (period) => {
        toast.success(`已新建 ${preview.label} 结算期`, { description: `${period.start_day} 至 ${period.end_day}` })
        onCreated()
        navigate(`/periods/${period.id}`)
      },
    })
  }

  const pick = (next: Partial<typeof ym>) => {
    setError(null)
    setYm((current) => ({ ...current, ...next }))
  }

  return (
    <form noValidate onSubmit={submit} className="contents">
      <DialogHeader>
        <DialogTitle>新建结算期</DialogTitle>
      </DialogHeader>
      <DialogBody className="flex flex-col gap-4">
        <div className="grid grid-cols-2 gap-3">
          <div className="flex flex-col gap-1.5">
            <span id={yearLabel} className="text-sm font-medium text-ink">
              年份
            </span>
            <Select<number> value={ym.year} onValueChange={(year) => year !== null && pick({ year })}>
              <SelectTrigger aria-labelledby={yearLabel}>
                <SelectValue>{(value: number) => `${value} 年`}</SelectValue>
              </SelectTrigger>
              <SelectContent>
                {yearOptions(periods, today).map((y) => (
                  <SelectItem key={y} value={y}>
                    {y} 年
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <div className="flex flex-col gap-1.5">
            <span id={monthLabel} className="text-sm font-medium text-ink">
              月份
            </span>
            <Select<number> value={ym.month} onValueChange={(month) => month !== null && pick({ month })}>
              <SelectTrigger aria-labelledby={monthLabel}>
                <SelectValue>{(value: number) => `${value} 月`}</SelectValue>
              </SelectTrigger>
              <SelectContent>
                {MONTHS.map((m) => (
                  <SelectItem key={m} value={m}>
                    {m} 月
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
        </div>

        {/* 按年月即时算出的起止日期和结算日（北京日期） */}
        <dl aria-live="polite" className="grid grid-cols-[max-content_minmax(0,1fr)] gap-x-4 gap-y-1 rounded-md border border-line bg-bg px-3 py-2.5 text-sm tabular-nums">
          <dt className="text-ink3">起止</dt>
          <dd className="text-ink">
            {preview.start} 至 {preview.end}
          </dd>
          <dt className="text-ink3">结算日</dt>
          <dd className="text-ink">
            {end?.month} 月 {preview.settlement_day} 日
          </dd>
        </dl>

        {existing && (
          <p role="alert" className="flex flex-wrap items-center gap-x-2 text-sm text-bad">
            {preview.label} 结算期已存在
            <Link to={`/periods/${existing.id}`} onClick={onCreated} className="text-link">
              打开
            </Link>
          </p>
        )}
        {error && (
          <p role="alert" className="text-sm text-bad">
            {error}
          </p>
        )}
      </DialogBody>
      <DialogFooter>
        <DialogClose render={<Button disabled={create.isPending} />}>取消</DialogClose>
        <Button type="submit" variant="primary" loading={create.isPending} disabled={existing !== undefined}>
          新建
        </Button>
      </DialogFooter>
    </form>
  )
}

type CreatePeriodDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** 已有的结算期：用来提示「已经有了」和推荐月份。 */
  periods: readonly PeriodSummary[]
}

/** 新建结算期（需要 income.manage）。 */
export function CreatePeriodDialog({ open, onOpenChange, periods }: CreatePeriodDialogProps) {
  return (
    <GuardedDialog open={open} onClose={() => onOpenChange(false)}>
      <DialogContent>
        <CreatePeriodForm periods={periods} onCreated={() => onOpenChange(false)} />
      </DialogContent>
    </GuardedDialog>
  )
}
