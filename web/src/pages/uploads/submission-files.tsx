import { cn } from 'cn'
import { useEffect, useRef, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { submissionFileUrl } from '@/api/endpoints/submissions'
import { errorMessage } from '@/api/http'
import { useDeleteSubmissionFile } from '@/api/queries/submissions'
import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { Panel, PanelHeader } from '@/components/app/panel'
import { StatusTag } from '@/components/app/status-tag'
import { AnimatedRow, AnimatedRows } from '@/components/motion/list'
import { useUserListChanges, type UserListChanges } from '@/components/motion/list-changes'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import type { QueueItem } from '@/lib/upload-queue'
import type { FileRole, SubmissionDetail, SubmissionFile, SubmissionPCOptions, SubmissionPCSlot, SubmissionSlot } from '@/types/submissions'

import {
  acceptOf,
  extensionsText,
  factsLine,
  fileAt,
  fileFacts,
  formatBytes,
  formatEta,
  formatSpeed,
  imagesOutsideSlots,
  isPreviewableImage,
  mismatchedImages,
  missingPcSlots,
  packageListCount,
  roleLabel,
  SLOT_GONE,
  sizeText,
  slotKey,
  slowText,
  waitText,
  type FileFacts,
} from './upload-model'
import { effectiveForm, pcSyncOn } from './form-model'
import { PreviewImage, PreviewVideo } from './preview-media'
import { proofRequired, proofShown, slotProblem, videoRequired, type SubmitProblems } from './submit-check'
import type { Uploads } from './use-uploads'

/*
 * 文件：每个位置一个上传位——资源包、视频、视频封面、授权证明；宣传图按服务端给的图位排，和图位尺寸不符的（image_slots）
 * 标在那个图位上。已有的宣传图图位不在配置里时照图位编号另外列出来：配置没读到、读失败时是全部（能换能删），配置读到了而
 * 图位已不在了的标出来、只能删。
 * 上传位空着时可以点选或拖进来；有文件时显示文件名、大小、关键信息和预览，能替换、删除（can.edit 时）。上传中显示进度、
 * 速度、剩余时间，能取消；断了停在「已中断」，能继续；服务端不收（422）时把原因写在上传位上。
 * 只读（审批的人）时全部摊开：图片能看原尺寸，视频能播，包能下载、包内文件直接列出来。
 * 同步生成电脑版开着时另有「电脑版宣传图」一组（按 options.pc.slots，和手机版的图位分开）：小图位成排，1082×300 那种单独一行；
 * 必填是平台推定的写「必填*」（悬停说明）；更新类的提交网易上已有的图沿用（不要求重传），旧图位只读列出。
 */

/** 等待中的倒计时每秒刷新一下。 */
function useTick(active: boolean) {
  const [, setTick] = useState(0)
  useEffect(() => {
    if (!active) return
    const timer = window.setInterval(() => setTick((t) => t + 1), 1000)
    return () => window.clearInterval(timer)
  }, [active])
}

function progressText(item: QueueItem): string {
  const p = item.progress
  if (item.state === 'queued') return `排队 · 第 ${item.position ?? 1} 个`
  // 停下了：线路太慢的写说明（要求、现在的速率），网络断的写「已中断」
  if (item.state === 'interrupted') return `${p.code === 'link_too_slow' && p.message ? p.message : '已中断'} · ${formatBytes(p.sent)} / ${formatBytes(p.total)}`
  switch (p.phase) {
    case 'creating':
      return '准备上传'
    case 'waiting':
      return [waitText(p.wait, Date.now()), slowText(p)].filter(Boolean).join(' · ')
    case 'completing':
      return '服务端检查中'
    default:
      return [`${formatBytes(p.sent)} / ${formatBytes(p.total)}`, formatSpeed(p.bytesPerSecond), formatEta(p.secondsLeft), slowText(p)].filter((s) => s && s !== '—').join(' · ')
  }
}

export function UploadProgress({ item, onCancel, onResume }: { item: QueueItem; onCancel: () => void; onResume: () => void }) {
  useTick(item.progress.phase === 'waiting')
  const p = item.progress
  const percent = p.total > 0 ? Math.min(100, Math.floor((p.sent / p.total) * 100)) : 0
  const interrupted = item.state === 'interrupted'
  return (
    <div className="flex min-w-0 flex-col gap-1.5">
      <div className="flex min-w-0 items-baseline justify-between gap-2 text-sm">
        <span className="truncate text-ink" title={item.name}>
          {item.name}
        </span>
        <span className="shrink-0 text-xs text-ink3 tabular-nums">{percent}%</span>
      </div>
      <progress
        aria-label={`上传 ${item.name}`}
        max={100}
        value={percent}
        className={cn(
          'h-1.5 w-full appearance-none overflow-hidden rounded-full bg-track [&::-moz-progress-bar]:rounded-full [&::-webkit-progress-bar]:bg-track [&::-webkit-progress-value]:rounded-full [&::-webkit-progress-value]:transition-[width] [&::-webkit-progress-value]:duration-300',
          interrupted ? '[&::-moz-progress-bar]:bg-warn [&::-webkit-progress-value]:bg-warn' : '[&::-moz-progress-bar]:bg-acc [&::-webkit-progress-value]:bg-acc',
        )}
      />
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className={cn('text-xs tabular-nums', interrupted ? 'text-warn' : 'text-ink3')}>{progressText(item)}</span>
        <span className="flex items-center gap-1.5">
          {interrupted && (
            <Button size="xs" onClick={onResume}>
              继续
            </Button>
          )}
          <Button size="xs" variant="ghost" onClick={onCancel}>
            取消
          </Button>
        </span>
      </div>
    </div>
  )
}

function PackageContents({ facts, open }: { facts: FileFacts; open: boolean }) {
  return (
    <div className="flex min-w-0 flex-col gap-2">
      {facts.manifests.length > 0 && (
        <ul className="flex flex-col gap-1 text-xs">
          {facts.manifests.map((m) => (
            <li key={`${m.path}-${m.uuid}`} title={m.path || undefined} className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5">
              <span className="font-medium text-ink">{m.name || 'manifest.json'}</span>
              {m.version && <span className="text-ink2 tabular-nums">v{m.version}</span>}
              {m.modules.map((t) => (
                <Badge key={t}>{t}</Badge>
              ))}
              {m.uuid && <code className="truncate font-mono text-2xs text-ink3">{m.uuid}</code>}
            </li>
          ))}
        </ul>
      )}
      {facts.files.length > 0 && (
        <details open={open} className="motion-details group min-w-0 rounded-md border border-line">
          <summary className="flex cursor-pointer items-center justify-between gap-2 px-2.5 py-1.5 text-xs text-ink2 select-none hover:bg-hover">
            <span>包内文件</span>
            <span className="tabular-nums text-ink3">
              {packageListCount(facts)}
            </span>
          </summary>
          <div className="relative max-h-72 overflow-y-auto border-t border-line">
            <table className="w-full text-xs">
              <caption className="sr-only">包内文件</caption>
              <tbody>
                {facts.files.map((f) => (
                  <tr key={f.path} className="border-b border-line last:border-b-0">
                    <td className="max-w-0 truncate px-2.5 py-1 font-mono text-ink2" title={f.path}>
                      {f.path}
                    </td>
                    <td className="w-20 px-2.5 py-1 text-right text-ink3 tabular-nums">{formatBytes(f.size)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </details>
      )}
    </div>
  )
}

function FilePreview({ file, submissionId, posterUrl, expanded }: { file: SubmissionFile; submissionId: number; posterUrl?: string; expanded: boolean }) {
  const url = submissionFileUrl(submissionId, file.id)
  const facts = fileFacts(file.meta)
  if (file.purged_at !== null) return null
  if (file.role === 'video') {
    return <PreviewVideo key={file.id} src={url} poster={posterUrl || undefined} className="aspect-video w-full rounded-md border border-line bg-black object-contain" />
  }
  if (file.role === 'package') return <PackageContents facts={facts} open={expanded} />
  if (isPreviewableImage(file) && url) {
    return (
      <PreviewImage
        key={file.id}
        src={url}
        loading="lazy"
        width={facts.width ?? undefined}
        height={facts.height ?? undefined}
        link={{ label: `${file.name}，原尺寸`, className: 'block min-w-0 rounded-md border border-line bg-track' }}
        className={cn('mx-auto block h-auto max-w-full object-contain', expanded ? 'max-h-96' : 'max-h-44')}
      />
    )
  }
  return null
}

/** 网易上的现状在这个位置上的东西（更新类的提交）：图、视频、资源包。 */
type Current =
  | { kind: 'image'; url: string | null }
  | { kind: 'video'; url: string | null; cover: string | null; size: number }
  | { kind: 'package'; packages: { name: string; size: number }[] }

/** 现状的图、视频：直接用网易的地址（取不到时写一句，版面不塌）；资源包写文件名和大小。 */
function CurrentView({ current, compact }: { current: Current; compact: boolean }) {
  if (current.kind === 'package') {
    return (
      <ul className="flex flex-col gap-0.5 text-sm">
        {current.packages.map((p) => (
          <li key={p.name} className="flex min-w-0 items-baseline justify-between gap-3">
            <span className="truncate text-ink" title={p.name}>
              {p.name}
            </span>
            <span className="shrink-0 text-xs text-ink3 tabular-nums">{formatBytes(p.size)}</span>
          </li>
        ))}
      </ul>
    )
  }
  const box = 'flex min-h-16 items-center justify-center rounded-md border border-dashed border-line2 px-3 text-xs text-ink3'
  if (current.kind === 'video') {
    return current.url ? (
      <PreviewVideo src={current.url} poster={current.cover ?? undefined} unavailable="现状的视频取不到" className="aspect-video w-full rounded-md border border-line bg-black object-contain" />
    ) : (
      <span className={cn(box, 'aspect-video')}>现状的视频取不到</span>
    )
  }
  return current.url ? (
    <PreviewImage
      src={current.url}
      loading="lazy"
      unavailable="现状的图取不到"
      fallbackClassName="min-h-16"
      link={{ label: '现状的图，原尺寸', className: 'block min-w-0 rounded-md border border-line bg-track' }}
      className={cn('mx-auto block h-auto max-w-full object-contain', compact ? 'max-h-32' : 'max-h-44')}
    />
  ) : (
    <span className={box}>现状的图取不到</span>
  )
}

/** 现状和这次并排（换了的）；只有现状时单独一块，标「现状」。 */
function WithCurrent({ current, children }: { current: Current; children: React.ReactNode }) {
  const label = <span className="text-2xs text-ink3">现状</span>
  if (current.kind === 'package') {
    return (
      <div className="flex flex-col gap-2">
        <div className="flex flex-col gap-1 rounded-md bg-track px-2.5 py-1.5">
          {label}
          <CurrentView current={current} compact />
        </div>
        {children}
      </div>
    )
  }
  return (
    <div className="grid grid-cols-2 gap-2">
      <figure className="flex min-w-0 flex-col gap-1">
        <figcaption>{label}</figcaption>
        <CurrentView current={current} compact />
      </figure>
      <figure className="flex min-w-0 flex-col gap-1">
        <figcaption className="text-2xs text-ink3">这次</figcaption>
        {children}
      </figure>
    </div>
  )
}

type SlotProps = {
  title: string
  spec: string
  /** 必填是平台推定的（网易的配置里没有必填标记）：写「必填*」，悬停说明。 */
  requiredInferred?: boolean
  /** 窄的格子（电脑版的小图位）：名字可以折行，规格写在名字下面。 */
  compact?: boolean
  /** 网易上的现状在这个位置上的东西（更新类的提交读到现状后）：没传新的时显示它（沿用），传了的并排对照。 */
  current?: Current | null
  /** 必填的图位（没有图时标成提醒色）。 */
  required?: boolean
  /** 现有的文件要换的原因（和图位尺寸不符、图位已不在配置里），标在文件上面。 */
  mark?: string | null
  /** 能不能替换（图位已不在配置里的只能删：服务端不收这个图位的新图）。 */
  replaceable?: boolean
  /** 点过「提交审批」时这个位置有问题（必填的没上传、图不符）：上传位标红。 */
  problem?: boolean
  fileRole: FileRole
  slot: number | null
  file: SubmissionFile | undefined
  submissionId: number
  posterUrl?: string
  editable: boolean
  uploads: Uploads
  onDelete: (file: SubmissionFile) => void
  /** 亲手传上来的文件进场高亮一次，亲手删掉的淡出收起（useUserListChanges）。 */
  changes: UserListChanges<number>
  className?: string
}

/** 必填的小标：推定的写「必填*」，悬停、聚焦时说明。 */
function RequiredBadge({ filled, inferred }: { filled: boolean; inferred: boolean }) {
  const badge = <Badge tone={filled ? 'neutral' : 'warn'}>{inferred ? '必填*' : '必填'}</Badge>
  if (!inferred) return badge
  return (
    <Tooltip>
      <TooltipTrigger render={<button type="button" aria-label="必填（推定）" className="inline-flex rounded-sm" />}>{badge}</TooltipTrigger>
      <TooltipContent>网易未标注，按惯例推定</TooltipContent>
    </Tooltip>
  )
}

function FileSlot({
  title,
  spec,
  requiredInferred = false,
  compact = false,
  required = false,
  current = null,
  mark = null,
  replaceable = true,
  problem = false,
  fileRole: role,
  slot,
  file,
  submissionId,
  posterUrl,
  editable,
  uploads,
  onDelete,
  changes,
  className,
}: SlotProps) {
  const key = slotKey(role, slot)
  const item = uploads.items.find((i) => i.key === key)
  const localError = uploads.localErrors[key]
  const inputRef = useRef<HTMLInputElement>(null)
  const [over, setOver] = useState(false)
  const pick = () => inputRef.current?.click()
  const take = (picked: File | undefined) => {
    // 传完的那一个在详情里出现之前就记下，进场时高亮
    if (picked) uploads.start(key, role, slot, picked, (uploaded) => changes.expectAdded(uploaded.id))
  }
  const running = item !== undefined && (item.state === 'queued' || item.state === 'active' || item.state === 'interrupted')
  const failed = item !== undefined && (item.state === 'rejected' || item.state === 'failed')
  const reason = failed ? (item.progress.message ?? '上传失败') : (localError ?? null)
  const canDrop = editable && !running

  return (
    <section
      aria-label={title}
      data-problem={problem && !running ? true : undefined}
      className={cn('flex min-w-0 flex-col gap-2 rounded-md border p-3', problem && !running ? 'border-bad' : 'border-line', className)}
    >
      {compact ? (
        <div className="flex min-w-0 flex-col gap-0.5">
          <span className="flex min-w-0 flex-wrap items-baseline gap-x-1.5 gap-y-0.5">
            <h3 className="text-sm font-medium break-words text-ink">{title}</h3>
            {required && <RequiredBadge filled={file !== undefined} inferred={requiredInferred} />}
          </span>
          <span className="text-xs text-ink3 tabular-nums">{spec}</span>
        </div>
      ) : (
        <div className="flex min-w-0 items-baseline justify-between gap-2">
          <span className="flex shrink-0 items-baseline gap-1.5">
            <h3 className="text-sm font-medium whitespace-nowrap text-ink">{title}</h3>
            {required && <RequiredBadge filled={file !== undefined} inferred={requiredInferred} />}
          </span>
          <span className="truncate text-xs text-ink3 tabular-nums">{spec}</span>
        </div>
      )}

      {reason && (
        <div role="alert" className="flex items-start justify-between gap-2 rounded-md bg-badbg px-2.5 py-1.5 text-sm text-bad">
          <span className="min-w-0 break-words">
            {failed && <span className="mr-1.5 text-xs opacity-80">{item.name}</span>}
            {reason}
          </span>
          <button type="button" className="shrink-0 text-xs underline-offset-2 hover:underline" onClick={() => uploads.dismiss(key)}>
            关闭
          </button>
        </div>
      )}

      {running && <UploadProgress item={item} onCancel={() => uploads.cancel(key)} onResume={() => uploads.resume(key)} />}

      <AnimatedRows removed={changes.removed}>
        {!running && file && (
          <AnimatedRow as="div" key={file.id} rowKey={file.id} fresh={changes.isFresh(file.id)} className="flex flex-col gap-2 rounded-sm">
            {mark && <p className="rounded-md bg-warnbg px-2.5 py-1.5 text-sm text-warn">{mark}</p>}
            {current ? (
              <WithCurrent current={current}>
                <FilePreview file={file} submissionId={submissionId} posterUrl={posterUrl} expanded={!editable} />
              </WithCurrent>
            ) : (
              <FilePreview file={file} submissionId={submissionId} posterUrl={posterUrl} expanded={!editable} />
            )}
            <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-3 gap-y-1.5">
              <div className="flex min-w-0 flex-col">
                <span className="truncate text-sm text-ink" title={file.name}>
                  {file.name}
                </span>
                <span className="text-xs text-ink3 tabular-nums">{[formatBytes(file.size), factsLine(role, fileFacts(file.meta))].filter(Boolean).join(' · ')}</span>
              </div>
              <span className="flex items-center gap-1.5">
                {file.purged_at !== null ? (
                  <StatusTag tone="neutral">已清理</StatusTag>
                ) : (
                  (role === 'package' || role === 'proof') && (
                    <a href={submissionFileUrl(submissionId, file.id, { download: true })} download={file.name} className="text-link text-sm">
                      下载
                    </a>
                  )
                )}
                {editable && (
                  <>
                    {replaceable && (
                      <Button size="xs" onClick={pick}>
                        替换
                      </Button>
                    )}
                    <Button size="xs" variant="danger" onClick={() => onDelete(file)}>
                      删除
                    </Button>
                  </>
                )}
              </span>
            </div>
          </AnimatedRow>
        )}
      </AnimatedRows>

      {!running && !file && current && (
        <>
          <div className="flex flex-col gap-1">
            <span className="text-2xs text-ink3">现状</span>
            <CurrentView current={current} compact={false} />
          </div>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-xs text-ink3">没换，沿用现状</span>
            {editable && (
              <Button size="xs" onClick={pick}>
                替换
              </Button>
            )}
          </div>
        </>
      )}

      {!running && !file && !current &&
        (editable ? (
          <button
            type="button"
            onClick={pick}
            onDragOver={(event) => {
              if (!canDrop) return
              event.preventDefault()
              setOver(true)
            }}
            onDragLeave={() => setOver(false)}
            onDrop={(event) => {
              if (!canDrop) return
              event.preventDefault()
              setOver(false)
              take(event.dataTransfer.files[0])
            }}
            className={cn(
              'flex min-h-20 w-full flex-col items-center justify-center gap-0.5 rounded-md border border-dashed px-3 text-sm text-ink2 transition-colors duration-(--dur-fast) hover:bg-hover',
              over ? 'border-acc bg-sel' : problem ? 'border-bad' : 'border-line2',
            )}
          >
            <span>选择文件或拖到这里</span>
            <span className="text-xs text-ink3">{extensionsText(role)}</span>
          </button>
        ) : (
          <p className="text-sm text-ink3">—</p>
        ))}

      {editable && (
        <input
          ref={inputRef}
          type="file"
          accept={acceptOf(role)}
          className="hidden"
          tabIndex={-1}
          aria-hidden
          onChange={(event) => {
            take(event.target.files?.[0])
            event.target.value = ''
          }}
        />
      )}
    </section>
  )
}

const sizeSpec = (limit: number) => (limit > 0 ? `≤ ${formatBytes(limit)}` : '')

/** 电脑版图位的格子宽度：1082×300 那种单独一行，400 宽的两个一排，小图位三个一排（窄屏两个）。 */
function pcSpan(s: Pick<SubmissionPCSlot, 'width'>): string {
  if (s.width >= 1000) return 'col-span-6'
  if (s.width >= 400) return 'col-span-6 sm:col-span-3'
  return 'col-span-3 sm:col-span-2'
}

/** 排的先后：小图位在前，再是单独一行的，最后是 400 宽的（各自按编号）。 */
function pcOrder(s: Pick<SubmissionPCSlot, 'width' | 'id'>): number {
  const band = s.width >= 1000 ? 1 : s.width >= 400 ? 2 : 0
  return band * 100_000 + s.id
}

const PC_STATUS: Record<'pending' | 'failed', { tone: 'neutral' | 'warn'; label: string }> = {
  pending: { tone: 'neutral', label: '电脑版图位配置未读到' },
  failed: { tone: 'warn', label: '电脑版图位配置读取失败' },
}

type CommonSlotProps = Pick<SlotProps, 'submissionId' | 'editable' | 'uploads' | 'onDelete' | 'changes'>

/**
 * 电脑版宣传图（同步生成电脑版开着时）：按电脑版的图位画；和图位尺寸不符的（pc_image_slots）标在那个图位上；更新类的提交
 * 网易上已有的图沿用、能换（有 version 的），旧图位（version 为 0、或不在现行配置里）只读列出。
 */
function PcImages({ detail, pc, common, bad }: { detail: SubmissionDetail; pc: SubmissionPCOptions; common: CommonSlotProps; bad: (key: string) => boolean }) {
  const { files } = detail
  const ready = pc.status === 'ready'
  const tag = pc.status === 'ready' ? null : PC_STATUS[pc.status]
  const update = detail.kind === 'update'
  const base = update && detail.base?.fetched_at !== null && detail.base?.fetched_at !== undefined ? detail.base : null
  const pcBase = base?.pc_images ?? []
  const mismatches = ready && detail.blockers.includes('pc_image_slots') ? mismatchedImages(pc.slots, files, 'pc_image') : []
  const outside = imagesOutsideSlots(pc.slots, files, 'pc_image')
  // 必填：网易上已有图的（更新类）不算缺
  const lacking = new Set(missingPcSlots(pc.slots, files, base).map((s) => s.id))
  const current = (slot: number): Current | null => {
    const at = pcBase.find((x) => x.slot === slot && x.version > 0)
    return at ? { kind: 'image', url: at.url } : null
  }
  // 现状里有、现行配置里没有（version 为 0 或图位不在了）、这次也没传的：照编号只读列出
  const old = pcBase.filter((x) => (x.version === 0 || !pc.slots.some((s) => s.id === x.slot)) && !outside.some((f) => f.slot === x.slot))
  const slots = pc.slots.toSorted((a, b) => pcOrder(a) - pcOrder(b))
  return (
    <section aria-labelledby={`pc-slots-${detail.id}`} className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center gap-2">
        <h3 id={`pc-slots-${detail.id}`} className="text-sm font-medium text-ink">
          电脑版宣传图
        </h3>
        {tag && <StatusTag tone={tag.tone}>{tag.label}</StatusTag>}
      </div>
      {(slots.length > 0 || outside.length > 0 || old.length > 0) && (
        <div className="grid grid-cols-6 gap-3">
          {slots.map((s) => {
            const wrong = mismatches.find((m) => m.slot === s.id)
            const file = fileAt(files, 'pc_image', s.id)
            return (
              <FileSlot
                key={s.id}
                {...common}
                compact={s.width < 400}
                title={s.title}
                spec={`${s.width}×${s.height}`}
                required={s.required && (lacking.has(s.id) || file !== undefined)}
                requiredInferred={s.required_inferred}
                mark={wrong && `尺寸不符：${sizeText(wrong.width, wrong.height)}，应为 ${s.width}×${s.height}`}
                fileRole="pc_image"
                slot={s.id}
                file={file}
                current={current(s.id)}
                problem={bad(slotKey('pc_image', s.id))}
                className={pcSpan(s)}
              />
            )
          })}
          {outside.map((f) => (
            <FileSlot
              key={`outside-${f.slot}`}
              {...common}
              compact
              title={`图位 ${f.slot}`}
              spec=""
              mark={ready ? SLOT_GONE : null}
              replaceable={!ready}
              problem={bad(slotKey('pc_image', f.slot ?? -1))}
              fileRole="pc_image"
              slot={f.slot}
              file={f}
              className="col-span-3 sm:col-span-2"
            />
          ))}
          {old.map((x) => (
            <FileSlot
              key={`base-${x.slot}`}
              {...common}
              editable={false}
              compact
              title={`旧图位 ${x.slot}`}
              spec=""
              fileRole="pc_image"
              slot={x.slot}
              file={undefined}
              current={{ kind: 'image', url: x.url }}
              className="col-span-3 sm:col-span-2"
            />
          ))}
        </div>
      )}
    </section>
  )
}
const imageSpec = (s: SubmissionSlot) => `${s.width}×${s.height}`

/** 图位配置没读到时宣传图那一块的状态。 */
const SLOTS_STATUS: Record<'pending' | 'failed', { tone: 'neutral' | 'warn'; label: string }> = {
  pending: { tone: 'neutral', label: '图位配置未读到' },
  failed: { tone: 'warn', label: '图位配置读取失败' },
}

export function FilesPanel({
  detail,
  uploads,
  problems,
  formNow,
}: {
  detail: SubmissionDetail
  uploads: Uploads
  problems: SubmitProblems | null
  /** 框里现在的定价方式、是否原创、同步生成电脑版（视频、授权证明的必填和显示、电脑版宣传图跟着变）。 */
  formNow: { price_type: unknown; is_original: unknown; sync_pc: unknown }
}) {
  const editable = detail.can.edit
  const [deleting, setDeleting] = useState<SubmissionFile | null>(null)
  const [deleteError, setDeleteError] = useState<string | null>(null)
  const remove = useDeleteSubmissionFile(detail.id, { onError: (error) => setDeleteError(errorMessage(error, '删除失败')) })
  const { files, limits } = detail
  // 亲手传上来的文件高亮一次，亲手删掉的淡出收起
  const changes = useUserListChanges(files.map((f) => f.id), { removing: deleting?.id ?? null })
  const cover = fileAt(files, 'video_cover')
  const coverUrl = cover ? submissionFileUrl(detail.id, cover.id) : undefined
  const common = { submissionId: detail.id, editable, uploads, onDelete: (f: SubmissionFile) => setDeleting(f), changes }
  const ready = detail.slots_status === 'ready'
  const slotsTag = detail.slots_status === 'ready' ? null : SLOTS_STATUS[detail.slots_status]
  // 尺寸不符照服务端的 image_slots 标（只在草稿、已退回时查）
  const mismatches = ready && detail.blockers.includes('image_slots') ? mismatchedImages(detail.slots, files) : []
  const outside = imagesOutsideSlots(detail.slots, files)
  // 更新类的提交读到了网易现状：没传新的位置沿用现状，传了的并排对照
  const base = detail.base?.fetched_at !== null && detail.base?.fetched_at !== undefined ? detail.base : null
  const imageCurrent = (slot: number): Current | null => {
    const at = base?.images.find((x) => x.slot === slot)
    return at ? { kind: 'image', url: at.url } : null
  }
  const video = base?.video ?? null
  const videoCurrent: Current | null = video ? { kind: 'video', url: video.url, cover: video.cover, size: video.size } : null
  const coverCurrent: Current | null = video?.cover ? { kind: 'image', url: video.cover } : null
  const packageCurrent: Current | null = base && base.packages.length > 0 ? { kind: 'package', packages: base.packages } : null
  // 现状里有、图位配置里没有（或配置没读到）、这次也没传的图位：照编号列出来，只读
  const baseOnly = (base?.images ?? []).filter((x) => !detail.slots.some((s) => s.id === x.slot) && !outside.some((f) => f.slot === x.slot))
  // 视频和封面：钻石定价的新建作品必填，只传了一个时另一个也要；授权证明：非原创才显示、才要
  const needVideo = videoRequired(detail.kind, { price_type: typeof formNow.price_type === 'string' ? formNow.price_type : undefined }, files)
  const original = editable ? formNow.is_original : effectiveForm(detail).is_original
  const showProof = proofShown(detail, original)
  const bad = (key: string) => slotProblem(problems, key)
  const pc = detail.options.pc
  const pcOn = pc !== undefined && pcSyncOn(pc, editable ? formNow.sync_pc : effectiveForm(detail).sync_pc)

  return (
    <Panel>
      <PanelHeader
        title="文件"
        description={`${formatBytes(limits.used)} / ${formatBytes(limits.submission)}`}
        actions={uploads.busy ? <span className="tabular-nums">{`${uploads.items.filter((i) => i.state === 'queued' || i.state === 'active').length} 个在传`}</span> : undefined}
      />
      <div className="flex flex-col gap-4 p-(--panel-x)">
        <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
          <FileSlot
            {...common}
            title={roleLabel('package')}
            spec={sizeSpec(limits.files.package)}
            fileRole="package"
            slot={null}
            file={fileAt(files, 'package')}
            current={packageCurrent}
            required={detail.kind === 'new'}
            problem={bad('package')}
            className="md:col-span-2"
          />
          <FileSlot
            {...common}
            title={roleLabel('video')}
            spec={['16:9 · ≤ 90 秒', sizeSpec(limits.files.video)].join(' · ')}
            fileRole="video"
            slot={null}
            file={fileAt(files, 'video')}
            posterUrl={coverUrl}
            current={videoCurrent}
            required={needVideo.video}
            problem={bad('video')}
          />
          <FileSlot
            {...common}
            title={roleLabel('video_cover')}
            spec="992×558"
            fileRole="video_cover"
            slot={null}
            file={cover}
            current={coverCurrent}
            required={needVideo.cover}
            problem={bad('video_cover')}
          />
          {showProof && (
            <FileSlot
              {...common}
              title={roleLabel('proof')}
              spec={sizeSpec(limits.files.proof)}
              fileRole="proof"
              slot={null}
              file={fileAt(files, 'proof')}
              required={proofRequired(detail, original)}
              problem={bad('proof')}
            />
          )}
        </div>
        {(!ready || detail.slots.length > 0 || outside.length > 0 || baseOnly.length > 0) && (
          <section aria-labelledby={`slots-${detail.id}`} className="flex flex-col gap-2">
            <div className="flex flex-wrap items-center gap-2">
              <h3 id={`slots-${detail.id}`} className="text-sm font-medium text-ink">
                宣传图
              </h3>
              {slotsTag && <StatusTag tone={slotsTag.tone}>{slotsTag.label}</StatusTag>}
            </div>
            {(detail.slots.length > 0 || outside.length > 0 || baseOnly.length > 0) && (
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                {detail.slots.map((s) => {
                  const wrong = mismatches.find((m) => m.slot === s.id)
                  return (
                    <FileSlot
                      key={s.id}
                      {...common}
                      title={s.title}
                      spec={imageSpec(s)}
                      // 必填只管新建作品（更新不查）
                      required={detail.kind === 'new' && s.required}
                      mark={wrong && `尺寸不符：${sizeText(wrong.width, wrong.height)}，应为 ${imageSpec(s)}`}
                      fileRole="image"
                      slot={s.id}
                      file={fileAt(files, 'image', s.id)}
                      current={imageCurrent(s.id)}
                      problem={bad(slotKey('image', s.id))}
                    />
                  )
                })}
                {/* 不在图位配置里的已有宣传图：配置没读到时是全部（能换能删），读到了而图位已不在了的只能删 */}
                {outside.map((f) => (
                  <FileSlot
                    key={`outside-${f.slot}`}
                    {...common}
                    title={`图位 ${f.slot}`}
                    spec=""
                    mark={ready ? SLOT_GONE : null}
                    replaceable={!ready}
                    problem={bad(slotKey('image', f.slot ?? -1))}
                    fileRole="image"
                    slot={f.slot}
                    file={f}
                    current={f.slot === null ? null : imageCurrent(f.slot)}
                  />
                ))}
                {baseOnly.map((x) => (
                  <FileSlot
                    key={`base-${x.slot}`}
                    {...common}
                    editable={false}
                    title={`图位 ${x.slot}`}
                    spec=""
                    fileRole="image"
                    slot={x.slot}
                    file={undefined}
                    current={{ kind: 'image', url: x.url }}
                  />
                ))}
              </div>
            )}
          </section>
        )}
        {pc && pcOn && <PcImages detail={detail} pc={pc} common={common} bad={bad} />}
      </div>
      <ConfirmDialog
        open={deleting !== null}
        title="删除文件"
        consequence={deleting ? `删除${roleLabel(deleting.role)}「${deleting.name}」。` : ''}
        confirmLabel="删除"
        danger
        pending={remove.isPending}
        error={deleteError}
        onCancel={() => {
          setDeleting(null)
          setDeleteError(null)
        }}
        onConfirm={() => {
          if (!deleting) return
          setDeleteError(null)
          remove.mutate(deleting.id, {
            onSuccess: () => {
              toast.success('已删除')
              setDeleting(null)
            },
          })
        }}
      />
    </Panel>
  )
}
