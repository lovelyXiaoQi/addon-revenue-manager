import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'
import { toast } from 'sonner'

import { errorMessage, isApiError } from '@/api/http'
import { componentQuery, refreshAfterSync, useSyncComponent } from '@/api/queries/components'
import { neteaseAccountsQuery } from '@/api/queries/system'
import { syncJobsQuery, syncKeys } from '@/api/queries/sync'
import { useAccess } from '@/app/access'
import { JOB_POLL_MS } from '@/pages/system/sync-model'
import { useTrackedJob } from '@/pages/system/sync-watcher'
import type { Component } from '@/types/components'
import type { NeteaseAccount } from '@/types/system'
import type { SyncJob } from '@/types/sync'

import {
  backgroundOutcome,
  backgroundStartedOutcome,
  componentJobOutcome,
  componentName,
  syncErrorOutcome,
  syncResultOutcome,
  type SyncOutcome,
} from './component-model'

/*
 * 组件页的「立即拉取」（POST /api/components/{id}/sync，要 sync.manage）。后端的回答按状态码分，界面上各是：
 *
 * - 拉完了（200）：轻提示说成功几个、失败几个和原因；数字刷新完按钮才恢复。
 * - 这个网易账号正忙、已转到后台（202，回答的是任务本身）：页头下面一行「正在后台拉取」，按钮停用；按任务编号盯着它
 *   （GET /api/sync/jobs/{id}，每 3 秒问一次），结束了就照结果摘要说结果、刷新数字。同一个组件已经在拉（409 sync_running）
 *   时在正在跑的任务里找到它，也这样盯着。
 * - 账号不可用（409 netease_unavailable，或者后台任务的结果里写着这个账号没拉）：页头下面一条提醒，原因原样显示，
 *   能管网易账号的人有去「网易账号」的链接。
 * - 服务正在退出（503）等其余错误：轻提示给出服务端的说明。
 * 任务结束了、按编号却查不到（服务重启过，结束了的只在内存里留一阵）：刷新数字，按刷新后的拉取状态推结果，不会卡在「正在拉取」。
 *
 * 打开页面时这个组件已经在后台拉（别人点的、或者离开前点的）：正在跑的任务里有它，一样盯着、结束了一样提示。
 */

const isJobOf = (componentId: number) => (job: SyncJob) => job.scope === 'component' && job.component_id === componentId

/** 拉取结果的轻提示（立即拉取、补拉已消失的平台都用它）。 */
export function announceSyncOutcome(outcome: SyncOutcome) {
  const options = { description: outcome.description }
  switch (outcome.kind) {
    case 'ok':
      toast.success(outcome.title, options)
      return
    case 'partial':
      toast.warning(outcome.title, options)
      return
    case 'failed':
    case 'error':
    case 'unavailable':
      toast.error(outcome.title, options)
      return
    default:
      toast.info(outcome.title, options)
  }
}

/** 组件所在的网易账号（要 settings.netease 才拿得到，拿不到时为 undefined）：页头的邮箱、拉取状态的「账号没登录」。 */
export function useComponentAccount(component: Pick<Component, 'account_id'>): NeteaseAccount | undefined {
  const can = useAccess()
  const accounts = useQuery({ ...neteaseAccountsQuery(), enabled: can('accounts') })
  return accounts.data?.find((a) => a.id === component.account_id)
}

export type ComponentSync = {
  run: () => void
  /** 请求还在路上（最多 90 秒）。 */
  pending: boolean
  /** 正在后台拉：盯着的任务（job），或者撞上「已经在拉」、还没找到那个任务（job 为 null）；没有时为 null。 */
  background: { job: SyncJob | null } | null
  /** 账号不可用时服务端给的原因（点「知道了」或再拉一次时清掉）。 */
  unavailable: string | null
  dismiss: () => void
}

/** 立即拉取一个组件，以及之后按编号盯着后台任务。没有 sync.manage 时不去问任务（只是不显示按钮）。 */
export function useComponentSync(component: Component): ComponentSync {
  const can = useAccess()
  const client = useQueryClient()
  const allowed = can('runSync')
  const id = component.id
  const name = componentName(component)
  /** 盯着的任务编号：转到后台时拿到的，或者在正在跑的任务里看到的这个组件的那个（结束了也留着，结果从它取）。 */
  const [trackedId, setTrackedId] = useState<string | null>(null)
  /** 撞上「已经在拉」的时刻（毫秒）：之后问到的正在跑的任务里有它就盯着它，没有就是已经拉完了。 */
  const [lookingSince, setLookingSince] = useState<number | null>(null)
  const [unavailable, setUnavailable] = useState<string | null>(null)
  /** 已经提示过、刷新过的那一次（同一次只做一次）。 */
  const settled = useRef<string | null>(null)
  /** 最新的组件（刷新的结果没进缓存时退回它）。 */
  const latest = useRef(component)
  useEffect(() => {
    latest.current = component
  })

  // 正在跑的任务：打开页面时问一次（这个组件是不是已经在拉）；撞上「已经在拉」以后接着问，直到问到一次新的列表
  const jobs = useQuery({
    ...syncJobsQuery(),
    enabled: allowed,
    refetchInterval: (query) => (lookingSince !== null && query.state.dataUpdatedAt <= lookingSince ? JOB_POLL_MS : false),
  })
  const listed = jobs.data?.find(isJobOf(id)) ?? null
  // 正在跑的任务里有这个组件的、不是正在盯的：改盯它
  if (listed && listed.id !== trackedId) {
    setTrackedId(listed.id)
    setLookingSince(null)
  }

  // 按编号盯着的那个任务：还在跑时每 3 秒问一次，结束（或者查不到）就不再问
  const job = useTrackedJob(trackedId, allowed)
  const finished = trackedId !== null && (job.data?.status === 'finished' || job.isError)
  const idle = trackedId === null || finished
  // 撞上「已经在拉」以后问到的列表里没有它：那个任务在这之间已经结束了
  const lookupMissed = lookingSince !== null && idle && !listed && jobs.dataUpdatedAt > lookingSince

  const settleKey = finished ? trackedId : lookupMissed ? `looked-${lookingSince}` : null
  const result = finished && job.data?.status === 'finished' ? job.data.result : null
  /** 任务开始的时间（查不到任务时按撞上「已经在拉」的时刻、或者结束时算）：按拉取状态推结果时用。 */
  const jobStartedAt = job.data?.started_at ?? listed?.started_at ?? null

  // 结束了：刷新数字，再说结果（有结果摘要按它说，查不到按刷新后的拉取状态推）
  useEffect(() => {
    if (!settleKey || settled.current === settleKey) return
    settled.current = settleKey
    void client.invalidateQueries({ queryKey: syncKeys.jobs() })
    const startedAt = jobStartedAt ?? Math.floor((lookingSince ?? Date.now()) / 1000)
    void refreshAfterSync(client).then(() => {
      const fresh = client.getQueryData(componentQuery(id).queryKey) ?? latest.current
      const outcome = result ? componentJobOutcome(name, result) : backgroundOutcome(name, fresh.platforms, startedAt)
      if (outcome.kind === 'unavailable') setUnavailable(outcome.description)
      announceSyncOutcome(outcome)
    })
  }, [settleKey, result, jobStartedAt, lookingSince, client, id, name])

  const sync = useSyncComponent(id, {
    onError: (error) => {
      const outcome: SyncOutcome = isApiError(error)
        ? syncErrorOutcome(name, error)
        : { kind: 'error', title: `没能拉取${name}`, description: errorMessage(error) }
      if (outcome.kind === 'unavailable') {
        setUnavailable(outcome.description)
        // 服务端可能刚发现会话失效：网易账号的状态、待处理事项跟着刷新
        void client.invalidateQueries({ queryKey: ['system'] })
        return
      }
      if (outcome.kind === 'running') {
        setLookingSince(Date.now())
        void client.invalidateQueries({ queryKey: syncKeys.jobs() })
      }
      announceSyncOutcome(outcome)
    },
  })

  const run = () => {
    setUnavailable(null)
    sync.mutate(undefined, {
      onSuccess: (outcome) => {
        if (outcome.kind === 'done') {
          announceSyncOutcome(syncResultOutcome(name, outcome.result))
          return
        }
        // 转到后台：拿到的就是任务本身，按它的编号盯着
        client.setQueryData(syncKeys.job(outcome.job.id), outcome.job)
        setLookingSince(null)
        setTrackedId(outcome.job.id)
        void client.invalidateQueries({ queryKey: syncKeys.jobs() })
        announceSyncOutcome(backgroundStartedOutcome(name))
      },
    })
  }

  let background: ComponentSync['background'] = null
  if (!idle) background = { job: job.data ?? listed ?? null }
  else if (lookingSince !== null && !lookupMissed) background = { job: null }
  return { run, pending: sync.isPending, background, unavailable, dismiss: () => setUnavailable(null) }
}
