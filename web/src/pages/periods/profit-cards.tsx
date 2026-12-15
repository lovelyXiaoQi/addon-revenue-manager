import { useQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { Coins, SquareArrowUpRight } from 'lucide-react'
import { useId, useState } from 'react'
import type * as React from 'react'
import { Link } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { estimateQuery } from '@/api/queries/estimate'
import { useAccess } from '@/app/access'
import { BlockError } from '@/components/app/block-boundary'
import { StateLine } from '@/components/app/empty-state'
import { IconChevronDown } from '@/components/app/icons'
import { Panel, PanelHeader } from '@/components/app/panel'
import { StatusTag } from '@/components/app/status-tag'
import { Badge } from '@/components/ui/badge'
import { CollapsePanel } from '@/components/ui/collapse'
import { Skeleton } from '@/components/ui/skeleton'
import { dayOf } from '@/lib/bjtime'
import { PLACEHOLDER, formatFen, formatInteger, formatSharePercent, formatYuan } from '@/lib/format'
import type { AccountEstimate, Estimate, EstimateDeductions, EstimateMember, EstimateModel } from '@/types/estimate'

import { estimateRangeText, formatPpm, formatWanDiamonds, ownEstimate, payTypeLabel, splitsIncentives, withholds } from './estimate-model'
import { EcoRate, EstimateTitle, FlowGapsBadge } from './estimate-parts'
import { accountPairs, countsIncentives, deductionSource, incomeHref, ownTitle, showsDeduction, yuanText, type AccountPair, type ProfitMonth } from './profit-model'

/*
 * 收益速算卡片（照参考实现 MCDevManager 的 ProfitCard）：一个网易账号一张卡。卡头是账号、预估税前总收益（大字）和税后；
 * 点卡头展开，依次是：月总流水与开发者分成、模组激励（各作品）、流水激励与分成返还、生态费率、税前 / 税 / 税后、扣除、
 * 电脑版流水。右边的「›」进收益详情。我们多出来的量（生态费率的来源、流水不齐、会过 5000 万钻时含 / 不含激励两组数、
 * 电脑版、多账号的合计）放在各自该在的位置，写成数据和徽标，不写说明句。
 */

/** 卡里的一块（参考实现的 DetailSection）：浅一层的底，几行「名称 — 数值」。 */
function Section({ title, children, className }: { title?: React.ReactNode; children: React.ReactNode; className?: string }) {
  return (
    <div className={cn('flex min-w-0 flex-col gap-1.5 rounded-md bg-bg px-3 py-2.5', className)}>
      {title && <div className="text-xs font-medium text-acc">{title}</div>}
      {children}
    </div>
  )
}

/** 一行：左边名称，右边数值（等宽右对齐），数值下面可以有一行小字。 */
function Line({ label, value, sub, muted = false }: { label: React.ReactNode; value: React.ReactNode; sub?: React.ReactNode; muted?: boolean }) {
  return (
    <div className="flex min-w-0 items-baseline justify-between gap-3">
      <span className="min-w-0 truncate text-xs text-ink2">{label}</span>
      <span className={cn('flex shrink-0 flex-col items-end text-sm font-medium tabular-nums', muted ? 'text-ink3' : 'text-ink')}>
        {value}
        {sub && <span className="text-xs font-normal text-ink3">{sub}</span>}
      </span>
    </div>
  )
}

/**
 * 卡头：图标、名字（和徽标）、大字的数和下面一行小字；整块是展开按钮，末尾朝下的箭头（展开后朝上）。右边单独一个进收益详情的链接，
 * 用「带箭头的方框」（跳到另一页），和展开的箭头分开。
 */
function CardHead({
  title,
  tags,
  amount,
  sub,
  open,
  controls,
  onToggle,
  href,
  hrefLabel,
}: {
  title: React.ReactNode
  tags?: React.ReactNode
  amount: React.ReactNode
  sub?: string
  open: boolean
  controls: string
  onToggle: () => void
  href?: string
  hrefLabel?: string
}) {
  return (
    <div className="flex items-center gap-1 pr-1.5">
      <button
        type="button"
        aria-expanded={open}
        aria-controls={controls}
        onClick={onToggle}
        className="flex min-w-0 flex-1 items-center gap-2.5 rounded-md py-3 pl-3.5 text-left hover:bg-hover/60"
      >
        <Coins aria-hidden className="size-5 shrink-0 text-acc" />
        <span className="flex min-w-0 flex-col gap-1">
          <span className="truncate text-sm font-medium text-ink">{title}</span>
          {tags && <span className="flex flex-wrap gap-1">{tags}</span>}
        </span>
        <span className="ml-auto flex shrink-0 flex-col items-end pr-1">
          <span className="text-xl font-semibold text-ink tabular-nums">{amount}</span>
          {/* 几样小字（含激励、税后、净额）各占一行：放在一行里会挤到左边的名字和徽标上 */}
          {sub && (
            <span className="flex flex-col items-end text-xs leading-4 text-ink3 tabular-nums">
              {sub.split(' · ').map((part) => (
                <span key={part} className="whitespace-nowrap">
                  {part}
                </span>
              ))}
            </span>
          )}
        </span>
        <IconChevronDown aria-hidden className={cn('size-4 shrink-0 text-ink3 transition-transform duration-(--dur-fast)', open && 'rotate-180')} />
      </button>
      {href && (
        <Link to={href} aria-label={hrefLabel} title="收益详情" className="grid size-8 shrink-0 place-items-center rounded-md text-ink3 hover:bg-hover hover:text-ink">
          <SquareArrowUpRight aria-hidden className="size-4" />
        </Link>
      )}
    </div>
  )
}

const card = 'min-w-0 self-start rounded-lg border border-line bg-surf'

/** 税后那一小行：主数字不含激励时先写含激励的税前；会估税的账号写税后；有扣除的写净额。 */
function headSub(pe: AccountEstimate, deductions: EstimateDeductions | null): string | undefined {
  const m = pe.model
  if (!m) return undefined
  const parts = [
    splitsIncentives(m) ? `含激励 ${formatYuan(m.with_incentives.pretax_fen)}` : '',
    withholds(pe.pay_type) ? `税后 ${formatYuan(m.after_tax_fen)}` : '',
    showsDeduction(m, deductions) ? `净额 ${formatYuan(m.net_fen)}` : '',
  ]
  return parts.filter(Boolean).join(' · ') || undefined
}

/** 这个账号的组件成本有没有超过它预估分到的（只扣到分到的为止）。 */
const componentCapped = (accountId: number, d: EstimateDeductions | null) => !!d?.component_costs.some((c) => c.capped && c.account_id === accountId)

/**
 * 扣除一块：合计（负数）、税费 / 共有成本 / 组件成本三个数、净额；沿用上一期的扣除项带「沿用 2026-11」，扣不下去扣到 0 的带「扣到上限」。
 * 没有扣除时不显示。
 */
export function DeductionSection({ accountId, model: m, deductions }: { accountId: number; model: EstimateModel; deductions: EstimateDeductions | null }) {
  if (!showsDeduction(m, deductions)) return null
  const source = deductionSource(deductions)
  const capped = m.deduction.capped || componentCapped(accountId, deductions)
  return (
    <Section>
      <Line
        label={
          <span className="flex items-center gap-1.5">
            扣除
            {source && <Badge>{source}</Badge>}
            {capped && <StatusTag tone="warn">扣到上限</StatusTag>}
          </span>
        }
        value={`-${formatYuan(m.deduction_fen)}`}
      />
      {m.deduction.tax_fen > 0 && <Line label="· 税费" value={`-${formatYuan(m.deduction.tax_fen)}`} muted />}
      {m.deduction.cost_fen > 0 && <Line label="· 共有成本" value={`-${formatYuan(m.deduction.cost_fen)}`} muted />}
      {m.deduction.component_cost_fen > 0 && <Line label="· 组件成本" value={`-${formatYuan(m.deduction.component_cost_fen)}`} muted />}
      <Line label="净额" value={formatYuan(m.net_fen)} />
    </Section>
  )
}

/** 一个账号的卡。 */
export function ProfitCard({
  pair,
  label,
  deductions,
  defaultOpen = false,
}: {
  pair: AccountPair
  label: string
  deductions: EstimateDeductions | null
  defaultOpen?: boolean
}) {
  const [open, setOpen] = useState(defaultOpen)
  const id = useId()
  const { pe, pc } = pair
  const m = pe?.model ?? null
  const bad = (pe && !pe.flow.complete) || (pc && !pc.flow.complete)
  const tags = (
    <>
      {pe?.pay_type && <Badge>{payTypeLabel(pe.pay_type)}</Badge>}
      {bad && <StatusTag tone="warn">流水不齐</StatusTag>}
      {m?.capped && <Badge>已过 5000 万钻</Badge>}
    </>
  )
  const withIncentives = m ? countsIncentives(m) : true
  const ret = m?.return_fen ?? 0
  return (
    <section aria-label={`${pair.account_label} 收益速算`} className={card}>
      <CardHead
        title={pair.account_label}
        tags={tags}
        amount={m ? formatFen(m.pretax_fen) : pc ? `${formatInteger(pc.diamonds)} 钻` : PLACEHOLDER}
        sub={pe ? headSub(pe, deductions) : pc ? '电脑版流水' : undefined}
        open={open}
        controls={id}
        onToggle={() => setOpen((v) => !v)}
        href={m ? incomeHref(label, pair.account_id) : undefined}
        hrefLabel={`${pair.account_label} 收益详情`}
      />
      <CollapsePanel open={open} id={id}>
        <div className="flex flex-col gap-2 px-3 pb-3">
          {pe && (
            <Section>
              <Line
                label="月总流水(元)"
                value={m ? yuanText(m.flow_yuan) : formatYuan(pe.flow_fen)}
                sub={[`${formatInteger(pe.diamonds)} 钻`, m && splitsIncentives(m) && m.projection.projected_diamonds !== null ? `预计 ${formatWanDiamonds(m.projection.projected_diamonds)}` : ''].filter(Boolean).join(' · ')}
              />
              {m && <Line label="开发者分成(元)" value={formatYuan(m.share_fen)} sub={ret > 0 ? `含返还 ${formatYuan(ret)}` : undefined} />}
            </Section>
          )}
          {m && m.items.some((it) => it.incentive_fen > 0) && (
            <Section title={withIncentives ? '模组激励' : <span className="flex items-center gap-1.5">模组激励<Badge>不计入</Badge></span>}>
              {m.items
                .filter((it) => it.incentive_fen > 0)
                .map((it) => (
                  <Line key={it.component_id} label={it.name || it.item_id} value={formatYuan(it.incentive_fen)} muted={!withIncentives} />
                ))}
            </Section>
          )}
          {m && (
            <div className="grid grid-cols-2 gap-2">
              <Section>
                <Line label="流水激励" value={formatYuan(m.flow_incentive_fen)} muted={!withIncentives} />
              </Section>
              <Section>
                <Line label="分成返还" value={formatPpm(m.rebate_rate_ppm)} sub={ret > 0 ? formatYuan(ret) : undefined} />
              </Section>
            </div>
          )}
          {m && (
            <Section>
              <Line label="生态费率" value={<EcoRate model={m} />} />
              <Line label="预估税前总收益" value={formatYuan(m.pretax_fen)} sub={splitsIncentives(m) ? `含激励 ${formatYuan(m.with_incentives.pretax_fen)}` : undefined} />
              {withholds(pe?.pay_type ?? null) && (
                <>
                  <Line label="预估劳务个税" value={`-${formatYuan(m.tax_fen)}`} />
                  <Line label="预估税后到手" value={formatYuan(m.after_tax_fen)} />
                </>
              )}
            </Section>
          )}
          {m && <DeductionSection accountId={pair.account_id} model={m} deductions={deductions} />}
          {pc && (
            <Section>
              <Line label="电脑版流水(元)" value={formatYuan(pc.flow_fen)} sub={`${formatInteger(pc.diamonds)} 钻`} />
            </Section>
          )}
        </div>
      </CollapsePanel>
    </section>
  )
}

/** 多账号时的合计卡：各账号手机版主数字的合计，流水含电脑版。 */
export function TotalCard({ estimate }: { estimate: Estimate }) {
  const [open, setOpen] = useState(false)
  const id = useId()
  const models = estimate.accounts.flatMap((a) => (a.model ? [{ a, m: a.model }] : []))
  const sum = (pick: (x: (typeof models)[number]) => number) => models.reduce((t, x) => t + pick(x), 0)
  const tax = sum((x) => x.m.tax_fen)
  const after = sum((x) => x.m.after_tax_fen)
  const deduction = sum((x) => (showsDeduction(x.m, estimate.deductions) ? x.m.deduction_fen : 0))
  const flow = estimate.accounts.reduce((t, a) => t + a.flow_fen, 0)
  const diamonds = estimate.accounts.reduce((t, a) => t + a.diamonds, 0)
  return (
    <section aria-label="合计" className={card}>
      <CardHead
        title="合计"
        tags={<Badge>{`${accountPairs(estimate.accounts).length} 个账号`}</Badge>}
        amount={formatFen(sum((x) => x.m.pretax_fen))}
        sub={[tax > 0 ? `税后 ${formatYuan(after)}` : '', deduction > 0 ? `净额 ${formatYuan(sum((x) => x.m.net_fen))}` : ''].filter(Boolean).join(' · ') || undefined}
        open={open}
        controls={id}
        onToggle={() => setOpen((v) => !v)}
      />
      <CollapsePanel open={open} id={id}>
        <div className="flex flex-col gap-2 px-3 pb-3">
          <Section>
            <Line label="月总流水(元)" value={formatYuan(flow)} sub={`${formatInteger(diamonds)} 钻`} />
            <Line label="开发者分成(元)" value={formatYuan(sum((x) => x.m.share_fen))} />
            <Line label="模组激励" value={formatYuan(sum((x) => (countsIncentives(x.m) ? x.m.module_incentive_fen : 0)))} />
            <Line label="流水激励" value={formatYuan(sum((x) => (countsIncentives(x.m) ? x.m.flow_incentive_fen : 0)))} />
          </Section>
          <Section>
            <Line label="预估税前总收益" value={formatYuan(sum((x) => x.m.pretax_fen))} />
            {tax > 0 && (
              <>
                <Line label="预估劳务个税" value={`-${formatYuan(tax)}`} />
                <Line label="预估税后到手" value={formatYuan(after)} />
              </>
            )}
            {deduction > 0 && (
              <>
                <Line label="扣除" value={`-${formatYuan(deduction)}`} />
                <Line label="净额" value={formatYuan(sum((x) => x.m.net_fen))} />
              </>
            )}
            {estimate.company_fen !== null && <Line label="公账" value={formatYuan(estimate.company_fen)} />}
          </Section>
        </div>
      </CollapsePanel>
    </section>
  )
}

/** 只看自己的人：本期应得和各组件的分项（样式同上面的卡）。 */
export function OwnProfitCard({ title, member, href, defaultOpen = false }: { title: string; member: EstimateMember; href?: string; defaultOpen?: boolean }) {
  const [open, setOpen] = useState(defaultOpen)
  const id = useId()
  return (
    <section aria-label={title} className={card}>
      <CardHead
        title={title}
        tags={<Badge>手机版</Badge>}
        amount={formatFen(member.estimated_fen)}
        open={open}
        controls={id}
        onToggle={() => setOpen((v) => !v)}
        href={href}
        hrefLabel={`${title} · 收益详情`}
      />
      {open && member.items.length > 0 && (
        <div id={id} className="px-3 pb-3">
          <Section>
            {member.items.map((it) => (
              <Line
                key={`${it.component_id}-${it.platform}`}
                label={`${it.name || it.item_id} · ${it.account_label}`}
                value={formatYuan(it.estimated_fen)}
                sub={formatSharePercent(it.ratio_bps)}
              />
            ))}
          </Section>
        </div>
      )}
    </section>
  )
}

function CardsSkeleton() {
  return (
    <div aria-busy="true" className="grid gap-3 p-(--panel-x) [grid-template-columns:repeat(auto-fill,minmax(min(18rem,100%),1fr))]">
      <span className="sr-only">正在加载收益预估</span>
      {[0, 1].map((i) => (
        <Skeleton key={i} className="h-16 rounded-lg" />
      ))}
    </div>
  )
}

const grid = 'grid items-start gap-3 p-(--panel-x) [grid-template-columns:repeat(auto-fill,minmax(min(18rem,100%),1fr))]'

/**
 * 一期的收益速算（总览的「本月 / 上月 / 下月」、结算期详情里的那一期）：标题带「预估」徽标，旁边是起止和算到哪天；
 * 能看全部的人每个账号一张卡、多账号时另有合计；只看自己的人一张「应得」卡，没有应得时整块不显示。
 */
export function ProfitMonthPanel({ month, periodId, className }: { month: ProfitMonth; periodId?: number; className?: string }) {
  const can = useAccess()
  const all = can('incomeAll')
  const today = dayOf(liveNowSeconds())
  const query = useQuery(estimateQuery(month.label))
  const estimate = query.data
  if (!all) {
    const own = estimate ? ownEstimate(estimate) : null
    if (!estimate || !own) return null
    const title = ownTitle(month)
    return (
      <Panel className={className}>
        <PanelHeader title={<EstimateTitle>{title}</EstimateTitle>} description={`${estimate.period} · ${estimateRangeText(estimate, today)}`} />
        <div className={grid}>
          <OwnProfitCard title={`${estimate.period} 应得`} member={own} href={incomeHref(month.label)} defaultOpen />
        </div>
      </Panel>
    )
  }
  const pairs = estimate ? accountPairs(estimate.accounts) : []
  return (
    <Panel className={className}>
      <PanelHeader
        title={<EstimateTitle>{month.title}</EstimateTitle>}
        description={estimate ? `${estimate.period} · ${estimateRangeText(estimate, today)}` : month.label}
        actions={estimate && <FlowGapsBadge accounts={estimate.accounts} periodId={periodId} />}
      />
      {query.isError && !estimate ? (
        <BlockError what="收益预估" error={query.error} onRetry={() => void query.refetch()} retrying={query.isFetching} />
      ) : !estimate ? (
        <CardsSkeleton />
      ) : pairs.length === 0 ? (
        <StateLine>无流水</StateLine>
      ) : (
        <div className={grid}>
          {pairs.map((p) => (
            <ProfitCard key={p.account_id} pair={p} label={estimate.period} deductions={estimate.deductions} />
          ))}
          {pairs.filter((p) => p.pe?.model).length > 1 && <TotalCard estimate={estimate} />}
        </div>
      )}
    </Panel>
  )
}
