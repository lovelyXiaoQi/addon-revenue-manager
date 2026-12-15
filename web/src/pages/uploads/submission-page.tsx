import { useSuspenseQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { Suspense, useEffect, useEffectEvent, useId, useRef, useState } from 'react'
import type * as React from 'react'
import { useBlocker, useNavigate, useParams } from 'react-router'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { sampleUploadSwitch } from '@/api/endpoints/submissions'
import { errorMessage, isApiError } from '@/api/http'
import { submissionQuery, useDeleteSubmission, useRefreshSubmission, useSubmissionAction } from '@/api/queries/submissions'
import { useDocumentTitle } from '@/app/shell/document-title'
import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { DeletedRef } from '@/components/app/deleted-ref'
import { FormError } from '@/components/app/form-field'
import { PageContent, PageHeader } from '@/components/app/page'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { ChangedValue } from '@/components/motion/changed-value'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog, DialogBody, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Label } from '@/components/ui/label'
import { Skeleton } from '@/components/ui/skeleton'
import { Textarea } from '@/components/ui/textarea'
import { DELETED_ACCOUNT } from '@/lib/deleted'
import { NotFoundPage } from '@/pages/status/not-found-page'
import { WorkPanel } from '@/pages/works/work-panel'
import type { UnixSeconds } from '@/types/common'
import type { QueueItem } from '@/lib/upload-queue'
import type { SubmissionDetail } from '@/types/submissions'

import { BaseStrip } from './base-status'
import { neteaseTime } from './form-model'
import { abandoned, afterApproval, sendNote } from './send-model'
import { SendPanel } from './send-panel'
import { hasProblems, problemSummary, submitProblems } from './submit-check'
import { FilesPanel } from './submission-files'
import { FormPanel } from './submission-form'
import { CONFLICT_TEXT, useFormDraft, type FormDraft } from './use-form-draft'
import {
  ACTION_LABEL,
  MAX_NOTE,
  actionsOf,
  charCount,
  clampChars,
  deleteOnePlan,
  formatBytes,
  kindLabel,
  listingStatusLabel,
  noteLabel,
  noteRule,
  platformLabel,
  REVIEW_LABEL,
  reviewRound,
  stateTag,
  type ActionKey,
} from './upload-model'
import { useUploads, type Uploads } from './use-uploads'

/*
 * 一份提交 /uploads/:id：一页兼做编辑、只读和审批，按服务端给的 can 决定哪些能动（前端不自己推规则）。
 *
 * - 页头：作品名、状态、种类、账号 · 平台、组件（更新）、提交人、各时刻、审批人；操作只显示 can 里有的：提交审批、撤回、
 *   退回、批准、撤销，已撤销的（can.delete）有删除（确认后回列表）。批准走身份确认；退回要写原因；撤销按 can.cancel_needs_note 要不要写原因。都带上 revision，
 *   409 revision_conflict 时提示「内容已变，已重新载入」并重新取。提交审批前有没保存的资料先保存。
 * - 平时不常驻「还差……」：点「提交审批」时才看服务端的 blockers，有的话不提交，把问题标在对应的框和上传位上、滚到第一处，
 *   按钮旁一句只列名目的汇总（submit-check.ts）；服务端回 409 submission_incomplete 时重新取详情、照样标出来。
 * - 被退回的提交，退回意见放在页头下面最显眼的地方。
 * - 资料、文件两块；审批的人看到的就是只读、全部摊开的样子。已批准之后上面多一块「发往网易」（send-panel.tsx）；已传到网易、
 *   有 works.operate 的人在它下面还有「作品操作」（提审、撤回提审，pages/works/work-panel.tsx）。
 * - 有没保存的资料、在传的文件时退出这一页：先给动作（保存并退出 / 不保存 / 取消；继续上传 / 取消上传并退出）。
 */

function Meta({ term, children }: { term: string; children: React.ReactNode }) {
  return (
    <span className="flex min-w-0 items-baseline gap-1.5">
      <span className="text-ink3">{term}</span>
      <span className="min-w-0 text-ink2 tabular-nums">{children}</span>
    </span>
  )
}

/** 退回、批准、撤销时写意见的对话框。 */
function NoteDialog({
  action,
  detail,
  pending,
  error,
  onConfirm,
  onCancel,
}: {
  action: ActionKey | null
  detail: SubmissionDetail
  pending: boolean
  error: string | null
  onConfirm: (note: string) => void
  onCancel: () => void
}) {
  const noteId = useId()
  const [note, setNote] = useState('')
  const [shownFor, setShownFor] = useState<ActionKey | null>(null)
  if (action !== shownFor) {
    setShownFor(action)
    setNote('')
  }
  const rule = action ? noteRule(action, detail.can) : 'none'
  const missing = rule === 'required' && note.trim() === ''
  const name = detail.title || `#${detail.id}`
  // 标题就是动作加对象；只有撤销写出不可恢复的后果
  const consequence = action === 'cancel' ? '之后不能再改、不能再提交审批。' : ''
  return (
    <Dialog open={action !== null} onOpenChange={(open) => !open && !pending && onCancel()}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>{action ? `${ACTION_LABEL[action]}「${name}」` : ''}</DialogTitle>
          {consequence && <DialogDescription>{consequence}</DialogDescription>}
        </DialogHeader>
        <form
          noValidate
          onSubmit={(event) => {
            event.preventDefault()
            if (!missing && !pending) onConfirm(note.trim())
          }}
        >
          <DialogBody className="flex flex-col gap-1.5">
            <div className="flex items-baseline justify-between gap-3">
              <Label htmlFor={noteId}>{action ? noteLabel(action, rule) : ''}</Label>
              <span className="text-xs text-ink3 tabular-nums">{`${charCount(note)}/${MAX_NOTE}`}</span>
            </div>
            <Textarea id={noteId} rows={4} value={note} autoFocus onChange={(event) => setNote(clampChars(event.target.value, MAX_NOTE))} className="text-lg sm:text-base" />
            <FormError className="[&>p]:mt-2 [&>p]:mb-0" message={error} />
          </DialogBody>
          <DialogFooter>
            <Button onClick={onCancel} disabled={pending}>
              取消
            </Button>
            <Button type="submit" variant={action === 'cancel' || action === 'return' ? 'danger' : 'primary'} loading={pending} disabled={missing}>
              {action ? ACTION_LABEL[action] : ''}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

/**
 * 操作失败时页面上的提交可能已经过时的几种：提交审批还差东西（409 submission_incomplete）、批准前核对出内容摘要变了
 * （content_changed）、文件不在了（file_missing）、文件变了（file_changed）、状态已经不对（bad_state）。
 */
const STALE_CODES: ReadonlySet<string> = new Set(['submission_incomplete', 'content_changed', 'file_missing', 'file_changed', 'bad_state'])

function Actions({ detail, draft, summary, onCheck }: { detail: SubmissionDetail; draft: FormDraft; summary: string; onCheck: () => void }) {
  const refresh = useRefreshSubmission(detail.id)
  const [dialog, setDialog] = useState<ActionKey | null>(null)
  const [dialogError, setDialogError] = useState<string | null>(null)
  const mutation = useSubmissionAction(detail.id, {
    onError: (error) => {
      // 提交审批时服务端说还差（别处改过之类）：重新取详情，照点按钮时那样标出来，不贴服务端的整段说明
      if (isApiError(error) && error.code === 'submission_incomplete') {
        void refresh().then(onCheck)
        return
      }
      if (isApiError(error) && error.code === 'revision_conflict') {
        toast.error(CONFLICT_TEXT)
        setDialog(null)
        void refresh()
        return
      }
      // 还差东西、批准前核对出内容或文件变了、状态已经不对：说明照服务端的，页面重新取
      if (isApiError(error) && STALE_CODES.has(error.code)) void refresh()
      if (dialog) setDialogError(errorMessage(error, '操作失败'))
      else toast.error(errorMessage(error, '操作失败'))
    },
  })
  const [savingFirst, setSavingFirst] = useState(false)
  const navigate = useNavigate()
  const [deleting, setDeleting] = useState(false)
  const [deleteError, setDeleteError] = useState<string | null>(null)
  const remove = useDeleteSubmission({ onError: (e) => setDeleteError(errorMessage(e, '删除失败')) })
  const actions = actionsOf(detail.can)
  if (actions.length === 0 && !detail.can.delete) return null
  const busy = mutation.isPending || savingFirst || draft.saving
  const deletePlan = deleteOnePlan(detail)

  const run = (action: ActionKey, revision: number, note?: string) =>
    mutation.mutate(
      { action, revision, note },
      {
        onSuccess: () => {
          setDialog(null)
          toast.success(`已${ACTION_LABEL[action]}`)
        },
      },
    )

  const click = async (action: ActionKey) => {
    setDialogError(null)
    if (noteRule(action, detail.can) !== 'none') {
      setDialog(action)
      return
    }
    if (action === 'submit') {
      // 提交审批前先把没保存的资料存了（顺带清掉正文里不再引用的插图），再看服务端说的还差什么：有就标出来、不提交
      let current = detail
      if (detail.can.edit) {
        setSavingFirst(true)
        const saved = await draft.save()
        setSavingFirst(false)
        if (!saved) return
        current = saved
      }
      if (current.blockers.length > 0) {
        onCheck()
        return
      }
      run(action, current.revision)
      return
    }
    run(action, detail.revision)
  }

  return (
    <>
      {summary && (
        <output className="text-xs text-bad">{summary}</output>
      )}
      {actions.map((action) => (
        <Button
          key={action}
          size="sm"
          variant={action === 'submit' || action === 'approve' ? 'primary' : action === 'cancel' || action === 'return' ? 'danger' : 'default'}
          loading={busy && mutation.variables?.action === action && dialog === null}
          disabled={busy}
          onClick={() => void click(action)}
        >
          {ACTION_LABEL[action]}
        </Button>
      ))}
      {detail.can.delete && (
        <Button size="sm" variant="danger" onClick={() => setDeleting(true)}>
          删除
        </Button>
      )}
      {detail.can.delete && (
        <ConfirmDialog
          open={deleting}
          title={deletePlan.title}
          consequence={deletePlan.consequence}
          confirmLabel="删除"
          danger
          pending={remove.isPending}
          error={deleteError}
          onCancel={() => {
            setDeleting(false)
            setDeleteError(null)
          }}
          onConfirm={() =>
            remove.mutate(detail.id, {
              onSuccess: () => {
                toast.success(`已删除 #${detail.id}`)
                void navigate('/uploads', { replace: true })
              },
            })
          }
        />
      )}
      <NoteDialog
        action={dialog}
        detail={detail}
        pending={mutation.isPending}
        error={dialogError}
        onCancel={() => setDialog(null)}
        onConfirm={(note) => {
          if (dialog) run(dialog, detail.revision, note)
        }}
      />
    </>
  )
}

/** 审批意见：退回时最显眼（红），批准、审批人撤销时写在页头下面；改了再提交的，上一轮的退回意见照常列着、不标红。 */
function ReviewNote({ detail, now }: { detail: SubmissionDetail; now: UnixSeconds }) {
  if (!detail.review_note) return null
  const round = reviewRound(detail) ?? 'current'
  const returned = round === 'returned'
  const label = REVIEW_LABEL[round].note
  return (
    <section
      aria-label={label}
      className={cn('flex flex-col gap-1 rounded-lg border px-(--panel-x) py-2.5', returned ? 'border-bad/40 bg-badbg' : 'border-line bg-surf')}
    >
      <div className="flex flex-wrap items-baseline gap-x-2 text-xs">
        <span className={cn('font-medium', returned ? 'text-bad' : 'text-ink2')}>{label}</span>
        <span className="text-ink3 tabular-nums">
          {detail.reviewer_deleted ? DELETED_ACCOUNT : detail.reviewer_name}
          {detail.reviewed_at && (
            <>
              {(detail.reviewer_deleted || detail.reviewer_name) && ' · '}
              <Stamp at={detail.reviewed_at} now={now} />
            </>
          )}
        </span>
      </div>
      <p className={cn('text-sm whitespace-pre-wrap', returned ? 'text-bad' : 'text-ink')}>{detail.review_note}</p>
    </section>
  )
}

/** 示例数据模式下的开关：断网（演示重试、中断和继续）。只在开发服务器上。 */
function SampleToggle({ on, label, onClick }: { on: boolean; label: string; onClick: () => void }) {
  return (
    <button
      type="button"
      aria-pressed={on}
      onClick={onClick}
      className={cn('rounded-sm border px-1.5 py-0.5', on ? 'border-brandhov bg-brand text-brandink' : 'border-line2 bg-surf text-ink2 hover:bg-hover')}
    >
      {label}
    </button>
  )
}

function SampleSwitch() {
  const [control] = useState(sampleUploadSwitch)
  const [offline, setOffline] = useState(() => control?.offline() ?? false)
  const [slow, setSlow] = useState(() => control?.slow() ?? false)
  if (!control) return null
  return (
    <div className="flex flex-wrap items-center gap-1.5 text-xs text-ink3">
      <span>示例</span>
      <SampleToggle
        on={offline}
        label="断网"
        onClick={() => {
          control.setOffline(!offline)
          setOffline(!offline)
        }}
      />
      <SampleToggle
        on={slow}
        label="慢线路"
        onClick={() => {
          control.setSlow(!slow)
          setSlow(!slow)
        }}
      />
    </div>
  )
}

/** 退出确认里一个在传、排队的文件的进度（数据）：在传的是百分比和字节数，排队的是第几个。 */
function uploadProgress(item: QueueItem): string {
  if (item.state === 'queued') return item.position === null ? '排队' : `排队第 ${item.position} 个`
  const p = item.progress
  const percent = p.total > 0 ? Math.min(100, Math.floor((p.sent / p.total) * 100)) : 0
  return `${percent}% · ${formatBytes(p.sent)} / ${formatBytes(p.total)}`
}

/**
 * 有没保存的资料、在传的文件时退出这一页（应用内跳转）：给动作，不写劝告。
 * - 只有没保存的修改：「未保存的修改」——保存并退出（保存失败就留下，错误照常显示在表单上）、不保存、取消；
 * - 有文件在传、排队：「上传未完成」——正文只列文件名和进度；继续上传（留下）、取消上传并退出（有没保存的修改时同时不保存）。
 *   退出时组件卸载，队列全部取消（use-uploads）。
 * 关标签页、刷新用浏览器自己的提示（改不了文字），只在有没保存的修改或在传时触发。
 */
function LeaveGuard({ draft, uploads }: { draft: FormDraft; uploads: Uploads }) {
  const dirty = draft.dirty
  const uploading = uploads.busy
  const guarded = dirty || uploading
  const blocker = useBlocker(({ currentLocation, nextLocation }) => guarded && currentLocation.pathname !== nextLocation.pathname)
  const primaryRef = useRef<HTMLButtonElement>(null)
  const [saving, setSaving] = useState(false)
  const blocked = blocker.state === 'blocked'
  useEffect(() => {
    if (!guarded) return
    const warn = (event: BeforeUnloadEvent) => event.preventDefault()
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [guarded])
  // 对话框开着的时候传完了、也没有要存的了：照原来要去的地方走（「保存并退出」自己走，不在这里重复走）
  useEffect(() => {
    if (blocker.state === 'blocked' && !guarded && !saving) blocker.proceed()
  }, [guarded, saving, blocker])

  const saveAndExit = async () => {
    setSaving(true)
    const saved = await draft.save()
    if (blocker.state !== 'blocked') return
    if (saved) {
      blocker.proceed()
      return
    }
    // 保存失败：留在这一页，错误照常显示在表单上
    setSaving(false)
    blocker.reset()
  }
  const inFlight = uploads.items.filter((i) => i.state === 'queued' || i.state === 'active')

  return (
    <Dialog open={blocked} onOpenChange={(open) => !open && !saving && blocker.reset?.()}>
      <DialogContent initialFocus={primaryRef}>
        {uploading ? (
          <>
            <DialogHeader>
              <DialogTitle>上传未完成</DialogTitle>
            </DialogHeader>
            <DialogBody>
              <ul aria-label="正在上传的文件" className="flex flex-col gap-1.5 text-sm">
                {inFlight.map((item) => (
                  <li key={item.key} className="flex min-w-0 items-baseline justify-between gap-3">
                    <span className="min-w-0 truncate text-ink" title={item.name}>
                      {item.name}
                    </span>
                    <span className="shrink-0 text-xs text-ink3 tabular-nums">{uploadProgress(item)}</span>
                  </li>
                ))}
              </ul>
            </DialogBody>
            <DialogFooter>
              <Button variant="danger" onClick={() => blocker.proceed?.()}>
                {dirty ? '取消上传并退出，不保存修改' : '取消上传并退出'}
              </Button>
              <Button ref={primaryRef} variant="primary" onClick={() => blocker.reset?.()}>
                继续上传
              </Button>
            </DialogFooter>
          </>
        ) : (
          <>
            <DialogHeader>
              <DialogTitle>未保存的修改</DialogTitle>
            </DialogHeader>
            <DialogFooter>
              <Button onClick={() => blocker.reset?.()} disabled={saving}>
                取消
              </Button>
              <Button onClick={() => blocker.proceed?.()} disabled={saving}>
                不保存
              </Button>
              <Button ref={primaryRef} variant="primary" loading={saving} onClick={() => void saveAndExit()}>
                保存并退出
              </Button>
            </DialogFooter>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}

function SubmissionView({ id }: { id: number }) {
  const detail = useSuspenseQuery(submissionQuery(id)).data
  useDocumentTitle(`${detail.title || `#${detail.id}`} · 提交`)
  const draft = useFormDraft(detail)
  const uploads = useUploads(detail)
  const now = liveNowSeconds()
  const tag = stateTag(detail.state)
  // 点过「提交审批」、服务端说还差：照服务端此刻的 blockers 标出来（保存之后跟着更新，全改好了就没了）
  const [checked, setChecked] = useState(false)
  const [round, setRound] = useState(0)
  const found = checked && detail.can.submit ? submitProblems(detail) : null
  const problems = found && hasProblems(found) ? found : null
  const reveal = useEffectEvent(() => {
    const strip = document.querySelector<HTMLElement>('section[aria-label="网易上的现状"]')
    const first = document.querySelector<HTMLElement>('[data-problem="true"]')
    const unread = problems?.baseUnread ?? false
    const calm = window.matchMedia('(prefers-reduced-motion: reduce)').matches
    ;(first ?? (unread ? strip : null))?.scrollIntoView({ block: 'center', behavior: calm ? 'auto' : 'smooth' })
    // 现状还没读到：那一行本来就写着读取中、读取失败和「重新读取」，闪一下让人看到
    if (unread && strip && !calm) {
      const ring = getComputedStyle(document.documentElement).getPropertyValue('--color-acc').trim() || 'currentColor'
      strip.animate([{ boxShadow: `0 0 0 3px ${ring}` }, { boxShadow: '0 0 0 3px transparent' }], { duration: 1400, easing: 'ease-out' })
    }
  })
  useEffect(() => {
    if (round > 0) window.requestAnimationFrame(() => reveal())
  }, [round])
  const check = () => {
    setChecked(true)
    setRound((n) => n + 1)
  }
  // 框里现在的定价方式、是否原创：视频、授权证明的上传位跟着变
  const formNow = { price_type: draft.get('price_type'), is_original: draft.get('is_original'), sync_pc: draft.get('sync_pc') }
  return (
    <div>
      <PageHeader
        title={detail.title || <span className="text-ink3">未填作品名</span>}
        before={<span className="text-xl text-ink3 tabular-nums">#{detail.id}</span>}
        after={
          <>
            {/* 发送中轮询着：状态变了（发送中 → 已传到网易）闪一次 */}
            <ChangedValue signal={detail.state} kind="row">
              <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
            </ChangedValue>
            <Badge>{kindLabel(detail.kind)}</Badge>
            {sendNote(detail) && <span className="text-sm text-ink3">{sendNote(detail)}</span>}
          </>
        }
        actions={<Actions detail={detail} draft={draft} summary={problems ? problemSummary(problems) : ''} onCheck={check} />}
        meta={
          <>
            <Meta term="账号">{`${detail.account_label} · ${platformLabel(detail.platform)}`}</Meta>
            {detail.kind === 'update' && (
              <Meta term="组件">
                {detail.component_name || '—'}
                {detail.item_id && <code className="ml-1.5 font-mono text-xs text-ink3">{detail.item_id}</code>}
              </Meta>
            )}
            <Meta term="提交人">{detail.creator_deleted ? <DeletedRef>{DELETED_ACCOUNT}</DeletedRef> : detail.creator_name || '—'}</Meta>
            <Meta term="建于">
              <Stamp at={detail.created_at} now={now} />
            </Meta>
            {detail.submitted_at && (
              <Meta term="提交审批">
                <Stamp at={detail.submitted_at} now={now} />
              </Meta>
            )}
            {detail.reviewed_at && (
              <Meta term={REVIEW_LABEL[reviewRound(detail) ?? 'current'].meta}>
                {detail.reviewer_deleted ? <DeletedRef>{DELETED_ACCOUNT}</DeletedRef> : detail.reviewer_name || '—'}
                {' · '}
                <Stamp at={detail.reviewed_at} now={now} />
              </Meta>
            )}
            {detail.ended_at && (
              <Meta term="结束">
                <Stamp at={detail.ended_at} now={now} />
              </Meta>
            )}
            {detail.base?.item_status && (
              <Meta term="网易">{[listingStatusLabel(detail.base.item_status), detail.base.item_version ? `v${detail.base.item_version}` : ''].filter(Boolean).join(' · ')}</Meta>
            )}
            {detail.base && neteaseTime(detail.base.apply_review_time) !== null && (
              <Meta term="网易提审">
                <Stamp at={neteaseTime(detail.base.apply_review_time) ?? 0} now={now} />
              </Meta>
            )}
            <Meta term="最后改动">
              <Stamp at={detail.updated_at} now={now} />
            </Meta>
          </>
        }
      />
      <PageContent className="max-w-[90rem]">
        <ReviewNote detail={detail} now={now} />
        {(afterApproval(detail.state) || abandoned(detail)) && <SendPanel detail={detail} />}
        {detail.work && <WorkPanel listingId={detail.work.listing_id} submissionId={detail.id} suggestedMaster={detail.work.suggested_master} />}
        <BaseStrip detail={detail} now={now} />
        <div className="grid grid-cols-1 items-start gap-(--page-gap) xl:grid-cols-2">
          <FormPanel detail={detail} draft={draft} uploads={uploads} problems={problems} />
          <FilesPanel detail={detail} uploads={uploads} problems={problems} formNow={formNow} />
        </div>
        {import.meta.env.DEV && <SampleSwitch />}
      </PageContent>
      <LeaveGuard draft={draft} uploads={uploads} />
    </div>
  )
}

function DetailSkeleton() {
  return (
    <div aria-busy="true">
      <output className="sr-only">正在读取提交</output>
      <div className="flex flex-col gap-3 border-b border-line bg-surf px-(--page-x) py-4 shell:px-(--page-x-shell)">
        <Skeleton className="h-7 w-72" />
        <Skeleton className="h-4 w-[28rem] max-w-full" />
      </div>
      <PageContent className="max-w-[90rem]">
        <div className="grid grid-cols-1 gap-(--page-gap) xl:grid-cols-2">
          <Skeleton className="h-96 rounded-lg" />
          <Skeleton className="h-96 rounded-lg" />
        </div>
      </PageContent>
    </div>
  )
}

/** 一份提交（编辑、只读、审批）。没有这份时是「找不到」（接口的 404 由路由的错误边界接住）。 */
export function SubmissionPage() {
  const { submissionId } = useParams()
  const id = Number(submissionId)
  if (!Number.isSafeInteger(id) || id <= 0) return <NotFoundPage />
  return (
    <Suspense fallback={<DetailSkeleton />}>
      <SubmissionView key={id} id={id} />
    </Suspense>
  )
}
