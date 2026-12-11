import { useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage, goToLogin, isApiError } from '@/api/http'
import { useRevokeOtherSessions, useRevokeSession, useSessions } from '@/api/queries/auth'
import { usesBackendAuth } from '@/api/sample'
import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { StateLine } from '@/components/app/empty-state'
import { Panel, PanelHeader } from '@/components/app/panel'
import { Stamp } from '@/components/app/stamp'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { useTableSort } from '@/components/app/use-table-sort'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import type { SessionView } from '@/types/auth'

import { useMediaQuery } from '@/pages/components/use-media-query'

import { SESSION_COLUMNS, sessionSortValue } from './account-model'
import { describeUserAgent } from './user-agent'

/** 退出当前这次登录 = 退出登录：服务端已经清掉了会话 Cookie。 */
function leave() {
  if (usesBackendAuth()) goToLogin('home')
  else window.location.assign('/')
}


/**
 * 「登录会话」：这个账号现在在哪些地方登录着。紧凑表格（设备、IP、登录、最近活动、失效），当前这个标出来，退出在行内；
 * 退出其他全部会话先确认。退出的是当前这个就等于退出登录。按时间几列可以排序（默认最近活动在前）。
 */
export function SessionsPanel() {
  const sessions = useSessions()
  // 默认最近活动在前（地址栏 sessions_sort）
  const sort = useTableSort('sessions_sort', SESSION_COLUMNS, { key: 'last', dir: 'desc' })
  const [confirmOthers, setConfirmOthers] = useState(false)
  const revoke = useRevokeSession({ onError: (error) => toast.error(errorMessage(error, '退出会话失败')) })
  const revokeOthers = useRevokeOtherSessions({ onError: (error) => toast.error(errorMessage(error, '退出其他会话失败')) })
  const list = sessions.data ?? []
  const others = list.filter((s) => !s.current).length
  const busy = revoke.isPending || revokeOthers.isPending
  const now = liveNowSeconds()
  const narrow = useMediaQuery('(max-width: 639px)')

  const revokeOne = (session: SessionView) => {
    revoke.mutate(session, {
      onSuccess: () => {
        if (session.current) leave()
        else toast.success('已退出会话', { description: `${describeUserAgent(session.user_agent)} · ${session.ip || '—'}` })
      },
    })
  }

  let body: React.ReactNode
  if (sessions.isPending) {
    body = <StateLine kind="loading">正在读取登录会话…</StateLine>
  } else if (sessions.isError) {
    const code = isApiError(sessions.error) ? sessions.error.code : ''
    body = (
      <StateLine
        kind="error"
        action={
          <Button size="sm" onClick={() => sessions.refetch()} loading={sessions.isFetching}>
            重试
          </Button>
        }
      >
        读取登录会话失败{code ? `（${code}）` : ''}
      </StateLine>
    )
  } else {
    // 同一时刻的按编号排，顺序稳定
    const rows = sort.apply(list, sessionSortValue, (s) => s.id)
    body = (
      <>
        <SortBar by={sort} labels={{ device: '设备', ip: 'IP', created: '登录', last: '最近活动', expires: '失效' }} />
        <Table density="compact" aria-busy={sessions.isFetching || undefined}>
          <TableCaption>登录会话</TableCaption>
          <TableHeader>
            <TableRow>
              <SortHead by={sort} col="device">
                设备
              </SortHead>
              <SortHead by={sort} col="ip" className="hidden sm:table-cell">
                IP
              </SortHead>
              <SortHead by={sort} col="created" className="hidden sm:table-cell">
                登录
              </SortHead>
              <SortHead by={sort} col="last">
                最近活动
              </SortHead>
              <SortHead by={sort} col="expires" className="hidden sm:table-cell">
                失效
              </SortHead>
              <TableHead className="w-0">
                <span className="sr-only">操作</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map((session) => {
              const device = describeUserAgent(session.user_agent)
              return (
                <TableRow key={session.id} detail={narrow}>
                  <TableRowHeader className="max-w-56 font-normal">
                    <span className="flex items-center gap-1.5">
                      <span className="truncate" title={session.user_agent || undefined}>
                        {device}
                      </span>
                      {session.current && <Badge tone="ok">当前</Badge>}
                    </span>
                    {/* 窄屏不单列 IP：放在设备下面一行（两行事实的行，48 高） */}
                    <span className="block font-mono text-xs text-ink3 sm:hidden">{session.ip || '—'}</span>
                  </TableRowHeader>
                  <TableCell className="hidden font-mono text-xs text-ink2 sm:table-cell">{session.ip || '—'}</TableCell>
                  <TableCell className="hidden text-ink2 sm:table-cell">
                    <Stamp at={session.created_at} now={now} />
                  </TableCell>
                  <TableCell className="text-ink2">
                    <Stamp at={session.last_seen_at} now={now} />
                  </TableCell>
                  <TableCell className="hidden text-ink2 sm:table-cell">
                    <Stamp at={session.expires_at} now={now} />
                  </TableCell>
                  <TableCell className="text-right">
                    <Button
                      size="xs"
                      loading={revoke.isPending && revoke.variables?.id === session.id}
                      disabled={busy}
                      onClick={() => revokeOne(session)}
                      aria-label={session.current ? '退出登录（当前会话）' : `退出会话：${device}，${session.ip || 'IP 未知'}`}
                    >
                      退出
                    </Button>
                  </TableCell>
                </TableRow>
              )
            })}
          </TableBody>
        </Table>
      </>
    )
  }

  return (
    <Panel>
      <PanelHeader
        title="登录会话"
        description={sessions.data ? <span className="tabular-nums">{list.length}</span> : undefined}
        actions={
          <Button size="sm" disabled={others === 0 || busy} loading={revokeOthers.isPending} onClick={() => setConfirmOthers(true)}>
            退出其他会话
          </Button>
        }
      />
      {body}
      <ConfirmDialog
        open={confirmOthers}
        title="退出其他会话"
        consequence={`其他 ${others} 个会话将立即退出。`}
        confirmLabel="全部退出"
        danger
        pending={revokeOthers.isPending}
        onCancel={() => setConfirmOthers(false)}
        onConfirm={() =>
          revokeOthers.mutate(undefined, {
            onSuccess: () => {
              setConfirmOthers(false)
              toast.success(`已退出 ${others} 个会话`)
            },
          })
        }
      />
    </Panel>
  )
}
