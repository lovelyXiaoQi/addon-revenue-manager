import { cn } from 'cn'
import { ChevronDown, ChevronUp, Ellipsis } from 'lucide-react'
import type * as React from 'react'
import { Link } from 'react-router'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { useCheckNeteaseAccount, useUpdateNeteaseAccount } from '@/api/queries/system'
import { useAccess } from '@/app/access'
import { Panel, PanelHeader } from '@/components/app/panel'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { PLACEHOLDER } from '@/lib/format'
import type { UnixSeconds } from '@/types/common'
import type { NeteaseAccount } from '@/types/system'

import {
  accountActions,
  hasCredentials,
  sessionTag,
  type AccountAction,
  type AccountSyncSummary,
  type LoginVia,
} from './accounts-model'
import { useListingsRefresh, type RefreshNoteState } from './accounts-refresh'
import { NO_JOB_RESULT, listingsCountsOf, type ListingsCounts } from './sync-model'
import { UncertainBadge, UncertainCreates } from './uncertain-creates'

export type CardHandlers = {
  login: (account: NeteaseAccount, via: LoginVia) => void
  cookie: (account: NeteaseAccount) => void
  rename: (account: NeteaseAccount) => void
  confirm: (account: NeteaseAccount, kind: 'deactivate' | 'clear') => void
  move: (account: NeteaseAccount, delta: -1 | 1) => void
}

type CardProps = {
  account: NeteaseAccount
  first: boolean
  last: boolean
  /** 正在调整顺序（调完之前上移下移都不能点）。 */
  moving: boolean
  /** 这个账号下的组件个数和拉取情况（拉取情况要 sync.manage，没有时只有个数）。 */
  summary: AccountSyncSummary
  now: UnixSeconds
  handlers: CardHandlers
}

const ACTION_LABEL: Record<AccountAction, string> = {
  login: '邮箱密码登录',
  relogin: '重新登录',
  cookie: '导入 Cookie',
  check: '检查登录状态',
  refresh: '刷新作品列表',
  activate: '启用',
}

/** 「检查登录状态」的结果：看返回的状态和原因（检查本身不会因为网易出错而失败）。 */
function announceCheck(account: NeteaseAccount) {
  const name = `「${account.label}」`
  switch (account.session_state) {
    case 'ok':
      toast.success(`${name}登录正常`, { description: account.nickname ? `昵称：${account.nickname}` : undefined })
      return
    case 'expired':
      toast.error(`${name}登录失效`, { description: account.last_error || undefined })
      return
    case 'error':
      toast.error(`${name}检查失败`, { description: account.last_error || undefined })
      return
    case 'none':
      toast.info(`${name}无凭据`)
  }
}

function Counts({ counts }: { counts: ListingsCounts }) {
  return (
    <>
      {listingsCountsOf(counts).map((c) => (
        <Badge key={c.text} tone={c.tone} className="tabular-nums">
          {c.text}
        </Badge>
      ))}
    </>
  )
}

/** 刷新作品列表的结果：数字是徽标，要原样列出的（不可用的原因、出错的说明）一行。留到点「关闭」（后台在做时没有）。 */
function RefreshNote({ note, onDismiss }: { note: RefreshNoteState; onDismiss: () => void }) {
  const can = useAccess()
  let badges: React.ReactNode = null
  let line: React.ReactNode = null
  let status: { tone: 'ok' | 'warn' | 'bad' | 'neutral'; label: string }
  switch (note.kind) {
    case 'done':
      status = { tone: note.counts.mismatched > 0 ? 'warn' : 'ok', label: '已刷新' }
      badges = <Counts counts={note.counts} />
      break
    case 'background':
      status = { tone: 'neutral', label: '后台刷新中' }
      line = (
        <span className="tabular-nums">
          {note.job && (
            <>
              {`${note.job.requested_by_name} · `}
              <Stamp at={note.job.started_at} now={liveNowSeconds()} />
            </>
          )}
          {can('sync') && (
            <Link to="/system/sync" className="text-link ml-2">
              拉取计划
            </Link>
          )}
        </span>
      )
      break
    case 'partial':
      status = { tone: 'warn', label: '部分更新' }
      badges = note.counts ? <Counts counts={note.counts} /> : null
      line = note.message
      break
    case 'unavailable':
      status = { tone: 'warn', label: '未拉' }
      line = `${note.account} 不可用：${note.reason}`
      break
    case 'failed':
      status = { tone: 'bad', label: '刷新失败' }
      line = note.message
      break
    case 'unknown':
      status = { tone: 'neutral', label: '已结束' }
      line = NO_JOB_RESULT
      break
    case 'ended':
      status = { tone: 'neutral', label: '已结束' }
      line = '另一次刷新刚完成'
  }
  return (
    <div className="flex flex-col gap-1 text-sm">
      <output className="flex flex-wrap items-center gap-1.5">
        <span className="text-ink3">作品列表</span>
        <StatusTag tone={status.tone}>{status.label}</StatusTag>
        {badges}
        {note.kind !== 'background' && (
          <button type="button" onClick={onDismiss} className="text-link ml-auto text-sm">
            关闭
          </button>
        )}
      </output>
      {line && <span className="text-xs break-words text-ink2">{line}</span>}
    </div>
  )
}

/** 一项事实：名称、值（值空的时候是淡色「—」）。 */
function Item({ term, children, className }: { term: string; children: React.ReactNode; className?: string }) {
  return (
    <div className="contents">
      <dt className="text-ink3">{term}</dt>
      <dd className={cn('min-w-0 truncate text-ink tabular-nums', className)}>{children}</dd>
    </div>
  )
}

const muted = <span className="text-ink3">{PLACEHOLDER}</span>

/**
 * 一个网易账号：标题行是名称、登录状态和按状态最该做的一个动作（其余收进「更多」）；正文是固定顺序的一组事实
 * （邮箱、昵称、密码、上次登录、确认有效、组件、最近成功拉取、连续失败），最近的错误原样一行，刷新作品列表的结果一行。
 */
export function AccountCard({ account: a, first, last, moving, summary, now, handlers }: CardProps) {
  const can = useAccess()
  const check = useCheckNeteaseAccount()
  const activate = useUpdateNeteaseAccount()
  const listings = useListingsRefresh(a, can('runSync'))
  const tag = sessionTag(a.session_state)
  const actions = accountActions(a, can('runSync'))

  const run = (action: AccountAction) => {
    switch (action) {
      case 'login':
        handlers.login(a, 'login')
        return
      case 'relogin':
        handlers.login(a, 'relogin')
        return
      case 'cookie':
        handlers.cookie(a)
        return
      case 'check':
        check.mutate(a.id, { onSuccess: announceCheck })
        return
      case 'refresh':
        listings.run()
        return
      case 'activate':
        activate.mutate({ id: a.id, patch: { is_active: true } }, { onSuccess: () => toast.success(`已启用「${a.label}」`) })
    }
  }

  const pending: Partial<Record<AccountAction, { busy: boolean; label: string }>> = {
    check: { busy: check.isPending, label: '正在检查…' },
    refresh: { busy: listings.pending || listings.background, label: listings.background ? '正在后台刷新…' : '正在刷新…' },
    activate: { busy: activate.isPending, label: '正在启用…' },
  }
  const stamp = (ts: number | null) => (ts ? <Stamp at={ts} now={now} /> : muted)

  return (
    <Panel>
      <PanelHeader
        title={
          <span className="flex flex-wrap items-center gap-2">
            {a.label}
            <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
            {/* 发现过另一个网易身份、还没核对成功：取数暂停，直到用原来那个网易账号重新登录或导入它的 Cookie */}
            {a.identity_blocked && <StatusTag tone="bad">身份不符</StatusTag>}
            {!a.is_active && <StatusTag status="disabled" />}
            <UncertainBadge open={a.uncertain_creates_open} />
          </span>
        }
        actions={
          <>
            {actions.buttons.map((action) => {
              const state = pending[action]
              return (
                <Button
                  key={action}
                  size="sm"
                  variant={actions.primary === action ? 'primary' : 'default'}
                  loading={state?.busy}
                  onClick={() => run(action)}
                >
                  {state?.busy ? state.label : ACTION_LABEL[action]}
                </Button>
              )
            })}
            <DropdownMenu>
              <DropdownMenuTrigger render={<Button size="icon-sm" aria-label={`「${a.label}」的更多操作`} />}>
                <Ellipsis aria-hidden />
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                {actions.more.map((action) => (
                  <DropdownMenuItem key={action} disabled={pending[action]?.busy} onClick={() => run(action)}>
                    {ACTION_LABEL[action]}
                  </DropdownMenuItem>
                ))}
                {actions.more.length > 0 && <DropdownMenuSeparator />}
                <DropdownMenuItem onClick={() => handlers.rename(a)}>改名</DropdownMenuItem>
                <DropdownMenuItem disabled={first || moving} onClick={() => handlers.move(a, -1)}>
                  <ChevronUp aria-hidden />
                  上移
                </DropdownMenuItem>
                <DropdownMenuItem disabled={last || moving} onClick={() => handlers.move(a, 1)}>
                  <ChevronDown aria-hidden />
                  下移
                </DropdownMenuItem>
                <DropdownMenuSeparator />
                {a.is_active ? (
                  <DropdownMenuItem onClick={() => handlers.confirm(a, 'deactivate')}>停用…</DropdownMenuItem>
                ) : (
                  <DropdownMenuItem disabled={activate.isPending} onClick={() => run('activate')}>
                    启用
                  </DropdownMenuItem>
                )}
                {hasCredentials(a) && (
                  <DropdownMenuItem className="text-bad" onClick={() => handlers.confirm(a, 'clear')}>
                    清除凭据…
                  </DropdownMenuItem>
                )}
              </DropdownMenuContent>
            </DropdownMenu>
          </>
        }
      />
      <dl className="grid grid-cols-[max-content_minmax(0,1fr)] gap-x-4 gap-y-1.5 px-(--panel-x) py-2.5 text-sm sm:grid-cols-[repeat(2,max-content_minmax(0,1fr))] lg:grid-cols-[repeat(4,max-content_minmax(0,1fr))]">
        <Item term="邮箱">{a.email_masked || (a.session_state === 'none' ? muted : <span className="text-ink2">仅 Cookie</span>)}</Item>
        <Item term="昵称">{a.nickname || muted}</Item>
        <Item term="密码">{a.has_password ? '已保存' : <span className="text-ink2">未保存</span>}</Item>
        <Item term="上次登录">{stamp(a.last_login_at)}</Item>
        <Item term="确认有效">{stamp(a.last_ok_at)}</Item>
        <Item term="组件">
          <span className="inline-flex items-center gap-1.5">
            {summary.components > 0 && can('runSync') ? (
              <Link to={`/system/sync?account=${a.id}`} className="text-link" aria-label={`「${a.label}」的 ${summary.components} 个组件的拉取状态`}>
                {summary.components}
              </Link>
            ) : (
              summary.components
            )}
            {summary.unlisted > 0 && <StatusTag status="unlisted">未上架 {summary.unlisted}</StatusTag>}
          </span>
        </Item>
        {summary.sync && (
          <>
            <Item term="最近成功拉取">{stamp(summary.sync.lastSuccessAt)}</Item>
            <Item term="连续失败" className={summary.sync.failing > 0 ? 'text-bad' : 'text-ink3'}>
              {summary.sync.failing}
            </Item>
          </>
        )}
      </dl>
      {a.last_error && (
        <p className="flex min-w-0 gap-2 border-t border-line px-(--panel-x) py-2 text-sm text-bad">
          <span className="shrink-0 text-ink3 tabular-nums">{a.last_error_at ? <Stamp at={a.last_error_at} now={now} /> : '最近错误'}</span>
          <span className="min-w-0 break-words">
            {a.last_error}
            {a.last_error_code && <code className="ml-2 font-mono text-xs text-ink3">{a.last_error_code}</code>}
          </span>
        </p>
      )}
      {listings.note && (
        <div className="border-t border-line px-(--panel-x) py-2">
          <RefreshNote note={listings.note} onDismiss={listings.dismiss} />
        </div>
      )}
      <UncertainCreates accountId={a.id} open={a.uncertain_creates_open} />
    </Panel>
  )
}
