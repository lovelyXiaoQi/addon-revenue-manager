import { useQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { useEffect, useId, useState } from 'react'
import type * as React from 'react'
import { Link } from 'react-router'
import { toast } from 'sonner'

import { serverNowSeconds } from '@/api/endpoints/submissions'
import { errorMessage, isApiError } from '@/api/http'
import { sendPreviewQuery, useRefreshSubmission, useSendStep, type SendStep } from '@/api/queries/submissions'
import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { DeletedRef } from '@/components/app/deleted-ref'
import { Panel, PanelHeader } from '@/components/app/panel'
import { Stamp } from '@/components/app/stamp'
import { InlineSteps, type Step } from '@/components/app/stepper'
import { StatusTag } from '@/components/app/status-tag'
import { Button } from '@/components/ui/button'
import { Dialog, DialogBody, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { DELETED_ACCOUNT } from '@/lib/deleted'
import { formatClock } from '@/lib/format'
import { appointShort } from '@/pages/works/work-model'
import { AttachMasterAction, DeletedOnNetease, MissingTag } from '@/pages/works/work-panel'
import type { UnixSeconds } from '@/types/common'
import type { SendCheck, SendCheckItem, SubmissionDetail, SubmissionSend, UncertainRef } from '@/types/submissions'

import {
  MD5_TAG,
  blockLabel,
  byMD5,
  checkOutcomeLabel,
  commitConsequence,
  countdownText,
  errorStage,
  foundGroups,
  itemTail,
  needsPick,
  neteaseErrorLines,
  recognizedOf,
  plainValue,
  progressPercent,
  retryBlockLabel,
  retryBlockLabelOf,
  retryConfirmLabel,
  retryFacts,
  sendErrorLabel,
  sendStepIndex,
  warningLabel,
} from './send-model'
import { SendPreviewDialog } from './send-preview'
import { CONFLICT_TEXT } from './use-form-draft'
import { formatBytes, listingStatusLabel, roleLabel } from './upload-model'

/*
 * 提交详情页「发往网易」一块（已批准之后）：有 works.operate 的人看得到动作（照 can.send_*），别人只看得到状态。
 * - 已批准、发送失败：预览、发往网易（确认框里「传完文件后停下确认」默认勾上；发送前检查挡住的短词摆在按钮旁，按钮是灰的）；
 *   失败的写清停在哪一步、平台的一句话、网易回复的原文（errors 按「字段 → 文案」）。
 * - 发送中：三步（传文件中 / 待确认 / 写作品中）、文件 N / M 和当前文件的字节进度；待确认时醒目的一行「文件已传完」，
 *   确认（写作品）与取消。
 * - 已传到网易：作品编号、网易上的状态与版本、完成时刻，链到组件页。
 * - 结果不明、等确认排队：停在哪、核对（只读网易）、核对结果（新建：写之后新出现的作品，按平台认的分成就是它 / 认不出 /
 *   不是它，作品列表不完整时说出来；更新：逐项差异、版本前后）、「再发一次」还要等多久、有效核对 N / M、下一次核对最早几点，
 *   算成功 / 再发一次 / 放弃（都要身份确认；放弃在最后、危险色）。等确认排队不能取消。
 * - 放弃了的（已撤销，带着 send）：放弃的时刻、停在哪、最后一次核对。
 * 每一步都带 revision；409 revision_conflict 时提示「内容已变，已重新载入」并重新取。
 */

/** 每秒刷新一次的「现在」（服务端的时钟：示例模式里是假服务端的）：倒计时用。 */
function useNow(active: boolean): UnixSeconds {
  const [now, setNow] = useState(serverNowSeconds)
  useEffect(() => {
    if (!active) return
    const timer = window.setInterval(() => setNow(serverNowSeconds()), 1000)
    return () => window.clearInterval(timer)
  }, [active])
  return active ? now : serverNowSeconds()
}

function Fact({ term, children, className }: { term: string; children: React.ReactNode; className?: string }) {
  return (
    <div className={cn('flex min-w-0 items-baseline gap-2', className)}>
      <dt className="shrink-0 text-sm text-ink3">{term}</dt>
      <dd className="min-w-0 text-sm break-words text-ink tabular-nums">{children}</dd>
    </div>
  )
}

function Facts({ children }: { children: React.ReactNode }) {
  return <dl className="flex flex-wrap gap-x-6 gap-y-1.5">{children}</dl>
}

/**
 * 发起人：账号已删除时弱化写。
 */
function Starter({ send }: { send: SubmissionSend }) {
  if (send.started_by_deleted) return <DeletedRef>{DELETED_ACCOUNT}</DeletedRef>
  return <>{send.started_by_name || (send.started_by === null ? '—' : `#${send.started_by}`)}</>
}

/** 挡住这一次写的账号名下那条未了结的新建：链到上传列表顶上「未了结的新建」的面板（works.operate 就进得去），定位到这一条。 */
function UncertainLink({ detail, id }: { detail: SubmissionDetail; id: number }) {
  return (
    <Link to={`/uploads?uncertain=${id}`} className="text-link">
      {`${detail.account_label} · 未了结的新建 #${id}`}
    </Link>
  )
}

// ───────────────────────── 动作 ─────────────────────────

type Dialogs = 'send' | 'commit' | 'cancel' | 'sent' | 'retry' | 'abandon' | 'different' | null

/**
 * 发往网易：确认框里一个选项「传完文件后停下确认」（默认勾上）。这个资源包已经由同账号另一份提交建成了作品（package_already_created）
 * 时摆出那一句，另要勾「仍然用同一个资源包再建一件」才放行。
 */
function SendDialog({
  open,
  name,
  warnings,
  samePackage,
  pending,
  error,
  onConfirm,
  onCancel,
}: {
  open: boolean
  name: string
  /** 发送前检查的提示（照样能发）：代号和那一句。 */
  warnings: readonly { code: string; text: string }[]
  /** package_already_created 的那一句；没有时 null。 */
  samePackage: string | null
  pending: boolean
  error: React.ReactNode
  onConfirm: (pause: boolean, confirmedSamePackage: boolean) => void
  onCancel: () => void
}) {
  const pauseId = useId()
  const sameId = useId()
  const [pause, setPause] = useState(true)
  const [same, setSame] = useState(false)
  return (
    <Dialog open={open} onOpenChange={(next) => !next && !pending && onCancel()}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>{`发往网易「${name}」`}</DialogTitle>
        </DialogHeader>
        <DialogBody className="flex flex-col gap-2">
          {samePackage !== null && (
            <div className="flex flex-col gap-1.5 rounded-md border border-bad/40 bg-badbg/50 px-3 py-2 text-sm">
              <span className="flex flex-wrap items-baseline gap-2">
                <StatusTag tone="bad">{blockLabel('package_already_created')}</StatusTag>
                <span className="text-ink">{samePackage}</span>
              </span>
              <label htmlFor={sameId} className="flex min-h-8 items-center gap-2 text-ink select-none">
                <input id={sameId} type="checkbox" checked={same} onChange={(e) => setSame(e.target.checked)} className="size-4 shrink-0 accent-acc" />
                仍然用同一个资源包再建一件
              </label>
            </div>
          )}
          <label htmlFor={pauseId} className="flex min-h-8 items-center gap-2 text-sm text-ink select-none">
            <input id={pauseId} type="checkbox" checked={pause} onChange={(e) => setPause(e.target.checked)} className="size-4 shrink-0 accent-acc" />
            传完文件后停下确认
          </label>
          {warnings.length > 0 && (
            <ul className="flex flex-col gap-1 text-sm">
              {warnings.map((w) => (
                <li key={w.code} className="flex flex-wrap items-baseline gap-2">
                  <StatusTag tone="warn">{warningLabel(w.code)}</StatusTag>
                  <span className="text-ink2">{w.text}</span>
                </li>
              ))}
            </ul>
          )}
          {error && (
            <div role="alert" className="text-sm text-bad">
              {error}
            </div>
          )}
        </DialogBody>
        <DialogFooter>
          <Button onClick={onCancel} disabled={pending}>
            取消
          </Button>
          <Button variant="primary" loading={pending} disabled={samePackage !== null && !same} onClick={() => onConfirm(pause, samePackage !== null && same)}>
            发往网易
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** 一件作品的一行：名字、标签、状态、编号后几位。 */
function ItemLine({ item, children }: { item: SendCheckItem; children?: React.ReactNode }) {
  return (
    <>
      <span className={cn('min-w-0 truncate', item.match === 'different' ? 'text-ink3' : 'text-ink')}>{item.name || '（没有名字）'}</span>
      {children}
      {item.same_name && item.match !== 'different' && <StatusTag>同名</StatusTag>}
      <span className="text-xs text-ink3">{listingStatusLabel(item.status)}</span>
      <code className="ml-auto shrink-0 font-mono text-xs text-ink3" title={item.item_id}>
        {itemTail(item.item_id)}
      </code>
    </>
  )
}

/**
 * 算成功：新建时编号已落库的、平台凭文件地址认出来的只能是那一件（直接写出来，不给挑；同一次里只凭 md5 的不能选）；没有凭地址的、
 * 只凭资源包 md5 认出来的一件也直接写出来，几件时从这几件里选一件；都没认出来的从核对找到的、没认出不是它的里面选一件。
 * 选到只凭 md5 的（可能是另建的）多一个必须勾上的选项「我已在网易开发者平台的网页上看过，确实是这次建的」，请求带
 * confirmed_platform_created（几件时另带 item_id）。
 */
function MarkSentDialog({
  open,
  detail,
  check,
  pending,
  error,
  onConfirm,
  onCancel,
}: {
  open: boolean
  detail: SubmissionDetail
  check: SendCheck | null
  pending: boolean
  error: string | null
  onConfirm: (itemId: string | undefined, confirmedPlatformCreated: boolean) => void
  onCancel: () => void
}) {
  const confirmId = useId()
  const groups = foundGroups(check?.found ?? [])
  const rc = recognizedOf(check?.found ?? [])
  const fixed = groups.recorded[0] ?? rc.url ?? (rc.md5.length === 1 ? (rc.md5[0] ?? null) : null)
  // 没有凭地址的、只凭 md5 的有几件：从这几件里选一件
  const md5Choices = fixed === null && rc.md5.length > 1 ? rc.md5 : []
  const choices = md5Choices.length > 0 ? md5Choices : groups.unknown
  const [picked, setPicked] = useState<string | null>(null)
  const [seen, setSeen] = useState(false)
  const isNew = detail.kind === 'new'
  const chosen = isNew && !fixed ? picked : undefined
  const pick = check?.uncertain_create != null && (fixed !== null || md5Choices.length > 0)
  const md5 = isNew && ((fixed !== null && !fixed.recorded && byMD5(fixed)) || md5Choices.length > 0)
  return (
    <Dialog open={open} onOpenChange={(next) => !next && !pending && onCancel()}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle>{pick ? (md5Choices.length > 0 ? '算成功并选中一件' : '算成功并选中它') : '算成功'}</DialogTitle>
        </DialogHeader>
        <DialogBody className="flex flex-col gap-2 text-sm">
          <p className="text-ink2">{isNew ? '记为已传到网易，挂上这件作品。' : '记为已传到网易。'}</p>
          {isNew && fixed && (
            <div className={cn('flex min-w-0 flex-col gap-0.5 rounded-md border px-2.5 py-1.5', md5 ? 'border-warn/50 bg-warnbg/40' : 'border-ok/40 bg-okbg/40')}>
              <p className="flex min-h-8 min-w-0 items-center gap-2">
                <ItemLine item={fixed}>{fixed.recorded ? <StatusTag tone="ok">已落库</StatusTag> : md5 ? <StatusTag tone="warn">{MD5_TAG}</StatusTag> : <StatusTag tone="ok">就是它</StatusTag>}</ItemLine>
              </p>
              {md5 && fixed.match_reason && <p className="text-xs break-words text-ink2">{fixed.match_reason}</p>}
            </div>
          )}
          {isNew && !fixed && (
            <fieldset className="m-0 flex flex-col gap-1 border-0 p-0">
              <legend className="mb-1 text-ink3">作品</legend>
              {choices.map((item) => (
                <label
                  key={item.item_id}
                  aria-label={`${item.name || item.item_id} ${item.item_id}`}
                  className="flex min-w-0 flex-col gap-0.5 rounded-md border border-line px-2.5 py-1.5 select-none has-checked:border-acc"
                >
                  <span className="flex min-h-8 min-w-0 items-center gap-2">
                    <input
                      type="radio"
                      name="sent-item"
                      value={item.item_id}
                      checked={picked === item.item_id}
                      onChange={() => setPicked(item.item_id)}
                      className="size-4 shrink-0 accent-acc"
                    />
                    <ItemLine item={item}>
                      <StatusTag tone="warn">{byMD5(item) ? MD5_TAG : '认不出'}</StatusTag>
                    </ItemLine>
                  </span>
                  {byMD5(item) && item.match_reason && <span className="pl-6 text-xs break-words text-ink2">{item.match_reason}</span>}
                </label>
              ))}
            </fieldset>
          )}
          {md5 && (
            <label htmlFor={confirmId} className="flex min-h-8 items-center gap-2 text-ink select-none">
              <input id={confirmId} type="checkbox" checked={seen} onChange={(e) => setSeen(e.target.checked)} className="size-4 shrink-0 accent-acc" />
              我已在网易开发者平台的网页上看过，确实是这次建的
            </label>
          )}
          {error && (
            <p role="alert" className="text-bad">
              {error}
            </p>
          )}
        </DialogBody>
        <DialogFooter>
          <Button onClick={onCancel} disabled={pending}>
            取消
          </Button>
          <Button variant="primary" loading={pending} disabled={(isNew && !fixed && !chosen) || (md5 && !seen)} onClick={() => onConfirm(chosen ?? undefined, md5)}>
            算成功
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/**
 * 这是另一件作品：写出认出来的那件（凭地址的那件；没有时只凭 md5 的，几件时选一件——那一条记成它）；一个必须勾上的选项「认出来的
 * 那件不是这份提交要建的作品」。
 */
function DifferentWorkDialog({
  open,
  check,
  pending,
  error,
  onConfirm,
  onCancel,
}: {
  open: boolean
  check: SendCheck | null
  pending: boolean
  error: string | null
  onConfirm: (itemId: string | undefined) => void
  onCancel: () => void
}) {
  const checkId = useId()
  const [confirmed, setConfirmed] = useState(false)
  const [picked, setPicked] = useState<string | null>(null)
  const rc = recognizedOf(check?.found ?? [])
  const hits = rc.url ? [rc.url] : rc.md5
  const choose = hits.length > 1
  return (
    <Dialog open={open} onOpenChange={(next) => !next && !pending && onCancel()}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle>这是另一件作品</DialogTitle>
        </DialogHeader>
        <DialogBody className="flex flex-col gap-2 text-sm">
          <p className="text-ink2">那一条了结（记成认出来的这件），这一份回到待确认、接着新建。</p>
          {hits.map((hit) => (
            <label key={hit.item_id} className="flex min-h-8 min-w-0 items-center gap-2 rounded-md border border-line px-2.5 py-1.5 select-none has-checked:border-acc">
              {choose && <input type="radio" name="different-item" value={hit.item_id} checked={picked === hit.item_id} onChange={() => setPicked(hit.item_id)} className="size-4 shrink-0 accent-acc" />}
              <ItemLine item={hit}>
                <StatusTag tone={byMD5(hit) ? 'warn' : 'neutral'}>{byMD5(hit) ? MD5_TAG : '认出来的'}</StatusTag>
              </ItemLine>
            </label>
          ))}
          <label htmlFor={checkId} className="flex min-h-8 items-center gap-2 text-ink select-none">
            <input id={checkId} type="checkbox" checked={confirmed} onChange={(e) => setConfirmed(e.target.checked)} className="size-4 shrink-0 accent-acc" />
            认出来的那件不是这份提交要建的作品
          </label>
          {error && (
            <p role="alert" className="text-bad">
              {error}
            </p>
          )}
        </DialogBody>
        <DialogFooter>
          <Button onClick={onCancel} disabled={pending}>
            取消
          </Button>
          <Button variant="primary" loading={pending} disabled={!confirmed || (choose && picked === null)} onClick={() => onConfirm(choose ? (picked ?? undefined) : undefined)}>
            这是另一件作品
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** 放弃：一个必须勾上的选项「平台不再往网易写，结束这份提交；之前那次写有没有生效不确定」。 */
function AbandonDialog({ open, name, pending, error, onConfirm, onCancel }: { open: boolean; name: string; pending: boolean; error: string | null; onConfirm: () => void; onCancel: () => void }) {
  const checkId = useId()
  const [confirmed, setConfirmed] = useState(false)
  return (
    <Dialog open={open} onOpenChange={(next) => !next && !pending && onCancel()}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>{`放弃发送「${name}」`}</DialogTitle>
        </DialogHeader>
        <DialogBody className="flex flex-col gap-2 text-sm">
          <label htmlFor={checkId} className="flex min-h-8 items-center gap-2 text-ink select-none">
            <input id={checkId} type="checkbox" checked={confirmed} onChange={(e) => setConfirmed(e.target.checked)} className="size-4 shrink-0 accent-acc" />
            平台不再往网易写，结束这份提交；之前那次写有没有生效不确定
          </label>
          {error && (
            <p role="alert" className="text-bad">
              {error}
            </p>
          )}
        </DialogBody>
        <DialogFooter>
          <Button onClick={onCancel} disabled={pending}>
            取消
          </Button>
          <Button variant="danger" loading={pending} disabled={!confirmed} onClick={onConfirm}>
            放弃
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** 再发一次：一个必须勾上的选项（已经在网易的网页上确认没有建成 / 没有生效）。 */
function RetryDialog({
  open,
  detail,
  pending,
  error,
  onConfirm,
  onCancel,
}: {
  open: boolean
  detail: SubmissionDetail
  pending: boolean
  error: string | null
  onConfirm: () => void
  onCancel: () => void
}) {
  const checkId = useId()
  const [confirmed, setConfirmed] = useState(false)
  return (
    <Dialog open={open} onOpenChange={(next) => !next && !pending && onCancel()}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>再发一次</DialogTitle>
        </DialogHeader>
        <DialogBody className="flex flex-col gap-2 text-sm">
          <p className="text-ink2">回到待确认，文件不重传；确认后再写一次作品。</p>
          <label htmlFor={checkId} className="flex min-h-8 items-center gap-2 text-ink select-none">
            <input id={checkId} type="checkbox" checked={confirmed} onChange={(e) => setConfirmed(e.target.checked)} className="size-4 shrink-0 accent-acc" />
            {retryConfirmLabel(detail.kind)}
          </label>
          {error && (
            <p role="alert" className="text-bad">
              {error}
            </p>
          )}
        </DialogBody>
        <DialogFooter>
          <Button onClick={onCancel} disabled={pending}>
            取消
          </Button>
          <Button variant="primary" loading={pending} disabled={!confirmed} onClick={onConfirm}>
            再发一次
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** 409 send_blocked 的 reasons 换成短词；别的错误照服务端的说明。 */
function sendErrorText(error: unknown): React.ReactNode {
  if (isApiError(error) && error.code === 'send_blocked') {
    const reasons = Array.isArray(error.body?.reasons) ? (error.body.reasons as unknown[]).filter((r): r is string => typeof r === 'string') : []
    if (reasons.length > 0) {
      return (
        <span className="flex flex-wrap items-center gap-1.5">
          不能发
          {reasons.map((r) => (
            <StatusTag key={r} tone="bad">
              {blockLabel(r)}
            </StatusTag>
          ))}
        </span>
      )
    }
  }
  if (isApiError(error) && error.code === 'same_name_as_found') return '同名：要建另一件先改名'
  return errorMessage(error, '操作失败')
}

// ───────────────────────── 各状态 ─────────────────────────

/** 发送中：三步、文件进度、当前文件的字节进度。 */
function Sending({ send }: { send: SubmissionSend }) {
  const index = sendStepIndex(send.phase)
  const steps: Step[] = [
    { id: 'uploading', title: `传文件 ${send.files_done} / ${send.files_total}`, status: index > 0 ? 'done' : index === 0 ? 'current' : 'upcoming' },
    ...(send.pause_before_commit ? [{ id: 'awaiting', title: '待确认', status: index > 1 ? 'done' : index === 1 ? 'current' : 'upcoming' } as const] : []),
    { id: 'writing', title: '写作品', status: index === 2 ? 'current' : 'upcoming' },
  ]
  const current = send.current
  const percent = progressPercent(current)
  return (
    <div className="flex flex-col gap-3">
      <InlineSteps steps={steps} label="发送的步骤" />
      {send.phase === 'uploading' && current && (
        <div className="flex flex-col gap-1.5">
          <div className="flex min-w-0 items-baseline justify-between gap-3 text-sm">
            <span className="min-w-0 truncate text-ink">
              <span className="text-ink3">{current.slot === null ? roleLabel(current.role) : `${roleLabel(current.role)} ${current.slot}`}</span> {current.name}
            </span>
            <span className="shrink-0 text-xs text-ink3 tabular-nums">{`${percent}% · ${formatBytes(current.sent)} / ${formatBytes(current.size)}`}</span>
          </div>
          <progress
            aria-label={`${current.name} 的进度`}
            max={current.size}
            value={current.sent}
            className="h-1.5 w-full appearance-none overflow-hidden rounded-full bg-track [&::-moz-progress-bar]:rounded-full [&::-moz-progress-bar]:bg-acc [&::-webkit-progress-bar]:bg-track [&::-webkit-progress-value]:rounded-full [&::-webkit-progress-value]:bg-acc [&::-webkit-progress-value]:transition-[width] [&::-webkit-progress-value]:duration-300"
          />
        </div>
      )}
    </div>
  )
}

/** 发送失败：停在哪一步、平台的说明、网易回复的原文。 */
function Failure({ detail, send }: { detail: SubmissionDetail; send: SubmissionSend }) {
  const lines = neteaseErrorLines(send.netease_errors)
  const netease = send.netease_status !== '' || send.netease_msg !== '' || lines.length > 0
  return (
    <div className="flex flex-col gap-2.5">
      <Facts>
        <Fact term="停在">
          {[errorStage(send.error_code), sendErrorLabel(send.error_code, send.check)].filter(Boolean).join(' · ') || '—'}
        </Fact>
        {send.http_status !== null && <Fact term="HTTP">{send.http_status}</Fact>}
        <Fact term="写作品">{`${send.writes} 次`}</Fact>
        {send.uncertain_create_id !== null && (
          <Fact term="挡住的">
            <UncertainLink detail={detail} id={send.uncertain_create_id} />
          </Fact>
        )}
      </Facts>
      {send.reason && <p className="text-sm text-ink">{send.reason}</p>}
      {netease && (
        <section aria-label="网易的回复" className="flex flex-col gap-1.5 rounded-md border border-bad/30 bg-badbg/40 px-3 py-2">
          <p className="flex flex-wrap items-baseline gap-x-3 text-sm">
            <span className="text-xs text-ink3">网易的回复</span>
            {send.netease_status && <code className="font-mono text-ink">{send.netease_status}</code>}
            {send.netease_msg && <span className="text-ink">{send.netease_msg}</span>}
          </p>
          {lines.length > 0 && (
            <dl className="grid grid-cols-[max-content_minmax(0,1fr)] gap-x-4 gap-y-0.5 text-sm">
              {lines.map((l) => (
                <div key={l.field} className="contents">
                  <dt className="font-mono text-ink2">{l.field || '—'}</dt>
                  <dd className="min-w-0 break-words text-bad">{l.text}</dd>
                </div>
              ))}
            </dl>
          )}
        </section>
      )}
    </div>
  )
}

/** 核对列出的一件：名字、平台认的结果、建立时刻、比了什么。 */
function FoundItem({ item, tag }: { item: SendCheckItem; tag: React.ReactNode }) {
  return (
    <li className={cn('flex min-w-0 flex-col gap-0.5 border-t border-line py-1.5 text-sm first:border-t-0')}>
      <span className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-0.5">
        <ItemLine item={item}>{tag}</ItemLine>
      </span>
      <span className="flex min-w-0 flex-wrap gap-x-3 text-xs text-ink3">
        {item.create_time && <span className="tabular-nums">{item.create_time.replace('T', ' ').slice(0, 19)}</span>}
        {item.match_reason && <span className="min-w-0 break-words">{item.match_reason}</span>}
      </span>
    </li>
  )
}

/** 写之后新出现的作品：就是它（置顶、醒目）、可能是它（只凭资源包 md5，警示色）、认不出（挡着再发）、不是它（次要色，折叠）。 */
function FoundList({ found }: { found: readonly SendCheckItem[] }) {
  const g = foundGroups(found)
  return (
    <div className="flex flex-col gap-1">
      {(g.recorded.length > 0 || g.same.length > 0) && (
        <ul aria-label="就是这次建成的" className="flex flex-col rounded-md border border-ok/40 bg-okbg/40 px-2.5">
          {g.recorded.map((item) => (
            <FoundItem key={item.item_id} item={item} tag={<StatusTag tone="ok">已落库</StatusTag>} />
          ))}
          {g.same.map((item) => (
            <FoundItem key={item.item_id} item={item} tag={<StatusTag tone="ok">就是它</StatusTag>} />
          ))}
        </ul>
      )}
      {g.maybe.length > 0 && (
        <ul aria-label="可能是这次建成的" className="flex flex-col rounded-md border border-warn/50 bg-warnbg/40 px-2.5">
          {g.maybe.map((item) => (
            <FoundItem key={item.item_id} item={item} tag={<StatusTag tone="warn">{MD5_TAG}</StatusTag>} />
          ))}
        </ul>
      )}
      {g.unknown.length > 0 && (
        <ul aria-label="认不出" className="flex flex-col px-2.5">
          {g.unknown.map((item) => (
            <FoundItem key={item.item_id} item={item} tag={<StatusTag tone="warn">认不出</StatusTag>} />
          ))}
        </ul>
      )}
      {g.different.length > 0 && (
        <details className="motion-details group px-2.5">
          <summary className="cursor-pointer py-1 text-xs text-ink3 select-none">{`不是它 ${g.different.length} 件`}</summary>
          <ul aria-label="不是它" className="flex flex-col">
            {g.different.map((item) => (
              <FoundItem key={item.item_id} item={item} tag={<StatusTag>不是它</StatusTag>} />
            ))}
          </ul>
        </details>
      )}
    </div>
  )
}

/** 核对的结果：新建列出写之后新出现的作品；更新逐项差异、版本前后。 */
function CheckResult({ check, now }: { check: SendCheck; now: UnixSeconds }) {
  return (
    <section aria-label="核对结果" className="flex flex-col gap-2 rounded-md border border-line px-3 py-2">
      <p className="flex flex-wrap items-baseline gap-x-3 text-sm">
        <span className="text-xs text-ink3">
          核对 · <Stamp at={check.checked_at} now={now} />
        </span>
        <StatusTag tone={check.outcome === 'none' || check.outcome === 'not_applied' ? 'neutral' : check.outcome === 'partial' || check.outcome === 'found' ? 'warn' : 'ok'}>
          {checkOutcomeLabel(check)}
        </StatusTag>
        {check.kind === 'update' && (
          <span className="text-ink2 tabular-nums">{`版本 ${check.version_before || '—'} → ${check.version_now || '—'} · 比了 ${check.compared} 项`}</span>
        )}
      </p>
      {check.list_incomplete && (
        <p className="flex flex-wrap items-baseline gap-2 text-sm">
          <StatusTag tone="warn">这次核对不算数</StatusTag>
          <span className="text-ink2">{check.list_problem}</span>
        </p>
      )}
      {check.kind === 'new' && check.found.length > 0 && <FoundList found={check.found} />}
      {check.kind === 'update' && check.diffs.length > 0 && (
        <table className="w-full table-fixed text-sm">
          <caption className="sr-only">和发出去的不一样的项</caption>
          <thead>
            <tr className="text-left text-xs text-ink3">
              <th className="w-32 py-1 font-normal">键</th>
              <th className="py-1 font-normal">发出去的</th>
              <th className="py-1 font-normal">网易上的</th>
            </tr>
          </thead>
          <tbody>
            {check.diffs.map((d) => (
              <tr key={d.key} className="border-t border-line align-top">
                <th className="py-1.5 pr-2 text-left font-mono text-xs font-normal text-ink2">{d.key}</th>
                <td className="py-1.5 pr-2 break-words text-ink">{plainValue(d.sent)}</td>
                <td className="py-1.5 break-words text-ink2">{plainValue(d.now)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  )
}

/**
 * 写之前认出了账号名下那次结果不明的新建建成的作品（uncertain_create_found；只凭资源包 md5 认出来的另说「可能是」）：那次是谁、什么时候、认出来的那件（核对结果里
 * 「就是它」）；资源包和那次的一样不一样。两条出路在面板头：算成功并选中它、这是另一件作品。那一条已经认领了作品、这一份的资源包
 * 和它一样（claimed）：只能放弃，说明照后端的那一句。
 */
function FoundBeforeWrite({ detail, send, check, now }: { detail: SubmissionDetail; send: SubmissionSend; check: SendCheck & { uncertain_create: UncertainRef }; now: UnixSeconds }) {
  const ref = check.uncertain_create
  return (
    <div className="flex flex-col gap-2.5">
      {!ref.claimed && send.reason && <p className="text-sm break-words text-ink">{send.reason}</p>}
      <Facts>
        <Fact term="那次新建">
          {`${ref.item_name} · `}
          <Stamp at={ref.first_write_at} now={now} />
          {' · '}
          {ref.submission_id === null ? <DeletedRef>已删除的提交</DeletedRef> : <Link to={`/uploads/${ref.submission_id}`} className="text-link">{`提交 #${ref.submission_id}`}</Link>}
        </Fact>
        <Fact term="停在">{[errorStage(send.error_code), sendErrorLabel(send.error_code, send.check)].filter(Boolean).join(' · ')}</Fact>
        <Fact term="资源包">
          {ref.claimed ? <StatusTag tone="bad">和那次的一样：已经建成了作品</StatusTag> : ref.same_work ? <StatusTag tone="ok">和那次的一样：同一件作品</StatusTag> : '和那次的不一样'}
        </Fact>
        {send.uncertain_create_id !== null && (
          <Fact term="那一条">
            {ref.resolution === '' ? <UncertainLink detail={detail} id={send.uncertain_create_id} /> : <span className="tabular-nums">{`${detail.account_label} · #${send.uncertain_create_id}`}</span>}
          </Fact>
        )}
        {ref.resolution !== '' && <Fact term="那一条已了结">{ref.resolution === 'matched' ? '选中了一件' : ref.resolution === 'not_created' ? '没建成' : '算成功'}</Fact>}
      </Facts>
      {ref.claimed && (
        <p className="flex flex-wrap items-baseline gap-x-2 gap-y-1 rounded-md border border-bad/40 bg-badbg/50 px-3 py-2 text-sm">
          <StatusTag tone="bad">{retryBlockLabel('same_work_claimed')}</StatusTag>
          <span className="text-ink">{send.retry?.reason || send.reason}</span>
        </p>
      )}
      <CheckResult check={check} now={now} />
    </div>
  )
}

/** 结果不明、等确认排队：停在哪、再发一次的条件、核对结果。 */
function Uncertain({ detail, send, now }: { detail: SubmissionDetail; send: SubmissionSend; now: UnixSeconds }) {
  const retry = send.retry
  const facts = retry ? retryFacts(retry, now) : null
  const check = send.check
  if (send.error_code === 'uncertain_create_found' && check?.uncertain_create) {
    return <FoundBeforeWrite detail={detail} send={send} check={{ ...check, uncertain_create: check.uncertain_create }} now={now} />
  }
  return (
    <div className="flex flex-col gap-2.5">
      <Facts>
        <Fact term="停在">{[errorStage(send.error_code), sendErrorLabel(send.error_code, send.check)].filter(Boolean).join(' · ') || '—'}</Fact>
        {send.http_status !== null && <Fact term="HTTP">{send.http_status}</Fact>}
        {detail.state === 'confirm_queue' && <Fact term="排队">{send.queue_length ?? '—'}</Fact>}
        <Fact term="写作品">{`${send.writes} 次`}</Fact>
      </Facts>
      {send.reason && <p className="text-sm text-ink">{send.reason}</p>}
      {retry && facts && (
        <section aria-label="再发一次" className="flex flex-wrap items-center gap-x-5 gap-y-1.5 rounded-md bg-bg px-3 py-2 text-sm">
          <span className="text-xs text-ink3">再发一次</span>
          {retry.allowed ? (
            <StatusTag tone="ok">可以再发</StatusTag>
          ) : (
            <StatusTag tone={retry.blocked === 'item_created' || retry.blocked === 'update_applied' ? 'ok' : 'warn'}>{retryBlockLabelOf(retry.blocked, send.check)}</StatusTag>
          )}
          <span className="text-ink2 tabular-nums">{facts.waitLeft > 0 ? `还要等 ${countdownText(facts.waitLeft)}` : `${formatClock(retry.wait_until)} 起可再发`}</span>
          <span className="text-ink2 tabular-nums">{`有效核对 ${facts.checks}`}</span>
          {facts.nextCheckAt !== null && <span className="text-ink2 tabular-nums">{`下一次核对最早 ${formatClock(facts.nextCheckAt)}`}</span>}
          {!retry.allowed && retry.reason && <span className="basis-full text-xs text-ink3">{retry.reason}</span>}
        </section>
      )}
      {send.check && <CheckResult check={send.check} now={now} />}
    </div>
  )
}

/**
 * 主包 / 副包没随发送写出的：有作品操作的 work 时看平台确认过的主包（主包已挂 · 主包名），还没挂给「挂到主包」；看不到 work 的人
 * （没有 works.operate）照旧只说没挂。
 */
function DlcFact({ detail }: { detail: SubmissionDetail }) {
  const work = detail.work
  if (!work) {
    return (
      <Fact term="主包">
        <StatusTag tone="warn">主包未挂（在网易开发者平台的网页上挂）</StatusTag>
      </Fact>
    )
  }
  if (work.dlc) {
    return (
      <Fact term="主包">
        <span className="inline-flex flex-wrap items-baseline gap-2">
          <StatusTag tone="ok">{`主包已挂 · ${work.dlc.master_name || work.dlc.master_item_id}`}</StatusTag>
          {work.dlc.has_missing && <MissingTag missing={work.dlc.missing} />}
        </span>
      </Fact>
    )
  }
  return (
    <Fact term="主包">
      <span className="inline-flex flex-wrap items-center gap-2">
        <StatusTag tone="warn">主包未挂</StatusTag>
        <AttachMasterAction listingId={work.listing_id} submissionId={detail.id} suggested={work.suggested_master} can={work.can.attach_master} />
      </span>
    </Fact>
  )
}

/** 已传到网易：作品编号、网易上的状态与版本、完成时刻、组件页。 */
function Sent({ detail, send, now }: { detail: SubmissionDetail; send: SubmissionSend; now: UnixSeconds }) {
  const componentId = detail.component_id
  return (
    <Facts>
      <Fact term="作品编号">
        <code className="font-mono select-all">{send.item_id || '—'}</code>
      </Fact>
      <Fact term="网易">
        {detail.work?.deleted_on_netease != null ? (
          <DeletedOnNetease opId={detail.work.deleted_on_netease} />
        ) : (
          <span className="inline-flex flex-wrap items-baseline gap-x-2">
            {[send.item_status ? listingStatusLabel(send.item_status) : '', send.item_version ? `v${send.item_version}` : ''].filter(Boolean).join(' · ') || '—'}
            {detail.work?.appoint_online_time && <StatusTag tone="warn">{`已预约 ${appointShort(detail.work.appoint_online_time)} 上架`}</StatusTag>}
          </span>
        )}
      </Fact>
      <Fact term="完成">{send.finished_at ? <Stamp at={send.finished_at} now={now} /> : '—'}</Fact>
      {send.dlc_not_sent && <DlcFact detail={detail} />}
      {componentId !== null && (
        <Fact term="组件">
          <Link to={`/components/${componentId}`} className="text-link">
            {detail.component_name || `#${componentId}`}
          </Link>
        </Fact>
      )}
    </Facts>
  )
}

/** 放弃了的：放弃的时刻、停在哪、最后一次核对。 */
function Abandoned({ send, now }: { send: SubmissionSend; now: UnixSeconds }) {
  return (
    <div className="flex flex-col gap-2.5">
      <Facts>
        <Fact term="放弃">{send.abandoned_at ? <Stamp at={send.abandoned_at} now={now} /> : '—'}</Fact>
        <Fact term="停在">{[errorStage(send.error_code), sendErrorLabel(send.error_code, send.check)].filter(Boolean).join(' · ') || '—'}</Fact>
        <Fact term="写作品">{`${send.writes} 次`}</Fact>
      </Facts>
      {send.reason && <p className="text-sm text-ink">{send.reason}</p>}
      {send.check && <CheckResult check={send.check} now={now} />}
    </div>
  )
}

// ───────────────────────── 整块 ─────────────────────────

export function SendPanel({ detail }: { detail: SubmissionDetail }) {
  const can = detail.can
  const send = detail.send ?? null
  const refresh = useRefreshSubmission(detail.id)
  const uncertain = detail.state === 'unknown' || detail.state === 'confirm_queue'
  const awaiting = detail.state === 'sending' && send?.phase === 'awaiting_commit'
  const now = useNow((uncertain && send?.retry != null) || awaiting)
  // 回执在这之前确认有效（最早一份加 2 小时）；过了不能确认，要重新发送（会重传）
  const validUntil = send?.receipts_valid_until ?? null
  const stale = awaiting && validUntil !== null && now >= validUntil
  const [dialog, setDialog] = useState<Dialogs>(null)
  const [dialogError, setDialogError] = useState<React.ReactNode>(null)
  const [previewing, setPreviewing] = useState(false)
  const step = useSendStep(detail.id, {
    onError: (error) => {
      if (isApiError(error) && error.code === 'revision_conflict') {
        toast.error(CONFLICT_TEXT)
        setDialog(null)
        void refresh()
        return
      }
      if (isApiError(error) && ['bad_state', 'send_blocked', 'file_missing', 'file_changed', 'check_required', 'receipts_stale'].includes(error.code)) void refresh()
      if (dialog) setDialogError(sendErrorText(error))
      else toast.error(errorMessage(error, '操作失败'))
    },
  })
  // 已批准、发送失败、能发的：先把发送前检查拿来（预览不发任何请求），挡住的短词摆在按钮旁
  const precheck = useQuery({ ...sendPreviewQuery(detail.id, detail.revision), enabled: can.send === true })
  const blockers = can.send ? (precheck.data?.blockers ?? []) : []
  const warnings = can.send ? (precheck.data?.warnings ?? []) : []
  const name = detail.title || `#${detail.id}`

  const run = (s: SendStep, done: string) => {
    setDialogError(null)
    step.mutate(s, {
      onSuccess: () => {
        setDialog(null)
        toast.success(done)
      },
    })
  }
  const open = (d: Dialogs) => {
    setDialogError(null)
    setDialog(d)
  }

  const busy = step.isPending
  // 资源包已经建成过作品（package_already_created）不挡按钮：确认框里勾选放行
  const hardBlockers = blockers.filter((b) => b !== 'package_already_created')
  const samePackage = blockers.includes('package_already_created') ? (precheck.data?.blocker_details.package_already_created ?? '') : null
  const claimed = send?.check?.uncertain_create?.claimed === true
  const actions = (
    <>
      {can.send_preview && (
        <Button size="sm" onClick={() => setPreviewing(true)}>
          预览
        </Button>
      )}
      {can.send_check && (
        <Button size="sm" loading={busy && step.variables?.kind === 'check'} disabled={busy} onClick={() => run({ kind: 'check', revision: detail.revision }, '已核对')}>
          核对
        </Button>
      )}
      {can.send_resolve && send?.check?.can_mark_sent && (
        <Button size="sm" disabled={busy} onClick={() => open('sent')}>
          {send.check.uncertain_create ? (needsPick(send.check) ? '算成功并选中一件' : '算成功并选中它') : '算成功'}
        </Button>
      )}
      {can.send_different_work && (
        <Button size="sm" disabled={busy} onClick={() => open('different')}>
          这是另一件作品
        </Button>
      )}
      {can.send_resolve && !claimed && (
        <Button size="sm" variant={can.send_retry ? 'primary' : 'default'} disabled={busy || !can.send_retry} title={can.send_retry ? undefined : send?.retry?.reason} onClick={() => open('retry')}>
          再发一次
        </Button>
      )}
      {can.send && (
        <Button size="sm" variant="primary" disabled={busy || hardBlockers.length > 0} onClick={() => open('send')}>
          {detail.state === 'failed' ? '再发一次' : '发往网易'}
        </Button>
      )}
      {can.send_cancel && (
        <Button size="sm" variant="danger" disabled={busy} onClick={() => open('cancel')}>
          取消
        </Button>
      )}
      {can.send_check && (
        <Button
          size="sm"
          variant={claimed ? 'danger' : 'ghost'}
          className={claimed ? undefined : 'text-bad hover:bg-badbg'}
          disabled={busy || !can.send_resolve}
          title={can.send_resolve ? undefined : '先核对'}
          onClick={() => open('abandon')}
        >
          放弃
        </Button>
      )}
    </>
  )

  let body: React.ReactNode = null
  if (detail.state === 'sending' && send) body = <Sending send={send} />
  else if (detail.state === 'failed' && send) body = <Failure detail={detail} send={send} />
  else if (uncertain && send) body = <Uncertain detail={detail} send={send} now={now} />
  else if (detail.state === 'sent' && send) body = <Sent detail={detail} send={send} now={now} />
  else if (detail.state === 'cancelled' && send?.abandoned) body = <Abandoned send={send} now={now} />

  const description =
    send && detail.state !== 'approved' ? (
      <span>
        <Stamp at={send.started_at} now={now} /> · <Starter send={send} />
      </span>
    ) : undefined

  return (
    <Panel>
      <PanelHeader title="发往网易" description={description} actions={actions} />
      <div className="flex flex-col gap-3 px-(--panel-x) py-3">
        {samePackage !== null && (
          <p className="flex flex-wrap items-baseline gap-x-2 gap-y-1 text-sm">
            <StatusTag tone="bad">{blockLabel('package_already_created')}</StatusTag>
            <span className="text-ink2">{samePackage}</span>
          </p>
        )}
        {(hardBlockers.length > 0 || warnings.length > 0) && (
          <div className="flex flex-wrap items-center gap-1.5 text-sm">
            {hardBlockers.map((b) => (
              <StatusTag key={b} tone="bad">
                <span title={precheck.data?.blocker_details[b]}>{blockLabel(b)}</span>
              </StatusTag>
            ))}
            {warnings.map((w) => (
              <StatusTag key={w} tone="warn">
                <span title={precheck.data?.warning_details[w]}>{warningLabel(w)}</span>
              </StatusTag>
            ))}
          </div>
        )}
        {awaiting && (
          <output className="flex flex-wrap items-center gap-x-3 gap-y-2 rounded-md border border-warn/40 bg-warnbg px-3 py-2.5">
            <span className="text-md font-medium text-ink">文件已传完</span>
            <span className="text-sm text-ink2 tabular-nums">{`${send?.files_done ?? 0} / ${send?.files_total ?? 0}`}</span>
            {validUntil !== null &&
              (stale ? (
                <StatusTag tone="bad">回执过期，重新发送</StatusTag>
              ) : (
                <span className="text-sm text-ink2 tabular-nums">{`回执在 ${formatClock(validUntil)} 前有效`}</span>
              ))}
            {can.send_commit && (
              <Button size="sm" variant="primary" className="ml-auto" disabled={busy || stale} title={stale ? '回执过期：取消后重新发往网易（会重传）' : undefined} onClick={() => open('commit')}>
                确认
              </Button>
            )}
          </output>
        )}
        {body ?? (detail.state === 'approved' && <p className="text-sm text-ink3">{send ? `已传 ${send.files_done} / ${send.files_total} 个文件` : '未发送'}</p>)}
      </div>

      <SendDialog
        key={dialog === 'send' ? 'send-open' : 'send-closed'}
        open={dialog === 'send'}
        name={name}
        warnings={warnings.map((w) => ({ code: w, text: precheck.data?.warning_details[w] ?? '' }))}
        samePackage={samePackage}
        pending={busy}
        error={dialogError}
        onCancel={() => setDialog(null)}
        onConfirm={(pause, confirmedSamePackage) => run({ kind: 'send', revision: detail.revision, pause, ...(confirmedSamePackage ? { confirmedSamePackage: true } : {}) }, '已开始发往网易')}
      />
      <ConfirmDialog
        open={dialog === 'commit'}
        title={`确认写作品「${name}」`}
        consequence={commitConsequence(detail.kind)}
        confirmLabel="确认"
        pending={busy}
        error={typeof dialogError === 'string' ? dialogError : null}
        onCancel={() => setDialog(null)}
        onConfirm={() => run({ kind: 'commit', revision: detail.revision }, '已确认，正在写作品')}
      >
        {dialogError && typeof dialogError !== 'string' ? <div role="alert">{dialogError}</div> : null}
      </ConfirmDialog>
      <ConfirmDialog
        open={dialog === 'cancel'}
        title={`取消发送「${name}」`}
        consequence="回到已批准；已传的文件下次不重传。"
        confirmLabel="取消发送"
        danger
        pending={busy}
        error={typeof dialogError === 'string' ? dialogError : null}
        onCancel={() => setDialog(null)}
        onConfirm={() => run({ kind: 'cancel', revision: detail.revision }, '已取消发送')}
      />
      <MarkSentDialog
        key={dialog === 'sent' ? 'sent-open' : 'sent-closed'}
        open={dialog === 'sent'}
        detail={detail}
        check={send?.check ?? null}
        pending={busy}
        error={typeof dialogError === 'string' ? dialogError : null}
        onCancel={() => setDialog(null)}
        onConfirm={(itemId, confirmedPlatformCreated) =>
          run(
            { kind: 'resolve', input: { revision: detail.revision, decision: 'sent', ...(itemId ? { item_id: itemId } : {}), ...(confirmedPlatformCreated ? { confirmed_platform_created: true } : {}) } },
            '已算成功',
          )
        }
      />
      <RetryDialog
        key={dialog === 'retry' ? 'retry-open' : 'retry-closed'}
        open={dialog === 'retry'}
        detail={detail}
        pending={busy}
        error={typeof dialogError === 'string' ? dialogError : null}
        onCancel={() => setDialog(null)}
        onConfirm={() => run({ kind: 'resolve', input: { revision: detail.revision, decision: 'retry', confirmed_not_on_netease: true } }, '已回到待确认')}
      />
      <DifferentWorkDialog
        key={dialog === 'different' ? 'different-open' : 'different-closed'}
        open={dialog === 'different'}
        check={send?.check ?? null}
        pending={busy}
        error={typeof dialogError === 'string' ? dialogError : null}
        onCancel={() => setDialog(null)}
        onConfirm={(itemId) =>
          run({ kind: 'resolve', input: { revision: detail.revision, decision: 'different_work', confirmed_different_work: true, ...(itemId ? { item_id: itemId } : {}) } }, '已定成另一件作品，回到待确认')
        }
      />
      <AbandonDialog
        key={dialog === 'abandon' ? 'abandon-open' : 'abandon-closed'}
        open={dialog === 'abandon'}
        name={name}
        pending={busy}
        error={typeof dialogError === 'string' ? dialogError : null}
        onCancel={() => setDialog(null)}
        onConfirm={() => run({ kind: 'resolve', input: { revision: detail.revision, decision: 'abandon', confirmed_abandon: true } }, '已放弃')}
      />
      {can.send_preview && <SendPreviewDialog detail={detail} open={previewing} onClose={() => setPreviewing(false)} />}
    </Panel>
  )
}
