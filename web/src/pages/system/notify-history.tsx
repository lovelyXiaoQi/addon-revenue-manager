import { Link, useSearchParams } from 'react-router'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage, isApiError } from '@/api/http'
import { useNotifications, useResendNotification } from '@/api/queries/notify'
import { NARROW_QUERY } from '@/components/app/breakpoints'
import { StateLine } from '@/components/app/empty-state'
import { FilterChips, FilterSheet } from '@/components/app/mobile-filters'
import { Panel, PanelHeader } from '@/components/app/panel'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { useMediaQuery } from '@/pages/components/use-media-query'
import type { UnixSeconds } from '@/types/common'
import type { Notification, NotifyChannel, NotifyDelivery, NotifySettings } from '@/types/notify'

import {
  EMPTY_FILTER,
  QQ_CHANNEL,
  WAITING_FOR_CHANNEL_TEXT,
  canResend,
  categoryLabel,
  deliveryLines,
  deliveryTag,
  historyQueryOf,
  isFiltering,
  notificationPath,
  notificationState,
  readHistoryFilter,
  resendable,
  writeHistoryFilter,
  type HistoryFilter,
} from './notify-model'

/*
 * 最近的通知（新的在前）和每条在各渠道上的送达情况。发送失败、过期的可以重发（整条或单个渠道）：重发只是排队，
 * 回答的是排队后的样子；列表里有正在发、刚排队的就每 3 秒再取一次，看它后来怎样了。
 * 标题、正文和末尾那一行用后端排好的 title、lines、action（种类以后还会加，这里不按种类拼文字；action 现在只有网易结算单有）。
 * 不再往外发的种类（到账未录入、到账已按结算单填入）照旧列出，不给重发。
 */

const ALL = '__all__'

function Filters({
  filter,
  settings,
  channels,
  onChange,
  inSheet = false,
}: {
  filter: HistoryFilter
  settings: NotifySettings
  channels: readonly NotifyChannel[]
  onChange: (change: Partial<HistoryFilter>) => void
  /** 手机上在「筛选」弹层里：竖着排。 */
  inSheet?: boolean
}) {
  const categoryOptions = [{ value: ALL, label: '全部类别' }, ...settings.categories.map((c) => ({ value: c.key, label: c.label }))]
  const channelOptions = [
    { value: ALL, label: '全部渠道' },
    ...channels.map((c) => ({ value: String(c.id), label: c.is_active ? c.name : `${c.name}（已停用）` })),
  ]
  const category = filter.category || ALL
  const channel = filter.channel === null ? ALL : String(filter.channel)
  return (
    <div className={inSheet ? 'flex flex-col items-start gap-3' : 'flex flex-wrap items-center gap-2 border-b border-line px-4 py-2.5'}>
      <Select<string> value={category} onValueChange={(v) => v !== null && onChange({ category: v === ALL ? '' : v })}>
        <SelectTrigger aria-label="按类别筛选" className="h-[30px] w-auto min-w-36">
          <SelectValue>{(v: string) => categoryOptions.find((o) => o.value === v)?.label ?? v}</SelectValue>
        </SelectTrigger>
        <SelectContent>
          {categoryOptions.map((o) => (
            <SelectItem key={o.value} value={o.value}>
              {o.label}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      {channels.length > 0 && (
        <Select<string> value={channel} onValueChange={(v) => v !== null && onChange({ channel: v === ALL ? null : Number(v) })}>
          <SelectTrigger aria-label="按渠道筛选" className="h-[30px] w-auto min-w-36">
            <SelectValue>{(v: string) => channelOptions.find((o) => o.value === v)?.label ?? `渠道 #${v}`}</SelectValue>
          </SelectTrigger>
          <SelectContent>
            {channelOptions.map((o) => (
              <SelectItem key={o.value} value={o.value}>
                {o.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      )}
      <button
        type="button"
        aria-pressed={filter.failed}
        onClick={() => onChange({ failed: !filter.failed })}
        className={`inline-flex h-[30px] items-center rounded-md border px-2.5 text-sm transition-colors duration-150 ${
          filter.failed ? 'border-brandhov bg-brand font-medium text-brandink' : 'border-line2 bg-surf text-ink hover:bg-hover'
        }`}
      >
        未送达
      </button>
      {(filter.review || channels.some((c) => c.type === QQ_CHANNEL)) && (
        <button
          type="button"
          aria-pressed={filter.review}
          onClick={() => onChange({ review: !filter.review })}
          className={`inline-flex h-[30px] items-center rounded-md border px-2.5 text-sm transition-colors duration-150 ${
            filter.review ? 'border-brandhov bg-brand font-medium text-brandink' : 'border-line2 bg-surf text-ink hover:bg-hover'
          }`}
        >
          待核
        </button>
      )}
    </div>
  )
}

function DeliveryRow({
  notification,
  delivery: d,
  channels,
  now,
  onResend,
  resending,
}: {
  notification: Notification
  delivery: NotifyDelivery
  channels: readonly NotifyChannel[]
  now: UnixSeconds
  onResend: (n: Notification, channelId?: number) => void
  resending: boolean
}) {
  const tag = deliveryTag(d)
  const lines = deliveryLines(d, now)
  const channel = channels.find((c) => c.id === d.channel_id)
  const disabled = channel !== undefined && !channel.is_active && d.status !== 'sent'
  return (
    <li className="flex flex-col gap-1 py-1.5">
      <span className="flex flex-wrap items-center gap-2">
        <span className="text-sm text-ink">{d.channel_name}</span>
        <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
        {d.provider_code !== null && (
          <code className="font-mono text-xs text-ink3" title="腾讯的错误码">
            {d.provider_code}
          </code>
        )}
        {canResend(notification, d, channels) && (
          <Button size="xs" disabled={resending} onClick={() => onResend(notification, d.channel_id)}>
            重发到这里
          </Button>
        )}
        {disabled && <StatusTag status="disabled">渠道已停用</StatusTag>}
      </span>
      {lines.length > 0 && (
        <span className="flex flex-col text-xs text-ink2">
          {lines.map((line) => (
            <span key={line} className="break-words">
              {line}
            </span>
          ))}
        </span>
      )}
    </li>
  )
}

function NotificationRow({
  n,
  settings,
  channels,
  now,
  resending,
  onResend,
}: {
  n: Notification
  settings: NotifySettings
  channels: readonly NotifyChannel[]
  now: UnixSeconds
  resending: boolean
  onResend: (n: Notification, channelId?: number) => void
}) {
  const state = notificationState(n)
  const retry = resendable(n, channels)
  return (
    <li className="flex flex-col gap-2 border-b border-line px-4 py-3.5 last:border-b-0">
      <span className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-ink3 tabular-nums">
        <Stamp at={n.created_at} now={now} />
        <Badge>{categoryLabel(n.category, settings.categories)}</Badge>
        <StatusTag tone={state.tone}>{state.label}</StatusTag>
      </span>
      <div className="flex flex-col gap-1">
        <p className="font-medium break-words text-ink">{n.title}</p>
        {n.lines.length > 0 && (
          <ul className="flex flex-col gap-0.5 text-sm text-ink2">
            {n.lines.map((line, i) => (
              // 同一条里可能有两行一样的文字（合并了的事），用序号区分
              <li key={i} className="break-words">
                {line}
              </li>
            ))}
          </ul>
        )}
        {n.action && <p className="text-sm break-words text-ink">{n.action}</p>}
        {notificationPath(n) !== null ? (
          <Link to={notificationPath(n) ?? '/'} className="text-link w-fit text-sm">
            在平台里打开
          </Link>
        ) : (
          n.link && (
            <a href={n.link} className="text-link w-fit text-sm">
              在平台里打开
            </a>
          )
        )}
      </div>
      {n.waiting_for_channel && <StatusTag tone="warn">{WAITING_FOR_CHANNEL_TEXT}</StatusTag>}
      {n.deliveries.length === 0 && !n.waiting_for_channel && (
        <StatusTag tone="neutral">无匹配渠道</StatusTag>
      )}
      {n.deliveries.length > 0 && (
        <div className="rounded-md border border-line px-3 py-1">
          <ul className="flex flex-col divide-y divide-line">
            {n.deliveries.map((d) => (
              <DeliveryRow key={d.channel_id} notification={n} delivery={d} channels={channels} now={now} onResend={onResend} resending={resending} />
            ))}
          </ul>
        </div>
      )}
      {retry.length > 1 && (
        <span className="flex flex-wrap items-center gap-2">
          <Button size="xs" disabled={resending} onClick={() => onResend(n)}>
            没发出去的全部重发（{retry.length} 个渠道）
          </Button>
        </span>
      )}
    </li>
  )
}

function HistorySkeleton() {
  return (
    <div aria-busy="true" className="flex flex-col">
      <span className="sr-only">正在加载最近的通知</span>
      {[0, 1, 2, 3].map((i) => (
        <div key={i} aria-hidden className="flex flex-col gap-2 border-b border-line px-4 py-3.5 last:border-b-0">
          <Skeleton className="h-3.5 w-40" />
          <Skeleton className="h-4 w-2/3" />
          <Skeleton className="h-4 w-1/2" />
        </div>
      ))}
    </div>
  )
}

/** 最近的通知和送达情况。 */
export function HistoryPanel({ settings, channels }: { settings: NotifySettings; channels: readonly NotifyChannel[] }) {
  const [params, setParams] = useSearchParams()
  const filter = readHistoryFilter(params)
  const narrow = useMediaQuery(NARROW_QUERY)
  const query = useNotifications(historyQueryOf(filter))
  const resend = useResendNotification({
    onError: (error) => {
      const known = isApiError(error) && (error.code === 'nothing_to_resend' || error.code === 'channel_disabled' || error.code === 'kind_retired')
      toast.error('没能重发', { description: errorMessage(error, '请稍后再试') })
      // 别人刚重发过、渠道刚被停用、这种通知不再往外发了：列表换成最新的
      if (known) void query.refetch()
    },
  })
  const now = liveNowSeconds()
  const items = query.data?.pages.flatMap((p) => p.items) ?? []
  const total = query.data?.pages[0]?.total ?? 0

  const update = (change: Partial<HistoryFilter>) => setParams((prev) => writeHistoryFilter(prev, change), { replace: true, preventScrollReset: true })
  const onResend = (n: Notification, channelId?: number) =>
    resend.mutate(
      { id: n.id, channelId },
      { onSuccess: () => toast.success('已排队重发') },
    )

  const filtering = isFiltering(filter)
  let body
  if (query.isPending) body = <HistorySkeleton />
  else if (query.isError && items.length === 0) {
    body = (
      <StateLine
        kind="error"
        action={
          <Button size="sm" onClick={() => void query.refetch()} loading={query.isFetching}>
            重试
          </Button>
        }
      >
        读取通知失败{isApiError(query.error) ? `（${query.error.code}）` : ''}
      </StateLine>
    )
  } else if (items.length === 0) {
    body = filtering ? (
      <StateLine
        action={
          <Button size="sm" onClick={() => update(EMPTY_FILTER)}>
            清除筛选
          </Button>
        }
      >
        无匹配通知
      </StateLine>
    ) : (
      <StateLine>没有通知</StateLine>
    )
  } else {
    body = (
      <>
        <ul className="flex flex-col" aria-busy={query.isFetching && !query.isFetchingNextPage ? true : undefined}>
          {items.map((n) => (
            <NotificationRow
              key={n.id}
              n={n}
              settings={settings}
              channels={channels}
              now={now}
              resending={resend.isPending}
              onResend={onResend}
            />
          ))}
        </ul>
        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-line px-(--panel-x) py-2 text-xs text-ink3">
          <span className="tabular-nums">
            {items.length} / {total}
          </span>
          {query.hasNextPage && (
            <button
              type="button"
              disabled={query.isFetchingNextPage}
              onClick={() => void query.fetchNextPage()}
              className="text-link text-sm disabled:opacity-50"
            >
              {query.isFetchingNextPage ? '正在加载…' : '加载更早的'}
            </button>
          )}
        </div>
      </>
    )
  }

  return (
    <Panel>
      <PanelHeader
        title="送达记录"
        description={query.data ? `${total} 条` : undefined}
        actions={
          <Button size="sm" variant="ghost" loading={query.isRefetching && !query.isFetchingNextPage} onClick={() => void query.refetch()}>
            刷新
          </Button>
        }
      />
      {narrow ? (
        <div className="flex flex-col gap-2 border-b border-line px-(--panel-x) py-2">
          <FilterSheet keys={['category', 'channel', 'failed', 'review']} count={[filter.category !== '', filter.channel !== null, filter.failed, filter.review].filter(Boolean).length}>
            <Filters filter={filter} settings={settings} channels={channels} onChange={update} inSheet />
          </FilterSheet>
          <FilterChips
            chips={[
              ...(filter.category ? [{ label: categoryLabel(filter.category, settings.categories), keys: ['category'] }] : []),
              ...(filter.channel !== null ? [{ label: channels.find((c) => c.id === filter.channel)?.name ?? `渠道 #${filter.channel}`, keys: ['channel'] }] : []),
              ...(filter.failed ? [{ label: '未送达', keys: ['failed'] }] : []),
              ...(filter.review ? [{ label: '待核', keys: ['review'] }] : []),
            ]}
          />
        </div>
      ) : (
        <Filters filter={filter} settings={settings} channels={channels} onChange={update} />
      )}
      {body}
    </Panel>
  )
}
