import { Ellipsis } from 'lucide-react'
import { Link } from 'react-router'

import { MobileList } from '@/components/app/mobile-list'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLinkItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
  TableRowHeader,
} from '@/components/ui/table'
import { PLACEHOLDER } from '@/lib/format'
import type { AdminUser } from '@/types/admin'
import type { UnixSeconds } from '@/types/common'

import {
  SUSPICIOUS_FAILURES,
  USER_COLUMNS,
  USER_FLAGS,
  loginLimits,
  totpStatus,
  userFlags,
  userSortValue,
  type Availability,
  type ConfirmAction,
  type UserAction,
} from './users-model'

type UsersTableProps = {
  users: readonly AdminUser[]
  meId: number
  now: UnixSeconds
  actionsOf: (user: AdminUser) => Record<UserAction, Availability>
  onOpen: (user: AdminUser) => void
  onEdit: (user: AdminUser) => void
  onAction: (action: ConfirmAction, user: AdminUser) => void
}

/** 菜单里的危险项分在分隔线下面；不能做的灰掉，原因一行。 */
const MENU: readonly { action: ConfirmAction; label: string; danger?: boolean }[] = [
  { action: 'unlock', label: '解锁…' },
  { action: 'resetPassword', label: '重置密码…', danger: true },
  { action: 'resetTotp', label: '重置双因素身份认证…', danger: true },
  { action: 'revokeSessions', label: '全部退出…', danger: true },
]

/** 窄屏收起的列：用户名、成员、会话、已识别浏览器、上次登录在详情里有。 */
const MD = 'hidden md:table-cell'
const LG = 'hidden lg:table-cell'

const muted = <span className="text-ink3">{PLACEHOLDER}</span>

function RowMenu({ user, self, actions, onAction }: { user: AdminUser; self: boolean; actions: Record<UserAction, Availability>; onAction: UsersTableProps['onAction'] }) {
  const toggle: ConfirmAction = user.is_active ? 'deactivate' : 'activate'
  const item = ({ action, label, danger }: { action: ConfirmAction; label: string; danger?: boolean }) => {
    const v = actions[action]
    return (
      <DropdownMenuItem key={action} disabled={!v.ok} onClick={() => onAction(action, user)} className={danger && v.ok ? 'text-bad' : undefined}>
        <span className="flex min-w-0 flex-col">
          <span>{label}</span>
          {!v.ok && <span className="text-xs whitespace-normal text-ink3">{v.reason}</span>}
        </span>
      </DropdownMenuItem>
    )
  }
  return (
    <DropdownMenu>
      <DropdownMenuTrigger render={<Button size="icon-sm" variant="ghost" aria-label={`「${user.display_name}」的更多操作`} />}>
        <Ellipsis aria-hidden />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="max-w-72">
        {self ? (
          <DropdownMenuLinkItem render={<Link to="/account" />}>设置 · 工具</DropdownMenuLinkItem>
        ) : (
          <>
            {item(MENU[0] ?? { action: 'unlock', label: '解锁…' })}
            <DropdownMenuSeparator />
            {MENU.slice(1).map(item)}
            {item({ action: toggle, label: user.is_active ? '停用…' : '启用…', danger: user.is_active })}
            {item({ action: 'delete', label: '删除…', danger: true })}
          </>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

/**
 * 账号表：一行一个账号。状态（停用、待改初始密码、待设置双因素认证）、登录限制（锁定、限速、身份确认锁定，带到期时刻）、
 * 24 小时失败次数、会话和已识别浏览器分列。名字点开看详情；每行「编辑」和更多操作（做不了的标出原因）。
 */
export function UsersTable({ users, meId, now, actionsOf, onOpen, onEdit, onAction }: UsersTableProps) {
  // 默认照接口的先后；点表头按那一列（地址栏 sort）
  const sort = useTableSort('sort', USER_COLUMNS)
  const rows = sort.apply(users, (u, key) => userSortValue(u, key, now), (u) => u.id)
  const labels = { name: '账号', username: '用户名', roles: '角色', member: '成员', status: '状态', totp: '双因素认证', limits: '登录限制', failures: '24h 失败', sessions: '会话', devices: '已识别浏览器', login: '上次登录' }
  return (
    <>
      <div className="max-sm:hidden">
        <SortBar by={sort} labels={labels} />
        <Table density="compact" stickyHeader={users.length > 20}>
          <TableCaption>平台账号</TableCaption>
          <TableHeader>
            <TableRow>
              <SortHead by={sort} col="name">
                账号
              </SortHead>
              <SortHead by={sort} col="username" className={MD}>
                用户名
              </SortHead>
              <SortHead by={sort} col="roles" className="hidden sm:table-cell">
                角色
              </SortHead>
              <SortHead by={sort} col="member" className={LG}>
                成员
              </SortHead>
              <SortHead by={sort} col="status">
                状态
              </SortHead>
              <SortHead by={sort} col="totp" className="hidden sm:table-cell">
                双因素认证
              </SortHead>
              <SortHead by={sort} col="limits">
                登录限制
              </SortHead>
              <SortHead by={sort} col="failures" numeric className={MD}>
                24h 失败
              </SortHead>
              <SortHead by={sort} col="sessions" numeric className={LG}>
                会话
              </SortHead>
              <SortHead by={sort} col="devices" numeric className={LG}>
                已识别浏览器
              </SortHead>
              <SortHead by={sort} col="login" className={LG}>
                上次登录
              </SortHead>
              <TableHead className="text-right">
                <span className="sr-only">操作</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map((u) => {
              const self = u.id === meId
              const actions = actionsOf(u)
              const flags = userFlags(u).filter((f) => f === 'inactive' || f === 'mustChange' || f === 'totpPending')
              const limits = loginLimits(u, now)
              const totp = totpStatus(u)
              return (
                <TableRow key={u.id} className={u.is_active ? undefined : 'text-ink2'}>
                  <TableRowHeader className="font-normal">
                    <button
                      type="button"
                      onClick={() => onOpen(u)}
                      className="inline-flex items-center gap-1.5 rounded-sm text-left font-medium text-ink hover:underline"
                      aria-label={`查看「${u.display_name}」`}
                    >
                      {u.display_name}
                      {self && <Badge tone="ok">我</Badge>}
                    </button>
                  </TableRowHeader>
                  <TableCell className={`font-mono text-xs text-ink2 ${MD}`}>{u.username}</TableCell>
                  <TableCell className="hidden sm:table-cell">
                    <span className="inline-flex gap-1">
                      {u.roles.length === 0 && u.nodes.length === 0 && muted}
                      {u.roles.map((r) => (
                        <Badge key={r.id}>{r.display_name}</Badge>
                      ))}
                      {u.nodes.length > 0 && <Badge tone="warn" title={u.nodes.join(' ')}>{`单独写法 ${u.nodes.length}`}</Badge>}
                      {u.component_ids.length > 0 && <Badge>{`授权组件 ${u.component_ids.length}`}</Badge>}
                    </span>
                  </TableCell>
                  <TableCell className={`text-ink2 ${LG}`}>{u.member_name ?? muted}</TableCell>
                  <TableCell>
                    <span className="flex flex-wrap gap-1">
                      {flags.length === 0 ? (
                        <StatusTag status="enabled" />
                      ) : (
                        flags.map((f) => (
                          <StatusTag key={f} tone={USER_FLAGS[f].tone}>
                            {USER_FLAGS[f].label}
                          </StatusTag>
                        ))
                      )}
                    </span>
                  </TableCell>
                  <TableCell className="hidden sm:table-cell">
                    <StatusTag tone={totp.tone}>{totp.label}</StatusTag>
                  </TableCell>
                  <TableCell>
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
                  </TableCell>
                  <TableCell numeric className={`${MD} ${u.failed_logins_24h >= SUSPICIOUS_FAILURES ? 'font-medium text-bad' : u.failed_logins_24h === 0 ? 'text-ink3' : ''}`}>
                    {u.failed_logins_24h}
                  </TableCell>
                  <TableCell numeric className={`${LG} ${u.active_sessions === 0 ? 'text-ink3' : ''}`}>
                    {u.active_sessions}
                  </TableCell>
                  <TableCell numeric className={`${LG} ${u.known_devices === 0 ? 'text-ink3' : ''}`}>
                    {u.known_devices}
                  </TableCell>
                  <TableCell className={`text-ink2 tabular-nums ${LG}`}>
                    {u.last_login_at ? (
                      <>
                        <Stamp at={u.last_login_at} now={now} />
                        {u.last_login_ip && <span className="ml-2 text-xs text-ink3">{u.last_login_ip}</span>}
                      </>
                    ) : (
                      muted
                    )}
                  </TableCell>
                  <TableCell className="text-right">
                    <span className="inline-flex items-center gap-0.5">
                      <Button
                        size="xs"
                        variant="ghost"
                        disabled={!actions.edit.ok}
                        title={actions.edit.ok ? undefined : actions.edit.reason}
                        aria-label={`编辑「${u.display_name}」`}
                        onClick={() => onEdit(u)}
                      >
                        编辑
                      </Button>
                      <RowMenu user={u} self={self} actions={actions} onAction={onAction} />
                    </span>
                  </TableCell>
                </TableRow>
              )
            })}
          </TableBody>
        </Table>
      </div>
      <SortBar mode="always" by={sort} labels={labels} className="sm:hidden" />
      <MobileList
        label="平台账号"
        items={rows.map((u) => {
          const self = u.id === meId
          const actions = actionsOf(u)
          const flags = userFlags(u).filter((f) => f === 'inactive' || f === 'mustChange' || f === 'totpPending')
          const limits = loginLimits(u, now)
          const totp = totpStatus(u)
          return {
            key: u.id,
            title: (
              <span className={u.is_active ? 'inline-flex items-center gap-1.5' : 'inline-flex items-center gap-1.5 font-normal text-ink2'}>
                {u.display_name}
                {self && <Badge tone="ok">我</Badge>}
              </span>
            ),
            value: (
              <span className="inline-flex flex-wrap justify-end gap-1">
                {flags.length === 0 ? (
                  <StatusTag status="enabled" />
                ) : (
                  flags.map((f) => (
                    <StatusTag key={f} tone={USER_FLAGS[f].tone}>
                      {USER_FLAGS[f].label}
                    </StatusTag>
                  ))
                )}
              </span>
            ),
            meta: (
              <>
                <span className="font-mono">{u.username}</span>
                {u.roles.map((r) => (
                  <span key={r.id}>{r.display_name}</span>
                ))}
                <StatusTag tone={totp.tone}>{totp.label}</StatusTag>
                {limits.map((l) => (
                  <StatusTag key={l.key} tone={l.tone}>
                    {l.text}
                  </StatusTag>
                ))}
              </>
            ),
            onOpen: () => onOpen(u),
            aside: (
              <span className="inline-flex items-center gap-0.5">
                <Button size="xs" variant="ghost" disabled={!actions.edit.ok} aria-label={`编辑「${u.display_name}」`} onClick={() => onEdit(u)}>
                  编辑
                </Button>
                <RowMenu user={u} self={self} actions={actions} onAction={onAction} />
              </span>
            ),
          }
        })}
      />
    </>
  )
}
