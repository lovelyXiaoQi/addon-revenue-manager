import { Link } from 'react-router'

import { useAccess } from '@/app/access'
import { StateLine } from '@/components/app/empty-state'
import { CopyCell } from '@/components/app/copy-cell'
import { Hint } from '@/components/app/hint'
import { Num } from '@/components/app/num'
import { Panel, PanelHeader } from '@/components/app/panel'
import { matchesQuery } from '@/components/app/search'
import { SearchBox } from '@/components/app/search-box'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { useUrlQuery } from '@/components/app/use-url-query'
import { Badge } from '@/components/ui/badge'
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableFooter,
  TableHead,
  TableHeader,
  TableRow,
  TableRowHeader,
} from '@/components/ui/table'
import { formatInteger, formatSharePercent } from '@/lib/format'
import { periodName } from '@/lib/period'
import type { PeriodDetail, RecordRow } from '@/types/periods'

import { componentName, earnedView, platformLabel, recordDrift, shareParts, type EarnedView } from './period-model'
import { recordColumns, recordSortValue, recordTie } from './period-sort'

/** 分得金额（元）；没有金额的是一个状态词（进公账、待到账、待计算、不参与、未计算）。 */
function Earned({ view }: { view: EarnedView }) {
  return view.kind === 'amount' ? <Num value={view.fen} kind="fen" /> : <span className="text-ink3">{view.text}</span>
}

/** 「成员甲 40.00% · 成员乙 40.00%」：每段不拆开，放不下时整段换行。没设分成的是状态标签。 */
function Shares({ record, own }: { record: RecordRow; own: boolean }) {
  if (record.shares.length === 0) {
    return own ? <Num value={null} /> : <StatusTag status="unshared" />
  }
  if (own) {
    // 只看自己的人：接口只给了自己那一项，名字就不用写了
    return <span className="text-ink2 tabular-nums">{record.shares.map((s) => formatSharePercent(s.ratio_bps)).join(' · ')}</span>
  }
  const parts = shareParts(record.shares)
  return (
    <span className="text-ink2">
      {parts.map((part, i) => (
        <span key={part} className="whitespace-nowrap">
          {part}
          {i < parts.length - 1 && <span className="text-ink3"> · </span>}
        </span>
      ))}
    </span>
  )
}

type RecordsTableProps = {
  detail: PeriodDetail
  /** 完整版（「组件明细」标签）：多出订单、退款单、总钻石几列和合计行。 */
  full?: boolean
}

/** 分得一格没有算出来的时候。 */
const NO_EARNED: EarnedView = { kind: 'muted', text: '—' }

/**
 * 每个「组件 × 平台」一行。算过之后流水变了的（recordDrift）多出「当前」「差额」两列：净钻石一列是计算时定格的，
 * 当前是现在的流水，分成仍按定格的数字。
 * 表头能排序（地址栏 records_sort，概览的简表和「组件明细」标签共用）；合计行不动。
 */
function RecordsTable({ detail, full = false }: RecordsTableProps) {
  const can = useAccess()
  const all = can('incomeAll')
  const own = all ? undefined : (detail.member_shares[0] ?? null)
  // 完整表上方的搜索（地址栏 records_q）：按名称或作品 ID；合计跟着筛出来的行，列不跟着变
  const [q, setQ] = useUrlQuery('records_q')
  const records = full ? detail.records.filter((r) => matchesQuery(q, componentName(r), r.item_id)) : detail.records
  const views = records.map((r) => earnedView(r, { accounts: detail.accounts, own }))
  const drifted = detail.records.some((r) => recordDrift(r) !== null)
  const totals = records.reduce(
    (t, r) => ({
      orders: t.orders + r.totals.order_count,
      refunds: t.refunds + r.totals.refund_count,
      gross: t.gross + r.totals.gross_diamonds,
      refundDiamonds: t.refundDiamonds + r.totals.refund_diamonds,
      net: t.net + r.totals.net_diamonds,
    }),
    { orders: 0, refunds: 0, gross: 0, refundDiamonds: 0, net: 0 },
  )
  const earnedTotal = views.reduce((t, v) => t + (v.kind === 'amount' ? v.fen : 0), 0)
  // 有组件成本的期多出「分到」「组件成本」两列（分得是扣了组件成本的净额）
  const costs = all && detail.records.some((r) => (r.component_cost_fen ?? 0) > 0)
  const allottedTotal = records.reduce((t, r) => t + (r.allotted_fen ?? 0), 0)
  const costTotal = records.reduce((t, r) => t + (r.component_cost_fen ?? 0), 0)
  const net = drifted ? '计算时净钻石' : '净钻石'
  const sort = useTableSort('records_sort', recordColumns({ full, drifted, own: !all, costs }))
  const lines = sort.apply(
    records.map((record, i) => ({ record, earned: views[i] ?? NO_EARNED })),
    recordSortValue,
    recordTie,
  )

  const earnedLabel = all ? '分得（元）' : '我分到（元）'
  const labels = {
    name: '组件',
    account: '账号 · 平台',
    orders: '订单',
    refunds: '退款单',
    gross: '总钻石',
    refundDiamonds: '退款钻石',
    net,
    live: '当前',
    diff: '差额',
    mine: '我的比例',
    allotted: '分到（元）',
    cost: '组件成本（元）',
    earned: earnedLabel,
  }

  const search = full && (
    <div className="flex flex-wrap items-center gap-2 border-b border-line px-(--panel-x) py-2">
      <SearchBox value={q} onChange={setQ} label="搜索组件" shown={records.length} total={detail.records.length} />
    </div>
  )
  if (records.length === 0) {
    return (
      <>
        {search}
        <StateLine>无匹配组件</StateLine>
      </>
    )
  }

  return (
    <>
      {search}
      <SortBar by={sort} labels={labels} />
      <Table density="compact" stickyFirst>
        <TableCaption>{`${periodName(detail.period)} 结算期每个组件在每个平台的流水和分成`}</TableCaption>
        <TableHeader>
          <TableRow>
            <SortHead by={sort} col="name">
              组件
            </SortHead>
            <SortHead by={sort} col="account">
              账号 · 平台
            </SortHead>
            {full && (
              <SortHead by={sort} col="orders" numeric>
                订单
              </SortHead>
            )}
            {full && (
              <SortHead by={sort} col="refunds" numeric>
                退款单
              </SortHead>
            )}
            {full && (
              <SortHead by={sort} col="gross" numeric>
                总钻石
              </SortHead>
            )}
            <SortHead by={sort} col="refundDiamonds" numeric>
              退款钻石
            </SortHead>
            <SortHead by={sort} col="net" numeric>
              {net}
            </SortHead>
            {drifted && (
              <SortHead by={sort} col="live" numeric>
                当前
              </SortHead>
            )}
            {drifted && (
              <SortHead by={sort} col="diff" numeric>
                差额
              </SortHead>
            )}
            {all ? (
              <TableHead>分成结构</TableHead>
            ) : (
              <SortHead by={sort} col="mine">
                我的比例
              </SortHead>
            )}
            {costs && (
              <SortHead by={sort} col="allotted" numeric>
                分到（元）
              </SortHead>
            )}
            {costs && (
              <SortHead by={sort} col="cost" numeric>
                组件成本（元）
              </SortHead>
            )}
            <SortHead by={sort} col="earned" numeric>
              {earnedLabel}
            </SortHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {lines.map(({ record: r, earned }) => {
            const diff = recordDrift(r)
            return (
              <TableRow key={`${r.component_id}-${r.platform}`}>
                <TableRowHeader>
                  <span className="inline-flex flex-wrap items-center gap-x-2 gap-y-0.5">
                    <CopyCell value={r.item_id} label="作品 ID">
                      {can('components') ? (
                        <Link to={`/components/${r.component_id}`} className="rounded-sm hover:underline">
                          {componentName(r)}
                        </Link>
                      ) : (
                        componentName(r)
                      )}
                    </CopyCell>
                    {r.missing_days > 0 && <Badge tone="warn">{`缺 ${r.missing_days} 天`}</Badge>}
                    {/* 设了跳过拉取、库里有流水：照常计入（流水页不列它，合计会和这里不一样） */}
                    {r.skip_sync && <StatusTag status="skipConfigured" />}
                  </span>
                  {/* 手机宽度下分得一列在很右边，跟在固定的首列里也写一份 */}
                  <span className="block text-xs font-normal text-ink2 tabular-nums sm:hidden">
                    {`${earnedLabel.replace('（元）', '')} `}
                    <Earned view={earned} />
                  </span>
                </TableRowHeader>
                <TableCell className="whitespace-nowrap">
                  {r.account_label} · {platformLabel(r.platform)}
                </TableCell>
                {full && (
                  <TableCell numeric>
                    <Num value={r.totals.order_count} />
                  </TableCell>
                )}
                {full && (
                  <TableCell numeric>
                    <Num value={r.totals.refund_count} />
                  </TableCell>
                )}
                {full && (
                  <TableCell numeric>
                    <Num value={r.totals.gross_diamonds} kind="diamonds" />
                  </TableCell>
                )}
                <TableCell numeric>
                  <Num value={r.totals.refund_diamonds} kind="diamonds" />
                </TableCell>
                <TableCell numeric>
                  <Num value={r.totals.net_diamonds} kind="diamonds" />
                </TableCell>
                {drifted && (
                  <TableCell numeric>
                    <Num value={diff === null ? null : r.live_net_diamonds} kind="diamonds" />
                  </TableCell>
                )}
                {drifted && (
                  <TableCell numeric className="text-warn">
                    <Num value={diff} kind="diamonds" signed />
                  </TableCell>
                )}
                <TableCell className="whitespace-normal">
                  <Shares record={r} own={!all} />
                </TableCell>
                {costs && (
                  <TableCell numeric className="text-ink2">
                    <Num value={r.allotted_fen} kind="fen" />
                  </TableCell>
                )}
                {costs && (
                  <TableCell numeric className="text-ink2">
                    {(r.component_cost_fen ?? 0) > 0 ? <Num value={-(r.component_cost_fen ?? 0)} kind="fen" /> : <Num value={r.component_cost_fen === null ? null : 0} kind="fen" />}
                  </TableCell>
                )}
                <TableCell numeric>
                  <Earned view={earned} />
                </TableCell>
              </TableRow>
            )
          })}
        </TableBody>
        {full && (
          <TableFooter>
            <TableRow>
              <TableRowHeader>合计</TableRowHeader>
              <TableCell />
              <TableCell numeric>
                <Num value={totals.orders} />
              </TableCell>
              <TableCell numeric>
                <Num value={totals.refunds} />
              </TableCell>
              <TableCell numeric>
                <Num value={totals.gross} kind="diamonds" />
              </TableCell>
              <TableCell numeric>
                <Num value={totals.refundDiamonds} kind="diamonds" />
              </TableCell>
              <TableCell numeric>
                <Num value={totals.net} kind="diamonds" />
              </TableCell>
              {drifted && <TableCell colSpan={2} />}
              <TableCell />
              {costs && (
                <TableCell numeric>
                  <Num value={allottedTotal} kind="fen" />
                </TableCell>
              )}
              {costs && (
                <TableCell numeric>
                  <Num value={-costTotal} kind="fen" />
                </TableCell>
              )}
              <TableCell numeric>
                <Num value={earnedTotal} kind="fen" />
              </TableCell>
            </TableRow>
          </TableFooter>
        )}
      </Table>
    </>
  )
}

/** 稿 B「组件明细」：每个「组件 × 平台」一行。概览里是简表，「组件明细」标签里是完整表。 */
export function RecordsPanel({ detail, full = false, className }: RecordsTableProps & { className?: string }) {
  const can = useAccess()
  const everyone = can('incomeAll')
  // 没设分成的组件不在明细里列（钱留在公账）：个数从各账号行加起来
  const unshared = everyone ? detail.accounts.reduce((t, a) => t + a.unregistered_components, 0) : 0
  const facts = [everyone ? `${formatInteger(detail.records.length)} 行` : '与你有关的组件'].filter(Boolean)

  return (
    <Panel className={className}>
      <PanelHeader
        title="组件明细"
        description={detail.records.length > 0 ? facts.join(' · ') : undefined}
        actions={
          <>
            {unshared > 0 &&
              (can('manageItems') ? (
                <Link to="/components?filter=unshared" className="text-link tabular-nums">{`未设分成 ${unshared}`}</Link>
              ) : (
                <span className="tabular-nums">{`未设分成 ${unshared}`}</span>
              ))}
            {unshared > 0 && <Hint label="未设分成">未设分成的组件对应的到账进公账</Hint>}
            {!full && (
              <Link to={{ search: '?tab=daily' }} className="text-link">
                每日数据
              </Link>
            )}
          </>
        }
      />
      {detail.records.length === 0 ? (
        <StateLine>{everyone ? '无流水' : '无与你有关的组件'}</StateLine>
      ) : (
        <RecordsTable detail={detail} full={full} />
      )}
    </Panel>
  )
}
