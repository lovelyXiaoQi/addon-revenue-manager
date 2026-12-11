import { LoaderCircle } from 'lucide-react'
import { Link } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { useAccess } from '@/app/access'
import { IconSync } from '@/components/app/icons'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { periodName } from '@/lib/period'
import { elapsedText, jobRangeText } from '@/pages/system/sync-model'
import type { Period } from '@/types/periods'

import { Callout } from './callout'
import type { PeriodSync } from './use-period-sync'

/*
 * 页头的「重新拉取这一期」按钮、它下面的那一行（正在后台拉、刚结束的结果），以及结束很久的结算期重新拉取前的确认。
 * 状态和请求在 use-period-sync.ts。
 */

const RESULT_TAG = { ok: '已完成', neutral: '已完成', warn: '部分成功', bad: '失败' } as const

/** 「重新拉取这一期」：请求路上是加载中，后台在拉时是「正在后台拉取」，这一期还没开始时停用并说明。 */
export function SyncPeriodButton({ sync, label = '重新拉取这一期', size }: { sync: PeriodSync; label?: string; size?: 'sm' }) {
  if (sync.running && !sync.pending) {
    return (
      <Button size={size} disabled aria-busy>
        <LoaderCircle aria-hidden className="animate-spin" />
        正在后台拉取
      </Button>
    )
  }
  return (
    <Button
      size={size}
      loading={sync.pending}
      disabled={sync.notStarted}
      title={sync.notStarted ? '本期未开始' : undefined}
      onClick={sync.start}
    >
      {!sync.pending && <IconSync />}
      {label}
    </Button>
  )
}

/** 页头下面的一行：正在后台重新拉取（谁、什么时候发起、拉哪段日期），或者刚结束的结果。都没有时不占地方。 */
export function PeriodSyncNotice({ sync }: { sync: PeriodSync }) {
  const can = useAccess()
  if (sync.running) {
    const job = sync.running.job
    const now = liveNowSeconds()
    return (
      <output className="flex items-start gap-2 text-sm text-ink2">
        <LoaderCircle aria-hidden className="mt-0.5 size-4 shrink-0 animate-spin text-ink3" />
        <span className="tabular-nums">
          正在重新拉取
          {job && (
            <>
              {` · ${jobRangeText(job)} · ${job.requested_by_name} `}
              <Stamp at={job.started_at} now={now} />
              {` 发起 · 已进行 ${elapsedText(job.started_at, now)}`}
            </>
          )}
          {can('sync') && (
            <Link to="/system/sync" className="text-link ml-2">
              拉取进度
            </Link>
          )}
        </span>
      </output>
    )
  }
  if (!sync.result) return null
  return (
    <output className="flex flex-wrap items-start gap-x-2 gap-y-1 text-sm">
      <StatusTag tone={sync.result.tone}>{`重新拉取${RESULT_TAG[sync.result.tone]}`}</StatusTag>
      <span className="min-w-0 flex-1 break-words text-ink2">{sync.result.description}</span>
      <button type="button" onClick={sync.dismissResult} className="text-link shrink-0">
        关闭
      </button>
    </output>
  )
}

/**
 * 结束超过 60 天的结算期，服务端要先确认（409 old_period_confirm）：它的说明只写事实（结束了几天、网易给的比库里少时怎么办），
 * 原样放在这里，不另写一套。确认后带 confirm_old 发起。
 */
export function OldPeriodConfirmDialog({ period, sync }: { period: Period; sync: PeriodSync }) {
  const open = sync.confirmOld !== null
  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!next) sync.cancelConfirm()
      }}
    >
      <DialogContent compact className="max-w-lg">
        <DialogHeader>
          <DialogTitle>{`重新拉取 ${periodName(period)} 结算期`}</DialogTitle>
        </DialogHeader>
        <DialogBody>
          <Callout>
            <DialogDescription className="text-current">{sync.confirmOld?.detail}</DialogDescription>
          </Callout>
        </DialogBody>
        <DialogFooter>
          <Button onClick={sync.cancelConfirm} disabled={sync.pending}>
            取消
          </Button>
          <Button variant="primary" loading={sync.pending} onClick={sync.confirm}>
            确认重新拉取
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
