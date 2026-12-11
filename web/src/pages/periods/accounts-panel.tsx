import { cn } from 'cn'
import { ChevronRight, PencilLine } from 'lucide-react'
import { Fragment, useEffect, useId, useRef, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage } from '@/api/http'
import { useSetBankAmount, useSetBankFromStatement } from '@/api/queries/periods'
import { useAccess } from '@/app/access'
import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { StateLine } from '@/components/app/empty-state'
import { Hint } from '@/components/app/hint'
import { Num } from '@/components/app/num'
import { Panel, PanelHeader } from '@/components/app/panel'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort, type TableSort } from '@/components/app/use-table-sort'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Popover, PopoverContent, PopoverTitle, PopoverTrigger } from '@/components/ui/popover'
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableFooter,
  TableHeader,
  TableRow,
  TableRowHeader,
} from '@/components/ui/table'
import { dayOf } from '@/lib/bjtime'
import { PLACEHOLDER, fenToYuanInput, formatDiamonds, formatFen, formatMonthDay, formatYuan } from '@/lib/format'
import { periodName } from '@/lib/period'
import type { PeriodStatement } from '@/types/estimate'
import type { AccountRow, PeriodDetail } from '@/types/periods'

import { Callout } from './callout'
import {
  GROUP_LABEL,
  WHOLE_PERIOD_EFFECT,
  canRevertToStatement,
  frozenDeductions,
  groupOf,
  showsDeductionColumns,
  statementAmount,
  statementTag,
  valueText,
} from './deduction-model'
import { statementStatus } from './estimate-model'
import {
  BANK_CLEAR_EFFECT,
  BANK_STATE_TAG,
  bankEditEffect,
  bankState,
  componentName,
  driftTag,
  parseBankInput,
  platformLabel,
  redistributePreview,
  rowLabel,
  type BankState,
} from './period-model'
import { accountColumns, accountSortValue, accountTie, type AccountSortKey } from './period-sort'

/*
 * 稿 B「各账号到账」。版面按面板自己的宽度变（容器查询），不看窗口：
 * - 够宽（≥ 46rem）是表格；再宽一些（≥ 52rem）登录邮箱跟在账号名后面，窄了只留给读屏和鼠标提示；
 * - 窄屏（390 宽的手机）每个「账号 × 平台」一块，输入框不用横着滚动去找。
 *
 * 录入、修改、清除到账（PUT …/accounts/{account_id}/{platform}）：
 * - 还没算过的：录多少就是多少；
 * - 已经算过的改成另一个金额：服务端在计算时定格的钻石和比例上按新金额重新分配，这一行一直是「已计算」，
 *   不换用现在的流水和比例（那是「重新计算」的事）。改之前把新的分法算给人看（redistributePreview，与服务端一分不差）；
 * - 清除才会作废算好的分成：要先确认；
 * - 录到账要先完成身份确认：请求层在上面弹出身份确认，确认后原样重发。这期间行内的输入框、改到账的浮层都留着（浮层在请求
 *   结束之前不让关），取消后不写错误，输入的内容还在。
 */

/** 结算期还没结束时，各行不催录入，也不给输入框（网易在结算日之后才打款）。 */
type RowState = BankState | 'open'

const OPEN_TAG = { tone: 'neutral', label: '未结束' } as const

function rowTag(state: RowState) {
  return state === 'open' ? OPEN_TAG : BANK_STATE_TAG[state]
}

/** 还没算出来的金额格（稿 B 的「待算」）。 */
function Pending() {
  return <span className="text-ink3">待算</span>
}

/**
 * 到账那一格下面：和网易结算单的对照（不一致、同月多张、用不了、未出单的徽标），只有一张时是「结算单 到账数 · 状态」（一致的不写数），
 * 能改回结算单的给一个动作。同月多张时每张一行「结算单 税前 · 税 · 状态」。
 */
function StatementNote({ row, action }: { row: AccountRow; action?: React.ReactNode }) {
  const tag = statementTag(row)
  const single = row.statements.length === 1 ? row.statements[0] : null
  const amount = statementAmount(row.statement_check)
  // 一致的只在鼠标提示里写结算单的状态；不一致、用不了的写出结算单的数（用不了的写税前）
  const showAmount = single && row.statement_check.state !== 'match'
  if (!tag && !showAmount && row.statements.length <= 1 && !action) return null
  const status = single ? `网易结算单 · ${statementStatus(single.status).label}` : undefined
  return (
    <span className="flex flex-col items-end gap-1">
      {(tag || showAmount || action) && (
        <span title={status} className="flex flex-wrap items-center justify-end gap-x-1.5 gap-y-0.5 text-xs text-ink3 tabular-nums">
          {tag && <StatusTag tone={tag.tone}>{tag.label}</StatusTag>}
          {showAmount && single && (
            <span className="whitespace-nowrap">{amount === null ? `税前 ${formatYuan(single.income_fen)}` : `结算单 ${formatYuan(amount)}`}</span>
          )}
          {action}
        </span>
      )}
      {row.statements.length > 1 && <MultiStatements statements={row.statements} />}
    </span>
  )
}

/** 同月多张：每张一行「结算单 税前 · 税 · 状态」。 */
function MultiStatements({ statements }: { statements: readonly PeriodStatement[] }) {
  return (
    <>
      {statements.map((s) => {
        const status = statementStatus(s.status)
        return (
          <span key={s.id} className="flex max-w-60 flex-wrap items-center justify-end gap-x-1.5 gap-y-0.5 text-xs whitespace-normal text-ink3 tabular-nums">
            <span className="whitespace-nowrap">{`结算单 ${formatYuan(s.income_fen)}`}</span>
            {s.tax_fen > 0 && <span className="whitespace-nowrap">{`税 ${formatYuan(s.tax_fen)}`}</span>}
            <StatusTag tone={status.tone}>{status.label}</StatusTag>
          </span>
        )
      })}
    </>
  )
}

/** 改到账的浮层里参照的：网易结算单的税前、税、状态，每张一行。 */
function StatementLines({ statements }: { statements: readonly PeriodStatement[] }) {
  return (
    <ul aria-label="网易结算单" className="flex flex-col gap-1">
      {statements.map((s) => {
        const status = statementStatus(s.status)
        return (
          <li key={s.id} className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-ink2 tabular-nums">
            <span className="text-ink3">网易结算单</span>
            <span>{`税前 ${formatYuan(s.income_fen)}`}</span>
            {s.tax_fen > 0 && <span>{`税 ${formatYuan(s.tax_fen)}`}</span>}
            <StatusTag tone={status.tone}>{status.label}</StatusTag>
          </li>
        )
      })}
    </ul>
  )
}

/** 状态一格：录入、计算的状态，加上流水没拉全（缺几天）、没裁决的争议、争议的关联日、算过之后流水变了（实时比定格多 / 少几钻）的提醒。 */
function RowTags({
  row,
  state,
  drift: sharesDrift,
  stack = false,
}: {
  row: AccountRow
  state: RowState
  drift?: React.ReactNode
  /** 表格里纵向排（一格一列徽标，列宽取最宽的那个）；窄屏列表里横着排、放不下折行。 */
  stack?: boolean
}) {
  const tag = rowTag(state)
  const missing = row.coverage?.incomplete ? row.coverage.missing_days : 0
  const disputed = row.coverage?.disputed_days ?? 0
  const linked = row.coverage?.linked_days ?? 0
  const drift = driftTag(row)
  return (
    <span className={stack ? 'inline-flex flex-col items-start gap-1 py-1' : 'inline-flex flex-wrap items-center gap-1'}>
      <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
      {missing > 0 && <StatusTag tone="warn">{`缺 ${missing} 天`}</StatusTag>}
      {disputed > 0 && <StatusTag tone="warn">{`争议 ${disputed} 天`}</StatusTag>}
      {linked > 0 && <StatusTag tone="warn">{`关联 ${linked} 天`}</StatusTag>}
      {drift && <StatusTag tone="warn">{drift}</StatusTag>}
      {sharesDrift}
    </span>
  )
}

/** 算过之后分成设置变了：点开是哪几个组件，旁边就是重新计算。 */
function SharesDriftTag({ row, names, onCalculate }: { row: AccountRow; names: ReadonlyMap<number, string>; onCalculate: (() => void) | null }) {
  const drift = row.shares_drift
  if (!drift) return null
  return (
    <Popover>
      <PopoverTrigger render={<button type="button" aria-label={`${rowLabel(row)} 分成已变的组件`} className="rounded-sm" />}>
        <StatusTag tone="warn">分成已变</StatusTag>
      </PopoverTrigger>
      <PopoverContent align="end" className="flex w-64 flex-col gap-2 p-3">
        <PopoverTitle>{`分成已变 · ${drift.components} 个组件`}</PopoverTitle>
        <ul className="flex flex-col gap-0.5 text-sm text-ink2">
          {drift.component_ids.map((id) => (
            <li key={id}>{names.get(id) || `组件 #${id}`}</li>
          ))}
        </ul>
        {onCalculate && (
          <Button size="sm" variant="primary" className="self-end" onClick={onCalculate}>
            重新计算
          </Button>
        )}
      </PopoverContent>
    </Popover>
  )
}

/** 改回结算单的数：先确认（定格了扣除的期写明整期需重新计算），身份确认照常。 */
function RevertToStatement({ periodId, row, label, wholePeriod }: { periodId: number; row: AccountRow; label: string; wholePeriod: boolean }) {
  const [open, setOpen] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const revert = useSetBankFromStatement(periodId, { onError: (e) => setError(errorMessage(e, '改回失败')) })
  const amount = row.statement_check.amount_fen
  const effect = wholePeriod ? `${WHOLE_PERIOD_EFFECT}。` : row.calculated ? '按定格的流水和比例重新分配。' : ''
  return (
    <>
      <Button size="xs" variant="link" className="text-xs" onClick={() => setOpen(true)}>
        改回结算单
      </Button>
      <ConfirmDialog
        open={open}
        title={`「${label}」改回结算单的数`}
        consequence={`到账 ${formatFen(row.bank_amount_fen ?? 0)} → ${formatFen(amount ?? 0)}。${effect}`}
        confirmLabel="改回结算单"
        pending={revert.isPending}
        error={error}
        onCancel={() => {
          setOpen(false)
          setError(null)
        }}
        onConfirm={() =>
          revert.mutate(
            { account_id: row.account_id, platform: row.platform },
            {
              onSuccess: () => {
                toast.success(`已改回结算单 ${label} 到账 ${formatFen(amount ?? 0)}`, { description: wholePeriod ? WHOLE_PERIOD_EFFECT : undefined })
                setOpen(false)
              },
            },
          )
        }
      />
    </>
  )
}

/** 展开的一行：这一行各项扣了多少（预览的灰字带「预览」）。 */
function DeductionLines({ row }: { row: AccountRow }) {
  return (
    <span className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs tabular-nums">
      {row.deductions_preview && <Badge>预览</Badge>}
      {row.deductions.map((d) => (
        <span key={`${d.stage}-${d.name}`} className="inline-flex items-center gap-1.5 whitespace-nowrap">
          <span className="text-ink3">{GROUP_LABEL[groupOf(d)]}</span>
          <span className="text-ink">{d.name}</span>
          <span className="text-ink3">{valueText(d)}</span>
          <span className={row.deductions_preview ? 'text-ink3' : 'text-ink'}>{formatYuan(-d.amount_fen)}</span>
        </span>
      ))}
    </span>
  )
}

type BankFormProps = {
  periodId: number
  row: AccountRow
  /** 「账号 3 · PE」：输入框的标签、提示里都用它。 */
  label: string
  /** inline：表格里一行（稿 B 账号 3 那样）；stacked：弹出框里，标签在上、按钮在下。 */
  layout?: 'inline' | 'stacked'
  /** 除了这一项，还有几项没录入（成功提示里告诉用户下一步）。 */
  othersMissing: number
  /** 修改已有金额时才有：取消（Esc 也是）。 */
  onCancel?: () => void
  /** 保存成功、页面上的数字已经换成新的之后。 */
  onSaved?: () => void
  /** 请求开始、结束（含等身份确认的那段时间）：浮层在这期间不让关。 */
  onBusy?: (busy: boolean) => void
  /** 这一期定格了扣除：改任何一行，整期需重新计算（不在定格的数据上重新分配）。 */
  wholePeriod?: boolean
}

/** 保存成功后的提示（事实）：改了算过的写新的分法；还有没录的写还差几项。 */
function savedHint(row: AccountRow, fen: number, othersMissing: number): string | undefined {
  if (row.calculated) {
    const preview = redistributePreview(row, fen)
    return `可分配 ${formatFen(preview.distributable)} · 公账 ${formatFen(preview.company)}`
  }
  if (othersMissing > 0) return `还有 ${othersMissing} 项待录入`
  return undefined
}

function PreviewLine({ name, before, after }: { name: string; before: number | null; after: number }) {
  return (
    <tr>
      <th scope="row" className="py-0.5 pr-3 text-left font-normal text-ink3">
        {name}
      </th>
      <td className="py-0.5 text-right text-ink2">
        <Num value={before} kind="fen" />
      </td>
      <td className="py-0.5 pl-3 text-right font-medium text-ink">
        <Num value={after} kind="fen" />
      </td>
    </tr>
  )
}

/** 改一个已经算过的金额：到账、可分配、公账的原值和新值对照（与服务端一分不差），加上第 6 节的那一句后果。 */
function RedistributePreview({ row, label, value }: { row: AccountRow; label: string; value: string }) {
  const parsed = parseBankInput(value)
  if (!parsed.ok || parsed.fen === row.bank_amount_fen) return null
  const next = redistributePreview(row, parsed.fen)
  return (
    <div className="flex flex-col gap-1.5">
      <table className="w-full text-xs tabular-nums">
        <caption className="sr-only">改前改后的分法（元）</caption>
        <thead>
          <tr className="text-ink3">
            <th scope="col" className="pb-0.5 text-left font-normal">
              元
            </th>
            <th scope="col" className="pb-0.5 text-right font-normal">
              原值
            </th>
            <th scope="col" className="pb-0.5 pl-3 text-right font-normal">
              新值
            </th>
          </tr>
        </thead>
        <tbody>
          <PreviewLine name="到账" before={row.bank_amount_fen} after={parsed.fen} />
          <PreviewLine name="可分配" before={row.distributable_fen} after={next.distributable} />
          <PreviewLine name="公账" before={row.company_fen} after={next.company} />
        </tbody>
      </table>
      <p className="text-xs text-ink2">{bankEditEffect(label, parsed.fen)}</p>
    </div>
  )
}

/**
 * 录入到账金额：元为单位输入，解析成整数分再提交（parseBankInput，不经过浮点）。
 * 回车保存；格式不对或保存失败时输入框标红、写出原因，输入的内容保留，焦点回到输入框。金额没变时不发请求。
 */
function BankForm({ periodId, row, label, layout = 'inline', othersMissing, onCancel, onSaved, onBusy, wholePeriod = false }: BankFormProps) {
  const [value, setValue] = useState(row.bank_amount_fen === null ? '' : fenToYuanInput(row.bank_amount_fen))
  const [error, setError] = useState<string | null>(null)
  const input = useRef<HTMLInputElement>(null)
  const inputId = useId()
  const errorId = useId()
  const save = useSetBankAmount(periodId, {
    onError: (e) => {
      setError(errorMessage(e, '保存失败'))
      input.current?.focus()
    },
  })
  const stacked = layout === 'stacked'
  const current = parseBankInput(value)
  // 改一个已经算过的金额：按钮写明会重新分配（第 6 节）
  const redistributing = row.calculated && !wholePeriod && current.ok && current.fen !== row.bank_amount_fen

  const submit = (event: React.FormEvent) => {
    event.preventDefault()
    if (save.isPending) return
    const parsed = parseBankInput(value)
    if (!parsed.ok) {
      setError(parsed.error)
      input.current?.focus()
      return
    }
    setError(null)
    if (parsed.fen === row.bank_amount_fen) {
      toast.info(`${label} 到账未变`)
      onSaved?.()
      return
    }
    onBusy?.(true)
    save.mutate(
      { account_id: row.account_id, platform: row.platform, bank_amount_fen: parsed.fen },
      {
        onSuccess: () => {
          const title = row.calculated && !wholePeriod ? `已重新分配 ${label}` : `已录入 ${label}`
          toast.success(`${title} 到账 ${formatFen(parsed.fen)}`, { description: wholePeriod ? WHOLE_PERIOD_EFFECT : savedHint(row, parsed.fen, othersMissing) })
          onSaved?.()
        },
        onSettled: () => onBusy?.(false),
      },
    )
  }

  const field = (
    <Input
      id={inputId}
      ref={input}
      value={value}
      onChange={(event) => {
        setValue(event.target.value)
        if (error) setError(null)
      }}
      onKeyDown={(event) => {
        if (event.key === 'Escape' && onCancel && !save.isPending) {
          event.preventDefault()
          onCancel()
        }
      }}
      inputMode="decimal"
      autoComplete="off"
      spellCheck={false}
      placeholder="0.00"
      readOnly={save.isPending}
      aria-invalid={error ? true : undefined}
      aria-describedby={error ? errorId : undefined}
      className={cn('text-right tabular-nums', stacked ? 'w-full' : 'h-[30px] w-20 px-2 text-sm')}
    />
  )
  const message = error && (
    <span id={errorId} role="alert" className={cn('text-xs whitespace-normal text-bad', !stacked && 'max-w-56 text-right')}>
      {error}
    </span>
  )

  if (stacked) {
    return (
      <form noValidate onSubmit={submit} className="flex flex-col gap-2">
        <label htmlFor={inputId} className="text-sm text-ink2">
          到账（元）
        </label>
        {row.statements.length > 0 && <StatementLines statements={row.statements} />}
        {field}
        {message}
        {row.calculated && !wholePeriod && <RedistributePreview row={row} label={label} value={value} />}
        {wholePeriod && <p className="text-xs text-ink2">{`${WHOLE_PERIOD_EFFECT}。`}</p>}
        <span className="flex justify-end gap-2">
          {onCancel && (
            <Button type="button" size="sm" onClick={onCancel} disabled={save.isPending}>
              取消
            </Button>
          )}
          <Button type="submit" variant="primary" size="sm" loading={save.isPending}>
            {redistributing ? '保存并重新分配' : '保存'}
          </Button>
        </span>
      </form>
    )
  }
  return (
    <form noValidate onSubmit={submit} className="inline-flex flex-col items-end gap-1 align-middle">
      <span className="inline-flex items-center gap-1.5">
        <label htmlFor={inputId} className="sr-only">
          {label} 到账金额（元）
        </label>
        {field}
        <Button type="submit" variant="primary" loading={save.isPending} className="h-[30px] px-3 text-sm">
          保存
        </Button>
      </span>
      {message}
    </form>
  )
}

/** 清除到账：先写后果（算过的会作废这一行的分成，第 6 节），确认了才发。 */
type ClearBankProps = {
  periodId: number
  row: AccountRow
  label: string
  onCancel: () => void
  onDone: () => void
  onBusy: (busy: boolean) => void
  wholePeriod: boolean
}

function ClearBank({ periodId, row, label, onCancel, onDone, onBusy, wholePeriod }: ClearBankProps) {
  const [error, setError] = useState<string | null>(null)
  const clear = useSetBankAmount(periodId, { onError: (e) => setError(errorMessage(e, '清除失败')) })
  const calculated = row.calculated
  return (
    <div className="flex flex-col gap-2">
      {wholePeriod ? (
        <Callout>{`将清除这一行的到账。${WHOLE_PERIOD_EFFECT}。`}</Callout>
      ) : calculated ? (
        <Callout>{BANK_CLEAR_EFFECT}</Callout>
      ) : (
        <p className="text-sm text-ink2">这一行将回到待录入。</p>
      )}
      {error && (
        <p role="alert" className="text-xs text-bad">
          {error}
        </p>
      )}
      <span className="flex justify-end gap-2">
        <Button size="sm" onClick={onCancel} disabled={clear.isPending}>
          返回
        </Button>
        <Button
          size="sm"
          variant="danger"
          loading={clear.isPending}
          onClick={() => {
            onBusy(true)
            clear.mutate(
              { account_id: row.account_id, platform: row.platform, bank_amount_fen: null },
              {
                onSuccess: () => {
                  toast.success(calculated ? `已清除 ${label} 到账，本行分成已作废` : `已清除 ${label} 到账`)
                  onDone()
                },
                onSettled: () => onBusy(false),
              },
            )
          }}
        >
          {calculated ? '清除并作废分成' : '清除到账'}
        </Button>
      </span>
    </div>
  )
}

type EditBankProps = { periodId: number; row: AccountRow; label: string; othersMissing: number; wholePeriod: boolean }

/**
 * 改一笔已经录入的金额：铅笔按钮弹出小窗，表格不会因为输入框变宽。算过的输入时就把到账、可分配、公账的原值和新值
 * 对照给人看，并写明按定格的流水和比例重新分配（和重新计算不同）；最下面是「清除到账」，点了先确认。
 */
function EditBank({ periodId, row, label, othersMissing, wholePeriod }: EditBankProps) {
  const [open, setOpen] = useState(false)
  const [clearing, setClearing] = useState(false)
  // 请求还没结束（可能正等着身份确认，弹窗盖在浮层上面）：点到外面、Esc 都不关，输入的内容留着
  const [busy, setBusy] = useState(false)
  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        if (!next && busy) return
        setOpen(next)
        if (!next) setClearing(false)
      }}
    >
      <PopoverTrigger
        render={<Button variant="ghost" size="icon-sm" aria-label={editLabel(label)} className="size-6 text-ink3" />}
      >
        <PencilLine aria-hidden className="size-3.5" />
      </PopoverTrigger>
      <PopoverContent align="end" className="flex w-80 flex-col gap-2 p-3.5">
        <PopoverTitle>{clearing ? `清除「${label}」的到账` : `修改「${label}」的到账`}</PopoverTitle>
        {clearing ? (
          <ClearBank
            periodId={periodId}
            row={row}
            label={label}
            onCancel={() => setClearing(false)}
            onDone={() => {
              setClearing(false)
              setOpen(false)
            }}
            onBusy={setBusy}
            wholePeriod={wholePeriod}
          />
        ) : (
          <>
            <BankForm
              periodId={periodId}
              row={row}
              label={label}
              layout="stacked"
              othersMissing={othersMissing}
              onCancel={() => setOpen(false)}
              onSaved={() => setOpen(false)}
              onBusy={setBusy}
              wholePeriod={wholePeriod}
            />
            <button type="button" onClick={() => setClearing(true)} className="w-fit text-xs text-bad underline underline-offset-3 hover:no-underline">
              清除到账…
            </button>
          </>
        )}
      </PopoverContent>
    </Popover>
  )
}

type CellProps = {
  periodId: number
  row: AccountRow
  state: RowState
  label: string
  manage: boolean
  /** 整张表还有几项没录入（提示下一步用）。 */
  missing: number
  /** 行内录入保存成功后（输入框随之消失，由面板把焦点放到这一行的铅笔按钮上）。 */
  onEntered: (label: string) => void
  wholePeriod: boolean
}

const editLabel = (label: string) => `修改${label} 的到账金额`

/**
 * 「到账金额」一格：没录入且能录的是输入框（稿 B）；录过的是金额，能改的人旁边有铅笔按钮。
 */
function BankCell({ periodId, row, state, label, manage, missing, onEntered, wholePeriod }: CellProps) {
  if (row.bank_amount_fen === null) {
    if (manage && state !== 'open') {
      return (
        <BankForm
          periodId={periodId}
          row={row}
          label={label}
          othersMissing={Math.max(0, missing - (state === 'missing' ? 1 : 0))}
          onSaved={() => onEntered(label)}
          wholePeriod={wholePeriod}
        />
      )
    }
    return <span className="text-ink3">{state === 'open' ? '结束后录入' : '未录入'}</span>
  }
  return (
    <span className="inline-flex items-center gap-1">
      {manage && <EditBank periodId={periodId} row={row} label={label} othersMissing={missing} wholePeriod={wholePeriod} />}
      {row.bank_source === 'statement' && <Badge>结算单</Badge>}
      <Num value={row.bank_amount_fen} kind="fen" />
    </span>
  )
}

/** 账号名；邮箱放得下才显示，放不下只给读屏软件，鼠标停在名字上也能看到。 */
function AccountName({ row }: { row: AccountRow }) {
  return (
    <>
      <span className="whitespace-nowrap" title={row.email_masked || undefined}>
        {row.account_label}
      </span>
      {row.email_masked && (
        <span className="sr-only @min-[52rem]:not-sr-only @min-[52rem]:ml-1.5 @min-[52rem]:font-normal @min-[52rem]:text-ink3">
          {row.email_masked}
        </span>
      )}
    </>
  )
}

type Totals = {
  total: number
  /** 一行都没有时为 null（合计写「—」而不是 0）。 */
  registered: number | null
  /** 一项都没录入 / 没算过时为 null，合计那一格显示「—」而不是「¥ 0.00」。 */
  bank: number | null
  tax: number | null
  cost: number | null
  distributable: number | null
  componentCost: number
  company: number | null
  /** 还没录入的项数。 */
  missing: number
  /** 合计行最后一格的说明（稿 B「差 1 项」）。 */
  note: string
}

const plus = (a: number | null, b: number | null) => (b === null ? a : (a ?? 0) + b)

function totalsOf(accounts: readonly AccountRow[], open: boolean): Totals {
  let total = 0
  let registered: number | null = null
  let bank: number | null = null
  let tax: number | null = null
  let cost: number | null = null
  let distributable: number | null = null
  let componentCost = 0
  let company: number | null = null
  let missing = 0
  let unverified = 0
  let uncalculated = 0
  for (const a of accounts) {
    total += a.total_diamonds
    registered = (registered ?? 0) + a.registered_diamonds
    bank = plus(bank, a.bank_amount_fen)
    tax = plus(tax, a.tax_fen)
    cost = plus(cost, a.cost_fen)
    distributable = plus(distributable, a.distributable_fen)
    if (a.calculated) componentCost += a.component_cost_fen ?? 0
    company = plus(company, a.company_fen)
    const state = bankState(a)
    if (state === 'missing') missing++
    if (state === 'unverified') unverified++
    if (state === 'entered') uncalculated++
  }
  const notes: string[] = []
  if (!open && missing > 0) notes.push(`待录入 ${missing}`)
  if (!open && unverified > 0) notes.push(`待核对 ${unverified}`)
  if (!open && missing === 0 && uncalculated > 0) notes.push(`待计算 ${uncalculated}`)
  const note = notes.join(' · ')
  return { total, registered, bank, tax, cost, distributable, componentCost, company, missing, note }
}

/** 合计里的金额（元）：一项都没有时是「—」。 */
const totalFen = (fen: number | null) => <Num value={fen} kind="fen" />

/** 税费、共有成本一格：没录到账的「—」；录了还没算出来的（预览算不下去）「待算」；预览的灰字。 */
function DeductionCell({ row, fen }: { row: AccountRow; fen: number | null }) {
  if (row.bank_amount_fen === null) return <span className="text-ink3">{PLACEHOLDER}</span>
  if (fen === null) return <Pending />
  return (
    <span className={row.deductions_preview ? 'text-ink3' : undefined}>
      <Num value={fen} kind="fen" />
    </span>
  )
}

/** 可分配一格；扣了组件成本的下面带一行「组件成本 x」。 */
function DistributableCell({ row }: { row: AccountRow }) {
  if (row.distributable_fen === null) return <Pending />
  const componentCost = row.calculated ? (row.component_cost_fen ?? 0) : 0
  return (
    <span className="inline-flex flex-col items-end leading-tight">
      <Num value={row.distributable_fen} kind="fen" />
      {componentCost > 0 && <span className="text-xs whitespace-nowrap text-ink3">{`组件成本 ${formatYuan(componentCost)}`}</span>}
    </span>
  )
}

type RowView = { row: AccountRow; state: RowState; label: string }

/** 窄屏列表上的排序选项（同表头）。 */
const ACCOUNT_SORT_LABELS = {
  account: '账号 · 平台',
  total: '全部组件钻石',
  registered: '参与分成钻石',
  bank: '到账（元）',
  tax: '税费（元）',
  cost: '共有成本（元）',
  distributable: '可分配（元）',
  company: '公账（元）',
  status: '状态',
} as const

type ViewProps = {
  detail: PeriodDetail
  rows: RowView[]
  totals: Totals
  manage: boolean
  onEntered: (label: string) => void
  /** 显示税费、共有成本两列（有扣除项的期）。 */
  deductionColumns: boolean
  /** 这一期有定格的扣除（deductions.frozen）：改、清、改回结算单的那一行本身算过时，整期需重新计算。 */
  frozen: boolean
  onCalculate: (() => void) | null
  /** 组件编号 → 名字（分成已变的组件）。 */
  names: ReadonlyMap<number, string>
  /** 表头的排序（地址栏 accounts_sort；窄屏列表也按它的先后）。 */
  sort: TableSort<AccountSortKey>
}

/** 到账一格（金额、来源、和结算单的对照、改回结算单）。 */
function BankBlock({ view, row, state, label }: { view: ViewProps } & RowView) {
  const revert =
    view.manage && canRevertToStatement(row) ? (
      <RevertToStatement periodId={view.detail.period.id} row={row} label={label} wholePeriod={view.frozen && row.calculated} />
    ) : undefined
  return (
    <span className="inline-flex flex-col items-end gap-1">
      <BankCell
        periodId={view.detail.period.id}
        row={row}
        state={state}
        label={label}
        manage={view.manage}
        missing={view.totals.missing}
        onEntered={view.onEntered}
        wholePeriod={view.frozen && row.calculated}
      />
      <StatementNote row={row} action={revert} />
    </span>
  )
}

function AccountsTable(view: ViewProps) {
  const { detail, rows, totals, deductionColumns, sort } = view
  const [open, setOpen] = useState<ReadonlySet<string>>(() => new Set())
  const toggle = (key: string) =>
    setOpen((prev) => {
      const next = new Set(prev)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })
  const columns = deductionColumns ? 8 : 7
  return (
    <Table density="compact">
      <TableCaption>{`${periodName(detail.period)} 结算期各网易账号、各平台的到账和分配`}</TableCaption>
      <TableHeader>
        <TableRow>
          <SortHead by={sort} col="account">
            账号 · 平台
          </SortHead>
          {/* 有扣除列时两种钻石并成一列（参与分成的在上、全部的在下），表格放得下；这一列按参与分成的排 */}
          {deductionColumns ? (
            <SortHead by={sort} col="registered" numeric>
              参与 / 全部钻石
            </SortHead>
          ) : (
            <>
              <SortHead by={sort} col="total" numeric>
                全部组件钻石
              </SortHead>
              <SortHead by={sort} col="registered" numeric>
                参与分成钻石
              </SortHead>
            </>
          )}
          <SortHead by={sort} col="bank" numeric>
            到账（元）
          </SortHead>
          {deductionColumns && (
            <SortHead by={sort} col="tax" numeric>
              税费（元）
            </SortHead>
          )}
          {deductionColumns && (
            <SortHead by={sort} col="cost" numeric>
              共有成本（元）
            </SortHead>
          )}
          <SortHead by={sort} col="distributable" numeric>
            可分配（元）
          </SortHead>
          <SortHead by={sort} col="company" numeric>
            公账（元）
          </SortHead>
          <SortHead by={sort} col="status">
            状态
          </SortHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {rows.map(({ row, state, label }) => {
          const key = `${row.account_id}-${row.platform}`
          const expandable = deductionColumns && row.deductions.length > 0
          const expanded = expandable && open.has(key)
          return (
            <Fragment key={key}>
              <TableRow>
                <TableRowHeader>
                  <span className="inline-flex items-center gap-1">
                    {expandable ? (
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        className="-ml-1.5 size-6 text-ink3"
                        aria-expanded={expanded}
                        aria-label={`${label} 各项扣除`}
                        onClick={() => toggle(key)}
                      >
                        <ChevronRight aria-hidden className={cn('size-3.5 transition-transform', expanded && 'rotate-90')} />
                      </Button>
                    ) : (
                      deductionColumns && <span aria-hidden className="-ml-1.5 size-6" />
                    )}
                    <AccountName row={row} />
                    <Badge className="ml-1">{platformLabel(row.platform)}</Badge>
                  </span>
                </TableRowHeader>
                {deductionColumns ? (
                  <TableCell numeric>
                    <span className="inline-flex flex-col items-end leading-tight">
                      {formatDiamonds(row.registered_diamonds)}
                      <span className="text-xs text-ink3">{formatDiamonds(row.total_diamonds)}</span>
                    </span>
                  </TableCell>
                ) : (
                  <>
                    <TableCell numeric>{formatDiamonds(row.total_diamonds)}</TableCell>
                    <TableCell numeric>{formatDiamonds(row.registered_diamonds)}</TableCell>
                  </>
                )}
                <TableCell numeric className="py-1.5">
                  <BankBlock view={view} row={row} state={state} label={label} />
                </TableCell>
                {deductionColumns && (
                  <TableCell numeric>
                    <DeductionCell row={row} fen={row.tax_fen} />
                  </TableCell>
                )}
                {deductionColumns && (
                  <TableCell numeric>
                    <DeductionCell row={row} fen={row.cost_fen} />
                  </TableCell>
                )}
                <TableCell numeric>
                  <DistributableCell row={row} />
                </TableCell>
                <TableCell numeric>{row.company_fen === null ? <Pending /> : <Num value={row.company_fen} kind="fen" />}</TableCell>
                <TableCell>
                  <RowTags stack row={row} state={state} drift={<SharesDriftTag row={row} names={view.names} onCalculate={view.onCalculate} />} />
                </TableCell>
              </TableRow>
              {expanded && (
                <TableRow className="bg-bg hover:bg-bg">
                  <TableCell colSpan={columns} className="py-2 pl-10 whitespace-normal">
                    <DeductionLines row={row} />
                  </TableCell>
                </TableRow>
              )}
            </Fragment>
          )
        })}
      </TableBody>
      <TableFooter>
        <TableRow>
          <TableRowHeader>合计</TableRowHeader>
          {deductionColumns ? (
            <TableCell numeric>
              <span className="inline-flex flex-col items-end leading-tight">
                <Num value={totals.registered} kind="diamonds" />
                <span className="text-xs font-normal text-ink3">{formatDiamonds(totals.total)}</span>
              </span>
            </TableCell>
          ) : (
            <>
              <TableCell numeric>{formatDiamonds(totals.total)}</TableCell>
              <TableCell numeric>
                <Num value={totals.registered} kind="diamonds" />
              </TableCell>
            </>
          )}
          <TableCell numeric>{totalFen(totals.bank)}</TableCell>
          {deductionColumns && <TableCell numeric>{totalFen(totals.tax)}</TableCell>}
          {deductionColumns && <TableCell numeric>{totalFen(totals.cost)}</TableCell>}
          <TableCell numeric>
            <span className="inline-flex flex-col items-end leading-tight">
              {totalFen(totals.distributable)}
              {totals.componentCost > 0 && <span className="text-xs font-normal text-ink3">{`组件成本 ${formatYuan(totals.componentCost)}`}</span>}
            </span>
          </TableCell>
          <TableCell numeric>{totalFen(totals.company)}</TableCell>
          <TableCell className="font-normal text-ink3">{totals.note}</TableCell>
        </TableRow>
      </TableFooter>
    </Table>
  )
}

/** 窄屏列表里的一对「名称 / 数值」。 */
function item(term: string, value: React.ReactNode) {
  return (
    <div className="flex min-w-0 flex-col">
      <dt className="text-xs text-ink3">{term}</dt>
      <dd className="tabular-nums">{value}</dd>
    </div>
  )
}

/** 窄屏：每个「账号 × 平台」一块，数字两列排开，到账金额单独一行（输入框在这里）。 */
function AccountsList(view: ViewProps) {
  const { detail, rows, totals, deductionColumns } = view
  return (
    <ul aria-label={`${periodName(detail.period)} 结算期各网易账号的到账`} className="flex flex-col">
      {rows.map(({ row, state, label }) => (
        <li key={`${row.account_id}-${row.platform}`} className="flex flex-col gap-2.5 border-b border-line px-(--panel-x) py-3">
          <div className="flex items-start justify-between gap-2">
            <span className="flex min-w-0 flex-col">
              <span className="font-medium text-ink">{label}</span>
              {row.email_masked && <span className="text-xs text-ink3">{row.email_masked}</span>}
            </span>
            <RowTags row={row} state={state} drift={<SharesDriftTag row={row} names={view.names} onCalculate={view.onCalculate} />} />
          </div>
          <dl className="grid grid-cols-2 gap-x-4 gap-y-2 text-sm">
            {item('全部组件钻石', formatDiamonds(row.total_diamonds))}
            {item('参与分成钻石', formatDiamonds(row.registered_diamonds))}
            {deductionColumns && item('税费（元）', <DeductionCell row={row} fen={row.tax_fen} />)}
            {deductionColumns && item('共有成本（元）', <DeductionCell row={row} fen={row.cost_fen} />)}
            {item('可分配（元）', <DistributableCell row={row} />)}
            {item('公账（元）', row.company_fen === null ? <Pending /> : <Num value={row.company_fen} kind="fen" />)}
          </dl>
          {deductionColumns && row.deductions.length > 0 && <DeductionLines row={row} />}
          <div className="flex flex-wrap items-start justify-between gap-2 text-sm">
            <span className="text-ink2">到账（元）</span>
            <BankBlock view={view} row={row} state={state} label={label} />
          </div>
        </li>
      ))}
      <li className="flex flex-col gap-2 px-(--panel-x) py-3">
        <div className="flex items-center justify-between gap-2">
          <span className="font-medium text-ink">合计</span>
          <span className="text-sm text-ink3">{totals.note}</span>
        </div>
        <dl className="grid grid-cols-2 gap-x-4 gap-y-2 text-sm font-medium">
          {item('到账（元）', totalFen(totals.bank))}
          {item('全部组件钻石', formatDiamonds(totals.total))}
          {deductionColumns && item('税费（元）', totalFen(totals.tax))}
          {deductionColumns && item('共有成本（元）', totalFen(totals.cost))}
          {item('可分配（元）', totalFen(totals.distributable))}
          {item('公账（元）', totalFen(totals.company))}
        </dl>
      </li>
    </ul>
  )
}

/**
 * 稿 B「各账号到账」：每个「网易账号 × 平台」一行，到账金额行内录入（网易出了结算单的会自动填，标「结算单」），状态（待录入 /
 * 待计算 / 已计算）分开标，和结算单的对照、流水没拉全、算过之后流水或分成变了的也标出来（详情在「流水检查」）。
 * 有扣除项的期多出税费、共有成本两列，行可以展开看各项扣了多少（没算过的是预览，灰字）。
 */
export function AccountsPanel({ detail, onCalculate = null, className }: { detail: PeriodDetail; onCalculate?: (() => void) | null; className?: string }) {
  const can = useAccess()
  const manage = can('manageIncome')
  const { period } = detail
  const open = dayOf(liveNowSeconds()) <= period.end_day
  const accounts = detail.accounts
  const deductionColumns = showsDeductionColumns(detail.deductions?.items, accounts)
  const sort = useTableSort('accounts_sort', accountColumns(deductionColumns))
  const rows = sort.apply(
    accounts.map((row): RowView => {
      const plain = bankState(row)
      const state: RowState = open && row.bank_amount_fen === null ? 'open' : plain
      return { row, state, label: rowLabel(row) }
    }),
    accountSortValue,
    accountTie,
  )
  const totals = totalsOf(accounts, open)
  const names = new Map(detail.records.map((r) => [r.component_id, componentName(r)]))

  // 行内录完一项，输入框消失、那一行变成金额和铅笔按钮：把焦点放到铅笔按钮上，键盘用户不丢位置。
  // 表格和窄屏列表各有一份，找看得见的那个。
  const panel = useRef<HTMLElement>(null)
  const focusNext = useRef<string | null>(null)
  useEffect(() => {
    const label = focusNext.current
    if (!label || !panel.current) return
    const buttons = panel.current.querySelectorAll<HTMLButtonElement>('button[aria-label]')
    const target = [...buttons].find((b) => b.getAttribute('aria-label') === label && b.offsetParent !== null)
    if (!target) return
    focusNext.current = null
    target.focus()
  })
  const view: ViewProps = {
    detail,
    rows,
    totals,
    manage,
    deductionColumns,
    frozen: detail.deductions?.frozen ?? frozenDeductions(accounts),
    onCalculate,
    names,
    sort,
    onEntered: (label: string) => {
      focusNext.current = editLabel(label)
    },
  }

  const { progress } = detail
  const facts = [
    `已录入 ${progress.entered}/${progress.rows}`,
    `已计算 ${progress.calculated}`,
    progress.unverified > 0 ? `待核对 ${progress.unverified}` : null,
  ].filter(Boolean)

  return (
    <Panel ref={panel} className={cn('@container', className)}>
      <PanelHeader
        title="各账号到账"
        description={accounts.length > 0 ? facts.join(' · ') : undefined}
        actions={
          <>
            {open && <span className="tabular-nums">{`${formatMonthDay(period.end_day)} 结束后填入`}</span>}
            <Hint label="可分配">
              {deductionColumns ? '可分配 =（到账 − 税费 − 共有成本）× 参与分成钻石 ÷ 全部组件钻石，其余进公账' : '可分配 = 到账 × 参与分成钻石 ÷ 全部组件钻石，其余进公账'}
            </Hint>
          </>
        }
      />
      {accounts.length === 0 ? (
        <StateLine>无流水</StateLine>
      ) : (
        <>
          <div className="hidden @min-[46rem]:block">
            <AccountsTable {...view} />
          </div>
          <div className="@min-[46rem]:hidden">
            <SortBar mode="always" by={sort} labels={ACCOUNT_SORT_LABELS} />
            <AccountsList {...view} />
          </div>
        </>
      )}
    </Panel>
  )
}
