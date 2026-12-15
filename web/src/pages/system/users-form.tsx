import { cn } from 'cn'
import { useCallback, useId, useMemo, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { useCreateAdminUser, useUpdateAdminUser } from '@/api/queries/admin'
import { LockHint } from '@/components/app/hint'
import { StatusTag } from '@/components/app/status-tag'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  DialogBody,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { GuardedDialog } from '@/components/app/unsaved-guard'
import { DialogStepHeight } from '@/components/motion/dialog-step'
import { formChanged, useDialogForm } from '@/components/app/use-unsaved-guard'
import { Input } from '@/components/ui/input'
import { FIELD_INPUT_CLASS, FormField } from '@/pages/account/form-field'
import type { AdminRole, AdminUser, ComponentOption, MemberOption, PermissionNodeInfo } from '@/types/admin'

import { NodePicker } from './roles-node-picker'
import {
  accountPatterns,
  explainNodes,
  labelsOf,
  privilegedKeys,
  rolePatterns,
  roleSummary,
  type ActorInfo,
  type PatternSource,
} from './roles-model'
import { PatternCode, PermissionDelta, PermissionList } from './roles-perm-view'
import { AdminProblem } from './users-actions'
import { adminErrorOf } from './users-errors'
import {
  COMPONENT_GRANT_RULE,
  checkDraft,
  createInputOf,
  describeChanges,
  draftOf,
  editConsequences,
  previewAccess,
  selfMemberMode,
  touchesAccess,
  userPatchOf,
  type AccessPreview,
  type AdminErrorView,
  type DraftErrors,
  type UserDraft,
} from './users-model'
import { ComponentPicker, MemberPicker } from './users-pickers'
import { TempPasswordPanel } from './users-temp-password'

export type FormTarget = { mode: 'create' } | { mode: 'edit'; user: AdminUser }

export type FormContext = {
  users: readonly AdminUser[]
  roles: readonly AdminRole[]
  registry: readonly PermissionNodeInfo[]
  members: readonly MemberOption[] | undefined
  /** 组件名单；读不到（没有「查看组件」权限）时为 undefined。 */
  components: readonly ComponentOption[] | undefined
  actor: ActorInfo
  /** 有「查看全部流水」才能改授权组件。 */
  canGrantComponents: boolean
  /** 有「查看组件和分成比例」才读得到组件名单。 */
  canListComponents: boolean
}

const USER_SOURCE: PatternSource = { kind: 'user' }

/** 改自己时角色、写法、授权组件锁住的原因（服务端：400 self_change）。 */
const SELF_LOCK = '不能改自己的'

// ───────────────────────── 角色勾选 ─────────────────────────

function RoleChoices({
  ctx,
  value,
  onChange,
  disabled,
  lockReason,
  initial,
  error,
}: {
  ctx: FormContext
  value: readonly number[]
  onChange: (ids: number[]) => void
  disabled: boolean
  /** 整组锁住的原因（改自己时）。 */
  lockReason?: string
  /** 打开表单时已有的角色：已有的总能取消；没有的只有自己覆盖得了才能勾上。 */
  initial: readonly number[]
  error?: string
}) {
  const legendId = useId()
  const privileged = privilegedKeys(ctx.registry)
  return (
    <fieldset className="flex flex-col gap-1.5" aria-describedby={error ? `${legendId}-error` : undefined}>
      <legend id={legendId} className="mb-1.5 flex items-center gap-1.5 text-sm font-medium text-ink">
        角色
        {lockReason && <LockHint what="角色" reason={lockReason} />}
      </legend>
      {ctx.roles.length === 0 ? (
        <p className="text-sm text-ink3">没有角色</p>
      ) : (
        <ul className="flex flex-col divide-y divide-line rounded-md border border-line">
          {ctx.roles.map((role) => {
            const checked = value.includes(role.id)
            const missing = role.permissions.filter((k) => !ctx.actor.perms.has(k))
            const locked = !checked && !initial.includes(role.id) && missing.length > 0
            const id = `${legendId}-${role.id}`
            return (
              <li key={role.id} className={cn('flex items-start gap-2.5 px-3 py-2', locked && 'bg-bg')}>
                <input
                  id={id}
                  type="checkbox"
                  checked={checked}
                  disabled={disabled || locked}
                  onChange={(event) => onChange(event.target.checked ? [...value, role.id] : value.filter((r) => r !== role.id))}
                  className="mt-0.5 size-4 shrink-0 accent-acc disabled:cursor-not-allowed"
                />
                <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                  <label htmlFor={id} className={cn('flex flex-wrap items-center gap-x-2 gap-y-1 text-sm', locked || disabled ? 'text-ink2' : 'text-ink')}>
                    <span className="font-medium">{role.display_name}</span>
                    <code className="font-mono text-xs text-ink3">{role.name}</code>
                    {role.is_system && <Badge>系统角色</Badge>}
                    {role.permissions.some((k) => privileged.has(k)) && <Badge tone="warn">要双因素认证</Badge>}
                  </label>
                  <p className="text-xs text-ink3 tabular-nums">{roleSummary(role, ctx.registry)}</p>
                </div>
                {/* 整组锁着（改自己）时只在标题旁一把锁，行里不再重复 */}
                {locked && !disabled && <LockHint what={role.display_name} reason={`超出你的权限：${labelsOf(ctx.registry, missing)}`} className="mt-0.5" />}
              </li>
            )
          })}
        </ul>
      )}
      {error && (
        <p id={`${legendId}-error`} role="alert" className="text-xs text-bad">
          {error}
        </p>
      )}
    </fieldset>
  )
}

// ───────────────────────── 保存后的权限（表单里实时看）─────────────────────────

function AccessPreviewPanel({ user, draft, preview, ctx }: { user: AdminUser | null; draft: UserDraft; preview: AccessPreview; ctx: FormContext }) {
  const keys = ctx.registry.map((n) => n.key)
  const explain = useMemo(
    () => explainNodes(accountPatterns(draft.role_ids, draft.nodes, ctx.roles), keys),
    [draft.role_ids, draft.nodes, ctx.roles, keys],
  )
  const totpPending = preview.needsTotp
  const changed = user ? preview.gained.length + preview.lost.length : preview.after.size
  return (
    <section aria-label="保存后的实际权限" className="flex flex-col gap-2">
      <p className="flex flex-wrap items-center gap-2 text-sm font-medium text-ink">
        保存后的实际权限
        <span className="text-xs font-normal text-ink3 tabular-nums">
          {preview.after.size} 项{user && changed > 0 ? ` · +${preview.gained.length} −${preview.lost.length}` : ''}
        </span>
        {totpPending && (
          <StatusTag tone="warn" className="font-normal">
            {preview.newlyNeedsTotp || !user ? '需设置双因素身份认证' : '特权未生效'}
          </StatusTag>
        )}
      </p>
      {preview.problems.map((p) => (
        <p key={p} role="alert" className="rounded-md bg-badbg px-3 py-1.5 text-sm text-bad">
          {p}
        </p>
      ))}
      <PermissionList
        registry={ctx.registry}
        explain={explain}
        totpPending={totpPending}
        gained={user ? new Set(preview.gained) : undefined}
        lost={user ? new Set(preview.lost) : undefined}
      />
    </section>
  )
}

// ───────────────────────── 第一步：填写 ─────────────────────────

type FormStepProps = {
  user: AdminUser | null
  draft: UserDraft
  setDraft: (patch: Partial<UserDraft>) => void
  errors: DraftErrors
  preview: AccessPreview
  ctx: FormContext
  pending: boolean
  problem: AdminErrorView | null
  onCancel: () => void
  onNext: () => void
  /** 只改了显示名（或什么都没改）：直接保存，不用核对。 */
  saveDirectly: boolean
}

function FormStep({ user, draft, setDraft, errors, preview, ctx, pending, problem, onCancel, onNext, saveDirectly }: FormStepProps) {
  const self = user !== null && user.id === ctx.actor.id
  const accessLocked = self
  // 自己绑定的成员按服务端给的 self_member：any 照常选；unbind 只能清掉（名单里只留现在绑定的这位，清错了还能选回来）；locked 不能改
  const memberMode = user && self ? selfMemberMode(user) : 'any'
  const memberOptions = memberMode === 'unbind' ? ctx.members?.filter((m) => m.id === user?.member_id) : ctx.members
  const memberLock =
    memberMode === 'unbind'
      ? '换绑会多看到别人的数据'
      : memberMode === 'locked'
        ? user?.self_member === 'unbind_only'
          ? '绑定会多看到别人的数据'
          : SELF_LOCK
        : null
  const initialRoles = useMemo(() => user?.roles.map((r) => r.id) ?? [], [user])
  const base = useMemo(() => rolePatterns(draft.role_ids, ctx.roles), [draft.role_ids, ctx.roles])

  return (
    <form
      noValidate
      className="contents"
      onSubmit={(event: React.FormEvent) => {
        event.preventDefault()
        onNext()
      }}
    >
      <DialogHeader>
        <DialogTitle>{user ? `编辑「${user.display_name}」` : '新建账号'}</DialogTitle>
      </DialogHeader>
      <DialogBody className="flex flex-col gap-4">
        <div className="grid gap-4 sm:grid-cols-2">
          <FormField label="用户名" error={errors.username} labelAfter={user && <LockHint what="用户名" reason="建好后不能改" />}>
            {(aria) => (
              <Input
                {...aria}
                value={draft.username}
                autoComplete="off"
                autoCapitalize="none"
                spellCheck={false}
                autoFocus={!user}
                // 建好后不能改：编辑时只读
                readOnly={pending || user !== null}
                maxLength={32}
                placeholder={user ? undefined : 'xiaowang'}
                onChange={(event) => setDraft({ username: event.target.value })}
                className={cn(FIELD_INPUT_CLASS, 'font-mono')}
              />
            )}
          </FormField>
          <FormField label="显示名" error={errors.display_name}>
            {(aria) => (
              <Input
                {...aria}
                value={draft.display_name}
                autoComplete="off"
                autoFocus={user !== null}
                readOnly={pending}
                onChange={(event) => setDraft({ display_name: event.target.value })}
                className={FIELD_INPUT_CLASS}
              />
            )}
          </FormField>
        </div>

        <FormField label="绑定的成员" error={errors.member} labelAfter={memberLock && <LockHint what="绑定的成员" reason={memberLock} />}>
          {(aria) => (
            <MemberPicker
              {...aria}
              options={memberOptions}
              value={draft.member_id}
              onChange={(member_id) => setDraft({ member_id })}
              disabled={memberMode === 'locked' || pending}
            />
          )}
        </FormField>

        <RoleChoices
          ctx={ctx}
          value={draft.role_ids}
          onChange={(role_ids) => setDraft({ role_ids })}
          disabled={accessLocked || pending}
          lockReason={accessLocked ? SELF_LOCK : undefined}
          initial={initialRoles}
          error={errors.roles}
        />

        <FormField
          label="授权组件"
          error={errors.components}
          labelAfter={
            accessLocked ? (
              <LockHint what="授权组件" reason={SELF_LOCK} />
            ) : (
              !ctx.canGrantComponents && <LockHint what="授权组件" reason={COMPONENT_GRANT_RULE} />
            )
          }
        >
          {(aria) =>
            ctx.canGrantComponents ? (
              <ComponentPicker
                {...aria}
                options={ctx.canListComponents ? ctx.components : undefined}
                value={draft.component_ids}
                onChange={(component_ids) => setDraft({ component_ids })}
                disabled={accessLocked || pending}
              />
            ) : (
              <p id={aria.id} className="text-sm text-ink2 tabular-nums">
                {draft.component_ids.length}
              </p>
            )
          }
        </FormField>

        <details open={draft.nodes.length > 0} className="motion-details group rounded-md border border-line">
          <summary className="cursor-pointer list-none px-3 py-2 text-sm font-medium text-ink marker:hidden">
            <span className="mr-1.5 inline-block text-ink3 transition-transform group-open:rotate-90">›</span>
            单独写法
            {accessLocked && <LockHint what="单独写法" reason={SELF_LOCK} className="ml-1.5" />}
            <span className="ml-2 text-xs font-normal text-ink3 tabular-nums">{draft.nodes.length}</span>
            {draft.nodes.slice(0, 4).map((p) => (
              <PatternCode key={p} pattern={p} className="mr-1" />
            ))}
          </summary>
          <div className="border-t border-line px-3 py-3">
            <NodePicker
              registry={ctx.registry}
              value={draft.nodes}
              onChange={(nodes) => setDraft({ nodes })}
              self={USER_SOURCE}
              base={base}
              actorPerms={ctx.actor.perms}
              disabled={accessLocked || pending}
            />
            {errors.nodes && (
              <p role="alert" className="mt-2 text-xs text-bad">
                {errors.nodes}
              </p>
            )}
          </div>
        </details>

        {!self && <AccessPreviewPanel user={user} draft={draft} preview={preview} ctx={ctx} />}
        <AdminProblem problem={problem} />
      </DialogBody>
      <DialogFooter>
        <Button onClick={onCancel} disabled={pending}>
          取消
        </Button>
        <Button type="submit" variant="primary" loading={pending} disabled={preview.problems.length > 0}>
          {saveDirectly ? '保存' : '下一步：核对'}
        </Button>
      </DialogFooter>
    </form>
  )
}

// ───────────────────────── 第二步：核对 ─────────────────────────

function ReviewStep({
  user,
  draft,
  preview,
  ctx,
  pending,
  problem,
  onBack,
  onConfirm,
}: {
  user: AdminUser | null
  draft: UserDraft
  preview: AccessPreview
  ctx: FormContext
  pending: boolean
  problem: AdminErrorView | null
  onBack: () => void
  onConfirm: () => void
}) {
  const rows = describeChanges(user, draft, { roles: ctx.roles, members: ctx.members, components: ctx.components })
  const facts = editConsequences(user, draft, preview, { roles: ctx.roles, members: ctx.members, components: ctx.components })
  const keys = ctx.registry.map((n) => n.key)
  const explain = explainNodes(accountPatterns(draft.role_ids, draft.nodes, ctx.roles), keys)
  return (
    <>
      <DialogHeader>
        <DialogTitle>{user ? `核对「${user.display_name}」的改动` : `核对：新建账号「${draft.display_name.trim()}」`}</DialogTitle>
      </DialogHeader>
      <DialogBody className="flex flex-col gap-4">
        <dl className="grid grid-cols-[auto_1fr] gap-x-5 gap-y-1.5 rounded-md border border-line bg-bg px-3 py-2 text-sm">
          {rows.map((row) => (
            <div key={row.label} className="contents">
              <dt className="text-ink3">{row.label}</dt>
              <dd className="min-w-0 break-words text-ink">
                {row.kind === 'value' ? (
                  row.before === null ? (
                    row.after
                  ) : (
                    <>
                      <span className="text-ink2 line-through">{row.before}</span>
                      <span aria-hidden className="mx-1.5 text-ink3">
                        →
                      </span>
                      <span className="sr-only">改成</span>
                      <span className="font-medium">{row.after}</span>
                    </>
                  )
                ) : (
                  <span className="flex flex-wrap gap-1">
                    {user === null && row.after.map((v) => <Badge key={v}>{v}</Badge>)}
                    {user !== null &&
                      row.added.map((v) => (
                        <Badge key={`+${v}`} tone="ok">
                          加上 {v}
                        </Badge>
                      ))}
                    {user !== null &&
                      row.removed.map((v) => (
                        <Badge key={`-${v}`} tone="bad">
                          去掉 {v}
                        </Badge>
                      ))}
                  </span>
                )}
              </dd>
            </div>
          ))}
        </dl>

        {facts.length > 0 && (
          <p aria-label="保存后" className="flex flex-wrap gap-1.5">
            {facts.map((f) => (
              <StatusTag key={f} tone="warn">
                {f}
              </StatusTag>
            ))}
          </p>
        )}
        {user ? (
          <section aria-label="实际权限的变化" className="flex flex-col gap-1.5">
            <h3 className="text-sm font-medium text-ink">实际权限的变化</h3>
            {preview.gained.length + preview.lost.length === 0 ? (
              <p className="text-sm text-ink3">不变</p>
            ) : (
              <PermissionDelta registry={ctx.registry} gained={preview.gained} lost={preview.lost} />
            )}
          </section>
        ) : (
          <section aria-label="他会有的权限" className="flex flex-col gap-1.5">
            <h3 className="text-sm font-medium text-ink">
              实际权限 <span className="text-xs font-normal text-ink3 tabular-nums">{preview.after.size} 项</span>
            </h3>
            <PermissionList registry={ctx.registry} explain={explain} totpPending={preview.needsTotp} provenance={false} />
          </section>
        )}

        {preview.problems.map((p) => (
          <p key={p} role="alert" className="rounded-md bg-badbg px-3 py-1.5 text-sm text-bad">
            {p}
          </p>
        ))}
        <AdminProblem problem={problem} />
      </DialogBody>
      <DialogFooter>
        <Button onClick={onBack} disabled={pending}>
          返回修改
        </Button>
        <Button variant="primary" loading={pending} disabled={preview.problems.length > 0} onClick={onConfirm}>
          {user ? '确认保存' : '确认新建'}
        </Button>
      </DialogFooter>
    </>
  )
}

// ───────────────────────── 对话框 ─────────────────────────

function FormSteps({ target, ctx, onClose, onBusy }: { target: FormTarget; ctx: FormContext; onClose: () => void; onBusy: (busy: boolean) => void }) {
  const user = target.mode === 'edit' ? target.user : null
  const [initialDraft] = useState<UserDraft>(() => draftOf(user))
  const [draft, setDraftState] = useState<UserDraft>(initialDraft)
  const [step, setStep] = useState<'form' | 'review'>('form')
  const [errors, setErrors] = useState<DraftErrors>({})
  const [problem, setProblem] = useState<AdminErrorView | null>(null)
  const [created, setCreated] = useState<{ user: AdminUser; password: string } | null>(null)
  const self = user !== null && user.id === ctx.actor.id
  const keys = useMemo(() => ctx.registry.map((n) => n.key), [ctx.registry])

  const onError = (error: unknown) => {
    const view = adminErrorOf(error, '保存失败')
    if (view.field && view.field !== 'name') {
      // 字段的问题回到表单，写在对应的框下面
      setErrors({ [view.field]: view.detail })
      setProblem(null)
      setStep('form')
    } else setProblem(view)
  }
  const create = useCreateAdminUser({ onError })
  const update = useUpdateAdminUser({ onError })
  const pending = create.isPending || update.isPending
  // 改过（或已经到了核对那一步）先问；建好之后显示临时密码那一步由外面的 busy 管
  useDialogForm({ dirty: created === null && (step === 'review' || formChanged(initialDraft, draft)), busy: pending })

  const setDraft = (patch: Partial<UserDraft>) => {
    setDraftState((d) => ({ ...d, ...patch }))
    if (Object.keys(errors).length > 0) setErrors({})
    if (problem) setProblem(null)
  }

  const preview = useMemo(() => previewAccess(user, draft, ctx.roles, ctx.registry, ctx.actor), [user, draft, ctx.roles, ctx.registry, ctx.actor])
  const patch = user ? userPatchOf(user, draft, { self, canGrantComponents: ctx.canGrantComponents }) : null
  const saveDirectly = user !== null && (patch === null || !touchesAccess(patch))

  const finishCreate = useCallback(() => {
    toast.success(`已新建账号「${created?.user.display_name ?? ''}」`)
    onClose()
  }, [created, onClose])

  // 新建成功后换成临时密码（同一个对话框里，高度也跟着过渡）
  if (created) {
    return (
      <DialogStepHeight step="created">
        <TempPasswordPanel user={created.user} password={created.password} reason="created" onDone={finishCreate} />
      </DialogStepHeight>
    )
  }

  const save = () => {
    if (pending) return
    setProblem(null)
    onBusy(true)
    if (!user) {
      create.mutate(createInputOf(draft, { canGrantComponents: ctx.canGrantComponents }), {
        onSuccess: (result) => {
          // 临时密码只放进这个对话框自己的状态；变更的结果立即清掉，不在缓存里多留。显示密码期间对话框保持「忙」
          setCreated({ user: result.user, password: result.temp_password })
          create.reset()
        },
        onError: () => onBusy(false),
      })
      return
    }
    if (!patch) {
      onBusy(false)
      onClose()
      return
    }
    update.mutate(
      { id: user.id, patch },
      {
        onSuccess: (saved) => {
          toast.success(`已保存「${saved.display_name}」`)
          onClose()
        },
        onSettled: () => onBusy(false),
      },
    )
  }

  const next = () => {
    const others = ctx.users.filter((u) => u.id !== user?.id).map((u) => u.username)
    const found = checkDraft(draft, user ? 'edit' : 'create', others, keys)
    if (Object.keys(found).length > 0) {
      setErrors(found)
      return
    }
    if (preview.problems.length > 0) return
    if (saveDirectly) save()
    else setStep('review')
  }

  let body: React.ReactNode
  if (step === 'review') {
    body = (
      <ReviewStep
        user={user}
        draft={draft}
        preview={preview}
        ctx={ctx}
        pending={pending}
        problem={problem}
        onBack={() => {
          setProblem(null)
          setStep('form')
        }}
        onConfirm={save}
      />
    )
  } else {
    body = (
      <FormStep
        user={user}
        draft={draft}
        setDraft={setDraft}
        errors={errors}
        preview={preview}
        ctx={ctx}
        pending={pending}
        problem={problem}
        onCancel={onClose}
        onNext={next}
        saveDirectly={saveDirectly}
      />
    )
  }
  // 填写 ↔ 核对换步时高度平滑过渡，底部按钮跟着走
  return <DialogStepHeight step={step}>{body}</DialogStepHeight>
}

/**
 * 新建账号、编辑账号：先填写（实时看保存后的权限），再核对（改了什么、权限多了少了什么、对他现在的登录有什么影响），
 * 才提交。新建成功后在同一个对话框里显示临时密码，确认交给对方之后才能关。
 */
export function UserFormDialog({ target, ctx, onClose }: { target: FormTarget | null; ctx: FormContext; onClose: () => void }) {
  const [shown, setShown] = useState<FormTarget | null>(target)
  if (target && target !== shown) setShown(target)
  const [busy, setBusy] = useState(false)
  const close = useCallback(() => {
    setBusy(false)
    onClose()
  }, [onClose])
  return (
    <GuardedDialog open={target !== null} onClose={() => !busy && close()} disablePointerDismissal={busy}>
      <DialogContent className="max-w-2xl" showCloseButton={!busy}>
        {shown && (
          <FormSteps
            key={shown.mode === 'edit' ? `edit-${shown.user.id}` : 'create'}
            target={shown}
            ctx={ctx}
            onClose={close}
            onBusy={setBusy}
          />
        )}
      </DialogContent>
    </GuardedDialog>
  )
}
