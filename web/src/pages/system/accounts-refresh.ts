import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'
import { toast } from 'sonner'

import { errorMessage, isApiError } from '@/api/http'
import { invalidateAfterSync, syncJobsQuery, syncKeys, useRefreshListings } from '@/api/queries/sync'
import type { NeteaseAccount } from '@/types/system'
import type { SyncJob } from '@/types/sync'

import { NO_JOB_RESULT, listingsCountsOf, listingsNoteOf, type ListingsNote } from './sync-model'
import { useTrackedJob } from './sync-watcher'

/*
 * 网易账号卡片上的「刷新作品列表」（POST /api/sync/accounts/{id}/listings，要 sync.manage）。后端的回答按状态码分：
 *
 * - 做完了（200）：卡片上留一条结果（新发现几个组件、几件消失、几件没对上关联），直到点「知道了」。
 * - 这个账号手上有别的拉取、等了 90 秒还没轮到（202，回答的是任务本身）：卡片上写「正在后台刷新」，按任务编号盯着它
 *   （GET /api/sync/jobs/{id}，每 3 秒问一次），结束了就照结果摘要写结果、刷新组件和拉取状态。
 * - 网易给的列表不完整（502 netease_list_incomplete）：拿到的已经更新，没拿到的这次不标消失，写成「只更新了一部分」。
 * - 同一个账号已经在刷新（409 sync_running，别人点的、或者刚才点的）：在正在跑的任务里找到它，一样盯着；找不到就是刚做完了。
 * - 网易账号不可用（409 netease_unavailable，或者后台任务的结果里 unavailable 有这个账号）：写成「账号不可用，没拉」和原因，
 *   和一批拉取时的口径一样，不当成出错；
 * - 其余错误（服务正在退出、太频繁……）：原因原样写在卡片上。
 * 任务结束了、按编号却查不到（服务重启过）：说结束了、结果去拉取记录看，不会卡在「正在刷新」。
 * 打开页面时这个账号已经在后台刷新（别人点的、离开前点的）：正在跑的任务里有它，一样盯着。
 */

/** 卡片上的那条结果。background 是还在后台做（job 是盯着的任务，还没问到时为 null）；ended 是撞上「已经在刷新」、再去问时已经做完了。 */
export type RefreshNoteState = ListingsNote | { kind: 'background'; job: SyncJob | null } | { kind: 'ended' }

const isListingsJobOf = (accountId: number) => (job: SyncJob) => job.scope === 'listings' && job.account_id === accountId

function announce(label: string, note: RefreshNoteState) {
  const name = `「${label}」的作品列表`
  switch (note.kind) {
    case 'done':
      toast.success(`${name}已刷新`, { description: listingsCountsOf(note.counts).map((c) => c.text).join(' · ') })
      return
    case 'partial':
      toast.warning(`${name}只更新了一部分`, { description: note.message })
      return
    case 'unavailable':
      toast.warning(`${note.account} 不可用，作品列表未拉`, { description: note.reason })
      return
    case 'failed':
      toast.error(`${name}没有刷新`, { description: note.message })
      return
    case 'unknown':
      toast.info(`${name}刷新已结束`, { description: NO_JOB_RESULT })
      return
    default:
  }
}

export type ListingsRefreshControl = {
  run: () => void
  /** 请求还在路上（最多 90 秒）。 */
  pending: boolean
  /** 正在后台刷新（这时不能再点）。 */
  background: boolean
  note: RefreshNoteState | null
  dismiss: () => void
}

/** 刷新一个账号的作品列表，以及之后按编号盯着后台任务。没有 sync.manage 时什么都不问。 */
export function useListingsRefresh(account: Pick<NeteaseAccount, 'id' | 'label'>, allowed: boolean): ListingsRefreshControl {
  const client = useQueryClient()
  /** 直接拿到的结果（200、502、出错）；按任务编号盯着的结果不放这里，从任务算。 */
  const [local, setLocal] = useState<RefreshNoteState | null>(null)
  /** 盯着的任务编号（结束了也留着，结果从它取，直到点「知道了」）。 */
  const [trackedId, setTrackedId] = useState<string | null>(null)
  /** 点过「知道了」（或者又点了一次刷新）的任务：正在跑的列表还没刷新时别又盯回去。 */
  const [dismissedId, setDismissedId] = useState<string | null>(null)
  /** 已经提示过、刷新过的那个任务。 */
  const settled = useRef<string | null>(null)

  const mutation = useRefreshListings({
    onError: (error) => {
      if (isApiError(error) && error.code === 'netease_list_incomplete') {
        const next: RefreshNoteState = { kind: 'partial', message: error.message, counts: null }
        setLocal(next)
        announce(account.label, next)
        return
      }
      if (isApiError(error) && error.code === 'sync_running') {
        // 已经在刷新：去正在跑的任务里找到它盯着；找不到就是刚做完了
        void client
          .fetchQuery({ ...syncJobsQuery(), staleTime: 0 })
          .then((list) => {
            const running = list.find(isListingsJobOf(account.id))
            if (running) {
              setTrackedId(running.id)
              return
            }
            setLocal({ kind: 'ended' })
            void invalidateAfterSync(client)
          })
          .catch(() => setLocal({ kind: 'failed', message: error.message }))
        return
      }
      // 网易账号不可用（没登录、会话失效）：和一批拉取一样说成「账号不可用，没拉」，不当成出错
      if (isApiError(error) && error.code === 'netease_unavailable') {
        const next: RefreshNoteState = { kind: 'unavailable', account: account.label, reason: error.message }
        setLocal(next)
        announce(account.label, next)
        return
      }
      setLocal({ kind: 'failed', message: errorMessage(error) })
    },
  })

  // 打开页面时问一次正在跑的任务：这个账号已经在后台刷新的话一样盯着（自己的请求还在路上时不算，那是自己这一次）
  const jobs = useQuery({ ...syncJobsQuery(), enabled: allowed })
  const listed = jobs.data?.find(isListingsJobOf(account.id)) ?? null
  if (!mutation.isPending && listed && listed.id !== trackedId && listed.id !== dismissedId) {
    setTrackedId(listed.id)
    setLocal(null)
  }

  const job = useTrackedJob(trackedId, allowed)
  const finished = trackedId !== null && (job.data?.status === 'finished' || job.isError)
  const result = job.data?.status === 'finished' ? job.data.result : null

  let note: RefreshNoteState | null = local
  if (trackedId !== null) note = finished ? listingsNoteOf(result) : { kind: 'background', job: job.data ?? listed }

  // 后台任务结束了：组件、拉取状态、网易账号重新取，再提示一次结果（同一个任务只做一次）
  const settleKey = finished ? trackedId : null
  useEffect(() => {
    if (!settleKey || settled.current === settleKey) return
    settled.current = settleKey
    void client.invalidateQueries({ queryKey: syncKeys.jobs() })
    void invalidateAfterSync(client)
    announce(account.label, listingsNoteOf(result))
  }, [settleKey, result, client, account.label])

  const forget = () => {
    if (trackedId !== null) setDismissedId(trackedId)
    setTrackedId(null)
    setLocal(null)
  }

  const run = () => {
    forget()
    mutation.mutate(account.id, {
      onSuccess: (outcome) => {
        if (outcome.kind === 'done') {
          const next: RefreshNoteState = { kind: 'done', counts: outcome.result }
          setLocal(next)
          announce(account.label, next)
          return
        }
        // 转到后台：拿到的就是任务本身，按它的编号盯着
        client.setQueryData(syncKeys.job(outcome.job.id), outcome.job)
        setTrackedId(outcome.job.id)
      },
    })
  }

  return { run, pending: mutation.isPending, background: note?.kind === 'background', note, dismiss: forget }
}
