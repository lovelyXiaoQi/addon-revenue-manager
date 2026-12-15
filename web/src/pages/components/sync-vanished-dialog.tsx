import { useId, useState } from 'react'
import type * as React from 'react'

import { liveNowSeconds } from '@/api/clock'
import { DateRangePicker } from '@/components/app/date-picker'
import { Button } from '@/components/ui/button'
import { Dialog, DialogBody, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Label } from '@/components/ui/label'
import { dayOf } from '@/lib/bjtime'

import type { VanishedSync, VanishedTarget } from './use-vanished-sync'
import { MAX_VANISHED_DAYS, vanishedRangeProblem, vanishedShortcuts } from './vanished-model'

/*
 * 补拉已经从网易作品列表消失的平台（POST /api/components/{id}/sync-vanished，要 sync.manage）。定时拉取不再拉消失了的作品，
 * 卖过的在消失那天及之前的缺口拦着计算：这里按日期段定向补拉（每个平台只拉到它消失的那一天）。流水检查的缺失流水表、组件详情
 * 的拉取表都从这里进。日期段默认取那一行缺失的范围，可以改。
 * 结果的显示同「立即拉取」：拉完了（200）轻提示说成功、失败几个；转到后台（202）按任务编号盯着，结束了再提示、刷新数字；
 * 账号不可用、取数暂停（netease_identity_mismatch）等错误写在对话框里，服务端原话。
 */

function VanishedForm({ target, sync, onClose }: { target: VanishedTarget; sync: VanishedSync; onClose: () => void }) {
  const [from, setFrom] = useState(target.from)
  const [to, setTo] = useState(target.to)
  const [problem, setProblem] = useState<{ message: string; code: string | null } | null>(null)
  const ids = { range: useId(), error: useId() }
  const today = dayOf(liveNowSeconds())

  const submit = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (sync.pending) return
    const local = vanishedRangeProblem(from, to)
    if (local) {
      setProblem({ message: local, code: null })
      return
    }
    setProblem(null)
    sync.run(target, from, to, onClose, (message, code) => setProblem({ message, code }))
  }

  return (
    <form noValidate onSubmit={submit} aria-busy={sync.pending || undefined} className="contents">
      <DialogHeader>
        <DialogTitle>{`补拉「${target.name}」${target.platform === 'pe' ? '手机版' : '电脑版'}`}</DialogTitle>
      </DialogHeader>
      <DialogBody className="flex flex-col gap-3">
        <div className="flex flex-col gap-1.5">
          <Label htmlFor={ids.range}>日期段</Label>
          {/* 原来两个日期框的先后、最多几天，换成日历里点不了的日子；不晚于今天 */}
          <DateRangePicker
            aria={{ id: ids.range, 'aria-invalid': problem !== null || undefined, 'aria-describedby': problem ? ids.error : undefined }}
            from={from}
            to={to}
            today={today}
            limits={{ max: today, maxDays: MAX_VANISHED_DAYS }}
            shortcuts={vanishedShortcuts(target.to)}
            label="日期段"
            disabled={sync.pending}
            className="w-fit justify-start"
            onChange={(range) => {
              if (!range) return
              setFrom(range.from)
              setTo(range.to)
              setProblem(null)
            }}
          />
        </div>
        {problem && (
          <p id={ids.error} role="alert" className="text-sm text-bad">
            {problem.message}
            {problem.code && <code className="ml-2 font-mono text-xs text-ink3">{problem.code}</code>}
          </p>
        )}
      </DialogBody>
      <DialogFooter>
        <Button onClick={onClose} disabled={sync.pending}>
          取消
        </Button>
        <Button type="submit" variant="primary" loading={sync.pending}>
          {sync.pending ? '正在补拉…' : '补拉'}
        </Button>
      </DialogFooter>
    </form>
  )
}

/** 补拉的对话框：每次打开重新挂载（日期段、错误从头开始）。 */
export function SyncVanishedDialog({ target, sync, onClose }: { target: VanishedTarget | null; sync: VanishedSync; onClose: () => void }) {
  return (
    <Dialog open={target !== null} onOpenChange={(next) => !next && !sync.pending && onClose()}>
      <DialogContent className="max-w-md">{target && <VanishedForm key={`${target.componentId}-${target.platform}`} target={target} sync={sync} onClose={onClose} />}</DialogContent>
    </Dialog>
  )
}
