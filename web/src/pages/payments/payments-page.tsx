import { Plus } from 'lucide-react'
import { Suspense, useCallback, useState } from 'react'
import { useSearchParams } from 'react-router'

import { useAccess } from '@/app/access'
import { TopbarActions } from '@/app/shell/topbar-slots'
import { PageContent } from '@/components/app/page'
import { Button } from '@/components/ui/button'
import type { Payment } from '@/types/payments'

import { MyBalanceSkeleton, MyBalanceStrip, TeamBalancesPanel, TeamBalancesSkeleton } from './balances-panel'
import { DeletePaymentDialog } from './delete-payment-dialog'
import { PaymentDialog } from './payment-dialog'
import { readPaymentsView, writePaymentsView, type PaymentsView } from './payments-model'
import { RecordsPanel } from './records-panel'

/**
 * 打款记录：上面是成员结余（只能看自己的人是「我的结余」），下面是打款记录（按成员、年份筛选，分页）。
 * 管理打款的人可以记一笔、删一笔。地址里的 ?member= 是总览「待处理」链过来的：进来就按这位成员筛好，
 * 「记一笔打款」也默认选好他。只能看自己的人不按成员筛（接口只给他自己的），?member= 对他不起作用。
 */
export function PaymentsPage() {
  const can = useAccess()
  const [params, setParams] = useSearchParams()
  const view = readPaymentsView(params)
  const own = !can('paymentsAll')
  const manage = can('managePayments')
  const member = own ? null : view.member
  const [paying, setPaying] = useState<{ open: boolean; member: number | null }>({ open: false, member: null })
  const [deleting, setDeleting] = useState<Payment | null>(null)

  const update = useCallback(
    (change: Partial<PaymentsView>) =>
      setParams((prev) => writePaymentsView(prev, change), { replace: true, preventScrollReset: true }),
    [setParams],
  )
  const pay = (memberId: number | null) => setPaying({ open: true, member: memberId })

  return (
    <PageContent>
      {manage && (
        <TopbarActions>
          <Button variant="primary" onClick={() => pay(member)}>
            <Plus aria-hidden />
            记一笔打款
          </Button>
        </TopbarActions>
      )}
      {can('balanceAll') ? (
        <Suspense fallback={<TeamBalancesSkeleton />}>
          <TeamBalancesPanel
            selected={member}
            onFilter={(id) => update({ member: member === id ? null : id })}
            onPay={manage ? pay : null}
          />
        </Suspense>
      ) : (
        can('balanceAny') && (
          <Suspense fallback={<MyBalanceSkeleton />}>
            <MyBalanceStrip />
          </Suspense>
        )
      )}
      <RecordsPanel
        view={{ ...view, member }}
        own={own}
        onChange={update}
        onDelete={manage ? setDeleting : null}
        adding={paying.open}
        removing={deleting?.id ?? null}
      />
      {manage && (
        <>
          <PaymentDialog
            open={paying.open}
            defaultMember={paying.member}
            onOpenChange={(open) => setPaying((p) => ({ ...p, open }))}
          />
          <DeletePaymentDialog payment={deleting} onClose={() => setDeleting(null)} />
        </>
      )}
    </PageContent>
  )
}
