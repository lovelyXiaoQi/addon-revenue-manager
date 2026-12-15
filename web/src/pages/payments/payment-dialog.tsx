import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useId, useRef, useState } from 'react'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage, isApiError } from '@/api/http'
import { balancesQuery, membersQuery } from '@/api/queries/members'
import { paymentKeys, useCreatePayment } from '@/api/queries/payments'
import { useAccess } from '@/app/access'
import { DatePicker } from '@/components/app/date-picker'
import { FormField } from '@/components/app/form-field'
import { Hint } from '@/components/app/hint'
import { StatusTag } from '@/components/app/status-tag'
import { GuardedDialog } from '@/components/app/unsaved-guard'
import { formChanged, useDialogForm } from '@/components/app/use-unsaved-guard'
import { DialogStepHeight } from '@/components/motion/dialog-step'
import { Button } from '@/components/ui/button'
import { DialogBody, DialogClose, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { UnitInput } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Textarea } from '@/components/ui/textarea'
import { dayOf } from '@/lib/bjtime'
import { dayShortcuts } from '@/lib/calendar'
import { fenToYuanInput, formatFen, formatMonthDay, formatWeekday, formatYuan, parseYuan } from '@/lib/format'
import type { Balance, Member } from '@/types/members'
import type { PaymentInput } from '@/types/payments'

import { Callout } from '../periods/callout'
import { BalanceAmount } from './balance-cells'
import {
  EARLIEST_PAYMENT_DAY,
  MAX_PAYMENT_NOTES,
  checkDraft,
  latestPaymentDay,
  newRequestId,
  paymentErrorTarget,
  reviewWarnings,
  type DraftErrors,
  type PaymentDraft,
} from './payments-model'

/** 成员下拉里的名字：停用的标出来，在职的排前面。 */
function memberChoices(members: readonly Member[]): Member[] {
  return members.toSorted((a, b) => Number(b.is_active) - Number(a.is_active) || a.id - b.id)
}

type FormProps = {
  draft: PaymentDraft
  onDraft: (draft: PaymentDraft) => void
  errors: DraftErrors
  members: readonly Member[] | undefined
  balances: readonly Balance[] | undefined
  /** 打款日期最晚能填哪天。 */
  latest: string
  onNext: () => void
}

/** 第一步：填写。负数是冲正，填了负数在标签旁标出来。 */
function PaymentForm({ draft, onDraft, errors, members, balances, latest, onNext }: FormProps) {
  const memberLabelId = useId()
  const memberErrorId = useId()
  const counterId = useId()
  const balance = balances?.find((b) => b.member_id === draft.member)
  const choices = memberChoices(members ?? [])
  const nameOf = (id: number) => members?.find((m) => m.id === id)?.name ?? `成员 ${id}`
  const notesLength = [...draft.notes.trim()].length
  const set = (patch: Partial<PaymentDraft>) => onDraft({ ...draft, ...patch })
  const amount = parseYuan(draft.amount)
  const reversal = amount !== null && amount < 0
  const today = dayOf(liveNowSeconds())
  // 原生日期框的 min、max 换成日历里点不了的日子
  const limits = { min: EARLIEST_PAYMENT_DAY, max: latest }

  return (
    <form
      noValidate
      onSubmit={(event) => {
        event.preventDefault()
        onNext()
      }}
      className="contents"
    >
      <DialogHeader>
        <DialogTitle>记一笔打款</DialogTitle>
      </DialogHeader>
      <DialogBody className="flex flex-col gap-4">
        <div className="flex flex-col gap-1.5">
          <span id={memberLabelId} className="text-sm font-medium text-ink">
            成员
          </span>
          <Select<number | null> value={draft.member} onValueChange={(member) => set({ member })} disabled={!members}>
            <SelectTrigger
              aria-labelledby={memberLabelId}
              aria-invalid={errors.member ? true : undefined}
              aria-describedby={errors.member ? memberErrorId : undefined}
            >
              <SelectValue>
                {(value: number | null) =>
                  value === null ? <span className="text-ink3">{members ? '选择成员' : '正在读取成员…'}</span> : nameOf(value)
                }
              </SelectValue>
            </SelectTrigger>
            <SelectContent>
              {choices.map((m) => (
                <SelectItem key={m.id} value={m.id}>
                  {m.is_active ? m.name : `${m.name}（已停用）`}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          {errors.member && (
            <p id={memberErrorId} role="alert" className="text-xs text-bad">
              {errors.member}
            </p>
          )}
          {balance && (
            <p className="flex flex-wrap items-center gap-x-1.5 text-xs text-ink2 tabular-nums">
              结余 <BalanceAmount fen={balance.balance_fen} /> 元<span className="text-ink3">·</span>
              {balance.last_payment_date ? `上次打款 ${formatMonthDay(balance.last_payment_date)}` : '未打过款'}
            </p>
          )}
        </div>

        <div className="grid gap-4 sm:grid-cols-2">
          <FormField
            label="税前金额（元）"
            error={errors.amount}
            labelAside={
              <span className="flex items-center gap-1.5">
                {reversal && <StatusTag tone="warn">冲正</StatusTag>}
                <Hint label="负数">负数为冲正</Hint>
              </span>
            }
          >
            {(aria) => (
              <UnitInput
                {...aria}
                unit="元"
                inputMode="decimal"
                autoComplete="off"
                placeholder="0.00"
                value={draft.amount}
                onChange={(event) => set({ amount: event.target.value })}
              />
            )}
          </FormField>
          <FormField label="税后金额（元）" optional error={errors.postTax}>
            {(aria) => (
              <UnitInput
                {...aria}
                unit="元"
                inputMode="decimal"
                autoComplete="off"
                placeholder="0.00"
                value={draft.postTax}
                onChange={(event) => set({ postTax: event.target.value })}
              />
            )}
          </FormField>
        </div>
        {balance && balance.balance_fen > 0 && (
          <button
            type="button"
            className="text-link -mt-2 self-start text-xs tabular-nums"
            onClick={() => set({ amount: fenToYuanInput(balance.balance_fen) })}
          >
            {`填入结余 ${formatYuan(balance.balance_fen)}`}
          </button>
        )}

        <FormField label="打款日期" error={errors.date}>
          {(aria) => (
            <DatePicker
              aria={aria}
              value={draft.date}
              today={today}
              limits={limits}
              shortcuts={dayShortcuts(today, ['today', 'yesterday'], limits)}
              label="打款日期"
              className="w-44 justify-start"
              onChange={(date) => set({ date })}
            />
          )}
        </FormField>

        <FormField
          label="备注"
          optional
          error={errors.notes}
          labelAside={
            <span
              id={counterId}
              className={`text-xs tabular-nums ${notesLength > MAX_PAYMENT_NOTES ? 'text-bad' : 'text-ink3'}`}
            >
              {notesLength} / {MAX_PAYMENT_NOTES}
            </span>
          }
        >
          {(aria) => (
            <Textarea
              {...aria}
              aria-describedby={[aria['aria-describedby'], counterId].filter(Boolean).join(' ')}
              rows={2}
              value={draft.notes}
              onChange={(event) => set({ notes: event.target.value })}
              className="text-sm"
            />
          )}
        </FormField>
      </DialogBody>
      <DialogFooter>
        <DialogClose render={<Button />}>取消</DialogClose>
        <Button type="submit" variant="primary">
          下一步
        </Button>
      </DialogFooter>
    </form>
  )
}

/** 提交之后出的岔子：一般的错误；不知道记下了没有（可以原样重试）；这个编号已经记过另一笔。 */
type Problem = { kind: 'form' | 'unknown' | 'conflict'; message: string }

type ReviewProps = {
  input: PaymentInput
  member: Member | undefined
  balance: Balance | undefined
  pending: boolean
  problem: Problem | null
  onBack: () => void
  onConfirm: () => void
  /** 结果不确定、或撞上「编号记过另一笔」「那一笔已删除」之后：去打款记录核对（关掉对话框）。 */
  onCheckRecords: () => void
  /** 撞上「编号记过另一笔」「那一笔已删除」之后：确认这是另一笔，换一个编号重新记。 */
  onRecordAsNew: () => void
}

/**
 * 第二步：核对格。收款人、打款日期、类型（负数是冲正）、税前、税后、结余前后；要留意的事实（记完超付、日期、停用、
 * 税后高于税前）列在格下。提交结果不确定时可以原样重试（同一个请求编号，服务端只记一笔）或去查记录；
 * 编号已记过另一笔、记过的那一笔已删除时不再提供重试，只有「查记录」和「作为另一笔登记」（换新编号），说明用服务端原话。
 */
function PaymentReview({ input, member, balance, pending, problem, onBack, onConfirm, onCheckRecords, onRecordAsNew }: ReviewProps) {
  const today = dayOf(liveNowSeconds())
  const warnings = reviewWarnings(input, { today, member, balance })
  const name = member?.name ?? `成员 ${input.member_id}`
  const postTax = input.post_tax_fen ?? null
  const reversal = input.amount_fen < 0
  return (
    <>
      <DialogHeader>
        <DialogTitle>核对打款</DialogTitle>
      </DialogHeader>
      <DialogBody className="flex flex-col gap-3">
        <dl className="grid grid-cols-[auto_1fr] gap-x-5 gap-y-2 rounded-md border border-line bg-bg px-(--panel-x) py-2.5 text-sm">
          <dt className="text-ink3">收款人</dt>
          <dd className="font-medium text-ink">
            {name}
            {member && !member.is_active && <span className="ml-1.5 font-normal text-ink3">已停用</span>}
          </dd>
          <dt className="text-ink3">打款日期</dt>
          <dd className="tabular-nums text-ink">
            {input.payment_date}
            <span className="ml-1.5 text-ink3">{formatWeekday(input.payment_date)}</span>
          </dd>
          <dt className="text-ink3">类型</dt>
          <dd>{reversal ? <StatusTag tone="warn">冲正</StatusTag> : <span className="text-ink">打款</span>}</dd>
          <dt className="text-ink3">税前（元）</dt>
          <dd className={`text-lg font-semibold tabular-nums ${reversal ? 'text-bad' : 'text-ink'}`}>{formatYuan(input.amount_fen)}</dd>
          <dt className="text-ink3">税后（元）</dt>
          <dd className="tabular-nums text-ink">{postTax === null ? <span className="text-ink3">—</span> : formatYuan(postTax)}</dd>
          {input.notes && (
            <>
              <dt className="text-ink3">备注</dt>
              <dd className="break-words text-ink">{input.notes}</dd>
            </>
          )}
          {balance && (
            <>
              <dt className="text-ink3">结余（元）</dt>
              <dd className="flex flex-wrap items-center gap-1.5 text-ink">
                <BalanceAmount fen={balance.balance_fen} />
                <span aria-hidden className="text-ink3">
                  →
                </span>
                <span className="sr-only">记下之后是</span>
                <BalanceAmount fen={balance.balance_fen - input.amount_fen} className="font-medium" />
              </dd>
            </>
          )}
        </dl>
        {warnings.length > 0 && (
          <Callout>
            <ul className="flex flex-col gap-0.5 tabular-nums">
              {warnings.map((w) => (
                <li key={w}>{w}</li>
              ))}
            </ul>
          </Callout>
        )}
        {problem?.kind === 'form' && (
          <p role="alert" className="text-sm text-bad">
            {problem.message}
          </p>
        )}
        {problem?.kind === 'unknown' && (
          <Callout tone="bad" title="未确认是否记下">
            <p>{problem.message}</p>
            <p>重试沿用同一请求编号，不会重复记账。</p>
            <span className="mt-1 flex flex-wrap gap-2">
              <Button size="sm" onClick={onCheckRecords}>
                查记录
              </Button>
            </span>
          </Callout>
        )}
        {problem?.kind === 'conflict' && (
          <Callout tone="bad" title={`未记下：${problem.message}`}>
            <span className="mt-1 flex flex-wrap gap-2">
              <Button size="sm" onClick={onCheckRecords}>
                查记录
              </Button>
              <Button size="sm" variant="primary" loading={pending} onClick={onRecordAsNew}>
                作为另一笔登记
              </Button>
            </span>
          </Callout>
        )}
      </DialogBody>
      <DialogFooter>
        <Button onClick={onBack} disabled={pending}>
          返回修改
        </Button>
        {problem?.kind !== 'conflict' && (
          <Button variant="primary" loading={pending} onClick={onConfirm}>
            {problem?.kind === 'unknown' ? '重试' : '确认记下'}
          </Button>
        )}
      </DialogFooter>
    </>
  )
}

/**
 * 对话框里的两步。对话框关上时卸载，所以每次打开都从空表单开始（成员默认选好），也换一个新的请求编号：
 * 同一次打开里的提交（失败后重试、连点）都带这一个编号，服务端只会记一笔。
 */
function PaymentSteps({ defaultMember, onDone }: { defaultMember: number | null; onDone: () => void }) {
  const can = useAccess()
  const client = useQueryClient()
  const members = useQuery(membersQuery())
  const balances = useQuery({ ...balancesQuery(), enabled: can('balanceAny') })
  const today = dayOf(liveNowSeconds())
  const [initial] = useState<PaymentDraft>(() => ({
    member: defaultMember,
    amount: '',
    postTax: '',
    date: today,
    notes: '',
  }))
  const [draft, setDraft] = useState<PaymentDraft>(initial)
  const [errors, setErrors] = useState<DraftErrors>({})
  const [review, setReview] = useState<PaymentInput | null>(null)
  const [problem, setProblem] = useState<Problem | null>(null)
  const [requestId, setRequestId] = useState(newRequestId)
  const created = useRef(false)
  const create = useCreatePayment({
    onError: (error) => {
      const target = paymentErrorTarget(isApiError(error) ? error.code : '', isApiError(error) ? error.status : 0)
      const message = errorMessage(error, '记账失败')
      if (target === 'conflict') setProblem({ kind: 'conflict', message })
      else if (target === 'unknown') setProblem({ kind: 'unknown', message })
      else if (target === 'form') setProblem({ kind: 'form', message })
      else {
        // 服务端没收（金额、日期、备注、成员）：回到表单，把错误写在对应的格子下面
        setErrors({ [target]: message })
        setReview(null)
      }
    },
  })

  // 填过东西、或者已经到了核对那一步：关之前先问；正在记的时候不让关（关了也照样会记下，但人看不到结果）
  useDialogForm({ dirty: review !== null || formChanged(initial, draft), busy: create.isPending })

  const member = members.data?.find((m) => m.id === (review?.member_id ?? draft.member))
  const balance = balances.data?.find((b) => b.member_id === (review?.member_id ?? draft.member))

  const submit = (input: PaymentInput, id = requestId) => {
    if (create.isPending || created.current) return
    setProblem(null)
    create.mutate(
      { ...input, request_id: id },
      {
        onSuccess: (payment) => {
          created.current = true
          toast.success(`已记下 ${payment.member_name} ${formatFen(payment.amount_fen)}`, { description: payment.payment_date })
          onDone()
        },
      },
    )
  }

  // 填写 → 核对：对话框高度平滑过渡，底部按钮跟着走
  const body = review ? (
    <PaymentReview
      input={review}
      member={member}
      balance={balance}
      pending={create.isPending}
      problem={problem}
      onBack={() => {
        setProblem(null)
        setReview(null)
      }}
      onConfirm={() => submit(review)}
      onCheckRecords={() => {
        void client.invalidateQueries({ queryKey: paymentKeys.all })
        onDone()
      }}
      onRecordAsNew={() => {
        const next = newRequestId()
        setRequestId(next)
        submit(review, next)
      }}
    />
  ) : (
    <PaymentForm
      draft={draft}
      onDraft={(next) => {
        setDraft(next)
        if (Object.keys(errors).length > 0) setErrors({})
      }}
      errors={errors}
      members={members.data}
      balances={balances.data}
      latest={latestPaymentDay(today)}
      onNext={() => {
        const checked = checkDraft(draft, today)
        if (checked.ok) {
          setErrors({})
          setReview(checked.input)
        } else setErrors(checked.errors)
      }}
    />
  )
  return <DialogStepHeight step={review ? 'review' : 'form'}>{body}</DialogStepHeight>
}

type PaymentDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** 打开时默认选中的成员（从某位成员那一行、成员页、待处理事项过来时）。 */
  defaultMember: number | null
}

/**
 * 记一笔打款（需要 payments.manage）：先填写，再核对一遍（给谁、多少、哪一天、记下后的结余）才记。
 * 服务端不收的（金额为 0 或太大、日期不对、备注太长、成员不存在）回到表单，错误写在对应的格子下面。
 */
export function PaymentDialog({ open, onOpenChange, defaultMember }: PaymentDialogProps) {
  return (
    <GuardedDialog open={open} onClose={() => onOpenChange(false)}>
      <DialogContent className="max-w-lg">
        <PaymentSteps defaultMember={defaultMember} onDone={() => onOpenChange(false)} />
      </DialogContent>
    </GuardedDialog>
  )
}
