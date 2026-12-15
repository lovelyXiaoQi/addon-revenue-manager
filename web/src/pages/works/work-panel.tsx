import { keepPreviousData, useQuery, useQueryClient } from '@tanstack/react-query'
import { cn } from 'cn'
import { createContext, use, useEffect, useId, useRef, useState } from 'react'
import { useLocation } from 'react-router'
import type * as React from 'react'
import { toast } from 'sonner'

import { serverNowSeconds } from '@/api/endpoints/submissions'
import { errorMessage, isApiError } from '@/api/http'
import { submissionKeys } from '@/api/queries/submissions'
import { attachPreviewQuery, lifecyclePreviewQuery, pricePreviewQuery, selfTestPreviewQuery, useWork, useWorkOperation, useWorkStep, workKeys, workPreviewQuery, type WorkStep } from '@/api/queries/works'
import { useAccess } from '@/app/access'
import { DatePicker } from '@/components/app/date-picker'
import { DeletedRef } from '@/components/app/deleted-ref'
import { StateLine } from '@/components/app/empty-state'
import { Panel, PanelHeader } from '@/components/app/panel'
import { InsideControl, Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { Button } from '@/components/ui/button'
import { Dialog, DialogBody, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'
import { dayOf } from '@/lib/bjtime'
import { dayShortcuts } from '@/lib/calendar'
import { DELETED_ACCOUNT } from '@/lib/deleted'
import { WorkPicker } from '@/pages/uploads/dlc-fields'
import { countdownText, neteaseErrorLines } from '@/pages/uploads/send-model'
import type { UnixSeconds } from '@/types/common'
import type { SlaveRef, WorkBlocker, WorkLifecycleKind, WorkOperation, WorkOperationKind, WorkPreview, WorkPreviewWork, WorkPrice, WorkSlaveEntry, WorkUnverified, WorkView } from '@/types/works'

import {
  KIND_LABEL,
  LIFECYCLE_KINDS,
  MAX_NOTE,
  SELF_TEST_HINT,
  appointCheck,
  appointRange,
  appointShort,
  blockLabel,
  blockersFor,
  canConfirmNow,
  canResolveNow,
  confirmPriceOk,
  confirmWait,
  defaultAppoint,
  diamondText,
  entryRows,
  relatedLabel,
  relatedValue,
  errorLabel,
  errorStage,
  isActive,
  isLifecycle,
  isSelfTesting,
  isOpen,
  kindLabel,
  missingOf,
  NAME_CHANGED_TEXT,
  netStatusLabel,
  noteProblem,
  opErrorLabel,
  opKindLabel,
  notDoneWait,
  offersAttach,
  outcomeTag,
  priceShift,
  priceText,
  queueUnverified,
  queueWords,
  rankShift,
  realStatusLabel,
  relevantKinds,
  reviewTimeOf,
  selfTestBlocked,
  statusText,
  slaveRows,
  tailOf,
  workStateTag,
  type SlaveRow,
} from './work-model'
import { ReviewSection } from './work-review'

/*
 * 作品操作的面板（提交详情「发往网易」下面、组件页「发布」里每个手机版上架项各一块）：网易上的状态、最近一次提审的时刻、
 * 已挂的主包、已预约的时刻、动作（只摆此刻状态下说得通的：未提审的给提审、删除作品，审核中的给撤回提审，审核通过的给上架、
 * 预约上架，有预约的给取消预约；说得通但被挡住的按钮灰着、下面摆原因的短词和那一句；其余的收在「其余操作」里）、最近一次操作
 * （各状态怎么摆见 OpCard）、更早的操作（能展开看发出去的正文和网易的回复，「更多」往前翻）。在网易删掉了的只摆「作品已在网易
 * 删除」，不给任何动作。
 * 上架、预约上架、取消预约、删除作品：预览读网易（作品列表、这件作品的详情，慢）→ 读到的作品 → 确认；删除是危险色、要输入作品名。
 * 改价（已上架、钻石定价）：预览读网易 → 现价 → 从相邻的档里选一档 → 改价的规矩 → 人自己输入新价的钻石数 → 确认；记录写「300 → 600 钻」。
 * 网易状态下面是「审核」一块（work-review.tsx：最近一轮、意见、之前各轮、刷新）。
 * 预约的时刻是北京时间的墙上时间，不经过浏览器的时区。
 * 挂到主包：选主包 → 预览（会读网易，慢）→ 主包现有的副包名单、要发的名单（原样 + 末尾自己）、未核实的三条 → 确认。写完主包名下
 * 原有的副包少了（slaves_missing）用危险色摆在最上面，列出少了的和写之前的整份名单，不给任何自动补救的按钮。
 * 写法都没在真机核实过：发起前先预览（未核实的写法置顶），发起、确认排队、定结论要身份确认；排队中、发送中每 2 秒重取这次操作。
 * 没有 works.operate 的人不显示；接口 403 时静默。
 */

/** 每秒刷新一次的「现在」（服务端的时钟）：「没生效」的倒计时用。 */
function useNow(active: boolean): UnixSeconds {
  const [now, setNow] = useState(serverNowSeconds)
  useEffect(() => {
    if (!active) return
    const timer = window.setInterval(() => setNow(serverNowSeconds()), 1000)
    return () => window.clearInterval(timer)
  }, [active])
  return active ? now : serverNowSeconds()
}

/** 停一会儿才变的值（预览跟着审核备注重取，不用每个字都取一次）。 */
function useSettled<T>(value: T, ms: number): T {
  const [settled, setSettled] = useState(value)
  useEffect(() => {
    const timer = window.setTimeout(() => setSettled(value), ms)
    return () => window.clearTimeout(timer)
  }, [value, ms])
  return settled
}

/** 提审时刻：网易给的 UTC 原文换成北京时间；没有时「—」。 */
function ReviewTime({ text, now }: { text: string; now: UnixSeconds }) {
  const t = reviewTimeOf(text)
  return t === null ? <span>—</span> : <Stamp at={t} now={now} />
}

function Fact({ term, children }: { term: string; children: React.ReactNode }) {
  return (
    <div className="flex min-w-0 items-baseline gap-2">
      <dt className="shrink-0 text-sm text-ink3">{term}</dt>
      <dd className="min-w-0 text-sm break-words text-ink">{children}</dd>
    </div>
  )
}

/** 不能做的原因：短词 + 那一句。labelOf 换掉某些短词（自测中的提审、删除作品说「自测中：先取消自测」）。 */
function Blockers({ list, className, labelOf = blockLabel }: { list: readonly WorkBlocker[]; className?: string; labelOf?: (code: string) => string }) {
  return (
    <ul className={cn('flex flex-col gap-1', className)}>
      {list.map((b, i) => (
        <li key={`${b.code}-${i}`} className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5">
          <StatusTag tone="bad">{labelOf(b.code)}</StatusTag>
          <span className="min-w-0 text-xs break-words text-ink2">{b.detail}</span>
        </li>
      ))}
    </ul>
  )
}

/** 未核实的写法（置顶，不折叠）。 */
function Unverified({ list }: { list: readonly WorkUnverified[] }) {
  if (list.length === 0) return null
  return (
    <section aria-label="未核实的写法" className="flex flex-col gap-1.5 rounded-md border border-warn/40 bg-warnbg/40 px-3 py-2">
      <h3 className="text-sm font-semibold text-ink">{`未核实的写法 · ${list.length} 处`}</h3>
      <dl className="flex flex-col gap-2">
        {list.map((u) => (
          <div key={u.key} className="flex min-w-0 flex-col gap-0.5">
            <dt className="font-mono text-xs break-all text-ink">{u.key}</dt>
            <dd className="text-sm break-words text-ink">{u.how}</dd>
            <dd className="text-xs break-words text-ink3">{`依据：${u.basis}`}</dd>
            <dd className="text-xs break-words text-ink2">{`真机上怎么看：${u.check}`}</dd>
          </div>
        ))}
      </dl>
    </section>
  )
}

/** 网易的回复：status、msg 原文，errors 按「字段 → 文案」。 */
function NeteaseReply({ op }: { op: WorkOperation }) {
  const lines = neteaseErrorLines(op.netease_errors)
  if (!op.netease_status && !op.netease_msg && lines.length === 0 && op.http_status === null) return null
  return (
    <section aria-label="网易的回复" className={cn('flex flex-col gap-1 rounded-md border px-3 py-2', op.state === 'rejected' ? 'border-bad/30 bg-badbg/40' : 'border-line')}>
      <p className="flex flex-wrap items-baseline gap-x-3 text-sm">
        <span className="text-xs text-ink3">网易的回复</span>
        {op.http_status !== null && <span className="text-xs text-ink3 tabular-nums">{`HTTP ${op.http_status}`}</span>}
        {op.netease_status && <code className="font-mono text-ink">{op.netease_status}</code>}
        {op.netease_msg && <span className="text-ink">{op.netease_msg}</span>}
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
  )
}

/** 发出去的正文（最近一次）。 */
function RequestBody({ op }: { op: WorkOperation }) {
  return (
    <div className="flex flex-col gap-1">
      <code className="font-mono text-xs break-all text-ink2">{`${op.method} ${op.path}`}</code>
      {op.request === null ? (
        <span className="text-xs text-ink3">没发过</span>
      ) : (
        <pre className="max-h-80 overflow-auto rounded-md border border-line bg-bg px-2.5 py-1.5 font-mono text-xs break-all whitespace-pre-wrap text-ink">{JSON.stringify(op.request, null, 2)}</pre>
      )}
    </div>
  )
}

/** 一件作品：名字和编号后几位（没有名字时整串编号）。 */
function WorkRef({ name, id, className }: { name: string; id: string; className?: string }) {
  if (!name) return <code className={cn('font-mono text-xs break-all', className)}>{id}</code>
  return (
    <span className={cn('inline-flex min-w-0 items-baseline gap-1.5', className)}>
      <span className="truncate">{name}</span>
      <code className="shrink-0 font-mono text-xs text-ink3" title={id}>
        {tailOf(id)}
      </code>
    </span>
  )
}

/** 主包的名字（操作里没记的，比如还没读主包就停下的，从主包候选、已挂的主包里补）。 */
const MasterNames = createContext<ReadonlyMap<string, string>>(new Map())

function MasterOf({ op, className }: { op: WorkOperation; className?: string }) {
  const names = use(MasterNames)
  return <WorkRef name={op.master_name || names.get(op.master_item_id) || ''} id={op.master_item_id} className={className} />
}

/** 主包名下的名单（预览里的、写之前的）：序号、名字、编号后几位、状态或「列表里没有」；自己那一项、少了的另标。 */
function SlaveList({ rows, gone }: { rows: readonly SlaveRow[]; gone?: ReadonlySet<string> }) {
  if (rows.length === 0) return null
  return (
    <ol className="flex flex-col divide-y divide-line rounded-md border border-line">
      {rows.map((r, i) => (
        <li key={r.item_id} className={cn('flex min-w-0 items-center gap-2.5 px-2.5 py-1.5 text-sm', r.self && 'bg-sel', gone?.has(r.item_id) && 'bg-badbg/60')}>
          <span className="w-4 shrink-0 text-right text-xs text-ink3 tabular-nums">{i + 1}</span>
          <span className="min-w-0 flex-1 truncate text-ink">{r.item_name || r.item_id}</span>
          <code className="shrink-0 font-mono text-xs text-ink3" title={r.item_id}>
            {tailOf(r.item_id)}
          </code>
          <span className="flex w-28 shrink-0 justify-end">
            {gone?.has(r.item_id) ? (
              <StatusTag tone="bad">少了</StatusTag>
            ) : r.self ? (
              <StatusTag tone="ok">这件 · 新加</StatusTag>
            ) : r.in_list === false && r.other_account ? (
              <StatusTag>{`${r.other_account} 的作品`}</StatusTag>
            ) : r.in_list === false ? (
              <StatusTag tone="warn">列表里没有</StatusTag>
            ) : r.status ? (
              <span className="text-xs text-ink2">{netStatusLabel(r.status)}</span>
            ) : null}
          </span>
        </li>
      ))}
    </ol>
  )
}

const refRows = entryRows

/** 挂到主包之后主包名下原有的副包少了：危险色、最醒目；少了的、写之前的整份名单；没有自动补救。 */
function SlavesMissing({ op }: { op: WorkOperation }) {
  const missing = missingOf(op)
  if (op.kind !== 'attach_master' || missing.length === 0) return null
  const gone = new Set(missing.map((m) => m.item_id))
  return (
    <section aria-label="主包名下的副包少了" className="flex flex-col gap-2 rounded-md border-2 border-bad bg-badbg px-3 py-2.5">
      <p className="text-md font-semibold text-bad">{`主包「${op.master_name || op.master_item_id}」名下原有的副包少了 ${missing.length} 个`}</p>
      <ul className="flex flex-col gap-0.5">
        {missing.map((m) => (
          <li key={m.item_id} className="flex min-w-0 items-baseline gap-2 text-sm font-medium text-bad">
            <WorkRef name={m.item_name} id={m.item_id} />
          </li>
        ))}
      </ul>
      <p className="text-sm text-ink">在网易开发者平台的网页上把少了的逐个挂回。</p>
      {op.list_before.length > 0 && (
        <div className="flex flex-col gap-1">
          <span className="text-xs text-ink2">{`写之前的名单 · ${op.list_before.length} 项`}</span>
          <SlaveList rows={refRows(op.list_before)} gone={gone} />
        </div>
      )}
    </section>
  )
}

/** 「有 N 件副包缺失」：危险色，点开看是哪几件（平台挂过的主包，那次少了原有的副包、定结论时放行过，之后还没看到它们回来）。 */
export function MissingTag({ missing }: { missing: readonly WorkSlaveEntry[] }) {
  return (
    <details className="motion-details group inline-block align-baseline">
      <summary className="inline-flex cursor-pointer list-none select-none">
        <StatusTag tone="bad">{`有 ${missing.length} 件副包缺失`}</StatusTag>
      </summary>
      <div className="mt-1.5 min-w-64">
        <SlaveList rows={refRows(missing)} />
      </div>
    </details>
  )
}

/** 名单里原有的、写之前就不在作品列表里的（已删作品的残留）不在了：不是危险色，一条说明、能展开看是哪几项。 */
function ResidueDropped({ op }: { op: WorkOperation }) {
  const list = op.residue_dropped
  if (op.kind !== 'attach_master' || list.length === 0) return null
  return (
    <details className="motion-details group text-sm">
      <summary className="cursor-pointer text-ink2 select-none">{`名单里原有的 ${list.length} 项（写之前就不在作品列表里）不在了`}</summary>
      <div className="mt-1.5">
        <SlaveList rows={refRows(list)} />
      </div>
    </details>
  )
}

/**
 * 写完 / 核对时主包或原有副包变了的：哪一件（主包 / 副包）、哪一项、之前 → 之后。警示色；只有主包的版本号变了（每项 minor，
 * related_changed_version_only）用平常色——挂副包时网易本来就可能让它涨，核对后可以直接定成生效。minor 的项在警示色的块里也是平常色。
 */
function RelatedChanged({ op, now }: { op: WorkOperation; now: UnixSeconds }) {
  const list = op.related_changed
  if (op.kind !== 'attach_master' || list.length === 0) return null
  const value = (key: string, v: string) => (key === 'apply_review_time' && v !== '' ? <ReviewTime text={v} now={now} /> : relatedValue(key, v))
  const minorOnly = op.related_changed_version_only
  return (
    <section aria-label="主包或原有副包变了" className={cn('flex flex-col gap-1.5 rounded-md border px-3 py-2', minorOnly ? 'border-line' : 'border-warn/50 bg-warnbg/50')}>
      <p className={cn('text-sm font-medium', minorOnly ? 'text-ink' : 'text-warn')}>{minorOnly ? '只有主包的版本号变了' : `写完之后主包或原有副包变了 ${list.length} 项`}</p>
      <ul className="flex flex-col gap-1">
        {list.map((c) => {
          const l = relatedLabel(c)
          return (
            <li key={`${c.item_id}-${c.key}`} className={cn('flex min-w-0 flex-wrap items-baseline gap-x-2.5 gap-y-0.5 text-sm', c.minor && !minorOnly && 'text-ink2')}>
              <StatusTag>{l.role}</StatusTag>
              <WorkRef name={c.item_name} id={c.item_id} className="text-ink" />
              <span className="text-ink3">{l.key}</span>
              <span className="text-ink tabular-nums">
                {value(c.key, c.before)} → {value(c.key, c.after)}
              </span>
            </li>
          )
        })}
      </ul>
    </section>
  )
}

/** 上架、预约上架、取消预约、删除作品的要点：预约的时刻、原来的预约、删除的作品名、写之前的上架情况。 */
function LifecycleFacts({ op }: { op: WorkOperation }) {
  return (
    <>
      {op.kind === 'appoint_online' && <Fact term="预约">{op.appoint_time ? <span className="tabular-nums">{appointShort(op.appoint_time)}</span> : '—'}</Fact>}
      {op.kind === 'cancel_appoint' && op.appoint_online_time_before && (
        <Fact term="原预约">
          <span className="tabular-nums">{appointShort(op.appoint_online_time_before)}</span>
        </Fact>
      )}
      {op.kind === 'delete' && op.confirm_name && <Fact term="作品名">{op.confirm_name}</Fact>}
      {op.item_real_status_before !== null && <Fact term="写之前">{realStatusLabel(op.item_real_status_before)}</Fact>}
    </>
  )
}

/** 定价的一格：「600 钻 · 档位 1」。 */
function PriceCell({ p }: { p: WorkPrice | null }) {
  if (!p) return <span className="text-ink3">（没读到）</span>
  return (
    <span className="tabular-nums">
      {diamondText(p)}
      <span className="ml-1.5 text-xs text-ink3">{`档位 ${p.price_rank}`}</span>
    </span>
  )
}

/** 改价：读到的定价和发出去的不一样（price_mismatch）：发出去的、读到的、写之前的。 */
function PriceMismatch({ op }: { op: WorkOperation }) {
  if (op.error_code !== 'price_mismatch') return null
  return (
    <section aria-label="读到的定价不是发出去的" className="flex flex-col gap-1 rounded-md border border-warn/50 bg-warnbg/50 px-3 py-2">
      <p className="text-sm font-medium text-warn">读到的定价不是发出去的</p>
      <dl className="grid grid-cols-[max-content_minmax(0,1fr)] gap-x-4 gap-y-0.5 text-sm">
        <dt className="text-ink3">发出去的</dt>
        <dd className="text-ink">
          <PriceCell p={op.price_new} />
        </dd>
        <dt className="text-ink3">读到的</dt>
        <dd className="font-medium text-ink">
          <PriceCell p={op.check?.price ?? op.price_after} />
        </dd>
        <dt className="text-ink3">写之前</dt>
        <dd className="text-ink">
          <PriceCell p={op.price_before} />
        </dd>
      </dl>
      {op.reason && <p className="text-xs break-words text-ink2">{op.reason}</p>}
    </section>
  )
}

/** 改价后作品状态变了（status_changed）：警示色。 */
function StatusChanged({ op }: { op: WorkOperation }) {
  if (!op.status_changed) return null
  return (
    <p className="flex flex-wrap items-baseline gap-x-2.5 gap-y-1 rounded-md border-2 border-warn bg-warnbg/60 px-3 py-2 text-sm">
      <span className="font-semibold text-warn">改价后作品状态变了</span>
      <span className="text-ink tabular-nums">{`${netStatusLabel(op.status_before)} → ${netStatusLabel(op.status_after || op.check?.status || '')}`}</span>
    </p>
  )
}

/** 改价的要点：「300 → 600 钻」和档位；读到的和发出去的不一样时另写读到的。 */
function PriceFacts({ op }: { op: WorkOperation }) {
  const read = op.check?.price ?? op.price_after
  const differs = read !== null && op.price_new !== null && (read.price !== op.price_new.price || read.price_rank !== op.price_new.price_rank || read.price_type !== op.price_new.price_type)
  return (
    <>
      <Fact term="定价">
        <span className="tabular-nums">{priceShift(op.price_before, op.price_new)}</span>
        {op.price_new && <span className="ml-1.5 text-xs text-ink3 tabular-nums">{rankShift(op.price_before, op.price_new)}</span>}
      </Fact>
      {differs && op.error_code !== 'price_mismatch' && (
        <Fact term="读到">
          <PriceCell p={read} />
        </Fact>
      )}
    </>
  )
}

/** 取消预约之后网易把它直接上架了（unexpected_online）：警示色。 */
function UnexpectedOnline({ op }: { op: WorkOperation }) {
  if (op.error_code !== 'unexpected_online') return null
  return (
    <section aria-label="取消预约后作品已上架" className="flex flex-col gap-1 rounded-md border-2 border-warn bg-warnbg/60 px-3 py-2">
      <p className="text-sm font-semibold text-warn">取消预约后作品已上架：到网易开发者平台核对</p>
      <p className="text-sm text-ink tabular-nums">{`${netStatusLabel(op.status_before)} → ${netStatusLabel(op.status_after || op.check?.status || '')}`}</p>
      {op.reason && <p className="text-xs break-words text-ink2">{op.reason}</p>}
    </section>
  )
}

/** 预约成功但网易记的时刻不是发出去的那一刻（appoint_time_mismatch）：发出去的、读到的。 */
function AppointMismatch({ op }: { op: WorkOperation }) {
  if (op.error_code !== 'appoint_time_mismatch') return null
  const read = op.appoint_online_time_after
  return (
    <section aria-label="网易记的预约时刻不一样" className="flex flex-col gap-1 rounded-md border border-warn/50 bg-warnbg/50 px-3 py-2">
      <p className="text-sm font-medium text-warn">网易记的预约时刻和发出去的不一样</p>
      <dl className="grid grid-cols-[max-content_minmax(0,1fr)] gap-x-4 gap-y-0.5 text-sm">
        <dt className="text-ink3">发出去的</dt>
        <dd className="font-mono text-ink tabular-nums">{op.appoint_time || '—'}</dd>
        <dt className="text-ink3">读到的</dt>
        <dd className="font-mono text-ink tabular-nums">{read || '（没读到）'}</dd>
      </dl>
      {op.reason && <p className="text-xs break-words text-ink2">{op.reason}</p>}
    </section>
  )
}

/** 发起人：账号已删除时弱化写。 */
function Starter({ op }: { op: WorkOperation }) {
  if (op.started_by_deleted) return <DeletedRef>{DELETED_ACCOUNT}</DeletedRef>
  return <>{op.started_by_name || (op.started_by === null ? '—' : `#${op.started_by}`)}</>
}

/** 一次操作的一行头：种类、状态、发起人、时刻。 */
function OpHead({ op, now }: { op: WorkOperation; now: UnixSeconds }) {
  const tag = workStateTag(op.state)
  return (
    <span className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1 text-sm">
      <span className="font-medium text-ink">{opKindLabel(op)}</span>
      {op.kind === 'attach_master' && op.master_item_id && <MasterOf op={op} className="text-ink2" />}
      {op.kind === 'self_test' && op.self_test_mode && <span className="text-ink2">{op.self_test_mode}</span>}
      {op.kind === 'appoint_online' && op.appoint_time && <span className="text-ink2 tabular-nums">{appointShort(op.appoint_time)}</span>}
      {op.kind === 'change_price' && op.price_new && <span className="text-ink2 tabular-nums">{priceShift(op.price_before, op.price_new)}</span>}
      {op.kind === 'delete' && op.confirm_name && <span className="min-w-0 truncate text-ink2">{`「${op.confirm_name}」`}</span>}
      <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
      {op.check_apply && <StatusTag>带确认</StatusTag>}
      {op.submission_id !== null && <span className="text-xs text-ink3">{`提交 #${op.submission_id}`}</span>}
      <span className="text-xs text-ink3">
        <Starter op={op} /> · <Stamp at={op.created_at} now={now} />
      </span>
    </span>
  )
}

/** 各状态的内容（不含动作）。 */
function OpBody({ op, now }: { op: WorkOperation; now: UnixSeconds }) {
  const stopped = [errorStage(op.error_code), op.error_code === 'related_changed' && op.related_changed_version_only ? '主包的版本号变了' : op.error_code ? opErrorLabel(op.error_code) : '']
    .filter(Boolean)
    .join(' · ')
  const attach = op.kind === 'attach_master'
  const life = isLifecycle(op.kind)
  const selfTest = op.kind === 'self_test' || op.kind === 'cancel_self_test'
  const price = op.kind === 'change_price'
  // 这几种的说明摆在自己那一块里
  const own = op.error_code === 'unexpected_online' || op.error_code === 'appoint_time_mismatch' || op.error_code === 'price_mismatch'
  return (
    <div className="flex flex-col gap-2">
      {op.note && <p className="text-sm break-words text-ink2">{`审核备注：${op.note}`}</p>}
      {(op.state === 'done' || op.state === 'not_done') && (
        <dl className="flex flex-wrap gap-x-6 gap-y-1">
          {attach ? (
            <Fact term="主包">
              <MasterOf op={op} />
            </Fact>
          ) : life ? (
            <>
              <LifecycleFacts op={op} />
              {!(op.kind === 'delete' && op.state === 'done') && <Fact term="状态">{`${netStatusLabel(op.status_before)} → ${netStatusLabel(op.status_after || op.check?.status || '')}`}</Fact>}
            </>
          ) : selfTest ? (
            <>
              {op.kind === 'self_test' && op.self_test_mode && <Fact term="方式">{op.self_test_mode}</Fact>}
              <Fact term="状态">{`${netStatusLabel(op.status_before)} → ${netStatusLabel(op.status_after || op.check?.status || '')}`}</Fact>
            </>
          ) : price ? (
            <PriceFacts op={op} />
          ) : (
            <>
              <Fact term="状态">{`${netStatusLabel(op.status_before)} → ${netStatusLabel(op.status_after || op.check?.status || '')}`}</Fact>
              <Fact term="提审时刻">
                <ReviewTime text={op.apply_review_time_after || op.check?.apply_review_time || ''} now={now} />
              </Fact>
            </>
          )}
          {attach && op.error_code === 'already_attached' && <Fact term="没发">{errorLabel(op.error_code)}</Fact>}
          {op.resolved_from && <Fact term="定结论前">{errorLabel(op.resolved_from)}</Fact>}
          {op.resolved_at !== null && (
            <Fact term="定结论">
              {op.resolved_by_deleted ? <DeletedRef>{DELETED_ACCOUNT}</DeletedRef> : op.resolved_by_name}
              {' · '}
              <Stamp at={op.resolved_at} now={now} />
            </Fact>
          )}
          {op.confirmed_at !== null && (
            <Fact term="确认排队">
              {op.confirmed_by_deleted ? <DeletedRef>{DELETED_ACCOUNT}</DeletedRef> : op.confirmed_by_name}
              {' · '}
              <Stamp at={op.confirmed_at} now={now} />
            </Fact>
          )}
        </dl>
      )}
      {(op.state === 'failed' || op.state === 'unknown' || op.state === 'rejected' || op.state === 'queue_confirm') && (
        <dl className="flex flex-wrap gap-x-6 gap-y-1">
          {attach && op.master_item_id && (
            <Fact term="主包">
              <MasterOf op={op} />
            </Fact>
          )}
          {life && <LifecycleFacts op={op} />}
          {price && op.error_code !== 'price_mismatch' && <PriceFacts op={op} />}
          {op.kind === 'self_test' && op.self_test_mode && <Fact term="方式">{op.self_test_mode}</Fact>}
          {stopped && <Fact term="停在">{stopped}</Fact>}
          {op.http_status !== null && <Fact term="HTTP">{op.http_status}</Fact>}
          {op.state === 'queue_confirm' && <Fact term="排队">{op.queue_length ?? '—'}</Fact>}
          {op.confirmed_at !== null && (
            <Fact term="确认排队">
              {op.confirmed_by_deleted ? <DeletedRef>{DELETED_ACCOUNT}</DeletedRef> : op.confirmed_by_name}
              {' · '}
              <Stamp at={op.confirmed_at} now={now} />
            </Fact>
          )}
          <Fact term="写">{`${op.attempts} 次`}</Fact>
        </dl>
      )}
      {op.kind === 'delete' && op.error_code === 'name_changed' && op.state === 'failed' && <p className="text-sm font-medium text-bad">{NAME_CHANGED_TEXT}</p>}
      {op.reason && op.state !== 'done' && op.state !== 'not_done' && !own && !(attach && (missingOf(op).length > 0 || op.related_changed.length > 0)) && (
        <p className={cn('text-sm break-words', op.error_code === 'name_changed' ? 'text-ink2' : 'text-ink')}>{op.reason}</p>
      )}
      {(op.state === 'rejected' || op.state === 'failed' || op.error_code === 'rejected_unverified') && <NeteaseReply op={op} />}
      {op.error_code === 'rejected_unverified' && <p className="text-sm text-ink">被拒之后没读到主包，核对一次。</p>}
      <UnexpectedOnline op={op} />
      <AppointMismatch op={op} />
      <PriceMismatch op={op} />
      <StatusChanged op={op} />
      <RelatedChanged op={op} now={now} />
      <ResidueDropped op={op} />
      {op.check && (
        <section aria-label="核对结果" className="flex flex-col gap-1 rounded-md border border-line px-3 py-2">
          <p className="flex flex-wrap items-baseline gap-x-3 gap-y-1 text-sm">
            <span className="text-xs text-ink3">
              核对 · <Stamp at={op.check.checked_at} now={now} />
            </span>
            <StatusTag tone={outcomeTag(op.check.outcome).tone}>{outcomeTag(op.check.outcome).label}</StatusTag>
            <span className="text-ink2">{`状态 ${netStatusLabel(op.check.status)}`}</span>
            {!attach && !life && !selfTest && !price && (
              <span className="text-ink2">
                提审时刻 <ReviewTime text={op.check.apply_review_time} now={now} />
              </span>
            )}
            {price && op.check.price && (
              <span className="text-ink2">
                定价 <PriceCell p={op.check.price} />
              </span>
            )}
          </p>
          {op.check.reason && <p className="text-xs break-words text-ink2">{op.check.reason}</p>}
        </section>
      )}
      {attach && op.list_before.length > 0 && missingOf(op).length === 0 && op.residue_dropped.length === 0 && (
        <details className="motion-details group">
          <summary className="cursor-pointer text-xs text-ink3 select-none">{`写之前主包名下 ${op.list_before.length} 个副包`}</summary>
          <div className="mt-1.5">
            <SlaveList rows={refRows(op.list_before)} />
          </div>
        </details>
      )}
    </div>
  )
}

/** 更早的一次：一行，展开看正文、网易的回复、各状态的内容。 */
function OpRow({ op, now, target }: { op: WorkOperation; now: UnixSeconds; target: boolean }) {
  return (
    <li id={`work-op-${op.id}`} className={cn('scroll-mt-16 border-t border-line', target && 'bg-sel')}>
      <details className="motion-details group">
        <summary className="flex cursor-pointer items-center px-(--panel-x) py-2 select-none hover:bg-hover">
          {/* 点这一行是展开：时刻只是文字（完整时间在 title） */}
          <InsideControl>
            <OpHead op={op} now={now} />
          </InsideControl>
        </summary>
        <div className="flex flex-col gap-2 px-(--panel-x) pb-3">
          <SlavesMissing op={op} />
          <OpBody op={op} now={now} />
          <RequestBody op={op} />
          {op.state !== 'rejected' && op.state !== 'failed' && <NeteaseReply op={op} />}
        </div>
      </details>
    </li>
  )
}

// ───────────────────────── 对话框 ─────────────────────────

/** 发起：提审（审核备注、预览）、撤回提审（后果、预览）。 */
function StartDialog({
  open,
  listingId,
  kind,
  name,
  pending,
  error,
  onConfirm,
  onCancel,
}: {
  open: boolean
  listingId: number
  kind: WorkOperationKind
  name: string
  pending: boolean
  error: { field: DialogField; message: React.ReactNode } | null
  onConfirm: (note: string) => void
  onCancel: () => void
}) {
  const noteId = useId()
  const [note, setNote] = useState('')
  const settled = useSettled(note.trim(), 300)
  const local = kind === 'apply_review' ? noteProblem(note) : null
  const preview = useQuery({
    ...workPreviewQuery(listingId, kind, kind === 'apply_review' ? settled : ''),
    enabled: open && local === null,
    placeholderData: keepPreviousData,
  })
  const blockers = preview.data?.blockers ?? []
  const apply = kind === 'apply_review'
  // 预览还没跟上手里的审核备注时先不发
  const stale = preview.isPlaceholderData || (apply && settled !== note.trim())
  return (
    <Dialog open={open} onOpenChange={(next) => !next && !pending && onCancel()}>
      <DialogContent className="max-w-3xl">
        <DialogHeader>
          <DialogTitle>{`${apply ? '提审' : '撤回提审'}「${name}」`}</DialogTitle>
          {!apply && <p className="text-sm text-ink2">撤回后再提审要重新排队。</p>}
        </DialogHeader>
        <DialogBody className="flex flex-col gap-3">
          {preview.data && <Unverified list={preview.data.unverified} />}
          {apply && (
            <div className="flex flex-col gap-1.5">
              <div className="flex items-baseline justify-between gap-3">
                <Label htmlFor={noteId}>审核备注</Label>
                <span className={cn('text-xs tabular-nums', Array.from(note.trim()).length > MAX_NOTE ? 'text-bad' : 'text-ink3')}>{`${Array.from(note.trim()).length}/${MAX_NOTE}`}</span>
              </div>
              <Textarea
                id={noteId}
                rows={3}
                value={note}
                onChange={(e) => setNote(e.target.value)}
                aria-invalid={local !== null || error?.field === 'note' || undefined}
                className="text-lg sm:text-base"
              />
              {(local ?? (error?.field === 'note' ? error.message : null)) && (
                <p role="alert" className="text-xs text-bad">
                  {local ?? error?.message}
                </p>
              )}
            </div>
          )}
          {preview.isError && (
            <p role="alert" className="text-sm text-bad">
              {errorMessage(preview.error, '预览失败')}
            </p>
          )}
          {preview.data && (
            <section aria-label="预览" className="flex flex-col gap-1.5">
              <p className="flex flex-wrap items-baseline gap-x-3 gap-y-1 text-sm">
                <span className="text-ink3">网易</span>
                <span className="text-ink">{statusText(preview.data.status, preview.data.status_label)}</span>
                <span className="text-xs text-ink3">{`能做：${preview.data.allowed_statuses.map(netStatusLabel).join('、')}`}</span>
              </p>
              <code className="font-mono text-sm break-all text-ink">{`${preview.data.method} ${preview.data.path}`}</code>
              <pre className="overflow-x-auto rounded-md border border-line bg-bg px-2.5 py-1.5 font-mono text-xs break-all whitespace-pre-wrap text-ink">
                {JSON.stringify(preview.data.body, null, 2)}
              </pre>
              {blockers.length > 0 && <Blockers list={blockers} />}
            </section>
          )}
          {error && error.field === null && (
            <div role="alert" className="text-sm text-bad">
              {error.message}
            </div>
          )}
        </DialogBody>
        <DialogFooter>
          <Button onClick={onCancel} disabled={pending}>
            取消
          </Button>
          <Button variant={apply ? 'primary' : 'danger'} loading={pending} disabled={local !== null || blockers.length > 0 || !preview.data || stale} onClick={() => onConfirm(note.trim())}>
            {apply ? '提审' : '撤回提审'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/**
 * 自测：两种方式二选一（叫法照后端给的 self_test_modes，不另作解释；默认机审自测）→ 预览（方法、路径、正文、未核实置顶；不读网易）
 * → 确认。取消自测：预览 + 确认。
 */
function SelfTestDialog({
  open,
  listingId,
  kind,
  name,
  pending,
  error,
  onConfirm,
  onCancel,
}: {
  open: boolean
  listingId: number
  kind: 'self_test' | 'cancel_self_test'
  name: string
  pending: boolean
  error: React.ReactNode
  onConfirm: (passCheck: boolean) => void
  onCancel: () => void
}) {
  const groupName = useId()
  const [passCheck, setPassCheck] = useState(false)
  const preview = useQuery({ ...selfTestPreviewQuery(listingId, kind, passCheck), enabled: open, placeholderData: keepPreviousData })
  const p = preview.data
  const blockers = p?.blockers ?? []
  const modes = p?.self_test_modes ?? []
  const test = kind === 'self_test'
  return (
    <Dialog open={open} onOpenChange={(next) => !next && !pending && onCancel()}>
      <DialogContent className="max-w-2xl">
        <DialogHeader>
          <DialogTitle>{`${KIND_LABEL[kind]}「${name}」`}</DialogTitle>
        </DialogHeader>
        <DialogBody className="flex flex-col gap-3">
          {p && <Unverified list={p.unverified} />}
          {test && modes.length > 0 && (
            <fieldset className="m-0 flex flex-wrap gap-2 border-0 p-0">
              <legend className="mb-1.5 text-sm text-ink2">方式</legend>
              {modes.map((m) => (
                <label
                  key={String(m.pass_check)}
                  className="flex min-h-8 items-center gap-2 rounded-md border border-line px-3 py-1.5 text-sm text-ink select-none has-checked:border-acc has-checked:bg-sel"
                >
                  <input
                    type="radio"
                    name={groupName}
                    checked={passCheck === m.pass_check}
                    disabled={pending}
                    onChange={() => setPassCheck(m.pass_check)}
                    className="size-4 shrink-0 accent-acc"
                  />
                  {m.label}
                </label>
              ))}
            </fieldset>
          )}
          {preview.isPending && open && <StateLine kind="loading">正在预览…</StateLine>}
          {preview.isError && (
            <p role="alert" className="text-sm text-bad">
              {errorMessage(preview.error, '预览失败')}
            </p>
          )}
          {p && (
            <section aria-label="预览" className={cn('flex flex-col gap-1.5', preview.isPlaceholderData && 'opacity-60')}>
              <p className="flex flex-wrap items-baseline gap-x-3 gap-y-1 text-sm">
                <span className="text-ink3">网易</span>
                <span className="text-ink">{statusText(p.status, p.status_label)}</span>
                <span className="text-xs text-ink3">{`能做：${p.allowed_statuses.map(netStatusLabel).join('、')}`}</span>
              </p>
              <code className="font-mono text-sm break-all text-ink">{`${p.method} ${p.path}`}</code>
              <pre className="overflow-x-auto rounded-md border border-line bg-bg px-2.5 py-1.5 font-mono text-xs break-all whitespace-pre-wrap text-ink">{JSON.stringify(p.body, null, 2)}</pre>
              {blockers.length > 0 && <Blockers list={blockers} />}
            </section>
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
          <Button
            variant={test ? 'primary' : 'danger'}
            loading={pending}
            disabled={!p || preview.isPlaceholderData || blockers.length > 0}
            onClick={() => onConfirm(test && passCheck)}
          >
            {KIND_LABEL[kind]}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** 确认排队：置顶一句未核实的提醒；排队长度；带确认再发一次的后果。 */
function ConfirmQueueDialog({
  open,
  op,
  name,
  pending,
  error,
  onConfirm,
  onCancel,
}: {
  open: boolean
  op: WorkOperation
  name: string
  pending: boolean
  error: string | null
  onConfirm: () => void
  onCancel: () => void
}) {
  const cancelRef = useRef<HTMLButtonElement>(null)
  const reminder = queueUnverified(op.unverified)
  return (
    <Dialog open={open} onOpenChange={(next) => !next && !pending && onCancel()}>
      <DialogContent className="max-w-lg" initialFocus={cancelRef}>
        <DialogHeader>
          <DialogTitle>{`确认排队「${name}」`}</DialogTitle>
        </DialogHeader>
        <DialogBody className="flex flex-col gap-2.5 text-sm">
          {reminder && (
            <p className="flex flex-col gap-0.5 rounded-md border border-warn/40 bg-warnbg/40 px-3 py-2">
              <span className="text-xs font-medium text-warn">{`未核实 · ${reminder.key}`}</span>
              <span className="text-ink">{reminder.how}</span>
              <span className="text-xs text-ink2">{reminder.check}</span>
            </p>
          )}
          <dl className="flex flex-wrap gap-x-6 gap-y-1">
            <Fact term="排队">{op.queue_length ?? '—'}</Fact>
            <Fact term={queueWords(op.kind).field}>{op.kind === 'self_test' ? op.self_test_mode || '—' : op.note || '（空）'}</Fact>
          </dl>
          <p className="text-ink2">{queueWords(op.kind).resend}</p>
          {op.blockers.length > 0 && <Blockers list={op.blockers} />}
          {error && (
            <p role="alert" className="text-bad">
              {error}
            </p>
          )}
        </DialogBody>
        <DialogFooter>
          <Button ref={cancelRef} onClick={onCancel} disabled={pending}>
            取消
          </Button>
          <Button variant="primary" loading={pending} disabled={op.blockers.length > 0} onClick={onConfirm}>
            确认排队
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** 挂到主包的预览：未核实置顶、读了哪几样、主包和要发的名单（原样 + 末尾自己）、路径、其余的键、dlc_info 原文、挡住的原因。 */
function AttachPreview({ preview, selfId }: { preview: WorkPreview; selfId: string }) {
  const rows = slaveRows(preview, selfId)
  return (
    <section aria-label="预览" className="flex flex-col gap-2.5">
      <Unverified list={preview.unverified} />
      {preview.reads.length > 0 && <p className="text-xs text-ink3">{`读了：${preview.reads.join('、')}`}</p>}
      {preview.master && (
        <div className="flex flex-col gap-1.5">
          <p className="flex flex-wrap items-baseline gap-x-3 gap-y-1 text-sm">
            <span className="text-ink3">主包</span>
            <WorkRef name={preview.master.name} id={preview.master.item_id} className="text-ink" />
            {preview.master.status && <span className="text-ink2">{netStatusLabel(preview.master.status)}</span>}
            <span className="text-ink2 tabular-nums">{`名下副包 ${preview.master.count} 个`}</span>
            {preview.dlc_info && <span className="text-ink2 tabular-nums">{`要发 ${rows.length} 项`}</span>}
          </p>
          <SlaveList rows={rows} />
        </div>
      )}
      <code className="font-mono text-sm break-all text-ink">{`${preview.method} ${preview.path}`}</code>
      {preview.other_keys && <p className="text-xs break-words text-ink3">{`其余的键：${preview.other_keys}`}</p>}
      {preview.dlc_info && (
        <details className="motion-details group">
          <summary className="cursor-pointer text-xs text-ink3 select-none">dlc_info 原文</summary>
          <pre className="mt-1 max-h-60 overflow-auto rounded-md border border-line bg-bg px-2.5 py-1.5 font-mono text-xs break-all whitespace-pre-wrap text-ink">
            {JSON.stringify(preview.dlc_info, null, 2)}
          </pre>
        </details>
      )}
      {preview.blockers.length > 0 && <Blockers list={preview.blockers} />}
    </section>
  )
}

/** 挂到主包：选主包（能输入筛选）→ 预览（读网易，慢）→ 确认。默认主包取提交资料里的；只有一个能选时直接选上。 */
function AttachDialog({
  open,
  listingId,
  view,
  suggested,
  submissionId,
  pending,
  error,
  onConfirm,
  onCancel,
}: {
  open: boolean
  listingId: number
  view: WorkView
  suggested: SlaveRef | null
  submissionId: number | null
  pending: boolean
  error: React.ReactNode
  onConfirm: (master: string, digest: string, lostAcknowledged: boolean) => void
  onCancel: () => void
}) {
  const candidates = view.master_candidates
  const lostId = useId()
  const [master, setMaster] = useState<string | null>(suggested?.item_id ?? (candidates.length === 1 ? (candidates[0]?.item_id ?? null) : null))
  const [asked, setAsked] = useState<string | null>(null)
  const [lostAck, setLostAck] = useState(false)
  const preview = useQuery({
    ...attachPreviewQuery(listingId, master ?? '', submissionId, lostAck),
    enabled: open && master !== null && asked === master,
  })
  const names = new Map(candidates.map((c) => [c.item_id, c.name]))
  if (suggested && !names.get(suggested.item_id)) names.set(suggested.item_id, suggested.item_name)
  const current = master !== null && asked === master
  const p = current ? preview.data : undefined
  const ready = p !== undefined && p.blockers.length === 0 && p.dlc_info !== null
  const masterName = p?.master?.name || (master === null ? '' : names.get(master)) || master || ''
  return (
    <Dialog open={open} onOpenChange={(next) => !next && !pending && onCancel()}>
      <DialogContent className="max-w-3xl">
        <DialogHeader>
          <DialogTitle>{`挂到主包「${view.name || view.item_id}」`}</DialogTitle>
        </DialogHeader>
        <DialogBody className="flex flex-col gap-3">
          <div className="flex flex-wrap items-end gap-2">
            <div className="flex min-w-56 flex-1 flex-col gap-1.5">
              <span className="text-sm text-ink2">主包</span>
              <WorkPicker
                candidates={candidates}
                names={names}
                value={master}
                onChange={(id) => {
                  setMaster(id)
                  setLostAck(false)
                }}
                label="主包"
                invalid={false}
                disabled={pending}
              />
            </div>
            <Button
              disabled={master === null || pending || (current && preview.isFetching)}
              loading={current && preview.isFetching}
              onClick={() => (current ? void preview.refetch() : setAsked(master))}
            >
              {current && p ? '重新预览' : '预览'}
            </Button>
          </div>
          {current && preview.isFetching && !p && <StateLine kind="loading">正在读网易：作品列表、这件作品、主包…</StateLine>}
          {current && preview.isError && (
            <p role="alert" className="text-sm text-bad">
              {errorMessage(preview.error, '预览失败')}
            </p>
          )}
          {p && p.lost.length > 0 && (
            <section aria-label="以前挂过、现在不在主包名单里的" className="flex flex-col gap-1.5 rounded-md border-2 border-warn bg-warnbg/60 px-3 py-2">
              <p className="text-sm font-medium text-warn">{`以前挂过、现在不在主包名单里的 ${p.lost.length} 件`}</p>
              <SlaveList rows={refRows(p.lost)} />
              <label htmlFor={lostId} className="flex min-h-8 items-center gap-2 text-sm text-ink select-none">
                <input id={lostId} type="checkbox" checked={lostAck} disabled={preview.isFetching} onChange={(e) => setLostAck(e.target.checked)} className="size-4 shrink-0 accent-acc" />
                知道了，照现在的名单挂
              </label>
            </section>
          )}
          {p && <AttachPreview preview={p} selfId={view.item_id} />}
          {ready && p.master && <p className="text-sm text-ink">{`会把「${view.name || view.item_id}」设成「${masterName}」的副包；主包名下现有 ${p.master.count} 个副包不变。`}</p>}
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
          <Button variant="primary" loading={pending} disabled={!ready || preview.isFetching} onClick={() => master !== null && p && onConfirm(master, p.list_digest, lostAck)}>
            挂到主包
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** 对话框里填错的是哪一项（400 bad_note、bad_appoint_time、bad_confirm_name、bad_price、bad_confirm_price 摆在那一项下面）。 */
type DialogField = 'note' | 'appoint' | 'confirm' | 'price' | null

const FIELD_OF: Readonly<Record<string, DialogField>> = { bad_note: 'note', bad_appoint_time: 'appoint', bad_confirm_name: 'confirm', bad_price: 'price', bad_confirm_price: 'confirm' }

/** 预览里读到的这件作品：作品名、平台、定价、副包（主包）、前置、状态、上架情况、最近一次提审、现有的预约。 */
function PreviewWork({ work, kind, now }: { work: WorkPreviewWork; kind: WorkLifecycleKind; now: UnixSeconds }) {
  const names = use(MasterNames)
  const del = kind === 'delete'
  const selling = kind === 'online' || kind === 'appoint_online'
  return (
    <dl className="grid grid-cols-[max-content_minmax(0,1fr)] gap-x-4 gap-y-1 rounded-md border border-line px-3 py-2 text-sm">
      <dt className="text-ink3">作品名</dt>
      <dd className={cn('min-w-0 break-words', del ? 'font-semibold text-bad' : 'font-medium text-ink')}>
        {work.name || '（没读到）'}
        <code className="ml-2 font-mono text-xs font-normal text-ink3 select-all">{work.item_id}</code>
      </dd>
      <dt className="text-ink3">网易</dt>
      <dd className="text-ink">{netStatusLabel(work.status)}</dd>
      <dt className="text-ink3">上架情况</dt>
      <dd className={cn(del && work.item_real_status === 99 ? 'font-medium text-ink' : 'text-ink')}>
        {realStatusLabel(work.item_real_status)}
        {work.online_time && <span className="ml-2 text-xs text-ink3 tabular-nums">{`上架 ${work.online_time}`}</span>}
      </dd>
      {selling && (
        <>
          <dt className="text-ink3">平台</dt>
          <dd className="text-ink">{work.platform === 'pe' ? 'PE' : work.platform === 'pc' ? 'PC' : work.platform || '—'}</dd>
          <dt className="text-ink3">定价</dt>
          <dd className="text-ink tabular-nums">{priceText(work.price_type, work.price)}</dd>
        </>
      )}
      {(selling || del) && (
        <>
          <dt className="text-ink3">副包</dt>
          <dd className="min-w-0 text-ink">
            {work.dlc_type === 'slave' ? (
              <span className="inline-flex min-w-0 flex-wrap items-baseline gap-x-1.5">
                是 · 主包
                <WorkRef name={names.get(work.master_item_id) ?? ''} id={work.master_item_id} />
              </span>
            ) : work.dlc_type === 'master' ? (
              `不是（主包，名单 ${work.slaves} 项）`
            ) : work.dlc_type === '' ? (
              '（没读到）'
            ) : (
              '不是'
            )}
          </dd>
        </>
      )}
      {selling && (
        <>
          <dt className="text-ink3">前置</dt>
          <dd className="flex min-w-0 flex-wrap gap-x-3 text-ink">
            {work.prerequisites.length === 0 ? '无' : work.prerequisites.map((x) => <WorkRef key={x.item_id} name={x.item_name} id={x.item_id} />)}
          </dd>
          <dt className="text-ink3">最近一次提审</dt>
          <dd className="text-ink">
            <ReviewTime text={work.apply_review_time} now={now} />
          </dd>
        </>
      )}
      {(kind !== 'delete' || work.appoint_online_time) && (
        <>
          <dt className="text-ink3">现有预约</dt>
          <dd className={cn('tabular-nums', kind === 'cancel_appoint' && work.appoint_online_time ? 'font-medium text-ink' : 'text-ink')}>
            {work.appoint_online_time ? appointShort(work.appoint_online_time) : '无'}
          </dd>
        </>
      )}
    </dl>
  )
}

/** 删除前读到平台挂过的这件已不在主包名下（work.detached）：一句平常的说明。 */
function detachedText(d: NonNullable<WorkPreviewWork['detached']>): string {
  const name = d.master_name || d.master_item_id
  return d.how === 'master_gone' ? `主包「${name}」已不在网易上，可以删除` : `已不在主包「${name}」名下，可以删除`
}

/** 一句后果。 */
const CONSEQUENCE: Record<WorkLifecycleKind, string> = {
  online: '上架后玩家即可购买。',
  appoint_online: '到点自动上架，上架后玩家即可购买。',
  cancel_appoint: '取消后到点不再自动上架，作品仍是审核通过、待上架。',
  delete: '从网易开发者平台删除这件作品，不可恢复；平台上的提交与流水保留。',
}

/**
 * 上架、预约上架、取消预约、删除作品：预览（读网易，慢）→ 读到的作品 → 确认。预约先选时刻（北京时间；默认明天 10:00，
 * 10 分钟之后、90 天以内，本地先校验），预览给出发给网易的写法，改了时刻要重新预览。删除是危险色：输入的作品名逐字等于预览里的
 * 名字才可点。
 */
function LifecycleDialog({
  open,
  listingId,
  kind,
  name,
  pending,
  error,
  onConfirm,
  onCancel,
}: {
  open: boolean
  listingId: number
  kind: WorkLifecycleKind
  name: string
  pending: boolean
  error: { field: DialogField; message: React.ReactNode } | null
  onConfirm: (input: { appoint_time?: string; confirm_name?: string }) => void
  onCancel: () => void
}) {
  const appoint = kind === 'appoint_online'
  const del = kind === 'delete'
  const dateId = useId()
  const timeId = useId()
  const nameId = useId()
  const now = useNow(open && appoint)
  const [when, setWhen] = useState(() => defaultAppoint(serverNowSeconds()))
  const check = appointCheck(when.date, when.time, now)
  const range = appointRange(now)
  // 预览用的时刻（预约）：开的时候用默认的，改了时刻要点「重新预览」
  const [asked, setAsked] = useState(() => (appoint ? `${when.date} ${when.time}` : ''))
  const [typed, setTyped] = useState('')
  const preview = useQuery({ ...lifecyclePreviewQuery(listingId, kind, asked), enabled: open, placeholderData: keepPreviousData })
  const p = preview.data
  const w = p?.work ?? null
  const blockers = p?.blockers ?? []
  const moved = appoint && check.value !== asked
  const settled = p !== undefined && !preview.isPlaceholderData && !preview.isFetching
  const nameOk = !del || (w !== null && typed === w.name)
  const ready = settled && w !== null && blockers.length === 0 && !moved && nameOk && (!appoint || check.value !== null)
  const fieldError = (f: DialogField) => (error?.field === f ? error.message : null)
  return (
    <Dialog open={open} onOpenChange={(next) => !next && !pending && onCancel()}>
      <DialogContent className={cn('max-w-2xl', del && 'border-bad/60')}>
        <DialogHeader>
          <DialogTitle className={cn(del && 'text-bad')}>{`${KIND_LABEL[kind]}「${name}」`}</DialogTitle>
        </DialogHeader>
        <DialogBody className="flex flex-col gap-3">
          {p && <Unverified list={p.unverified} />}
          {appoint && (
            <div className="flex flex-col gap-1.5">
              <div className="flex flex-wrap items-end gap-2">
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor={dateId}>日期</Label>
                  <DatePicker
                    aria={{ id: dateId, 'aria-invalid': check.problem !== null || fieldError('appoint') !== null || undefined }}
                    value={when.date}
                    today={dayOf(now)}
                    limits={range}
                    shortcuts={dayShortcuts(dayOf(now), ['today', 'tomorrow'], range)}
                    label="日期"
                    disabled={pending}
                    className="h-8 w-40 justify-start"
                    onChange={(date) => setWhen((x) => ({ ...x, date }))}
                  />
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor={timeId}>时分</Label>
                  <Input
                    id={timeId}
                    type="time"
                    step={60}
                    value={when.time}
                    disabled={pending}
                    aria-invalid={check.problem !== null || fieldError('appoint') !== null || undefined}
                    onChange={(e) => setWhen((x) => ({ ...x, time: e.target.value }))}
                    className="w-28 tabular-nums"
                  />
                </div>
                <span className="flex h-8 items-center text-sm text-ink2">北京时间</span>
                <Button
                  disabled={check.value === null || pending || (!moved && preview.isFetching)}
                  loading={preview.isFetching}
                  onClick={() => (moved && check.value !== null ? setAsked(check.value) : void preview.refetch())}
                >
                  {moved ? '重新预览' : '预览'}
                </Button>
              </div>
              {(check.problem ?? fieldError('appoint')) && (
                <p role="alert" className="text-xs text-bad">
                  {check.problem ?? fieldError('appoint')}
                </p>
              )}
              {!check.problem && moved && p && <p className="text-xs text-warn">时刻改了：重新预览</p>}
            </div>
          )}
          {preview.isFetching && !p && <StateLine kind="loading">正在读网易：作品列表、这件作品的详情…</StateLine>}
          {preview.isError && (
            <StateLine
              kind="error"
              action={
                <Button size="sm" onClick={() => void preview.refetch()} loading={preview.isFetching}>
                  重试
                </Button>
              }
            >
              {errorMessage(preview.error, '预览失败')}
            </StateLine>
          )}
          {p && (
            <section aria-label="预览" className={cn('flex flex-col gap-2.5', (preview.isPlaceholderData || moved) && 'opacity-60')}>
              {p.reads.length > 0 && <p className="text-xs text-ink3">{`读了：${p.reads.join('、')}`}</p>}
              {w?.sync_pc && (kind === 'online' || appoint) && (
                <p role="note" className="rounded-md border-2 border-warn bg-warnbg/60 px-3 py-2 text-sm font-semibold text-warn">
                  这件同步了电脑版：电脑版多半会跟着上架
                </p>
              )}
              {w && <PreviewWork work={w} kind={kind} now={now} />}
              {appoint && p.appoint_time && (
                <p className="flex flex-wrap items-baseline gap-x-3 text-sm">
                  <span className="text-ink3">发给网易</span>
                  <code className="font-mono text-ink">{p.appoint_time}</code>
                </p>
              )}
              <p className="flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-0.5">
                <code className="font-mono text-xs break-all text-ink2">{`${p.method} ${p.path}`}</code>
                {p.body !== null && <code className="font-mono text-xs break-all text-ink2">{JSON.stringify(p.body)}</code>}
              </p>
              {blockers.length > 0 && <Blockers list={blockers} />}
            </section>
          )}
          {del && w?.detached && <p className="text-sm text-ink">{detachedText(w.detached)}</p>}
          {w && blockers.length === 0 && <p className={cn('text-sm', del ? 'rounded-md border border-bad/40 bg-badbg/60 px-3 py-2 font-medium text-bad' : 'text-ink')}>{CONSEQUENCE[kind]}</p>}
          {del && w && blockers.length === 0 && (
            <div className="flex flex-col gap-1.5">
              <Label htmlFor={nameId}>输入作品名以确认</Label>
              <Input
                id={nameId}
                value={typed}
                autoComplete="off"
                spellCheck={false}
                disabled={pending}
                placeholder={w.name}
                aria-invalid={fieldError('confirm') !== null || undefined}
                onChange={(e) => setTyped(e.target.value)}
                className="text-lg sm:text-base"
              />
              {fieldError('confirm') && (
                <p role="alert" className="text-xs text-bad">
                  {fieldError('confirm')}
                </p>
              )}
            </div>
          )}
          {error && error.field === null && (
            <div role="alert" className="text-sm text-bad">
              {error.message}
            </div>
          )}
        </DialogBody>
        <DialogFooter>
          <Button onClick={onCancel} disabled={pending}>
            取消
          </Button>
          <Button
            variant={del || kind === 'cancel_appoint' ? 'danger' : 'primary'}
            loading={pending}
            disabled={!ready}
            onClick={() => onConfirm(appoint ? { appoint_time: asked } : del ? { confirm_name: typed } : {})}
          >
            {KIND_LABEL[kind]}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** 改价的预览里读到的这件作品：作品名、网易状态、现价、副包。 */
function PriceWork({ work }: { work: WorkPreviewWork }) {
  const names = use(MasterNames)
  return (
    <dl className="grid grid-cols-[max-content_minmax(0,1fr)] gap-x-4 gap-y-1 rounded-md border border-line px-3 py-2 text-sm">
      <dt className="text-ink3">作品名</dt>
      <dd className="min-w-0 font-medium break-words text-ink">
        {work.name || '（没读到）'}
        <code className="ml-2 font-mono text-xs font-normal text-ink3 select-all">{work.item_id}</code>
      </dd>
      <dt className="text-ink3">网易</dt>
      <dd className="text-ink">{netStatusLabel(work.status)}</dd>
      <dt className="text-ink3">现价</dt>
      <dd className="font-semibold text-ink tabular-nums">
        {priceText(work.price_type, work.price)}
        {work.price_rank !== null && <span className="ml-1.5 text-xs font-normal text-ink3">{`档位 ${work.price_rank}`}</span>}
      </dd>
      <dt className="text-ink3">副包</dt>
      <dd className="min-w-0 text-ink">
        {work.dlc_type === 'slave' ? (
          <span className="inline-flex min-w-0 flex-wrap items-baseline gap-x-1.5">
            是 · 主包
            <WorkRef name={names.get(work.master_item_id) ?? ''} id={work.master_item_id} />
          </span>
        ) : work.dlc_type === 'master' ? (
          `不是（主包，名单 ${work.slaves} 项）`
        ) : work.dlc_type === '' ? (
          '（没读到）'
        ) : (
          '不是'
        )}
      </dd>
    </dl>
  )
}

/** 读不出现价、档位表没读到、现价和表对不上时没有可选的档，原因在 blockers 里；别的时候没有可选的就是这一档两边都不相邻。 */
const NO_CHOICE_EXPLAINED = new Set(['price_shape_unknown', 'price_table_mismatch', 'price_type_fixed', 'price_options_unavailable', 'list_failed', 'list_incomplete', 'listing_missing', 'base_read_failed', 'self_shape_unknown'])

/**
 * 改价：预览（读网易：作品列表、这件作品的详情，慢）→ 现价 → 从能改成的相邻档里选一档（没有时说明、不给确认）→ 改价的规矩（上次
 * 改价、近 30 天几次、醒目的那一句）→ 同步了电脑版的醒目提示 → 人自己输入新价的钻石数（不预填、不给复制），等于选的那一档才可点 →
 * 身份确认。选了档位重新预览一次（要改成的、要发的正文、按这一档的判断）。没有实证的写法置顶。
 */
function ChangePriceDialog({
  open,
  listingId,
  name,
  pending,
  error,
  onConfirm,
  onCancel,
}: {
  open: boolean
  listingId: number
  name: string
  pending: boolean
  error: { field: DialogField; message: React.ReactNode } | null
  onConfirm: (input: { price_rank: number; confirm_price: number }) => void
  onCancel: () => void
}) {
  const confirmId = useId()
  const groupId = useId()
  const now = useNow(false)
  const [rank, setRank] = useState<number | null>(null)
  const [typed, setTyped] = useState('')
  const preview = useQuery({ ...pricePreviewQuery(listingId, rank), enabled: open, placeholderData: keepPreviousData })
  const p = preview.data
  const w = p?.work ?? null
  const blockers = p?.blockers ?? []
  const choices = p?.price_choices ?? []
  const rules = p?.price_rules ?? null
  const chosen = choices.find((c) => c.price_rank === rank) ?? null
  const settled = p !== undefined && !preview.isPlaceholderData && !preview.isFetching
  const explained = blockers.some((b) => NO_CHOICE_EXPLAINED.has(b.code))
  const priced = settled && chosen !== null && p.price_new?.price_rank === chosen.price_rank && blockers.length === 0
  const ready = priced && w !== null && confirmPriceOk(typed, chosen.price)
  const fieldError = (f: DialogField) => (error?.field === f ? error.message : null)
  return (
    <Dialog open={open} onOpenChange={(next) => !next && !pending && onCancel()}>
      <DialogContent className="max-w-2xl">
        <DialogHeader>
          <DialogTitle>{`改价「${name}」`}</DialogTitle>
        </DialogHeader>
        <DialogBody className="flex flex-col gap-3">
          {p && <Unverified list={p.unverified} />}
          {preview.isFetching && !p && <StateLine kind="loading">正在读网易：作品列表、这件作品的详情…</StateLine>}
          {preview.isError && (
            <StateLine
              kind="error"
              action={
                <Button size="sm" onClick={() => void preview.refetch()} loading={preview.isFetching}>
                  重试
                </Button>
              }
            >
              {errorMessage(preview.error, '预览失败')}
            </StateLine>
          )}
          {p && (
            <section aria-label="预览" className={cn('flex flex-col gap-2.5', preview.isPlaceholderData && 'opacity-60')}>
              {p.reads.length > 0 && <p className="text-xs text-ink3">{`读了：${p.reads.join('、')}`}</p>}
              {w && <PriceWork work={w} />}
              {w && (
                <fieldset aria-labelledby={groupId} className="flex flex-col gap-1.5" disabled={pending}>
                  <legend id={groupId} className="text-sm text-ink3">
                    改成
                  </legend>
                  {choices.length > 0 ? (
                    <div className="flex flex-wrap gap-2">
                      {choices.map((c) => (
                        <label
                          key={c.price_rank}
                          className={cn(
                            'flex min-h-9 cursor-pointer items-center gap-2 rounded-md border px-3 text-sm select-none',
                            rank === c.price_rank ? 'border-acc bg-sel text-ink' : 'border-line text-ink hover:bg-hover',
                          )}
                        >
                          <input
                            type="radio"
                            name={groupId}
                            checked={rank === c.price_rank}
                            onChange={() => {
                              setRank(c.price_rank)
                              setTyped('')
                            }}
                            className="size-4 shrink-0 accent-acc"
                          />
                          <span className="font-medium tabular-nums">{diamondText(c)}</span>
                          <span className="text-xs text-ink3 tabular-nums">{`档位 ${c.price_rank}`}</span>
                          {w.price_type === 'diamond' && <span className="text-xs text-ink3">{c.price > w.price ? '升一档' : '降一档'}</span>}
                        </label>
                      ))}
                    </div>
                  ) : (
                    !explained && <p className="text-sm text-ink">这一档现在没有能直接改到的相邻档</p>
                  )}
                  {fieldError('price') && (
                    <p role="alert" className="text-xs text-bad">
                      {fieldError('price')}
                    </p>
                  )}
                </fieldset>
              )}
              {rules && (
                <div className="flex flex-col gap-1.5">
                  <dl className="flex flex-wrap gap-x-6 gap-y-1">
                    <Fact term="上次改价">{rules.last_changed_at === null ? '平台没做过' : <Stamp at={rules.last_changed_at} now={now} />}</Fact>
                    <Fact term={`近 ${rules.quota_days} 天`}>
                      <span className={cn('tabular-nums', rules.changes_30d >= rules.quota && 'font-medium text-bad')}>{`${rules.changes_30d} / ${rules.quota} 次`}</span>
                    </Fact>
                    {rules.next_allowed_at !== null && (
                      <Fact term="最早可再改">
                        <Stamp at={rules.next_allowed_at} now={now} className="font-medium text-warn" />
                      </Fact>
                    )}
                  </dl>
                  <p role="note" title={rules.basis} className="rounded-md border-2 border-warn bg-warnbg/60 px-3 py-2 text-sm font-semibold text-warn">
                    {rules.warning}
                  </p>
                  {rules.adjust_tip && <p className="text-sm break-words whitespace-pre-wrap text-ink">{rules.adjust_tip}</p>}
                  <p className="text-xs text-ink3">{rules.platform_only_note}</p>
                </div>
              )}
              {w?.sync_pc && (
                <p role="note" className="rounded-md border-2 border-warn bg-warnbg/60 px-3 py-2 text-sm font-semibold text-warn">
                  这件同步了电脑版：只改手机版这一件，电脑版的价格跟不跟着变没见过
                </p>
              )}
              <p className="flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-0.5">
                <code className="font-mono text-xs break-all text-ink2">{`${p.method} ${p.path}`}</code>
                {p.body !== null && <code className="font-mono text-xs break-all text-ink2">{JSON.stringify(p.body)}</code>}
              </p>
              {blockers.length > 0 && <Blockers list={blockers} />}
            </section>
          )}
          {priced && (
            <div className="flex flex-col gap-1.5">
              <Label htmlFor={confirmId}>输入新价的钻石数以确认</Label>
              <Input
                id={confirmId}
                value={typed}
                inputMode="numeric"
                autoComplete="off"
                spellCheck={false}
                disabled={pending}
                aria-invalid={fieldError('confirm') !== null || undefined}
                onChange={(e) => setTyped(e.target.value)}
                className="w-40 text-lg tabular-nums sm:text-base"
              />
              {fieldError('confirm') && (
                <p role="alert" className="text-xs text-bad">
                  {fieldError('confirm')}
                </p>
              )}
            </div>
          )}
          {error && error.field === null && (
            <div role="alert" className="text-sm text-bad">
              {error.message}
            </div>
          )}
        </DialogBody>
        <DialogFooter>
          <Button onClick={onCancel} disabled={pending}>
            取消
          </Button>
          <Button variant="primary" loading={pending} disabled={!ready} onClick={() => chosen && onConfirm({ price_rank: chosen.price_rank, confirm_price: Number(typed.trim()) })}>
            改价
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** 定结论：后果一句；最近一次核对看不出来时多一个必须勾上的选项「我已在网易开发者平台的网页上看过这件作品的状态」。 */
function ResolveDialog({
  open,
  web,
  missing,
  title,
  consequence,
  confirmLabel,
  pending,
  error,
  onConfirm,
  onCancel,
}: {
  open: boolean
  web: boolean
  /** 挂到主包主包名下原有的副包少了几件（0 时不问）。 */
  missing: number
  title: string
  consequence: string
  confirmLabel: string
  pending: boolean
  error: string | null
  onConfirm: () => void
  onCancel: () => void
}) {
  const checkId = useId()
  const missingId = useId()
  const [seen, setSeen] = useState(false)
  const [known, setKnown] = useState(false)
  return (
    <Dialog open={open} onOpenChange={(next) => !next && !pending && onCancel()}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
        </DialogHeader>
        <DialogBody className="flex flex-col gap-2 text-sm">
          <p className="text-ink2">{consequence}</p>
          {missing > 0 && (
            <label htmlFor={missingId} className="flex min-h-8 items-center gap-2 text-ink select-none">
              <input id={missingId} type="checkbox" checked={known} onChange={(e) => setKnown(e.target.checked)} className="size-4 shrink-0 accent-acc" />
              {`知道少了的 ${missing} 件还没挂回`}
            </label>
          )}
          {web && (
            <label htmlFor={checkId} className="flex min-h-8 items-center gap-2 text-ink select-none">
              <input id={checkId} type="checkbox" checked={seen} onChange={(e) => setSeen(e.target.checked)} className="size-4 shrink-0 accent-acc" />
              我已在网易开发者平台的网页上看过这件作品的状态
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
          <Button variant="primary" loading={pending} disabled={(web && !seen) || (missing > 0 && !known)} onClick={onConfirm}>
            {confirmLabel}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** 409 work_blocked 的 reasons 换成短词；别的照服务端的说明。 */
function blockedText(error: unknown): React.ReactNode {
  if (isApiError(error) && error.code === 'work_blocked') {
    const reasons = Array.isArray(error.body?.reasons) ? (error.body.reasons as unknown[]).filter((r): r is string => typeof r === 'string') : []
    if (reasons.length > 0) {
      return (
        <span className="flex flex-wrap items-center gap-1.5">
          不能做
          {reasons.map((r) => (
            <StatusTag key={r} tone="bad">
              {blockLabel(r)}
            </StatusTag>
          ))}
          <span className="text-ink2">{error.message}</span>
        </span>
      )
    }
  }
  return errorMessage(error, '操作失败')
}

// ───────────────────────── 最近一次操作 ─────────────────────────

type Dialogs = 'apply_review' | 'cancel_review' | 'self_test' | 'cancel_self_test' | 'attach_master' | 'change_price' | WorkLifecycleKind | 'confirm' | 'done' | 'not_done' | null

/** 面板上动作的先后。 */
const ALL_KINDS: readonly WorkOperationKind[] = [
  'apply_review',
  'cancel_review',
  'self_test',
  'cancel_self_test',
  'attach_master',
  'online',
  'appoint_online',
  'cancel_appoint',
  'change_price',
  'delete',
]

/** 跳到那一次操作（更早的那几行展开）。 */
function jumpToOp(e: React.MouseEvent, id: number) {
  e.preventDefault()
  const el = document.getElementById(`work-op-${id}`)
  if (!el) return
  el.querySelector(':scope > details')?.setAttribute('open', '')
  el.scrollIntoView({ block: 'start', behavior: 'smooth' })
}

/** 「作品已在网易删除」：链到那次删除作品（同一页上的作品操作面板）。 */
export function DeletedOnNetease({ opId }: { opId: number }) {
  return (
    <span className="inline-flex flex-wrap items-baseline gap-x-2">
      <StatusTag tone="bad">作品已在网易删除</StatusTag>
      <a href={`#work-op-${opId}`} onClick={(e) => jumpToOp(e, opId)} className="text-xs text-link">
        {`删除作品 #${opId}`}
      </a>
    </span>
  )
}

/** 最近一次操作：各状态的内容和动作（确认排队、核对、生效了 / 没生效）。 */
function OpCard({
  op,
  now,
  busy,
  target,
  onStep,
  onOpen,
}: {
  op: WorkOperation
  now: UnixSeconds
  busy: boolean
  /** 地址里 #work-op-N 指着它（总览的待处理链过来）。 */
  target: boolean
  onStep: (step: WorkStep, done: string) => void
  onOpen: (d: Dialogs) => void
}) {
  const wait = notDoneWait(op, now)
  const open = isOpen(op.state)
  const reminder = op.state === 'queue_confirm' ? queueUnverified(op.unverified) : null
  const confirmLeft = op.state === 'queue_confirm' && op.blockers.length === 0 ? confirmWait(op, now) : 0
  const confirmable = canConfirmNow(op, now)
  const done = canResolveNow(op, 'done', now)
  const notDone = canResolveNow(op, 'not_done', now)
  const web = op.can.resolve_needs_web
  return (
    <section
      id={`work-op-${op.id}`}
      aria-label="最近一次操作"
      className={cn('flex scroll-mt-16 flex-col gap-2 rounded-md border px-3 py-2.5', open ? 'border-warn/40' : 'border-line', target && 'ring-2 ring-acc/40')}
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <OpHead op={op} now={now} />
        {!open && op.can.check && (
          <Button size="sm" disabled={busy} onClick={() => onStep({ kind: 'check', opId: op.id }, '已核对')}>
            核对
          </Button>
        )}
        {open && (
          <span className="flex flex-wrap items-center gap-1.5">
            {op.state === 'queue_confirm' && (
              <Button
                size="sm"
                variant="primary"
                disabled={busy || !confirmable}
                title={confirmable ? undefined : confirmLeft > 0 ? `还要等 ${countdownText(confirmLeft)}` : op.blockers.map((b) => b.detail).join('；')}
                onClick={() => onOpen('confirm')}
              >
                确认排队
              </Button>
            )}
            {op.can.check && (
              <Button size="sm" disabled={busy} onClick={() => onStep({ kind: 'check', opId: op.id }, '已核对')}>
                核对
              </Button>
            )}
            <Button size="sm" disabled={busy || !done} title={done ? undefined : web ? '满 10 分钟后能定' : op.check ? '最近一次核对没显示生效' : '先核对'} onClick={() => onOpen('done')}>
              生效了
            </Button>
            <Button
              size="sm"
              disabled={busy || !notDone}
              title={notDone ? undefined : web ? '满 10 分钟后能定' : op.check ? '最近一次核对没显示没生效，或在满 10 分钟之前' : '先核对'}
              onClick={() => onOpen('not_done')}
            >
              没生效
            </Button>
          </span>
        )}
      </div>
      <SlavesMissing op={op} />
      {reminder && (
        <p className="flex flex-col gap-0.5 rounded-md bg-warnbg/40 px-2.5 py-1.5 text-sm">
          <span className="text-xs font-medium text-warn">{`未核实 · ${reminder.key}`}</span>
          <span className="text-ink">{reminder.how}</span>
          <span className="text-xs text-ink2">{reminder.check}</span>
        </p>
      )}
      {confirmLeft > 0 && <p className="text-xs text-ink3 tabular-nums">{`确认排队还要等 ${countdownText(confirmLeft)}（离第一次请求满 3 分钟）`}</p>}
      {open && wait > 0 && (
        <p className="text-xs text-ink3 tabular-nums">
          {web ? `定结论还要等 ${countdownText(wait)}（离那次写满 10 分钟）` : `「没生效」还要等 ${countdownText(wait)}（离那次写满 10 分钟，之后再核对一次）`}
        </p>
      )}
      {op.state === 'queue_confirm' && op.blockers.length > 0 && <Blockers list={op.blockers} />}
      <OpBody op={op} now={now} />
      <details className="motion-details group">
        <summary className="cursor-pointer text-xs text-ink3 select-none">发出去的正文与网易的回复</summary>
        <div className="mt-1.5 flex flex-col gap-2">
          <RequestBody op={op} />
          {op.state !== 'rejected' && op.state !== 'failed' && <NeteaseReply op={op} />}
        </div>
      </details>
    </section>
  )
}

// ───────────────────────── 整块 ─────────────────────────

function WorkPanelBody({ listingId, submissionId, title, suggestedMaster }: { listingId: number; submissionId?: number; title?: React.ReactNode; suggestedMaster: SlaveRef | null }) {
  const work = useWork(listingId)
  const client = useQueryClient()
  const pages = work.data?.pages ?? []
  const view: WorkView | undefined = pages[0]
  const ops = pages.flatMap((p) => p.operations)
  const latestQuery = useWorkOperation(listingId, ops[0])
  const latest = latestQuery.data ?? ops[0]
  const now = useNow(latest !== undefined && isOpen(latest.state))
  const [dialog, setDialog] = useState<Dialogs>(null)
  const [dialogError, setDialogError] = useState<{
    field: DialogField
    message: React.ReactNode
  } | null>(null)
  const step = useWorkStep(listingId, {
    submissionId,
    onError: (error) => {
      if (isApiError(error) && ['work_blocked', 'bad_state', 'check_required', 'check_too_early', 'check_not_effective', 'check_not_conclusive', 'confirm_too_soon', 'resolve_too_soon'].includes(error.code)) {
        void client.invalidateQueries({
          queryKey: workKeys.work(listingId),
          exact: true,
        })
      }
      const message = blockedText(error)
      if (dialog)
        setDialogError({
          field: isApiError(error) ? (FIELD_OF[error.code] ?? null) : null,
          message,
        })
      else toast.error(errorMessage(error, '操作失败'))
    },
  })

  // 地址里带 #work-op-N（总览的待处理链过来）：读到那一次之后滚过去，更早的那几行展开
  const { hash } = useLocation()
  const targetOp = Number(/^#work-op-(\d+)$/.exec(hash)?.[1] ?? 0)
  const found = targetOp > 0 && ops.some((o) => o.id === targetOp)
  useEffect(() => {
    if (!found) return
    const el = document.getElementById(`work-op-${targetOp}`)
    el?.querySelector(':scope > details')?.setAttribute('open', '')
    el?.scrollIntoView({ block: 'center' })
  }, [found, targetOp])

  // 排队中、发送中的那一次到了终态：这件作品（状态、能做什么）和提交详情跟着重取
  const seen = useRef(latest?.state)
  useEffect(() => {
    const before = seen.current
    seen.current = latest?.state
    if (before !== undefined && latest && isActive(before) && !isActive(latest.state)) {
      void client.invalidateQueries({
        queryKey: workKeys.work(listingId),
        exact: true,
      })
      if (submissionId !== undefined)
        void client.invalidateQueries({
          queryKey: submissionKeys.detail(submissionId),
        })
    }
  }, [latest, client, listingId, submissionId])

  if (work.isError && isApiError(work.error) && work.error.status === 403) return null
  const name = view?.name || `#${listingId}`
  const run = (s: WorkStep, done: string) => {
    setDialogError(null)
    step.mutate(s, {
      onSuccess: () => {
        setDialog(null)
        toast.success(done)
      },
    })
  }
  const openDialog = (d: Dialogs) => {
    setDialogError(null)
    setDialog(d)
  }
  const busy = step.isPending
  // 说的就是下面那一次的（这件作品没定结论的、在排在发时账号在写）不重复列
  const own = (b: WorkBlocker) => latest !== undefined && ((b.code === 'operation_open' && (isActive(latest.state) || isOpen(latest.state))) || (b.code === 'account_busy' && isActive(latest.state)))
  const shown = (k: WorkOperationKind) => (view ? blockersFor(view.can, k).filter((b) => !own(b)) : [])
  const deleted = view?.deleted_on_netease ?? null
  // 网易上实际的预约时刻（网页上预约的也有）
  const appointed = view && view.appoint_online_time.trim() !== '' ? view.appoint_online_time : null
  const relevant = view ? relevantKinds(view) : []
  const offered = ALL_KINDS.filter((k) => (k === 'attach_master' ? view !== undefined && deleted === null && offersAttach(view) : relevant.includes(k)))

  let body: React.ReactNode
  if (work.isPending) body = <StateLine kind="loading">正在读取作品操作…</StateLine>
  else if (work.isError || !view) {
    body = (
      <StateLine
        kind="error"
        action={
          <Button size="sm" onClick={() => void work.refetch()} loading={work.isFetching}>
            重试
          </Button>
        }
      >
        {errorMessage(work.error, '读取失败')}
      </StateLine>
    )
  } else {
    const blocked = offered.filter((k) => !view.can[k] && shown(k).length > 0)
    // 此刻说不通的：收起来，按短词说明
    const others = deleted === null ? ALL_KINDS.filter((k) => !offered.includes(k) && shown(k).length > 0) : []
    const blockRow = (k: WorkOperationKind) => (
      <div key={k} className="flex min-w-0 flex-col gap-1 sm:flex-row sm:gap-3">
        <span className="w-16 shrink-0 text-xs text-ink3">{kindLabel(k)}</span>
        <Blockers
          list={shown(k)}
          className="min-w-0 flex-1"
          labelOf={(code) => (code === 'status_not_allowed' && selfTestBlocked(view.status, k) ? SELF_TEST_HINT : blockLabel(code))}
        />
      </div>
    )
    body = (
      <>
        <div className="flex flex-col gap-2.5 px-(--panel-x) py-3">
          {deleted !== null && (
            <p className="flex flex-wrap items-baseline gap-x-2.5 gap-y-1 rounded-md border border-bad/40 bg-badbg/50 px-3 py-2 text-sm">
              <span className="font-semibold text-bad">作品已在网易删除</span>
              <a href={`#work-op-${deleted}`} onClick={(e) => jumpToOp(e, deleted)} className="text-link">
                {`删除作品 #${deleted}`}
              </a>
            </p>
          )}
          <dl className="flex flex-wrap gap-x-6 gap-y-1">
            {deleted === null && (
              <Fact term="网易">
                <span className="inline-flex flex-wrap items-baseline gap-x-2">
                  <span className={cn(view.missing && 'text-warn')}>{statusText(view.status, view.status_label)}</span>
                  {appointed !== null && <StatusTag tone="warn">{`已预约 ${appointShort(appointed)} 上架`}</StatusTag>}
                </span>
              </Fact>
            )}
            {deleted === null && (
              <Fact term="最近一次提审">
                <ReviewTime text={view.apply_review_time} now={now} />
              </Fact>
            )}
            <Fact term="作品 ID">
              <code className="font-mono text-xs select-all">{view.item_id}</code>
            </Fact>
            {view.dlc && (
              <Fact term="主包">
                <span className="inline-flex flex-wrap items-baseline gap-2">
                  <WorkRef name={view.dlc.master_name} id={view.dlc.master_item_id} />
                  {view.dlc.has_missing && <MissingTag missing={view.dlc.missing} />}
                </span>
              </Fact>
            )}
          </dl>
          {deleted === null && <ReviewSection listingId={listingId} />}
          {blocked.length > 0 && <div className="flex flex-col gap-1.5">{blocked.map(blockRow)}</div>}
          {others.length > 0 && (
            <details className="motion-details group">
              <summary className="cursor-pointer text-xs text-ink3 select-none" title={isSelfTesting(view.status) ? SELF_TEST_HINT : undefined}>{`其余操作 · ${others.map(kindLabel).join('、')}`}</summary>
              <div className="mt-1.5 flex flex-col gap-1.5">{others.map(blockRow)}</div>
            </details>
          )}
          {latest && <OpCard op={latest} now={now} busy={busy} target={latest.id === targetOp} onStep={run} onOpen={openDialog} />}
        </div>
        {ops.length > 1 && (
          <ul aria-label="更早的操作" className="flex flex-col">
            {ops.slice(1).map((op) => (
              <OpRow key={op.id} op={op} now={now} target={op.id === targetOp} />
            ))}
          </ul>
        )}
        {work.hasNextPage && (
          <div className="border-t border-line px-(--panel-x) py-2">
            <Button size="sm" variant="ghost" loading={work.isFetchingNextPage} onClick={() => void work.fetchNextPage()}>
              更多
            </Button>
          </div>
        )}
      </>
    )
  }

  const masterNames = new Map((view?.master_candidates ?? []).map((c) => [c.item_id, c.name]))
  if (view?.dlc?.master_name) masterNames.set(view.dlc.master_item_id, view.dlc.master_name)
  if (suggestedMaster?.item_name) masterNames.set(suggestedMaster.item_id, suggestedMaster.item_name)
  return (
    <MasterNames value={masterNames}>
      <Panel>
        <PanelHeader
          title={title ?? '作品操作'}
          description={view ? `${view.account_label} · ${view.platform === 'pe' ? 'PE' : 'PC'}` : undefined}
          actions={
            view &&
            offered.length > 0 && (
              <>
                {offered.map((k) => (
                  <Button
                    key={k}
                    size="sm"
                    variant={k === 'apply_review' || k === 'online' ? 'primary' : k === 'delete' ? 'danger' : 'default'}
                    disabled={busy || !view.can[k]}
                    title={
                      view.can[k]
                        ? undefined
                        : shown(k)
                            .map((b) => blockLabel(b.code))
                            .join('、') || undefined
                    }
                    onClick={() => openDialog(k)}
                  >
                    {KIND_LABEL[k]}
                  </Button>
                ))}
              </>
            )
          }
        />
        {body}
        {view && (
          <>
            {(['apply_review', 'cancel_review'] as const).map((k) => (
              <StartDialog
                key={`${k}-${dialog === k ? 'open' : 'closed'}`}
                open={dialog === k}
                listingId={listingId}
                kind={k}
                name={name}
                pending={busy}
                error={dialogError}
                onCancel={() => setDialog(null)}
                onConfirm={(note) =>
                  run(
                    {
                      kind: 'start',
                      input: {
                        kind: k,
                        ...(k === 'apply_review' && note ? { note } : {}),
                        ...(submissionId === undefined ? {} : { submission_id: submissionId }),
                      },
                    },
                    k === 'apply_review' ? '已发起提审' : '已发起撤回提审',
                  )
                }
              />
            ))}
            {(['self_test', 'cancel_self_test'] as const).map((k) => (
              <SelfTestDialog
                key={`${k}-${dialog === k ? 'open' : 'closed'}`}
                open={dialog === k}
                listingId={listingId}
                kind={k}
                name={name}
                pending={busy}
                error={dialogError?.message ?? null}
                onCancel={() => setDialog(null)}
                onConfirm={(passCheck) =>
                  run(
                    {
                      kind: 'start',
                      input: {
                        kind: k,
                        ...(k === 'self_test' && passCheck ? { pass_check: true } : {}),
                        ...(submissionId === undefined ? {} : { submission_id: submissionId }),
                      },
                    },
                    k === 'self_test' ? '已发起自测' : '已发起取消自测',
                  )
                }
              />
            ))}
            {LIFECYCLE_KINDS.map((k) => (
              <LifecycleDialog
                key={`${k}-${dialog === k ? 'open' : 'closed'}`}
                open={dialog === k}
                listingId={listingId}
                kind={k}
                name={name}
                pending={busy}
                error={dialogError}
                onCancel={() => setDialog(null)}
                onConfirm={(input) =>
                  run(
                    {
                      kind: 'start',
                      input: { kind: k, ...input, ...(submissionId === undefined ? {} : { submission_id: submissionId }) },
                    },
                    `已发起${KIND_LABEL[k]}`,
                  )
                }
              />
            ))}
            <ChangePriceDialog
              key={dialog === 'change_price' ? 'price-open' : 'price-closed'}
              open={dialog === 'change_price'}
              listingId={listingId}
              name={name}
              pending={busy}
              error={dialogError}
              onCancel={() => setDialog(null)}
              onConfirm={(input) =>
                run(
                  {
                    kind: 'start',
                    input: { kind: 'change_price', ...input, ...(submissionId === undefined ? {} : { submission_id: submissionId }) },
                  },
                  '已发起改价',
                )
              }
            />
            <AttachDialog
              key={dialog === 'attach_master' ? 'attach-open' : 'attach-closed'}
              open={dialog === 'attach_master'}
              listingId={listingId}
              view={view}
              suggested={suggestedMaster}
              submissionId={submissionId ?? null}
              pending={busy}
              error={dialogError?.message ?? null}
              onCancel={() => setDialog(null)}
              onConfirm={(master, digest, lostAcknowledged) =>
                run(
                  {
                    kind: 'start',
                    input: {
                      kind: 'attach_master',
                      master_item_id: master,
                      list_digest: digest,
                      ...(lostAcknowledged ? { lost_acknowledged: true } : {}),
                      ...(submissionId === undefined ? {} : { submission_id: submissionId }),
                    },
                  },
                  '已发起挂到主包',
                )
              }
            />
          </>
        )}
        {latest && (
          <>
            <ConfirmQueueDialog
              open={dialog === 'confirm'}
              op={latest}
              name={name}
              pending={busy}
              error={typeof dialogError?.message === 'string' ? dialogError.message : null}
              onCancel={() => setDialog(null)}
              onConfirm={() => run({ kind: 'confirm', opId: latest.id }, '已确认排队，再发一次')}
            />
            <ResolveDialog
              key={dialog === 'done' || dialog === 'not_done' ? `resolve-${dialog}` : 'resolve-closed'}
              open={dialog === 'done' || dialog === 'not_done'}
              web={latest.can.resolve_needs_web}
              missing={latest.kind === 'attach_master' ? latest.missing.length : 0}
              title={dialog === 'done' ? `定结论：${opKindLabel(latest)}生效了` : `定结论：${opKindLabel(latest)}没生效`}
              consequence={
                dialog === 'done'
                  ? latest.kind === 'attach_master'
                    ? `记为已生效：这件作品记成「${latest.master_name || latest.master_item_id}」的副包。`
                    : latest.kind === 'delete'
                      ? '记为已生效：这件作品记成已在网易删除，之后不能再发起任何操作。'
                      : '记为已生效。'
                  : '记为没生效；之后能对这件作品再发起操作。'
              }
              confirmLabel={dialog === 'done' ? '生效了' : '没生效'}
              pending={busy}
              error={typeof dialogError?.message === 'string' ? dialogError.message : null}
              onCancel={() => setDialog(null)}
              onConfirm={() =>
                run(
                  {
                    kind: 'resolve',
                    opId: latest.id,
                    decision: dialog === 'done' ? 'done' : 'not_done',
                    confirmedWeb: latest.can.resolve_needs_web,
                    missingAcknowledged: latest.kind === 'attach_master' && latest.missing.length > 0,
                  },
                  '已定结论',
                )
              }
            />
          </>
        )}
      </Panel>
    </MasterNames>
  )
}

/** 作品操作的面板：没有 works.operate 的人不显示。suggestedMaster：提交资料里要挂的主包（挂到主包的默认主包）。 */
export function WorkPanel({ listingId, submissionId, title, suggestedMaster = null }: { listingId: number; submissionId?: number; title?: React.ReactNode; suggestedMaster?: SlaveRef | null }) {
  const can = useAccess()
  if (!can('operateWorks')) return null
  return <WorkPanelBody listingId={listingId} submissionId={submissionId} title={title} suggestedMaster={suggestedMaster} />
}

/** 提交详情「发往网易」里「主包未挂」旁边的挂到主包（同一个对话框；发起后作品操作的面板跟着往前走）。 */
export function AttachMasterAction({ listingId, submissionId, suggested, can }: { listingId: number; submissionId: number; suggested: SlaveRef | null; can: boolean }) {
  const work = useWork(listingId)
  const view = work.data?.pages[0]
  const [open, setOpen] = useState(false)
  const [error, setError] = useState<React.ReactNode>(null)
  const step = useWorkStep(listingId, {
    submissionId,
    onError: (e) => setError(blockedText(e)),
  })
  return (
    <>
      <Button
        size="sm"
        disabled={!can || !view || step.isPending}
        onClick={() => {
          setError(null)
          setOpen(true)
        }}
      >
        挂到主包
      </Button>
      {view && (
        <AttachDialog
          key={open ? 'attach-open' : 'attach-closed'}
          open={open}
          listingId={listingId}
          view={view}
          suggested={suggested}
          submissionId={submissionId}
          pending={step.isPending}
          error={error}
          onCancel={() => setOpen(false)}
          onConfirm={(master, digest, lostAcknowledged) =>
            step.mutate(
              {
                kind: 'start',
                input: {
                  kind: 'attach_master',
                  master_item_id: master,
                  list_digest: digest,
                  ...(lostAcknowledged ? { lost_acknowledged: true } : {}),
                  submission_id: submissionId,
                },
              },
              {
                onSuccess: () => {
                  setOpen(false)
                  toast.success('已发起挂到主包')
                },
              },
            )
          }
        />
      )}
    </>
  )
}
