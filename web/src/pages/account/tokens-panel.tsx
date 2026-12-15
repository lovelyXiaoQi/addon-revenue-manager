import { Check, Copy } from 'lucide-react'
import { useId, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage, isApiError } from '@/api/http'
import { usePrincipal, useCreateToken, useRevokeToken, useTokens } from '@/api/queries/auth'
import { usePermissions } from '@/app/permissions'
import { BlockError } from '@/components/app/block-boundary'
import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { StateLine } from '@/components/app/empty-state'
import { Panel, PanelHeader } from '@/components/app/panel'
import { DialogStepHeight } from '@/components/motion/dialog-step'
import { useUserListChanges } from '@/components/motion/list-changes'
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
import { GuardedDialog } from '@/components/app/unsaved-guard'
import { formChanged, useDialogForm } from '@/components/app/use-unsaved-guard'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import type { AccessToken, TokenLifetime, TokenScope } from '@/types/auth'

import { copyText } from '@/components/app/clipboard'
import {
  DEFAULT_LIFETIME,
  MAX_ACTIVE_TOKENS,
  MAX_TOKEN_NAME,
  SCOPE_LABEL,
  TOKEN_LIFETIMES,
  activeCount,
  checkTokenName,
  createErrorTarget,
  createScopes,
  creatableScopes,
  isUploadScope,
  type CreateErrorTarget,
  type UploadScope,
} from './token-model'
import { TokensTable } from './tokens-table'

/*
 * 设置 · 工具「访问令牌」：命令行 / AI 工具以本人身份调平台用的。表照服务端的顺序（有效的在前）；新建要先启用双因素身份认证、
 * 要身份确认；明文只在建好的那个对话框里出现一次（只放在对话框自己的状态里，关掉就丢）；吊销先确认，吊销了的留在表里。
 */

/** 去启用双因素身份认证：滚到那一块、点它的「启用」。 */
function goEnableTotp() {
  const button = document.querySelector<HTMLButtonElement>('#two-factor [data-action="enroll"]')
  button?.scrollIntoView({ block: 'center' })
  button?.click()
}

/** 没启用双因素身份认证：直接给去启用的入口（身份确认要动态验证码，弹一个过不了的确认框没有意义）。 */
function TotpGate({ open, onClose }: { open: boolean; onClose: () => void }) {
  return (
    <Dialog open={open} onOpenChange={(next) => !next && onClose()}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>新建访问令牌</DialogTitle>
          <DialogDescription>要先启用双因素身份认证。</DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <Button onClick={onClose}>取消</Button>
          <Button
            variant="primary"
            onClick={() => {
              onClose()
              // 等对话框关掉、焦点回来之后再去点
              window.setTimeout(goEnableTotp, 50)
            }}
          >
            启用双因素身份认证
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** 建好之后：明文（等宽、可复制）只显示这一次。 */
function SecretView({ token, secret, onDone }: { token: AccessToken; secret: string; onDone: () => void }) {
  const [copied, setCopied] = useState(false)
  return (
    <>
      <DialogHeader>
        <DialogTitle>{`访问令牌「${token.name}」`}</DialogTitle>
        <DialogDescription>只显示这一次。</DialogDescription>
      </DialogHeader>
      <DialogBody className="flex flex-col gap-2">
        <div className="flex items-stretch gap-2">
          <code aria-label="访问令牌的明文" className="min-w-0 flex-1 rounded-md border border-line2 bg-bg px-3 py-2 font-mono text-sm break-all text-ink select-all">
            {secret}
          </code>
          <Button
            className="h-auto shrink-0"
            onClick={async (event) => setCopied(await copyText(secret, event.currentTarget))}
          >
            {copied ? <Check aria-hidden className="size-4 text-ok" /> : <Copy aria-hidden className="size-4" />}
            {copied ? '已复制' : '复制'}
          </Button>
        </div>
      </DialogBody>
      <DialogFooter>
        <Button variant="primary" onClick={onDone}>
          完成
        </Button>
      </DialogFooter>
    </>
  )
}

type FieldErrors = Partial<Record<Exclude<CreateErrorTarget, 'totp'>, string>>

/** 上传那一组里「不选」的值（只在还能勾查询流水时给：不然一项都没有）。 */
const NO_UPLOAD = 'none'

/**
 * 新建：名称、范围（只列本人够得着的：上传一组二选一或不选——准备和提交上传含查看提交；查询流水单独一个勾选；至少一项）、有效期
 * 7 / 30 / 90 天（默认 30）。
 */
function CreateForm({ scopes, onCreated, onNeedTotp }: { scopes: TokenScope[]; onCreated: (created: { token: AccessToken; secret: string }) => void; onNeedTotp: () => void }) {
  const uploads = scopes.filter(isUploadScope)
  const canIncome = scopes.includes('income.read')
  const [name, setName] = useState('')
  const [upload, setUpload] = useState<UploadScope | null>(uploads[0] ?? null)
  const [income, setIncome] = useState(uploads.length === 0 && canIncome)
  const chosen = createScopes(upload, income)
  const [days, setDays] = useState<TokenLifetime>(DEFAULT_LIFETIME)
  const [initial] = useState(() => ({ upload, income }))
  const [errors, setErrors] = useState<FieldErrors>({})
  const ids = { name: useId(), scope: useId(), expiry: useId() }
  const create = useCreateToken({
    onError: (error) => {
      const target = isApiError(error) ? createErrorTarget(error.code) : 'form'
      if (target === 'totp') {
        onNeedTotp()
        return
      }
      setErrors({ [target]: errorMessage(error, '新建失败') })
    },
  })
  const { requestClose } = useDialogForm({
    dirty: name !== '' || days !== DEFAULT_LIFETIME || formChanged(initial, { upload, income }),
    busy: create.isPending,
  })
  const submit = (event: React.FormEvent) => {
    event.preventDefault()
    if (create.isPending || chosen.length === 0) return
    const nameError = checkTokenName(name)
    if (nameError) {
      setErrors({ name: nameError })
      return
    }
    setErrors({})
    create.mutate(
      { name: name.trim(), scopes: chosen, expires_in_days: days },
      {
        onSuccess: (result) => {
          // 明文只交给对话框自己的状态；变更的结果马上清掉，不在缓存里留
          onCreated({ token: result.token, secret: result.secret })
          create.reset()
        },
      },
    )
  }
  const message = (key: keyof FieldErrors, id?: string) =>
    errors[key] ? (
      <p id={id} role="alert" className="text-xs text-bad">
        {errors[key]}
      </p>
    ) : null
  return (
    <form noValidate onSubmit={submit}>
      <DialogHeader>
        <DialogTitle>新建访问令牌</DialogTitle>
      </DialogHeader>
      <DialogBody className="flex flex-col gap-4">
        <div className="flex flex-col gap-1.5">
          <Label htmlFor={ids.name}>名称</Label>
          <Input
            id={ids.name}
            value={name}
            maxLength={MAX_TOKEN_NAME + 10}
            autoComplete="off"
            autoFocus
            onChange={(e) => {
              setName(e.target.value)
              if (errors.name) setErrors((x) => ({ ...x, name: undefined }))
            }}
            aria-invalid={errors.name ? true : undefined}
            aria-describedby={errors.name ? `${ids.name}-error` : undefined}
          />
          {message('name', `${ids.name}-error`)}
        </div>
        <div className="flex flex-col gap-1.5">
          <span id={ids.scope} className="text-sm font-medium text-ink">
            范围
          </span>
          {uploads.length > 0 && (
            <div className="flex min-w-0 items-baseline gap-3">
              <span id={`${ids.scope}-upload`} className="w-8 shrink-0 text-xs text-ink3">
                上传
              </span>
              <RadioGroup
                aria-labelledby={`${ids.scope} ${ids.scope}-upload`}
                value={upload ?? NO_UPLOAD}
                onValueChange={(v) => setUpload(v === 'uploads.read' || v === 'uploads.write' ? v : null)}
                className="flex flex-wrap gap-x-4 gap-y-1.5"
              >
                {(canIncome ? [...uploads, NO_UPLOAD] : uploads).map((s) => (
                  <div key={s} className="flex items-center gap-2">
                    <RadioGroupItem id={`${ids.scope}-${s}`} value={s} />
                    <Label htmlFor={`${ids.scope}-${s}`} className={s === NO_UPLOAD ? 'font-normal text-ink2' : 'font-normal'}>
                      {s === NO_UPLOAD ? '不选' : SCOPE_LABEL[s as UploadScope]}
                    </Label>
                  </div>
                ))}
              </RadioGroup>
            </div>
          )}
          {canIncome && (
            <div className="flex min-w-0 items-baseline gap-3">
              <span className="w-8 shrink-0 text-xs text-ink3">流水</span>
              <label htmlFor={`${ids.scope}-income`} className="flex items-center gap-2 text-sm text-ink select-none">
                <input id={`${ids.scope}-income`} type="checkbox" checked={income} onChange={(e) => setIncome(e.target.checked)} className="size-4 shrink-0 accent-acc" />
                {SCOPE_LABEL['income.read']}
              </label>
            </div>
          )}
          {chosen.length === 0 && <p className="text-xs text-bad">至少选一项</p>}
          {message('scope')}
        </div>
        <div className="flex flex-col gap-1.5">
          <span id={ids.expiry} className="text-sm font-medium text-ink">
            有效期
          </span>
          <ToggleGroup size="sm" aria-label="有效期" value={String(days)} onValueChange={(v) => setDays(Number(v) as TokenLifetime)}>
            {TOKEN_LIFETIMES.map((d) => (
              <ToggleGroupItem key={d} value={String(d)}>{`${d} 天`}</ToggleGroupItem>
            ))}
          </ToggleGroup>
          {message('expiry')}
        </div>
        {message('form')}
      </DialogBody>
      <DialogFooter>
        <Button type="button" onClick={requestClose} disabled={create.isPending}>
          取消
        </Button>
        <Button type="submit" variant="primary" loading={create.isPending} disabled={chosen.length === 0}>
          新建
        </Button>
      </DialogFooter>
    </form>
  )
}

/** 新建的对话框：先是表单，建好之后同一个对话框里换成明文（高度平滑过渡）；关掉即丢。关掉时告诉外面建好的是哪一个。 */
function CreateDialog({
  open,
  scopes,
  onClose,
  onNeedTotp,
}: {
  open: boolean
  scopes: TokenScope[]
  onClose: (createdId: number | null) => void
  onNeedTotp: () => void
}) {
  const [created, setCreated] = useState<{ token: AccessToken; secret: string } | null>(null)
  const close = () => {
    setCreated(null)
    onClose(created?.token.id ?? null)
  }
  return (
    <GuardedDialog open={open} onClose={close}>
      <DialogContent className="max-w-md">
        <DialogStepHeight step={created ? 'secret' : 'form'}>
          {created ? (
            <SecretView token={created.token} secret={created.secret} onDone={close} />
          ) : (
            open && (
              <CreateForm
                scopes={scopes}
                onCreated={setCreated}
                onNeedTotp={() => {
                  close()
                  onNeedTotp()
                }}
              />
            )
          )}
        </DialogStepHeight>
      </DialogContent>
    </GuardedDialog>
  )
}

/** 设置 · 工具里的「访问令牌」一块。没有一个能建的范围（上传、流水的权限都没有）的人不显示新建。 */
export function TokensPanel() {
  const { user } = usePrincipal()
  const perms = usePermissions()
  const scopes = creatableScopes(perms)
  const tokens = useTokens()
  const [creating, setCreating] = useState(false)
  const [gate, setGate] = useState(false)
  const [revoking, setRevoking] = useState<AccessToken | null>(null)
  const revoke = useRevokeToken({ onError: (error) => toast.error(errorMessage(error, '吊销失败')) })
  const list = tokens.data ?? []
  // 新建的那一个在对话框关掉之后高亮一次（建好时它在对话框后面），吊销的那一个换了位置、高亮一次
  const changes = useUserListChanges(list.map((t) => t.id))
  const active = activeCount(list)
  const full = active >= MAX_ACTIVE_TOKENS
  const now = liveNowSeconds()

  let body: React.ReactNode
  if (tokens.isPending) body = <StateLine kind="loading">正在读取访问令牌…</StateLine>
  else if (tokens.isError) {
    body = (
      <BlockError what="访问令牌" error={tokens.error} onRetry={() => void tokens.refetch()} retrying={tokens.isFetching} />
    )
  } else if (list.length > 0) {
    body = (
      <TokensTable
        tokens={list}
        now={now}
        caption="我的访问令牌"
        onRevoke={setRevoking}
        revokingId={revoke.isPending ? (revoke.variables ?? null) : null}
        changes={changes}
      />
    )
  }

  return (
    <Panel>
      <PanelHeader
        title="访问令牌"
        className={body ? undefined : 'border-b-0'}
        description={tokens.data && list.length > 0 ? <span className="tabular-nums">{list.length}</span> : undefined}
        actions={
          scopes.length > 0 && (
            <>
              <span className={full ? 'text-warn tabular-nums' : 'tabular-nums'}>{`${active} / ${MAX_ACTIVE_TOKENS}`}</span>
              <Button size="sm" disabled={full || tokens.isPending} onClick={() => (user.totp_enabled ? setCreating(true) : setGate(true))}>
                新建
              </Button>
            </>
          )
        }
      />
      {body}
      <CreateDialog
        open={creating}
        scopes={scopes}
        onClose={(createdId) => {
          if (createdId !== null) changes.markChanged(createdId)
          setCreating(false)
        }}
        onNeedTotp={() => setGate(true)}
      />
      <TotpGate open={gate} onClose={() => setGate(false)} />
      <ConfirmDialog
        open={revoking !== null}
        title={revoking ? `吊销「${revoking.name}」` : ''}
        consequence={revoking ? `${revoking.prefix}… 将立即失效。` : ''}
        confirmLabel="吊销"
        danger
        pending={revoke.isPending}
        onCancel={() => setRevoking(null)}
        onConfirm={() => {
          if (!revoking) return
          const target = revoking
          revoke.mutate(target.id, {
            onSuccess: () => {
              changes.markChanged(target.id)
              setRevoking(null)
              toast.success(`已吊销「${target.name}」`)
            },
          })
        }}
      />
    </Panel>
  )
}
