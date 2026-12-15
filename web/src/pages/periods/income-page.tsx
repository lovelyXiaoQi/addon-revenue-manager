import { useQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { Coins } from 'lucide-react'
import type * as React from 'react'
import { Link, useSearchParams } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { estimateHistoryQuery, estimateQuery, statementsQuery } from '@/api/queries/estimate'
import { useAccess } from '@/app/access'
import { BlockError } from '@/components/app/block-boundary'
import { StateLine } from '@/components/app/empty-state'
import { IconChevronLeft, IconChevronRight } from '@/components/app/icons'
import { Num } from '@/components/app/num'
import { PageContent } from '@/components/app/page'
import { Panel, PanelHeader } from '@/components/app/panel'
import { matchesQuery } from '@/components/app/search'
import { SearchBox } from '@/components/app/search-box'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { useUrlQuery } from '@/components/app/use-url-query'
import { Badge } from '@/components/ui/badge'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCaption, TableCell, TableFooter, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { dayOf } from '@/lib/bjtime'
import { PLACEHOLDER, formatFen, formatInteger, formatSharePercent, formatYuan } from '@/lib/format'
import type { AccountEstimate, Estimate, EstimateDeductions, EstimateHistory, EstimateModel, StatementList } from '@/types/estimate'

import {
  ecoRateText,
  estimateRangeText,
  formatPpm,
  formatWanDiamonds,
  ownEstimate,
  payTypeLabel,
  reasonLabel,
  splitsIncentives,
  statementStatus,
  tierText,
  withholds,
} from './estimate-model'
import { EcoRate, EstimateMembersTable, EstimateTitle } from './estimate-parts'
import { ACTUAL_COLUMNS, MODULE_COLUMNS, actualSortValue, moduleSortValue } from './period-sort'
import { OwnProfitCard } from './profit-cards'
import {
  BASELINE_PPM,
  actualRateOf,
  actualSummary,
  baselineDelta,
  composition,
  countsIncentives,
  deductionSource,
  ecoAverage,
  ecoFeeFen,
  ecoHistory,
  incomeHref,
  lastSelectable,
  moduleRows,
  profitMonths,
  shiftLabel,
  showsDeduction,
  yuanText,
  statementOf,
  type EcoPoint,
  type Segment,
} from './profit-model'
import { PeriodsNav } from './periods-nav'

/*
 * 收益详情（照参考实现 MCDevManager 的 IncomeDetailPage）：顶上是期的切换（‹ 2026-12 ›，旁边是这个月网易结算单的状态）和
 * 账号；左边依次是预估总览（预估税前总收益、税后与个税、收益构成、月总流水 / 开发者分成 / 模组激励 / 流水激励）、
 * 实际收益反推生态费（出单后：实际生态费率与 30% 的差、对照）、历史生态费（柱状图与各月）；右边是实际收益模组小结（出单、
 * 反推有效时）、模组收益明细（按作品）、每人应得。参考实现的说明句改成徽标和短语。只看自己的人只有自己的应得。
 */

const SEG_COLOR: Record<Segment['key'], string> = { base: 'bg-acc', return: 'bg-ok', module: 'bg-warn', flow: 'bg-mark' }

/** 一块指标（参考实现的 FinanceMetricTile）。 */
function Tile({ label, value, sub, className }: { label: React.ReactNode; value: React.ReactNode; sub?: React.ReactNode; className?: string }) {
  return (
    <div className={cn('flex min-w-0 flex-col gap-0.5 rounded-md bg-bg px-3 py-2.5', className)}>
      <span className="text-xs text-ink2">{label}</span>
      <span className="text-base font-semibold text-ink tabular-nums">{value}</span>
      {sub && <span className="text-xs text-ink3 tabular-nums">{sub}</span>}
    </div>
  )
}

/** 对照表的一行（参考实现的 FinanceKeyValueRow）。 */
function KeyValue({ label, value, strong = false, muted = false }: { label: React.ReactNode; value: React.ReactNode; strong?: boolean; muted?: boolean }) {
  return (
    <div className="flex items-baseline justify-between gap-3 py-1">
      <span className="text-sm text-ink2">{label}</span>
      <span className={cn('text-sm tabular-nums', strong ? 'font-semibold text-ink' : muted ? 'text-ink3' : 'text-ink')}>{value}</span>
    </div>
  )
}

/** 预估总览（参考实现的 ProfitHeroSummaryCard）。 */
function HeroSummary({ account, estimate }: { account: AccountEstimate; estimate: Estimate }) {
  const today = dayOf(liveNowSeconds())
  const m = account.model as EstimateModel
  const segments = composition(m)
  const segSum = segments.reduce((t, s) => t + s.fen, 0)
  const ret = m.return_fen
  const split = splitsIncentives(m)
  return (
    <Panel>
      <PanelHeader
        title={<EstimateTitle>{`${account.account_label} · 预估总览`}</EstimateTitle>}
        description={estimateRangeText(estimate, today)}
        actions={
          <>
            {account.pay_type && <Badge>{payTypeLabel(account.pay_type)}</Badge>}
            {!account.flow.complete && <StatusTag tone="warn">流水不齐</StatusTag>}
          </>
        }
      />
      <div className="flex flex-col gap-3 p-(--panel-x)">
        <div className="flex flex-col gap-2 rounded-md bg-sel/60 px-3.5 py-3">
          <span className="flex items-center gap-2 text-sm text-ink2">
            <Coins aria-hidden className="size-4 text-acc" />
            预估税前总收益
            {split && <Badge>不含激励</Badge>}
          </span>
          <span className="text-2xl font-semibold text-ink tabular-nums">{formatFen(m.pretax_fen)}</span>
          {split && (
            <span className="text-xs text-ink2 tabular-nums">
              {`含激励 ${formatFen(m.with_incentives.pretax_fen)}`}
              {m.projection.projected_diamonds !== null && ` · 预计 ${formatWanDiamonds(m.projection.projected_diamonds)}`}
            </span>
          )}
          {withholds(account.pay_type) && (
            <div className="flex items-center justify-between gap-3 rounded-md bg-surf/70 px-3 py-2">
              <span className="flex flex-col">
                <span className="text-xs text-ink2">预估税后到手</span>
                <span className="text-base font-semibold tabular-nums">{formatFen(m.after_tax_fen)}</span>
              </span>
              <span className="flex flex-col items-end">
                <span className="text-xs text-ink2">预估劳务个税</span>
                <span className="text-base tabular-nums">{`-${formatFen(m.tax_fen)}`}</span>
              </span>
            </div>
          )}
        </div>
        {segments.length > 0 && segSum > 0 && (
          <div className="flex flex-col gap-1.5">
            <span className="text-xs text-ink2">收益构成</span>
            <div aria-hidden className="flex h-2 gap-0.5 overflow-hidden rounded-full bg-track">
              {segments.map((s) => (
                <span key={s.key} className={cn('h-full', SEG_COLOR[s.key])} style={{ flexGrow: Math.max(s.fen / segSum, 0.02) }} />
              ))}
            </div>
            <ul className="flex flex-wrap gap-x-3 gap-y-1 text-xs text-ink2 tabular-nums">
              {segments.map((s) => (
                <li key={s.key} className="flex items-center gap-1.5">
                  <span aria-hidden className={cn('size-2 rounded-full', SEG_COLOR[s.key])} />
                  {`${s.label} ${((s.fen / segSum) * 100).toFixed(1)}%`}
                </li>
              ))}
            </ul>
          </div>
        )}
        <div className="grid grid-cols-2 gap-2">
          <Tile label="月总流水" value={`¥ ${yuanText(m.flow_yuan)}`} sub={`${formatInteger(account.diamonds)} 钻`} />
          <Tile label="开发者分成" value={formatFen(m.share_fen)} sub={ret > 0 ? `含返还 ${formatYuan(ret)}` : undefined} />
          <Tile label="模组激励合计" value={formatFen(m.module_incentive_fen)} sub={countsIncentives(m) ? undefined : '不计入'} />
          <Tile label="流水激励" value={formatFen(m.flow_incentive_fen)} sub={`分成返还 ${formatPpm(m.rebate_rate_ppm)}`} />
        </div>
        <KeyValue label="生态费率" value={<EcoRate model={m} />} />
      </div>
    </Panel>
  )
}

/**
 * 扣除（我们多出来的一块）：这个账号的主数字按这一期的扣除项扣了多少——税费、共有成本、组件成本（各组件，超过它分到的标出来）、
 * 净额；沿用上一期的扣除项带「沿用 2026-11」。没有扣除时不显示。
 */
function Deductions({ accountId, model: m, deductions }: { accountId: number; model: EstimateModel; deductions: EstimateDeductions | null }) {
  if (!deductions || !showsDeduction(m, deductions)) return null
  const source = deductionSource(deductions)
  const components = deductions.component_costs.filter((c) => c.account_id === accountId)
  return (
    <Panel>
      <PanelHeader
        title={<EstimateTitle>扣除</EstimateTitle>}
        description={`-${formatYuan(m.deduction_fen)}`}
        actions={
          <>
            {source && <Badge>{source}</Badge>}
            {m.deduction.capped && <StatusTag tone="warn">扣到上限</StatusTag>}
          </>
        }
      />
      <div className="flex flex-col divide-y divide-line px-(--panel-x) py-1">
        <KeyValue label="税后（交给分成）" value={formatFen(m.after_tax_fen)} />
        {m.deduction.tax_fen > 0 && <KeyValue label="税费" value={`-${formatFen(m.deduction.tax_fen)}`} />}
        {m.deduction.cost_fen > 0 && <KeyValue label="共有成本" value={`-${formatFen(m.deduction.cost_fen)}`} />}
        {components.map((c) => (
          <KeyValue
            key={c.component_id}
            label={
              <span className="flex items-center gap-1.5">
                {`组件成本 · ${c.name || `#${c.component_id}`}`}
                {c.capped && <StatusTag tone="warn">超过分到的</StatusTag>}
              </span>
            }
            value={`-${formatFen(c.cost_fen)}`}
          />
        ))}
        <KeyValue label="净额" value={formatFen(m.net_fen)} strong />
      </div>
    </Panel>
  )
}

/** 刻度对比条（参考实现的 EcoFeeRateGauge）：实际费率的条，30% 基准线。 */
function Gauge({ ppm }: { ppm: number }) {
  const scale = ppm > 480_000 ? 1_000_000 : 500_000
  const pct = (v: number) => `${Math.min(100, (v / scale) * 100)}%`
  return (
    <div aria-hidden className="flex flex-col gap-1">
      <div className="relative h-3.5">
        <span className="absolute inset-x-0 top-1/2 h-2 -translate-y-1/2 rounded-full bg-track" />
        <span className={cn('absolute top-1/2 left-0 h-2 -translate-y-1/2 rounded-full', ppm > BASELINE_PPM ? 'bg-warn' : 'bg-acc')} style={{ width: pct(ppm) }} />
        <span className="absolute inset-y-0 w-0.5 bg-ink2" style={{ left: pct(BASELINE_PPM) }} />
      </div>
      <div className="relative h-4 text-2xs text-ink3 tabular-nums">
        <span className="absolute left-0">0%</span>
        <span className="absolute -translate-x-1/2" style={{ left: pct(BASELINE_PPM) }}>
          基准 30%
        </span>
        <span className="absolute right-0">{formatPpm(scale)}</span>
      </div>
    </div>
  )
}

/** 实际收益反推生态费（参考实现的 EcoFeeReverseCard）：出单之前、反推不了时是一个徽标；出单、有效时是实际费率与 30% 的差和对照。 */
function EcoFeeReverse({ account, list, label, history }: { account: AccountEstimate; list: StatementList; label: string; history: EstimateHistory | undefined }) {
  const m = account.model as EstimateModel
  const point = history ? ecoHistory(history, account.account_id, 48).find((p) => p.month === label) : undefined
  const found = statementOf(list, account.account_id, label)
  let body: React.ReactNode
  if (found.kind === 'none') body = <StatusTag>未出单</StatusTag>
  else if (found.kind === 'ambiguous') body = <StatusTag tone="warn">同月多张</StatusTag>
  else {
    const s = found.statement
    const { ppm, reason } = actualRateOf(s, list.window)
    const table = (
      <div className="flex flex-col divide-y divide-line rounded-md bg-bg px-3 py-1">
        <KeyValue label="税前实际收益" value={formatFen(s.income_fen)} strong />
        {s.play_plan_fen > 0 && <KeyValue label="剔除畅玩计划" value={`-${formatFen(s.play_plan_fen)}`} muted />}
        <KeyValue label="预估总收益" value={formatFen(m.pretax_fen)} />
        <KeyValue label="按 30% 估" value={formatFen(m.pretax_at_baseline_fen)} muted />
        <KeyValue label="预估生态费率" value={ecoRateText(m)} muted />
      </div>
    )
    if (ppm === null) {
      body = (
        <div className="flex flex-col gap-2">
          <span className="flex flex-wrap items-center gap-1.5">
            <StatusTag tone="warn">{reasonLabel(reason)}</StatusTag>
          </span>
          {table}
        </div>
      )
    } else {
      const delta = baselineDelta(ppm)
      body = (
        <div className="flex flex-col gap-3">
          <div className="grid grid-cols-2 gap-2">
            <div className="flex flex-col gap-1 rounded-md bg-sel/60 px-3 py-2.5">
              <span className="flex items-center justify-between gap-2 text-xs text-ink2">
                实际生态费率
                <Badge tone={delta > 0 ? 'warn' : 'ok'}>{`${delta > 0 ? '+' : delta < 0 ? '-' : ''}${formatPpm(Math.abs(delta), true)}`}</Badge>
              </span>
              <span className="text-2xl font-semibold text-ink tabular-nums">{formatPpm(ppm, true)}</span>
            </div>
            <Tile label="实际生态费" value={formatFen(point?.fee_fen ?? ecoFeeFen(account.diamonds, ppm))} sub="预估基准 30%" />
          </div>
          <Gauge ppm={ppm} />
          {table}
        </div>
      )
    }
  }
  return (
    <Panel>
      <PanelHeader
        title="实际收益反推生态费"
        actions={found.kind === 'one' && <StatusTag tone={statementStatus(found.statement.status).tone}>{statementStatus(found.statement.status).label}</StatusTag>}
      />
      <div className="p-(--panel-x)">{body}</div>
    </Panel>
  )
}

/** 历史生态费的柱状图（参考实现的 EcoFeeTrendChart）：最近几个月，30% 的虚线，比基准高的用提醒色，当前月用强调色；点柱子换月份。 */
function EcoBars({ points, current, accountId }: { points: readonly EcoPoint[]; current: string; accountId: number }) {
  const shown = points.slice(0, 8).toReversed()
  const peak = Math.max(...shown.map((p) => p.ppm ?? 0), BASELINE_PPM)
  const top = Math.min(1_000_000, Math.max(peak * 1.15, BASELINE_PPM * 1.35, 400_000))
  const pct = (v: number) => `${(v / top) * 100}%`
  return (
    <div className="flex flex-col gap-1">
      <div className="relative h-24 rounded-md bg-bg px-2 pt-2">
        <span aria-hidden className="absolute inset-x-2 border-t border-dashed border-ink3" style={{ bottom: pct(BASELINE_PPM) }} />
        <div className="relative flex h-full items-end gap-2">
          {shown.map((p) => (
            <Link
              key={p.month}
              to={incomeHref(p.month, accountId)}
              aria-label={`${p.month} ${p.ppm === null ? reasonLabel(p.reason) : formatPpm(p.ppm, true)}`}
              title={`${p.month} · ${p.ppm === null ? reasonLabel(p.reason) : formatPpm(p.ppm, true)}`}
              className="flex h-full min-w-0 flex-1 items-end justify-center rounded-sm hover:bg-hover"
            >
              <span
                className={cn(
                  'block w-full max-w-7 rounded-t-[3px]',
                  p.ppm === null ? 'bg-line2' : p.month === current ? 'bg-acc' : p.ppm > BASELINE_PPM ? 'bg-warn' : 'bg-mark',
                )}
                style={{ height: p.ppm === null ? '4px' : pct(p.ppm) }}
              />
            </Link>
          ))}
        </div>
      </div>
      <div aria-hidden className="flex gap-2 px-2 text-2xs text-ink3 tabular-nums">
        {shown.map((p) => (
          <span key={p.month} className={cn('min-w-0 flex-1 text-center', p.month === current && 'font-medium text-ink')}>
            {`${Number(p.month.slice(5))}月`}
          </span>
        ))}
      </div>
    </div>
  )
}

/** 历史生态费（参考实现的 EcoFeeHistoryCard）：均值、柱状图、各月（点了换到那个月）。 */
function EcoHistory({ history, accountId, current }: { history: EstimateHistory; accountId: number; current: string }) {
  const points = ecoHistory(history, accountId)
  const avg = ecoAverage(points)
  return (
    <Panel>
      <PanelHeader title="历史生态费" description={avg === null ? undefined : `均值 ${formatPpm(avg, true)}`} />
      {points.length === 0 ? (
        <StateLine>无记录</StateLine>
      ) : (
        <div className="flex flex-col gap-2 p-(--panel-x)">
          <EcoBars points={points} current={current} accountId={accountId} />
          <ul className="flex flex-col rounded-md bg-bg py-1">
            {points.map((p) => (
              <li key={p.month}>
                <Link
                  to={incomeHref(p.month, accountId)}
                  aria-current={p.month === current ? 'page' : undefined}
                  className={cn('flex items-center justify-between gap-3 px-3 py-1.5 text-sm hover:bg-hover', p.month === current && 'bg-sel')}
                >
                  <span className="flex items-center gap-1.5 tabular-nums">
                    {p.month}
                    {p.month === current && <Badge>当前</Badge>}
                  </span>
                  <span className="flex items-center gap-3 tabular-nums">
                    {p.diff_fen !== null && (
                      <span className="text-xs text-ink3" title={`按 30% 估 ${formatYuan(p.default_fen)}`}>{`估差 ${formatYuan(p.diff_fen, { signed: true })}`}</span>
                    )}
                    {p.fee_fen !== null && <span className="text-xs text-ink3">{formatYuan(p.fee_fen)}</span>}
                    <span className={cn(p.ppm === null ? 'text-ink3' : p.ppm > BASELINE_PPM ? 'text-warn' : 'text-ink')}>
                      {p.ppm === null ? reasonLabel(p.reason) : formatPpm(p.ppm, true)}
                    </span>
                  </span>
                </Link>
              </li>
            ))}
          </ul>
        </div>
      )}
    </Panel>
  )
}

/** 实际收益模组小结（参考实现的 ActualModuleSummaryCard）：按实际生态费率拆出各作品的实际收益，和预估比。 */
function ActualModules({ account, list, label }: { account: AccountEstimate; list: StatementList; label: string }) {
  const m = account.model as EstimateModel
  // 默认按实际小计从高到低（actualSummary 的先后）；行首的序号是这个名次，换了排序也不变
  const sort = useTableSort('actual_sort', ACTUAL_COLUMNS, { key: 'subtotal', dir: 'desc' })
  const found = statementOf(list, account.account_id, label)
  if (found.kind !== 'one') return null
  const { ppm } = actualRateOf(found.statement, list.window)
  if (ppm === null) return null
  const sum = actualSummary(m, found.statement, ppm)
  const rows = sort.apply(
    sum.rows.map((r, i) => ({ r, rank: i + 1 })),
    (x, key) => actualSortValue(x.r, key),
  )
  return (
    <Panel>
      <PanelHeader title="实际收益模组小结" description={`实际生态费率 ${formatPpm(ppm, true)}`} />
      <div className="grid grid-cols-3 gap-2 p-(--panel-x) pb-0">
        <Tile label="模组实际合计" value={formatFen(sum.modules_fen)} className="bg-sel/60" />
        <Tile label="结算税前实际" value={formatFen(sum.settlement_fen)} />
        <Tile label="结算实收净额" value={formatFen(sum.net_fen)} />
      </div>
      <>
        <SortBar by={sort} labels={{ name: '作品', ratio: '占比', share: '分成（元）', incentive: '激励（元）', subtotal: '实际小计（元）', diff: '较预估（元）' }} />
        <Table density="compact" stickyFirst>
          <TableCaption>按实际生态费率拆出的各作品实际收益</TableCaption>
          <TableHeader>
            <TableRow>
              <SortHead by={sort} col="name">
                作品
              </SortHead>
              <SortHead by={sort} col="ratio" numeric>
                占比
              </SortHead>
              <SortHead by={sort} col="share" numeric>
                分成（元）
              </SortHead>
              <SortHead by={sort} col="incentive" numeric>
                激励（元）
              </SortHead>
              <SortHead by={sort} col="subtotal" numeric>
                实际小计（元）
              </SortHead>
              <SortHead by={sort} col="diff" numeric>
                较预估（元）
              </SortHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map(({ r, rank }) => (
              <TableRow key={r.component_id}>
                <TableRowHeader>
                  <span className="flex items-center gap-2">
                    <span className="w-4 text-right text-xs text-ink3 tabular-nums">{rank}</span>
                    {r.name}
                  </span>
                </TableRowHeader>
                <TableCell numeric className="text-ink2">
                  {formatSharePercent(r.income_share_bps)}
                </TableCell>
                <TableCell numeric>
                  <Num value={r.share_fen} kind="fen" />
                </TableCell>
                <TableCell numeric>{r.incentive_fen > 0 ? <Num value={r.incentive_fen} kind="fen" /> : <span className="text-ink3">{PLACEHOLDER}</span>}</TableCell>
                <TableCell numeric className="font-medium">
                  <Num value={r.subtotal_fen} kind="fen" />
                </TableCell>
                <TableCell numeric>
                  <Num value={r.subtotal_fen - r.estimated_fen} kind="fen" signed negative="bad" />
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
          <TableFooter>
            {sum.flow_incentive_fen > 0 && (
              <TableRow>
                <TableRowHeader className="font-normal text-ink2">流水激励</TableRowHeader>
                <TableCell colSpan={3} />
                <TableCell numeric>
                  <Num value={sum.flow_incentive_fen} kind="fen" signed />
                </TableCell>
                <TableCell />
              </TableRow>
            )}
            {sum.play_plan_fen > 0 && (
              <TableRow>
                <TableRowHeader className="font-normal text-ink2">畅玩计划收益</TableRowHeader>
                <TableCell colSpan={3} />
                <TableCell numeric>
                  <Num value={sum.play_plan_fen} kind="fen" signed />
                </TableCell>
                <TableCell />
              </TableRow>
            )}
            <TableRow>
              <TableRowHeader>税前实际合计</TableRowHeader>
              <TableCell colSpan={3} />
              <TableCell numeric>
                <Num value={sum.settlement_fen} kind="fen" />
              </TableCell>
              <TableCell />
            </TableRow>
          </TableFooter>
        </Table>
      </>
    </Panel>
  )
}

/** 各档作品数：「5 档 1 · 3 档 2」（0 档不写）。 */
const tierSummary = (counts: readonly number[]) =>
  counts
    .map((n, tier) => ({ n, tier }))
    .filter(({ n, tier }) => tier > 0 && n > 0)
    .toReversed()
    .map(({ n, tier }) => `${tier} 档 ${n}`)
    .join(' · ')

/**
 * 模组收益明细（参考实现的 ModuleIncomeCard，这里是一张表）：设了分成的按流水从高到低逐件列；没设分成的折成最后一行
 * 「未设分成 · N 件」（它们的钱留在公账），合计仍是账号的合计。
 */
function Modules({ model }: { model: EstimateModel }) {
  const { rows: listed, unregistered } = moduleRows(model)
  // 表上方的搜索（地址栏 modules_q）：按名称或作品 ID；搜索时不列「未设分成」那一行（它是几件的合计），合计跟着筛出来的行
  const [q, setQ] = useUrlQuery('modules_q')
  const searching = q.trim() !== ''
  const all = unregistered ? [...listed, unregistered] : listed
  const rows = searching ? listed.filter((r) => matchesQuery(q, r.name, r.item_id)) : all
  // 默认按流水从高到低（moduleRows 的先后）；行首的序号是流水的名次，换了排序也不变；「未设分成」那一行留在最后
  const sort = useTableSort('modules_sort', MODULE_COLUMNS, { key: 'flow', dir: 'desc' })
  const shown = [
    ...sort.apply(
      listed.map((r, i) => ({ r, rank: i + 1 })).filter((x) => !searching || rows.includes(x.r)),
      (x, key) => moduleSortValue(x.r, key),
    ),
    ...(unregistered && !searching ? [{ r: unregistered, rank: null }] : []),
  ]
  const withIncentives = countsIncentives(model)
  const tiers = tierSummary(model.tier_counts)
  const total = rows.reduce(
    (t, r) => ({ flow: t.flow + r.diamonds, share: t.share + r.share_fen, ret: t.ret + r.return_fen, inc: t.inc + r.incentive_fen, sub: t.sub + r.subtotal_fen }),
    { flow: 0, share: 0, ret: 0, inc: 0, sub: 0 },
  )
  return (
    <Panel>
      <PanelHeader
        title="模组收益明细"
        description={[`${model.items.length} 件`, tiers].filter(Boolean).join(' · ')}
        actions={!withIncentives && <Badge>激励不计入</Badge>}
      />
      {all.length > 0 && (
        <div className="flex flex-wrap items-center gap-2 border-b border-line px-(--panel-x) py-2">
          <SearchBox value={q} onChange={setQ} label="搜索作品" shown={rows.length} total={listed.length} />
        </div>
      )}
      {rows.length === 0 ? (
        <StateLine>{searching ? '无匹配作品' : '无流水'}</StateLine>
      ) : (
        <>
          <SortBar by={sort} labels={{ name: '作品', flow: '流水收益（元）', share: '开发者分成（元）', returned: '其中返还（元）', incentive: '模组激励（元）', subtotal: '小计（元）' }} />
          <Table density="compact" stickyFirst>
            <TableCaption>各作品的流水与占比、开发者分成、分成返还、激励档位与模组激励、小计</TableCaption>
            <TableHeader>
              <TableRow>
                <SortHead by={sort} col="name">
                  作品 · 流水占比
                </SortHead>
                <SortHead by={sort} col="flow" numeric>
                  流水收益（元）
                </SortHead>
                <SortHead by={sort} col="share" numeric>
                  开发者分成（元）
                </SortHead>
                <SortHead by={sort} col="returned" numeric>
                  其中返还（元）
                </SortHead>
                <SortHead by={sort} col="incentive" numeric>
                  模组激励（元）
                </SortHead>
                <SortHead by={sort} col="subtotal" numeric>
                  小计（元）
                </SortHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {shown.map(({ r, rank }) => (
                <TableRow key={r.component_id ?? 'unregistered'} className={r.component_id === null ? 'text-ink2' : undefined}>
                  <TableRowHeader className={r.component_id === null ? 'font-normal text-ink2' : undefined}>
                    <span className="flex items-center gap-2" title={r.item_id || undefined}>
                      <span className="w-4 text-right text-xs text-ink3 tabular-nums">{rank ?? ''}</span>
                      {r.component_id === null && unregistered ? `未设分成 · ${unregistered.count} 件` : r.name || r.item_id}
                    </span>
                    <span className="mt-1 flex items-center gap-2 pl-6 font-normal">
                      <span aria-hidden className="h-1 w-14 overflow-hidden rounded-full bg-track">
                        <span className="block h-full bg-mark" style={{ width: `${r.flow_share_bps / 100}%` }} />
                      </span>
                      <span className="text-xs text-ink2 tabular-nums">{formatSharePercent(r.flow_share_bps)}</span>
                    </span>
                    {/* 手机宽度下小计列在很右边，在固定的首列里另起一行也写一份 */}
                    <span className="mt-0.5 block pl-6 text-xs font-normal tabular-nums sm:hidden">
                      {'小计 '}
                      <Num value={r.subtotal_fen} kind="fen" />
                    </span>
                  </TableRowHeader>
                  <TableCell numeric>
                    <Num value={r.diamonds} kind="fen" />
                  </TableCell>
                  <TableCell numeric>
                    <Num value={r.share_fen} kind="fen" />
                  </TableCell>
                  <TableCell numeric className="text-ink2">
                    {r.return_fen > 0 ? <Num value={r.return_fen} kind="fen" /> : <span className="text-ink3">{PLACEHOLDER}</span>}
                  </TableCell>
                  <TableCell numeric className={withIncentives ? undefined : 'text-ink3'}>
                    {r.tier > 0 && <span className="mr-1.5 text-xs text-ink3">{tierText(r.tier)} 档</span>}
                    {r.incentive_fen > 0 ? <Num value={r.incentive_fen} kind="fen" /> : <span className="text-ink3">{PLACEHOLDER}</span>}
                  </TableCell>
                  <TableCell numeric className="font-medium">
                    <Num value={r.subtotal_fen} kind="fen" />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
            <TableFooter>
              <TableRow>
                <TableRowHeader>
                  合计
                  <span className="block text-xs font-normal tabular-nums sm:hidden">
                    {'小计 '}
                    <Num value={total.sub} kind="fen" />
                  </span>
                </TableRowHeader>
                <TableCell numeric>
                  <Num value={total.flow} kind="fen" />
                </TableCell>
                <TableCell numeric>
                  <Num value={total.share} kind="fen" />
                </TableCell>
                <TableCell numeric>
                  <Num value={total.ret} kind="fen" />
                </TableCell>
                <TableCell numeric>
                  <Num value={total.inc} kind="fen" />
                </TableCell>
                <TableCell numeric>
                  <Num value={total.sub} kind="fen" />
                </TableCell>
              </TableRow>
            </TableFooter>
          </Table>
        </>
      )}
    </Panel>
  )
}

/** 期的切换条（参考实现的 MonthNavigatorBar）：‹ 期名 ›、这个月网易结算单的状态、起止；右边是账号。 */
function MonthBar({
  label,
  estimate,
  statementTag,
  accounts,
  account,
  onAccount,
}: {
  label: string
  estimate: Estimate | undefined
  statementTag: React.ReactNode
  accounts: readonly AccountEstimate[]
  account: number | null
  onAccount: (id: number) => void
}) {
  const today = dayOf(liveNowSeconds())
  const [params] = useSearchParams()
  const max = lastSelectable(today)
  const to = (next: string) => {
    const q = new URLSearchParams(params)
    q.set('period', next)
    return `?${q.toString()}`
  }
  const prev = shiftLabel(label, -1)
  const next = shiftLabel(label, 1)
  const step = 'grid size-8 place-items-center rounded-md text-ink2 hover:bg-hover hover:text-ink'
  return (
    <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 rounded-lg border border-line bg-surf px-2 py-1.5">
      <div className="flex min-w-0 items-center gap-1">
        <Link to={to(prev)} aria-label={`上一期 ${prev}`} className={step}>
          <IconChevronLeft aria-hidden className="size-4" />
        </Link>
        <span className="flex min-w-0 flex-wrap items-center gap-2 px-1">
          <h2 className="text-base font-semibold text-ink tabular-nums">{`${label} 结算期`}</h2>
          {statementTag}
          {estimate && <span className="text-xs text-ink3 tabular-nums">{estimateRangeText(estimate, today)}</span>}
        </span>
        {label < max ? (
          <Link to={to(next)} aria-label={`下一期 ${next}`} className={step}>
            <IconChevronRight aria-hidden className="size-4" />
          </Link>
        ) : (
          <span aria-hidden className={cn(step, 'pointer-events-none opacity-40')}>
            <IconChevronRight className="size-4" />
          </span>
        )}
      </div>
      {accounts.length > 1 && account !== null && (
        <ToggleGroup size="sm" aria-label="网易账号" value={String(account)} onValueChange={(v) => onAccount(Number(v))}>
          {accounts.map((a) => (
            <ToggleGroupItem key={a.account_id} value={String(a.account_id)}>
              {a.account_label}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
      )}
    </div>
  )
}

function DetailSkeleton() {
  return (
    <div aria-busy="true" className="flex flex-wrap items-start gap-(--page-gap)">
      <span className="sr-only">正在加载收益详情</span>
      <Skeleton className="h-80 min-w-0 flex-[1_1_380px] rounded-lg" />
      <Skeleton className="h-80 min-w-0 flex-[2_1_560px] rounded-lg" />
    </div>
  )
}

function IncomeContent() {
  const can = useAccess()
  const all = can('incomeAll')
  const today = dayOf(liveNowSeconds())
  const [params, setParams] = useSearchParams()
  const label = params.get('period') ?? profitMonths(today)[0]?.label ?? ''
  const query = useQuery(estimateQuery(label))
  const statements = useQuery({ ...statementsQuery({}), enabled: all })
  // 429 时 TanStack Query 保留上一次的数据，照样画
  const history = useQuery({ ...estimateHistoryQuery(), enabled: all })
  const estimate = query.data
  const pe = (estimate?.accounts ?? []).filter((a) => a.platform === 'pe' && a.model)
  const wanted = Number(params.get('account'))
  const account = pe.find((a) => a.account_id === wanted) ?? pe[0] ?? null
  const onAccount = (id: number) =>
    setParams(
      (prev) => {
        const q = new URLSearchParams(prev)
        q.set('account', String(id))
        return q
      },
      { replace: true, preventScrollReset: true },
    )
  const list = statements.data
  const found = account && list ? statementOf(list, account.account_id, label) : null
  const statementTag =
    found?.kind === 'one' ? <StatusTag tone={statementStatus(found.statement.status).tone}>{statementStatus(found.statement.status).label}</StatusTag> : found ? <StatusTag>未出单</StatusTag> : null

  let body: React.ReactNode
  if (query.isError && !estimate) body = <BlockError what="收益预估" error={query.error} onRetry={() => void query.refetch()} retrying={query.isFetching} />
  else if (!estimate) body = <DetailSkeleton />
  else if (!all) {
    const own = ownEstimate(estimate)
    body = own ? (
      <div className="max-w-xl">
        <OwnProfitCard title={`${estimate.period} 应得`} member={own} defaultOpen />
      </div>
    ) : (
      <StateLine>无应得</StateLine>
    )
  } else if (!account) body = <StateLine>无手机版流水</StateLine>
  else
    body = (
      <div className="flex flex-wrap items-start gap-(--page-gap)">
        <div className="flex min-w-0 flex-[1_1_380px] flex-col gap-(--page-gap) xl:max-w-[30rem]">
          <HeroSummary account={account} estimate={estimate} />
          {account.model && <Deductions accountId={account.account_id} model={account.model} deductions={estimate.deductions} />}
          {list && <EcoFeeReverse account={account} list={list} label={label} history={history.data} />}
          {history.data && <EcoHistory history={history.data} accountId={account.account_id} current={label} />}
        </div>
        <div className="flex min-w-0 flex-[2_1_560px] flex-col gap-(--page-gap)">
          {list && <ActualModules account={account} list={list} label={label} />}
          {account.model && <Modules model={account.model} />}
          {estimate.members.length > 0 && (
            <Panel>
              <PanelHeader title={<EstimateTitle>每人应得 · 手机版</EstimateTitle>} />
              <EstimateMembersTable estimate={estimate} caption={`${label} 结算期每人预估应得，可以展开看来自哪些组件`} />
            </Panel>
          )}
        </div>
      </div>
    )

  return (
    <PageContent>
      <MonthBar label={label} estimate={estimate} statementTag={statementTag} accounts={pe} account={account?.account_id ?? null} onAccount={onAccount} />
      {body}
    </PageContent>
  )
}

/** 收益详情（结算期下的一页）。 */
export function IncomePage() {
  return (
    <>
      <PeriodsNav />
      <IncomeContent />
    </>
  )
}
