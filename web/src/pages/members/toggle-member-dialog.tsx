import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { Link } from 'react-router'
import { toast } from 'sonner'

import { errorMessage } from '@/api/http'
import { componentsQuery } from '@/api/queries/components'
import { balancesQuery, useUpdateMember } from '@/api/queries/members'
import { useAccess } from '@/app/access'
import { Num } from '@/components/app/num'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogBody,
  DialogClose,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { formatSharePercent } from '@/lib/format'
import type { Member } from '@/types/members'

import { memberComponents } from './members-model'

type ToggleMemberDialogProps = {
  /** 要停用或启用的成员；null 时对话框关着。 */
  member: Member | null
  onClose: () => void
}

/**
 * 停用 / 启用一位成员（需要 members.manage）。停用不删任何东西，也不改分成比例：
 * 停用前把会受影响的列成表——结余（还有余额的照样在结余和打款提醒里）、仍生效的比例（之后结算照样算进去，
 * 每个组件链到它的分成页）。服务端的规则见 routes_members.go。
 */
export function ToggleMemberDialog({ member, onClose }: ToggleMemberDialogProps) {
  const can = useAccess()
  const [error, setError] = useState<string | null>(null)
  // 关的动画期间 member 已经是 null，内容沿用最后一位
  const [shown, setShown] = useState<Member | null>(member)
  if (member && member !== shown) setShown(member)
  const m = member ?? shown
  const stopping = m?.is_active ?? true
  const components = useQuery({ ...componentsQuery(), enabled: member !== null && stopping && can('components') })
  const balances = useQuery({ ...balancesQuery(), enabled: member !== null && stopping && can('balanceAll') })
  const update = useUpdateMember({ onError: (e) => setError(errorMessage(e, '保存失败')) })

  const shares = m && components.data ? memberComponents(components.data, m.id).filter((r) => r.ratio_bps !== null) : []
  const balance = m ? balances.data?.find((b) => b.member_id === m.id) : undefined

  const confirm = () => {
    if (!m || update.isPending) return
    setError(null)
    update.mutate(
      { id: m.id, patch: { is_active: !m.is_active } },
      {
        onSuccess: (saved) => {
          toast.success(saved.is_active ? `已启用「${saved.name}」` : `已停用「${saved.name}」`)
          onClose()
        },
      },
    )
  }

  return (
    <Dialog
      open={member !== null}
      onOpenChange={(next) => {
        if (next || update.isPending) return
        setError(null)
        onClose()
      }}
    >
      <DialogContent compact>
        {m && (
          <>
            <DialogHeader>
              <DialogTitle>{stopping ? `停用「${m.name}」` : `启用「${m.name}」`}</DialogTitle>
            </DialogHeader>
            {(stopping || error) && (
              <DialogBody className="flex flex-col gap-3 text-sm text-ink">
                {stopping && (
                  <dl className="grid grid-cols-[max-content_minmax(0,1fr)] gap-x-4 gap-y-2">
                    {can('balanceAll') && (
                      <>
                        <dt className="text-ink3">结余（元）</dt>
                        <dd>
                          {balance ? (
                            <Num value={balance.balance_fen} kind="fen" negative="bad" className={balance.balance_fen === 0 ? 'text-ink3' : undefined} />
                          ) : balances.isPending ? (
                            <span className="text-ink3">…</span>
                          ) : (
                            <Num value={0} kind="fen" className="text-ink3" />
                          )}
                        </dd>
                      </>
                    )}
                    {can('components') && (
                      <>
                        <dt className="text-ink3">仍生效的比例</dt>
                        <dd className="flex flex-wrap gap-x-3 gap-y-1">
                          {components.isPending ? (
                            <span className="text-ink3">…</span>
                          ) : shares.length === 0 ? (
                            <span className="text-ink3">无</span>
                          ) : (
                            shares.map((r) => (
                              <Link
                                key={r.component.id}
                                to={`/components/${r.component.id}?tab=shares`}
                                className="text-link tabular-nums"
                                onClick={onClose}
                              >
                                {`${r.component.name || r.component.item_id} ${formatSharePercent(r.ratio_bps ?? 0)}`}
                              </Link>
                            ))
                          )}
                        </dd>
                      </>
                    )}
                  </dl>
                )}
                {error && (
                  <p role="alert" className="text-bad">
                    {error}
                  </p>
                )}
              </DialogBody>
            )}
            <DialogFooter>
              <DialogClose render={<Button disabled={update.isPending} />}>取消</DialogClose>
              <Button variant={stopping ? 'danger' : 'primary'} loading={update.isPending} onClick={confirm}>
                {stopping ? '停用' : '启用'}
              </Button>
            </DialogFooter>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}
