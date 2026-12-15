import { useState } from 'react'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { copyText } from '@/components/app/clipboard'
import { StateLine } from '@/components/app/empty-state'
import { Panel, PanelHeader } from '@/components/app/panel'
import { SearchBox } from '@/components/app/search-box'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { Toolbar } from '@/components/app/toolbar'
import { useTableSort } from '@/components/app/use-table-sort'
import { Button } from '@/components/ui/button'
import { Table, TableBody, TableCaption, TableCell, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { useMediaQuery } from '@/pages/components/use-media-query'
import type { PromotionApplication, PromotionSnapshot } from '@/types/promotions'

import { Pager, SIZE, WorkName } from './promotion-shared'
import { applicationStatus, daySpan, displayPeriod, filterApplications, positionLabel } from './promotions-model'
import { WeekCardButton } from './week-cards'
import type { WeekCard } from './week-model'

// 「申请记录」：开放展示周的卡片（点一张只看那一周），下面是两端的申请记录。
export function RecordsTab({ snapshot, cards }: { snapshot: PromotionSnapshot; cards: WeekCard[] }) {
  const [selected, setSelected] = useState<number | null>(null)
  const week = cards.find((c) => c.start === selected)
  return (
    <>
      <Panel>
        <PanelHeader title="按展示周筛选记录" description="手机版 · 资源中心 · 北京时间" actions={
          <div className="flex flex-wrap items-center gap-2">
            {snapshot.agreement_required && <StatusTag tone="warn">待确认推广协议</StatusTag>}
            {!snapshot.resource_position && <StatusTag tone="bad">未找到资源中心申请位</StatusTag>}
            <span className="text-sm text-ink3">每周跨端合计 {snapshot.weekly_limit} 次</span>
          </div>
        } />
        {cards.length === 0 ? <StateLine>暂无开放的展示周</StateLine> : (
          <div className="grid gap-2 p-(--panel-x) sm:grid-cols-3">
            {cards.map((card) => (
              <WeekCardButton key={card.start} card={card} active={week === card} submit={false}
                onClick={() => setSelected(week === card ? null : card.start)} />
            ))}
          </div>
        )}
      </Panel>
      <Records key={week?.start ?? 'all'} rows={snapshot.applications} start={week?.start ?? null} clear={() => setSelected(null)} />
    </>
  )
}

// 网易要求更正的记录首版不在平台里改：行内只给「复制申请号」，拿去官网处理。
function CopyId({ id }: { id: string }) {
  return (
    <Button size="xs" variant="link" aria-label={'复制申请号 ' + id} onClick={(e) => {
      const anchor = e.currentTarget
      void copyText(id, anchor).then((ok) => { if (ok) toast.success('已复制申请号', { description: id }) })
    }}>复制申请号</Button>
  )
}

function CompactList({ rows }: { rows: PromotionApplication[] }) {
  const now = liveNowSeconds()
  return (
    <ul className="divide-y divide-line">
      {rows.map((r) => {
        const tag = applicationStatus(r, now)
        return (
          <li key={r.application_id} className="px-(--panel-x) py-2 text-sm text-ink2">
            <div className="flex items-center justify-between gap-2">
              <WorkName row={r} />
              <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
            </div>
            <div className="flex flex-wrap gap-x-3 break-all">
              <span>{r.platform === 'pe' ? '手机版' : '电脑版'} · {positionLabel(r)}</span>
              <span className="tabular-nums">{displayPeriod(r)}</span>
            </div>
            <div className="flex items-center justify-between gap-2 text-xs text-ink3">
              <span>申请于 <Stamp at={r.apply_time} now={now} /></span>
              {r.status === 'to_modify' && <CopyId id={r.application_id} />}
            </div>
          </li>
        )
      })}
    </ul>
  )
}

const RECORD_LABELS = { name: '作品', platform: '平台', position: '推广位置', start: '展示时间', applied: '申请时间', status: '状态' }

function Records({ rows, start, clear }: { rows: PromotionApplication[]; start: number | null; clear: () => void }) {
  const narrow = useMediaQuery('(width < 40rem)')
  const [q, setQ] = useState('')
  const [platform, setPlatform] = useState('all')
  const [status, setStatus] = useState('all')
  const [index, setIndex] = useState(0)
  const now = liveNowSeconds()
  const sort = useTableSort('records_sort', {
    name: 'asc', platform: 'asc', position: 'asc', start: 'desc', applied: 'desc', status: 'asc',
  }, { key: 'applied', dir: 'desc' })
  const corrections = filterApplications(rows, start, 'all', '', now, 'to_modify').length
  const filtered = filterApplications(rows, start, platform, q, now, status)
  const list = sort.apply(filtered, (r, key) => ({
    name: r.item_name, platform: r.platform, position: positionLabel(r), start: r.start_time,
    applied: r.apply_time, status: applicationStatus(r, now).label,
  })[key])
  const page = Math.min(index, Math.max(0, Math.ceil(list.length / SIZE) - 1))
  const visible = list.slice(page * SIZE, (page + 1) * SIZE)
  return (
    <Panel>
      <PanelHeader title={start === null ? '全部申请' : daySpan(start) + ' 的申请'} description={list.length + ' / ' + rows.length + ' 条'} actions={
        start !== null && <Button size="sm" onClick={clear}>查看全部 {rows.length} 条</Button>
      } />
      <Toolbar label="筛选申请记录">
        <ToggleGroup size="sm" aria-label="申请平台" value={platform} onValueChange={(v) => { setPlatform(v); setIndex(0) }}>
          <ToggleGroupItem value="all">全部</ToggleGroupItem>
          <ToggleGroupItem value="pe">手机版</ToggleGroupItem>
          <ToggleGroupItem value="pc">电脑版</ToggleGroupItem>
        </ToggleGroup>
        {(corrections > 0 || status !== 'all') && <ToggleGroup size="sm" aria-label="申请状态" value={status} onValueChange={(v) => { setStatus(v); setIndex(0) }}>
          <ToggleGroupItem value="all">全部状态</ToggleGroupItem>
          <ToggleGroupItem value="to_modify">待更正 {corrections}</ToggleGroupItem>
        </ToggleGroup>}
        <SearchBox label="搜索申请记录" placeholder="作品名、编号、位置或状态" value={q} onChange={(s) => { setQ(s); setIndex(0) }} />
      </Toolbar>
      {list.length === 0 ? <StateLine>{q || platform !== 'all' || status !== 'all' ? '无匹配的申请记录' : start === null ? '暂无申请记录' : '该展示周暂无申请'}</StateLine> : (
        <>
          <SortBar by={sort} labels={RECORD_LABELS} mode={narrow ? 'always' : 'overflow'} />
          {narrow ? <CompactList rows={visible} /> : <Table density="compact" stickyHeader stickyFirst>
            <TableCaption>手机版和电脑版推广位申请记录</TableCaption>
            <TableHeader>
              <TableRow>
                {(Object.keys(RECORD_LABELS) as (keyof typeof RECORD_LABELS)[]).map((key) => (
                  <SortHead key={key} by={sort} col={key}>{RECORD_LABELS[key]}</SortHead>
                ))}
              </TableRow>
            </TableHeader>
            <TableBody>
              {visible.map((r) => {
                const tag = applicationStatus(r, now)
                return (
                  <TableRow key={r.application_id} detail>
                    <TableRowHeader><WorkName row={r} /></TableRowHeader>
                    <TableCell>{r.platform === 'pe' ? '手机版' : '电脑版'}</TableCell>
                    <TableCell>{positionLabel(r)}</TableCell>
                    <TableCell className="tabular-nums">{displayPeriod(r)}</TableCell>
                    <TableCell><Stamp at={r.apply_time} now={now} /></TableCell>
                    <TableCell>
                      <span className="flex flex-wrap items-center gap-x-2"><StatusTag tone={tag.tone}>{tag.label}</StatusTag>
                        {r.status === 'to_modify' && <CopyId id={r.application_id} />}</span>
                    </TableCell>
                  </TableRow>
                )
              })}
            </TableBody>
          </Table>}
          <Pager count={list.length} page={page} setPage={setIndex} />
        </>
      )}
    </Panel>
  )
}
