import { Link, useLocation } from 'react-router'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { useAccess } from '@/app/access'
import { IconChevronLeft, IconChevronRight } from '@/components/app/icons'
import { PageHeader } from '@/components/app/page'
import { StatusTag } from '@/components/app/status-tag'
import { Stepper } from '@/components/app/stepper'
import { UrlTabsList } from '@/components/app/url-tabs'
import { Button, ButtonLink } from '@/components/ui/button'
import { periodName, periodStatusTag } from '@/lib/period'
import type { Day } from '@/types/common'
import type { PeriodDetail, PeriodSummary } from '@/types/periods'

import { CalculateButton } from './calculate-dialog'
import { downloadText } from './download'
import { buildPeriodCsv, csvFileName } from './period-csv'
import { periodSpanText, periodSteps } from './period-model'
import { PeriodSyncNotice, SyncPeriodButton } from './period-sync-notice'
import type { PeriodSync } from './use-period-sync'

/** 上一期 / 下一期（稿 B 标题两边的 ‹ ›）。没有时是禁用的按钮，位置不变。切换时保留当前的标签。 */
function AdjacentLink({ direction, period }: { direction: 'prev' | 'next'; period: PeriodSummary | undefined }) {
  const { search } = useLocation()
  const Icon = direction === 'prev' ? IconChevronLeft : IconChevronRight
  const word = direction === 'prev' ? '上一期' : '下一期'
  if (!period) {
    return (
      <Button size="icon" disabled aria-label={`${word}（没有了）`}>
        <Icon />
      </Button>
    )
  }
  return (
    <ButtonLink
      size="icon"
      aria-label={`${word}：${periodName(period)} 结算期`}
      render={<Link to={{ pathname: `/periods/${period.id}`, search }} />}
    >
      <Icon />
    </ButtonLink>
  )
}

/**
 * 导出：用已经取到的详情（真接口的数据）在浏览器里生成 CSV（Excel、WPS 能直接打开）。
 * 只有 .own 的人导出的就是接口给他的那部分：自己能看的组件、自己的应得，没有各账号到账和公账。
 */
function ExportButton({ detail, statusLabel }: { detail: PeriodDetail; statusLabel: string }) {
  const can = useAccess()
  const exportCsv = () => {
    const fileName = csvFileName(detail)
    downloadText(fileName, buildPeriodCsv(detail, { statusLabel, exportedAt: liveNowSeconds(), own: !can('incomeAll') }))
    toast.success(`已导出 ${fileName}`)
  }
  return <Button onClick={exportCsv}>导出 CSV</Button>
}

type PeriodHeaderProps = {
  detail: PeriodDetail
  /** 全部结算期，新的在前：找上一期、下一期。 */
  periods: readonly PeriodSummary[]
  today: Day
  sync: PeriodSync
  /** 打开「计算分成」对话框（没有 income.manage 时为 null）。 */
  onCalculate: (() => void) | null
}

/** 稿 B 的页头：‹ 名称 ›、状态、起止时间、导出 / 重新拉取这一期 / 计算分成、四步进度、拉取的进度、标签条。 */
export function PeriodHeader({ detail, periods, today, sync, onCalculate }: PeriodHeaderProps) {
  const can = useAccess()
  const { period } = detail
  const index = periods.findIndex((p) => p.id === period.id)
  const older = index >= 0 ? periods[index + 1] : undefined
  const newer = index > 0 ? periods[index - 1] : undefined
  const tag = periodStatusTag({ ...period, status: detail.status, progress: detail.progress }, today)
  const steps = periodSteps({
    period,
    progress: detail.progress,
    sync: detail.sync,
    today,
    shares: detail.member_shares,
    own: !can('incomeAll'),
  })

  return (
    <PageHeader
      before={<AdjacentLink direction="prev" period={older} />}
      title={<span className="tabular-nums">{periodName(period)} 结算期</span>}
      after={
        <>
          <AdjacentLink direction="next" period={newer} />
          <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
          <span className="text-sm text-ink2 tabular-nums">{periodSpanText(period)}</span>
        </>
      }
      actions={
        <>
          <ExportButton detail={detail} statusLabel={tag.label} />
          {sync.allowed && <SyncPeriodButton sync={sync} />}
          {onCalculate && (today > period.end_day || detail.progress.entered > 0) && (
            <CalculateButton detail={detail} onOpen={onCalculate} />
          )}
        </>
      }
      tabs={<UrlTabsList aria-label="结算期内容" />}
    >
      <Stepper label="结算进度" steps={steps} />
      {sync.allowed && <PeriodSyncNotice sync={sync} />}
    </PageHeader>
  )
}
