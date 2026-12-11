import { useQuery } from '@tanstack/react-query'

import { usePrincipal } from '@/api/queries/auth'
import { neteaseAccountsQuery } from '@/api/queries/system'
import { syncStatesQuery } from '@/api/queries/sync'
import { useAccess } from '@/app/access'
import { TopbarActions } from '@/app/shell/topbar-slots'
import { PageContent } from '@/components/app/page'
import { UrlTabs, UrlTabsList, type UrlTabItem } from '@/components/app/url-tabs'
import { useRememberedParams } from '@/components/app/use-remembered-params'
import { Button } from '@/components/ui/button'
import { TabsContent } from '@/components/ui/tabs'

import { ConnectionPanel } from './connection-panel'
import { JobsPanel, SyncNowMenu, type AccountOption } from './sync-jobs'
import type { Names } from './sync-model'
import { RunsPanel } from './sync-runs'
import { SettingsPanel } from './sync-settings'
import { StatesPanel, type AccountInfo } from './sync-states'
import { useJobWatcher } from './sync-watcher'

/**
 * 拉取计划（要 sync.manage）：正在后台跑的拉取在最上面；下面按标签分组（存在地址栏 ?tab=）：组件状态、拉取记录、计划
 * （拉取的节奏和网易连接：出口、请求间隔）。
 * 顶栏可以立即拉取全部或某个网易账号。
 *
 * 账号名来自网易账号列表（要 settings.netease，默认角色里能管拉取的都有）；没有这个权限时写「账号 N」。
 */
export function SyncPage() {
  const can = useAccess()
  const { user } = usePrincipal()
  // 本机记住上次的标签页和条件（地址栏没带时套用）
  const memory = useRememberedParams('sync', ['tab', 'account', 'failing', 'sort', 'runs_sort'], ['q'])
  const accounts = useQuery({ ...neteaseAccountsQuery(), enabled: can('accounts') })
  const states = useQuery(syncStatesQuery())

  const accountLabel = (id: number) => accounts.data?.find((a) => a.id === id)?.label ?? `账号 ${id}`
  const names: Names = {
    account: accountLabel,
    component: (id) => {
      const row = states.data?.find((r) => r.component_id === id)
      return row ? row.component_name || row.item_id : undefined
    },
  }
  const watcher = useJobWatcher(names)
  const info: AccountInfo = {
    label: accountLabel,
    account: (id) => accounts.data?.find((a) => a.id === id),
  }

  // 「立即拉取」能选的账号：有账号列表时按它（停用的列出来但不能选）；没有时从拉取状态里出现过的账号拼
  const options: AccountOption[] = accounts.data
    ? accounts.data.map((a) => ({ id: a.id, label: a.label, active: a.is_active }))
    : [...new Set((states.data ?? []).map((r) => r.account_id))]
        .toSorted((a, b) => a - b)
        .map((id) => ({ id, label: accountLabel(id), active: true }))

  return (
    <UrlTabs items={TABS}>
      <TopbarActions>
        <SyncNowMenu accounts={options} jobs={watcher.jobs} names={names} />
      </TopbarActions>
      <div className="flex items-center justify-between gap-2 border-b border-line bg-surf px-(--page-x) shell:px-(--page-x-shell)">
        <UrlTabsList aria-label="拉取计划" />
        {memory.custom && (
          <Button variant="link" size="sm" className="shrink-0" onClick={memory.reset}>
            恢复默认
          </Button>
        )}
      </div>
      <PageContent>
        <JobsPanel jobs={watcher.jobs} finished={watcher.finished} names={names} onDismiss={watcher.dismiss} />
        <TabsContent value="states">
          <StatesPanel running={watcher.running} info={info} />
        </TabsContent>
        <TabsContent value="runs">
          <RunsPanel running={watcher.running} ctx={{ accountLabel, meId: user.id }} />
        </TabsContent>
        <TabsContent value="plan">
          <div className="flex flex-col gap-(--page-gap)">
            <SettingsPanel className="max-w-[44rem]" accountLabel={accountLabel} />
            <ConnectionPanel className="max-w-[44rem]" />
          </div>
        </TabsContent>
      </PageContent>
    </UrlTabs>
  )
}

/** 第一项是默认：网易账号页的「组件」链接（?account=）直接落在组件状态上。 */
const TABS: readonly UrlTabItem[] = [
  { value: 'states', label: '组件状态' },
  { value: 'runs', label: '拉取记录' },
  { value: 'plan', label: '计划' },
]
