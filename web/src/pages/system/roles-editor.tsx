import { cn } from 'cn'
import { useCallback, useMemo, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { useCreateAdminRole, useUpdateAdminRole } from '@/api/queries/admin'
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
import { formChanged, useDialogForm } from '@/components/app/use-unsaved-guard'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { FIELD_INPUT_CLASS, FormField } from '@/components/app/form-field'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { resolveWith } from '@/lib/perm'
import type { AdminRole, AdminUser, PermissionNodeInfo, RolePatch } from '@/types/admin'

import { NodePicker } from './roles-node-picker'
import {
  countFullAdmins,
  explainNodes,
  labelsOf,
  patternDiff,
  permissionDiff,
  privilegedKeys,
  roleChangeImpact,
  roleEditability,
  type ActorInfo,
  type HolderImpact,
  type PatternSource,
  type RoleEditability,
} from './roles-model'
import { PatternCode, PermissionDelta, PermissionList } from './roles-perm-view'
import { AdminProblem } from './users-actions'
import { adminErrorOf } from './users-errors'
import type { AdminErrorView } from './users-model'

export type RoleTarget = { mode: 'create' } | { mode: 'edit'; role: AdminRole }

export type RoleContext = {
  roles: readonly AdminRole[]
  registry: readonly PermissionNodeInfo[]
  /** 全部账号；没有 admin.users 时读不到，为 null（这时持有者是谁交给服务端判断）。 */
  users: readonly AdminUser[] | null
  actor: ActorInfo
  canManage: boolean
}

const ROLE_NAME_RE = /^[a-z][a-z0-9_-]{1,31}$/

type Draft = { name: string; display_name: string; description: string; nodes: string[] }
type Errors = Partial<Record<'name' | 'display_name' | 'description', string>>

function checkRoleDraft(draft: Draft, creating: boolean, roles: readonly AdminRole[]): Errors {
  const errors: Errors = {}
  if (creating) {
    const name = draft.name.trim().toLowerCase()
    if (!ROLE_NAME_RE.test(name)) errors.name = '角色标识只能用小写字母开头的 2-32 位小写字母、数字、下划线或短横线'
    else if (roles.some((r) => r.name === name)) errors.name = '角色标识已存在'
  }
  const len = [...draft.display_name.trim()].length
  if (len < 1 || len > 32) errors.display_name = '显示名应为 1–32 个字符'
  if ([...draft.description.trim()].length > 200) errors.description = '描述不能超过 200 个字符'
  return errors
}

/** 这次改动的样子：写法、生效权限的增减，持有者受的影响，以及服务端一定会拒绝的地方。 */
function useRolePlan(role: AdminRole | null, draft: Draft, ctx: RoleContext) {
  return useMemo(() => {
    const keys = ctx.registry.map((n) => n.key)
    const before = role ? role.nodes : []
    const patterns = patternDiff(before, draft.nodes)
    const perms = permissionDiff(role ? role.permissions : [], resolveWith(draft.nodes, keys), keys)
    const after = resolveWith(draft.nodes, keys)
    const missing = keys.filter((k) => after.has(k) && !ctx.actor.perms.has(k))
    const problems: string[] = []
    if (missing.length > 0) problems.push(`这个角色会放行你自己没有的权限：${labelsOf(ctx.registry, missing)}。服务端会拒绝（防提权：不能授予你自己没有的权限）。`)
    let impact: HolderImpact[] | null = null
    if (role && ctx.users) {
      impact = roleChangeImpact(role.id, draft.nodes, ctx.users, ctx.roles, ctx.registry)
      const beforeAdmins = countFullAdmins(ctx.users, ctx.roles, keys)
      const afterAdmins = countFullAdmins(ctx.users, ctx.roles, keys, { roleId: role.id, nodes: draft.nodes })
      if (beforeAdmins > 0 && afterAdmins === 0) {
        problems.push('改完后没有全权限的启用账号')
      }
    }
    return { patterns, perms, after, impact, problems }
  }, [role, draft.nodes, ctx])
}

/** 受影响的账号：一行一个（账号、获得、失去、要不要设置双因素身份认证）；权限不变的只计数。 */
export function ImpactList({ impact, registry }: { impact: readonly HolderImpact[]; registry: readonly PermissionNodeInfo[] }) {
  const changed = impact.filter((i) => i.gained.length + i.lost.length > 0)
  const unchanged = impact.length - changed.length
  return (
    <div className="flex flex-col gap-1">
      {changed.length > 0 && (
        <div className="rounded-md border border-line">
          <Table density="compact">
            <TableCaption>受影响的账号</TableCaption>
            <TableHeader>
              <TableRow>
                <TableHead>账号</TableHead>
                <TableHead>获得</TableHead>
                <TableHead>失去</TableHead>
                <TableHead>下一次操作</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {changed.map(({ user, gained, lost, needsTotp }) => (
                <TableRow key={user.id}>
                  <TableRowHeader className="font-normal">
                    {user.display_name}
                    {!user.is_active && <Badge className="ml-1.5">已停用</Badge>}
                  </TableRowHeader>
                  <TableCell className="max-w-56 whitespace-normal text-ok">{gained.length > 0 ? labelsOf(registry, gained) : <span className="text-ink3">—</span>}</TableCell>
                  <TableCell className="max-w-56 whitespace-normal text-bad">{lost.length > 0 ? labelsOf(registry, lost) : <span className="text-ink3">—</span>}</TableCell>
                  <TableCell className="text-ink2">{needsTotp && gained.length > 0 ? '须设置双因素身份认证' : '按新权限'}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      {unchanged > 0 && <p className="text-xs text-ink3 tabular-nums">实际权限不变 {unchanged}</p>}
    </div>
  )
}

// ───────────────────────── 填写 ─────────────────────────

type FormProps = {
  role: AdminRole | null
  draft: Draft
  setDraft: (patch: Partial<Draft>) => void
  errors: Errors
  editability: RoleEditability
  ctx: RoleContext
  plan: ReturnType<typeof useRolePlan>
  pending: boolean
  problem: AdminErrorView | null
  onCancel: () => void
  onNext: () => void
  saveDirectly: boolean
}

function RoleForm({ role, draft, setDraft, errors, editability, ctx, plan, pending, problem, onCancel, onNext, saveDirectly }: FormProps) {
  const keys = ctx.registry.map((n) => n.key)
  const self: PatternSource = useMemo(() => ({ kind: 'role', id: role?.id ?? 0, name: draft.display_name.trim() || '新角色' }), [role, draft.display_name])
  const explain = useMemo(() => explainNodes(draft.nodes.map((pattern) => ({ pattern, source: self })), keys), [draft.nodes, self, keys])
  const privileged = [...plan.after].filter((k) => privilegedKeys(ctx.registry).has(k))
  const readOnly = !editability.meta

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
        <DialogTitle>{role ? (readOnly ? `角色「${role.display_name}」` : `编辑角色「${role.display_name}」`) : '新建角色'}</DialogTitle>
      </DialogHeader>
      <DialogBody className="flex flex-col gap-4">
        {editability.reasons.map((reason) => (
          <p key={reason} className="flex flex-wrap items-center gap-2 text-sm text-ink2">
            <Badge>{editability.meta ? '权限只读' : '只读'}</Badge>
            {reason}
          </p>
        ))}
        <div className="grid gap-4 sm:grid-cols-2">
          {!role && (
            <FormField label="标识" error={errors.name}>
              {(aria) => (
                <Input
                  {...aria}
                  value={draft.name}
                  autoComplete="off"
                  autoCapitalize="none"
                  spellCheck={false}
                  autoFocus
                  readOnly={pending}
                  placeholder="例如 artist"
                  onChange={(event) => setDraft({ name: event.target.value })}
                  className={cn(FIELD_INPUT_CLASS, 'font-mono')}
                />
              )}
            </FormField>
          )}
          <FormField label="名称" error={errors.display_name}>
            {(aria) => (
              <Input
                {...aria}
                value={draft.display_name}
                autoComplete="off"
                readOnly={pending || readOnly}
                placeholder="例如 美术"
                onChange={(event) => setDraft({ display_name: event.target.value })}
                className={FIELD_INPUT_CLASS}
              />
            )}
          </FormField>
        </div>
        <FormField label="说明" optional error={errors.description}>
          {(aria) => (
            <Textarea
              {...aria}
              rows={2}
              value={draft.description}
              readOnly={pending || readOnly}
              onChange={(event) => setDraft({ description: event.target.value })}
              className="text-sm"
            />
          )}
        </FormField>

        <section aria-label="权限" className="flex flex-col gap-2">
          <h3 className="text-sm font-medium text-ink">
            权限
            <span className="ml-2 text-xs font-normal text-ink3 tabular-nums">
              {plan.after.size} 项{privileged.length > 0 ? ` · 要双因素认证 ${privileged.length}` : ''}
            </span>
          </h3>
          {editability.nodes ? (
            <NodePicker
              registry={ctx.registry}
              value={draft.nodes}
              onChange={(nodes) => setDraft({ nodes })}
              self={self}
              actorPerms={ctx.actor.perms}
              disabled={pending}
            />
          ) : (
            <>
              <div className="flex flex-wrap items-center gap-1.5 text-xs text-ink2">
                <span className="text-ink3">写法</span>
                {draft.nodes.length === 0 ? <span className="text-ink3">—</span> : draft.nodes.map((p) => <PatternCode key={p} pattern={p} />)}
              </div>
              <PermissionList registry={ctx.registry} explain={explain} />
            </>
          )}
        </section>
        {plan.problems.map((p) => (
          <p key={p} role="alert" className="rounded-md bg-badbg px-3 py-1.5 text-sm text-bad">
            {p}
          </p>
        ))}
        <AdminProblem problem={problem} />
      </DialogBody>
      <DialogFooter>
        <Button onClick={onCancel} disabled={pending}>
          {readOnly ? '关闭' : '取消'}
        </Button>
        {!readOnly && (
          <Button type="submit" variant="primary" loading={pending} disabled={plan.problems.length > 0}>
            {saveDirectly ? '保存' : '下一步：核对'}
          </Button>
        )}
      </DialogFooter>
    </form>
  )
}

// ───────────────────────── 核对 ─────────────────────────

function RoleReview({
  role,
  draft,
  ctx,
  plan,
  pending,
  problem,
  onBack,
  onConfirm,
}: {
  role: AdminRole | null
  draft: Draft
  ctx: RoleContext
  plan: ReturnType<typeof useRolePlan>
  pending: boolean
  problem: AdminErrorView | null
  onBack: () => void
  onConfirm: () => void
}) {
  const keys = ctx.registry.map((n) => n.key)
  const explain = explainNodes(draft.nodes.map((pattern) => ({ pattern, source: { kind: 'role', id: role?.id ?? 0, name: draft.display_name.trim() } as const })), keys)
  return (
    <>
      <DialogHeader>
        <DialogTitle>{role ? `核对角色「${role.display_name}」的改动` : `核对：新建角色「${draft.display_name.trim()}」`}</DialogTitle>
      </DialogHeader>
      <DialogBody className="flex flex-col gap-4">
        {role ? (
          <>
            <section aria-label="写法的变化" className="flex flex-col gap-1.5">
              <h3 className="text-sm font-medium text-ink">写法的变化</h3>
              {plan.patterns.added.length + plan.patterns.removed.length === 0 ? (
                <p className="text-sm text-ink3">不变</p>
              ) : (
                <ul className="flex flex-col gap-1 text-sm">
                  {plan.patterns.added.map((p) => (
                    <li key={`+${p}`} className="flex items-center gap-2">
                      <Badge tone="ok">加上</Badge>
                      <PatternCode pattern={p} />
                    </li>
                  ))}
                  {plan.patterns.removed.map((p) => (
                    <li key={`-${p}`} className="flex items-center gap-2">
                      <Badge tone="bad">去掉</Badge>
                      <PatternCode pattern={p} />
                    </li>
                  ))}
                </ul>
              )}
            </section>
            <section aria-label="这个角色放行的权限" className="flex flex-col gap-1.5">
              <h3 className="text-sm font-medium text-ink">放行的权限</h3>
              {plan.perms.gained.length + plan.perms.lost.length === 0 ? (
                <p className="text-sm text-ink3 tabular-nums">不变（{plan.after.size} 项）</p>
              ) : (
                <PermissionDelta registry={ctx.registry} gained={plan.perms.gained} lost={plan.perms.lost} />
              )}
            </section>
            <section aria-label="会影响的账号" className="flex flex-col gap-1.5">
              <h3 className="text-sm font-medium text-ink">
                持有人数 <span className="text-xs font-normal text-ink3 tabular-nums">{role.user_count}</span>
              </h3>
              {role.user_count > 0 && plan.impact && <ImpactList impact={plan.impact} registry={ctx.registry} />}
            </section>
          </>
        ) : (
          <section aria-label="新角色放行的权限" className="flex flex-col gap-1.5">
            <h3 className="text-sm font-medium text-ink">
              <span className="font-mono">{draft.name.trim().toLowerCase()}</span>
              <span className="ml-2 text-xs font-normal text-ink3 tabular-nums">{plan.after.size} 项</span>
            </h3>
            <PermissionList registry={ctx.registry} explain={explain} provenance={false} />
          </section>
        )}
        {plan.problems.map((p) => (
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
        <Button variant="primary" loading={pending} disabled={plan.problems.length > 0} onClick={onConfirm}>
          {role ? '确认保存' : '确认新建'}
        </Button>
      </DialogFooter>
    </>
  )
}

// ───────────────────────── 对话框 ─────────────────────────

function RoleSteps({ target, ctx, onClose, onBusy }: { target: RoleTarget; ctx: RoleContext; onClose: () => void; onBusy: (b: boolean) => void }) {
  const role = target.mode === 'edit' ? target.role : null
  const [initialDraft] = useState<Draft>(() => ({
    name: role?.name ?? '',
    display_name: role?.display_name ?? '',
    description: role?.description ?? '',
    // 原样保留（含通配、否定、不认识的写法）：保存时整组交给服务端
    nodes: role ? [...role.nodes] : [],
  }))
  const [draft, setDraftState] = useState<Draft>(initialDraft)
  const [step, setStep] = useState<'form' | 'review'>('form')
  const [errors, setErrors] = useState<Errors>({})
  const [problem, setProblem] = useState<AdminErrorView | null>(null)
  const holders = role && ctx.users ? ctx.users.filter((u) => u.roles.some((r) => r.id === role.id)) : null
  const editability: RoleEditability = role
    ? roleEditability(role, ctx.actor, ctx.canManage, holders, ctx.registry)
    : { meta: ctx.canManage, nodes: ctx.canManage, remove: false, reasons: [] }
  const plan = useRolePlan(role, draft, ctx)

  const onError = (error: unknown) => {
    const view = adminErrorOf(error, '保存失败')
    if (view.field === 'name') {
      setErrors({ name: view.detail })
      setStep('form')
    } else setProblem(view)
  }
  const create = useCreateAdminRole({ onError })
  const update = useUpdateAdminRole({ onError })
  const pending = create.isPending || update.isPending
  useDialogForm({ dirty: step === 'review' || formChanged(initialDraft, draft), busy: pending })

  const setDraft = (patch: Partial<Draft>) => {
    setDraftState((d) => ({ ...d, ...patch }))
    if (Object.keys(errors).length > 0) setErrors({})
    if (problem) setProblem(null)
  }

  const patch: RolePatch = {}
  if (role) {
    if (draft.display_name.trim() !== role.display_name) patch.display_name = draft.display_name.trim()
    if (draft.description.trim() !== role.description) patch.description = draft.description.trim()
    const d = patternDiff(role.nodes, draft.nodes)
    if (d.added.length + d.removed.length > 0) patch.nodes = [...new Set(draft.nodes)].toSorted()
  }
  const saveDirectly = role !== null && patch.nodes === undefined

  const done = useCallback(
    (saved: AdminRole, creating: boolean) => {
      toast.success(creating ? `已新建角色「${saved.display_name}」` : `已保存角色「${saved.display_name}」`)
      onClose()
    },
    [onClose],
  )

  const save = () => {
    if (pending) return
    setProblem(null)
    onBusy(true)
    const settle = { onSettled: () => onBusy(false) }
    if (!role) {
      create.mutate(
        { name: draft.name.trim().toLowerCase(), display_name: draft.display_name.trim(), description: draft.description.trim(), nodes: draft.nodes },
        { ...settle, onSuccess: (saved) => done(saved, true) },
      )
      return
    }
    if (Object.keys(patch).length === 0) {
      onBusy(false)
      onClose()
      return
    }
    update.mutate({ id: role.id, patch }, { ...settle, onSuccess: (saved) => done(saved, false) })
  }

  const next = () => {
    const found = checkRoleDraft(draft, role === null, ctx.roles)
    if (Object.keys(found).length > 0) {
      setErrors(found)
      return
    }
    if (plan.problems.length > 0) return
    if (saveDirectly) save()
    else setStep('review')
  }

  if (step === 'review') {
    return (
      <RoleReview
        role={role}
        draft={draft}
        ctx={ctx}
        plan={plan}
        pending={pending}
        problem={problem}
        onBack={() => {
          setProblem(null)
          setStep('form')
        }}
        onConfirm={save}
      />
    )
  }
  return (
    <RoleForm
      role={role}
      draft={draft}
      setDraft={setDraft}
      errors={errors}
      editability={editability}
      ctx={ctx}
      plan={plan}
      pending={pending}
      problem={problem}
      onCancel={onClose}
      onNext={next}
      saveDirectly={saveDirectly}
    />
  )
}

/**
 * 新建、编辑（或只是查看）一个角色：勾选权限节点、通配和否定的写法；保存前核对写法和权限的增减、会影响的账号。
 * 系统角色、自己管不了的角色只能看。
 */
export function RoleEditorDialog({ target, ctx, onClose }: { target: RoleTarget | null; ctx: RoleContext; onClose: () => void }) {
  const [shown, setShown] = useState<RoleTarget | null>(target)
  if (target && target !== shown) setShown(target)
  const [busy, setBusy] = useState(false)
  const close = useCallback(() => {
    setBusy(false)
    onClose()
  }, [onClose])
  return (
    <GuardedDialog open={target !== null} onClose={() => !busy && close()} disablePointerDismissal={busy}>
      <DialogContent className="max-w-3xl" showCloseButton={!busy}>
        {shown && (
          <RoleSteps key={shown.mode === 'edit' ? `edit-${shown.role.id}` : 'create'} target={shown} ctx={ctx} onClose={close} onBusy={setBusy} />
        )}
      </DialogContent>
    </GuardedDialog>
  )
}
