import { useRef, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { errorMessage, isApiError } from '@/api/http'
import { useClearNeteaseCredentials, useCreateNeteaseAccount, useUpdateNeteaseAccount } from '@/api/queries/system'
import { ConfirmDialog as Confirm } from '@/components/app/confirm-dialog'
import { Button } from '@/components/ui/button'
import {
  DialogBody,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { GuardedDialog } from '@/components/app/unsaved-guard'
import { useDialogForm } from '@/components/app/use-unsaved-guard'
import { Input } from '@/components/ui/input'
import { FIELD_INPUT_CLASS, FormField } from '@/pages/account/form-field'
import type { NeteaseAccount } from '@/types/system'

import { confirmConsequence, labelProblem, nextSortOrder } from './accounts-model'
import { ProblemBox } from './accounts-parts'

// ───────────────────────── 新建、改名 ─────────────────────────

export type LabelTarget = { mode: 'create' } | { mode: 'rename'; account: NeteaseAccount }

/** 服务端的名称错误（不合规、重名）写在框下面，其余写在按钮上面。 */
function labelError(error: unknown): { field: boolean; message: string } {
  const field = isApiError(error) && (error.code === 'bad_label' || error.code === 'label_exists')
  return { field, message: errorMessage(error, '保存失败') }
}

function LabelForm({
  target,
  accounts,
  onDone,
  onCancel,
}: {
  target: LabelTarget
  accounts: readonly NeteaseAccount[]
  onDone: (account: NeteaseAccount) => void
  onCancel: () => void
}) {
  const renaming = target.mode === 'rename'
  const [label, setLabel] = useState(renaming ? target.account.label : '')
  const [problem, setProblem] = useState<{ field: boolean; message: string } | null>(null)
  const input = useRef<HTMLInputElement>(null)
  const onError = (error: unknown) => {
    const p = labelError(error)
    setProblem(p)
    if (p.field) input.current?.select()
  }
  const create = useCreateNeteaseAccount({ onError })
  const rename = useUpdateNeteaseAccount({ onError })
  const pending = create.isPending || rename.isPending
  const { requestClose } = useDialogForm({ dirty: label !== (renaming ? target.account.label : ''), busy: pending })

  const submit = (event: React.FormEvent) => {
    event.preventDefault()
    if (pending) return
    const local = labelProblem(label, accounts, renaming ? target.account.id : null)
    if (local) {
      setProblem({ field: true, message: local })
      input.current?.focus()
      return
    }
    setProblem(null)
    const next = label.trim()
    if (renaming) {
      if (next === target.account.label) {
        onCancel()
        return
      }
      rename.mutate({ id: target.account.id, patch: { label: next } }, { onSuccess: onDone })
    } else {
      create.mutate({ label: next, sort_order: nextSortOrder(accounts) }, { onSuccess: onDone })
    }
  }

  return (
    <form noValidate onSubmit={submit} className="contents">
      <DialogHeader>
        <DialogTitle>{renaming ? `改名「${target.account.label}」` : '新建网易账号'}</DialogTitle>
      </DialogHeader>
      <DialogBody>
        <FormField label="名称" error={problem?.field ? problem.message : null}>
          {(aria) => (
            <Input
              {...aria}
              ref={input}
              value={label}
              autoComplete="off"
              autoFocus
              readOnly={pending}
              onChange={(event) => {
                setLabel(event.target.value)
                if (problem?.field) setProblem(null)
              }}
              className={FIELD_INPUT_CLASS}
            />
          )}
        </FormField>
        <ProblemBox message={problem && !problem.field ? problem.message : null} />
      </DialogBody>
      <DialogFooter>
        <Button onClick={requestClose} disabled={pending}>
          取消
        </Button>
        <Button type="submit" variant="primary" loading={pending}>
          {renaming ? '保存' : '新建'}
        </Button>
      </DialogFooter>
    </form>
  )
}

/** 新建账号、改名（失败时对话框不关，输入的内容留着，错误写在对应的地方）。 */
export function LabelDialog({
  target,
  accounts,
  onClose,
}: {
  target: LabelTarget | null
  accounts: readonly NeteaseAccount[]
  onClose: () => void
}) {
  const [shown, setShown] = useState<LabelTarget | null>(target)
  if (target && target !== shown) setShown(target)
  const done = (account: NeteaseAccount) => {
    toast.success(shown?.mode === 'rename' ? `已改名为「${account.label}」` : `已新建「${account.label}」`)
    onClose()
  }
  return (
    <GuardedDialog open={target !== null} onClose={onClose}>
      <DialogContent>
        {shown && (
          <LabelForm
            key={shown.mode === 'rename' ? shown.account.id : 'create'}
            target={shown}
            accounts={accounts}
            onDone={done}
            onCancel={onClose}
          />
        )}
      </DialogContent>
    </GuardedDialog>
  )
}

// ───────────────────────── 停用、清除凭据（要二次确认）─────────────────────────

export type ConfirmTarget = { kind: 'deactivate' | 'clear'; account: NeteaseAccount; components: number | null }

function ConfirmBody({ target, onClose }: { target: ConfirmTarget; onClose: () => void }) {
  const [problem, setProblem] = useState<string | null>(null)
  const onError = (error: unknown) => setProblem(errorMessage(error, '操作失败'))
  const update = useUpdateNeteaseAccount({ onError })
  const clear = useClearNeteaseCredentials({ onError })
  const { account } = target
  const deactivate = target.kind === 'deactivate'

  const confirm = () => {
    setProblem(null)
    if (deactivate) {
      update.mutate(
        { id: account.id, patch: { is_active: false } },
        {
          onSuccess: () => {
            toast.success(`已停用「${account.label}」`)
            onClose()
          },
        },
      )
    } else {
      clear.mutate(account.id, {
        onSuccess: () => {
          toast.success(`已清除「${account.label}」的凭据`)
          onClose()
        },
      })
    }
  }

  return (
    <Confirm
      open
      title={deactivate ? `停用「${account.label}」` : `清除「${account.label}」的凭据`}
      consequence={confirmConsequence(target.kind, account.label, target.components)}
      confirmLabel={deactivate ? '停用' : '清除凭据'}
      danger
      pending={update.isPending || clear.isPending}
      error={problem}
      onConfirm={confirm}
      onCancel={onClose}
    />
  )
}

/** 停用、清除凭据：一句后果，确认了才做。 */
export function ConfirmDialog({ target, onClose }: { target: ConfirmTarget | null; onClose: () => void }) {
  if (!target) return null
  return <ConfirmBody key={`${target.kind}-${target.account.id}`} target={target} onClose={onClose} />
}
