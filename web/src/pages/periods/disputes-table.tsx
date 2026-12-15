import { useQueries, useQuery, useQueryClient } from '@tanstack/react-query'
import { Ellipsis } from 'lucide-react'
import { Fragment, useEffect, useId, useRef, useState } from 'react'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { disputesChangedOf } from '@/api/endpoints/disputes'
import { errorMessage, isApiError } from '@/api/http'
import { componentQuery, refreshAfterSync, useSyncComponent } from '@/api/queries/components'
import { disputeKeys, disputesQuery, useResolveDisputes } from '@/api/queries/disputes'
import { periodKeys } from '@/api/queries/periods'
import { syncKeys, syncSettingsQuery } from '@/api/queries/sync'
import { useAccess } from '@/app/access'
import { BlockError } from '@/components/app/block-boundary'
import { StateLine } from '@/components/app/empty-state'
import { Num } from '@/components/app/num'
import { sortGroups } from '@/components/app/sort'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { Button } from '@/components/ui/button'
import { Dialog, DialogBody, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { dayOf } from '@/lib/bjtime'
import { formatFullDateTime, formatInteger, formatMonthDay, formatStamp } from '@/lib/format'
import { backgroundStartedOutcome, componentJobOutcome, syncErrorOutcome, syncResultOutcome } from '@/pages/components/component-model'
import { SyncVanishedDialog } from '@/pages/components/sync-vanished-dialog'
import { announceSyncOutcome } from '@/pages/components/use-component-sync'
import { useVanishedSync, type VanishedTarget } from '@/pages/components/use-vanished-sync'
import { useTrackedJob } from '@/pages/system/sync-watcher'
import type { FlowDispute } from '@/types/flow'
import type { AccountRow } from '@/types/periods'

import {
  DISPUTE_KIND_LABEL,
  KEEP_NEEDS_PULL,
  changeMarks,
  disputeGroups,
  groupDaysText,
  groupSelection,
  keepBlock,
  keepListed,
  mergeCurrent,
  pullEntries,
  pullTargets,
  resolvePlan,
  toggleGroup,
  type DisputeDecision,
  type PullTarget,
  type ResolvePlan,
} from './dispute-model'
import { LinkedDays, MovedDayText } from './linked-day'
import { componentName, platformLabel, rowLabel } from './period-model'
import { DISPUTE_COLUMNS, disputeSortValue } from './period-sort'
import { SyncPeriodButton } from './period-sync-notice'
import type { PeriodSync } from './use-period-sync'

/*
 * 流水检查的第三张表「流水争议」：重拉时网易给的某一天比库里少，库里的值保留、那一天只算争议（不算缺失），等人裁决。没裁决的拦默认计算。
 * 数据取 GET /api/flow/disputes?period_id=，裁决走 POST /api/flow/disputes/resolve（要身份确认：请求层弹出，确认后原样重发；
 * 确认对话框在这期间一直开着，取消后不写错误）。
 *
 * - 可以勾选多行一起裁决（表上方的两个按钮）；同一批（同一个 batch）的几天排在一起、左边一条竖线连着，组头有「整组」的勾选；
 * - 每行有上游候选值的取数时刻（悬停看最近一次看到的时刻）；这批争议有关联日（这批争议挂着期间订单变多过的日子，可能在别的期）时，
 *   组头（单独一天的在组件下面）写「关联：组件 日子 多 N 单」，在别的期的带期名、可以点进去；
 * - 操作两个：保留库里的、采用上游的（每行的菜单里裁决这一天）。相邻日不可信（untrusted）的只能采用上游的：选中的里有它时
 *   「保留库里的」不可用，旁边写原因；它那一行的菜单里「保留库里的」不可用。库里没有这一天的（stored_missing）库里那一格写「库里没有」。
 *   确认里一句后果，采用上游的列出将被改写的日子和前后值、这批的关联日（变多之前和此刻）；
 *   只选了一组里的一部分时，后果里写上没选的天数（跨日的更正要整组采用）；
 * - 裁决带上确认时看到的每一条的版本（seen）。服务端回答 409 dispute_changed（候选值又变了、这批的关联日变了、有的了结了）时
 *   关掉确认，用回答里此刻的各条刷新表（关联日在各条的 linked_days 里，跟着换），变了的行按变的是什么标「候选值已变化」
 *   「关联日已变化」，关联日变了的组头也标；选择清空，让人重新选、重新确认；不自动重发；
 * - 保留库里的之前，所在的「组件 × 平台」要在候选值那一次之后拉到过它能拉到的最后一天：服务端回答 409 keep_needs_pull 时关掉
 *   确认，表上方一行写服务端的原话（按差什么分了几类，原样显示、不解析；再被拒时换成新的那一句），后面跟拉取的入口
 *   （要 sync.manage）：还在作品列表里的，最早的争议日在立即拉取的窗口（回补天数）之内给「拉取 组件名」（立即拉取一个组件，
 *   转到后台的照旧按任务编号盯着），之外的（或回补天数拿不到）给「重新拉取这一期」；已消失的给「补拉…」（补拉已消失的平台，
 *   争议那天的后一天拉到消失那天）；账号停用、设了跳过拉取的，以及前端拿不准的（看不到组件的平台信息、不知道账号启没启用）
 *   不给入口。拉完刷新争议和详情；选择留着，由人再点一次保留。不自动重发；
 * - 裁决之后详情、流水都刷新（缺口、进度、能不能算都会变）。没有 income.manage 的人看得到表，没有勾选和操作。
 */

/** 库里没有这一天（相邻日不可信的才会有）。 */
function StoredMissing() {
  return <span className="whitespace-nowrap text-ink3">库里没有</span>
}

/** 「196 单 · 66,640」：单数和净钻石。 */
function OrdersAndNet({ orders, net }: { orders: number; net: number }) {
  return (
    <span className="whitespace-nowrap tabular-nums">
      <Num value={orders} />
      <span className="text-ink3"> 单 · </span>
      <Num value={net} kind="diamonds" />
    </span>
  )
}

type DialogProps = {
  plan: ResolvePlan | null
  period: string
  year: number
  onClose: (done: boolean) => void
  /** 409 dispute_changed：此刻的各条（可能为空）和服务端的说明。 */
  onChanged: (plan: ResolvePlan, current: FlowDispute[], message: string) => void
  /** 409 keep_needs_pull：服务端的原话（什么都没改）。 */
  onNeedsPull: (plan: ResolvePlan, message: string) => void
}

function ResolveDialog({ plan, period, year, onClose, onChanged, onNeedsPull }: DialogProps) {
  const [error, setError] = useState<string | null>(null)
  const cancelRef = useRef<HTMLButtonElement>(null)
  const resolve = useResolveDisputes({
    onError: (e) => {
      const current = disputesChangedOf(e)
      if (current && plan) {
        setError(null)
        resolve.reset()
        onChanged(plan, current, errorMessage(e, '选中的流水争议已有变化'))
        return
      }
      if (isApiError(e) && e.code === KEEP_NEEDS_PULL && plan) {
        setError(null)
        resolve.reset()
        onNeedsPull(plan, e.message)
        return
      }
      setError(errorMessage(e, '裁决失败'))
    },
  })
  const pending = resolve.isPending
  const close = (done: boolean) => {
    setError(null)
    resolve.reset()
    onClose(done)
  }
  const short = (day: string) => (day.slice(0, 4) === String(year) ? formatMonthDay(day) : day)
  return (
    <Dialog open={plan !== null} onOpenChange={(next) => !next && !pending && close(false)} disablePointerDismissal>
      <DialogContent className="max-w-lg" initialFocus={cancelRef}>
        {plan && (
          <>
            <DialogHeader>
              <DialogTitle>{plan.title}</DialogTitle>
              <DialogDescription>{plan.consequence}</DialogDescription>
            </DialogHeader>
            {plan.changes.length > 0 && (
              <DialogBody className="flex flex-col gap-3">
                <Table density="compact" className="rounded-md border border-line">
                  <TableCaption>将被改写的日子</TableCaption>
                  <TableHeader>
                    <TableRow>
                      <TableHead>组件</TableHead>
                      <TableHead>日期</TableHead>
                      <TableHead numeric>改前</TableHead>
                      <TableHead numeric>改后</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {plan.changes.map(({ dispute, before, after }) => (
                      <TableRow key={dispute.id}>
                        <TableRowHeader className="font-normal">{componentName({ name: dispute.component_name, item_id: dispute.item_id })}</TableRowHeader>
                        <TableCell className="tabular-nums">{short(dispute.day)}</TableCell>
                        <TableCell numeric className="text-ink2">
                          {dispute.stored_missing ? <StoredMissing /> : <OrdersAndNet orders={before.orders} net={before.net} />}
                        </TableCell>
                        <TableCell numeric className="font-medium">
                          <OrdersAndNet orders={after.orders} net={after.net} />
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
                {plan.linked.length > 0 && (
                  <Table density="compact" className="rounded-md border border-line">
                    <TableCaption>争议关联日</TableCaption>
                    <TableHeader>
                      <TableRow>
                        <TableHead>关联日</TableHead>
                        <TableHead numeric>变多之前</TableHead>
                        <TableHead numeric>此刻</TableHead>
                      </TableRow>
                    </TableHeader>
                    <TableBody>
                      {plan.linked.map((m) => (
                        <TableRow key={`${m.component_id}-${m.platform}-${m.day}`}>
                          <TableRowHeader className="font-normal">
                            <MovedDayText day={m} period={period} year={year} />
                          </TableRowHeader>
                          <TableCell numeric className="text-ink2">
                            <OrdersAndNet orders={m.old_orders} net={m.old_net_diamonds} />
                          </TableCell>
                          <TableCell numeric>
                            <OrdersAndNet orders={m.new_orders} net={m.new_net_diamonds} />
                          </TableCell>
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                )}
              </DialogBody>
            )}
            {error && (
              <p role="alert" className="px-5 pt-3 text-sm text-bad">
                {error}
              </p>
            )}
            <DialogFooter>
              <Button ref={cancelRef} onClick={() => close(false)} disabled={pending}>
                取消
              </Button>
              <Button
                variant={plan.danger ? 'danger' : 'primary'}
                loading={pending}
                onClick={() => {
                  setError(null)
                  resolve.mutate(
                    { decision: plan.decision, ids: plan.ids, seen: plan.seen },
                    {
                      onSuccess: (result) => {
                        toast.success(`${plan.confirm} ${formatInteger(result.resolved.length)} 天`)
                        close(true)
                      },
                    },
                  )
                }}
              >
                {plan.confirm}
              </Button>
            </DialogFooter>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}

/**
 * 保留被 keep_needs_pull 拦下后的拉取入口（pullEntries 判断）：立即拉取一个组件、重新拉取这一期、补拉已消失的平台。
 * 组件的平台信息要 items.view 才拿得到，拿不到时那个组件不给入口；回补天数（拉取设置，任何完整会话都能读）拿不到时，
 * 还在列表里的一律给「重新拉取这一期」。
 */
function PullEntries({
  targets,
  accounts,
  sync,
  onVanished,
}: {
  targets: readonly PullTarget[]
  accounts: readonly Pick<AccountRow, 'account_id' | 'platform' | 'account_active'>[]
  sync: PeriodSync
  onVanished: (target: VanishedTarget) => void
}) {
  const can = useAccess()
  const ids = [...new Set(targets.map((t) => t.componentId))]
  const components = useQueries({ queries: ids.map((id) => ({ ...componentQuery(id), enabled: can('components') })) })
  const settings = useQuery(syncSettingsQuery())
  if (settings.isPending) return null
  const entries = pullEntries(
    targets,
    (id) => components[ids.indexOf(id)]?.data?.platforms,
    (accountId, platform) => accounts.find((a) => a.account_id === accountId && a.platform === platform)?.account_active,
    { backfillDays: settings.data?.backfill_days ?? null, today: dayOf(liveNowSeconds()) },
  )
  return entries.map((e) => {
    if (e.kind === 'pull') return <PullButton key={`pull-${e.componentId}`} componentId={e.componentId} name={e.name} />
    if (e.kind === 'period') return sync.allowed ? <SyncPeriodButton key="period" sync={sync} size="sm" /> : null
    return (
      <Button
        key={`vanished-${e.componentId}-${e.platform}`}
        size="xs"
        onClick={() => onVanished({ componentId: e.componentId, name: e.name, platform: e.platform, from: e.from, to: e.to })}
      >
        {`补拉 ${e.name} ${platformLabel(e.platform)}…`}
      </Button>
    )
  })
}

/**
 * 「拉取 组件名」：立即拉取这个组件（POST /api/components/{id}/sync）。拉完了（200）说结果、刷新争议和详情；
 * 转到后台的（202）按任务编号盯着，结束了再说结果、刷新。不自动重发保留。
 */
function PullButton({ componentId, name }: { componentId: number; name: string }) {
  const client = useQueryClient()
  const [jobId, setJobId] = useState<string | null>(null)
  const job = useTrackedJob(jobId)
  const finished = jobId !== null && (job.data?.status === 'finished' || job.isError)
  const result = job.data?.status === 'finished' ? job.data.result : null
  const settled = useRef<string | null>(null)
  useEffect(() => {
    if (!finished || jobId === null || settled.current === jobId) return
    settled.current = jobId
    void refreshAfterSync(client).then(() =>
      announceSyncOutcome(result ? componentJobOutcome(name, result) : { kind: 'nothing', title: `${name}的后台拉取已结束`, description: '' }),
    )
  }, [finished, jobId, result, client, name])
  const sync = useSyncComponent(componentId, {
    onError: (error) =>
      announceSyncOutcome(isApiError(error) ? syncErrorOutcome(name, error) : { kind: 'error', title: `没能拉取${name}`, description: errorMessage(error) }),
  })
  const run = () =>
    sync.mutate(undefined, {
      onSuccess: (outcome) => {
        if (outcome.kind === 'done') {
          announceSyncOutcome(syncResultOutcome(name, outcome.result))
          return
        }
        client.setQueryData(syncKeys.job(outcome.job.id), outcome.job)
        setJobId(outcome.job.id)
        announceSyncOutcome(backgroundStartedOutcome(name))
      },
    })
  const busy = sync.isPending || (jobId !== null && !finished)
  return (
    <Button size="xs" loading={busy} disabled={busy} onClick={run}>
      {`拉取 ${name}`}
    </Button>
  )
}

type TableProps = {
  periodId: number
  /** 这一期的名字（「2026-11」）：关联日在别的期时写期名。 */
  period: string
  year: number
  /** 接口说一共几天（各「账号 × 平台」的 disputed_days 之和）：列表还没取到时按它占位。 */
  days: number
  manage: boolean
  /** 地址里带着 ?disputes=1：表出来后滚到这里。 */
  focus: boolean
  /** 详情里各「账号 × 平台」启没启用（保留之前拉取的入口看它）。 */
  accounts: readonly Pick<AccountRow, 'account_id' | 'platform' | 'account_active'>[]
  /** 重新拉取这一期（保留之前要拉的日子落在立即拉取的窗口之外时的入口）。 */
  sync: PeriodSync
}

/** 流水争议表（带勾选、整组、两种裁决）。 */
export function DisputesTable({ periodId, period, year, days, manage, focus, accounts, sync }: TableProps) {
  const client = useQueryClient()
  const can = useAccess()
  const vanished = useVanishedSync()
  const [pulling, setPulling] = useState<VanishedTarget | null>(null)
  const query = useQuery(disputesQuery({ period_id: periodId }))
  const list = query.data ?? []
  const [picked, setPicked] = useState<ReadonlySet<number>>(() => new Set())
  const [plan, setPlan] = useState<ResolvePlan | null>(null)
  /** 上一次裁决被 dispute_changed 拦下：变了的各条（变的是什么）和服务端的说明。重新打开确认时清掉。 */
  const [changed, setChanged] = useState<{ marks: ReadonlyMap<number, string>; message: string } | null>(null)
  /** 上一次保留被 keep_needs_pull 拦下：服务端的原话和要先拉的组件。重新打开确认时清掉。 */
  const [needsPull, setNeedsPull] = useState<{ message: string; targets: PullTarget[] } | null>(null)
  const ref = useRef<HTMLDivElement>(null)
  const allId = useId()
  const now = liveNowSeconds()
  const selected = keepListed(picked, list)
  // 同一批的几天是一组：组跟着组里排在最前的那一天走，组内也按这一列排
  const sort = useTableSort('disputes_sort', DISPUTE_COLUMNS)
  const groups = sortGroups(disputeGroups(list), sort.sort, (g) => g.lines, (g, lines) => ({ ...g, lines }), disputeSortValue, (d) => d.id)

  useEffect(() => {
    if (focus && query.isSuccess) ref.current?.scrollIntoView({ block: 'start' })
  }, [focus, query.isSuccess])

  if (query.isPending) return <StateLine kind="loading">{`正在读取流水争议（${formatInteger(days)} 天）…`}</StateLine>
  if (query.isError) return <BlockError what="流水争议" error={query.error} onRetry={() => void query.refetch()} retrying={query.isFetching} />
  if (list.length === 0) return <StateLine>无待裁决的争议</StateLine>

  const open = (decision: DisputeDecision, ids: readonly number[]) => {
    setChanged(null)
    setNeedsPull(null)
    setPlan(resolvePlan(list, ids, decision))
  }
  /** 保留之前要先拉到今天：关掉确认，写服务端的原话、给拉取的入口；选择留着，由人再点一次保留。 */
  const onNeedsPull = (stale: ResolvePlan, message: string) => {
    setNeedsPull({ message, targets: pullTargets(list, stale.ids) })
    setPlan(null)
  }
  /** 版本对不上：表换成此刻的各条、标出变了的，选择清空，详情跟着刷新（缺口、能不能算可能也变了）。 */
  const onChanged = (stale: ResolvePlan, current: FlowDispute[], message: string) => {
    client.setQueryData(disputeKeys.list({ period_id: periodId }), (old: FlowDispute[] | undefined) => mergeCurrent(old ?? [], stale.seen, current))
    void client.invalidateQueries({ queryKey: disputeKeys.all })
    void client.invalidateQueries({ queryKey: periodKeys.detail(periodId) })
    setChanged({ marks: changeMarks(list, stale.seen, current), message: current.length === 0 ? `${message}：选中的已全部了结` : message })
    setNeedsPull(null)
    setPicked(new Set())
    setPlan(null)
  }
  const allState = selected.size === 0 ? 'none' : selected.size === list.length ? 'all' : 'some'
  const keepBlocked = keepBlock(list, selected)
  const columns = manage ? 9 : 7

  return (
    <div ref={ref} className="scroll-mt-4">
      {(manage || changed || needsPull) && (
        <div className="flex min-h-9 flex-wrap items-center gap-2 border-b border-line px-(--panel-x) py-1.5 text-xs">
          {manage && <span className="text-ink3 tabular-nums">{selected.size > 0 ? `已选 ${formatInteger(selected.size)} 天` : '未选'}</span>}
          {changed && (
            <output className="flex items-center gap-1.5 text-warn">
              <StatusTag tone="warn">已变化</StatusTag>
              {changed.message}
            </output>
          )}
          {needsPull && (
            <output className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-warn">
              <span className="min-w-0 break-words">{needsPull.message}</span>
              {can('runSync') && <PullEntries targets={needsPull.targets} accounts={accounts} sync={sync} onVanished={setPulling} />}
              <button type="button" className="text-link" onClick={() => setNeedsPull(null)}>
                关闭
              </button>
            </output>
          )}
          {manage && (
            <span className="ml-auto flex flex-wrap items-center gap-1.5">
              {keepBlocked && <span className="text-ink3">{keepBlocked}</span>}
              <Button size="sm" disabled={selected.size === 0 || keepBlocked !== null} onClick={() => open('keep', [...selected])}>
                保留库里的…
              </Button>
              <Button size="sm" disabled={selected.size === 0} onClick={() => open('accept', [...selected])}>
                采用上游的…
              </Button>
            </span>
          )}
        </div>
      )}
      <>
        <SortBar by={sort} labels={{ account: '账号 · 平台', component: '组件', day: '日期', kind: '类型', stored: '库里', upstream: '上游', fetched: '上游取数' }} />
        <Table density="compact">
          <TableCaption>流水争议</TableCaption>
          <TableHeader>
            <TableRow>
              {manage && (
                <TableHead className="w-8">
                  <input
                    id={allId}
                    type="checkbox"
                    aria-label="全选"
                    checked={allState === 'all'}
                    ref={(el) => {
                      if (el) el.indeterminate = allState === 'some'
                    }}
                    onChange={() => setPicked(allState === 'all' ? new Set() : new Set(list.map((d) => d.id)))}
                    className="size-4 accent-acc align-middle"
                  />
                </TableHead>
              )}
              <SortHead by={sort} col="account">
                账号 · 平台
              </SortHead>
              <SortHead by={sort} col="component">
                组件
              </SortHead>
              <SortHead by={sort} col="day">
                日期
              </SortHead>
              <SortHead by={sort} col="kind">
                类型
              </SortHead>
              <SortHead by={sort} col="stored" numeric>
                库里
              </SortHead>
              <SortHead by={sort} col="upstream" numeric>
                上游
              </SortHead>
              <SortHead by={sort} col="fetched">
                上游取数
              </SortHead>
              {manage && (
                <TableHead className="text-right">
                  <span className="sr-only">操作</span>
                </TableHead>
              )}
            </TableRow>
          </TableHeader>
          <TableBody>
            {groups.map((group) => {
              const multi = group.lines.length > 1
              const state = groupSelection(group, selected)
              const linked = group.lines[0]?.linked_days ?? []
              const linksChanged = group.lines.some((d) => changed?.marks.get(d.id)?.includes('关联日'))
              return (
                <Fragment key={group.batch}>
                  {multi && (
                    <TableRow className="bg-bg hover:bg-bg">
                      <TableCell colSpan={columns} className="py-1 text-xs text-ink2">
                        <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
                          {manage && (
                            <label className="inline-flex items-center gap-1.5">
                              <input
                                type="checkbox"
                                checked={state === 'all'}
                                ref={(el) => {
                                  if (el) el.indeterminate = state === 'some'
                                }}
                                onChange={() => setPicked(toggleGroup(group, selected))}
                                className="size-4 accent-acc"
                              />
                              整组
                            </label>
                          )}
                          <span className="tabular-nums">{`同一批 · ${group.lines.length} 天 · ${groupDaysText(group, year)}`}</span>
                          <LinkedDays days={linked} period={period} year={year} />
                          {linksChanged && <StatusTag tone="warn">关联日已变化</StatusTag>}
                        </span>
                      </TableCell>
                    </TableRow>
                  )}
                  {group.lines.map((d) => (
                    <DisputeRow
                      key={d.id}
                      dispute={d}
                      period={period}
                      year={year}
                      now={now}
                      grouped={multi}
                      manage={manage}
                      changed={changed?.marks.get(d.id) ?? null}
                      checked={selected.has(d.id)}
                      onCheck={(on) => {
                        const next = new Set(selected)
                        if (on) next.add(d.id)
                        else next.delete(d.id)
                        setPicked(next)
                      }}
                      onResolve={(decision) => open(decision, [d.id])}
                    />
                  ))}
                </Fragment>
              )
            })}
            {days > list.length && (
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={columns} className="text-xs text-ink3">{`另有 ${formatInteger(days - list.length)} 天未列出`}</TableCell>
              </TableRow>
            )}
          </TableBody>
        </Table>
      </>
      <ResolveDialog
        plan={plan}
        period={period}
        year={year}
        onChanged={onChanged}
        onNeedsPull={onNeedsPull}
        onClose={(done) => {
          if (done) setPicked(new Set())
          setPlan(null)
        }}
      />
      <SyncVanishedDialog target={pulling} sync={vanished} onClose={() => setPulling(null)} />
    </div>
  )
}

type RowProps = {
  dispute: FlowDispute
  period: string
  year: number
  now: number
  grouped: boolean
  manage: boolean
  /** 上一次裁决被 dispute_changed 拦下时，这一条变了什么（「候选值已变化」「关联日已变化」……）；没变时为 null。 */
  changed: string | null
  checked: boolean
  onCheck: (on: boolean) => void
  onResolve: (decision: DisputeDecision) => void
}

function DisputeRow({ dispute: d, period, year, now, grouped, manage, changed, checked, onCheck, onResolve }: RowProps) {
  const name = componentName({ name: d.component_name, item_id: d.item_id })
  const day = d.day.slice(0, 4) === String(year) ? formatMonthDay(d.day) : d.day
  return (
    <TableRow>
      {manage && (
        <TableCell className={grouped ? 'border-l-2 border-l-acc' : undefined}>
          <input
            type="checkbox"
            aria-label={`选择 ${name} ${d.day}`}
            checked={checked}
            onChange={(event) => onCheck(event.target.checked)}
            className="size-4 accent-acc align-middle"
          />
        </TableCell>
      )}
      <TableRowHeader className={`font-normal whitespace-nowrap ${!manage && grouped ? 'border-l-2 border-l-acc' : ''}`}>
        {rowLabel(d)}
      </TableRowHeader>
      <TableCell className="max-w-64">
        <span className="flex items-center gap-1.5">
          <span className="truncate" title={d.item_id}>
            {name}
          </span>
          {changed && <StatusTag tone="warn">{changed}</StatusTag>}
        </span>
        {!grouped && d.linked_days.length > 0 && (
          <span className="block">
            <LinkedDays days={d.linked_days} period={period} year={year} />
          </span>
        )}
      </TableCell>
      <TableCell className="tabular-nums">{day}</TableCell>
      <TableCell className="whitespace-nowrap">{DISPUTE_KIND_LABEL[d.kind]}</TableCell>
      <TableCell numeric>{d.stored_missing ? <StoredMissing /> : <OrdersAndNet orders={d.stored.order_count} net={d.stored.net_diamonds} />}</TableCell>
      <TableCell numeric>
        <OrdersAndNet orders={d.upstream.order_count} net={d.upstream.net_diamonds} />
      </TableCell>
      <TableCell className="whitespace-nowrap text-ink2 tabular-nums">
        <time dateTime={new Date(d.upstream_fetched_at * 1000).toISOString()} title={`取数 ${formatFullDateTime(d.upstream_fetched_at)} · 最近看到 ${formatFullDateTime(d.last_seen_at)}`}>
          {formatStamp(d.upstream_fetched_at, now)}
        </time>
      </TableCell>
      {manage && (
        <TableCell className="text-right">
          <DropdownMenu>
            <DropdownMenuTrigger render={<Button size="icon-sm" variant="ghost" aria-label={`裁决 ${name} ${d.day}`} />}>
              <Ellipsis aria-hidden />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuItem disabled={d.kind === 'untrusted'} onClick={() => onResolve('keep')}>
                保留库里的…
              </DropdownMenuItem>
              <DropdownMenuItem onClick={() => onResolve('accept')}>采用上游的…</DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        </TableCell>
      )}
    </TableRow>
  )
}
