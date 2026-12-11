import { Select as SelectPrimitive } from '@base-ui/react/select'
import { useQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { RefreshCw, XIcon } from 'lucide-react'
import { Fragment, useCallback, useId, useMemo, useState } from 'react'
import { useSearchParams } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { isApiError } from '@/api/http'
import { adminRolesQuery, adminUsersQuery, componentOptionsQuery, memberOptionsQuery, useAuditLog } from '@/api/queries/admin'
import { useAccess } from '@/app/access'
import { TopbarActions } from '@/app/shell/topbar-slots'
import { NARROW_QUERY } from '@/components/app/breakpoints'
import { StateLine } from '@/components/app/empty-state'
import { ResponsiveFilters } from '@/components/app/mobile-filters'
import { useRememberedParams } from '@/components/app/use-remembered-params'
import { PageContent } from '@/components/app/page'
import { Panel, PanelFooter, PanelHeader } from '@/components/app/panel'
import { StatusTag } from '@/components/app/status-tag'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { formatClock, formatDateTime, formatInteger } from '@/lib/format'
import { useMediaQuery } from '@/pages/components/use-media-query'
import type { AuditItem } from '@/types/admin'
import type { UnixSeconds } from '@/types/common'

import { AuditDetailDialog } from './audit-detail'
import {
  ACTION_FILTERS,
  ACTOR_BADGE,
  LOGIN_ATTEMPT_BADGE,
  CLEARED_VIEW,
  CLI_USERNAME,
  MAX_FILTER_LENGTH,
  MAX_TARGET_LENGTH,
  SECURITY_FILTERS,
  SYSTEM_USERNAME,
  actionFilterLabel,
  actionLabel,
  actionTone,
  actorOf,
  loginAttemptOf,
  unknownLoginDigest,
  auditQueryOf,
  describeDetail,
  egressSwitched,
  detailSummary,
  filterSummary,
  groupByDay,
  ipText,
  isFiltering,
  readAuditView,
  targetText,
  viaToken,
  writeAuditView,
  type AuditView,
  type NameLookups,
} from './audit-model'

/** 动作筛选（按前缀）：按分组列出；地址栏里的前缀不在选项里时也列上（照实说它匹配什么）。 */
function ActionFilter({ value, onChange }: { value: string; onChange: (value: string) => void }) {
  const labelId = useId()
  const groups = [...new Set(ACTION_FILTERS.map((o) => o.group))]
  const custom = value !== '' && !ACTION_FILTERS.some((o) => o.value === value)
  return (
    <div className="flex items-center gap-2">
      <span id={labelId} className="text-sm text-ink2">
        动作
      </span>
      <Select<string> value={value} onValueChange={(next) => next !== null && onChange(next)}>
        <SelectTrigger aria-labelledby={labelId} className="h-[30px] w-64 max-w-full text-sm">
          <SelectValue>{(v: string) => actionFilterLabel(v)}</SelectValue>
        </SelectTrigger>
        <SelectContent className="max-w-[calc(100vw-2rem)]">
          {custom && <SelectItem value={value}>{actionFilterLabel(value)}</SelectItem>}
          {groups.map((group) => (
            <SelectPrimitive.Group key={group || 'all'}>
              {group && <SelectPrimitive.GroupLabel className="px-2 pt-2 pb-1 text-xs text-ink3">{group}</SelectPrimitive.GroupLabel>}
              {ACTION_FILTERS.filter((o) => o.group === group).map((o) => (
                <SelectItem key={o.value || 'all'} value={o.value} className="text-sm">
                  {o.label}
                </SelectItem>
              ))}
            </SelectPrimitive.Group>
          ))}
        </SelectContent>
      </Select>
    </div>
  )
}

/**
 * 一个要填完整的文字筛选（操作人、对象）：回车或离开输入框才生效；可以从下拉里选。精确匹配、不分大小写。
 */
function TextFilter({
  label,
  value,
  placeholder,
  maxLength,
  hint,
  suggestions = [],
  className,
  onChange,
}: {
  label: string
  value: string
  placeholder: string
  maxLength: number
  hint: string
  suggestions?: readonly string[]
  className?: string
  onChange: (value: string) => void
}) {
  const inputId = useId()
  const listId = useId()
  const hintId = useId()
  const [draft, setDraft] = useState(value)
  const [synced, setSynced] = useState(value)
  if (value !== synced) {
    setSynced(value)
    setDraft(value)
  }
  const commit = () => {
    if (draft.trim() !== value) onChange(draft.trim())
  }
  return (
    <div className="flex items-center gap-2">
      <label htmlFor={inputId} className="text-sm text-ink2">
        {label}
      </label>
      <Input
        id={inputId}
        value={draft}
        list={suggestions.length > 0 ? listId : undefined}
        maxLength={maxLength}
        autoComplete="off"
        autoCapitalize="none"
        spellCheck={false}
        placeholder={placeholder}
        aria-describedby={hintId}
        onChange={(event) => setDraft(event.target.value)}
        onBlur={commit}
        onKeyDown={(event) => {
          if (event.key === 'Enter') {
            event.preventDefault()
            commit()
          }
        }}
        className={cn('h-[30px] font-mono text-sm', className)}
      />
      {suggestions.length > 0 && (
        <datalist id={listId}>
          {suggestions.map((s) => (
            <option key={s} value={s}>
              {s}
            </option>
          ))}
        </datalist>
      )}
      <span id={hintId} className="sr-only">
        {hint}
      </span>
    </div>
  )
}

/** 时间段（北京日期，两头都含）。 */
function DateRange({ from, to, onChange }: { from: string; to: string; onChange: (change: Partial<AuditView>) => void }) {
  const fromId = useId()
  const toId = useId()
  return (
    <div className="flex flex-wrap items-center gap-2 text-sm text-ink2">
      <label htmlFor={fromId}>时间</label>
      <Input
        id={fromId}
        type="date"
        value={from}
        aria-label="从哪天起（北京时间）"
        onChange={(event) => onChange({ from: event.target.value })}
        className="h-[30px] w-[9.5rem] text-sm tabular-nums"
      />
      <label htmlFor={toId}>至</label>
      <Input
        id={toId}
        type="date"
        value={to}
        aria-label="到哪天为止（北京时间，含这一天）"
        onChange={(event) => onChange({ to: event.target.value })}
        className="h-[30px] w-[9.5rem] text-sm tabular-nums"
      />
    </div>
  )
}

function AuditRow({ item, lookups, displayNames, onOpen }: { item: AuditItem; lookups: NameLookups; displayNames: ReadonlyMap<number, string>; onOpen: () => void }) {
  const actor = actorOf(item, displayNames)
  const via = viaToken(item)
  const tone = actionTone(item.action)
  const target = targetText(item, lookups)
  const summary = detailSummary(describeDetail(item, lookups))
  const attempt = item.action === 'auth.login_failed' && actor.kind === 'visitor' ? loginAttemptOf(item) : null
  const digest = unknownLoginDigest(item.target)
  return (
    <TableRow>
      <TableRowHeader className="font-normal tabular-nums">
        <button type="button" onClick={onOpen} className="rounded-sm text-ink2 hover:text-ink hover:underline" title={formatDateTime(item.created_at)} aria-label={`${formatDateTime(item.created_at)} ${actionLabel(item.action)}，查看详情`}>
          {formatClock(item.created_at)}
        </button>
      </TableRowHeader>
      <TableCell className="max-w-40">
        {actor.kind === 'user' ? (
          <>
            <span className="block truncate font-mono text-ink" title={actor.note ?? undefined}>
              {actor.name}
            </span>
            {via && (
              <span className="block truncate text-xs text-ink3" title={via}>
                {via}
              </span>
            )}
          </>
        ) : (
          <span className="inline-flex items-center gap-1.5">
            <Badge tone={actor.kind === 'unknown' ? 'bad' : actor.kind === 'throttle' ? 'warn' : 'neutral'}>{ACTOR_BADGE[actor.kind]}</Badge>
            {(actor.kind === 'unknown' || actor.kind === 'deleted' || actor.kind === 'unmatched') && <span className="truncate font-mono text-ink2">{actor.name}</span>}
          </span>
        )}
      </TableCell>
      <TableCell>
        <span className="inline-flex items-center gap-2">
          {tone === 'neutral' ? <span className="text-ink">{actionLabel(item.action)}</span> : <StatusTag tone={tone}>{actionLabel(item.action)}</StatusTag>}
          {egressSwitched(item) && <Badge tone="warn">出口刚切换</Badge>}
          <code className="hidden font-mono text-2xs text-ink3 2xl:inline">{item.action}</code>
        </span>
      </TableCell>
      <TableCell className="max-w-56 text-ink2">
        {attempt === 'unknown' ? (
          <span className="inline-flex items-center gap-1.5">
            <Badge tone="bad">{LOGIN_ATTEMPT_BADGE.unknown}</Badge>
            {digest && <span className="font-mono text-xs">{digest}</span>}
          </span>
        ) : (
          <span className="block truncate" title={target ?? undefined}>
            {target ?? <span className="text-ink3">—</span>}
          </span>
        )}
      </TableCell>
      <TableCell className="hidden max-w-80 truncate text-xs text-ink3 md:table-cell" title={summary || undefined}>
        {summary || '—'}
      </TableCell>
      <TableCell className="hidden text-xs text-ink3 sm:table-cell">{ipText(item.ip)}</TableCell>
    </TableRow>
  )
}

function ListSkeleton() {
  return (
    <div aria-busy="true" className="flex flex-col gap-3 px-4 py-4">
      <output className="sr-only">正在读取审计日志</output>
      {[0, 1, 2, 3, 4, 5, 6].map((i) => (
        <Skeleton key={i} className="h-9" />
      ))}
    </div>
  )
}

function useLookups() {
  const can = useAccess()
  // 有相应权限才取：把 id 说成名字（角色、成员、组件、账号的显示名），没有就显示 #id
  const roles = useQuery({ ...adminRolesQuery(), enabled: can('roles') })
  const users = useQuery({ ...adminUsersQuery(), enabled: can('users') })
  const members = useQuery({ ...memberOptionsQuery(), enabled: can('listMembers') })
  const components = useQuery({ ...componentOptionsQuery(), enabled: can('components') })
  const lookups: NameLookups = useMemo(
    () => ({
      roles: roles.data ? new Map(roles.data.map((r) => [r.id, r.display_name])) : undefined,
      members: members.data ? new Map(members.data.map((m) => [m.id, m.name])) : undefined,
      components: components.data ? new Map(components.data.map((c) => [c.id, c.name || c.item_id])) : undefined,
    }),
    [roles.data, members.data, components.data],
  )
  const displayNames = useMemo(() => new Map((users.data ?? []).map((u) => [u.id, u.display_name])), [users.data])
  const usernames = useMemo(() => (users.data ?? []).map((u) => u.username), [users.data])
  return { lookups, displayNames, usernames }
}

/** 「登录安全」的快捷筛选（按动作精确筛），点一下只看这种，再点一下取消。 */
function SecurityChips({ exact, onChange }: { exact: string; onChange: (exact: string) => void }) {
  return (
    <div className="flex flex-wrap items-center gap-1.5 text-sm">
      <span className="mr-0.5 text-ink3">登录安全：</span>
      {SECURITY_FILTERS.map((f) => {
        const active = exact === f.exact
        return (
          <button
            key={f.exact}
            type="button"
            aria-pressed={active}
            title={actionLabel(f.exact)}
            onClick={() => onChange(active ? '' : f.exact)}
            className={cn(
              'inline-flex h-[26px] items-center rounded-md border px-2.5 text-sm transition-colors duration-150',
              active ? 'border-brandhov bg-brand font-medium text-brandink' : 'border-line2 bg-surf text-ink hover:bg-hover',
            )}
          >
            {f.label}
          </button>
        )
      })}
    </div>
  )
}

function AuditContent() {
  const [params, setParams] = useSearchParams()
  const view = readAuditView(params)
  const narrow = useMediaQuery(NARROW_QUERY)
  // 本机记住上次的条件（对象是名字，不记，「恢复默认」时一并去掉）
  const memory = useRememberedParams('audit', ['action', 'exact', 'user', 'from', 'to'], ['target'])
  const update = useCallback(
    (change: Partial<AuditView>) => setParams((prev) => writeAuditView(prev, change), { replace: true, preventScrollReset: true }),
    [setParams],
  )
  const query = useAuditLog(auditQueryOf(view))
  const { lookups, displayNames, usernames } = useLookups()
  const [open, setOpen] = useState<AuditItem | null>(null)
  const now: UnixSeconds = liveNowSeconds()
  const items = useMemo(() => query.data?.pages.flatMap((p) => p.items) ?? [], [query.data])
  const total = query.data?.pages[0]?.total ?? null
  const groups = groupByDay(items, now)
  const filtering = isFiltering(view)
  const stale = query.isPlaceholderData
  const clear = () => update(CLEARED_VIEW)

  let body
  if (query.isPending) body = <ListSkeleton />
  else if (query.isError && !query.data) {
    body = (
      <StateLine
        kind="error"
        action={
          <Button size="sm" onClick={() => void query.refetch()} loading={query.isFetching}>
            重试
          </Button>
        }
      >
        读取审计日志失败{isApiError(query.error) ? `（${query.error.code}）` : ''}
      </StateLine>
    )
  } else if (items.length === 0) {
    body = (
      <StateLine
        action={
          filtering && (
            <Button size="sm" onClick={clear}>
              清除筛选
            </Button>
          )
        }
      >
        {filtering ? `无匹配记录：${filterSummary(view)}` : '没有审计记录'}
      </StateLine>
    )
  } else {
    body = (
      <div aria-busy={stale || undefined} className={cn('transition-opacity duration-150', stale && 'opacity-60')}>
        <Table density="compact">
          <TableCaption>审计日志，新的在前</TableCaption>
          <TableHeader>
            <TableRow>
              <TableHead aria-sort="descending">时间 ↓</TableHead>
              <TableHead>操作人</TableHead>
              <TableHead>动作</TableHead>
              <TableHead>对象</TableHead>
              <TableHead className="hidden md:table-cell">详情</TableHead>
              <TableHead className="hidden sm:table-cell">来源</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {groups.map((group) => (
              <Fragment key={group.day}>
                <TableRow className="hover:bg-transparent">
                  <TableCell colSpan={6} className="bg-bg text-xs font-medium text-ink3">
                    {group.label}
                    <span className="ml-2 font-normal tabular-nums">{group.items.length}</span>
                  </TableCell>
                </TableRow>
                {group.items.map((item) => (
                  <AuditRow key={item.id} item={item} lookups={lookups} displayNames={displayNames} onOpen={() => setOpen(item)} />
                ))}
              </Fragment>
            ))}
          </TableBody>
        </Table>
        {(query.hasNextPage || query.isFetchNextPageError) && (
          <PanelFooter className="flex flex-wrap items-center gap-3">
            {query.hasNextPage && (
              <Button size="sm" loading={query.isFetchingNextPage} onClick={() => void query.fetchNextPage()}>
                加载更早的记录
              </Button>
            )}
            {query.isFetchNextPageError && <span className="text-bad">加载失败{isApiError(query.error) ? `（${query.error.code}）` : ''}</span>}
          </PanelFooter>
        )}
      </div>
    )
  }

  const description =
    total === null ? undefined : `${formatInteger(total)} 条${items.length > 0 && items.length < total ? ` · 已加载 ${formatInteger(items.length)}` : ''}`

  return (
    <PageContent>
      <TopbarActions>
        <Button onClick={() => void query.refetch()} loading={query.isRefetching && !query.isFetchingNextPage} aria-label="刷新审计日志">
          <RefreshCw aria-hidden />
          刷新
        </Button>
      </TopbarActions>
      <Panel>
        <PanelHeader
          title="审计日志"
          description={description}
          actions={
            memory.custom && (
              <Button variant="link" size="sm" onClick={memory.reset}>
                恢复默认
              </Button>
            )
          }
        />
        <div className="flex flex-col gap-2 border-b border-line px-(--panel-x) py-2">
          {/* 时间段留在外面；动作、操作人、对象、登录安全、仅系统：手机上收进「筛选」弹层 */}
          {narrow && <DateRange from={view.from} to={view.to} onChange={update} />}
          <ResponsiveFilters
            keys={['action', 'user', 'target', 'exact']}
            count={[view.action, view.user, view.target, view.exact].filter(Boolean).length}
            chips={[
              ...(view.action ? [{ label: `动作：${view.action}`, keys: ['action'] }] : []),
              ...(view.exact ? [{ label: actionLabel(view.exact), keys: ['exact'] }] : []),
              ...(view.user ? [{ label: `操作人：${view.user}`, keys: ['user'] }] : []),
              ...(view.target ? [{ label: `对象：${view.target}`, keys: ['target'] }] : []),
            ]}
          >
            <div className="flex flex-col gap-2">
              <div className="flex flex-wrap items-center gap-x-5 gap-y-2.5">
                <ActionFilter value={view.action} onChange={(action) => update({ action })} />
                <TextFilter
                  label="操作人"
                  value={view.user}
                  placeholder="用户名，如 admin"
                  maxLength={MAX_FILTER_LENGTH}
                  hint="填完整的用户名，不分大小写；system 是系统自己做的事，cli 是服务器命令行。按回车生效。"
                  suggestions={[...usernames, SYSTEM_USERNAME, CLI_USERNAME]}
                  className="w-40"
                  onChange={(user) => update({ user })}
                />
                <TextFilter
                  label="对象"
                  value={view.target}
                  placeholder="用户名、角色、地址…"
                  maxLength={MAX_TARGET_LENGTH}
                  hint="操作对象，填完整，不分大小写：账号的用户名、角色标识、来访地址、网易账号名称、组件或结算期的编号。按回车生效。"
                  suggestions={usernames}
                  className="w-44"
                  onChange={(target) => update({ target })}
                />
                {!narrow && <DateRange from={view.from} to={view.to} onChange={update} />}
              </div>
              <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
                <SecurityChips exact={view.exact} onChange={(exact) => update({ exact, action: exact ? '' : view.action })} />
                <Button
                  size="sm"
                  variant={view.user === SYSTEM_USERNAME ? 'primary' : 'default'}
                  aria-pressed={view.user === SYSTEM_USERNAME}
                  onClick={() => update({ user: view.user === SYSTEM_USERNAME ? '' : SYSTEM_USERNAME })}
                >
                  仅系统
                </Button>
              </div>
            </div>
          </ResponsiveFilters>
          {view.exact && !SECURITY_FILTERS.some((f) => f.exact === view.exact) && (
            <p className="flex flex-wrap items-center gap-2 text-sm">
              <span className="text-ink3">动作</span>
              <Badge>{actionLabel(view.exact)}</Badge>
              <code className="font-mono text-xs text-ink3">{view.exact}</code>
              <Button size="xs" variant="ghost" aria-label="不限动作" onClick={() => update({ exact: '' })}>
                <XIcon aria-hidden className="size-3.5" />
              </Button>
            </p>
          )}
        </div>
        {body}
      </Panel>
      <AuditDetailDialog
        item={open}
        lookups={lookups}
        displayNames={displayNames}
        now={now}
        onClose={() => setOpen(null)}
        onFilter={(change) => {
          setOpen(null)
          update(change)
        }}
      />
    </PageContent>
  )
}

/**
 * 审计日志：谁在什么时候从哪里做了什么，新的在前，带符合条件的总数。按动作（前缀或精确）、操作人、对象、时间段筛选
 * （存在地址栏，账号管理页可以带着条件跳过来），「登录安全」一排是登录失败和几种自动锁定的快捷入口；往下加载更早的。
 * 需要 admin.audit。
 */
export function AuditPage() {
  return <AuditContent />
}
