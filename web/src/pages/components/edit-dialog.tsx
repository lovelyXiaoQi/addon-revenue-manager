import { useId, useRef, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { errorMessage, isApiError } from '@/api/http'
import { useUpdateComponent } from '@/api/queries/components'
import { Hint } from '@/components/app/hint'
import { Button } from '@/components/ui/button'
import {
  DialogBody,
  DialogClose,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from '@/components/ui/dialog'
import { GuardedDialog } from '@/components/app/unsaved-guard'
import { useDialogForm } from '@/components/app/use-unsaved-guard'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Textarea } from '@/components/ui/textarea'
import type { Component, ComponentPatch } from '@/types/components'

import { MAX_NOTES_LENGTH, componentName } from './component-model'
import { useMemberOptions } from './use-member-options'

/** 负责人下拉里「不指定」用的值（成员 id 从 1 开始）。 */
const NO_OWNER = 0

type FieldError = { field: 'owner' | 'notes' | 'form'; message: string }

/** 服务端的错误落到哪个字段：成员不存在 → 负责人；备注太长 → 备注；其余写在表单底部。 */
function fieldError(error: unknown): FieldError {
  if (isApiError(error) && error.code === 'bad_member') return { field: 'owner', message: error.message }
  if (isApiError(error) && error.code === 'bad_notes') return { field: 'notes', message: error.message }
  return { field: 'form', message: errorMessage(error, '保存失败') }
}

type Save = ReturnType<typeof useUpdateComponent>

function EditForm({
  component,
  save,
  error,
  onError,
  onDone,
}: {
  component: Component
  save: Save
  error: FieldError | null
  onError: (error: FieldError | null) => void
  onDone: () => void
}) {
  const known = component.owner_member_id === null ? [] : [{ id: component.owner_member_id, name: component.owner_member_name ?? `成员 ${component.owner_member_id}` }]
  const members = useMemberOptions(known)
  const [owner, setOwner] = useState(component.owner_member_id ?? NO_OWNER)
  const [notes, setNotes] = useState(component.notes)
  useDialogForm({ dirty: owner !== (component.owner_member_id ?? NO_OWNER) || notes !== component.notes, busy: save.isPending })
  const [localError, setLocalError] = useState<FieldError | null>(null)
  const ownerLabelId = useId()
  const ownerErrorId = useId()
  const notesId = useId()
  const notesErrorId = useId()
  const counterId = useId()
  const notesRef = useRef<HTMLTextAreaElement>(null)
  const shown = localError ?? error
  const length = [...notes.trim()].length
  const over = length - MAX_NOTES_LENGTH

  // 下拉里列在职的成员；已停用的只在它正是现在的负责人时列出来
  const options = members.options.filter((m) => m.active || m.id === owner)
  const nameOf = (id: number) =>
    id === NO_OWNER ? '不指定负责人' : (members.options.find((m) => m.id === id)?.name ?? `成员 ${id}`)

  const submit = (event: React.FormEvent) => {
    event.preventDefault()
    if (save.isPending) return
    if (over > 0) {
      setLocalError({ field: 'notes', message: `最多 ${MAX_NOTES_LENGTH} 字，超出 ${over} 字` })
      notesRef.current?.focus()
      return
    }
    setLocalError(null)
    onError(null)
    const patch: ComponentPatch = {}
    const nextOwner = owner === NO_OWNER ? null : owner
    if (nextOwner !== component.owner_member_id) patch.owner_member_id = nextOwner
    if (notes.trim() !== component.notes) patch.notes = notes.trim()
    if (Object.keys(patch).length === 0) {
      onDone()
      return
    }
    save.mutate(patch, {
      onSuccess: () => {
        toast.success(`已保存${componentName(component)}的设置`)
        onDone()
      },
    })
  }

  return (
    <form noValidate onSubmit={submit} className="contents">
      <DialogHeader>
        <DialogTitle>编辑「{componentName(component)}」</DialogTitle>
      </DialogHeader>
      <DialogBody className="flex flex-col gap-4">
        <div className="flex flex-col gap-1.5">
          <span id={ownerLabelId} className="text-sm font-medium text-ink">
            负责人
          </span>
          <Select<number>
            value={owner}
            onValueChange={(next) => {
              if (next === null) return
              setOwner(next)
              if (shown?.field === 'owner') {
                setLocalError(null)
                onError(null)
              }
            }}
          >
            <SelectTrigger
              aria-labelledby={ownerLabelId}
              aria-invalid={shown?.field === 'owner' ? true : undefined}
              aria-describedby={shown?.field === 'owner' ? ownerErrorId : undefined}
            >
              <SelectValue>{(value: number) => nameOf(value)}</SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={NO_OWNER}>不指定负责人</SelectItem>
              {options.map((m) => (
                <SelectItem key={m.id} value={m.id}>
                  {m.active ? m.name : `${m.name}（已停用）`}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          {shown?.field === 'owner' && (
            <p id={ownerErrorId} role="alert" className="text-xs text-bad">
              {shown.message}
            </p>
          )}
          {!members.complete && !members.loading && (
            <p className="flex items-center gap-1.5 text-xs text-ink3">
              仅可选已有负责人
              <Hint label="为什么只能选已有负责人">看不到完整的成员名单</Hint>
            </p>
          )}
        </div>

        <div className="flex flex-col gap-1.5">
          <Label htmlFor={notesId}>备注</Label>
          <Textarea
            id={notesId}
            ref={notesRef}
            value={notes}
            rows={3}
            readOnly={save.isPending}
            onChange={(event) => {
              setNotes(event.target.value)
              if (shown?.field === 'notes') {
                setLocalError(null)
                onError(null)
              }
            }}
            aria-invalid={shown?.field === 'notes' || over > 0 ? true : undefined}
            aria-describedby={shown?.field === 'notes' ? `${notesErrorId} ${counterId}` : counterId}
            className="text-sm"
          />
          <div className="flex items-start justify-between gap-3">
            {shown?.field === 'notes' ? (
              <p id={notesErrorId} role="alert" className="text-xs text-bad">
                {shown.message}
              </p>
            ) : (
              <span />
            )}
            <span id={counterId} className={over > 0 ? 'shrink-0 text-xs text-bad tabular-nums' : 'shrink-0 text-xs text-ink3 tabular-nums'}>
              {length} / {MAX_NOTES_LENGTH}
            </span>
          </div>
        </div>

        {shown?.field === 'form' && (
          <p role="alert" className="text-sm text-bad">
            {shown.message}
          </p>
        )}
      </DialogBody>
      <DialogFooter>
        <DialogClose render={<Button disabled={save.isPending} />}>取消</DialogClose>
        <Button type="submit" variant="primary" loading={save.isPending}>
          保存
        </Button>
      </DialogFooter>
    </form>
  )
}

/** 页头的「编辑」：改负责人、备注（需要 items.manage）。失败时对话框不关，输入的内容留着，错误写在对应的地方。 */
export function EditComponentDialog({ component }: { component: Component }) {
  const [open, setOpen] = useState(false)
  const [error, setError] = useState<FieldError | null>(null)
  const save = useUpdateComponent(component.id, { onError: (e) => setError(fieldError(e)) })
  return (
    <GuardedDialog
      open={open}
      onOpen={() => {
        setError(null)
        setOpen(true)
      }}
      onClose={() => setOpen(false)}
    >
      <DialogTrigger render={<Button />}>编辑</DialogTrigger>
      <DialogContent>
        <EditForm component={component} save={save} error={error} onError={setError} onDone={() => setOpen(false)} />
      </DialogContent>
    </GuardedDialog>
  )
}
