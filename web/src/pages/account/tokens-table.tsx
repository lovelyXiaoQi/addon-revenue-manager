import { cn } from 'cn'

import { MobileList } from '@/components/app/mobile-list'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { Badge } from '@/components/ui/badge'
import { AnimatedRow, AnimatedRows } from '@/components/motion/list'
import type { UserListChanges } from '@/components/motion/list-changes'
import { Button } from '@/components/ui/button'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { tableRowProps } from '@/components/ui/table-row'
import { PLACEHOLDER } from '@/lib/format'
import type { AccessToken } from '@/types/auth'

import { STATUS_TAG, reasonText, scopeItems, tokenColumns, tokenSortValue } from './token-model'


/** 范围：声明的（几个并列用「、」隔开）；权限被撤了的划掉、标「已撤」，被包含的还在时补上。 */
function Scopes({ token }: { token: AccessToken }) {
  const items = scopeItems(token)
  return (
    <span className="inline-flex flex-wrap items-center gap-x-1 gap-y-0.5">
      {items.map((i, n) => {
        const sep = n < items.length - 1 ? <span className="text-ink3">、</span> : null
        return i.lost ? (
          <span key={i.scope} className="inline-flex items-center gap-1 whitespace-nowrap" title="本人此刻没有这个权限">
            <span className="text-ink3 line-through">{i.label}</span>
            <Badge tone="warn">已撤</Badge>
            {sep}
          </span>
        ) : (
          <span key={i.scope} className={cn('whitespace-nowrap', token.status === 'active' ? 'text-ink' : 'text-ink3')}>
            {i.label}
            {sep}
          </span>
        )
      })}
    </span>
  )
}

type TokensTableProps = {
  tokens: readonly AccessToken[]
  now: number
  caption: string
  /** 有就在每个有效的令牌行尾给「吊销」。 */
  onRevoke?: (token: AccessToken) => void
  /** 正在吊销的那一个。 */
  revokingId?: number | null
  /** 账号详情里窄一些：不列「建于」。 */
  compact?: boolean
  /** 亲手新建、吊销的那一行高亮一次（useUserListChanges）。 */
  changes?: Pick<UserListChanges<number>, 'removed' | 'isFresh'>
}

const NO_CHANGES: Pick<UserListChanges<number>, 'removed' | 'isFresh'> = { removed: new Set(), isFresh: () => false }

/**
 * 访问令牌的表：名称（令牌的前缀在下面一行，等宽）、范围、建于、到期、最近使用（时间，来访地址在下面一行）、状态（已吊销的带原因）。
 * 两行事实的行。顺序照服务端给的（有效的在前，其余按新到旧）。手机宽度下是卡片：名称和状态、令牌前缀、范围、到期，「吊销」在右端。
 */
export function TokensTable({ tokens, now, caption, onRevoke, revokingId = null, compact = false, changes = NO_CHANGES }: TokensTableProps) {
  // 默认照服务端给的（有效的在前，其余按新到旧）；点表头按那一列（地址栏 tokens_sort）
  const sort = useTableSort('tokens_sort', tokenColumns(compact))
  const rows = sort.apply(tokens, tokenSortValue, (t) => t.id)
  const labels = { name: '名称 · 令牌', scopes: '范围', created: '建于', expires: '到期', used: '最近使用', status: '状态' }
  const revoke = (t: AccessToken) =>
    onRevoke &&
    t.status === 'active' && (
      <Button size="xs" loading={revokingId === t.id} disabled={revokingId !== null} onClick={() => onRevoke(t)} aria-label={`吊销 ${t.name}（${t.prefix}…）`}>
        吊销
      </Button>
    )
  return (
    <>
      <div className="max-sm:hidden">
        <SortBar by={sort} labels={labels} />
        <Table density="compact">
          <TableCaption>{caption}</TableCaption>
          <TableHeader>
            <TableRow>
              <SortHead by={sort} col="name">
                名称 · 令牌
              </SortHead>
              <SortHead by={sort} col="scopes">
                范围
              </SortHead>
              {!compact && (
                <SortHead by={sort} col="created" className="hidden sm:table-cell">
                  建于
                </SortHead>
              )}
              <SortHead by={sort} col="expires" className="hidden sm:table-cell">
                到期
              </SortHead>
              <SortHead by={sort} col="used" className="hidden sm:table-cell">
                最近使用
              </SortHead>
              <SortHead by={sort} col="status">
                状态
              </SortHead>
              {onRevoke && (
                <TableHead className="w-0">
                  <span className="sr-only">操作</span>
                </TableHead>
              )}
            </TableRow>
          </TableHeader>
          <TableBody>
            <AnimatedRows removed={changes.removed}>
              {rows.map((t) => {
                const tag = STATUS_TAG[t.status]
                const off = t.status !== 'active'
                const reason = t.status === 'revoked' ? reasonText(t.revoke_reason) : ''
                return (
                  <AnimatedRow as="tr" key={t.id} rowKey={t.id} fresh={changes.isFresh(t.id)} {...tableRowProps({ detail: true, className: off ? 'text-ink3' : undefined })}>
                    <TableRowHeader className={cn('max-w-48 font-normal', off ? 'text-ink2' : 'text-ink')}>
                      <span className="block truncate" title={t.name}>
                        {t.name}
                      </span>
                      <span className="block font-mono text-xs text-ink3">{`${t.prefix}…`}</span>
                    </TableRowHeader>
                    <TableCell>
                      <Scopes token={t} />
                    </TableCell>
                    {!compact && (
                      <TableCell className="hidden text-ink2 sm:table-cell">
                        <Stamp at={t.created_at} now={now} day />
                      </TableCell>
                    )}
                    <TableCell className="hidden text-ink2 sm:table-cell">
                      <Stamp at={t.expires_at} now={now} day />
                    </TableCell>
                    <TableCell className="hidden text-ink2 sm:table-cell">
                      {t.last_used_at === null ? (
                        <span className="text-ink3">{PLACEHOLDER}</span>
                      ) : (
                        <>
                          <Stamp at={t.last_used_at} now={now} className="block" />
                          {t.last_used_ip && <span className="block font-mono text-xs text-ink3">{t.last_used_ip}</span>}
                        </>
                      )}
                    </TableCell>
                    <TableCell>
                      <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
                      {reason && <span className="block text-xs text-ink3">{reason}</span>}
                    </TableCell>
                    {onRevoke && <TableCell className="text-right">{revoke(t)}</TableCell>}
                  </AnimatedRow>
                )
              })}
            </AnimatedRows>
          </TableBody>
        </Table>
      </div>
      <SortBar mode="always" by={sort} labels={labels} className="sm:hidden" />
      <MobileList
        label={caption}
        motion={{ Rows: AnimatedRows, Row: AnimatedRow, changes }}
        items={rows.map((t) => {
          const tag = STATUS_TAG[t.status]
          const off = t.status !== 'active'
          const reason = t.status === 'revoked' ? reasonText(t.revoke_reason) : ''
          return {
            key: t.id,
            title: <span className={off ? 'font-normal text-ink2' : undefined}>{t.name}</span>,
            value: <StatusTag tone={tag.tone}>{tag.label}</StatusTag>,
            meta: (
              <>
                <span className="font-mono text-ink3">{`${t.prefix}…`}</span>
                <Scopes token={t} />
                <span>
                  {'到期 '}
                  <Stamp at={t.expires_at} now={now} day />
                </span>
                {reason && <span className="text-ink3">{reason}</span>}
              </>
            ),
            aside: revoke(t) || undefined,
          }
        })}
      />
    </>
  )
}
