import { useEffect, useId, useRef, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { errorMessage } from '@/api/http'
import { useUpdatePeriodNotes } from '@/api/queries/periods'
import { useAccess } from '@/app/access'
import { Panel, PanelBody, PanelHeader } from '@/components/app/panel'
import { DiscardDialog } from '@/components/app/unsaved-guard'
import { useUnsavedGuard } from '@/components/app/use-unsaved-guard'
import { Button } from '@/components/ui/button'
import { Textarea } from '@/components/ui/textarea'
import type { Period } from '@/types/periods'

import { MAX_NOTES_LENGTH } from './period-model'

function NotesForm({ period, onDone }: { period: Period; onDone: () => void }) {
  const [value, setValue] = useState(period.notes)
  const [error, setError] = useState<string | null>(null)
  const textarea = useRef<HTMLTextAreaElement>(null)
  const fieldId = useId()
  const counterId = useId()
  const errorId = useId()
  const save = useUpdatePeriodNotes(period.id, {
    onError: (e) => {
      setError(errorMessage(e, '保存失败'))
      textarea.current?.focus()
    },
  })
  // 改过（首尾空白不算）没保存：Esc、「取消」、跳页、刷新先问
  const dirty = value.trim() !== period.notes.trim()
  useUnsavedGuard({ dirty })
  const [asking, setAsking] = useState(false)
  const cancel = () => (dirty ? setAsking(true) : onDone())
  const length = [...value].length
  const over = length - MAX_NOTES_LENGTH

  const submit = (event: React.FormEvent) => {
    event.preventDefault()
    if (save.isPending) return
    if (over > 0) {
      setError(`最多 ${MAX_NOTES_LENGTH} 字，超出 ${over} 字`)
      textarea.current?.focus()
      return
    }
    setError(null)
    // 没改（只动了首尾空白也算没改）：不发请求，直接收起
    if (value.trim() === period.notes.trim()) {
      onDone()
      return
    }
    save.mutate(value, {
      onSuccess: () => {
        toast.success(value.trim() ? '备注已保存' : '备注已清空')
        onDone()
      },
    })
  }

  return (
    <form noValidate onSubmit={submit} className="flex flex-col gap-2">
      <label htmlFor={fieldId} className="sr-only">
        备注
      </label>
      <Textarea
        id={fieldId}
        ref={textarea}
        value={value}
        autoFocus
        rows={3}
        readOnly={save.isPending}
        onChange={(event) => {
          setValue(event.target.value)
          if (error) setError(null)
        }}
        onKeyDown={(event) => {
          if (event.key === 'Escape' && !save.isPending) {
            event.preventDefault()
            // 这一下 Esc 别再传到刚打开的确认框上（会把它当成「关掉」）
            event.stopPropagation()
            cancel()
          }
        }}
        aria-invalid={error || over > 0 ? true : undefined}
        aria-describedby={error ? `${errorId} ${counterId}` : counterId}
        className="text-sm"
      />
      {error && (
        <p id={errorId} role="alert" className="text-xs text-bad">
          {error}
        </p>
      )}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span id={counterId} className={over > 0 ? 'text-xs text-bad tabular-nums' : 'text-xs text-ink3 tabular-nums'}>
          {length} / {MAX_NOTES_LENGTH}
        </span>
        <span className="flex gap-2">
          <Button type="button" size="sm" onClick={cancel} disabled={save.isPending}>
            取消
          </Button>
          <Button type="submit" variant="primary" size="sm" loading={save.isPending}>
            保存
          </Button>
        </span>
      </div>
      <DiscardDialog
        open={asking}
        onDiscard={onDone}
        onKeep={() => {
          setAsking(false)
          textarea.current?.focus()
        }}
      />
    </form>
  )
}

/** 备注：能管理结算期的人可以改；别人只在有备注时看到。 */
export function NotesPanel({ period, className }: { period: Period; className?: string }) {
  const can = useAccess()
  const manage = can('manageIncome')
  const [editing, setEditing] = useState(false)
  const editButton = useRef<HTMLButtonElement>(null)
  const restoreFocus = useRef(false)

  useEffect(() => {
    if (!editing && restoreFocus.current) {
      restoreFocus.current = false
      editButton.current?.focus()
    }
  }, [editing])

  if (!manage && !period.notes) return null
  return (
    <Panel className={className}>
      <PanelHeader
        title="备注"
        actions={
          manage &&
          !editing && (
            <Button ref={editButton} variant="ghost" size="xs" onClick={() => setEditing(true)}>
              {period.notes ? '编辑' : '添加'}
            </Button>
          )
        }
      />
      <PanelBody className="py-3">
        {editing ? (
          <NotesForm
            period={period}
            onDone={() => {
              restoreFocus.current = true
              setEditing(false)
            }}
          />
        ) : period.notes ? (
          <p className="text-sm whitespace-pre-wrap text-ink">{period.notes}</p>
        ) : (
          <p className="text-sm text-ink3">无备注</p>
        )}
      </PanelBody>
    </Panel>
  )
}
