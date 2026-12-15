import { cn } from 'cn'
import { useEffect, useState } from 'react'
import type * as React from 'react'

import { serverNowSeconds } from '@/api/endpoints/submissions'
import { errorMessage, isApiError } from '@/api/http'
import { useRefreshReview, useWorkReview } from '@/api/queries/works'
import { useAccess } from '@/app/access'
import { StateLine } from '@/components/app/empty-state'
import { Panel, PanelHeader } from '@/components/app/panel'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import type { UnixSeconds } from '@/types/common'
import type { WorkReview, WorkReviewRound } from '@/types/works'

import { FeedbackText } from './feedback-text'
import { fetchText, reviewTimeOf, roundTone, statusText } from './work-model'

/** 刷新太频繁（429 review_refresh_too_often）时还要等几秒；别的错误 null。 */
function refreshWait(error: unknown): number | null {
  return isApiError(error) && error.code === 'review_refresh_too_often' ? (error.retryAfter ?? 60) : null
}

/*
 * 作品的审核状态与审核意见（internal/reviews，提交 2b2a879）：平台按轮记下的审核结果（同一个提审时刻是同一轮）。最近一轮：状态，
 * 驳回的给审核意见原文（只当纯文字显示，保留换行，见 feedback-text.ts）和打包错误码，审核中的写「自 提审时刻」；之前各轮收在「之前 N 轮」里。意见原文只给有
 * works.operate 的人和组件的负责人，别人看到「有审核意见（无权查看原文）」。刷新（works.operate）读一次网易：每件每分钟最多 2 次，
 * 读的时候显示正在读；最近一次读的时刻和结果摆在旁边。
 * 两处：作品操作面板里一块（ReviewSection，网易状态与最近一次提审已在面板的头几项里）；组件页「发布」里电脑版、没有作品操作权限
 * 的人看到的单独一块（ReviewPanel，另摆网易状态与最近一次提审）。
 */

/** 一轮的结果那一行：状态、审核动作的时刻（审核中写自提审时刻起）、打包错误码；推断出来的一轮标「推断」。 */
function RoundLine({ round, now, lead }: { round: WorkReviewRound; now: UnixSeconds; lead?: React.ReactNode }) {
  const reviewing = round.status === 'reviewing' || round.status === 'preparing'
  const applied = reviewTimeOf(round.apply_review_time)
  return (
    <span className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1 text-sm">
      {lead}
      <StatusTag tone={roundTone(round.status)}>{statusText(round.status, round.status_label)}</StatusTag>
      {round.inferred && (
        <span title={INFERRED_TIP}>
          <Badge>推断</Badge>
        </span>
      )}
      {reviewing
        ? applied !== null && (
            <span className="text-ink2 tabular-nums">
              自 <Stamp at={applied} now={now} />
            </span>
          )
        : round.op_at !== null && <Stamp at={round.op_at} now={now} className="text-ink2" />}
      {round.pack_error_code !== null && <span className="text-ink2 tabular-nums">{`打包错误码 ${round.pack_error_code}`}</span>}
    </span>
  )
}

/** 推断出来的一轮（apply_review_time 是那条反馈的时刻）悬浮的说明。 */
const INFERRED_TIP = '这一轮的提审时刻是推断的'

/** 审核意见：原文（纯文字，保留换行）；无权看的只说有。 */
function Feedback({ round, className = 'text-ink' }: { round: WorkReviewRound; className?: string }) {
  if (round.feedback !== null) return <FeedbackText text={round.feedback} className={className} />
  if (round.feedback_hidden) return <p className="text-sm text-ink3">有审核意见（无权查看原文）</p>
  return null
}

/** 之前各轮：提审时刻、结果、意见。 */
function Previous({ list, now }: { list: readonly WorkReviewRound[]; now: UnixSeconds }) {
  if (list.length === 0) return null
  return (
    <details className="motion-details group">
      <summary className="cursor-pointer text-xs text-ink3 select-none">{`之前 ${list.length} 轮`}</summary>
      <ol className="mt-1.5 flex flex-col">
        {list.map((r) => {
          const applied = reviewTimeOf(r.apply_review_time)
          return (
            <li key={`${r.apply_review_time}-${r.first_seen_at}`} className="flex flex-col gap-1 border-t border-line py-1.5">
              <RoundLine round={r} now={now} lead={
                  <span className="text-xs text-ink3 tabular-nums">
                    提审 {applied === null ? '—' : <Stamp at={applied} now={now} />}
                  </span>
                } />
              <Feedback round={r} className="text-ink2" />
            </li>
          )
        })}
      </ol>
    </details>
  )
}

/** 刷新：读网易的时候显示正在读；429 照 Retry-After 倒数、到点之前按钮灰着。 */
function useRefresh(listingId: number) {
  const [error, setError] = useState<React.ReactNode>(null)
  const [until, setUntil] = useState(0)
  const [now, setNow] = useState(serverNowSeconds)
  const waiting = until > now
  useEffect(() => {
    if (!waiting) return
    const timer = window.setInterval(() => setNow(serverNowSeconds()), 1000)
    return () => window.clearInterval(timer)
  }, [waiting])
  const refresh = useRefreshReview(listingId, {
    onError: (e) => {
      const wait = refreshWait(e)
      if (wait !== null) {
        setNow(serverNowSeconds())
        setUntil(serverNowSeconds() + wait)
      }
      setError(errorMessage(e, '刷新失败'))
    },
  })
  return {
    pending: refresh.isPending,
    left: waiting ? until - now : 0,
    error,
    run: () => {
      setError(null)
      refresh.mutate()
    },
  }
}

/** 最近一次读网易的时刻与结果、刷新的按钮（有 works.operate 才有）。 */
function FetchLine({ review, now, refresh }: { review: WorkReview; now: UnixSeconds; refresh: ReturnType<typeof useRefresh> | null }) {
  const f = fetchText(review.fetch_outcome)
  return (
    <span className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-ink3">
      {refresh?.pending ? (
        <span>正在读网易：作品列表、审核反馈…</span>
      ) : (
        <span className="tabular-nums">
          {review.fetched_at === null ? (
            '没读过'
          ) : (
            <>
              读于 <Stamp at={review.fetched_at} now={now} />
            </>
          )}
          {f && <span className={cn(review.fetch_outcome === 'failed' && 'text-bad')}>{` · ${f}`}</span>}
        </span>
      )}
      {refresh && (
        <Button size="sm" loading={refresh.pending} disabled={refresh.left > 0} title={refresh.left > 0 ? `${refresh.left} 秒后能再刷新` : undefined} onClick={refresh.run}>
          刷新
        </Button>
      )}
    </span>
  )
}

/** 最近一轮；没有时按读网易的结果说（从未提审 / 还没读到过）。 */
function Latest({ review, now }: { review: WorkReview; now: UnixSeconds }) {
  const r = review.latest
  if (!r) return <span className="text-sm text-ink3">{review.fetch_outcome === 'none' ? '从未提审' : '还没读到审核结果'}</span>
  return <RoundLine round={r} now={now} />
}

/** 作品操作面板里的一块：最近一轮、意见、之前各轮、读网易的时刻与刷新。 */
export function ReviewSection({ listingId }: { listingId: number }) {
  const can = useAccess()
  const query = useWorkReview(listingId)
  const refresh = useRefresh(listingId)
  const now = serverNowSeconds()
  if (query.isError && isApiError(query.error) && query.error.status === 403) return null
  const review = query.data
  return (
    <section aria-label="审核" className="flex flex-col gap-1.5 rounded-md border border-line px-3 py-2">
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5">
        <span className="flex min-w-0 flex-wrap items-baseline gap-x-2.5 gap-y-1">
          <span className="text-xs text-ink3">审核</span>
          {review ? <Latest review={review} now={now} /> : query.isError ? <span className="text-sm text-bad">{errorMessage(query.error, '读取失败')}</span> : <span className="text-sm text-ink3">正在读取…</span>}
        </span>
        {review && <FetchLine review={review} now={now} refresh={can('operateWorks') ? refresh : null} />}
      </div>
      {review?.latest && <Feedback round={review.latest} className="rounded-md bg-bg px-2.5 py-1.5 text-ink" />}
      {refresh.error && (
        <p role="alert" className="text-xs text-bad">
          {refresh.error}
        </p>
      )}
      {review && <Previous list={review.previous} now={now} />}
    </section>
  )
}

/** 单独一块（组件页「发布」里电脑版、没有作品操作权限的人看到的）：另摆网易状态与最近一次提审。 */
export function ReviewPanel({ listingId, title }: { listingId: number; title: React.ReactNode }) {
  const can = useAccess()
  const operate = can('operateWorks')
  const query = useWorkReview(listingId)
  const refresh = useRefresh(listingId)
  const now = serverNowSeconds()
  const review = query.data
  let body: React.ReactNode
  if (query.isPending) body = <StateLine kind="loading">正在读取审核…</StateLine>
  else if (query.isError && isApiError(query.error) && query.error.status === 403) body = <StateLine>无权查看审核</StateLine>
  else if (query.isError || !review) {
    body = (
      <StateLine
        kind="error"
        action={
          <Button size="sm" onClick={() => void query.refetch()} loading={query.isFetching}>
            重试
          </Button>
        }
      >
        {errorMessage(query.error, '读取失败')}
      </StateLine>
    )
  } else {
    const applied = reviewTimeOf(review.apply_review_time)
    body = (
      <div className="flex flex-col gap-2 px-(--panel-x) py-3">
        <dl className="flex flex-wrap gap-x-6 gap-y-1 text-sm">
          <div className="flex items-baseline gap-2">
            <dt className="text-ink3">网易</dt>
            <dd className="text-ink">{statusText(review.status, review.status_label)}</dd>
          </div>
          <div className="flex items-baseline gap-2">
            <dt className="text-ink3">最近一次提审</dt>
            <dd className="text-ink tabular-nums">{applied === null ? '—' : <Stamp at={applied} now={now} />}</dd>
          </div>
        </dl>
        <Latest review={review} now={now} />
        {review.latest && <Feedback round={review.latest} className="rounded-md bg-bg px-2.5 py-1.5 text-ink" />}
        {refresh.error && (
          <p role="alert" className="text-xs text-bad">
            {refresh.error}
          </p>
        )}
        <Previous list={review.previous} now={now} />
      </div>
    )
  }
  return (
    <Panel>
      <PanelHeader title={title} actions={review && <FetchLine review={review} now={now} refresh={operate ? refresh : null} />} />
      {body}
    </Panel>
  )
}
