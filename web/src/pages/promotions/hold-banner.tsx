import { useMutation } from '@tanstack/react-query'
import { LoaderCircleIcon } from 'lucide-react'

import { promotionAction } from '@/api/endpoints/promotions'
import { errorMessage, isReauthCancelled } from '@/api/http'
import { IconAlert } from '@/components/app/icons'
import { Button } from '@/components/ui/button'
import { dayOf } from '@/lib/bjtime'
import { formatMonthDay } from '@/lib/format'
import type { PromotionOperation } from '@/types/promotions'

import { holdView, type AccountHold } from './application-model'

/**
 * 账号级横条：有一笔申请占着开发者账号时放在「排期与申请」最上面，一行写清是哪一件、哪一周、为什么停。
 * 结果不明时右边直接放只读的「回查网易记录」；解除占位（核实未受理）只在进度那一行，不放到这里。
 */
export function HoldBanner({ hold, submitted }: { hold: AccountHold; submitted: (op: PromotionOperation) => void }) {
  const { kind, op } = hold
  const view = holdView(hold)
  const check = useMutation({
    mutationFn: () => promotionAction(op.account_id, op.id, 'check'),
    retry: false, meta: { quiet: true }, onSuccess: submitted,
  })
  const error = check.isError && !isReauthCancelled(check.error) ? errorMessage(check.error) : null
  return (
    <section aria-label="申请占用账号" className="flex flex-wrap items-center gap-x-3 gap-y-1.5 rounded-md border border-warn/50 bg-warnbg/50 px-(--panel-x) py-2 text-sm">
      {kind === 'running'
        ? <LoaderCircleIcon aria-hidden className="size-4 shrink-0 animate-spin text-warn" />
        : <IconAlert aria-hidden className="size-4 shrink-0 text-warn" />}
      {/* 一段连续的文字：窄屏上自然换行，「·」不会孤零零挂在行尾。 */}
      <p className="min-w-0 flex-1 text-ink2">
        <b className="font-medium text-warn">{view.title}</b>
        {' ·\u00a0'}<span className="font-medium break-all text-ink">{op.item_name}</span>
        {' ·\u00a0'}<span className="whitespace-nowrap tabular-nums">{formatMonthDay(dayOf(op.start_time))} 周</span>
        {' ·\u00a0'}<span className="whitespace-nowrap">{view.detail}</span>
      </p>
      {error && <span role="alert" className="text-bad">{error}</span>}
      {kind === 'unknown' && <Button size="sm" className="ml-auto" loading={check.isPending} onClick={() => check.mutate()}>回查网易记录</Button>}
    </section>
  )
}
