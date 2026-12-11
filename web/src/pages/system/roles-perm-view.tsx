import { cn } from 'cn'
import { Check, Minus, X } from 'lucide-react'
import { Fragment } from 'react'
import type * as React from 'react'

import { Badge } from '@/components/ui/badge'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import type { PermissionNodeInfo } from '@/types/admin'

import { groupNodes, isEffective, provenanceText, scopeNote, type NodeExplain } from './roles-model'

/*
 * 权限的显示，账号页和角色页共用：一条写法的样子、要双因素身份认证的标记、数据范围的标记，
 * 以及「实际有哪些权限」的分组列表（每一项写清楚是哪个角色、哪条写法给的，被哪条否定去掉的）。
 */

/** 一条写法，等宽字。否定的用红色，通配的用强调色。 */
export function PatternCode({ pattern, className }: { pattern: string; className?: string }) {
  const negated = pattern.startsWith('-')
  const wildcard = pattern.endsWith('*')
  return (
    <code
      className={cn(
        'rounded-sm bg-track px-1 py-px font-mono text-xs break-all',
        negated ? 'text-bad' : wildcard ? 'text-acc' : 'text-ink',
        className,
      )}
    >
      {pattern}
    </code>
  )
}

/** 要双因素身份认证的节点（持有它的账号必须启用双因素身份认证）。inactive：账号还没设置，所以现在不生效。 */
export function PrivilegedBadge({ inactive = false }: { inactive?: boolean }) {
  return (
    <Badge tone="warn" title="持有这个权限的账号必须启用双因素身份认证">
      {inactive ? '要双因素认证 · 未生效' : '要双因素认证'}
    </Badge>
  )
}

/** 数据范围：.own 只看绑定成员的，.all 看所有成员的。 */
export function ScopeBadge({ nodeKey, keys }: { nodeKey: string; keys: readonly string[] }) {
  const scope = scopeNote(nodeKey, keys)
  if (!scope) return null
  return <Badge title={scope.text}>{scope.scope === 'own' ? '只看自己的' : '看所有人的'}</Badge>
}

function StateIcon({ node }: { node: NodeExplain }) {
  if (isEffective(node)) return <Check aria-hidden className="size-4 shrink-0 text-ok" />
  if (node.state === 'denied') return <X aria-hidden className="size-4 shrink-0 text-bad" />
  return <Minus aria-hidden className="size-4 shrink-0 text-ink3" />
}

const STATE_SR: Record<NodeExplain['state'], string> = { granted: '有', derived: '有', denied: '被去掉', none: '没有' }

type PermissionListProps = {
  registry: readonly PermissionNodeInfo[]
  explain: readonly NodeExplain[]
  /** relevant：只列有的和被去掉的（默认）；all：全部节点都列。 */
  show?: 'relevant' | 'all'
  /** 账号有特权节点、还没设置双因素身份认证：特权节点标成「未生效」。 */
  totpPending?: boolean
  /** 这次改动多出来、少掉的（核对、预览时标出来）。 */
  gained?: ReadonlySet<string>
  lost?: ReadonlySet<string>
  /** 每一项写出处（默认写）。 */
  provenance?: boolean
  /** 什么都没有时的说法。 */
  emptyText?: string
  className?: string
}

/** 实际有哪些权限：一张紧凑表，按分组，每行是权限、节点名、出处，以及要双因素身份认证、数据范围、这次的增减。 */
export function PermissionList({
  registry,
  explain,
  show = 'relevant',
  totpPending = false,
  gained,
  lost,
  provenance = true,
  emptyText = '无权限',
  className,
}: PermissionListProps) {
  const keys = registry.map((n) => n.key)
  const byKey = new Map(explain.map((n) => [n.key, n]))
  const visible = (key: string) => {
    const node = byKey.get(key)
    if (!node) return false
    return show === 'all' || node.state !== 'none' || gained?.has(key) || lost?.has(key)
  }
  const groups = groupNodes(registry)
    .map((g) => ({ ...g, nodes: g.nodes.filter((n) => visible(n.key)) }))
    .filter((g) => g.nodes.length > 0)
  if (groups.length === 0) return <p className={cn('text-sm text-ink3', className)}>{emptyText}</p>
  return (
    <div className={cn('rounded-md border border-line', className)}>
      <Table density="compact">
        <TableCaption>实际权限</TableCaption>
        <TableHeader>
          <TableRow>
            <TableHead>权限</TableHead>
            <TableHead className="hidden sm:table-cell">节点</TableHead>
            {provenance && <TableHead>出处</TableHead>}
          </TableRow>
        </TableHeader>
        <TableBody>
          {groups.map((group) => (
            <Fragment key={group.name}>
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={provenance ? 3 : 2} className="bg-bg text-xs font-medium text-ink3">
                  {group.name}
                </TableCell>
              </TableRow>
              {group.nodes.map((info) => {
                const node = byKey.get(info.key)
                if (!node) return null
                const effective = isEffective(node)
                return (
                  <TableRow key={info.key} className={effective ? undefined : 'text-ink2'}>
                    <TableRowHeader className="font-normal">
                      <span className="inline-flex items-center gap-1.5">
                        <StateIcon node={node} />
                        <span className="sr-only">{STATE_SR[node.state]}：</span>
                        <span className={cn(effective ? 'text-ink' : 'text-ink2', node.state === 'denied' && 'line-through')}>{info.label}</span>
                        {info.privileged && effective && <PrivilegedBadge inactive={totpPending} />}
                        {effective && <ScopeBadge nodeKey={info.key} keys={keys} />}
                        {gained?.has(info.key) && <Badge tone="ok">新增</Badge>}
                        {lost?.has(info.key) && <Badge tone="bad">去掉</Badge>}
                      </span>
                    </TableRowHeader>
                    <TableCell className="hidden font-mono text-xs text-ink3 sm:table-cell">{info.key}</TableCell>
                    {provenance && <TableCell className="max-w-72 truncate text-xs text-ink2">{provenanceText(node, registry) || <span className="text-ink3">—</span>}</TableCell>}
                  </TableRow>
                )
              })}
            </Fragment>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

/** 权限的增减：多了的、少了的各一行，每项一个标签（不只靠颜色：前面写着「多了」「少了」）。 */
export function PermissionDelta({ registry, gained, lost }: { registry: readonly PermissionNodeInfo[]; gained: readonly string[]; lost: readonly string[] }) {
  const row = (label: string, keys: readonly string[], tone: 'ok' | 'bad') =>
    keys.length > 0 && (
      <p className="flex flex-wrap items-center gap-1">
        <span className={cn('mr-1 text-sm font-medium', tone === 'ok' ? 'text-ok' : 'text-bad')}>{label}</span>
        {registry
          .filter((n) => keys.includes(n.key))
          .map((n) => (
            <Badge key={n.key} tone={tone} title={n.key}>
              {n.label}
            </Badge>
          ))}
      </p>
    )
  return (
    <div className="flex flex-col gap-1.5">
      {row('多了', gained, 'ok')}
      {row('少了', lost, 'bad')}
    </div>
  )
}

/** 一句提醒（浅色底 + 图标 + 文字）。tone 决定颜色。 */
export function Callout({
  tone = 'warn',
  title,
  children,
  icon,
  className,
}: {
  tone?: 'warn' | 'bad' | 'ok' | 'neutral'
  title?: React.ReactNode
  children?: React.ReactNode
  icon?: React.ReactNode
  className?: string
}) {
  const colors = { warn: 'bg-warnbg text-warn', bad: 'bg-badbg text-bad', ok: 'bg-okbg text-ok', neutral: 'bg-track text-ink2' }[tone]
  return (
    <div className={cn('flex gap-2.5 rounded-md px-3 py-2.5 text-sm', colors, className)}>
      {icon}
      <div className="flex min-w-0 flex-col gap-0.5">
        {title && <p className="font-medium">{title}</p>}
        {children && <div className="break-words">{children}</div>}
      </div>
    </div>
  )
}
