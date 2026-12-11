import { useQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { useState } from 'react'
import { toast } from 'sonner'

import { errorMessage, errorReasonsOf, isApiError } from '@/api/http'
import { componentsQuery } from '@/api/queries/components'
import { useDeleteMember } from '@/api/queries/members'
import { useAccess } from '@/app/access'
import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { Button } from '@/components/ui/button'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import type { Member } from '@/types/members'

import { memberBlockerLabels, memberComponents, memberDeletedText, memberDeletePlan } from './members-model'

/**
 * 不能删的成员的「删除」：灰着，悬停、聚焦或点一下列出原因（短词）。这样的成员仍然可以停用。
 */
export function BlockedDelete({
  name,
  reasons,
  size = 'xs',
  variant = 'ghost',
  className,
}: {
  name: string
  reasons: readonly string[]
  size?: 'xs' | 'md'
  variant?: 'ghost' | 'danger'
  className?: string
}) {
  const [open, setOpen] = useState(false)
  const labels = memberBlockerLabels(reasons)
  return (
    <Tooltip open={open} onOpenChange={setOpen}>
      <TooltipTrigger
        closeOnClick={false}
        render={
          <Button
            size={size}
            variant={variant}
            aria-disabled="true"
            aria-label={`删除${name}：不可用，${labels.join('、')}`}
            className={cn('cursor-default opacity-50', variant === 'ghost' ? 'hover:bg-transparent hover:text-ink2' : 'hover:bg-surf', className)}
            // 点它只会打开（悬停已经打开时不要又关上）；移开或 Esc 收起
            onClick={() => setOpen(true)}
          />
        }
      >
        删除
      </TooltipTrigger>
      <TooltipContent>{labels.join('、')}</TooltipContent>
    </Tooltip>
  )
}

/**
 * 删除一位成员（要 members.manage，只有 can_delete 为真的才打开）：确认框写解除几个账号的绑定、几个组件不再有负责人；
 * 成功后提示里带出解除了绑定的账号。列表过期（这期间他进了分成比例、记了打款）时服务端 409 member_in_use，原因按 reasons 写成短词。
 * bound：绑定到他的平台账号个数（不知道时为 null）。
 */
export function DeleteMemberDialog({
  member,
  bound,
  onClose,
  onDeleted,
}: {
  member: Member | null
  bound: number | null
  onClose: () => void
  onDeleted?: () => void
}) {
  const can = useAccess()
  const [error, setError] = useState<string | null>(null)
  // 关的动画期间 member 已经是 null，内容沿用最后一位
  const [shown, setShown] = useState<Member | null>(member)
  if (member && member !== shown) setShown(member)
  const m = member ?? shown
  const components = useQuery({ ...componentsQuery(), enabled: member !== null && can('components') })
  const owned = m && components.data ? memberComponents(components.data, m.id).filter((r) => r.owner).length : 0
  const remove = useDeleteMember({
    onError: (e) => {
      const reasons = errorReasonsOf(e)
      setError(isApiError(e) && e.code === 'member_in_use' && reasons.length > 0 ? `不能删除：${memberBlockerLabels(reasons).join('、')}` : errorMessage(e, '删除失败'))
    },
  })
  const plan = memberDeletePlan(m?.name ?? '', bound ?? 0, owned)
  return (
    <ConfirmDialog
      open={member !== null}
      title={plan.title}
      consequence={plan.consequence}
      confirmLabel="删除"
      danger
      pending={remove.isPending}
      error={error}
      onCancel={() => {
        setError(null)
        onClose()
      }}
      onConfirm={() => {
        if (!m) return
        setError(null)
        const name = m.name
        remove.mutate(m.id, {
          onSuccess: (result) => {
            toast.success(memberDeletedText(name, result))
            onClose()
            onDeleted?.()
          },
        })
      }}
    />
  )
}
