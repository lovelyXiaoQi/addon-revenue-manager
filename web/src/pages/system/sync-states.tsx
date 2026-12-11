import { useQuery, useSuspenseQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { Suspense, useDeferredValue, useState, useTransition } from 'react'
import { Link, useSearchParams } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { syncSettingsQuery, syncStatesQuery } from '@/api/queries/sync'
import { useAccess } from '@/app/access'
import { StateLine } from '@/components/app/empty-state'
import { CopyCell } from '@/components/app/copy-cell'
import { NARROW_QUERY } from '@/components/app/breakpoints'
import { FilterChips, FilterSheet } from '@/components/app/mobile-filters'
import { MobileList } from '@/components/app/mobile-list'
import { Panel, PanelFooter, PanelHeader } from '@/components/app/panel'
import { SearchBox } from '@/components/app/search-box'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { Toolbar } from '@/components/app/toolbar'
import { useTableSort, type TableSort } from '@/components/app/use-table-sort'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableHeader,
  TableRow,
  TableRowHeader,
} from '@/components/ui/table'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { PLACEHOLDER } from '@/lib/format'
import { DisputedDays } from '@/pages/periods/disputed-days'
import { useMediaQuery } from '@/pages/components/use-media-query'
import type { UnixSeconds } from '@/types/common'
import type { NeteaseAccount } from '@/types/system'
import type { SyncStateRow } from '@/types/sync'

import {
  JOB_POLL_MS,
  STATES_PAGE,
  STATE_COLUMNS,
  coverageText,
  filterStates,
  isFailingRow,
  nextPullText,
  readStateFilter,
  sortStates,
  stateSortValue,
  stateStatus,
  writeStateFilter,
  type IsUnlisted,
  type StateFilter,
  type StateSortKey,
} from './sync-model'

type AccountInfo = {
  label: (id: number) => string
  /** 有 settings.netease 时才有账号的状态（判断「下次拉取」会不会暂停）。 */
  account: (id: number) => Pick<NeteaseAccount, 'is_active' | 'session_state' | 'identity_blocked'> | undefined
}

/** 表格每一行要用的：账号的名字和状态，加上这个「组件 × 平台」是不是从未上架（看得到组件列表时才知道）。 */
type RowInfo = AccountInfo & { unlisted: IsUnlisted }

const PLATFORM_LABEL = { pe: 'PE', pc: 'PC' } as const

/** 排序的列名（表头、宽屏表上方的选择器、手机上「筛选」弹层里的排序共用）。 */
const STATE_SORT_LABELS = {
  component: '组件',
  platform: '平台',
  item: '作品 ID',
  account: '网易账号',
  status: '状态',
  code: '代号',
  attempt: '上次尝试',
  success: '上次成功',
  next: '下次拉取',
  coverage: '已拉全到',
  reason: '原因',
}

/** 窄屏（< 900px）上收起的列：作品 ID、账号、上次尝试在名字下面的一小行里。 */
const WIDE = 'hidden shell:table-cell'

const muted = <span className="text-ink3">{PLACEHOLDER}</span>

/** 组件名（没有名字时是这个平台的作品 ID），能看组件的人点进组件的「拉取」标签。 */
function ComponentName({ row }: { row: SyncStateRow }) {
  const can = useAccess()
  const name = row.component_name || row.item_id
  const label = <span className={cn('min-w-0 truncate', !row.component_name && 'tabular-nums')}>{name}</span>
  return can('components') ? (
    <Link to={`/components/${row.component_id}?tab=sync`} className="min-w-0 truncate rounded-sm hover:underline">
      {label}
    </Link>
  ) : (
    label
  )
}

/** 「已拉全到」：最近 62 天实际拉全到哪天、之后缺几天。跳过拉取、作品已消失、从未上架的不说。 */
function CoverageText({ row, now, unlisted }: { row: SyncStateRow; now: UnixSeconds; unlisted: boolean }) {
  if (row.skip_sync || row.missing_since !== null || unlisted) return null
  if (row.last_attempt_at === 0 && row.covered_through === '') return <span className="text-ink2">从未拉取</span>
  const c = coverageText(row, now)
  return <span className={c.tone === 'warn' ? 'text-warn' : 'text-ink2'}>{c.text}</span>
}

/** 「已拉全到」一格：拉全的情况，有没裁决的流水争议时后面跟「争议 N 天」（争议日不算缺失）。两样都没有时是占位。 */
function Coverage({ row, now, unlisted }: { row: SyncStateRow; now: UnixSeconds; unlisted: boolean }) {
  const text = <CoverageText row={row} now={now} unlisted={unlisted} />
  const quiet = row.skip_sync || row.missing_since !== null || unlisted
  if (row.recent_disputed_days === 0) return quiet ? muted : text
  return (
    <span className="inline-flex flex-wrap items-baseline gap-x-2">
      {!quiet && text}
      <DisputedDays componentId={row.component_id} platform={row.platform} days={row.recent_disputed_days} />
    </span>
  )
}

function StatesTable({ rows, info, enabled, now, sort }: { rows: readonly SyncStateRow[]; info: RowInfo; enabled: boolean; now: UnixSeconds; sort: TableSort<StateSortKey> }) {
  return (
    <Table density="compact" stickyHeader={rows.length > 20}>
      <TableCaption>各组件、平台的拉取状态</TableCaption>
      <TableHeader>
        <TableRow>
          <SortHead by={sort} col="component">
            组件
          </SortHead>
          <SortHead by={sort} col="platform">
            平台
          </SortHead>
          <SortHead by={sort} col="item" className={WIDE}>
            作品 ID
          </SortHead>
          <SortHead by={sort} col="account" className={WIDE}>
            网易账号
          </SortHead>
          <SortHead by={sort} col="status">
            状态
          </SortHead>
          <SortHead by={sort} col="code">
            代号
          </SortHead>
          <SortHead by={sort} col="attempt" className={WIDE}>
            上次尝试
          </SortHead>
          <SortHead by={sort} col="success">
            上次成功
          </SortHead>
          <SortHead by={sort} col="next">
            下次拉取
          </SortHead>
          <SortHead by={sort} col="coverage">
            已拉全到
          </SortHead>
          <SortHead by={sort} col="reason">
            原因
          </SortHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {rows.map((row) => {
          const unlisted = info.unlisted(row)
          const status = stateStatus(row, unlisted)
          return (
            <TableRow key={`${row.component_id}-${row.platform}`}>
              <TableRowHeader className="max-w-[14rem]">
                <ComponentName row={row} />
              </TableRowHeader>
              <TableCell>
                <Badge>{PLATFORM_LABEL[row.platform]}</Badge>
              </TableCell>
              <TableCell className={cn('text-ink2 tabular-nums', WIDE)}>
                <CopyCell value={row.item_id} label="作品 ID">
                  {row.item_id}
                </CopyCell>
              </TableCell>
              <TableCell className={cn('text-ink2', WIDE)}>{info.label(row.account_id)}</TableCell>
              <TableCell>{unlisted ? <StatusTag status="unlisted" /> : <StatusTag tone={status.tone}>{status.label}</StatusTag>}</TableCell>
              <TableCell className="font-mono text-xs text-ink3">{row.last_error_code || muted}</TableCell>
              <TableCell className={cn('text-ink2 tabular-nums', WIDE)}>{row.last_attempt_at ? <Stamp at={row.last_attempt_at} now={now} /> : muted}</TableCell>
              <TableCell className="text-ink2 tabular-nums">{row.last_success_at ? <Stamp at={row.last_success_at} now={now} /> : muted}</TableCell>
              <TableCell className="text-ink2 tabular-nums">{nextPullText(row, { enabled, account: info.account(row.account_id) }, now)}</TableCell>
              <TableCell className="tabular-nums">
                <Coverage row={row} now={now} unlisted={unlisted} />
              </TableCell>
              <TableCell className={cn('max-w-[22rem] min-w-[10rem] py-1.5 whitespace-normal break-words', status.tone === 'bad' ? 'text-bad' : 'text-ink2')}>
                {status.reason || muted}
              </TableCell>
            </TableRow>
          )
        })}
      </TableBody>
    </Table>
  )
}

function StatesBody({ running, info: accountInfo }: { running: boolean; info: AccountInfo }) {
  const can = useAccess()
  const info: RowInfo = { ...accountInfo, unlisted: (r) => r.never_listed }
  const { data: all } = useSuspenseQuery({ ...syncStatesQuery(), refetchInterval: running ? JOB_POLL_MS : false })
  const settings = useQuery(syncSettingsQuery())
  const [params, setParams] = useSearchParams()
  const [, startTransition] = useTransition()
  const filter = readStateFilter(params)
  const q = useDeferredValue(filter.q)
  const [limit, setLimit] = useState(STATES_PAGE)
  const now = liveNowSeconds()
  const enabled = settings.data?.enabled ?? true
  // 默认失败的在前（sortStates）；点表头按那一列排全部的行（不只是显示出来的这一页）
  const sort = useTableSort('sort', STATE_COLUMNS)
  const narrow = useMediaQuery(NARROW_QUERY)

  const update = (next: Partial<StateFilter>) => {
    setLimit(STATES_PAGE)
    startTransition(() =>
      setParams((prev) => writeStateFilter(prev, { ...readStateFilter(prev), ...next }), { replace: true, preventScrollReset: true }),
    )
  }
  const clear = () => update({ account: null, failing: false, q: '' })

  const accountIds = [...new Set(all.map((r) => r.account_id))].toSorted((a, b) => a - b)
  const failingCount = all.filter((r) => isFailingRow(r, info.unlisted(r))).length
  const rows = sort.apply(
    sortStates(filterStates(all, { ...filter, q }, info.unlisted), info.unlisted),
    (r, key) => stateSortValue(r, key, { label: info.label, unlisted: info.unlisted(r), enabled, account: info.account(r.account_id), now }),
    (r) => `${r.component_id}-${r.platform}`,
  )
  const shown = rows.slice(0, limit)
  const filtering = filter.account !== null || filter.failing || q.trim() !== ''
  // 账号、只看失败的：宽屏摆在工具栏里，手机上收进「筛选」弹层
  const filterControls = (
    <>
      {accountIds.length > 1 && (
        <ToggleGroup
          size="sm"
          aria-label="网易账号"
          value={filter.account === null ? 'all' : String(filter.account)}
          onValueChange={(value) => update({ account: value === 'all' ? null : Number(value) })}
        >
          <ToggleGroupItem value="all">全部账号</ToggleGroupItem>
          {accountIds.map((id) => (
            <ToggleGroupItem key={id} value={String(id)}>
              {info.label(id)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
      )}
      <Button size="sm" variant={filter.failing ? 'primary' : 'default'} aria-pressed={filter.failing} onClick={() => update({ failing: !filter.failing })}>
        失败
        <span className="tabular-nums">{failingCount}</span>
      </Button>
    </>
  )

  if (all.length === 0) {
    return (
      <StateLine
        action={
          can('accounts') && (
            <Link to="/system/accounts" className="text-link text-sm">
              网易账号
            </Link>
          )
        }
      >
        没有组件
      </StateLine>
    )
  }

  return (
    <>
      <Toolbar
        label="筛选组件状态"
        end={
          <>
            <span className="tabular-nums">{filtering ? `${rows.length} / ${all.length} 行` : `${all.length} 行`}</span>
          </>
        }
      >
        <SearchBox value={filter.q} onChange={(next) => update({ q: next })} label="搜索组件" />
        {narrow ? (
          <FilterSheet
            keys={['account', 'failing']}
            count={(filter.account !== null ? 1 : 0) + (filter.failing ? 1 : 0)}
            before={<SortBar mode="always" by={sort} labels={STATE_SORT_LABELS} className="border-b-0 px-0 py-0" />}
          >
            {filterControls}
          </FilterSheet>
        ) : (
          filterControls
        )}
      </Toolbar>
      {narrow && (
        <div className="px-(--panel-x) pb-2 empty:hidden">
          <FilterChips
            chips={[
              ...(filter.account !== null ? [{ label: info.label(filter.account), keys: ['account'] }] : []),
              ...(filter.failing ? [{ label: '失败', keys: ['failing'] }] : []),
            ]}
          />
        </div>
      )}

      {rows.length === 0 ? (
        <StateLine action={<Button size="sm" onClick={clear}>清除筛选</Button>}>{filter.failing && q.trim() === '' ? '没有失败的' : '无匹配记录'}</StateLine>
      ) : (
        <>
          <div className="max-sm:hidden">
          <SortBar by={sort} labels={STATE_SORT_LABELS} />
          <StatesTable rows={shown} info={info} enabled={enabled} now={now} sort={sort} />
          </div>
          <MobileList
            label="各组件、平台的拉取状态"
            items={shown.map((row) => {
              const unlisted = info.unlisted(row)
              const status = stateStatus(row, unlisted)
              return {
                key: `${row.component_id}-${row.platform}`,
                title: `${row.component_name || row.item_id} · ${PLATFORM_LABEL[row.platform]}`,
                value: unlisted ? <StatusTag status="unlisted" /> : <StatusTag tone={status.tone}>{status.label}</StatusTag>,
                meta: (
                  <>
                    <span>
                      {row.last_success_at ? (
                        <>
                          成功 <Stamp at={row.last_success_at} now={now} />
                        </>
                      ) : (
                        '没成功过'
                      )}
                    </span>
                    <Coverage row={row} now={now} unlisted={unlisted} />
                  </>
                ),
                details: [
                  { label: '组件', value: <ComponentName row={row} /> },
                  { label: '作品 ID', value: row.item_id },
                  { label: '网易账号', value: info.label(row.account_id) },
                  { label: '上次尝试', value: row.last_attempt_at ? <Stamp at={row.last_attempt_at} now={now} /> : '—' },
                  { label: '下次拉取', value: nextPullText(row, { enabled, account: info.account(row.account_id) }, now) },
                  ...(row.last_error_code ? [{ label: '代号', value: row.last_error_code }] : []),
                  ...(status.reason ? [{ label: '原因', value: status.reason }] : []),
                ],
              }
            })}
          />
          {rows.length > shown.length && (
            <PanelFooter>
              <button type="button" onClick={() => setLimit((n) => n + STATES_PAGE)} className="text-link text-sm">
                再显示 {Math.min(STATES_PAGE, rows.length - shown.length)} 行
              </button>
            </PanelFooter>
          )}
        </>
      )}
    </>
  )
}

function StatesSkeleton() {
  return (
    <div aria-busy="true" className="flex flex-col">
      <span className="sr-only">正在加载组件状态</span>
      <div aria-hidden className="flex gap-2 border-b border-line px-(--panel-x) py-2">
        <Skeleton className="h-8 w-64" />
        <Skeleton className="h-7 w-28" />
      </div>
      {[0, 1, 2, 3, 4].map((i) => (
        <div key={i} aria-hidden className="flex h-8 items-center gap-4 border-b border-line px-(--panel-x) last:border-b-0">
          <Skeleton className="h-4 w-28" />
          <Skeleton className="h-4 w-36" />
          <Skeleton className="h-[22px] w-14 rounded-sm" />
          <Skeleton className="h-4 w-20" />
        </div>
      ))}
    </div>
  )
}

/** 组件状态：每个「组件 × 平台」一行（含跳过拉取的）。按账号、失败筛，搜索；行多时分批显示。 */
export function StatesPanel({ running, info, className }: { running: boolean; info: AccountInfo; className?: string }) {
  return (
    <Panel className={className}>
      <PanelHeader title="组件状态" />
      <Suspense fallback={<StatesSkeleton />}>
        <StatesBody running={running} info={info} />
      </Suspense>
    </Panel>
  )
}

export type { AccountInfo }
