import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'
import { toast } from 'sonner'

import { invalidateAfterSync, syncJobQuery, syncJobsQuery } from '@/api/queries/sync'
import type { SyncJob } from '@/types/sync'

import { JOB_POLL_MS, finishedJobs, jobOutcome, jobScopeText, shouldPoll, type Names, type Tone } from './sync-model'

/** 一个结束了的任务和它的结果（留在页面上，直到点「知道了」）。job 是按编号查到的结束时的样子（查不到时是开始时的样子）。 */
export type FinishedJob = { key: string; job: SyncJob; scope: string; tone: Tone; description: string }

const EMPTY: readonly SyncJob[] = []
/** 页面上最多留几条刚结束的结果。 */
const KEEP_FINISHED = 5

function announce(result: FinishedJob) {
  const title = `拉取结束：${result.scope}`
  const options = { description: result.description }
  if (result.tone === 'ok') toast.success(title, options)
  else if (result.tone === 'bad') toast.error(title, options)
  else if (result.tone === 'warn') toast.warning(title, options)
  else toast.info(title, options)
}

/**
 * 按编号盯着一个后台拉取任务（GET /api/sync/jobs/{id}）：还在跑时每 JOB_POLL_MS 问一次，结束了（status 为 finished，
 * 带结果摘要）或者查不到（404：服务重启过，结束了的只在内存里留一阵）就不再问。id 为 null 时不问。
 */
export function useTrackedJob(id: string | null, enabled = true) {
  return useQuery({
    ...syncJobQuery(id ?? ''),
    enabled: enabled && id !== null,
    refetchInterval: (query) => (query.state.data?.status === 'finished' || query.state.status === 'error' ? false : JOB_POLL_MS),
  })
}

/**
 * 盯着后台的拉取任务：有任务在跑时每 JOB_POLL_MS 问一次正在跑的列表（拉取记录、拉取状态由各自的面板按 running 一起刷新），
 * 没有就不问（打开页面、切回这个标签页时照常问一次，所以离开再回来还看得到正在跑的）。
 * 上一次还在、这一次不在的任务算结束：按编号取它的结果摘要（GET /api/sync/jobs/{id}）提示出来，再让拉取状态、流水、组件、
 * 结算期、待处理事项、网易账号都重新取。服务重启过、结果查不到时只说结束了，结果去拉取记录看。
 */
export function useJobWatcher(names: Names) {
  const client = useQueryClient()
  const jobs = useQuery({
    ...syncJobsQuery(),
    refetchInterval: (query) => (shouldPoll(query.state.data) ? JOB_POLL_MS : false),
  })
  const [finished, setFinished] = useState<FinishedJob[]>([])
  const previous = useRef<readonly SyncJob[] | null>(null)
  const namesRef = useRef(names)
  useEffect(() => {
    namesRef.current = names
  })

  const current = jobs.data
  useEffect(() => {
    if (!current) return
    const before = previous.current
    previous.current = current
    if (!before) return
    const done = finishedJobs(before, current)
    if (done.length === 0) return
    void (async () => {
      const finals = await Promise.all(
        done.map(async (job) => {
          try {
            return await client.fetchQuery({ ...syncJobQuery(job.id), staleTime: 0 })
          } catch {
            // 查不到（服务重启过）、请求失败：照样提示结束，结果按「查不到」说
            return null
          }
        }),
      )
      void invalidateAfterSync(client)
      const results = done.map((job, i): FinishedJob => {
        const final = finals[i] ?? null
        const scope = jobScopeText(job, namesRef.current)
        return { key: job.id, job: final ?? job, scope, ...jobOutcome(final) }
      })
      for (const r of results) announce(r)
      setFinished((list) => [...results, ...list.filter((f) => !results.some((r) => r.key === f.key))].slice(0, KEEP_FINISHED))
    })()
  }, [current, client])

  return {
    jobs: current ?? EMPTY,
    running: shouldPoll(current),
    finished,
    dismiss: (key: string) => setFinished((list) => list.filter((f) => f.key !== key)),
  }
}
