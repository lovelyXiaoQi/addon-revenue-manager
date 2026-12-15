import { useSuspenseQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { Suspense, useId, useState } from 'react'
import { useSearchParams } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { statementsQuery } from '@/api/queries/estimate'
import { useAccess } from '@/app/access'
import { StateLine } from '@/components/app/empty-state'
import { IconChevronDown } from '@/components/app/icons'
import { Num } from '@/components/app/num'
import { PageContent } from '@/components/app/page'
import { Panel, PanelHeader } from '@/components/app/panel'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { Toolbar } from '@/components/app/toolbar'
import { useTableSort } from '@/components/app/use-table-sort'
import { Badge } from '@/components/ui/badge'
import { CollapseRow } from '@/components/ui/collapse'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCaption, TableCell, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { PLACEHOLDER, formatInteger, formatMonthDay, formatYuan } from '@/lib/format'
import type { Platform } from '@/types/common'
import type { NeteaseStatement, StatementCompareWindow, StatementRead, StatementWindow } from '@/types/estimate'

import { WINDOW_LABEL, accountPlatform, formatDiffBps, formatPpm, orderStatements, payTypeLabel, reasonLabel, statementStatus } from './estimate-model'
import { EstimateSettingsPanel } from './estimate-settings'
import { STATEMENT_COLUMNS, statementSortValue, type StatementSortKey } from './period-sort'
import { PeriodsNav } from './periods-nav'

/*
 * 网易结算单（income.view.all）：网易官方的数（税前、税、状态……），每张可以展开看两种时间窗下和平台流水的对照、反推出的
 * 生态费率；页眉是各「账号 × 平台」最近一次读取的时刻和失败的原因。能改收益预估设定的人下面有设定。
 */

const COLUMNS = 12

/** 各「账号 × 平台」最近一次读到结算单的时刻；连续失败的写次数、原因和时刻。 */
function ReadStates({ reads }: { reads: readonly StatementRead[] }) {
  const now = liveNowSeconds()
  if (reads.length === 0) return null
  return (
    <ul aria-label="读取结算单" className="flex flex-wrap gap-x-6 gap-y-1.5 border-b border-line px-(--panel-x) py-2 text-xs">
      {reads.map((r) => (
        <li key={`${r.account_id}-${r.platform}`} className="flex flex-wrap items-center gap-x-1.5 gap-y-1">
          <span className="text-ink">{accountPlatform(r)}</span>
          <span className="text-ink3 tabular-nums">
            {r.last_ok_at === null ? (
              '未读到过'
            ) : (
              <>
                读于 <Stamp at={r.last_ok_at} now={now} />
              </>
            )}
          </span>
          {r.failures > 0 && (
            <>
              <StatusTag tone="bad">{`失败 ${r.failures} 次`}</StatusTag>
              <span className="text-ink2">{r.last_error}</span>
              {r.last_error_at !== null && <Stamp at={r.last_error_at} now={now} className="text-ink3" />}
            </>
          )}
          {r.skipped > 0 && <StatusTag tone="warn">{`跳过 ${r.skipped} 张`}</StatusTag>}
        </li>
      ))}
    </ul>
  )
}

/** 「生态费率」一格（参考实现收益列表里每个月旁边的「生态费 xx.xx%」）：现在用的时间窗下反推的费率，无效时是原因的短语。 */
function EcoRateCell({ w }: { w: StatementCompareWindow }) {
  if (w.valid && w.eco_rate_ppm !== null) return <span className="tabular-nums">{formatPpm(w.eco_rate_ppm, true)}</span>
  return <span className="text-xs whitespace-nowrap text-ink3">{reasonLabel(w.reason)}</span>
}

/** 对照里的「流水」一格：齐、不齐、还没过完。 */
function FlowState({ w }: { w: StatementCompareWindow }) {
  if (w.flow_complete) return <span className="text-ink2">齐</span>
  if (!w.ended) return <span className="text-ink3">未过完</span>
  return <span className="text-warn">不齐</span>
}

function CompareRow({ kind, w, active }: { kind: StatementWindow; w: StatementCompareWindow; active: boolean }) {
  return (
    <tr className={cn('border-t border-line', active && 'font-medium')}>
      <th scope="row" className="py-1.5 pr-3 text-left font-normal whitespace-nowrap text-ink">
        <span className="inline-flex items-center gap-1.5">
          {WINDOW_LABEL[kind]}
          {active && <Badge>在用</Badge>}
        </span>
      </th>
      <td className="py-1.5 pr-3 whitespace-nowrap text-ink2 tabular-nums">{`${formatMonthDay(w.from)}~${formatMonthDay(w.to)}`}</td>
      <td className="py-1.5 pr-3 text-right">
        <Num value={w.net_diamonds} kind="diamonds" />
      </td>
      <td className="py-1.5 pr-3 text-right whitespace-nowrap text-ink2 tabular-nums">{formatDiffBps(w.net_diff_bps)}</td>
      <td className="py-1.5 pr-3 text-right">
        <Num value={w.gross_diamonds} kind="diamonds" />
      </td>
      <td className="py-1.5 pr-3 text-right whitespace-nowrap text-ink2 tabular-nums">{formatDiffBps(w.gross_diff_bps)}</td>
      <td className="py-1.5 pr-3 whitespace-nowrap">
        <FlowState w={w} />
      </td>
      <td className="py-1.5 pr-3 text-right">
        <Num value={w.a_fen} kind="fen" />
      </td>
      <td className="py-1.5 pr-3 text-right">
        <Num value={w.w_fen} kind="fen" />
      </td>
      <td className={cn('py-1.5 text-right whitespace-nowrap tabular-nums', !w.valid && 'text-ink3')}>
        {w.valid && w.eco_rate_ppm !== null ? formatPpm(w.eco_rate_ppm, true) : reasonLabel(w.reason)}
      </td>
    </tr>
  )
}

/** 展开后的对照：两种时间窗各一行，现在用的那种标「在用」；上面一行是结算单上没进表格的几项。 */
function Compare({ s, window }: { s: NeteaseStatement; window: StatementWindow }) {
  const now = liveNowSeconds()
  return (
    <div className="flex flex-col gap-2">
      <dl className="flex flex-wrap gap-x-5 gap-y-1 text-xs text-ink2 tabular-nums">
        {(
          [
            ['可结算（元）', formatYuan(s.available_fen)],
            ['总消费（元）', formatYuan(s.total_usage_fen)],
            ['调整钻石', formatInteger(s.adjust_diamond)],
            ['网易编号', s.netease_id],
            ['首次读到', <Stamp key="first" at={s.first_seen_at} now={now} />],
            ['最近读到', <Stamp key="last" at={s.last_seen_at} now={now} />],
          ] as const
        ).map(([term, value]) => (
          <div key={term} className="flex gap-1.5">
            <dt className="text-ink3">{term}</dt>
            <dd>{value}</dd>
          </div>
        ))}
      </dl>
      <table className="w-full border-collapse text-sm">
        <caption className="sr-only">{`${s.month} 结算单与平台流水的对照`}</caption>
        <thead>
          <tr className="text-left text-xs text-ink3">
            <th scope="col" className="py-1 pr-3 font-medium">
              时间窗
            </th>
            <th scope="col" className="py-1 pr-3 font-medium">
              起止
            </th>
            <th scope="col" className="py-1 pr-3 text-right font-medium">
              净钻石
            </th>
            <th scope="col" className="py-1 pr-3 text-right font-medium">
              差
            </th>
            <th scope="col" className="py-1 pr-3 text-right font-medium">
              含退款
            </th>
            <th scope="col" className="py-1 pr-3 text-right font-medium">
              差
            </th>
            <th scope="col" className="py-1 pr-3 font-medium">
              流水
            </th>
            <th scope="col" className="py-1 pr-3 text-right font-medium">
              A（元）
            </th>
            <th scope="col" className="py-1 pr-3 text-right font-medium">
              W（元）
            </th>
            <th scope="col" className="py-1 text-right font-medium">
              生态费率
            </th>
          </tr>
        </thead>
        <tbody>
          <CompareRow kind="period" w={s.compare.period} active={window === 'period'} />
          <CompareRow kind="natural" w={s.compare.natural} active={window === 'natural'} />
        </tbody>
      </table>
    </div>
  )
}

function StatementRow({ s, window }: { s: NeteaseStatement; window: StatementWindow }) {
  const [open, setOpen] = useState(false)
  const id = useId()
  const status = statementStatus(s.status)
  const label = `${s.month} ${accountPlatform(s)}`
  return (
    <>
      <TableRow>
        <TableRowHeader>
          <span className="inline-flex items-center gap-1">
            <button
              type="button"
              aria-expanded={open}
              aria-controls={open ? id : undefined}
              aria-label={`${open ? '收起' : '展开'} ${label} 的对照`}
              onClick={() => setOpen((v) => !v)}
              className="-ml-1 inline-flex items-center rounded-sm px-1 hover:text-acc"
            >
              <IconChevronDown className={cn('size-3.5 text-ink3 transition-transform duration-(--dur-fast)', !open && '-rotate-90')} />
            </button>
            <span className="tabular-nums">{s.month}</span>
          </span>
          {/* 手机宽度下：账号 · 平台收进固定的首列（省出位置给税前），状态列在很右边，也在首列里写一份 */}
          <span className="mt-0.5 flex flex-col items-start gap-0.5 pl-5 font-normal sm:hidden">
            <span className="text-xs text-ink2">{accountPlatform(s)}</span>
            <StatusTag tone={status.tone}>{status.label}</StatusTag>
          </span>
        </TableRowHeader>
        <TableCell className="whitespace-nowrap max-sm:hidden">{accountPlatform(s)}</TableCell>
        <TableCell numeric>
          <Num value={s.income_fen} kind="fen" />
        </TableCell>
        <TableCell numeric>
          <Num value={s.tax_fen} kind="fen" />
        </TableCell>
        <TableCell numeric>
          <Num value={s.play_plan_fen} kind="fen" />
        </TableCell>
        <TableCell numeric>
          <Num value={s.incentive_fen} kind="fen" />
        </TableCell>
        <TableCell numeric>
          <Num value={s.tech_service_fee_fen} kind="fen" />
        </TableCell>
        <TableCell numeric>
          <Num value={s.total_diamond} kind="diamonds" />
        </TableCell>
        <TableCell numeric>
          <EcoRateCell w={s.compare[window]} />
        </TableCell>
        <TableCell>
          <span className="inline-flex items-center gap-1.5">
            <StatusTag tone={status.tone}>{status.label}</StatusTag>
            {!s.listed && <Badge>已不在</Badge>}
          </span>
        </TableCell>
        <TableCell className="text-ink2">{payTypeLabel(s.type)}</TableCell>
        <TableCell className="text-ink2 tabular-nums">{s.op_time || <span className="text-ink3">{PLACEHOLDER}</span>}</TableCell>
      </TableRow>
      <CollapseRow open={open} id={id} colSpan={COLUMNS} bodyClassName="bg-bg px-(--panel-x) py-2 whitespace-normal">
        <Compare s={s} window={window} />
      </CollapseRow>
    </>
  )
}

type AccountOption = { id: number; label: string }

/** 结算单表的各列（表头、窄屏的排序选择器共用）。 */
const STATEMENT_LABELS: Record<StatementSortKey, string> = {
  month: '月份',
  account: '账号 · 平台',
  income: '税前（元）',
  tax: '税（元）',
  playPlan: '畅玩计划（元）',
  incentive: '激励（元）',
  techFee: '技术服务费（元）',
  diamonds: '总钻石',
  ecoRate: '生态费率',
  status: '状态',
  type: '类型',
  opTime: '出单时间',
}

const NUMERIC_STATEMENT_COLUMNS: ReadonlySet<StatementSortKey> = new Set(['income', 'tax', 'playPlan', 'incentive', 'techFee', 'diamonds', 'ecoRate'])

function StatementsContent() {
  const list = useSuspenseQuery(statementsQuery({})).data
  const [params, setParams] = useSearchParams()
  const accountParam = Number(params.get('account'))
  const platformParam = params.get('platform')
  const accounts: AccountOption[] = []
  for (const r of [...list.reads, ...list.statements]) {
    if (!accounts.some((a) => a.id === r.account_id)) accounts.push({ id: r.account_id, label: r.account_label })
  }
  const account = accounts.some((a) => a.id === accountParam) ? accountParam : null
  const platform: Platform | null = platformParam === 'pe' || platformParam === 'pc' ? platformParam : null
  const matches = (r: { account_id: number; platform: Platform }) => (account === null || r.account_id === account) && (platform === null || r.platform === platform)
  // 默认同一个「账号 × 平台 × 月份」的几张挨着、在列表里的在前（orderStatements）；表头点了按那一列
  const sort = useTableSort('sort', STATEMENT_COLUMNS)
  const rows = sort.apply(orderStatements(list.statements.filter(matches)), (s, key) => statementSortValue(s, key, list.window), (s) => s.id)
  const reads = list.reads.filter(matches)

  const update = (key: 'account' | 'platform', value: string) =>
    setParams(
      (prev) => {
        const next = new URLSearchParams(prev)
        if (value === 'all') next.delete(key)
        else next.set(key, value)
        return next
      },
      { replace: true, preventScrollReset: true },
    )

  return (
    <Panel>
      <PanelHeader title="网易结算单" description={`${rows.length} 张 · 时间窗 ${WINDOW_LABEL[list.window]}`} />
      <ReadStates reads={reads} />
      <Toolbar label="筛选结算单">
        {accounts.length > 1 && (
          <ToggleGroup size="sm" aria-label="按网易账号筛选" value={account === null ? 'all' : String(account)} onValueChange={(v) => update('account', v)}>
            <ToggleGroupItem value="all">全部</ToggleGroupItem>
            {accounts.map((a) => (
              <ToggleGroupItem key={a.id} value={String(a.id)}>
                {a.label}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
        )}
        <ToggleGroup size="sm" aria-label="按平台筛选" value={platform ?? 'all'} onValueChange={(v) => update('platform', v)}>
          <ToggleGroupItem value="all">全部</ToggleGroupItem>
          <ToggleGroupItem value="pe">PE</ToggleGroupItem>
          <ToggleGroupItem value="pc">PC</ToggleGroupItem>
        </ToggleGroup>
      </Toolbar>
      {rows.length === 0 ? (
        <StateLine>无结算单</StateLine>
      ) : (
        <>
          <SortBar by={sort} labels={STATEMENT_LABELS} />
          <Table density="compact" stickyFirst>
            <TableCaption>网易结算单，可以展开看和平台流水的对照</TableCaption>
            <TableHeader>
              <TableRow>
                {(Object.keys(STATEMENT_LABELS) as StatementSortKey[]).map((key) => (
                  <SortHead key={key} by={sort} col={key} numeric={NUMERIC_STATEMENT_COLUMNS.has(key)} className={key === 'account' ? 'max-sm:hidden' : undefined}>
                    {STATEMENT_LABELS[key]}
                  </SortHead>
                ))}
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((s) => (
                <StatementRow key={s.id} s={s} window={list.window} />
              ))}
            </TableBody>
          </Table>
        </>
      )}
    </Panel>
  )
}

function StatementsSkeleton() {
  return (
    <div aria-busy="true" className="rounded-lg border border-line bg-surf">
      <span className="sr-only">正在加载网易结算单</span>
      <div className="border-b border-line px-4 py-3">
        <Skeleton className="h-5 w-28" />
      </div>
      <div className="flex flex-col gap-3 px-4 py-3">
        {[0, 1, 2, 3, 4].map((i) => (
          <Skeleton key={i} className="h-5" />
        ))}
      </div>
    </div>
  )
}

/** 网易结算单（结算期下的一页）：结算单的表、读取的进度；能改收益预估设定的人下面有设定。 */
export function StatementsPage() {
  const can = useAccess()
  return (
    <>
      <PeriodsNav />
      <PageContent>
        <Suspense fallback={<StatementsSkeleton />}>
          <StatementsContent />
        </Suspense>
        {can('manageIncome') && <EstimateSettingsPanel className="max-w-[46rem]" />}
      </PageContent>
    </>
  )
}
