import { useMemo, useState } from 'react'
import { Link } from 'react-router'
import { toast } from 'sonner'

import { errorMessage } from '@/api/http'
import { useAdminUserTokens, useRevokeAdminUserToken } from '@/api/queries/admin'
import { ConfirmDialog } from '@/components/app/confirm-dialog'

import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { useUserListChanges } from '@/components/motion/list-changes'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog, DialogBody, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { PLACEHOLDER, formatDateTime } from '@/lib/format'
import type { AdminRole, AdminUser, ComponentOption, PermissionNodeInfo } from '@/types/admin'
import type { AccessToken } from '@/types/auth'
import type { UnixSeconds } from '@/types/common'
import { activeCount } from '@/pages/account/token-model'
import { TokensTable } from '@/pages/account/tokens-table'

import { useAccess } from '@/app/access'

import { Fact, Facts } from './accounts-parts'
import { auditHref } from './audit-model'
import { accountPatterns, describePattern, explainNodes, isEffective } from './roles-model'
import { PatternCode, PermissionList } from './roles-perm-view'
import {
  SUSPICIOUS_FAILURES,
  USER_FLAGS,
  componentText,
  loginLimits,
  totpStatus,
  userFlags,
  type Availability,
  type ConfirmAction,
  type UserAction,
} from './users-model'

type DetailProps = {
  user: AdminUser
  meId: number
  roles: readonly AdminRole[]
  registry: readonly PermissionNodeInfo[]
  components: readonly ComponentOption[] | undefined
  /** 每个操作对这个账号现在能不能做。 */
  actionsOf: (user: AdminUser) => Record<UserAction, Availability>
  now: UnixSeconds
  onEdit: () => void
  onAction: (action: ConfirmAction) => void
}

const ACTIONS: readonly { action: ConfirmAction; label: string; danger?: boolean }[] = [
  { action: 'unlock', label: '解锁…' },
  { action: 'resetPassword', label: '重置密码…', danger: true },
  { action: 'resetTotp', label: '重置双因素身份认证…', danger: true },
  { action: 'revokeSessions', label: '全部退出…', danger: true },
  { action: 'deactivate', label: '停用…', danger: true },
  { action: 'activate', label: '启用…' },
  { action: 'delete', label: '删除…', danger: true },
]

const muted = <span className="text-ink3">{PLACEHOLDER}</span>

/** 操作：一排按钮；做不了的灰掉，原因写在按钮后面一行。 */
/**
 * 这个账号的访问令牌（同设置 · 工具里的那张表）：能管理这个账号的人可以吊销有效的（身份确认由请求层弹出）；自己的到设置 · 工具里管。
 */
function TokensSection({ user, self, canRevoke, now }: { user: AdminUser; self: boolean; canRevoke: boolean; now: UnixSeconds }) {
  const tokens = useAdminUserTokens(user.id)
  const [revoking, setRevoking] = useState<AccessToken | null>(null)
  const [problem, setProblem] = useState<string | null>(null)
  const revoke = useRevokeAdminUserToken(user.id, { onError: (e) => setProblem(errorMessage(e, '吊销失败')) })
  const list = tokens.data ?? []
  // 吊销的那一个换了位置、高亮一次
  const changes = useUserListChanges(list.map((t) => t.id))
  return (
    <section aria-label="访问令牌" className="flex flex-col gap-2">
      <h3 className="flex flex-wrap items-baseline gap-2 text-sm font-medium text-ink">
        访问令牌
        {tokens.data && <span className="text-xs font-normal text-ink3 tabular-nums">{`有效 ${activeCount(list)} / ${list.length}`}</span>}
        {self && (
          <Link to="/account" className="text-link text-xs font-normal">
            设置 · 工具
          </Link>
        )}
      </h3>
      {tokens.isPending ? (
        <p className="text-xs text-ink3">正在读取…</p>
      ) : tokens.isError ? (
        <p className="text-xs text-bad">{errorMessage(tokens.error, '读取访问令牌失败')}</p>
      ) : list.length === 0 ? (
        <p className="text-xs text-ink3">无</p>
      ) : (
        <div className="overflow-hidden rounded-md border border-line">
          <TokensTable
            tokens={list}
            now={now}
            compact
            caption={`${user.display_name} 的访问令牌`}
            onRevoke={canRevoke && !self ? setRevoking : undefined}
            revokingId={revoke.isPending ? (revoke.variables ?? null) : null}
            changes={changes}
          />
        </div>
      )}
      <ConfirmDialog
        open={revoking !== null}
        title={revoking ? `吊销「${user.display_name}」的「${revoking.name}」` : ''}
        consequence={revoking ? `${revoking.prefix}… 将立即失效。` : ''}
        confirmLabel="吊销"
        danger
        pending={revoke.isPending}
        error={problem}
        onCancel={() => {
          setRevoking(null)
          setProblem(null)
        }}
        onConfirm={() => {
          if (!revoking) return
          const target = revoking
          revoke.mutate(target.id, {
            onSuccess: () => {
              changes.markChanged(target.id)
              setRevoking(null)
              toast.success(`已吊销「${user.display_name}」的「${target.name}」`)
            },
          })
        }}
      />
    </section>
  )
}

function ActionsSection({ user, actions, onAction }: { user: AdminUser; actions: Record<UserAction, Availability>; onAction: (a: ConfirmAction) => void }) {
  const rows = ACTIONS.filter((r) => (user.is_active ? r.action !== 'activate' : r.action !== 'deactivate'))
  return (
    <section aria-label="操作">
      <ul className="flex flex-col divide-y divide-line rounded-md border border-line">
        {rows.map((row) => {
          const v = actions[row.action]
          return (
            <li key={row.action} className="flex min-h-9 flex-wrap items-center gap-x-3 gap-y-1 px-3 py-1">
              <Button size="xs" variant={row.danger ? 'danger' : 'default'} disabled={!v.ok} onClick={() => onAction(row.action)} className="w-[9.5rem] justify-start">
                {row.label}
              </Button>
              {!v.ok && <span className="min-w-0 flex-1 text-xs text-ink3">{v.reason}</span>}
            </li>
          )
        })}
      </ul>
    </section>
  )
}

function DetailBody({ user, meId, roles, registry, components, actionsOf, now, onAction }: DetailProps) {
  const can = useAccess()
  const keys = useMemo(() => registry.map((n) => n.key), [registry])
  const explain = useMemo(() => explainNodes(accountPatterns(user.roles.map((r) => r.id), user.nodes, roles), keys), [user, roles, keys])
  const effective = explain.filter(isEffective).length
  const pending = user.totp_required && !user.totp_enabled
  const totp = totpStatus(user)
  const limits = loginLimits(user, now)
  const [showAll, setShowAll] = useState(false)
  const self = user.id === meId

  return (
    <DialogBody className="flex flex-col gap-4">
      <Facts>
        <Fact term="用户名">
          <span className="font-mono">{user.username}</span>
        </Fact>
        <Fact term="成员">{user.member_name ?? muted}</Fact>
        <Fact term="角色" wide>
          {user.roles.length === 0 ? (
            muted
          ) : (
            <span className="flex flex-wrap gap-1">
              {user.roles.map((r) => (
                <Badge key={r.id}>{r.display_name}</Badge>
              ))}
            </span>
          )}
        </Fact>
        {user.nodes.length > 0 && (
          <Fact term="单独写法" wide>
            <ul className="flex flex-col gap-1">
              {user.nodes.map((p) => (
                <li key={p} className="flex flex-wrap items-baseline gap-2">
                  <PatternCode pattern={p} />
                  <span className="text-xs text-ink2">{describePattern(p, registry).text}</span>
                </li>
              ))}
            </ul>
          </Fact>
        )}
        <Fact term="授权组件" wide>
          {user.component_ids.length === 0 ? muted : user.component_ids.map((id) => componentText(id, components)).join('、')}
        </Fact>
        <Fact term="双因素认证">
          <StatusTag tone={totp.tone}>{totp.label}</StatusTag>
        </Fact>
        <Fact term="会话" className="tabular-nums">
          {user.active_sessions}
          {self && (
            <Link to="/account" className="text-link ml-2 text-xs">
              设置 · 工具
            </Link>
          )}
        </Fact>
        <Fact term="已识别浏览器" className="tabular-nums">
          {user.known_devices}
        </Fact>
        <Fact term="上次登录" className="tabular-nums">
          {user.last_login_at ? <Stamp at={user.last_login_at} now={now} /> : muted}
          {user.last_login_ip && <span className="ml-2 text-ink2">{user.last_login_ip}</span>}
        </Fact>
        <Fact term="登录限制">
          {limits.length === 0 ? (
            muted
          ) : (
            <span className="flex flex-wrap gap-1">
              {limits.map((l) => (
                <StatusTag key={l.key} tone={l.tone}>
                  {l.text}
                </StatusTag>
              ))}
            </span>
          )}
        </Fact>
        <Fact term="24h 失败" className="tabular-nums">
          <span className={user.failed_logins_24h >= SUSPICIOUS_FAILURES ? 'text-bad' : user.failed_logins_24h === 0 ? 'text-ink3' : undefined}>
            {user.failed_logins_24h}
          </span>
          {can('audit') && (
            <span className="ml-3 inline-flex gap-3 text-xs">
              <Link to={auditHref({ exact: 'auth.login_failed', target: user.username })} className="text-link">
                登录失败
              </Link>
              <Link to={auditHref({ exact: 'auth.user_locked', target: user.username })} className="text-link">
                锁定
              </Link>
              <Link to={auditHref({ exact: 'auth.user_throttled', target: user.username })} className="text-link">
                限速
              </Link>
            </span>
          )}
        </Fact>
        <Fact term="建于" className="tabular-nums">
          {formatDateTime(user.created_at)}
        </Fact>
      </Facts>

      <section aria-label="实际权限" className="flex flex-col gap-2">
        <div className="flex flex-wrap items-baseline justify-between gap-2">
          <h3 className="text-sm font-medium text-ink">
            实际权限 <span className="ml-1 text-xs font-normal text-ink3 tabular-nums">{effective} 项</span>
            {pending && (
              <StatusTag tone="warn" className="ml-2 align-middle">
                特权未生效
              </StatusTag>
            )}
          </h3>
          <button type="button" className="text-link text-xs" onClick={() => setShowAll((v) => !v)}>
            {showAll ? '只看相关' : '全部节点'}
          </button>
        </div>
        <PermissionList registry={registry} explain={explain} show={showAll ? 'all' : 'relevant'} totpPending={pending} />
      </section>

      <TokensSection user={user} self={self} canRevoke={actionsOf(user).revokeSessions.ok} now={now} />

      <ActionsSection user={user} actions={actionsOf(user)} onAction={onAction} />
    </DialogBody>
  )
}

/** 一个账号：标题行是名字和状态，下面是事实、登录限制、实际权限（每项的出处）和操作（做不了的标出原因）。 */
export function UserDetailDialog({ user, onClose, ...props }: Omit<DetailProps, 'user'> & { user: AdminUser | null; onClose: () => void }) {
  const [shown, setShown] = useState<AdminUser | null>(user)
  if (user && user !== shown) setShown(user)
  const u = user ?? shown
  const self = u?.id === props.meId
  return (
    <Dialog open={user !== null} onOpenChange={(next) => !next && onClose()}>
      <DialogContent className="max-w-3xl">
        {u && (
          <>
            <DialogHeader>
              <DialogTitle className="flex flex-wrap items-center gap-2">
                {u.display_name}
                {self && <Badge tone="ok">我</Badge>}
                {userFlags(u).map((f) => (
                  <StatusTag key={f} tone={USER_FLAGS[f].tone}>
                    {USER_FLAGS[f].label}
                  </StatusTag>
                ))}
              </DialogTitle>
            </DialogHeader>
            <DetailBody user={u} {...props} />
            <DialogFooter>
              <Button onClick={onClose}>关闭</Button>
              <Button variant="primary" disabled={!props.actionsOf(u).edit.ok} onClick={props.onEdit}>
                编辑
              </Button>
            </DialogFooter>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}
