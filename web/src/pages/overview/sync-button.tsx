import { useQuery, useQueryClient } from '@tanstack/react-query'
import { LoaderCircle } from 'lucide-react'
import { useNavigate } from 'react-router'
import { toast } from 'sonner'

import { errorMessage, isApiError } from '@/api/http'
import { componentsQuery } from '@/api/queries/components'
import { syncKeys, syncSettingsQuery, useStartSyncRun } from '@/api/queries/sync'
import { neteaseAccountsQuery } from '@/api/queries/system'
import { useAccess } from '@/app/access'
import { IconSync } from '@/components/app/icons'
import { Button } from '@/components/ui/button'
import { jobRangeText, type Names } from '@/pages/system/sync-model'
import { useJobWatcher } from '@/pages/system/sync-watcher'

/*
 * 总览顶栏的「立即拉取」（要 sync.manage）：拉全部组件最近「回补天数」那么长的流水（POST /api/sync/run，不带账号）。
 * 和拉取计划页是同一套：服务端立刻回答、在后台跑；发起后提示，按钮变成「正在拉取」，盯着正在跑的任务（有任务时
 * 每 3 秒问一次），结束时提示结果并刷新页面上的数字（sync-watcher 的 useJobWatcher）。
 */

/** 任务的名字（结束时的提示里用）：账号名、组件名有权限才取得到，取不到时说编号。 */
function useNames(): Names {
  const can = useAccess()
  const accounts = useQuery({ ...neteaseAccountsQuery(), enabled: can('accounts') })
  const components = useQuery({ ...componentsQuery(), enabled: can('components') })
  return {
    account: (id) => accounts.data?.find((a) => a.id === id)?.label ?? `账号 ${id}`,
    component: (id) => {
      const c = components.data?.find((x) => x.id === id)
      return c ? c.name || c.item_id : undefined
    },
  }
}

export function OverviewSyncButton() {
  const client = useQueryClient()
  const navigate = useNavigate()
  const can = useAccess()
  const names = useNames()
  const watcher = useJobWatcher(names)
  const settings = useQuery(syncSettingsQuery())
  const runningAll = watcher.jobs.some((j) => j.scope === 'all')
  const progress = can('sync') ? { action: { label: '查看进度', onClick: () => navigate('/system/sync') } } : {}

  const start = useStartSyncRun({
    onError: (error) => {
      if (isApiError(error) && error.code === 'sync_running') {
        toast.info('全部组件正在拉取', { description: error.message || undefined, ...progress })
        void client.invalidateQueries({ queryKey: syncKeys.jobs() })
        return
      }
      toast.error('发起拉取失败', { description: errorMessage(error, '') || undefined })
    },
  })

  if (runningAll) {
    return (
      <Button variant="primary" disabled aria-busy>
        <LoaderCircle aria-hidden className="animate-spin" />
        正在拉取
      </Button>
    )
  }

  const days = settings.data?.backfill_days
  return (
    <Button
      variant="primary"
      loading={start.isPending}
      onClick={() =>
        start.mutate(
          {},
          {
            onSuccess: (job) =>
              toast.success('已开始拉取全部组件', {
                description: jobRangeText(job) || (days ? `最近 ${days} 天` : undefined),
                ...progress,
              }),
          },
        )
      }
    >
      {!start.isPending && <IconSync />}
      立即拉取
    </Button>
  )
}
