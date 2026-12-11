import { useQueryClient } from '@tanstack/react-query'
import { useId, useRef, useState } from 'react'
import type * as React from 'react'
import { Link, useSearchParams } from 'react-router'
import { toast } from 'sonner'

import { confirmStaleOf } from '@/api/endpoints/periods'
import { errorIndexOf, errorMessage, isApiError } from '@/api/http'
import { periodKeys, useCalculatePeriod } from '@/api/queries/periods'
import { useAccess } from '@/app/access'
import { Num } from '@/components/app/num'
import { StatusTag } from '@/components/app/status-tag'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogBody,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { formatFen, formatMonthDay, formatShortDateTime } from '@/lib/format'
import { periodName } from '@/lib/period'
import type { AccountRow, CalcResult, PeriodConfirm, PeriodDetail } from '@/types/periods'

import { Callout } from './callout'
import { confirmRangesText, confirmSignature, confirmView, linkDisputesText, type ConfirmMark, type ConfirmView } from './confirm-model'
import { DISPUTE_KIND_LABEL, movedAmountText } from './dispute-model'
import { calcAck, calcPlan, componentName, driftTag, gapDaysText, recalcEffect, rowLabel } from './period-model'
import { SyncPeriodButton } from './period-sync-notice'
import type { PeriodSync } from './use-period-sync'

/*
 * 「计算分成」（POST /api/periods/{id}/calculate）。按下去之前把服务端会怎么判先摆出来，让人看清这次算哪几项、会覆盖什么、
 * 要确认什么：
 *
 * - 要不要确认、要确认什么，直接照详情里的待确认内容（confirm）画：拦计算的缺口、没裁决的流水争议、争议的关联日、这一期还没到的
 *   天数、结束之后没拿到过完整作品列表的「账号 × 平台」，各一段（没有的不出现），名字从详情里配（confirm-model）。不从各行的
 *   coverage 自己推——看到的和提交的是同一份；关联日多出来的量（订单、净钻石）也用这一份里的；
 * - 确认照算带 confirm_incomplete 和这一份 confirm。服务端在计算的事务里按此刻的库重算一份比较，不一样时回答 409 confirm_stale
 *   和此刻的内容：对话框不关，改成照此刻的画，新增的、变了的标出来，少了的数一下，勾选复位，让人重新确认；
 * - 勾选框是对着显示的那一份勾的：显示的换了（详情刷新了、confirm_stale 带回了新的）就复位；
 * - 页面上的数据过时了（刚才补上了、又出现了缺口）、本来不用确认的被服务端拒了（flow_incomplete 等）：把它的原话放进对话框、刷新详情，
 *   改成要确认的样子；
 * - 已经算过的：重新计算会换用现在的流水和比例、覆盖定格的结果，确认里写第 6 节的那一句——和「改到账」（在定格的数据上
 *   重新分配）分开。
 * 失败时对话框不关。
 */

/** 页头的「计算分成」按钮（已结算的期是「重新计算」）。 */
export function CalculateButton({ detail, onOpen }: { detail: PeriodDetail; onOpen: () => void }) {
  const plan = calcPlan(detail)
  const settled = detail.status === 'settled'
  return (
    <Button variant={settled || plan.verdict === 'nothing' ? 'default' : 'primary'} onClick={onOpen}>
      {settled ? '重新计算' : '计算分成'}
    </Button>
  )
}

/** 这次要算的「账号 × 平台」：到账、首次计算还是覆盖哪一次的结果、流水缺几天、争议几天、关联几天、作品列表、算过之后实时比定格多少钻。 */
function PlanTable({ rows, itemList }: { rows: readonly AccountRow[]; itemList: readonly AccountRow[] }) {
  return (
    <Table density="compact" className="rounded-md border border-line">
      <TableCaption>这次计算的账号与平台</TableCaption>
      <TableHeader>
        <TableRow>
          <TableHead>账号 · 平台</TableHead>
          <TableHead numeric>到账（元）</TableHead>
          <TableHead>计算</TableHead>
          <TableHead>流水</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {rows.map((row) => {
          const missing = row.coverage?.incomplete ? row.coverage.missing_days : 0
          const disputed = row.coverage?.disputed_days ?? 0
          const linked = row.coverage?.linked_days ?? 0
          const unlisted = itemList.includes(row)
          const drift = driftTag(row)
          return (
            <TableRow key={`${row.account_id}-${row.platform}`}>
              <TableRowHeader className="whitespace-nowrap">{rowLabel(row)}</TableRowHeader>
              <TableCell numeric>
                <Num value={row.bank_amount_fen ?? 0} kind="fen" />
              </TableCell>
              <TableCell className="whitespace-nowrap">
                {row.calculated ? (
                  <StatusTag tone="warn">{`覆盖 ${formatShortDateTime(row.calculated_at)}`}</StatusTag>
                ) : (
                  <span className="text-ink2">首次</span>
                )}
              </TableCell>
              <TableCell>
                <span className="inline-flex flex-wrap gap-1">
                  {missing > 0 && <StatusTag tone="warn">{`缺 ${missing} 天`}</StatusTag>}
                  {disputed > 0 && <StatusTag tone="warn">{`争议 ${disputed} 天`}</StatusTag>}
                  {linked > 0 && <StatusTag tone="warn">{`关联 ${linked} 天`}</StatusTag>}
                  {unlisted && <StatusTag tone="warn">作品列表未核对</StatusTag>}
                  {drift && <StatusTag tone="warn">{drift}</StatusTag>}
                  {missing === 0 && disputed === 0 && linked === 0 && !unlisted && !drift && <span className="text-ink3">—</span>}
                </span>
              </TableCell>
            </TableRow>
          )
        })}
      </TableBody>
    </Table>
  )
}

/** 和刚才看到的那一份比：新增的、变了的（confirm_stale 之后）。 */
function Mark({ mark }: { mark: ConfirmMark }) {
  if (mark === null) return null
  return (
    <StatusTag tone="warn" className="ml-1.5">
      {mark === 'new' ? '新增' : '已变化'}
    </StatusTag>
  )
}

/** 一段：标题（几项）和一列事实。 */
function ConfirmPart({ title, children, action }: { title: string; children: React.ReactNode; action?: React.ReactNode }) {
  return (
    <Callout title={title}>
      <ul className="flex flex-col gap-1">{children}</ul>
      {action && <span className="mt-1 flex flex-wrap items-center gap-2">{action}</span>}
    </Callout>
  )
}

/** 照待确认内容画的几段：缺口、争议、关联日、还没到的天数、作品列表；各段只在有内容时出现。 */
function ConfirmParts({ view, detail, sync, onLeave }: { view: ConfirmView; detail: PeriodDetail; sync: PeriodSync; onLeave: () => void }) {
  const can = useAccess()
  const [params] = useSearchParams()
  const { period } = detail
  const name = periodName(period)
  const disputesHref = (() => {
    const next = new URLSearchParams(params)
    next.delete('tab')
    next.set('disputes', '1')
    return `?${next.toString()}`
  })()
  const short = (day: string) => (day.slice(0, 4) === String(period.year) ? formatMonthDay(day) : day)
  return (
    <>
      {view.gaps.length > 0 && (
        <ConfirmPart
          title={`流水未拉全 · ${view.gaps.length} 个组件，照算会少算`}
          action={
            <>
              {sync.allowed ? <SyncPeriodButton sync={sync} size="sm" /> : <span className="text-xs">无发起拉取的权限</span>}
              {sync.running && <StatusTag status="inProgress">正在拉取</StatusTag>}
              {can('accounts') && (
                <Link to="/system/accounts" onClick={onLeave} className="text-link text-xs">
                  网易账号
                </Link>
              )}
            </>
          }
        >
          {view.gaps.map((g) => (
            <li key={g.key} className="tabular-nums">
              <span className="font-medium">{g.where.label}</span>
              {` · ${componentName(g.where)}${g.where.item_id ? `（${g.where.item_id}）` : ''}：${confirmRangesText(g.ranges, period.year)}`}
              <Mark mark={g.mark} />
            </li>
          ))}
        </ConfirmPart>
      )}
      {view.disputes.length > 0 && (
        <ConfirmPart
          title={`流水争议 · ${view.disputes.length} 天，照算按库里的值`}
          action={
            <Link to={disputesHref} onClick={onLeave} className="text-link text-xs">
              流水争议
            </Link>
          }
        >
          {view.disputes.map((d) => (
            <li key={d.key} className="tabular-nums">
              {d.where.label && <span className="font-medium">{d.where.label}</span>}
              {d.dispute
                ? ` · ${componentName(d.where)} ${short(d.dispute.day)} ${DISPUTE_KIND_LABEL[d.dispute.kind] ?? d.dispute.kind}：${
                    d.dispute.stored_missing ? '库里没有' : `库里 ${d.dispute.stored_orders} 单`
                  }、上游 ${d.dispute.upstream_orders} 单`
                : d.where.name}
              <Mark mark={d.mark} />
            </li>
          ))}
        </ConfirmPart>
      )}
      {view.links.length > 0 && (
        <ConfirmPart title={`争议关联日 · ${view.links.length} 天，所属的争议还没裁决`}>
          {view.links.map((k) => (
            <li key={k.key} className="tabular-nums">
              <span className="font-medium">{k.where.label}</span>
              {` · ${componentName(k.where)} ${short(k.day)} ${movedAmountText(k.entry)}`}
              {k.link && `，对应的争议在 ${linkDisputesText(k.link, name, period.year)}`}
              <Mark mark={k.mark} />
            </li>
          ))}
        </ConfirmPart>
      )}
      {view.unfinished.days > 0 && (
        <Callout
          title={
            <>
              {`本期 ${formatMonthDay(period.end_day)} 结束，还有 ${view.unfinished.days} 天流水未到`}
              <Mark mark={view.unfinished.changed ? 'changed' : null} />
            </>
          }
        />
      )}
      {view.itemLists.length > 0 && (
        <ConfirmPart title="本期结束后未拿到完整的作品列表">
          {view.itemLists.map((l) => (
            <li key={l.key} className="tabular-nums">
              <span className="font-medium">{l.label}</span>
              {l.complete_at ? ` · 最近一次 ${formatShortDateTime(l.complete_at)}` : ' · 没拿到过'}
              <Mark mark={l.mark} />
            </li>
          ))}
        </ConfirmPart>
      )}
    </>
  )
}

/** 照算的一行缺了什么：「缺 3 天、争议 3 天、关联 1 天」。 */
const what = (r: CalcResult['incomplete'][number]) =>
  [r.missing_days > 0 ? `缺 ${r.missing_days} 天` : '', r.disputed_days > 0 ? `争议 ${r.disputed_days} 天` : '', r.linked_days > 0 ? `关联 ${r.linked_days} 天` : '']
    .filter(Boolean)
    .join('、')

/** 成功后的提示（事实）：算了几项、分了多少；照算的、还没结束的、有作品已经消失的也写出来。 */
function announce(name: string, result: CalcResult, all: boolean) {
  const parts = [`${result.rows} 项`]
  if (all) parts.push(`可分配 ${formatFen(result.distributable_fen)}`, `公账 ${formatFen(result.company_fen)}`)
  const notes: string[] = []
  if (result.incomplete.length > 0) {
    notes.push(`照算：${result.incomplete.map((r) => `${rowLabel(r)} ${what(r)}`).join('；')}（已记入审计日志）`)
  }
  if (result.unfinished_days > 0) notes.push(`还有 ${result.unfinished_days} 天流水未到`)
  if (result.item_list_unverified.length > 0) notes.push(`作品列表未核对：${result.item_list_unverified.map(rowLabel).join('、')}`)
  if (result.vanished.length > 0) notes.push(`作品已消失、未拉全：${result.vanished.map(rowLabel).join('、')}`)
  const description = [parts.join(' · '), ...notes].join('；')
  if (notes.length > 0) toast.warning(`${name}分成已计算`, { description })
  else toast.success(`${name}分成已计算`, { description })
}

/** 服务端拒绝、确认后可以照算的三种（页面上的数据过时了时会遇到）。 */
const SERVER_BLOCKS = new Set(['flow_incomplete', 'period_not_ended', 'item_list_unverified'])

/** 没有要确认的（拿不到待确认内容时同样当作没有）。 */
const EMPTY_CONFIRM: PeriodConfirm = { empty: true, gaps: [], disputes: [], links: [], unfinished_days: 0, item_lists: [] }

type CalculateDialogProps = {
  detail: PeriodDetail
  sync: PeriodSync
  open: boolean
  onOpenChange: (open: boolean) => void
}

/** 计算分成的对话框（页头的按钮、流水检查里的「重新计算」都打开它）。 */
export function CalculateDialog({ detail, sync, open, onOpenChange }: CalculateDialogProps) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-w-xl">
        {open && <CalculateContent detail={detail} sync={sync} onClose={() => onOpenChange(false)} />}
      </DialogContent>
    </Dialog>
  )
}

/** 对话框里的内容：每次打开重新挂载（勾选、错误都从头开始）。 */
function CalculateContent({ detail, sync, onClose }: { detail: PeriodDetail; sync: PeriodSync; onClose: () => void }) {
  const can = useAccess()
  const client = useQueryClient()
  const checkboxId = useId()
  const [error, setError] = useState<string | null>(null)
  /** 服务端说流水没拉全、有争议、还没结束、作品列表没核对（页面上的数据过时了）时的原话：要勾选确认才能照算。 */
  const [serverBlock, setServerBlock] = useState<string | null>(null)
  /** 409 confirm_stale：此刻的待确认内容、提交时那一份（用来标出变化）和服务端的说明。之后照此刻的画。 */
  const [stale, setStale] = useState<{ current: PeriodConfirm; previous: PeriodConfirm; message: string } | null>(null)
  /** 勾选框是对着哪一份待确认内容勾的（指纹）；显示的换了就不算勾过。 */
  const [ackFor, setAckFor] = useState<string | null>(null)
  /** 提交的那一份（confirm_stale 时和此刻的比）。 */
  const submitted = useRef<PeriodConfirm | null>(null)
  const { period } = detail
  const plan = calcPlan(detail)
  const name = `${periodName(period)} 结算期`
  const shown = stale?.current ?? detail.confirm ?? EMPTY_CONFIRM
  const signature = confirmSignature(shown)
  const confirmed = ackFor === signature
  const calculate = useCalculatePeriod(period.id, {
    onError: (e) => {
      const current = confirmStaleOf(e)
      if (current) {
        setStale({ current, previous: submitted.current ?? shown, message: errorMessage(e, '待确认的内容已有变化') })
        setAckFor(null)
        void client.invalidateQueries({ queryKey: periodKeys.detail(period.id) })
        return
      }
      if (isApiError(e) && SERVER_BLOCKS.has(e.code)) {
        setServerBlock(e.message)
        setAckFor(null)
        void client.invalidateQueries({ queryKey: periodKeys.detail(period.id) })
        return
      }
      // 扣除算不下去：错误体的 index 指出是扣除项的第几项，说明里没写名字时补上
      const at = errorIndexOf(e)
      const item = at === null ? undefined : detail.deductions?.items[at]
      const message = errorMessage(e, '计算失败')
      setError(item && !message.includes(item.name) ? `${message}（扣除项「${item.name}」）` : message)
      if (item) void client.invalidateQueries({ queryKey: periodKeys.detail(period.id) })
    },
  })
  const needsConfirm = !shown.empty || serverBlock !== null
  const recalculating = plan.recalculating.length > 0
  const view = confirmView(shown, detail, stale?.previous ?? null)

  const submit = () => {
    if (calculate.isPending) return
    setError(null)
    submitted.current = shown
    calculate.mutate(needsConfirm ? { confirm_incomplete: true, confirm: shown } : {}, {
      onSuccess: (result) => {
        onClose()
        announce(name, result, can('incomeAll'))
      },
    })
  }

  return (
    <>
      <DialogHeader>
        <DialogTitle>{`${recalculating ? '重新计算' : '计算'} ${name}`}</DialogTitle>
        {recalculating && <DialogDescription>{recalcEffect(plan.recalculating.length)}</DialogDescription>}
      </DialogHeader>
      <DialogBody className="flex flex-col gap-3">
        {plan.verdict === 'nothing' ? (
          <p className="text-sm text-ink2">未录入到账</p>
        ) : (
          <>
            <p className="text-sm text-ink2 tabular-nums">{`${plan.rows.length} 项 · 比例按结算日 ${formatMonthDay(period.end_day)} 生效的一套`}</p>
            <PlanTable rows={plan.rows} itemList={plan.itemList} />
            {plan.missing.length > 0 && (
              <p className="text-sm text-ink2">{`不参与：${plan.missing.map(rowLabel).join('、')}（未录入到账）`}</p>
            )}
            {plan.unverified.length > 0 && (
              <p className="text-sm text-ink2">{`不参与：${plan.unverified.map(rowLabel).join('、')}（待核对）`}</p>
            )}
            {plan.vanished.length > 0 && !needsConfirm && (
              <Callout tone="neutral" title="作品已消失、流水未拉全（不阻断）">
                <GapVanished rows={plan.vanished} year={period.year} />
              </Callout>
            )}
            {stale && <Callout tone="bad" title={stale.message}>{view.removed > 0 && <p>{`少了 ${view.removed} 项`}</p>}</Callout>}
            {serverBlock && (
              <Callout tone="bad" title="服务端拒绝计算">
                <p>{serverBlock}</p>
              </Callout>
            )}
            {needsConfirm && (
              <div className="flex flex-col gap-3">
                <ConfirmParts view={view} detail={detail} sync={sync} onLeave={onClose} />
                <div className="flex items-start gap-2">
                  <input
                    id={checkboxId}
                    type="checkbox"
                    checked={confirmed}
                    onChange={(event) => setAckFor(event.target.checked ? signature : null)}
                    className="mt-0.5 size-4 shrink-0 accent-acc"
                  />
                  <label htmlFor={checkboxId} className="text-sm text-ink select-none">
                    {calcAck(shown)}
                  </label>
                </div>
              </div>
            )}
          </>
        )}
        {error && (
          <p role="alert" className="text-sm text-bad">
            {error}
          </p>
        )}
      </DialogBody>
      <DialogFooter>
        <DialogClose render={<Button disabled={calculate.isPending} />}>取消</DialogClose>
        {plan.verdict !== 'nothing' && (
          <Button
            variant={needsConfirm ? 'danger' : 'primary'}
            loading={calculate.isPending}
            disabled={needsConfirm && !confirmed}
            onClick={submit}
          >
            {needsConfirm ? '确认照算' : recalculating ? '重新计算并覆盖' : '计算分成'}
          </Button>
        )}
      </DialogFooter>
    </>
  )
}

/** 只提醒的缺口（已经从作品列表消失的，没卖过的、或者消失那天以后的日子）。 */
function GapVanished({ rows, year }: { rows: readonly AccountRow[]; year: number }) {
  return (
    <ul className="flex flex-col gap-0.5">
      {rows.flatMap((row) =>
        (row.coverage?.gaps ?? [])
          .filter((g) => !g.blocking)
          .map((g) => (
            <li key={`${row.account_id}-${row.platform}-${g.component_id}`} className="tabular-nums">
              {`${rowLabel(row)} · ${componentName(g)} 缺 ${g.missing_days} 天：${gapDaysText(g, year)}`}
            </li>
          )),
      )}
    </ul>
  )
}
