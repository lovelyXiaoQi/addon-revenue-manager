import { useMutation, useQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { useState } from 'react'

import { applicationImage, fetchApplicationReview, submitPromotion } from '@/api/endpoints/promotions'
import { errorMessage, isApiError, isReauthCancelled } from '@/api/http'
import { StateLine } from '@/components/app/empty-state'
import { FormError } from '@/components/app/form-field'
import { StatusTag } from '@/components/app/status-tag'
import { GuardedDialog } from '@/components/app/unsaved-guard'
import { useDialogForm } from '@/components/app/use-unsaved-guard'
import { DialogStepHeight } from '@/components/motion/dialog-step'
import { Button } from '@/components/ui/button'
import { DialogBody, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { formatDateTime } from '@/lib/format'
import type { ApplicationReview, PromotionOperation, ReviewTarget } from '@/types/promotions'

import { approvalFor, countdown } from './application-model'
import { WorkName } from './promotion-shared'
import { daySpan } from './promotions-model'
import { useNow } from './use-now'

type Props = {
  account: number
  target: ReviewTarget
  close: () => void
  submitted: (op: PromotionOperation) => void
  refreshProgress: () => void
  refreshSchedule: () => void
}

export function ApplicationDialog(props: Props) {
  const { account, target, close } = props
  const query = useQuery({
    queryKey: ['promotions', 'review', account, target],
    queryFn: ({ signal }) => fetchApplicationReview(account, target, signal),
    retry: false, gcTime: 0, refetchOnMount: 'always', refetchOnWindowFocus: false, refetchOnReconnect: false, meta: { quiet: true },
  })
  const staleSlot = 'scheduled_at' in target && isApiError(query.error) && query.error.status === 409
  const ready = query.data && !query.isFetching && !query.isError ? query.data : null
  // 换步（核对中 → 核对单 → 出错；过期后「重新核对」回到核对中、换一张新的核对单）时对话框高度平滑过渡。提交中、提交失败还在同一步。
  const step = ready ? 'review:' + ready.ticket : query.isError ? 'error' : 'checking'
  return (
    <GuardedDialog open onClose={close}>
      <DialogContent className="max-w-3xl" initialFocus={false}>
        <DialogStepHeight step={step}>
          {ready
            ? <ReviewForm key={ready.ticket} {...props} review={ready} recheck={() => void query.refetch()} />
            : <>
              <DialogHeader><DialogTitle>{titleOf(target)}</DialogTitle></DialogHeader>
              <DialogBody>
                {query.isError ? <StateLine kind="error">{errorMessage(query.error)}</StateLine>
                  : <StateLine kind="loading">正在核对网易记录、组件资格和素材版本…</StateLine>}
              </DialogBody>
              <DialogFooter>
                <Button onClick={close}>关闭</Button>
                {staleSlot ? <Button variant="primary" onClick={() => { close(); props.refreshSchedule() }}>返回并刷新排期</Button>
                  : query.isError && <Button onClick={() => void query.refetch()}>重新核对</Button>}
              </DialogFooter>
            </>}
        </DialogStepHeight>
      </DialogContent>
    </GuardedDialog>
  )
}

// 名单行、时段卡片进来的是同一个真实提交动作，都叫「立即申请」；只有原时段没发出去重来的叫「重新申请」。
function titleOf(target: ReviewTarget) {
  if ('operation_id' in target) return '再次确认推广位申请'
  return 'retry_operation_id' in target && target.retry_operation_id ? '重新申请推广位' : '立即申请推广位'
}

// 核对单 10 分钟有效：底栏倒计时，少于 2 分变警告色；过期后主按钮换成「重新核对」，拿一张新的核对单，两个勾重新打（不沿用旧的勾选）。
function ReviewForm({ account, target, review: r, close, submitted, refreshProgress, refreshSchedule, recheck }: Props & { review: ApplicationReview; recheck: () => void }) {
  const [confirmed, setConfirmed] = useState(false)
  const [noticed, setNoticed] = useState(false)
  const [image, setImage] = useState<'loading' | 'ready' | 'error'>('loading')
  const now = useNow()
  const left = countdown(r.expires_at, now)
  const expired = left.expired
  const send = useMutation({
    mutationFn: () => submitPromotion(account, approvalFor(r, confirmed, noticed)),
    retry: false, meta: { quiet: true },
    onSuccess: submitted,
    onError: (e) => { if (!isReauthCancelled(e)) refreshProgress() },
  })
  useDialogForm({ busy: send.isPending, dirty: false })
  const repeat = 'operation_id' in target
  const immediate = 'scheduled_at' in target
  const retry = immediate && !!target.retry_operation_id
  const warning = !!(r.recent_tip || r.repeat_tip)
  const fields = [
    { label: '模组特色', value: r.feature }, { label: '联动或活动', value: r.activity },
    { label: '更新说明', value: r.update }, { label: '补充说明', value: r.extra },
  ]
  const mismatch = r.account_id !== account || !!r.repeat_tip !== repeat ||
    (!repeat && (immediate ? r.scheduled_at !== target.scheduled_at : !!r.scheduled_at)) ||
    (!('operation_id' in target) && (target.component_id !== r.component_id || target.version !== r.version || target.start_time !== r.start_time))
  const error = mismatch ? '核对单与所选组件或展示周不一致' : image === 'error' ? '宣传图加载失败，请重新核对'
    : expired ? '核对单已过期' : send.isError && !isReauthCancelled(send.error) ? errorMessage(send.error) : null
  const disabled = !confirmed || (warning && !noticed) || !!error || image !== 'ready' || send.isPending
  const staleSlot = immediate && (mismatch || (isApiError(send.error) && send.error.status === 409))
  return (
    <>
      <DialogHeader>
        <DialogTitle>{titleOf(target)}</DialogTitle>
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-ink2">
          <span className="break-all font-medium text-ink">{r.label}</span>
          <span>手机版 · 资源中心</span>
          <StatusTag tone="neutral">普通申请</StatusTag>
        </div>
      </DialogHeader>
      <DialogBody className="flex flex-col gap-4">
        {!!r.scheduled_at && <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm">
          <StatusTag tone="warn">原定 {formatDateTime(r.scheduled_at)}（北京时间）</StatusTag>
          <span>{repeat ? '继续核对这笔手动申请。' : retry ? '上次没有发出申请。确认后将重新上传宣传图并提交这一件。' : '只提交这一件，原时段不再自动执行。'}</span>
        </div>}
        <div className="flex flex-wrap justify-between gap-2 rounded-md bg-side px-3 py-2 text-sm text-ink2 tabular-nums">
          <span>展示周　<b className="font-medium text-ink">{daySpan(r.start_time)}</b></span>
          <span>两端已申请 {r.used} / {r.weekly_cap} 件</span>
        </div>
        <div className="grid min-w-0 gap-4 sm:grid-cols-2">
          <div className="min-w-0">
            <img src={applicationImage(r)} alt="本次申请宣传图" className="aspect-[940/450] w-full rounded-md border border-line bg-side object-contain"
              onLoad={() => setImage('ready')} onError={() => setImage('error')} />
            <div className="mt-1 flex items-center justify-between gap-2">
              <WorkName row={r} />
              <span className="shrink-0 text-sm text-ink3">素材 v{r.version}</span>
            </div>
          </div>
          <dl className="flex min-w-0 flex-col gap-3">
            {fields.filter((f) => f.value).map((f) => <div key={f.label}>
              <dt className="text-xs text-ink3">{f.label}</dt>
              <dd className="mt-1 text-base wrap-anywhere whitespace-pre-wrap">{f.value}</dd>
            </div>)}
          </dl>
        </div>
        {warning && <div className="flex flex-col gap-2 rounded-md bg-warnbg p-3 text-sm text-warn">
          {r.recent_tip && <div className="break-all whitespace-pre-wrap">{r.recent_tip}</div>}
          {r.repeat_tip && <div className="break-all whitespace-pre-wrap">{r.repeat_tip}</div>}
          <label className="flex items-start gap-2 text-ink">
            <input className="mt-0.5" type="checkbox" disabled={send.isPending} checked={noticed} onChange={(e) => setNoticed(e.target.checked)} />
            已阅读网易提示，仍要申请
          </label>
        </div>}
        <label className="flex items-start gap-2 border-t border-line pt-3 text-base">
          <input className="mt-0.5" type="checkbox" disabled={send.isPending} checked={confirmed} onChange={(e) => setConfirmed(e.target.checked)} />
          {repeat ? '已核对原图文和展示周，同意继续提交这笔申请。' : '已核对账号、展示周和图文，同意向网易提交并使用 1 个申请名额。'}
        </label>
      </DialogBody>
      <DialogFooter>
        {error ? <FormError className="mr-auto" message={error} />
          : <span className={cn('mr-auto text-xs tabular-nums max-sm:w-full', left.tone === 'warn' ? 'text-warn' : 'text-ink3')}
            title={'有效至 ' + formatDateTime(r.expires_at) + '（北京时间）'}>核对单{left.text}</span>}
        <Button disabled={send.isPending} onClick={close}>{repeat ? '暂不确认' : '取消'}</Button>
        {staleSlot && !send.isPending
          ? <Button variant="primary" onClick={() => { close(); refreshSchedule() }}>返回并刷新排期</Button>
          : expired && !send.isPending
            ? <Button variant="primary" onClick={recheck}>重新核对</Button>
            : <Button variant="primary" disabled={disabled} loading={send.isPending} onClick={() => send.mutate()}>
              {repeat ? '确认继续申请' : retry ? '确认重新申请' : '确认立即申请'}
            </Button>}
      </DialogFooter>
    </>
  )
}
