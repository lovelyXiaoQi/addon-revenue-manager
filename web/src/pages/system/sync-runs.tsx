import { useSuspenseQuery } from '@tanstack/react-query'
import { Suspense, useState, useTransition } from 'react'
import { useSearchParams } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { RUNS_MAX, RUNS_PAGE, syncRunsQuery } from '@/api/queries/sync'
import { StateLine } from '@/components/app/empty-state'
import { MobileList } from '@/components/app/mobile-list'
import { Panel, PanelFooter, PanelHeader } from '@/components/app/panel'
import { parseSort, sameSort } from '@/components/app/sort'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { useHighlightOnChange } from '@/components/motion/highlight'
import { Skeleton } from '@/components/ui/skeleton'
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableHeader,
  TableRow,
  TableRowHeader,
} from '@/components/ui/table'
import { DELETED_ACCOUNT } from '@/lib/deleted'
import { PLACEHOLDER } from '@/lib/format'
import type { UnixSeconds } from '@/types/common'
import type { SyncRun } from '@/types/sync'

import { ABORTED_MESSAGE, JOB_POLL_MS, RUN_COLUMNS, runDuration, runKindLabel, runOutcome, runRequester, runSortValue } from './sync-model'

type RunsContext = {
  accountLabel: (id: number) => string
  meId: number
}

/** 窄屏上收起的列。 */
const WIDE = 'hidden sm:table-cell'

function RunError({ run }: { run: SyncRun }) {
  if (!run.error) return <span className="text-ink3">{PLACEHOLDER}</span>
  if (run.error.startsWith(ABORTED_MESSAGE)) {
    return <span className="text-ink2">{run.error === ABORTED_MESSAGE ? '服务退出时被打断' : '服务重启时未完成'}</span>
  }
  return <span className="text-bad">{run.error}</span>
}

/** 一条拉取记录。轮询带来的结果变化（进行中 → 成功、失败）整行底色闪一次。 */
function RunRow({ run, ctx, now }: { run: SyncRun; ctx: RunsContext; now: UnixSeconds }) {
  const outcome = runOutcome(run)
  const requester = runRequester(run, ctx.meId)
  const ref = useHighlightOnChange<HTMLTableRowElement>(outcome.label)
  return (
    <TableRow ref={ref}>
      <TableRowHeader className="font-normal tabular-nums">
        <Stamp at={run.started_at} now={now} />
      </TableRowHeader>
      <TableCell className={`text-ink2 tabular-nums ${WIDE}`}>{runDuration(run, now)}</TableCell>
      <TableCell>{runKindLabel(run.kind)}</TableCell>
      <TableCell className="text-ink2">{run.account_id === null ? '全部' : ctx.accountLabel(run.account_id)}</TableCell>
      <TableCell className={`${requester === DELETED_ACCOUNT ? 'text-ink3' : 'text-ink2'} ${WIDE}`}>{requester}</TableCell>
      <TableCell>
        <StatusTag tone={outcome.tone}>{outcome.label}</StatusTag>
      </TableCell>
      <TableCell className="max-w-[24rem] min-w-[10rem] py-1.5 whitespace-normal break-words">
        <RunError run={run} />
      </TableCell>
    </TableRow>
  )
}

function RunsTable({ runs: list, ctx, now }: { runs: readonly SyncRun[]; ctx: RunsContext; now: UnixSeconds }) {
  const sort = useTableSort('runs_sort', RUN_COLUMNS, { key: 'started', dir: 'desc' })
  const runs = sort.apply(list, (run, key) => runSortValue(run, key, { label: ctx.accountLabel, meId: ctx.meId, now }), (run) => run.id)
  const labels = { started: '开始', duration: '用时', kind: '种类', account: '网易账号', requester: '发起人', outcome: '结果', error: '错误' }
  return (
    <>
      <div className="max-sm:hidden">
        <SortBar by={sort} labels={labels} />
        <Table density="compact" stickyHeader={runs.length > 20} stickyFirst>
          <TableCaption>拉取记录</TableCaption>
          <TableHeader>
            <TableRow>
              <SortHead by={sort} col="started">
                开始
              </SortHead>
              <SortHead by={sort} col="duration" className={WIDE}>
                用时
              </SortHead>
              <SortHead by={sort} col="kind">
                种类
              </SortHead>
              <SortHead by={sort} col="account">
                网易账号
              </SortHead>
              <SortHead by={sort} col="requester" className={WIDE}>
                发起人
              </SortHead>
              <SortHead by={sort} col="outcome">
                结果
              </SortHead>
              <SortHead by={sort} col="error">
                错误
              </SortHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {runs.map((run) => (
              <RunRow key={run.id} run={run} ctx={ctx} now={now} />
            ))}
          </TableBody>
        </Table>
      </div>
      <SortBar mode="always" by={sort} labels={labels} className="sm:hidden" />
      <MobileList
        label="拉取记录"
        items={runs.map((run) => {
          const outcome = runOutcome(run)
          return {
            key: run.id,
            title: (
              <span className="font-normal">
                {`${runKindLabel(run.kind)} · ${run.account_id === null ? '全部' : ctx.accountLabel(run.account_id)}`}
              </span>
            ),
            value: <StatusTag tone={outcome.tone}>{outcome.label}</StatusTag>,
            meta: (
              <>
                <Stamp at={run.started_at} now={now} />
                <span className="tabular-nums">{runDuration(run, now)}</span>
                <span>{runRequester(run, ctx.meId)}</span>
                {run.error && <RunError run={run} />}
              </>
            ),
            changed: outcome.label,
          }
        })}
      />
    </>
  )
}

function RunsBody({ running, ctx }: { running: boolean; ctx: RunsContext }) {
  const [limit, setLimit] = useState(RUNS_PAGE)
  const [loadingMore, startTransition] = useTransition()
  // 按开始时间以外的列排时，取接口给得到的全部（最近 RUNS_MAX 条）再排
  const [params] = useSearchParams()
  const custom = parseSort(params.get('runs_sort'), RUN_COLUMNS)
  const sorted = custom !== null && !sameSort(custom, { key: 'started', dir: 'desc' })
  const shownLimit = sorted ? RUNS_MAX : limit
  const { data: runs } = useSuspenseQuery({ ...syncRunsQuery(shownLimit), refetchInterval: running ? JOB_POLL_MS : false })
  const now = liveNowSeconds()

  if (runs.length === 0) return <StateLine>没有拉取记录</StateLine>
  return (
    <>
      <RunsTable runs={runs} ctx={ctx} now={now} />
      {runs.length >= shownLimit && shownLimit < RUNS_MAX && (
        <PanelFooter>
          <button
            type="button"
            disabled={loadingMore}
            onClick={() => startTransition(() => setLimit(RUNS_MAX))}
            className="text-link text-sm disabled:opacity-50"
          >
            {loadingMore ? '正在加载…' : `显示最近 ${RUNS_MAX} 条`}
          </button>
        </PanelFooter>
      )}
    </>
  )
}

function RunsSkeleton() {
  return (
    <div aria-busy="true" className="flex flex-col">
      <span className="sr-only">正在加载拉取记录</span>
      {[0, 1, 2, 3, 4, 5].map((i) => (
        <div key={i} aria-hidden className="flex items-center gap-4 border-b border-line px-4 py-3 last:border-b-0">
          <Skeleton className="h-4 w-20" />
          <Skeleton className="h-4 w-16" />
          <Skeleton className="h-4 w-14" />
          <Skeleton className="h-[22px] w-20 rounded-sm" />
        </div>
      ))}
    </div>
  )
}

/** 最近的拉取记录（定时、回补、手动、刷新作品列表），新的在前。有任务在跑时跟着刷新。 */
export function RunsPanel({ running, ctx, className }: { running: boolean; ctx: RunsContext; className?: string }) {
  return (
    <Panel className={className}>
      <PanelHeader title="拉取记录" />
      <Suspense fallback={<RunsSkeleton />}>
        <RunsBody running={running} ctx={ctx} />
      </Suspense>
    </Panel>
  )
}

export type { RunsContext }
