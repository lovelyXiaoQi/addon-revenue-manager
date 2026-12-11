import { useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'

import { errorMessage, isApiError } from '@/api/http'
import { refreshAfterSync, useSyncVanished } from '@/api/queries/components'
import { syncKeys } from '@/api/queries/sync'
import { useTrackedJob } from '@/pages/system/sync-watcher'
import type { Day, Platform } from '@/types/common'
import type { ComponentSyncResult } from '@/types/components'

import { backgroundStartedOutcome, componentJobOutcome, syncErrorOutcome, syncResultOutcome, type SyncOutcome } from './component-model'
import { announceSyncOutcome } from './use-component-sync'

/*
 * 补拉已经从网易作品列表消失的平台（POST /api/components/{id}/sync-vanished，要 sync.manage）的控制器：发请求；拉完了（200）
 * 轻提示说成功、失败几个；转到后台（202）按任务编号盯着（对话框关了也盯着），结束了再提示、刷新数字，同「立即拉取」。
 * 出错（账号不可用、取数暂停 netease_identity_mismatch……）把服务端原话交给对话框，全局不再另弹。
 */

export type VanishedTarget = { componentId: number; name: string; platform: Platform; from: Day; to: Day }

/** 补拉之后的结果：一个都没拉（消失那天早于开始日期）时说得具体些。 */
function vanishedOutcome(name: string, result: ComponentSyncResult): SyncOutcome {
  if (result.total === 0) return { kind: 'nothing', title: `${name}没有要补拉的平台`, description: '' }
  return syncResultOutcome(name, result)
}

/**
 * 补拉的控制器：发请求、转到后台时按任务编号盯着（对话框关了也盯着），结束了提示结果、刷新数字。页面持有它，对话框照它显示。
 */
export function useVanishedSync() {
  const client = useQueryClient()
  const [tracked, setTracked] = useState<{ id: string; name: string } | null>(null)
  const job = useTrackedJob(tracked?.id ?? null)
  const settled = useRef<string | null>(null)
  const finished = tracked !== null && (job.data?.status === 'finished' || job.isError)
  const result = finished && job.data?.status === 'finished' ? job.data.result : null

  useEffect(() => {
    if (!finished || !tracked || settled.current === tracked.id) return
    settled.current = tracked.id
    void refreshAfterSync(client).then(() =>
      announceSyncOutcome(result ? componentJobOutcome(tracked.name, result) : { kind: 'nothing', title: `${tracked.name}的后台补拉已结束`, description: '' }),
    )
  }, [finished, tracked, result, client])

  /** 这一次补拉出错时把原话交给谁（对话框）；hook 上的 onError 转给它，全局就不再另弹提示。 */
  const errorSink = useRef<{ name: string; report: (message: string, code: string | null) => void } | null>(null)
  const mutation = useSyncVanished({
    onError: (error) => {
      const sink = errorSink.current
      if (!sink) return
      if (isApiError(error)) {
        const outcome = syncErrorOutcome(sink.name, error)
        // 账号的状态可能刚变了（会话失效、取数暂停）：网易账号、待处理事项跟着刷新
        if (outcome.kind === 'unavailable' || error.code === 'netease_identity_mismatch') void client.invalidateQueries({ queryKey: ['system'] })
        sink.report(outcome.description, error.code)
        return
      }
      sink.report(errorMessage(error, '补拉失败'), null)
    },
  })
  const run = (target: VanishedTarget, from: Day, to: Day, onDone: () => void, onError: (message: string, code: string | null) => void) => {
    errorSink.current = { name: target.name, report: onError }
    mutation.mutate(
      { id: target.componentId, input: { platform: target.platform, from, to } },
      {
        onSuccess: (outcome) => {
          onDone()
          if (outcome.kind === 'done') {
            announceSyncOutcome(vanishedOutcome(target.name, outcome.result))
            return
          }
          client.setQueryData(syncKeys.job(outcome.job.id), outcome.job)
          void client.invalidateQueries({ queryKey: syncKeys.jobs() })
          setTracked({ id: outcome.job.id, name: target.name })
          announceSyncOutcome(backgroundStartedOutcome(target.name))
        },
      },
    )
  }
  return { run, pending: mutation.isPending, running: tracked !== null && !finished }
}

export type VanishedSync = ReturnType<typeof useVanishedSync>
