import { useId, useState } from 'react'
import { toast } from 'sonner'

import { useDeleteAdminRole } from '@/api/queries/admin'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import type { AdminRole } from '@/types/admin'

import { countFullAdmins, roleChangeImpact, roleEditability } from './roles-model'
import { ImpactList, type RoleContext } from './roles-editor'
import { AdminProblem } from './users-actions'
import { adminErrorOf } from './users-errors'
import type { AdminErrorView } from './users-model'

function DeleteBody({ role, ctx, onClose, onBusy }: { role: AdminRole; ctx: RoleContext; onClose: () => void; onBusy: (b: boolean) => void }) {
  const [problem, setProblem] = useState<AdminErrorView | null>(null)
  const [understood, setUnderstood] = useState(false)
  const checkboxId = useId()
  const remove = useDeleteAdminRole({ onError: (error) => setProblem(adminErrorOf(error, '删除失败')) })
  const keys = ctx.registry.map((n) => n.key)
  const holders = ctx.users ? ctx.users.filter((u) => u.roles.some((r) => r.id === role.id)) : null
  const editability = roleEditability(role, ctx.actor, ctx.canManage, holders, ctx.registry)
  const impact = ctx.users ? roleChangeImpact(role.id, null, ctx.users, ctx.roles, ctx.registry) : null
  const lastAdmin = ctx.users ? countFullAdmins(ctx.users, ctx.roles, keys) > 0 && countFullAdmins(ctx.users, ctx.roles, keys, { roleId: role.id, nodes: null }) === 0 : false
  const gainedSomewhere = impact?.some((i) => i.gained.length > 0) ?? false
  const blocked = !editability.remove || lastAdmin
  const needsAck = role.user_count > 0

  const confirm = () => {
    if (remove.isPending || blocked || (needsAck && !understood)) return
    setProblem(null)
    onBusy(true)
    remove.mutate(role.id, {
      onSuccess: () => {
        toast.success(`已删除角色「${role.display_name}」`)
        onClose()
      },
      onSettled: () => onBusy(false),
    })
  }

  return (
    <>
      <DialogHeader>
        <DialogTitle>删除角色「{role.display_name}」</DialogTitle>
        <DialogDescription>
          {role.user_count > 0
            ? `将删除「${role.display_name}」并从 ${role.user_count} 个账号移除此角色，权限在下次操作时生效。`
            : `将删除「${role.display_name}」。`}
        </DialogDescription>
      </DialogHeader>
      <DialogBody className="flex flex-col gap-3">
        {!editability.remove &&
          editability.reasons.map((reason) => (
            <p key={reason} role="alert" className="rounded-md bg-badbg px-3 py-1.5 text-sm text-bad">
              {reason}
            </p>
          ))}
        {impact && impact.length > 0 && <ImpactList impact={impact} registry={ctx.registry} />}
        {gainedSomewhere && (
          <p className="text-sm text-warn">
            <Badge tone="warn" className="mr-2">
              权限增加
            </Badge>
            否定写法随角色移除
          </p>
        )}
        {lastAdmin && (
          <p role="alert" className="rounded-md bg-badbg px-3 py-1.5 text-sm text-bad">
            删除后没有全权限的启用账号
          </p>
        )}
        {needsAck && !blocked && (
          <label htmlFor={checkboxId} className="flex items-center gap-2 text-sm text-ink select-none">
            <input
              id={checkboxId}
              type="checkbox"
              checked={understood}
              onChange={(event) => setUnderstood(event.target.checked)}
              className="size-4 shrink-0 accent-acc"
            />
            从 {role.user_count} 个账号移除
          </label>
        )}
        <AdminProblem problem={problem} />
      </DialogBody>
      <DialogFooter>
        <Button onClick={onClose} disabled={remove.isPending}>
          取消
        </Button>
        <Button variant="danger" loading={remove.isPending} disabled={blocked || (needsAck && !understood)} onClick={confirm}>
          删除角色
        </Button>
      </DialogFooter>
    </>
  )
}

/** 删除角色：一句后果，持有者的权限增减列成表；有人持有时要多勾一下确认。系统角色不能删。 */
export function DeleteRoleDialog({ role, ctx, onClose }: { role: AdminRole | null; ctx: RoleContext; onClose: () => void }) {
  const [shown, setShown] = useState<AdminRole | null>(role)
  if (role && role !== shown) setShown(role)
  const [busy, setBusy] = useState(false)
  const close = () => {
    setBusy(false)
    onClose()
  }
  return (
    <Dialog open={role !== null} onOpenChange={(next) => !next && !busy && close()} disablePointerDismissal={busy}>
      <DialogContent className="max-w-lg" showCloseButton={!busy}>
        {shown && <DeleteBody key={shown.id} role={shown} ctx={ctx} onClose={close} onBusy={setBusy} />}
      </DialogContent>
    </Dialog>
  )
}
