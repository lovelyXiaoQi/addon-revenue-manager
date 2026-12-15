import { useQuery, useQueryClient } from '@tanstack/react-query'
import { ChevronDown, LoaderCircle } from 'lucide-react'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage, isApiError } from '@/api/http'
import { RUNS_PAGE, syncKeys, syncRunsQuery, syncSettingsQuery, useStartSyncRun } from '@/api/queries/sync'
import { IconSync } from '@/components/app/icons'
import { Panel, PanelHeader } from '@/components/app/panel'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import type { SyncJob, SyncRunInput } from '@/types/sync'

import {
  JOB_POLL_MS,
  elapsedText,
  jobProgressText,
  jobRangeText,
  jobScopeText,
  jobSummary,
  runsOfJob,
  summarizeRuns,
  type Names,
} from './sync-model'
import type { FinishedJob } from './sync-watcher'

const RESULT_TAG = { ok: '完成', neutral: '结束', warn: '部分成功', bad: '失败' } as const

/** 正在跑的、刚结束的拉取。没有时整块不显示。 */
export function JobsPanel({
  jobs,
  finished,
  names,
  onDismiss,
}: {
  jobs: readonly SyncJob[]
  finished: readonly FinishedJob[]
  names: Names
  onDismiss: (key: string) => void
}) {
  // 进度看这个任务已经写下的拉取记录（记录上带着任务编号）
  const runs = useQuery({ ...syncRunsQuery(RUNS_PAGE), refetchInterval: jobs.length > 0 ? JOB_POLL_MS : false })
  const now = liveNowSeconds()
  if (jobs.length === 0 && finished.length === 0) return null
  return (
    <Panel>
      <PanelHeader
        title={jobs.length > 0 ? '正在拉取' : '刚结束的拉取'}
        description={jobs.length > 0 ? `${jobs.length} 个` : undefined}
      />
      <ul className="flex flex-col">
        {jobs.map((job) => {
          const range = jobRangeText(job)
          const progress = jobProgressText(job, summarizeRuns(runsOfJob(job, runs.data ?? [])))
          return (
            <li key={job.id} className="flex flex-col gap-1 border-b border-line px-(--panel-x) py-2 last:border-b-0">
              <span className="flex flex-wrap items-center gap-x-2 gap-y-1">
                <LoaderCircle aria-hidden className="size-4 animate-spin text-ink3" />
                <span className="font-medium text-ink">{jobScopeText(job, names)}</span>
                {range && <span className="text-sm text-ink2 tabular-nums">{range}</span>}
              </span>
              <span className="text-xs text-ink3 tabular-nums">
                <Stamp at={job.started_at} now={now} /> · {elapsedText(job.started_at, now)} · {job.requested_by_name}
              </span>
              <output className="text-sm text-ink2">{progress}</output>
            </li>
          )
        })}
        {finished.map((f) => {
          const range = jobRangeText(f.job)
          const summary = jobSummary(f.job)
          return (
            // 轮询发现结束了才出现：出现时整行底色闪一次。只在 motion-safe 下挂：减少动态效果时 base.css 只把动画压到 0.01ms，
            // 还会露出一帧起始的底色
            <li key={f.key} className="motion-safe:motion-highlight flex flex-col items-start gap-1 border-b border-line px-(--panel-x) py-2 last:border-b-0">
              <span className="flex w-full flex-wrap items-center gap-2">
                <StatusTag tone={f.tone}>{RESULT_TAG[f.tone]}</StatusTag>
                <span className="font-medium text-ink">{f.scope}</span>
                {range && <span className="text-sm text-ink2 tabular-nums">{range}</span>}
                {summary.counts.map((c) => (
                  <Badge key={c.text} tone={c.tone} className="tabular-nums">
                    {c.text}
                  </Badge>
                ))}
                <button type="button" onClick={() => onDismiss(f.key)} className="text-link ml-auto text-sm">
                  关闭
                </button>
              </span>
              {summary.lines.map((line) => (
                <span key={line} className="text-xs break-words text-ink2">
                  {line}
                </span>
              ))}
            </li>
          )
        })}
      </ul>
    </Panel>
  )
}

export type AccountOption = { id: number; label: string; active: boolean }

/** 顶栏的「立即拉取」：全部组件，或者只拉某个网易账号下的。发起后服务端立刻回答，实际在后台跑。 */
export function SyncNowMenu({
  accounts,
  jobs,
  names,
}: {
  accounts: readonly AccountOption[]
  jobs: readonly SyncJob[]
  names: Names
}) {
  const client = useQueryClient()
  const settings = useQuery(syncSettingsQuery())
  const start = useStartSyncRun({
    onError: (error) => {
      if (isApiError(error) && error.code === 'sync_running') {
        toast.error('这个范围正在拉取', { description: error.message })
        void client.invalidateQueries({ queryKey: syncKeys.jobs() })
        return
      }
      toast.error('发起拉取失败', { description: errorMessage(error, '') || undefined })
    },
  })
  // 已经在跑的范围不能再点（服务端也会回答 409）
  const running = (scope: 'all' | 'account', id: number | null) =>
    jobs.some((j) => j.scope === scope && (scope === 'all' || j.account_id === id))

  // 服务端立刻回答、在后台跑，进度在页面上的「正在拉取」里看，所以按钮不显示「加载中」，只在请求路上不让再点
  const go = (input: SyncRunInput) =>
    start.mutate(input, {
      onSuccess: (job) =>
        toast.success(`已开始拉取：${jobScopeText(job, names)}`, { description: jobRangeText(job) || undefined }),
    })

  const days = settings.data?.backfill_days
  return (
    <DropdownMenu>
      <DropdownMenuTrigger render={<Button variant="primary" aria-busy={start.isPending || undefined} />}>
        <IconSync />
        立即拉取
        <ChevronDown aria-hidden />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="max-w-[18rem]">
        <DropdownMenuGroup>
          {days && <DropdownMenuLabel className="tabular-nums">最近 {days} 天</DropdownMenuLabel>}
          <DropdownMenuItem disabled={start.isPending || running('all', null)} onClick={() => go({})}>
            全部组件{running('all', null) && '（正在拉取）'}
          </DropdownMenuItem>
        </DropdownMenuGroup>
        {accounts.length > 0 && (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuGroup>
              <DropdownMenuLabel>网易账号</DropdownMenuLabel>
              {accounts.map((a) => (
                <DropdownMenuItem
                  key={a.id}
                  disabled={start.isPending || !a.active || running('account', a.id)}
                  onClick={() => go({ account_id: a.id })}
                >
                  {a.label}
                  {!a.active ? '（已停用）' : running('account', a.id) ? '（正在拉取）' : ''}
                </DropdownMenuItem>
              ))}
            </DropdownMenuGroup>
          </>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
