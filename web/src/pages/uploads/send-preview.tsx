import { useQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { Check, Copy } from 'lucide-react'
import { useState } from 'react'
import type * as React from 'react'

import { errorMessage } from '@/api/http'
import { sendPreviewQuery } from '@/api/queries/submissions'
import { StateLine } from '@/components/app/empty-state'
import { StatusTag } from '@/components/app/status-tag'
import { Button } from '@/components/ui/button'
import { Dialog, DialogBody, DialogContent, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { formatDateTime } from '@/lib/format'
import { copyText } from '@/components/app/clipboard'
import type { SendPreview, SubmissionDetail } from '@/types/submissions'

import { blockLabel, bodyRows, fileTarget, plainValue, sendPhaseLabel, warningLabel } from './send-model'
import { formatBytes, roleLabel } from './upload-model'

/*
 * 发送预览（GET …/send/preview，不发任何请求）：要做什么，分块摆开——
 * 未核实的写法（置顶、不折叠：第一批真作品时人最要看的）；发送前检查挡住的、提示；要传的文件（用途 / 图位、文件名、大小、
 * 传到哪台主机、传了没有）；写作品的请求（方法、路径）和正文（按键列成表，长的折叠，回执写成「回执（已传 / 待传）」）；
 * 更新类另列去掉的键、改的键、审批之后网易那边变了的（会不会被这次盖掉）。正文能切到「上次发出去的」，也能看原始 JSON、复制。
 */

const BASE_FROM: Record<SendPreview['base_from'], string> = { none: '', snapshot: '合在审批时的现状上（真的发之前重读最新的）', latest: '合在发送时读到的最新详情上' }

function Section({ title, aside, children }: { title: string; aside?: React.ReactNode; children: React.ReactNode }) {
  return (
    <section aria-label={title} className="flex flex-col gap-1.5">
      <h3 className="flex flex-wrap items-baseline gap-x-2 text-sm font-semibold text-ink">
        {title}
        {aside && <span className="text-xs font-normal text-ink3">{aside}</span>}
      </h3>
      {children}
    </section>
  )
}

const th = 'px-2 py-1.5 text-left text-xs font-normal text-ink3'
const td = 'px-2 py-1.5 align-top'

function UnverifiedTable({ preview }: { preview: SendPreview }) {
  return (
    <div className="overflow-x-auto rounded-md border border-warn/40">
      <table className="w-full min-w-[40rem] text-sm">
        <thead className="bg-warnbg">
          <tr>
            <th className={cn(th, 'w-40')}>键</th>
            <th className={th}>怎么拼的</th>
            <th className={th}>依据</th>
            <th className={th}>真机上怎么看</th>
          </tr>
        </thead>
        <tbody>
          {preview.unverified.map((u) => (
            <tr key={u.key} className="border-t border-line">
              <th className={cn(td, 'text-left font-mono text-xs font-normal break-all text-ink')}>{u.key}</th>
              <td className={cn(td, 'text-ink')}>{u.how}</td>
              <td className={cn(td, 'text-ink2')}>{u.basis}</td>
              <td className={cn(td, 'text-ink2')}>{u.check}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

function FilesTable({ preview }: { preview: SendPreview }) {
  if (preview.files.length === 0) return <p className="text-sm text-ink3">没有要传的文件</p>
  return (
    <div className="overflow-x-auto rounded-md border border-line">
      <table className="w-full min-w-[36rem] text-sm">
        <thead className="bg-side">
          <tr>
            <th className={th}>用途</th>
            <th className={th}>文件名</th>
            <th className={cn(th, 'text-right')}>大小</th>
            <th className={th}>传到</th>
            <th className={th}>传了没有</th>
          </tr>
        </thead>
        <tbody>
          {preview.files.map((f) => (
            <tr key={f.file_id} className="border-t border-line">
              <td className={cn(td, 'whitespace-nowrap text-ink2')}>{f.slot === null ? roleLabel(f.role) : `${roleLabel(f.role)} ${f.slot}`}</td>
              <td className={cn(td, 'max-w-56 truncate text-ink')} title={f.name}>
                {f.name}
              </td>
              <td className={cn(td, 'text-right whitespace-nowrap text-ink2 tabular-nums')}>{formatBytes(f.size)}</td>
              <td className={cn(td, 'font-mono text-xs whitespace-nowrap text-ink2')}>{fileTarget(f)}</td>
              <td className={cn(td, 'whitespace-nowrap')}>
                {f.uploaded ? <StatusTag tone="ok">{f.uploaded_at ? `已传 · ${formatDateTime(f.uploaded_at)}` : '已传'}</StatusTag> : <StatusTag>待传</StatusTag>}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

/** 正文按键列成表：长的折叠；更新类改了的键标「改」。 */
function BodyTable({ body, changed }: { body: Record<string, unknown> | null; changed: readonly string[] }) {
  const rows = bodyRows(body)
  if (rows.length === 0) return null
  return (
    <div className="overflow-x-auto rounded-md border border-line">
      <table className="w-full min-w-[36rem] table-fixed text-sm">
        <thead className="bg-side">
          <tr>
            <th className={cn(th, 'w-44')}>键</th>
            <th className={th}>值</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => (
            <tr key={r.key} className="border-t border-line">
              <th className={cn(td, 'text-left font-normal')}>
                <span className="flex flex-wrap items-center gap-1">
                  <code className="font-mono text-xs break-all text-ink">{r.key}</code>
                  {changed.includes(r.key) && <span className="rounded-sm bg-warnbg px-1 text-2xs text-warn">改</span>}
                </span>
              </th>
              <td className={cn(td, 'min-w-0')}>
                {r.receipts.uploaded + r.receipts.pending > 0 && (
                  <span className="mb-1 flex flex-wrap gap-1">
                    {r.receipts.uploaded > 0 && <StatusTag tone="ok">{`回执 ${r.receipts.uploaded} 个已传`}</StatusTag>}
                    {r.receipts.pending > 0 && <StatusTag>{`回执 ${r.receipts.pending} 个待传`}</StatusTag>}
                  </span>
                )}
                {r.long ? (
                  <details className="motion-details group">
                    <summary className="cursor-pointer font-mono text-xs break-all text-ink2 select-none">{`${r.text.slice(0, 96)}…`}</summary>
                    <pre className="mt-1 font-mono text-xs break-all whitespace-pre-wrap text-ink">{r.text}</pre>
                  </details>
                ) : (
                  <code className="font-mono text-xs break-all whitespace-pre-wrap text-ink">{r.text === '' ? '""' : r.text}</code>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

function DriftTable({ preview }: { preview: SendPreview }) {
  return (
    <div className="overflow-x-auto rounded-md border border-line">
      <table className="w-full min-w-[36rem] table-fixed text-sm">
        <thead className="bg-side">
          <tr>
            <th className={cn(th, 'w-36')}>键</th>
            <th className={th}>审批时</th>
            <th className={th}>网易上最新的</th>
            <th className={cn(th, 'w-28')}>这次</th>
          </tr>
        </thead>
        <tbody>
          {preview.drifted.map((d) => (
            <tr key={d.key} className="border-t border-line">
              <th className={cn(td, 'text-left font-mono text-xs font-normal text-ink')}>{d.key}</th>
              <td className={cn(td, 'font-mono text-xs break-all text-ink2')}>{plainValue(d.snapshot)}</td>
              <td className={cn(td, 'font-mono text-xs break-all text-ink')}>{plainValue(d.latest)}</td>
              <td className={td}>{d.overwritten ? <StatusTag tone="warn">会盖掉</StatusTag> : <StatusTag>保留</StatusTag>}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}

function RawJson({ value }: { value: unknown }) {
  const text = JSON.stringify(value, null, 2)
  const [copied, setCopied] = useState(false)
  return (
    <div className="relative">
      <Button
        size="sm"
        className="absolute top-2 right-2"
        onClick={async (event) => setCopied(await copyText(text, event.currentTarget))}
      >
        {copied ? <Check aria-hidden className="size-4 text-ok" /> : <Copy aria-hidden className="size-4" />}
        {copied ? '已复制' : '复制'}
      </Button>
      <pre className="max-h-[60dvh] overflow-auto rounded-md border border-line bg-bg p-3 font-mono text-xs whitespace-pre-wrap text-ink select-all">{text}</pre>
    </div>
  )
}

type View = 'table' | 'json'
type Which = 'now' | 'sent'

function PreviewBody({ preview }: { preview: SendPreview }) {
  const [view, setView] = useState<View>('table')
  const [which, setWhich] = useState<Which>('now')
  const update = preview.kind === 'update'
  const body = which === 'sent' ? preview.sent_body : preview.body
  return (
    <div className="flex flex-col gap-4">
      {preview.unverified.length > 0 && (
        <Section title="未核实的写法" aside={`${preview.unverified.length} 处`}>
          <UnverifiedTable preview={preview} />
        </Section>
      )}
      {(preview.blockers.length > 0 || preview.warnings.length > 0) && (
        <ul className="flex flex-col gap-1 text-sm">
          {preview.blockers.map((b) => (
            <li key={b} className="flex flex-wrap items-baseline gap-2">
              <StatusTag tone="bad">{blockLabel(b)}</StatusTag>
              <span className="text-ink2">{preview.blocker_details[b]}</span>
            </li>
          ))}
          {preview.warnings.map((w) => (
            <li key={w} className="flex flex-wrap items-baseline gap-2">
              <StatusTag tone="warn">{warningLabel(w)}</StatusTag>
              <span className="text-ink2">{preview.warning_details[w]}</span>
            </li>
          ))}
        </ul>
      )}
      <Section
        title="文件"
        aside={[`${preview.files.filter((f) => f.uploaded).length} / ${preview.files.length} 已传`, preview.receipts_valid_until ? `回执在 ${formatDateTime(preview.receipts_valid_until)} 前有效` : ''].filter(Boolean).join(' · ')}
      >
        <FilesTable preview={preview} />
      </Section>
      <Section title="写作品" aside={update ? BASE_FROM[preview.base_from] : undefined}>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <code className="font-mono text-sm text-ink">{`${preview.method} ${preview.path}`}</code>
          <div className="flex flex-wrap items-center gap-2">
            {preview.sent_body && (
              <ToggleGroup<Which> aria-label="哪一份正文" size="sm" value={which} onValueChange={(v) => v && setWhich(v)}>
                <ToggleGroupItem value="now">这次</ToggleGroupItem>
                <ToggleGroupItem value="sent">上次发出去的</ToggleGroupItem>
              </ToggleGroup>
            )}
            <ToggleGroup<View> aria-label="正文的看法" size="sm" value={view} onValueChange={(v) => v && setView(v)}>
              <ToggleGroupItem value="table">表</ToggleGroupItem>
              <ToggleGroupItem value="json">原始 JSON</ToggleGroupItem>
            </ToggleGroup>
          </div>
        </div>
        {which === 'now' && preview.body === null && (
          <p role="alert" className="text-sm text-bad">
            {preview.body_error || '拼不出正文'}
          </p>
        )}
        {body !== null && (view === 'json' ? <RawJson value={body} /> : <BodyTable body={body} changed={which === 'now' ? preview.changed_keys : []} />)}
      </Section>
      {update && (preview.removed_keys.length > 0 || preview.changed_keys.length > 0) && (
        <dl className="grid grid-cols-[max-content_minmax(0,1fr)] gap-x-4 gap-y-1 text-sm">
          <dt className="text-ink3">改的键</dt>
          <dd className="font-mono text-xs break-words text-ink">{preview.changed_keys.join('、') || '—'}</dd>
          <dt className="text-ink3">去掉的键</dt>
          <dd className="font-mono text-xs break-words text-ink2">{preview.removed_keys.join('、') || '—'}</dd>
        </dl>
      )}
      {update && preview.drifted.length > 0 && (
        <Section title="审批后网易那边变了的" aside={`${preview.drifted.length} 项`}>
          <DriftTable preview={preview} />
        </Section>
      )}
    </div>
  )
}

export function SendPreviewDialog({ detail, open, onClose }: { detail: SubmissionDetail; open: boolean; onClose: () => void }) {
  const preview = useQuery({ ...sendPreviewQuery(detail.id, detail.revision), enabled: open })
  const phase = preview.data?.phase ? sendPhaseLabel(preview.data.phase) : ''
  return (
    <Dialog open={open} onOpenChange={(next) => !next && onClose()}>
      <DialogContent className="max-w-5xl">
        <DialogHeader>
          <DialogTitle>{`发送预览「${detail.title || `#${detail.id}`}」`}</DialogTitle>
          {preview.data && (
            <p className="flex flex-wrap items-center gap-2 text-xs text-ink3">
              <span>{preview.data.kind === 'new' ? '新建作品' : '更新作品'}</span>
              {phase && <StatusTag>{phase}</StatusTag>}
            </p>
          )}
        </DialogHeader>
        <DialogBody>
          {preview.isPending ? (
            <StateLine kind="loading">正在读取预览…</StateLine>
          ) : preview.isError ? (
            <StateLine
              kind="error"
              action={
                <Button size="sm" onClick={() => void preview.refetch()} loading={preview.isFetching}>
                  重试
                </Button>
              }
            >
              {errorMessage(preview.error, '读取失败')}
            </StateLine>
          ) : (
            <PreviewBody preview={preview.data} />
          )}
        </DialogBody>
      </DialogContent>
    </Dialog>
  )
}
