import { useId, useRef, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { errorMessage, isApiError } from '@/api/http'
import { useCreateMember, useUpdateMember } from '@/api/queries/members'
import { GuardedDialog } from '@/components/app/unsaved-guard'
import { formChanged, useDialogForm } from '@/components/app/use-unsaved-guard'
import { Button } from '@/components/ui/button'
import {
  DialogBody,
  DialogClose,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input, UnitInput } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import type { Member } from '@/types/members'

import {
  MAX_CYCLE_DAYS,
  MAX_NAME_LENGTH,
  MIN_CYCLE_DAYS,
  checkMemberDraft,
  draftOf,
  memberPatchOf,
  type MemberDraft,
  type MemberDraftErrors,
} from './members-model'

type FormError = MemberDraftErrors & { form?: string }

/** 服务端的错误落到哪个格子：名称不对、重名 → 名称；周期不对 → 周期；其余写在底部。 */
function serverError(error: unknown): FormError {
  const message = errorMessage(error, '保存失败')
  if (isApiError(error) && (error.code === 'bad_name' || error.code === 'member_exists')) return { name: message }
  if (isApiError(error) && error.code === 'bad_cycle') return { cycle: message }
  return { form: message }
}

type MemberFormProps = {
  /** 要改的成员；null 是新建。 */
  member: Member | null
  /** 全部成员（查重名用）。 */
  members: readonly Member[]
  onDone: (member: Member) => void
}

function MemberForm({ member, members, onDone }: MemberFormProps) {
  const [initial] = useState<MemberDraft>(() => draftOf(member))
  const [draft, setDraft] = useState<MemberDraft>(initial)
  const [errors, setErrors] = useState<FormError>({})
  const nameId = useId()
  const nameErrorId = useId()
  const cycleId = useId()
  const cycleErrorId = useId()
  const remindLabelId = useId()
  const cycleRadioId = useId()
  const noneRadioId = useId()
  const nameRef = useRef<HTMLInputElement>(null)
  const cycleRef = useRef<HTMLInputElement>(null)
  const onError = (e: unknown) => setErrors(serverError(e))
  const create = useCreateMember({ onError })
  const update = useUpdateMember({ onError })
  const pending = create.isPending || update.isPending
  // 改过就先问再关；正在保存时不让关
  useDialogForm({ dirty: formChanged(initial, draft), busy: pending })
  const others = members.filter((m) => m.id !== member?.id).map((m) => m.name)

  const set = (patch: Partial<MemberDraft>) => {
    setDraft((d) => ({ ...d, ...patch }))
    if (Object.keys(errors).length > 0) setErrors({})
  }

  const submit = (event: React.FormEvent) => {
    event.preventDefault()
    if (pending) return
    const checked = checkMemberDraft(draft, others)
    if (!checked.ok) {
      setErrors(checked.errors)
      const first = checked.errors.name ? nameRef.current : cycleRef.current
      first?.focus()
      return
    }
    if (member === null) {
      create.mutate(checked.value, {
        onSuccess: (created) => {
          toast.success(`已新建成员「${created.name}」`, {
            description: created.payout_cycle_days === null ? '打款周期：不提醒' : `打款周期：${created.payout_cycle_days} 天`,
          })
          onDone(created)
        },
      })
      return
    }
    const patch = memberPatchOf(member, checked.value)
    if (!patch) {
      onDone(member)
      return
    }
    update.mutate(
      { id: member.id, patch },
      {
        onSuccess: (saved) => {
          toast.success(`已保存「${saved.name}」`)
          onDone(saved)
        },
      },
    )
  }

  return (
    <form noValidate onSubmit={submit} className="contents">
      <DialogHeader>
        <DialogTitle>{member ? `编辑「${member.name}」` : '新建成员'}</DialogTitle>
      </DialogHeader>
      <DialogBody className="flex flex-col gap-4">
        <div className="flex flex-col gap-1.5">
          <Label htmlFor={nameId}>名称</Label>
          <Input
            id={nameId}
            ref={nameRef}
            value={draft.name}
            autoComplete="off"
            maxLength={MAX_NAME_LENGTH * 2}
            readOnly={pending}
            onChange={(event) => set({ name: event.target.value })}
            aria-invalid={errors.name ? true : undefined}
            aria-describedby={errors.name ? nameErrorId : undefined}
          />
          {errors.name && (
            <p id={nameErrorId} role="alert" className="text-xs text-bad">
              {errors.name}
            </p>
          )}
        </div>

        <fieldset className="flex flex-col gap-2">
          <legend id={remindLabelId} className="mb-1.5 text-sm font-medium text-ink">
            打款周期
          </legend>
          <RadioGroup
            aria-labelledby={remindLabelId}
            value={draft.remind ? 'cycle' : 'none'}
            onValueChange={(value) => set({ remind: value === 'cycle' })}
            className="gap-2.5"
          >
            <div className="flex flex-wrap items-center gap-2">
              <RadioGroupItem id={cycleRadioId} value="cycle" />
              <Label htmlFor={cycleRadioId} className="font-normal">
                每
              </Label>
              <UnitInput
                id={cycleId}
                ref={cycleRef}
                unit="天"
                type="number"
                inputMode="numeric"
                min={MIN_CYCLE_DAYS}
                max={MAX_CYCLE_DAYS}
                step={1}
                autoComplete="off"
                value={draft.cycle}
                disabled={!draft.remind}
                readOnly={pending}
                onChange={(event) => set({ cycle: event.target.value })}
                aria-label="打款周期（天）"
                aria-invalid={errors.cycle ? true : undefined}
                aria-describedby={errors.cycle ? cycleErrorId : undefined}
                containerClassName="w-24"
                className="h-7 [appearance:textfield] text-right [&::-webkit-inner-spin-button]:appearance-none"
              />
            </div>
            <div className="flex items-center gap-2">
              <RadioGroupItem id={noneRadioId} value="none" />
              <Label htmlFor={noneRadioId} className="font-normal">
                不提醒
              </Label>
            </div>
          </RadioGroup>
          {errors.cycle && (
            <p id={cycleErrorId} role="alert" className="text-xs text-bad">
              {errors.cycle}
            </p>
          )}
        </fieldset>

        {errors.form && (
          <p role="alert" className="text-sm text-bad">
            {errors.form}
          </p>
        )}
      </DialogBody>
      <DialogFooter>
        <DialogClose render={<Button disabled={pending} />}>取消</DialogClose>
        <Button type="submit" variant="primary" loading={pending}>
          {member ? '保存' : '新建'}
        </Button>
      </DialogFooter>
    </form>
  )
}

type MemberDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** 要改的成员；null 是新建。 */
  member: Member | null
  members: readonly Member[]
  onSaved?: (member: Member) => void
}

/** 新建成员、改名称和打款周期（需要 members.manage）。失败时对话框不关，输入的内容留着，错误写在对应的地方。 */
export function MemberDialog({ open, onOpenChange, member, members, onSaved }: MemberDialogProps) {
  return (
    <GuardedDialog open={open} onClose={() => onOpenChange(false)}>
      <DialogContent>
        <MemberForm
          member={member}
          members={members}
          onDone={(saved) => {
            onOpenChange(false)
            onSaved?.(saved)
          }}
        />
      </DialogContent>
    </GuardedDialog>
  )
}
