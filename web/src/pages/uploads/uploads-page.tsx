import { cn } from 'cn'
import { Plus, RefreshCw } from 'lucide-react'
import { useCallback, useEffect, useMemo, useState } from 'react'
import { Link, useSearchParams } from 'react-router'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage, isApiError } from '@/api/http'
import { useDeleteCancelledSubmissions, useDeleteSubmission, useSubmissions, type DeleteProgress } from '@/api/queries/submissions'
import { useAccess } from '@/app/access'
import { TopbarActions } from '@/app/shell/topbar-slots'
import { BlockError } from '@/components/app/block-boundary'
import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { DeletedRef } from '@/components/app/deleted-ref'
import { StateLine } from '@/components/app/empty-state'
import { ResponsiveFilters } from '@/components/app/mobile-filters'
import { MobileList } from '@/components/app/mobile-list'
import { PageContent } from '@/components/app/page'
import { Panel, PanelFooter, PanelHeader } from '@/components/app/panel'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { useHighlightOnChange } from '@/components/motion/highlight'
import { AnimatedRow, AnimatedRows } from '@/components/motion/list'
import { useUserListChanges, type UserListChanges } from '@/components/motion/list-changes'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { ROW_LINK, ROW_LINK_ABOVE, ROW_LINK_ROW, openRowLink } from '@/components/ui/row-link'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { tableRowProps } from '@/components/ui/table-row'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { DELETED_ACCOUNT } from '@/lib/deleted'
import { UncertainCreatesEntry } from '@/pages/system/uncertain-creates'
import type { UnixSeconds } from '@/types/common'
import type { SubmissionState, SubmissionSummary } from '@/types/submissions'

import { NewSubmissionDialog } from './new-submission-dialog'
import { sendNote } from './send-model'
import {
  STATE_FILTERS,
  UPLOAD_COLUMNS,
  deleteAllPlan,
  deleteOnePlan,
  deleteProgressText,
  kindLabel,
  platformLabel,
  readListView,
  stateTag,
  titleLine,
  uploadCard,
  uploadFilterChips,
  uploadSortValue,
  writeListView,
  type ListView,
} from './upload-model'

/*
 * 上传 /uploads：提交的列表（按看的范围：自己的，或全部），新的在前，往下加载更早的。按状态筛选；能看全部的人能切「只看我的」；
 * 筛选存在地址栏（总览的待处理事项链过来时带着 ?state=）。有 uploads.submit 的人在顶栏有「新建提交」。
 * 已撤销的（can.delete）行尾有「删除」；筛到「已撤销」时面板头上有「全部删除」：审批人在「全部」视图下删所有人的（mine=false），
 * 别的只删自己建的；一次最多 500 份，remaining 不为 0 时接着删，确认框里走进度。有 works.operate 的人在列表上面另有「未了结的新建
 * N 条」（有的时候才出现，见 UncertainCreatesEntry）。
 */

/** 提交人：账号已删除时弱化写「已删除的账号」。 */
export function CreatorName({ s }: { s: Pick<SubmissionSummary, 'creator_name' | 'creator_deleted'> }) {
  if (s.creator_deleted) return <DeletedRef>{DELETED_ACCOUNT}</DeletedRef>
  return <>{s.creator_name || '—'}</>
}

const SORT_LABELS = { id: '编号', title: '作品名', account: '账号 · 平台', kind: '种类', state: '状态', creator: '提交人', submitted: '提交时刻', updated: '最后改动' }

type RowProps = {
  s: SubmissionSummary
  now: UnixSeconds
  actions: boolean
  onDelete: (s: SubmissionSummary) => void
  changes: Pick<UserListChanges<number>, 'isFresh'>
}

/**
 * 一份提交一行，整行可点（作品名那一格的链接盖满整行）；actions 为真时行尾一格放「删除」（能删的才有按钮）。
 * 轮询带来的状态变化（发送中 → 已传到网易）整行底色闪一次；亲手删掉的淡出。
 */
function Row({ s, now, actions, onDelete, changes }: RowProps) {
  const tag = stateTag(s.state)
  const { title, component } = titleLine(s)
  const ref = useHighlightOnChange<HTMLTableRowElement>(s.state)
  return (
    <AnimatedRow
      as="tr"
      ref={ref}
      rowKey={s.id}
      fresh={changes.isFresh(s.id)}
      {...tableRowProps({ detail: component !== '', className: ROW_LINK_ROW })}
      onClick={openRowLink}
    >
      <TableRowHeader className="font-normal text-ink2 tabular-nums">#{s.id}</TableRowHeader>
      <TableCell className="max-w-72">
        <Link to={`/uploads/${s.id}`} data-row-link draggable={false} aria-label={`#${s.id} ${title || '未填作品名'}`} className={cn('flex min-w-0 flex-col', ROW_LINK)}>
          <span className={cn('truncate', title ? 'text-ink' : 'text-ink3')}>{title || '未填作品名'}</span>
          {component && <span className="truncate text-xs text-ink3">{component}</span>}
        </Link>
      </TableCell>
      <TableCell className="text-ink2">
        {s.account_label} · {platformLabel(s.platform)}
      </TableCell>
      <TableCell>
        <Badge>{kindLabel(s.kind)}</Badge>
      </TableCell>
      <TableCell>
        <span className="flex items-center gap-1.5">
          <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
          {sendNote(s) && <span className="text-xs whitespace-nowrap text-ink3">{sendNote(s)}</span>}
        </span>
      </TableCell>
      <TableCell className="text-ink2">
        <CreatorName s={s} />
      </TableCell>
      <TableCell className="hidden text-ink2 tabular-nums md:table-cell">{s.submitted_at ? <Stamp at={s.submitted_at} now={now} /> : '—'}</TableCell>
      <TableCell className="text-ink2 tabular-nums">
        <Stamp at={s.updated_at} now={now} />
      </TableCell>
      {actions && (
        <TableCell className="text-right">
          {s.can.delete && (
            <Button
              size="xs"
              variant="ghost"
              aria-label={`删除 #${s.id}`}
              className={cn(ROW_LINK_ABOVE, 'hover:bg-badbg hover:text-bad')}
              onClick={() => onDelete(s)}
            >
              删除
            </Button>
          )}
        </TableCell>
      )}
    </AnimatedRow>
  )
}

/** 全部删除的进度：一根条和「已删除 2 / 5」。 */
function PurgeProgress({ progress }: { progress: DeleteProgress }) {
  const total = Math.max(progress.total, progress.done, 1)
  return (
    <div className="flex flex-col gap-1.5">
      <progress
        aria-label="全部删除的进度"
        max={total}
        value={progress.done}
        className="h-1.5 w-full appearance-none overflow-hidden rounded-full bg-track [&::-moz-progress-bar]:rounded-full [&::-moz-progress-bar]:bg-bad [&::-webkit-progress-bar]:bg-track [&::-webkit-progress-value]:rounded-full [&::-webkit-progress-value]:bg-bad [&::-webkit-progress-value]:transition-[width] [&::-webkit-progress-value]:duration-300"
      />
      <span className="text-xs text-ink3 tabular-nums">{deleteProgressText(progress)}</span>
    </div>
  )
}

function ListSkeleton() {
  return (
    <div aria-busy="true" className="flex flex-col gap-3 px-4 py-4">
      <output className="sr-only">正在读取提交</output>
      {[0, 1, 2, 3, 4].map((i) => (
        <Skeleton key={i} className="h-9" />
      ))}
    </div>
  )
}

function UploadsContent() {
  const can = useAccess()
  const [params, setParams] = useSearchParams()
  const view = readListView(params)
  const update = useCallback(
    (change: Partial<ListView>) => setParams((prev) => writeListView(prev, change), { replace: true, preventScrollReset: true }),
    [setParams],
  )
  const showMine = can('uploadsAll')
  const query = useSubmissions({ state: view.state || undefined, mine: showMine && view.mine ? true : undefined })
  const items = useMemo(() => query.data?.pages.flatMap((p) => p.items) ?? [], [query.data])
  // 默认新的在前（编号降序，接口的先后）。按别的列排时把余下的几页都取回来再排（排的是全部结果，不是已经加载的那几页）
  const sort = useTableSort('sort', UPLOAD_COLUMNS, { key: 'id', dir: 'desc' })
  const fullSort = sort.sort !== null && !(sort.sort.key === 'id' && sort.sort.dir === 'desc')
  const { hasNextPage, isFetchingNextPage, isFetchNextPageError, fetchNextPage } = query
  useEffect(() => {
    if (fullSort && hasNextPage && !isFetchingNextPage && !isFetchNextPageError) void fetchNextPage()
  }, [fullSort, hasNextPage, isFetchingNextPage, isFetchNextPageError, fetchNextPage])
  const rows = sort.apply(items, uploadSortValue, (s) => s.id)
  const [creating, setCreating] = useState(false)
  const now = liveNowSeconds()
  const filtering = view.state !== '' || (showMine && view.mine)
  const chips = uploadFilterChips(view, showMine)
  const stale = query.isPlaceholderData

  // 删除一份
  const [deleting, setDeleting] = useState<SubmissionSummary | null>(null)
  // 亲手删掉的那一份淡出（筛选、排序、加载更早的带来的进出不动）
  const changes = useUserListChanges(rows.map((s) => s.id), { removing: deleting?.id ?? null })
  // 关的动画期间沿用最后一份的标题
  const [deleteShown, setDeleteShown] = useState(deleting)
  if (deleting && deleting !== deleteShown) setDeleteShown(deleting)
  const deletePlan = deleteOnePlan(deleteShown ?? { id: 0, title: '' })
  const [deleteError, setDeleteError] = useState<string | null>(null)
  const remove = useDeleteSubmission({ onError: (e) => setDeleteError(errorMessage(e, '删除失败')) })
  // 全部删除：当前列表里能删的份数；审批人在「全部」视图下删所有人的
  const deletable = items.filter((s) => s.can.delete).length
  const everyone = can('reviewUploads') && showMine && !view.mine
  // 打开时定下的确认内容（删的过程中列表会变）
  const [purging, setPurging] = useState<{ title: string; consequence: string; mine: boolean; expected: number } | null>(null)
  const [purgeShown, setPurgeShown] = useState(purging)
  if (purging && purging !== purgeShown) setPurgeShown(purging)
  const [purgeError, setPurgeError] = useState<string | null>(null)
  const [progress, setProgress] = useState<DeleteProgress | null>(null)
  const purge = useDeleteCancelledSubmissions({ onError: (e) => setPurgeError(errorMessage(e, '删除失败')), onProgress: setProgress })
  const actions = items.some((s) => s.can.delete)

  let body
  if (query.isPending) body = <ListSkeleton />
  else if (query.isError && !query.data) {
    body = (
      <BlockError what="提交" error={query.error} onRetry={() => void query.refetch()} retrying={query.isFetching} />
    )
  } else if (items.length === 0) {
    body = (
      <StateLine
        action={
          filtering ? (
            <Button size="sm" onClick={() => update({ state: '', mine: false })}>
              清除筛选
            </Button>
          ) : (
            can('submitUploads') && (
              <Button size="sm" variant="primary" onClick={() => setCreating(true)}>
                新建提交
              </Button>
            )
          )
        }
      >
        {filtering ? '没有符合条件的提交' : '还没有提交'}
      </StateLine>
    )
  } else {
    body = (
      <div aria-busy={stale || undefined} className={cn('transition-opacity duration-(--dur-fast)', stale && 'opacity-60')}>
        <div className="max-sm:hidden">
          <SortBar by={sort} labels={SORT_LABELS} />
          <Table density="compact">
            <TableCaption>提交</TableCaption>
            <TableHeader>
              <TableRow>
                <SortHead by={sort} col="id">
                  编号
                </SortHead>
                <SortHead by={sort} col="title">
                  作品名
                </SortHead>
                <SortHead by={sort} col="account">
                  账号 · 平台
                </SortHead>
                <SortHead by={sort} col="kind">
                  种类
                </SortHead>
                <SortHead by={sort} col="state">
                  状态
                </SortHead>
                <SortHead by={sort} col="creator">
                  提交人
                </SortHead>
                <SortHead by={sort} col="submitted" className="hidden md:table-cell">
                  提交时刻
                </SortHead>
                <SortHead by={sort} col="updated">
                  最后改动
                </SortHead>
                {actions && (
                  <TableHead className="text-right">
                    <span className="sr-only">操作</span>
                  </TableHead>
                )}
              </TableRow>
            </TableHeader>
            <TableBody>
              <AnimatedRows removed={changes.removed}>
                {rows.map((s) => (
                  <Row key={s.id} s={s} now={now} actions={actions} onDelete={setDeleting} changes={changes} />
                ))}
              </AnimatedRows>
            </TableBody>
          </Table>
        </div>
        <SortBar mode="always" by={sort} labels={SORT_LABELS} className="sm:hidden" />
        <MobileList
          label="提交"
          motion={{ Rows: AnimatedRows, Row: AnimatedRow, changes }}
          items={rows.map((s) => {
            const card = uploadCard(s)
            const tag = stateTag(s.state)
            const note = sendNote(s)
            return {
              key: s.id,
              title: <span className={card.untitled ? 'text-ink3' : undefined}>{card.title}</span>,
              value: <StatusTag tone={tag.tone}>{tag.label}</StatusTag>,
              meta: (
                <>
                  {card.meta.map((m) => (
                    <span key={m} className="tabular-nums">
                      {m}
                    </span>
                  ))}
                  <Stamp at={s.updated_at} now={now} />
                  {note && <span className="text-ink3">{note}</span>}
                </>
              ),
              to: `/uploads/${s.id}`,
              changed: s.state,
            }
          })}
        />
        {(query.hasNextPage || query.isFetchNextPageError) && (
          <PanelFooter className="flex flex-wrap items-center gap-3">
            {query.hasNextPage && (
              <Button size="sm" loading={query.isFetchingNextPage} onClick={() => void query.fetchNextPage()}>
                加载更早的提交
              </Button>
            )}
            {query.isFetchNextPageError && <span className="text-bad">加载失败{isApiError(query.error) ? `（${query.error.code}）` : ''}</span>}
          </PanelFooter>
        )}
      </div>
    )
  }

  return (
    <PageContent>
      <TopbarActions>
        <Button onClick={() => void query.refetch()} loading={query.isRefetching && !query.isFetchingNextPage} aria-label="刷新提交列表">
          <RefreshCw aria-hidden />
          刷新
        </Button>
        {can('submitUploads') && (
          <Button variant="primary" onClick={() => setCreating(true)}>
            <Plus aria-hidden />
            新建提交
          </Button>
        )}
      </TopbarActions>
      <UncertainCreatesEntry />
      <Panel>
        <PanelHeader
          title={showMine && !view.mine ? '全部提交' : '我的提交'}
          description={items.length > 0 ? `${items.length}${query.hasNextPage ? '+' : ''}` : undefined}
          actions={
            view.state === 'cancelled' &&
            deletable > 0 && (
              <Button
                size="sm"
                variant="danger"
                onClick={() => setPurging({ ...deleteAllPlan(deletable, query.hasNextPage, everyone), mine: !everyone, expected: deletable })}
              >
                全部删除
              </Button>
            )
          }
        />
        <div className="flex flex-wrap items-center gap-x-5 gap-y-2 border-b border-line px-(--panel-x) py-2">
          {/* 手机上状态和「只看我的」收进「筛选」弹层 */}
          <ResponsiveFilters keys={['state', 'mine']} count={chips.length} chips={chips}>
            <div className="flex flex-wrap items-center gap-x-5 gap-y-2">
              <ToggleGroup<SubmissionState | 'all'>
                aria-label="状态"
                size="sm"
                value={view.state || 'all'}
                onValueChange={(next) => update({ state: next === 'all' ? '' : next })}
              >
                <ToggleGroupItem value="all">全部</ToggleGroupItem>
                {STATE_FILTERS.map((s) => (
                  <ToggleGroupItem key={s} value={s}>
                    {stateTag(s).label}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
              {showMine && (
                <Button size="sm" variant={view.mine ? 'primary' : 'default'} aria-pressed={view.mine} onClick={() => update({ mine: !view.mine })}>
                  只看我的
                </Button>
              )}
            </div>
          </ResponsiveFilters>
        </div>
        {body}
      </Panel>
      <NewSubmissionDialog open={creating} onClose={() => setCreating(false)} />
      <ConfirmDialog
        open={deleting !== null}
        title={deletePlan.title}
        consequence={deletePlan.consequence}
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
          const target = deleting
          remove.mutate(target.id, {
            onSuccess: () => {
              setDeleting(null)
              toast.success(`已删除 #${target.id}`)
            },
          })
        }}
      />
      <ConfirmDialog
        open={purging !== null}
        title={purgeShown?.title ?? ''}
        consequence={purgeShown?.consequence ?? ''}
        confirmLabel="全部删除"
        danger
        pending={purge.isPending}
        error={purgeError}
        onCancel={() => {
          setPurging(null)
          setPurgeError(null)
          setProgress(null)
        }}
        onConfirm={() => {
          if (!purging) return
          setPurgeError(null)
          purge.mutate(
            { mine: purging.mine, expected: purging.expected },
            {
              onSuccess: (done) => {
                setPurging(null)
                setProgress(null)
                toast.success(`已删除 ${done.deleted} 份`)
              },
            },
          )
        }}
      >
        {progress && (purge.isPending || purgeError) && <PurgeProgress progress={progress} />}
      </ConfirmDialog>
    </PageContent>
  )
}

/** 上传：提交的列表。 */
export function UploadsPage() {
  return <UploadsContent />
}
