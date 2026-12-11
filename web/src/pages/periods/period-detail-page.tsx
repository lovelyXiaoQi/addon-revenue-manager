import { useQueryClient, useSuspenseQueries } from '@tanstack/react-query'
import { Component, Suspense, useEffect, useState } from 'react'
import type { ReactNode } from 'react'
import { useParams } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { isApiError } from '@/api/http'
import { periodQuery, periodsQuery } from '@/api/queries/periods'
import { useAccess } from '@/app/access'
import { useDocumentTitle } from '@/app/shell/document-title'
import { PageContent } from '@/components/app/page'
import { UrlTabs, type UrlTabItem } from '@/components/app/url-tabs'
import { TabsContent } from '@/components/ui/tabs'
import { dayOf } from '@/lib/bjtime'
import { periodName } from '@/lib/period'
import type { PeriodDetail } from '@/types/periods'

import { NotFoundPage } from '../status/not-found-page'

import { AccountsPanel } from './accounts-panel'
import { CalculateDialog } from './calculate-dialog'
import { DailyTab } from './daily-tab'
import { showsDeductionColumns } from './deduction-model'
import { DeductionsPanel } from './deductions-panel'
import { showsEstimate } from './estimate-model'
import { EstimateMembersPanel } from './estimate-panels'
import { EventsPanel } from './events-panel'
import { FlowCheckPanel } from './flow-check-panel'
import { MemberSharesPanel, MemberSharesTab } from './member-shares'
import { NotesPanel } from './notes-panel'
import { PayoutTab } from './payout-tab'
import { PeriodHeader } from './period-header'
import { PeriodDetailSkeleton } from './period-skeletons'
import { OldPeriodConfirmDialog } from './period-sync-notice'
import { ProfitMonthPanel } from './profit-cards'
import { RecordsPanel } from './records-panel'
import { usePeriodSync, type PeriodSync } from './use-period-sync'

/** 稿 B 的标签页，选中的存在地址栏 ?tab=。 */
const TABS: readonly UrlTabItem[] = [
  { value: 'overview', label: '概览' },
  { value: 'components', label: '组件明细' },
  { value: 'members', label: '成员分成' },
  { value: 'daily', label: '每日趋势' },
  { value: 'payout', label: '打款' },
]

/**
 * 概览（稿 B 的内容区）：还没结清的期最上面是按账号的收益预估（整行），右栏最上面是每人预估应得；下面左边流水检查、
 * 扣除项、各账号到账、组件明细，右边成员分成、本期记录、备注。只看自己的人没有按账号的预估、流水检查、到账和本期记录（接口不给）。
 * 有扣除列（税费、共有成本）或组件成本列时到账表和组件明细放不进左栏：左边那几块占满整行，右栏的卡片下移、并排。
 */
function OverviewTab({ detail, sync, onCalculate }: { detail: PeriodDetail; sync: PeriodSync; onCalculate: (() => void) | null }) {
  const can = useAccess()
  const all = can('incomeAll')
  const estimate = showsEstimate({ start_day: detail.period.start_day, status: detail.status }, dayOf(liveNowSeconds()))
  const wide = all && (showsDeductionColumns(detail.deductions?.items, detail.accounts) || detail.records.some((r) => (r.component_cost_fen ?? 0) > 0))
  const main = (
    <>
      {all && <FlowCheckPanel detail={detail} sync={sync} onRecalculate={onCalculate} />}
      {detail.deductions && <DeductionsPanel detail={detail} onCalculate={onCalculate} />}
      {all && <AccountsPanel detail={detail} onCalculate={onCalculate} />}
      <RecordsPanel detail={detail} />
    </>
  )
  const side = (
    <>
      {estimate && <EstimateMembersPanel detail={detail} />}
      <MemberSharesPanel detail={detail} />
      {all && <EventsPanel periodId={detail.period.id} accounts={detail.accounts} />}
      <NotesPanel period={detail.period} />
    </>
  )
  return (
    <div className="flex flex-col gap-5">
      {estimate && all && <ProfitMonthPanel month={{ key: 'current', label: periodName(detail.period), title: '收益速算' }} periodId={detail.period.id} />}
      {wide ? (
        <>
          {main}
          <div className="grid items-start gap-5 [grid-template-columns:repeat(auto-fill,minmax(min(20rem,100%),1fr))]">{side}</div>
        </>
      ) : (
        <div className="flex flex-wrap items-start gap-5">
          <div className="flex min-w-0 flex-[3_1_640px] flex-col gap-5">{main}</div>
          <div className="flex min-w-0 flex-[1_1_300px] flex-col gap-5">{side}</div>
        </div>
      )}
    </div>
  )
}

function PeriodDetailView({ id }: { id: number }) {
  const can = useAccess()
  const client = useQueryClient()
  const [{ data: periods }, { data: detail }] = useSuspenseQueries({ queries: [periodsQuery(), periodQuery(id)] })
  useDocumentTitle(`${periodName(detail.period)} 结算期`)
  const today = dayOf(liveNowSeconds())
  const sync = usePeriodSync(detail.period, today)
  const [calculating, setCalculating] = useState(false)
  const onCalculate = can('manageIncome') ? () => setCalculating(true) : null

  // 先把前后两期取好：点 ‹ › 时直接显示
  const index = periods.findIndex((p) => p.id === id)
  const neighbours = [periods[index - 1]?.id, periods[index + 1]?.id].filter((n): n is number => n !== undefined)
  const neighbourKey = neighbours.join(',')
  useEffect(() => {
    for (const n of neighbourKey.split(',').filter(Boolean)) void client.prefetchQuery(periodQuery(Number(n)))
  }, [client, neighbourKey])

  return (
    <UrlTabs items={TABS}>
      <PeriodHeader detail={detail} periods={periods} today={today} sync={sync} onCalculate={onCalculate} />
      <PageContent>
        <TabsContent value="overview">
          <OverviewTab detail={detail} sync={sync} onCalculate={onCalculate} />
        </TabsContent>
        <TabsContent value="components">
          <RecordsPanel detail={detail} full />
        </TabsContent>
        <TabsContent value="members">
          <MemberSharesTab detail={detail} />
        </TabsContent>
        <TabsContent value="daily">
          <DailyTab detail={detail} />
        </TabsContent>
        <TabsContent value="payout">
          <PayoutTab detail={detail} />
        </TabsContent>
      </PageContent>
      {onCalculate && <CalculateDialog detail={detail} sync={sync} open={calculating} onOpenChange={setCalculating} />}
      {sync.allowed && <OldPeriodConfirmDialog period={detail.period} sync={sync} />}
    </UrlTabs>
  )
}

/**
 * 找不到这一期：地址里的编号不对，或者接口回了 404（只看自己的人打开与自己无关的结算期也是 404，
 * 所以不分「不存在」和「无关」，免得透露别人的结算期）。给出回到列表的路。
 */
function PeriodNotFound() {
  return <NotFoundPage title="未找到结算期" back={{ to: '/periods', label: '返回结算期列表' }} />
}

type BoundaryState = { error: unknown }

/**
 * 只接住「结算期不存在」（404），显示上面那一页；别的错误照旧抛给路由的错误边界（403、重试都在那里）。
 */
class NotFoundBoundary extends Component<{ children: ReactNode }, BoundaryState> {
  override state: BoundaryState = { error: null }

  static getDerivedStateFromError(error: unknown): BoundaryState {
    return { error }
  }

  override render() {
    const { error } = this.state
    if (error === null) return this.props.children
    if (isApiError(error) && error.status === 404) return <PeriodNotFound />
    throw error
  }
}

/**
 * 结算期详情（稿 B）。换期时按 id 重新挂载：上一期里正在编辑的输入不会带到下一期。
 */
export function PeriodDetailPage() {
  const { periodId } = useParams()
  const id = Number(periodId)
  if (!Number.isSafeInteger(id) || id <= 0) return <PeriodNotFound />
  return (
    <NotFoundBoundary key={id}>
      <Suspense fallback={<PeriodDetailSkeleton />}>
        <PeriodDetailView id={id} />
      </Suspense>
    </NotFoundBoundary>
  )
}
