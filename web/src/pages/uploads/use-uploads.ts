import { useQueryClient } from '@tanstack/react-query'
import { useCallback, useEffect, useState, useSyncExternalStore } from 'react'

import { uploadTransport } from '@/api/endpoints/submissions'
import { submissionKeys, useRefreshSubmission } from '@/api/queries/submissions'
import { ChunkedUpload } from '@/lib/chunked-upload'
import { UploadQueue, type QueueItem } from '@/lib/upload-queue'
import type { FileRole, SubmissionDetail, SubmissionFile } from '@/types/submissions'

import { imageSizeProblem, localProblem, slotted, withUploadedFile } from './upload-model'

/*
 * 一页一个上传队列（lib/upload-queue：同一时间只传一个，多的排队）。选了文件先在前端按扩展名、上限挡一次，宣传图和视频封面
 * 能读出宽高的再按图位、封面的尺寸挡一次（读不出来交给服务端；原因都写在上传位上），过了才排进队里；传完先把结束时回答的
 * 文件放进手上的详情（revision 也跟上），再重新取这份提交（不等它），然后交给 after（详情插图放进编辑框）。
 * 离开这一页时全部取消（会话编号不留，刷新后不续传）。
 */

export type Uploads = {
  /** 队列里的各项（排队、在传、停下的）。 */
  items: readonly QueueItem[]
  /** 前端先挡下来的原因，按上传位的键。 */
  localErrors: Readonly<Record<string, string>>
  /** 有排队、在传的。 */
  busy: boolean
  start: (key: string, role: FileRole, slot: number | null, file: File, after?: (file: SubmissionFile) => void) => void
  resume: (key: string) => void
  cancel: (key: string) => void
  dismiss: (key: string) => void
}

/** 读出图片的宽高；读不出来（不是图、浏览器不支持）时为 null，交给服务端查。 */
async function imageSize(file: File): Promise<{ width: number; height: number } | null> {
  try {
    const bitmap = await createImageBitmap(file)
    const size = { width: bitmap.width, height: bitmap.height }
    bitmap.close()
    return size
  } catch {
    return null
  }
}

export function useUploads(detail: Pick<SubmissionDetail, 'id' | 'limits' | 'files' | 'slots' | 'options'>): Uploads {
  const [queue] = useState(() => new UploadQueue<SubmissionFile>())
  const items = useSyncExternalStore(queue.subscribe, queue.snapshot)
  const [localErrors, setLocalErrors] = useState<Record<string, string>>({})
  const refresh = useRefreshSubmission(detail.id)
  const client = useQueryClient()
  const { id, limits, files, slots } = detail
  const pcSlots = detail.options.pc?.slots

  useEffect(() => () => queue.cancelAll(), [queue])

  const start = useCallback(
    (key: string, role: FileRole, slot: number | null, file: File, after?: (file: SubmissionFile) => void) => {
      const replacing = role === 'detail_image' ? 0 : (files.find((f) => f.role === role && (!slotted(role) || f.slot === slot))?.size ?? 0)
      const problem = localProblem(file, role, limits, replacing)
      setLocalErrors((prev) => {
        const { [key]: _old, ...rest } = prev
        return problem ? { ...rest, [key]: problem } : rest
      })
      if (problem) {
        queue.dismiss(key)
        return
      }
      const enqueue = () => {
        const upload = new ChunkedUpload<SubmissionFile>({
          transport: uploadTransport(),
          submissionId: id,
          role,
          slot,
          file,
          name: file.name,
          onChange: queue.changed,
        })
        queue.add(key, file.name, upload, async (outcome) => {
          if (outcome.kind !== 'done') return
          // 先把传完的文件放进手上的详情，上传位马上显示它；重新取不等（断网时它要重试好几次，上传位会一直停在 100%），
          // 取失败了上传位上也不会变回空的
          client.setQueryData<SubmissionDetail>(submissionKeys.detail(id), (prev) => (prev ? withUploadedFile(prev, outcome.file) : prev))
          void refresh()
          after?.(outcome.file)
        })
      }
      // 宣传图按手机版的图位、电脑版宣传图按电脑版的图位（同一个编号是不同的图位）
      const slotInfo = role === 'image' ? slots.find((s) => s.id === slot) : role === 'pc_image' ? pcSlots?.find((s) => s.id === slot) : undefined
      const target = role === 'video_cover' ? ({ role } as const) : slotInfo && (role === 'image' || role === 'pc_image') ? ({ role, slot: slotInfo } as const) : null
      if (!target) {
        enqueue()
        return
      }
      void imageSize(file).then((size) => {
        const wrong = size && imageSizeProblem(target, size.width, size.height)
        if (wrong) {
          queue.dismiss(key)
          setLocalErrors((prev) => ({ ...prev, [key]: wrong }))
        } else enqueue()
      })
    },
    [client, files, id, limits, pcSlots, queue, refresh, slots],
  )

  const dismiss = useCallback(
    (key: string) => {
      queue.dismiss(key)
      setLocalErrors((prev) => {
        const { [key]: _old, ...rest } = prev
        return rest
      })
    },
    [queue],
  )

  return {
    items,
    localErrors,
    busy: items.some((i) => i.state === 'queued' || i.state === 'active'),
    start,
    resume: useCallback((key: string) => queue.resume(key), [queue]),
    cancel: useCallback((key: string) => queue.cancel(key), [queue]),
    dismiss,
  }
}
