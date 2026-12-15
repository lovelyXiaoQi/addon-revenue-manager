import { useMutation } from '@tanstack/react-query'
import { cn } from 'cn'
import { CheckIcon, LoaderCircleIcon, RefreshCwIcon } from 'lucide-react'
import { useEffect, useId, useState } from 'react'

import { promotionAction } from '@/api/endpoints/promotions'
import { errorMessage, isReauthCancelled } from '@/api/http'
import { BlockError } from '@/components/app/block-boundary'
import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { CopyCell } from '@/components/app/copy-cell'
import { FormError, FormField } from '@/components/app/form-field'
import { Panel, PanelHeader } from '@/components/app/panel'
import { StatusTag } from '@/components/app/status-tag'
import { DURATION_MS } from '@/components/motion/tokens'
import { Button } from '@/components/ui/button'
import { CollapsePanel } from '@/components/ui/collapse'
import { Input } from '@/components/ui/input'
import { formatDateTime, formatFullDateTime, formatShortDateTime } from '@/lib/format'
import type { OperationAction, PromotionOperation, ReviewTarget } from '@/types/promotions'

import { changedOperations, countdown, mayResolve, OPERATION_STATES, operationStates, operationSteps, resolvableAt, type Step } from './application-model'
import { WorkName } from './promotion-shared'
import { daySpan } from './promotions-model'
import { useNow } from './use-now'

type ProgressProps = {
  operations: PromotionOperation[]
  error: unknown
  fetching: boolean
  /** 读到了：第一次读到的不算变化，不闪。 */
  loaded?: boolean
  openReview: (r: ReviewTarget) => void
  submitted: (op: PromotionOperation) => void
  refreshProgress: () => void
  /** 要定位到的那一笔（结果提醒里点「查看」）：不在最上面时展开历史，滚到它。每点一次是一个新对象，同一笔也会再滚一次。 */
  focus?: { id: string } | null
  /** 收起历史时清掉定位，免得一直撑开。 */
  onFocused?: () => void
}

const NONE: ReadonlySet<string> = new Set()

// 轮询带来的变化（也有自己刚提交的那一笔）：状态变了的、新出现的那几笔。行按「编号 + 状态」做 key，状态一变就是新挂上的行，
// 挂上时带 motion-highlight 就整行闪一次（--sel 渐隐，--dur-highlight）。刚打开、第一次读到的不算；没变的照旧不闪。
// 闪和当前段的淡入都只在 motion-safe 下挂：减少动态效果时 base.css 只把动画压到 0.01ms，还会露出一帧起始的底色、透明度。
// 放完就清掉，之后收起再展开历史时不重放。照 React「渲染时按上一次的值调整状态」的写法，挂上的那一次渲染就知道要不要闪。
function useChangedOperations(operations: PromotionOperation[], loaded: boolean): ReadonlySet<string> {
  const key = loaded ? operations.map((op) => op.id + ':' + op.state).join('\n') : null
  const [seen, setSeen] = useState(() => ({ key, states: key === null ? null : operationStates(operations), changed: NONE }))
  if (key !== null && key !== seen.key) {
    setSeen({ key, states: operationStates(operations), changed: new Set(changedOperations(seen.states, operations).map((op) => op.id)) })
  }
  useEffect(() => {
    if (seen.changed.size === 0) return
    const timer = setTimeout(() => setSeen((s) => ({ ...s, changed: NONE })), DURATION_MS.highlight)
    return () => clearTimeout(timer)
  }, [seen.changed])
  return seen.changed
}

export function ApplicationProgress({ operations, error, fetching, loaded = true, openReview, submitted, refreshProgress, focus, onFocused }: ProgressProps) {
  const [more, setMore] = useState(false)
  const historyId = useId()
  const changed = useChangedOperations(operations, loaded)
  const expanded = more || (!!focus && operations.findIndex((op) => op.id === focus.id) > 0)
  // 在历史里的那一笔：历史这时才从 0 展开（--dur-fast），等长完再滚，页面才够长、滚得到位。
  useEffect(() => {
    if (!focus) return
    const timer = setTimeout(() => document.getElementById(rowId(focus.id))?.scrollIntoView({ block: 'center' }), DURATION_MS.fast)
    return () => clearTimeout(timer)
  }, [focus])
  if (error) return <BlockError what="申请进度" error={error} onRetry={refreshProgress} retrying={fetching} />
  const [latest, ...history] = operations
  if (!latest) return null
  const row = (op: PromotionOperation) => (
    <OperationRow key={op.id + op.state} op={op} changed={changed.has(op.id)} focused={op.id === focus?.id} openReview={openReview} submitted={submitted} />
  )
  return (
    <Panel>
      <PanelHeader title="申请进度" description={operations.length + ' 笔'} actions={
        <div className="flex items-center gap-2">
          {history.length > 0 && <Button size="sm" variant="ghost" aria-expanded={expanded} aria-controls={historyId} onClick={() => {
            setMore(!expanded)
            if (expanded) onFocused?.()
          }}>{expanded ? '收起' : '查看历史'}</Button>}
          <Button size="sm" onClick={refreshProgress}><RefreshCwIcon />刷新进度</Button>
        </div>
      } />
      <ul className="divide-y divide-line" aria-live="polite">{row(latest)}</ul>
      {history.length > 0 && <CollapsePanel open={expanded} id={historyId}>
        <ul aria-label="历史申请" className="divide-y divide-line border-t border-line">{history.map(row)}</ul>
      </CollapsePanel>}
    </Panel>
  )
}

const rowId = (id: string) => 'promotion-op-' + id

// 进行中那一笔的四段（和服务端状态的对照见 application-model 的 STEPS）。已完成的打勾、写时刻（服务端没单独记的不写），
// 当前段转圈，从提交申请起警告色描边（网易可能已经收到）。每段带 data-step-state（done / current / todo）。
// advanced：刚推进到这一段（这一行是因为状态变了才重新挂上的）：当前段从透明淡入（--dur-base），别的段直接到位。
function OperationSteps({ steps, advanced }: { steps: Step[]; advanced: boolean }) {
  return (
    <ol aria-label="申请进度" data-slot="operation-steps" className="grid grid-cols-2 gap-1.5 sm:flex sm:flex-wrap sm:items-center">
      {steps.map((s) => (
        <li key={s.state} data-slot="operation-step" data-step={s.state} data-step-state={s.status}
          className={cn('flex min-w-0 items-center gap-1.5 rounded-md border px-2 py-1 text-xs tabular-nums',
            s.received ? 'border-warn/70' : 'border-line', s.status === 'todo' ? 'border-dashed text-ink3' : s.status === 'current' ? 'font-medium text-ink' : 'text-ink2',
            advanced && s.status === 'current' && 'transition-opacity duration-(--dur-base) ease-(--ease-enter) motion-safe:starting:opacity-0')}>
          {s.status === 'done' ? <CheckIcon aria-hidden className="size-3.5 shrink-0 text-ok" />
            : s.status === 'current' ? <LoaderCircleIcon aria-hidden className="size-3.5 shrink-0 animate-spin text-acc" />
              : <span aria-hidden className="size-1.5 shrink-0 rounded-full bg-current" />}
          <span>{s.label}</span>
          {s.reused ? <span className="text-ink3">沿用</span> : s.at > 0 && <span className="text-ink3">{formatFullDateTime(s.at).slice(11)}</span>}
          <span className="sr-only">{s.status === 'done' ? '已完成' : s.status === 'current' ? '进行中' : '未开始'}</span>
        </li>
      ))}
    </ol>
  )
}

type RowProps = Pick<ProgressProps, 'openReview' | 'submitted'> & { op: PromotionOperation; changed: boolean; focused: boolean }

// 一笔申请。进行中时展开成四段；结束后是一行：已受理带申请号，未受理带原因。
// 行按「编号 + 状态」做 key，状态一变就重新挂上：changed（这次读到时变了）的行挂上时整行闪一次，当前段淡入。
// data-state 是此刻的状态，data-focused 是结果提醒里点「查看」定位到的那一笔。
function OperationRow({ op, changed, focused, openReview, submitted }: RowProps) {
  const [dialog, setDialog] = useState<'cancel' | 'resolve' | 'match' | null>(null)
  const [receipt, setReceipt] = useState('')
  const [invalid, setInvalid] = useState(false)
  const update = useMutation({
    mutationFn: (action: OperationAction) => promotionAction(op.account_id, op.id, action, receipt.trim()),
    retry: false, meta: { quiet: true }, onSuccess: submitted,
  })
  const error = update.isError && !isReauthCancelled(update.error) ? errorMessage(update.error) : null
  const tag = OPERATION_STATES[op.state] ?? OPERATION_STATES.unknown
  // 等二次确认要倒计时，结果不明要在等待期满时亮出「核实未受理」：这两种状态每秒走表。
  const now = useNow(op.state === 'confirm' || op.state === 'unknown')
  const left = countdown(op.expires_at, now)
  const expired = left.expired
  const cancel = dialog === 'cancel'
  const match = dialog === 'match'
  const resolveAt = resolvableAt(op)
  const resolvable = mayResolve(op, now)
  const reason = op.reason && op.reason !== tag.label ? op.reason : ''
  const steps = operationSteps(op)
  return (
    <li id={rowId(op.id)} data-slot="promotion-operation" data-state={op.state} data-focused={focused || undefined}
      className={cn('flex scroll-mt-20 flex-col gap-1.5 px-(--panel-x) py-2 text-sm', changed && 'motion-safe:motion-highlight')}>
      <div className="flex flex-wrap items-center gap-x-5 gap-y-1">
        <div className="flex items-center gap-2">
          <StatusTag tone={tag.tone}>{op.state === 'failed' && op.attempt === 0 ? '未提交' : tag.label}</StatusTag>
          <span className="text-xs text-ink3">{op.automatic ? '每周自动' : op.scheduled_at ? '排期手动执行' : '手动'}</span>
        </div>
        <WorkName row={op} />
        <div className="text-ink2 tabular-nums">
          <div>展示周　{daySpan(op.start_time)}</div>
          <div className="text-xs text-ink3">素材 v{op.version}　{formatFullDateTime(op.updated_at)}</div>
        </div>
        {op.application_id && <span className="min-w-0 break-all text-ink2">
          申请号　<CopyCell label="申请号" value={op.application_id}>{op.application_id}</CopyCell>
        </span>}
        {/* 二次确认过期后确认不了了（服务端也不接受），主按钮换成取消，不只是把「核对并确认」变成不可点。 */}
        {op.state === 'confirm' && <div className="ml-auto flex flex-wrap items-center gap-2">
          {expired ? <Button variant="primary" size="sm" onClick={() => setDialog('cancel')}>取消继续申请</Button> : <>
            <Button size="sm" onClick={() => setDialog('cancel')}>取消继续申请</Button>
            <Button variant="primary" size="sm" onClick={() => openReview({ operation_id: op.id })}>核对并确认</Button>
          </>}
        </div>}
        {op.state === 'unknown' && <div className="ml-auto flex flex-wrap items-center gap-2">
          {op.receipt_conflict && <Button size="sm" disabled={update.isPending} onClick={() => setDialog('match')}>核对受理编号</Button>}
          <Button size="sm" variant="primary" loading={update.isPending && !dialog} disabled={update.isPending} onClick={() => update.mutate('check')}>回查网易记录</Button>
        </div>}
      </div>
      {steps && <OperationSteps steps={steps} advanced={changed} />}
      {(reason || op.state === 'confirm' || resolveAt > 0) && <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm break-all text-ink2">
        {reason && <span>{reason}</span>}
        {op.state === 'confirm' && <span className={cn('tabular-nums', left.tone === 'bad' ? 'text-bad' : left.tone === 'warn' ? 'text-warn' : 'text-ink2')}
          title={'截止 ' + formatDateTime(op.expires_at) + '（北京时间）'}>{expired ? '确认已过期' : '确认' + left.text}</span>}
        {/* 解除占位之后可能再发一笔：做成不起眼的文字按钮，等待期满之前不可点、写出几点起可以核实。 */}
        {resolveAt > 0 && <span className="flex flex-wrap items-center gap-x-2 tabular-nums">
          <Button size="xs" variant="link" disabled={!resolvable || update.isPending} onClick={() => setDialog('resolve')}>核实未受理</Button>
          {!resolvable && <span className="text-xs text-ink3">{formatShortDateTime(resolveAt)} 起可核实</span>}
        </span>}
      </div>}
      {!dialog && <FormError message={error} />}
      {dialog && <ConfirmDialog open danger={dialog === 'resolve'} title={match ? '核对受理编号' : cancel ? '取消继续申请' : '确认网易未受理'}
        consequence={match ? '以网易官网核实的申请号为准，重新核对「' + op.item_name + '」的资源中心申请。' : cancel
          ? '停止继续提交「' + op.item_name + '」的这笔申请，官网记录保持不变。'
          : '我已在网易官网核实「' + op.item_name + '」未受理，回查仍无匹配记录时释放本地占位。'}
        confirmLabel={match ? '回查并核对' : cancel ? '停止申请' : '再次回查并解除占位'} pending={update.isPending} error={error}
        onCancel={() => { setDialog(null); setInvalid(false); setReceipt(''); update.reset() }} onConfirm={() => {
          if (match && !/^[a-zA-Z0-9_-]{1,100}$/.test(receipt.trim())) { setInvalid(true); return }
          update.mutate(dialog)
        }}>
        <div className="text-sm text-ink2 tabular-nums">{daySpan(op.start_time)} · {op.item_id}</div>
        {match && <FormField label="官网受理的申请号" className="mt-3" error={invalid ? '请填写正确的申请号' : null}>
          {(aria) => <Input {...aria} value={receipt} disabled={update.isPending} onChange={(e) => { setInvalid(false); setReceipt(e.target.value) }} />}
        </FormField>}
      </ConfirmDialog>}
    </li>
  )
}
