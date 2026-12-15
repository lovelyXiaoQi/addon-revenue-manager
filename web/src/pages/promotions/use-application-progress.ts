import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef } from 'react'

import { fetchPromotionOperations } from '@/api/endpoints/promotions'
import type { PromotionOperation, PromotionSnapshot } from '@/types/promotions'

import { addProgress, holdsAccount, newResults, operationStates, running } from './application-model'

// onResult：页面开着时某一笔有了结果（已受理、未受理、进入二次确认）。轮询本来就在跑，和上一次读到的比，不多发请求。
export function useApplicationProgress(account: number, enabled: boolean, scheduled: boolean, onResult?: (op: PromotionOperation) => void) {
  const client = useQueryClient()
  const key = ['promotions', 'operations', account]
  const progress = useQuery({
    queryKey: key,
    queryFn: ({ signal }) => fetchPromotionOperations(account, signal),
    enabled, retry: false, meta: { quiet: true },
    refetchInterval: (q) => {
      if (!enabled || q.state.error) return false
      if (q.state.data?.some(running)) return 1800
      return scheduled ? 30_000 : false
    },
  })
  const latest = progress.data?.[0]
  const previous = useRef<PromotionOperation | undefined>(undefined)
  useEffect(() => {
    if (!enabled || !latest) return
    const prev = previous.current
    previous.current = latest
    const changed = prev && (prev.id !== latest.id || prev.state !== latest.state)
    // 单件进度轮询比周计划更快。时段刚被领取、进入确认或已结束时，同步卡片，避免仍显示待执行。
    if ((latest.scheduled_at || latest.automatic) && (!prev || changed)) {
      void client.invalidateQueries({ queryKey: ['promotions', 'schedule', account] })
    }
    if (holdsAccount(latest)) return
    const snapshotKey = ['promotions', 'snapshot', account]
    const snapshot = client.getQueryData<PromotionSnapshot>(snapshotKey)
    if (changed || (snapshot && (latest.updated_at > snapshot.fetched_at || client.getQueryState(snapshotKey)?.isInvalidated))) {
      void client.invalidateQueries({ queryKey: snapshotKey })
    }
  }, [account, client, enabled, latest])

  const notify = useRef(onResult)
  useEffect(() => {
    notify.current = onResult
  })
  const seen = useRef<Map<string, string> | null>(null)
  useEffect(() => {
    if (!enabled || !progress.data) return
    const fresh = newResults(seen.current, progress.data)
    seen.current = operationStates(progress.data)
    for (const op of fresh) notify.current?.(op)
  }, [enabled, progress.data])

  function refreshProgress() {
    void client.invalidateQueries({ queryKey: key })
    if (scheduled) void client.invalidateQueries({ queryKey: ['promotions', 'schedule', account] })
  }

  function submitted(op: PromotionOperation) {
    void client.cancelQueries({ queryKey: key })
    client.setQueryData<PromotionOperation[]>(key, (old) => addProgress(old, op))
    void client.invalidateQueries({ queryKey: ['promotions', 'snapshot', account], refetchType: 'none' })
    void client.invalidateQueries({ queryKey: key })
  }

  return {
    operations: enabled ? progress.data ?? [] : [],
    error: enabled && progress.isError ? progress.error : null,
    fetching: progress.isFetching,
    /** 读到了（标签上的数字要分清「没读到」和「读到了、是空的」）。 */
    loaded: enabled && progress.isSuccess,
    canStart: enabled && progress.isSuccess && !progress.data.some(holdsAccount),
    refreshProgress, submitted,
  }
}
