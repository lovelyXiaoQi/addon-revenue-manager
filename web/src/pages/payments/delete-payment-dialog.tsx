import { useState } from 'react'
import { toast } from 'sonner'

import { errorMessage } from '@/api/http'
import { useDeletePayment } from '@/api/queries/payments'
import { StatusTag } from '@/components/app/status-tag'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogBody,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { formatDateTime, formatFen, formatWeekday, formatYuan } from '@/lib/format'
import type { Payment } from '@/types/payments'

import { deletePaymentEffect } from './payments-model'

type DeletePaymentDialogProps = {
  /** 要删的那一笔；null 时对话框关着。 */
  payment: Payment | null
  onClose: () => void
}

/**
 * 删除一笔打款（需要 payments.manage）：列出这一笔是什么，一句话写删了以后结余往哪个方向变多少（删冲正是减少），
 * 再让人确认。失败时对话框不关，错误写在里面。
 */
export function DeletePaymentDialog({ payment, onClose }: DeletePaymentDialogProps) {
  const [error, setError] = useState<string | null>(null)
  // 关的动画期间 payment 已经是 null，内容沿用最后一笔
  const [shown, setShown] = useState<Payment | null>(payment)
  if (payment && payment !== shown) setShown(payment)
  const remove = useDeletePayment({ onError: (e) => setError(errorMessage(e, '删除失败')) })
  const p = payment ?? shown

  const confirm = () => {
    if (!p || remove.isPending) return
    setError(null)
    remove.mutate(p.id, {
      onSuccess: () => {
        toast.success(`已删除 ${p.payment_date} ${p.member_name} ${formatFen(p.amount_fen)}`)
        onClose()
      },
    })
  }

  return (
    <Dialog
      open={payment !== null}
      onOpenChange={(next) => {
        if (next || remove.isPending) return
        setError(null)
        onClose()
      }}
    >
      <DialogContent compact>
        {p && (
          <>
            <DialogHeader>
              <DialogTitle>删除打款记录</DialogTitle>
              <DialogDescription>{deletePaymentEffect(p)}</DialogDescription>
            </DialogHeader>
            <DialogBody className="flex flex-col gap-3">
              <dl className="grid grid-cols-[auto_1fr] gap-x-5 gap-y-1.5 rounded-md border border-line bg-bg px-(--panel-x) py-2.5 text-sm">
                <dt className="text-ink3">成员</dt>
                <dd className="font-medium text-ink">{p.member_name}</dd>
                <dt className="text-ink3">类型</dt>
                <dd>{p.amount_fen < 0 ? <StatusTag tone="warn">冲正</StatusTag> : '打款'}</dd>
                <dt className="text-ink3">税前（元）</dt>
                <dd className={`font-semibold tabular-nums ${p.amount_fen < 0 ? 'text-bad' : 'text-ink'}`}>{formatYuan(p.amount_fen)}</dd>
                {p.post_tax_fen !== null && (
                  <>
                    <dt className="text-ink3">税后（元）</dt>
                    <dd className="tabular-nums text-ink">{formatYuan(p.post_tax_fen)}</dd>
                  </>
                )}
                <dt className="text-ink3">打款日期</dt>
                <dd className="tabular-nums text-ink">
                  {p.payment_date}
                  <span className="ml-1.5 text-ink3">{formatWeekday(p.payment_date)}</span>
                </dd>
                {p.notes && (
                  <>
                    <dt className="text-ink3">备注</dt>
                    <dd className="break-words text-ink">{p.notes}</dd>
                  </>
                )}
                <dt className="text-ink3">记录于</dt>
                <dd className="tabular-nums text-ink2">{formatDateTime(p.created_at)}</dd>
              </dl>
              {error && (
                <p role="alert" className="text-sm text-bad">
                  {error}
                </p>
              )}
            </DialogBody>
            <DialogFooter>
              <DialogClose render={<Button disabled={remove.isPending} />}>取消</DialogClose>
              <Button variant="danger" loading={remove.isPending} onClick={confirm}>
                删除记录
              </Button>
            </DialogFooter>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}
