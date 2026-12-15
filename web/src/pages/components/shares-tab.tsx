import { useQuery, useQueryClient } from '@tanstack/react-query'
import { cn } from 'cn'
import { useRef, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage, isApiError } from '@/api/http'
import { componentKeys, useComponentShares, useDeleteComponentShares } from '@/api/queries/components'
import { periodsQuery } from '@/api/queries/periods'
import { useAccess } from '@/app/access'
import { StateLine } from '@/components/app/empty-state'
import { MobileList } from '@/components/app/mobile-list'
import { Panel, PanelFooter, PanelHeader } from '@/components/app/panel'
import { DeletedRef } from '@/components/app/deleted-ref'
import { RowMenu } from '@/components/app/row-menu'
import { ShareBar } from '@/components/app/share-bar'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { Hint } from '@/components/app/hint'
import { Num } from '@/components/app/num'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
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
import { dayOf } from '@/lib/bjtime'
import { DELETED_ACCOUNT } from '@/lib/deleted'
import { formatSharePercent } from '@/lib/format'
import type { Day } from '@/types/common'
import type { Component, ShareSet } from '@/types/components'

import { componentName, needsShares } from './component-model'
import { ShareDialog } from './share-dialog'
import { deletionEffect, describeEntries, effectPlan, setUsages, shareHistoryColumns, shareHistorySortValue, usageText } from './share-model'
import { TabLink } from './tab-link'

/** 今天生效的那一套，和之后（将来）最早生效的那一套。 */
function currentAndUpcoming(history: readonly ShareSet[], today: Day) {
  let current: ShareSet | null = null
  let upcoming: ShareSet | null = null
  for (const s of history) {
    if (s.effective_from <= today) {
      if (!current || s.effective_from > current.effective_from) current = s
    } else if (!upcoming || s.effective_from < upcoming.effective_from) {
      upcoming = s
    }
  }
  return { current, upcoming }
}

/** 先把结算期列表取好：「调整比例」里要用它说明哪些期已经算过、哪些期还没算完。 */
function usePrefetchPeriods() {
  const can = useAccess()
  useQuery({ ...periodsQuery(), enabled: can('periods') })
}

type SharesPanelProps = {
  component: Component
  history: readonly ShareSet[]
  /** summary：流水标签里的那块（稿 C，底部「调整比例 · 查看历史」）；full：分成标签里的。 */
  variant: 'summary' | 'full'
  className?: string
}

/**
 * 稿 C「分成结构」：今天生效的那一套，每人一行（名字、占比条、百分比），底部合计和操作。
 * 已经排好将来生效的另一套时，在下面说明从哪天起改成什么。
 */
export function SharesPanel({ component, history, variant, className }: SharesPanelProps) {
  const can = useAccess()
  const manage = can('manageItems')
  const [open, setOpen] = useState(false)
  const today = dayOf(liveNowSeconds())
  const { current, upcoming } = currentAndUpcoming(history, today)
  // 免费的、从未上架的、全部不拉流水的不用设分成：不催（按钮不突出），入口照常能用
  const nag = needsShares(component)
  usePrefetchPeriods()

  const adjust = manage && (
    <button type="button" onClick={() => setOpen(true)} className="text-link text-sm">
      {current || upcoming ? '调整比例' : '设置分成比例'}
    </button>
  )

  return (
    <Panel className={className}>
      <PanelHeader
        title="分成结构"
        actions={current && <span className="tabular-nums">{current.effective_from} 起生效</span>}
      />
      {current ? (
        <div className="flex flex-col px-(--panel-x) pt-1.5 pb-1">
          {current.entries.map((e) => (
            <div key={e.member_id} className="flex items-center gap-3 border-b border-line py-[9px] text-sm last:border-b-0">
              <span className="w-16 shrink-0 truncate font-medium text-ink" title={e.member_name}>
                {e.member_name}
              </span>
              <ShareBar bps={e.ratio_bps} className="w-auto min-w-0 flex-1" />
              <span className="w-14 shrink-0 text-right tabular-nums">{formatSharePercent(e.ratio_bps)}</span>
            </div>
          ))}
        </div>
      ) : (
        <StateLine
          action={
            manage &&
            !upcoming && (
              <Button size="sm" variant={nag ? 'primary' : 'default'} onClick={() => setOpen(true)}>
                设置分成比例
              </Button>
            )
          }
        >
          {upcoming ? '今天没有生效的比例' : '未设分成比例'}
        </StateLine>
      )}
      {upcoming && (
        <p className="flex flex-wrap items-center gap-x-2 gap-y-1 border-t border-line px-(--panel-x) py-2 text-sm text-ink2 tabular-nums">
          <StatusTag>将来生效</StatusTag>
          <span className="text-ink">{upcoming.effective_from}</span>
          <span>{describeEntries(upcoming.entries)}</span>
          <span className="text-ink3">{`${effectPlan(upcoming.effective_from, history).first.label} 起`}</span>
        </p>
      )}
      {(current || upcoming || variant === 'summary') && (
        <PanelFooter className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 pt-2.5 pb-3 text-sm">
          <span className="text-ink2 tabular-nums">{current ? '合计 100.00%' : ''}</span>
          <span className="flex gap-4">
            {(current || upcoming) && adjust}
            {variant === 'summary' && <TabLink tab="shares">查看历史</TabLink>}
          </span>
        </PanelFooter>
      )}
      {manage && <ShareDialog component={component} history={history} open={open} onOpenChange={setOpen} />}
    </Panel>
  )
}

type DeleteDialogProps = {
  component: Component
  history: readonly ShareSet[]
  /** 要删除的那一套；null 时对话框关着。 */
  target: ShareSet | null
  onClose: () => void
  /** 删掉之后焦点去哪儿（被删的那一行和它的按钮都没了）。 */
  afterDelete: React.RefObject<HTMLElement | null>
}

/** 删除一套比例：先确认，说明删掉之后那些结算期改按哪一套；已经算过的结算期不受影响。 */
function DeleteShareDialog({ component, history, target, onClose, afterDelete }: DeleteDialogProps) {
  const [error, setError] = useState<string | null>(null)
  const deleted = useRef(false)
  // 关的时候还要画一会儿（淡出），这期间 target 已经是 null：留着上一次的内容
  const [shown, setShown] = useState(target)
  if (target && target !== shown) setShown(target)
  const client = useQueryClient()
  const remove = useDeleteComponentShares(component.id, {
    onError: (e) => {
      setError(errorMessage(e, '删除失败'))
      // 「分成比例不存在」：别人刚删过或改过（同一天重设会换成新的一套），历史重新取一次
      if (isApiError(e) && e.status === 404) void client.invalidateQueries({ queryKey: componentKeys.detail(component.id) })
    },
  })

  const confirm = () => {
    if (!shown || remove.isPending) return
    setError(null)
    remove.mutate(shown.id, {
      onSuccess: () => {
        deleted.current = true
        toast.success(`已删除 ${shown.effective_from} 起生效的那套比例`, { description: componentName(component) })
        onClose()
      },
    })
  }

  return (
    <Dialog
      open={target !== null}
      onOpenChange={(next) => {
        if (remove.isPending) return
        if (next) {
          setError(null)
          deleted.current = false
        } else onClose()
      }}
    >
      <DialogContent compact finalFocus={() => (deleted.current ? afterDelete.current : true)}>
        {shown && (
          <>
            <DialogHeader>
              <DialogTitle>删除 {shown.effective_from} 起的分成比例</DialogTitle>
              <DialogDescription>{deletionEffect(shown, history)}</DialogDescription>
            </DialogHeader>
            <DialogBody className="flex flex-col gap-3 text-sm">
              <p className="rounded-md border border-line bg-bg px-3 py-2 text-ink tabular-nums">{describeEntries(shown.entries)}</p>
              {error && (
                <p role="alert" className="text-bad">
                  {error}
                </p>
              )}
            </DialogBody>
            <DialogFooter>
              <DialogClose render={<Button disabled={remove.isPending} />}>取消</DialogClose>
              <Button variant="danger" loading={remove.isPending} onClick={confirm}>
                删除这套比例
              </Button>
            </DialogFooter>
          </>
        )}
      </DialogContent>
    </Dialog>
  )
}

/** 各套比例和各自的生效日期，新的在前；每套写明用于哪些结算期。能管理的人可以删除某一套。 */
function ShareHistoryPanel({ component, history }: { component: Component; history: readonly ShareSet[] }) {
  const can = useAccess()
  const manage = can('manageItems')
  const today = dayOf(liveNowSeconds())
  const periods = useQuery({ ...periodsQuery(), enabled: can('periods') })
  const usages = setUsages(history, today, periods.data)
  // 默认新的在前（生效日降序，接口的先后）
  const sort = useTableSort('history_sort', shareHistoryColumns(periods.data !== undefined), { key: 'from', dir: 'desc' })
  const sets = sort.apply(history, (set, key) => shareHistorySortValue(set, key, usages.get(set.id)), (set) => set.id)
  const [deleting, setDeleting] = useState<ShareSet | null>(null)
  const heading = useRef<HTMLSpanElement>(null)

  return (
    <Panel className="min-w-0 flex-[3_1_560px]">
      <PanelHeader
        title={
          <span ref={heading} tabIndex={-1} className="outline-none">
            历史
          </span>
        }
        description={history.length > 0 ? `${history.length} 套` : undefined}
        actions={<Hint label="哪一套用于哪一期">一期按结算日那天生效的一套计算</Hint>}
      />
      {history.length === 0 ? (
        <StateLine>没有分成比例记录</StateLine>
      ) : (
        <>
          <div className="max-sm:hidden">
            <SortBar by={sort} labels={HISTORY_SORT_LABELS} />
            <Table density="compact">
              <TableCaption>各套分成比例</TableCaption>
              <TableHeader>
                <TableRow>
                  <SortHead by={sort} col="from">
                    生效日
                  </SortHead>
                  <TableHead>适用结算期</TableHead>
                  {periods.data && (
                    <SortHead by={sort} col="calculated" numeric>
                      已计算
                    </SortHead>
                  )}
                  <TableHead>比例</TableHead>
                  <SortHead by={sort} col="created" className="hidden sm:table-cell">
                    设置
                  </SortHead>
                  {manage && (
                    <TableHead className="w-0">
                      <span className="sr-only">操作</span>
                    </TableHead>
                  )}
                </TableRow>
              </TableHeader>
              <TableBody>
                {sets.map((set) => {
                  const usage = usages.get(set.id)
                  return (
                    <TableRow key={set.id} detail>
                      <TableRowHeader className="tabular-nums">
                        <span className="flex items-center gap-1.5">
                          {set.effective_from}
                          {usage?.state === 'current' && <StatusTag tone="ok">当前生效</StatusTag>}
                          {usage?.state === 'upcoming' && <StatusTag>将来生效</StatusTag>}
                        </span>
                      </TableRowHeader>
                      <TableCell className={cn('tabular-nums', usage?.first === null ? 'text-warn' : 'text-ink2')}>
                        {usage ? usageText(usage) : '—'}
                      </TableCell>
                      {periods.data && (
                        <TableCell numeric>
                          <Num value={usage?.calculated ?? null} className={usage?.calculated ? undefined : 'text-ink3'} />
                        </TableCell>
                      )}
                      {/* 面板窄时表在面板里横向滚动；比例只在成员之间换行，不挤成一字一行 */}
                      <TableCell className="min-w-48 whitespace-normal">
                        <span className="tabular-nums">
                          {set.entries.map((e, i) => (
                            <span key={e.member_id}>
                              {i > 0 && ' · '}
                              <span className="whitespace-nowrap">{describeEntries([e])}</span>
                            </span>
                          ))}
                        </span>
                        {set.note && <span className="block text-xs text-ink3">{set.note}</span>}
                      </TableCell>
                      <TableCell className="hidden text-xs text-ink3 sm:table-cell">
                        {set.created_by_deleted ? <DeletedRef>{DELETED_ACCOUNT}</DeletedRef> : (set.created_by_name ?? '—')} · <Stamp at={set.created_at} now={liveNowSeconds()} />
                      </TableCell>
                      {manage && (
                        <TableCell className="text-right">
                          <Button
                            variant="ghost"
                            size="xs"
                            className="text-ink3 hover:text-bad"
                            aria-label={`删除 ${set.effective_from} 起生效的这套比例`}
                            onClick={() => setDeleting(set)}
                          >
                            删除
                          </Button>
                        </TableCell>
                      )}
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </div>
          <SortBar mode="always" by={sort} labels={HISTORY_SORT_LABELS} className="sm:hidden" />
          <MobileList
            label="各套分成比例"
            items={sets.map((set) => {
              const usage = usages.get(set.id)
              return {
                key: set.id,
                title: <span className="tabular-nums">{`${set.effective_from} 起`}</span>,
                value:
                  usage?.state === 'current' ? (
                    <StatusTag tone="ok">当前生效</StatusTag>
                  ) : usage?.state === 'upcoming' ? (
                    <StatusTag>将来生效</StatusTag>
                  ) : undefined,
                meta: (
                  <>
                    {usage && <span className={cn('tabular-nums', usage.first === null && 'text-warn')}>{usageText(usage)}</span>}
                    {set.entries.map((e) => (
                      <span key={e.member_id} className="tabular-nums">
                        {describeEntries([e])}
                      </span>
                    ))}
                    {set.note && <span className="text-ink3">{set.note}</span>}
                  </>
                ),
                aside: manage ? (
                  <RowMenu
                    label={`${set.effective_from} 起这套比例的更多操作`}
                    items={[{ label: '删除…', onSelect: () => setDeleting(set), danger: true }]}
                  />
                ) : undefined,
              }
            })}
          />
        </>
      )}
      {manage && (
        <DeleteShareDialog
          component={component}
          history={history}
          target={deleting}
          onClose={() => setDeleting(null)}
          afterDelete={heading}
        />
      )}
    </Panel>
  )
}

const HISTORY_SORT_LABELS = { from: '生效日', calculated: '已计算', created: '设置' }

/** 「分成」标签：当前生效的一套（每人占比的条和数字）、各套的历史、调整比例。 */
export function SharesTab({ component }: { component: Component }) {
  const history = useComponentShares(component.id)
  return (
    <div className="flex flex-wrap items-start gap-5">
      <SharesPanel component={component} history={history} variant="full" className="flex-[1_1_340px]" />
      <ShareHistoryPanel component={component} history={history} />
    </div>
  )
}
