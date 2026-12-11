import { cn } from 'cn'
import { useEffect, useState } from 'react'

import { serverNowSeconds } from '@/api/endpoints/submissions'
import { errorMessage, isApiError } from '@/api/http'
import { useRefreshBase } from '@/api/queries/submissions'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { Button } from '@/components/ui/button'
import type { SubmissionDetail, SubmissionNeteaseBase } from '@/types/submissions'

import { baseImageSet, formDiffs, refreshWait, truncatedText } from './form-model'

/*
 * 更新类的提交在网易上的现状：读的状态和「重新读取」。
 * - pending：「正在读取网易上的现状」（详情的查询在这时隔几秒重取，读完就停；不会自己去要求重读）；
 * - failed：原因和「重新读取」；
 * - ready：读到的时刻，旁边不显眼的「重新读取」。
 * 重读只由人点：按提交（base.refresh_after）、按人（429 refresh_too_soon 的 retry_after）都限频，没到时间置灰、写还要等几秒。
 */

/** 每秒走一下的「现在」（和服务端的时刻比）；active 为假时不走。 */
function useServerNow(active: boolean): number {
  const [now, setNow] = useState(serverNowSeconds)
  useEffect(() => {
    if (!active) return
    const timer = window.setInterval(() => setNow(serverNowSeconds()), 1000)
    return () => window.clearInterval(timer)
  }, [active])
  return now
}

/** 「重新读取」：can.refresh_base 时给；限频没到时间置灰、写还要等几秒；出错写在旁边。 */
export function RefreshBaseButton({ detail, base, subtle = false }: { detail: SubmissionDetail; base: SubmissionNeteaseBase; subtle?: boolean }) {
  const [problem, setProblem] = useState<string | null>(null)
  const [blockedUntil, setBlockedUntil] = useState(0)
  const refresh = useRefreshBase(detail.id, {
    onError: (error) => {
      if (isApiError(error) && error.code === 'refresh_too_soon') {
        setBlockedUntil(serverNowSeconds() + Math.max(1, error.retryAfter ?? 30))
        setProblem(null)
      } else setProblem(errorMessage(error, '重新读取没成功'))
    },
  })
  const limitUntil = Math.max(base.refresh_after, blockedUntil)
  const now = useServerNow(limitUntil > serverNowSeconds())
  const wait = refreshWait({ refresh_after: limitUntil }, now)
  if (!detail.can.refresh_base || base.status === 'pending') return null
  return (
    <span className="flex flex-wrap items-center gap-2">
      <Button
        size="xs"
        variant={subtle ? 'ghost' : 'default'}
        loading={refresh.isPending}
        disabled={wait > 0}
        onClick={() => {
          setProblem(null)
          refresh.mutate()
        }}
      >
        重新读取
      </Button>
      {wait > 0 && <span className="text-xs text-ink3 tabular-nums">{`${wait} 秒后可重读`}</span>}
      {problem && (
        <span role="alert" className="text-xs text-bad">
          {problem}
        </span>
      )}
    </span>
  )
}

/** 页头下面的一行：现状在读、读失败（原因、重读）、读到了（时刻、重读）。 */
export function BaseStrip({ detail, now }: { detail: SubmissionDetail; now: number }) {
  const base = detail.base
  if (!base) return null
  const failed = base.status === 'failed'
  // 资料里和现状不一样的项（对照，审批的人一眼看到改了哪些）
  const diffs = formDiffs(detail.form, base, detail.options, baseImageSet(base))
  return (
    <section
      aria-label="网易上的现状"
      className={cn(
        'flex flex-wrap items-center justify-between gap-x-4 gap-y-1.5 rounded-lg border px-(--panel-x) py-2 text-sm',
        failed ? 'border-warn/40 bg-warnbg' : 'border-line bg-surf',
      )}
    >
      <span className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1">
        <span className={cn('font-medium', failed ? 'text-warn' : 'text-ink')}>
          {base.status === 'pending' ? '正在读取网易上的现状' : failed ? '网易上的现状读取失败' : '网易上的现状'}
        </span>
        {failed && base.error && <span className="min-w-0 break-words text-warn">{base.error}</span>}
        {base.fetched_at !== null && (
          <span className="text-xs text-ink3 tabular-nums">
            读于 <Stamp at={base.fetched_at} now={now} />
          </span>
        )}
        {(base.truncated?.length ?? 0) > 0 && <StatusTag tone="warn">{truncatedText(base.truncated ?? [])}</StatusTag>}
        {diffs.length > 0 && <span className="text-xs text-ink2">{`和现状不同：${diffs.map((d) => d.label).join('、')}`}</span>}
      </span>
      <RefreshBaseButton detail={detail} base={base} subtle={!failed} />
    </section>
  )
}
