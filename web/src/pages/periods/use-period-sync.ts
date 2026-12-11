import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'
import { toast } from 'sonner'

import { errorMessage, isApiError } from '@/api/http'
import { useSyncPeriod } from '@/api/queries/periods'
import { invalidateAfterSync, syncJobQuery, syncJobsQuery, syncKeys } from '@/api/queries/sync'
import { useAccess } from '@/app/access'
import { periodName } from '@/lib/period'
import { JOB_POLL_MS, jobRangeText } from '@/pages/system/sync-model'
import type { Day } from '@/types/common'
import type { Period } from '@/types/periods'
import type { SyncJob } from '@/types/sync'

import { periodSyncOutcome, type SyncTone } from './period-model'

/*
 * 「重新拉取这一期」（POST /api/periods/{id}/sync，要 sync.manage）。服务端立刻回答 202 和这个后台任务（带编号），实际在后台拉。
 * 发起后按编号盯着这个任务（GET /api/sync/jobs/{id}，每 3 秒问一次），结束时任务里就有结果摘要（成功、失败、没拉几个，
 * 因为账号不可用没拉的是哪个账号、为什么），照着它提示出来，再让结算期、流水、拉取状态都重新取。
 *
 * 后端的几种回答，界面上各是：
 * - 202：提示「已开始」，页头下面一行「正在后台重新拉取这一期」，按钮停用；
 * - 409 old_period_confirm（结束超过 60 天）：服务端的说明是写给人看的一段话（结束了几天、网易可能取不到、取不到的会怎样），
 *   原样放进确认框，确认后带 confirm_old 再发。前端不自己判断、不自己写这段说明，以服务端为准；
 * - 409 sync_running（这一期已经在拉）：说明一下，在「正在跑的任务」（GET /api/sync/jobs）里找到那个任务，接着盯着它；
 * - 400 period_not_started：按钮本来就停用（这一期还没开始），万一发出去了照原话提示；
 * - 503 shutting_down 等其余错误：照服务端的说明提示。
 * 网易账号不可用（没登录、会话失效）不是错误：任务照样结束，结果里写着哪个账号没拉、为什么。
 * 任务结束后服务重启过（结果只在内存里），按编号查不到（404）：只说拉取结束了，结果去拉取记录看。
 *
 * 打开页面时这一期已经在后台拉（别人点的、或者离开前点的）：正在跑的任务列表里有它，一样盯着、结束了一样刷新、提示。
 */

/** 一次拉取结束后的结果（留在页头下面，点「知道了」收起）。 */
export type PeriodSyncResult = { tone: SyncTone; description: string }

export type PeriodSync = {
  /** 有 sync.manage 才能拉。 */
  allowed: boolean
  /** 这一期还没开始：没有流水可拉，按钮停用。 */
  notStarted: boolean
  /** 发起（结束超过 60 天的，服务端会要求确认，那时打开确认框）。 */
  start: () => void
  /** 请求还在路上。 */
  pending: boolean
  /** 正在后台拉：盯着的任务（job），或者撞上「已经在拉」、还没找到那个任务（job 为 null）；没有时为 null。 */
  running: { job: SyncJob | null } | null
  /** 服务端要先确认的「很早以前的结算期」（409 old_period_confirm）：它给的说明，原样显示。 */
  confirmOld: { detail: string } | null
  /** 确认后带 confirm_old 发起。 */
  confirm: () => void
  cancelConfirm: () => void
  /** 刚结束的那一次的结果。 */
  result: PeriodSyncResult | null
  dismissResult: () => void
}

const isJobOf = (periodId: number) => (job: SyncJob) => job.scope === 'period' && job.period_id === periodId

function announce(title: string, result: PeriodSyncResult) {
  const options = { description: result.description }
  if (result.tone === 'ok') toast.success(title, options)
  else if (result.tone === 'bad') toast.error(title, options)
  else if (result.tone === 'warn') toast.warning(title, options)
  else toast.info(title, options)
}

/** 结束了、却按编号查不到结果（服务重启过，或者结束太久）时的说法。 */
const NO_RESULT: PeriodSyncResult = { tone: 'neutral', description: '拉取已经结束，但查不到这次的结果摘要（服务重启过）；结果见拉取记录。' }

export function usePeriodSync(period: Period, today: Day): PeriodSync {
  const can = useAccess()
  const client = useQueryClient()
  const allowed = can('runSync')
  const id = period.id
  const name = `${periodName(period)} 结算期`
  const notStarted = today < period.start_day
  /** 盯着的任务编号：发起时拿到的，或者在正在跑的任务里看到的这一期的那个（结束了也留着，结果从它取）。 */
  const [trackedId, setTrackedId] = useState<string | null>(null)
  /** 撞上「已经在拉」的时刻（毫秒）：之后问到的正在跑的任务里有它就盯着它，没有就是已经拉完了。 */
  const [lookingSince, setLookingSince] = useState<number | null>(null)
  const [confirmOld, setConfirmOld] = useState<{ detail: string } | null>(null)
  /** 点过「知道了」的那一次结果。 */
  const [dismissed, setDismissed] = useState<string | null>(null)
  /** 已经提示过、刷新过的那一次结果（同一次只做一次）。 */
  const announced = useRef<string | null>(null)

  // 正在跑的任务：打开页面时问一次（这一期是不是已经在拉）；撞上「已经在拉」以后接着问，直到问到一次新的列表
  const jobs = useQuery({
    ...syncJobsQuery(),
    enabled: allowed,
    refetchInterval: (query) => (lookingSince !== null && query.state.dataUpdatedAt <= lookingSince ? JOB_POLL_MS : false),
  })
  const listed = jobs.data?.find(isJobOf(id)) ?? null
  // 正在跑的任务里有这一期的、不是正在盯的：改盯它（打开页面时已经在拉，或者撞上「已经在拉」）
  if (listed && listed.id !== trackedId) {
    setTrackedId(listed.id)
    setLookingSince(null)
  }

  // 按编号盯着的那个任务：还在跑时每 3 秒问一次，结束（或者查不到）就不再问
  const job = useQuery({
    ...syncJobQuery(trackedId ?? ''),
    enabled: allowed && trackedId !== null,
    refetchInterval: (query) => (query.state.data?.status === 'finished' || query.state.status === 'error' ? false : JOB_POLL_MS),
  })
  const finished = trackedId !== null && (job.data?.status === 'finished' || job.isError)
  const idle = trackedId === null || finished
  // 撞上「已经在拉」以后问到的列表里没有它：那个任务在这之间已经结束了
  const lookupMissed = lookingSince !== null && idle && !listed && jobs.dataUpdatedAt > lookingSince

  let outcome: { key: string; result: PeriodSyncResult } | null = null
  if (finished && trackedId !== null) {
    const done = job.data?.status === 'finished' ? job.data.result : null
    outcome = { key: trackedId, result: done ? periodSyncOutcome(done) : NO_RESULT }
  } else if (lookupMissed) {
    outcome = { key: `looked-${lookingSince}`, result: NO_RESULT }
  }

  // 结束了：提示结果，刷新页面上的数字（结算期、流水、拉取状态、正在跑的任务）
  useEffect(() => {
    if (!outcome || announced.current === outcome.key) return
    announced.current = outcome.key
    announce(`${name}重新拉取结束`, outcome.result)
    void invalidateAfterSync(client)
    void client.invalidateQueries({ queryKey: syncKeys.jobs() })
  }, [outcome, name, client])

  const sync = useSyncPeriod(id, {
    onError: (error) => {
      if (isApiError(error) && error.code === 'old_period_confirm') {
        setConfirmOld({ detail: error.message })
        return
      }
      // 别的回答由下面的提示说清楚；确认框（如果开着）就不用留着了
      setConfirmOld(null)
      if (isApiError(error) && error.code === 'sync_running') {
        toast.info(`${name}已经在重新拉取了`, { description: `${error.message}。结束时会提示结果。` })
        setLookingSince(Date.now())
        void client.invalidateQueries({ queryKey: syncKeys.jobs() })
        return
      }
      toast.error(`没能重新拉取${name}`, { description: errorMessage(error, '请稍后再试') })
    },
  })

  const send = (confirmOldPeriod: boolean) => {
    sync.mutate(confirmOldPeriod ? { confirm_old: true } : {}, {
      onSuccess: (started) => {
        setConfirmOld(null)
        setLookingSince(null)
        client.setQueryData(syncKeys.job(started.id), started)
        setTrackedId(started.id)
        toast.success(`已开始重新拉取${name}`, {
          description: `${jobRangeText(started)}，在后台进行，可能要几分钟；退出这一页也不会中断，结束时会提示结果。`,
        })
      },
    })
  }

  const start = () => {
    if (!allowed || notStarted || sync.isPending) return
    send(false)
  }

  let running: PeriodSync['running'] = null
  if (!idle) running = { job: job.data ?? listed ?? null }
  else if (lookingSince !== null && !lookupMissed) running = { job: null }

  return {
    allowed,
    notStarted,
    start,
    pending: sync.isPending,
    running,
    confirmOld,
    confirm: () => send(true),
    cancelConfirm: () => {
      if (!sync.isPending) setConfirmOld(null)
    },
    result: outcome && outcome.key !== dismissed && !running ? outcome.result : null,
    dismissResult: () => setDismissed(outcome?.key ?? null),
  }
}
