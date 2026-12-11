import { useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef } from 'react'

import { liveNowSeconds } from '@/api/clock'
import { notifyKeys, usePendingNotifications } from '@/api/queries/notify'
import { MobileList } from '@/components/app/mobile-list'
import { Panel, PanelHeader } from '@/components/app/panel'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { Badge } from '@/components/ui/badge'
import { Table, TableBody, TableCaption, TableCell, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import type { NotifySettings } from '@/types/notify'

import { PENDING_COLUMNS, categoryLabel, pendingSortValue, pendingTimes, waitingLabel } from './notify-model'

/*
 * 排着的通知（GET /api/notify/pending）：已经发现、还没建成通知的事，按种类一行，标题后面跟后端给的 action（现在只有网易结算单有）。
 * 没有就整块不出现。
 * 有排着的就到最早那件预计建成的时候再取；有一种不在了（建成了通知），「最近的通知」跟着重新取。
 */

/** 排着的通知。没有时不显示。 */
export function PendingPanel({ settings }: { settings: NotifySettings }) {
  const client = useQueryClient()
  const query = usePendingNotifications()
  const list = query.data
  // 默认预计先发的在前（接口的先后）
  const sort = useTableSort('pending_sort', PENDING_COLUMNS, { key: 'send', dir: 'asc' })
  const previous = useRef<string[] | null>(null)
  useEffect(() => {
    if (!list) return
    const kinds = list.map((p) => p.kind)
    const before = previous.current
    previous.current = kinds
    if (before && before.some((k) => !kinds.includes(k))) void client.invalidateQueries({ queryKey: notifyKeys.historyAll() })
  }, [list, client])

  if (!list || list.length === 0) return null
  const now = liveNowSeconds()
  return (
    <Panel>
      <PanelHeader title="排着的通知" actions={<span className="tabular-nums">{list.length}</span>} />
      <>
        <div className="max-sm:hidden">
        <SortBar by={sort} labels={{ title: '种类', category: '类别', count: '件数', waiting: '状态', send: '预计发出', deliver: '送达' }} />
          <Table density="compact">
            <TableCaption>已经发现、还没发出的通知：种类、类别、件数、状态、预计发出和送达的时刻</TableCaption>
            <TableHeader>
              <TableRow>
                <SortHead by={sort} col="title">
                  种类
                </SortHead>
                <SortHead by={sort} col="category">
                  类别
                </SortHead>
                <SortHead by={sort} col="count" numeric>
                  件数
                </SortHead>
                <SortHead by={sort} col="waiting">
                  状态
                </SortHead>
                <SortHead by={sort} col="send" numeric>
                  预计发出
                </SortHead>
                <SortHead by={sort} col="deliver" numeric>
                  送达
                </SortHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {sort.apply(list, (p, key) => pendingSortValue(p, key, settings.categories), (p) => p.kind).map((p) => {
                const times = pendingTimes(p, now)
                return (
                  <TableRow key={p.kind}>
                    <TableRowHeader className="max-w-[24rem] truncate font-normal" title={p.note || undefined}>
                      {p.title}
                      {p.action && <span className="text-ink2"> · {p.action}</span>}
                    </TableRowHeader>
                    <TableCell>
                      <Badge>{categoryLabel(p.category, settings.categories)}</Badge>
                    </TableCell>
                    <TableCell numeric>{p.count}</TableCell>
                    <TableCell>
                      <StatusTag status="waiting">{waitingLabel(p.waiting)}</StatusTag>
                    </TableCell>
                    <TableCell numeric>{times.send}</TableCell>
                    <TableCell numeric className={times.deliver ? 'text-warn' : 'text-ink3'}>
                      {times.deliver ?? '—'}
                    </TableCell>
                  </TableRow>
                )
              })}
            </TableBody>
          </Table>
      </div>
      <div className="sm:hidden">
        <SortBar mode="always" by={sort} labels={{ title: '种类', category: '类别', count: '件数', waiting: '状态', send: '预计发出', deliver: '送达' }} />
        <MobileList
          label="排着的通知"
          items={sort.apply(list, (p, key) => pendingSortValue(p, key, settings.categories), (p) => p.kind).map((p) => {
            const times = pendingTimes(p, now)
            return {
              key: p.kind,
              title: p.action ? `${p.title} · ${p.action}` : p.title,
              value: times.send,
              meta: (
                <>
                  <span>{categoryLabel(p.category, settings.categories)}</span>
                  <StatusTag status="waiting">{waitingLabel(p.waiting)}</StatusTag>
                </>
              ),
              details: [
                { label: '件数', value: p.count },
                { label: '送达', value: times.deliver ?? '—' },
                ...(p.note ? [{ label: '说明', value: p.note }] : []),
              ],
            }
          })}
        />
      </div>
      </>
    </Panel>
  )
}
