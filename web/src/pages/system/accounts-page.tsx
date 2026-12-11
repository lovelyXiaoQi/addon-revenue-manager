import { useQuery } from '@tanstack/react-query'
import { Plus } from 'lucide-react'
import { Suspense, useState } from 'react'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage, retryWhenRateLimited } from '@/api/http'
import { useNeteaseAccounts, useUpdateNeteaseAccount } from '@/api/queries/system'
import { syncStatesQuery } from '@/api/queries/sync'
import { useAccess } from '@/app/access'
import { TopbarActions } from '@/app/shell/topbar-slots'
import { StateLine } from '@/components/app/empty-state'
import { PageContent } from '@/components/app/page'
import { Panel, PanelHeader } from '@/components/app/panel'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { platformKey, useListingFlags } from '@/pages/components/use-listing-flags'
import type { NeteaseAccount } from '@/types/system'

import { AccountCard, type CardHandlers } from './accounts-card'
import { CookieDialog } from './accounts-cookie'
import { ConfirmDialog, LabelDialog, type ConfirmTarget, type LabelTarget } from './accounts-dialogs'
import { LoginDialog } from './accounts-login'
import { useLoginController } from './accounts-login-flow'
import { accountSyncSummary, moveAccount } from './accounts-model'
import { ConnectionPanel } from './connection-panel'

function AccountsSkeleton() {
  return (
    <PageContent aria-busy="true">
      <output className="sr-only">正在加载网易账号</output>
      {[0, 1, 2].map((i) => (
        <div key={i} aria-hidden className="rounded-lg border border-line bg-surf">
          <div className="flex items-center justify-between gap-3 border-b border-line px-4 py-3">
            <span className="flex items-center gap-2">
              <Skeleton className="h-5 w-16" />
              <Skeleton className="h-[22px] w-14 rounded-sm" />
            </span>
            <span className="flex gap-2">
              <Skeleton className="h-7 w-24" />
              <Skeleton className="h-7 w-7" />
            </span>
          </div>
          <div className="flex flex-col gap-2.5 px-4 py-3">
            <Skeleton className="h-4 w-2/3" />
            <div className="grid grid-cols-1 gap-x-8 gap-y-2.5 sm:grid-cols-2">
              {[0, 1, 2, 3].map((j) => (
                <Skeleton key={j} className="h-4" />
              ))}
            </div>
          </div>
        </div>
      ))}
    </PageContent>
  )
}

/**
 * 调整顺序：按新顺序重新编号，逐个改（只改变了的那几个，一个接一个发，不并发）。账号多时一次要发好几个写请求，
 * 撞上写请求限速（429 rate_limited）就按服务端说的秒数等一等再发同一个（被限速的请求没有执行，重发是安全的）。
 * 中途失败时以服务端为准重新取一次列表。
 */
function useMoveAccount(accounts: readonly NeteaseAccount[]) {
  const update = useUpdateNeteaseAccount({ onError: () => undefined })
  const [moving, setMoving] = useState(false)
  const move = async (account: NeteaseAccount, delta: -1 | 1) => {
    const patches = moveAccount(accounts, account.id, delta)
    if (patches.length === 0 || moving) return
    setMoving(true)
    try {
      for (const p of patches) {
        await retryWhenRateLimited(() => update.mutateAsync({ id: p.id, patch: { sort_order: p.sort_order } }))
      }
      toast.success(`已把「${account.label}」${delta < 0 ? '上移' : '下移'}一位`)
    } catch (error) {
      toast.error('调整顺序失败', { description: errorMessage(error, '') || undefined })
    } finally {
      setMoving(false)
    }
  }
  return { move, moving }
}

function AccountsContent() {
  const can = useAccess()
  const accounts = useNeteaseAccounts()
  // 组件个数接口直接给；拉取得怎么样从拉取状态拼（要 sync.manage），取不到时只说个数
  const states = useQuery({ ...syncStatesQuery(), enabled: can('runSync') })
  const login = useLoginController()
  const { move, moving } = useMoveAccount(accounts)
  const [cookieFor, setCookieFor] = useState<NeteaseAccount | null>(null)
  const [labelTarget, setLabelTarget] = useState<LabelTarget | null>(null)
  const [confirm, setConfirm] = useState<ConfirmTarget | null>(null)
  const now = liveNowSeconds()

  const listing = useListingFlags()
  const summaryOf = (account: NeteaseAccount) =>
    accountSyncSummary(account, states.data, {
      unlisted: listing.unlistedByAccount.get(account.id) ?? 0,
      isUnlisted: (r) => listing.unlistedPlatforms.has(platformKey(r.component_id, r.platform)),
    })
  const handlers: CardHandlers = {
    login: login.open,
    cookie: setCookieFor,
    rename: (account) => setLabelTarget({ mode: 'rename', account }),
    confirm: (account, kind) => setConfirm({ kind, account, components: account.component_count }),
    move: (account, delta) => void move(account, delta),
  }
  const create = () => setLabelTarget({ mode: 'create' })

  return (
    <PageContent className="max-w-[64rem]">
      <TopbarActions>
        <Button variant="primary" onClick={create}>
          <Plus aria-hidden />
          新建账号
        </Button>
      </TopbarActions>

      {accounts.length === 0 ? (
        <Panel>
          <PanelHeader title="网易账号" />
          <StateLine
            action={
              <Button size="sm" variant="primary" onClick={create}>
                新建账号
              </Button>
            }
          >
            没有网易账号
          </StateLine>
        </Panel>
      ) : (
        accounts.map((account, index) => (
          <AccountCard
            key={account.id}
            account={account}
            first={index === 0}
            last={index === accounts.length - 1}
            moving={moving}
            summary={summaryOf(account)}
            now={now}
            handlers={handlers}
          />
        ))
      )}

      {/* 网易连接平时在拉取计划页；没有 sync.manage 的人进不去那一页，在这里看和改 */}
      {!can('sync') && <ConnectionPanel />}

      <LoginDialog controller={login} />
      <CookieDialog account={cookieFor} onClose={() => setCookieFor(null)} />
      <LabelDialog target={labelTarget} accounts={accounts} onClose={() => setLabelTarget(null)} />
      <ConfirmDialog target={confirm} onClose={() => setConfirm(null)} />
    </PageContent>
  )
}

/** 网易账号：平台托管的网易开发者账号的登录状态和凭据（要 settings.netease）。 */
export function AccountsPage() {
  return (
    <Suspense fallback={<AccountsSkeleton />}>
      <AccountsContent />
    </Suspense>
  )
}
