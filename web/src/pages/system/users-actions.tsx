import { useId, useState } from 'react'
import { toast } from 'sonner'

import {
  useAdminUserTokens,
  useDeleteAdminUser,
  useResetAdminUserPassword,
  useResetAdminUserTotp,
  useRevokeAdminUserSessions,
  useUnlockAdminUser,
  useUpdateAdminUser,
} from '@/api/queries/admin'
import { IconAlert } from '@/components/app/icons'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog, DialogBody, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import type { AdminUser } from '@/types/admin'

import { activeCount } from '@/pages/account/token-model'

import { TempPasswordPanel } from './users-temp-password'
import { adminErrorOf } from './users-errors'
import { actionPlan, userDeletedText, type AdminErrorView, type Availability, type ConfirmAction } from './users-model'

export type ActionTarget = { action: ConfirmAction; user: AdminUser; availability: Availability }

/** 服务端拒绝的一行：原话加规则的短名字（防提权、自己的账号、最后一个全权限账号……）。 */
export function AdminProblem({ problem }: { problem: AdminErrorView | null }) {
  // 一直在页面上的提示区（空的时候不占地方）：内容一变读屏就会读
  return (
    <div role="alert">
      {problem && (
        <p className="mt-3 flex items-start gap-2 rounded-md bg-badbg px-3 py-2 text-sm text-bad">
          <IconAlert className="mt-0.5 size-3.5 shrink-0" />
          <span className="min-w-0 break-words">{problem.detail}</span>
          {problem.rule && (
            <Badge tone="bad" className="ml-auto shrink-0">
              {problem.rule}
            </Badge>
          )}
        </p>
      )}
    </div>
  )
}

const DONE: Record<Exclude<ConfirmAction, 'resetPassword' | 'delete'>, (name: string) => string> = {
  resetTotp: (n) => `已重置「${n}」的双因素身份认证`,
  unlock: (n) => `已解锁「${n}」`,
  revokeSessions: (n) => `「${n}」已全部退出`,
  deactivate: (n) => `已停用「${n}」`,
  activate: (n) => `已启用「${n}」`,
}

/** onBusy：正在请求、或者正显示临时密码（还没确认交出去），这时对话框不能随手关掉。 */
function ConfirmBody({ target, onClose, onBusy }: { target: ActionTarget; onClose: () => void; onBusy: (busy: boolean) => void }) {
  const { action, user } = target
  // 有效的访问令牌个数（会一并吊销的操作写进后果）；没读到时不写
  const tokens = useAdminUserTokens(user.id)
  const plan = actionPlan(action, user, tokens.data ? activeCount(tokens.data) : 0)
  const [problem, setProblem] = useState<AdminErrorView | null>(null)
  const [password, setPassword] = useState<string | null>(null)
  const descId = useId()
  const onError = (error: unknown) => setProblem(adminErrorOf(error, '操作失败'))
  const reset = useResetAdminUserPassword({ onError })
  const resetTotp = useResetAdminUserTotp({ onError })
  const unlock = useUnlockAdminUser({ onError })
  const revoke = useRevokeAdminUserSessions({ onError })
  const update = useUpdateAdminUser({ onError })
  const remove = useDeleteAdminUser({ onError })
  const pending = reset.isPending || resetTotp.isPending || unlock.isPending || revoke.isPending || update.isPending || remove.isPending

  if (password !== null) {
    return <TempPasswordPanel user={user} password={password} reason="reset" onDone={onClose} />
  }

  const finished = () => {
    if (action !== 'resetPassword' && action !== 'delete') toast.success(DONE[action](user.display_name))
    onClose()
  }
  const settle = { onSettled: () => onBusy(false) }

  const confirm = () => {
    if (pending || !target.availability.ok) return
    setProblem(null)
    onBusy(true)
    switch (action) {
      case 'resetPassword':
        reset.mutate(user.id, {
          onSuccess: (result) => {
            // 临时密码只放进这个对话框自己的状态；变更的结果立即清掉，不在缓存里多留。
            // 显示密码期间对话框保持「忙」，确认交出去之后才能关
            setPassword(result.temp_password)
            reset.reset()
          },
          onError: () => onBusy(false),
        })
        return
      case 'resetTotp':
        resetTotp.mutate(user.id, { ...settle, onSuccess: finished })
        return
      case 'unlock':
        unlock.mutate(user.id, { ...settle, onSuccess: finished })
        return
      case 'revokeSessions':
        revoke.mutate(user.id, { ...settle, onSuccess: finished })
        return
      case 'deactivate':
      case 'activate':
        update.mutate({ id: user.id, patch: { is_active: action === 'activate' } }, { ...settle, onSuccess: finished })
        return
      case 'delete':
        remove.mutate(user.id, {
          ...settle,
          onSuccess: (result) => {
            toast.success(userDeletedText(result))
            onClose()
          },
        })
    }
  }

  const blocked = target.availability.ok ? null : target.availability.reason
  return (
    <>
      <DialogHeader>
        <DialogTitle>{plan.title}</DialogTitle>
        <DialogDescription id={descId}>{plan.consequence}</DialogDescription>
      </DialogHeader>
      {(blocked || problem) && (
        <DialogBody className="pt-0">
          {blocked && <AdminProblem problem={{ rule: null, detail: blocked, field: null }} />}
          <AdminProblem problem={problem} />
        </DialogBody>
      )}
      <DialogFooter>
        <Button onClick={onClose} disabled={pending}>
          取消
        </Button>
        <Button variant={plan.danger ? 'danger' : 'primary'} loading={pending} disabled={blocked !== null} onClick={confirm} aria-describedby={descId}>
          {plan.confirm}
        </Button>
      </DialogFooter>
    </>
  )
}

/**
 * 有后果的账号操作：标题写动词和对象，一句后果（会话、已识别浏览器分别计数），确认了才做。
 * 重置密码成功后，同一个对话框里接着显示临时密码，确认交给对方之后才能关。
 */
export function UserActionDialog({ target, onClose }: { target: ActionTarget | null; onClose: () => void }) {
  const [shown, setShown] = useState<ActionTarget | null>(target)
  if (target && target !== shown) setShown(target)
  // 正在请求、或者临时密码还没确认交出去时，不让点遮罩、按 Esc、点「关闭」关掉
  const [busy, setBusy] = useState(false)
  const close = () => {
    setBusy(false)
    onClose()
  }
  return (
    <Dialog open={target !== null} onOpenChange={(next) => !next && !busy && close()} disablePointerDismissal={busy}>
      <DialogContent compact className="max-w-md" showCloseButton={!busy}>
        {shown && <ConfirmBody key={`${shown.action}-${shown.user.id}`} target={shown} onClose={close} onBusy={setBusy} />}
      </DialogContent>
    </Dialog>
  )
}
