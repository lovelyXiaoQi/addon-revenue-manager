import { useId, useRef, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { errorMessage, isApiError } from '@/api/http'
import { useCreateNotifyChannel, useDeleteNotifyChannel, useUpdateNotifyChannel } from '@/api/queries/notify'
import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { GuardedDialog } from '@/components/app/unsaved-guard'
import { formChanged, useDialogForm } from '@/components/app/use-unsaved-guard'
import { Button } from '@/components/ui/button'
import { DialogBody, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { PasswordInput } from '@/components/ui/password-input'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import { FIELD_INPUT_CLASS, FormField } from '@/pages/account/form-field'
import type { NotifyChannel, NotifySettings, QqBot } from '@/types/notify'

import { ProblemBox } from './accounts-parts'
import {
  channelErrorField,
  channelFormProblem,
  channelInput,
  channelPatch,
  defaultChannelCategories,
  QQ_CHANNEL,
  selectDefaultCategories,
  type ChannelProblem,
} from './notify-model'
import { qqChannelEntry } from './notify-qq-model'

/*
 * 新建、修改通知渠道：只有字段。Webhook 地址和签名密钥两个框不放进 React 状态：提交时从表单里读，检查、拼好请求体就交给
 * mutation（gcTime 为 0，结束就 reset），出错提示里也不回显；对话框关掉时表单随之卸掉，填过的不留下。
 * 修改时这两栏留空就是不改（占位写着）；去掉签名密钥是单独的勾选项。新建时按类别的 default 预先勾选（打款提醒不勾）。
 *
 * 新建时先选种类：QQ 机器人只在机器人配置过、目标群已确认、还没有 QQ 渠道时能选，不能选时种类后面是原因；QQ 渠道没有
 * 地址和密钥两栏（修改时也没有）。服务端的 409（未配置、目标群未确认、已有 QQ 渠道）照原话写在按钮上面。
 */

export type ChannelTarget = { mode: 'create'; type?: string } | { mode: 'edit'; channel: NotifyChannel; focus?: 'webhook' }

type FormProps = {
  target: ChannelTarget
  settings: NotifySettings
  channels: readonly NotifyChannel[]
  /** QQ 机器人的状态（新建 QQ 渠道的入口看它）；还没取到时为 undefined。 */
  qqBot: QqBot | undefined
  onDone: () => void
}

/** 新建时一开始选中的种类：指定了、能选就用它，否则第一种能选的。 */
function initialType(target: ChannelTarget, settings: NotifySettings, available: (type: string) => boolean): string {
  if (target.mode === 'edit') return target.channel.type
  if (target.type && available(target.type)) return target.type
  return settings.channel_types.find((t) => available(t.type))?.type ?? settings.channel_types[0]?.type ?? 'feishu'
}

function ChannelForm({ target, settings, channels, qqBot, onDone }: FormProps) {
  const editing = target.mode === 'edit' ? target.channel : null
  const qqEntry = qqChannelEntry(qqBot, channels)
  const available = (t: string) => t !== QQ_CHANNEL || qqEntry.available
  const [startType] = useState(() => initialType(target, settings, available))
  const [type, setType] = useState(startType)
  const qq = type === QQ_CHANNEL
  const [name, setName] = useState(editing?.name ?? '')
  const [startCategories] = useState<string[]>(() => (editing ? [...editing.categories] : defaultChannelCategories(settings.categories)))
  const [categories, setCategories] = useState<string[]>(startCategories)
  // 地址、密钥是不受控的框：打过字就算改过
  const [typed, setTyped] = useState(false)
  const [active, setActive] = useState(true)
  const [removeSecret, setRemoveSecret] = useState(false)
  const [problem, setProblem] = useState<ChannelProblem | null>(null)
  const refs = {
    name: useRef<HTMLInputElement>(null),
    webhook: useRef<HTMLInputElement>(null),
    secret: useRef<HTMLInputElement>(null),
  }
  const categoriesId = useId()
  const removeId = useId()
  const activeId = useId()
  const typeId = useId()

  const fail = (error: unknown) => {
    const field = isApiError(error) ? channelErrorField(error.code) : null
    setProblem({ field, message: errorMessage(error, '保存失败') })
    if (field && field !== 'categories') refs[field].current?.focus()
  }
  const create = useCreateNotifyChannel({ onError: fail })
  const update = useUpdateNotifyChannel({ onError: fail })
  const pending = create.isPending || update.isPending
  useDialogForm({
    dirty: typed || removeSecret || !active || type !== startType || name !== (editing?.name ?? '') || formChanged(startCategories, categories),
    busy: pending,
  })

  const submit = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (pending) return
    const data = new FormData(event.currentTarget)
    const form = {
      name,
      categories,
      webhook: String(data.get('webhook') ?? ''),
      secret: String(data.get('secret') ?? ''),
      removeSecret,
      active,
    }
    const local = channelFormProblem(form, channels, editing?.id ?? null, type)
    if (local) {
      setProblem(local)
      if (local.field && local.field !== 'categories') refs[local.field].current?.focus()
      return
    }
    setProblem(null)
    if (!editing) {
      create.mutate(channelInput(form, type, settings.categories), {
        onSuccess: (channel) => {
          toast.success(`已新建「${channel.name}」`)
          onDone()
        },
        onSettled: () => create.reset(),
      })
      return
    }
    const patch = channelPatch(editing, form, settings.categories)
    if (!patch) {
      onDone()
      return
    }
    update.mutate(
      { id: editing.id, patch },
      {
        onSuccess: (channel) => {
          toast.success(`已保存「${channel.name}」`)
          onDone()
        },
        onSettled: () => update.reset(),
      },
    )
  }

  const errorOf = (field: ChannelProblem['field']) => (problem?.field === field ? problem.message : null)
  const toggleCategory = (key: string, on: boolean) => {
    setCategories((list) => (on ? [...list.filter((k) => k !== key), key] : list.filter((k) => k !== key)))
    if (problem?.field === 'categories') setProblem(null)
  }

  return (
    <form noValidate onSubmit={submit} onInput={() => setTyped(true)} aria-busy={pending || undefined} className="contents">
      <DialogHeader>
        <DialogTitle>{editing ? `修改「${editing.name}」` : '新建渠道'}</DialogTitle>
      </DialogHeader>
      <DialogBody>
        <div className="flex flex-col gap-3.5">
          {!editing && (
            <div className="flex flex-col gap-1.5">
              <span id={typeId} className="text-sm font-medium text-ink">
                种类
              </span>
              <RadioGroup
                aria-labelledby={typeId}
                value={type}
                onValueChange={(value) => {
                  if (typeof value !== 'string' || !available(value)) return
                  setType(value)
                  setProblem(null)
                }}
                className="gap-1.5"
              >
                {settings.channel_types.map((t) => {
                  const id = `${typeId}-${t.type}`
                  const reason = t.type === QQ_CHANNEL ? qqEntry.reason : null
                  return (
                    <div key={t.type} className="flex flex-wrap items-center gap-2">
                      <RadioGroupItem id={id} value={t.type} disabled={pending || !available(t.type)} />
                      <Label htmlFor={id} className={`font-normal ${available(t.type) ? '' : 'text-ink3'}`}>
                        {t.label}
                      </Label>
                      {!available(t.type) && reason && <span className="text-xs text-ink3">{reason}</span>}
                    </div>
                  )
                })}
              </RadioGroup>
            </div>
          )}
          <FormField label="名称" error={errorOf('name')}>
            {(aria) => (
              <Input
                {...aria}
                ref={refs.name}
                value={name}
                autoComplete="off"
                autoFocus={!(target.mode === 'edit' && target.focus === 'webhook')}
                readOnly={pending}
                onChange={(event) => {
                  setName(event.target.value)
                  if (problem?.field === 'name') setProblem(null)
                }}
                className={FIELD_INPUT_CLASS}
              />
            )}
          </FormField>
          {!qq && (
            <>
              <FormField label="Webhook 地址" error={errorOf('webhook')}>
                {(aria) => (
                  <Input
                    {...aria}
                    ref={refs.webhook}
                    name="webhook"
                    type="text"
                    inputMode="url"
                    autoComplete="off"
                    autoCapitalize="none"
                    autoCorrect="off"
                    spellCheck={false}
                    autoFocus={target.mode === 'edit' && target.focus === 'webhook'}
                    placeholder={editing ? (editing.webhook ? `${editing.webhook}（留空不改）` : '') : 'https://open.feishu.cn/open-apis/bot/v2/hook/…'}
                    readOnly={pending}
                    onChange={() => problem?.field === 'webhook' && setProblem(null)}
                    className={`font-mono ${FIELD_INPUT_CLASS}`}
                  />
                )}
              </FormField>
              <FormField label="签名密钥" error={errorOf('secret')}>
                {(aria) => (
                  <PasswordInput
                    {...aria}
                    ref={refs.secret}
                    name="secret"
                    autoComplete="new-password"
                    placeholder={editing?.secret_set ? '留空不改' : undefined}
                    readOnly={pending || removeSecret}
                    onChange={() => problem?.field === 'secret' && setProblem(null)}
                    className={FIELD_INPUT_CLASS}
                  />
                )}
              </FormField>
              {editing?.secret_set && (
                <div className="-mt-1.5 flex items-center gap-2">
                  <input
                    id={removeId}
                    type="checkbox"
                    checked={removeSecret}
                    disabled={pending}
                    onChange={(event) => setRemoveSecret(event.target.checked)}
                    className="size-4 shrink-0 accent-acc"
                  />
                  <label htmlFor={removeId} className="text-sm text-ink select-none">
                    去掉签名密钥
                  </label>
                </div>
              )}
            </>
          )}
          <fieldset className="flex flex-col gap-1.5" aria-describedby={errorOf('categories') ? `${categoriesId}-error` : undefined}>
            <legend className="mb-1 flex w-full items-center justify-between text-sm font-medium text-ink">
              订阅
              <button
                type="button"
                className="text-link text-sm font-normal"
                onClick={() => setCategories((list) => selectDefaultCategories(list, settings.categories))}
              >
                全选
              </button>
            </legend>
            <div className="grid grid-cols-1 gap-x-6 gap-y-1.5 sm:grid-cols-2">
              {settings.categories.map((c) => {
                const id = `${categoriesId}-${c.key}`
                return (
                  <div key={c.key} className="flex items-center gap-2">
                    <input
                      id={id}
                      type="checkbox"
                      checked={categories.includes(c.key)}
                      disabled={pending}
                      onChange={(event) => toggleCategory(c.key, event.target.checked)}
                      className="size-4 shrink-0 accent-acc"
                    />
                    <label htmlFor={id} title={c.description} className="text-sm text-ink select-none">
                      {c.label}
                    </label>
                  </div>
                )
              })}
            </div>
            {errorOf('categories') && (
              <p id={`${categoriesId}-error`} role="alert" className="text-xs text-bad">
                {errorOf('categories')}
              </p>
            )}
          </fieldset>
          {!editing && (
            <div className="flex items-center gap-2">
              <input
                id={activeId}
                type="checkbox"
                checked={active}
                disabled={pending}
                onChange={(event) => setActive(event.target.checked)}
                className="size-4 shrink-0 accent-acc"
              />
              <label htmlFor={activeId} className="text-sm text-ink select-none">
                启用
              </label>
            </div>
          )}
        </div>
        <ProblemBox message={problem && problem.field === null ? problem.message : null} />
      </DialogBody>
      <DialogFooter>
        <Button onClick={onDone} disabled={pending}>
          取消
        </Button>
        <Button type="submit" variant="primary" loading={pending}>
          {editing ? '保存' : '新建'}
        </Button>
      </DialogFooter>
    </form>
  )
}

/** 新建、修改渠道的对话框（失败时不关，错误写在对应的地方）。 */
export function ChannelDialog({
  target,
  settings,
  channels,
  qqBot,
  onClose,
}: {
  target: ChannelTarget | null
  settings: NotifySettings
  channels: readonly NotifyChannel[]
  qqBot: QqBot | undefined
  onClose: () => void
}) {
  return (
    <GuardedDialog open={target !== null} onClose={onClose} disablePointerDismissal>
      <DialogContent className="max-w-[34rem]">
        {target && (
          <ChannelForm
            key={target.mode === 'edit' ? `edit-${target.channel.id}` : 'create'}
            target={target}
            settings={settings}
            channels={channels}
            qqBot={qqBot}
            onDone={onClose}
          />
        )}
      </DialogContent>
    </GuardedDialog>
  )
}

/** 删除渠道：一句后果加确认。 */
export function DeleteChannelDialog({ channel, onClose }: { channel: NotifyChannel | null; onClose: () => void }) {
  const [problem, setProblem] = useState<string | null>(null)
  const remove = useDeleteNotifyChannel({ onError: (error) => setProblem(errorMessage(error, '删除失败')) })
  const close = () => {
    setProblem(null)
    onClose()
  }
  return (
    <ConfirmDialog
      open={channel !== null}
      title={`删除渠道「${channel?.name ?? ''}」`}
      consequence={`将永久删除「${channel?.name ?? ''}」的配置和送达记录。`}
      confirmLabel="删除渠道"
      danger
      pending={remove.isPending}
      error={problem}
      onCancel={close}
      onConfirm={() => {
        if (!channel) return
        remove.mutate(channel.id, {
          onSuccess: () => {
            toast.success(`已删除「${channel.name}」`)
            close()
          },
        })
      }}
    />
  )
}
