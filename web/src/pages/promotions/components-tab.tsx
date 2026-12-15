import { ImageIcon } from 'lucide-react'
import { useState } from 'react'

import { liveNowSeconds } from '@/api/clock'
import { bannerUrl } from '@/api/endpoints/promotions'
import { StateLine } from '@/components/app/empty-state'
import { Panel, PanelHeader } from '@/components/app/panel'
import { SearchBox } from '@/components/app/search-box'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { Toolbar } from '@/components/app/toolbar'
import { useTableSort } from '@/components/app/use-table-sort'
import { Button } from '@/components/ui/button'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { useMediaQuery } from '@/pages/components/use-media-query'
import type { MaterialSummary } from '@/types/promotions'

import { componentMatches, componentSortValue, filterComponents, type ComponentFilter, type ComponentRow, type ComponentSortKey } from './component-model'
import { materialPeriod, MODE_NAMES } from './material-model'
import { Pager, SIZE, WorkName } from './promotion-shared'
import { itemStatus } from './promotions-model'

type Props = {
  id: number
  rows: ComponentRow[]
  /** 读到了网易的候选组件（有推广位查看权限）。 */
  eligibility: boolean
  /** 读到了本地素材（能维护素材）。 */
  materials: boolean
  edit?: (component: number) => void
}

const FILTERS: { value: ComponentFilter; label: string; needs: 'eligibility' | 'materials' | null }[] = [
  { value: 'all', label: '全部', needs: null },
  { value: 'eligible', label: '可申请', needs: 'eligibility' },
  { value: 'blocked', label: '受限', needs: 'eligibility' },
  { value: 'missing', label: '待补', needs: 'materials' },
  { value: 'off', label: '不参与', needs: 'materials' },
]

const LABELS: Record<ComponentSortKey, string> = { name: '组件', eligible: '网易资格', mode: '参与方式', status: '图文', period: '参加的周', time: '更新于' }

function Art({ id, m }: { id: number; m: MaterialSummary }) {
  const cls = 'aspect-[940/450] w-20 shrink-0 rounded border border-line bg-side'
  return m.has_image
    ? <img src={bannerUrl(id, m.component_id, m.version, m.image_sha256 ?? '')} loading="lazy" className={cls} alt="" />
    : <div className={cls + ' grid place-items-center text-ink3'}><ImageIcon className="size-4" aria-hidden /></div>
}

function Copy({ m }: { m: MaterialSummary }) {
  if (!m.version) return <StatusTag tone="neutral">未配置</StatusTag>
  return m.missing.length
    ? <span className="text-sm whitespace-normal text-warn">{m.missing.join(' · ')}</span>
    : <StatusTag tone="ok">已备齐</StatusTag>
}

function Period({ m }: { m: MaterialSummary }) {
  if (!m.version || m.mode === 'off') return <span className="text-ink3">—</span>
  return (
    <span className="flex flex-col gap-0.5">
      <span>{materialPeriod(m)}</span>
      {m.week_scope === 'selected' && <span className="text-xs text-ink3 tabular-nums" title={m.weeks.join('、')}>
        {m.weeks.slice(0, 2).join('、')}{m.weeks.length > 2 ? ' 等' : ''}
      </span>}
    </span>
  )
}

function Eligibility({ row }: { row: ComponentRow }) {
  if (!row.item) return <span className="text-ink3">未列出</span>
  const tag = itemStatus(row.item)
  return (
    <span className="flex flex-col items-start gap-0.5">
      <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
      {row.item.reject_reason && <span className="text-sm whitespace-normal break-words text-ink2">{row.item.reject_reason}</span>}
    </span>
  )
}

// 「组件与素材」：网易资格和本地素材合成一张表。筛选按钮上带件数（原来步骤条上的「8 / 10 件可申请」「全部备齐」）。
export function ComponentsTab({ id, rows, eligibility, materials, edit }: Props) {
  const narrow = useMediaQuery('(width < 48rem)')
  const [filter, setFilter] = useState<ComponentFilter>('all')
  const [q, setQ] = useState('')
  const [index, setIndex] = useState(0)
  const filters = FILTERS.filter((f) => f.needs === null || (f.needs === 'eligibility' ? eligibility : materials))
  const columns = (Object.keys(LABELS) as ComponentSortKey[]).filter((k) => k === 'name' || (k === 'eligible' ? eligibility : materials))
  const sort = useTableSort<ComponentSortKey>('items_sort', Object.fromEntries(columns.map((k) => [k, k === 'time' ? 'desc' : 'asc'])))
  const list = sort.apply(filterComponents(rows, filter, q), componentSortValue)
  const page = Math.min(index, Math.max(0, Math.ceil(list.length / SIZE) - 1))
  const visible = list.slice(page * SIZE, (page + 1) * SIZE)
  const now = liveNowSeconds()
  const button = ({ material: m, name }: ComponentRow) => m && edit && (
    <Button size="sm" aria-label={'编辑素材 · ' + name} onClick={() => edit(m.component_id)}>{m.version ? '编辑' : '准备素材'}</Button>
  )
  const labels = Object.fromEntries(columns.map((k) => [k, LABELS[k]])) as Partial<Record<ComponentSortKey, string>>
  return (
    <Panel>
      <PanelHeader title="组件与素材" description={'手机版 · 资源中心 · ' + list.length + ' 件'} />
      <Toolbar label="筛选组件">
        <ToggleGroup<ComponentFilter> size="sm" aria-label="组件状态" value={filter} onValueChange={(v) => { setFilter(v); setIndex(0) }}>
          {filters.map((f) => <ToggleGroupItem key={f.value} value={f.value}>{f.label} {rows.filter((r) => componentMatches(r, f.value)).length}</ToggleGroupItem>)}
        </ToggleGroup>
        <SearchBox label="搜索组件" placeholder="组件名、作品 ID、限制原因或缺项" value={q} onChange={(v) => { setQ(v); setIndex(0) }} />
      </Toolbar>
      {!list.length ? <StateLine>{rows.length ? '无匹配的组件' : '暂无手机版组件'}</StateLine> : (
        <>
          <SortBar by={sort} labels={labels} mode={narrow ? 'always' : 'overflow'} />
          {narrow ? (
            <ul className="divide-y divide-line">
              {visible.map((r) => {
                const m = r.material
                return (
                  <li key={r.key} className="flex flex-col gap-1.5 px-(--panel-x) py-2 text-sm">
                    <div className="flex items-start gap-3">
                      {m && <Art id={id} m={m} />}
                      <WorkName row={{ item_name: r.name, item_id: r.item_id, appliedWeeks: r.item?.appliedWeeks }} />
                      {r.item && <span className="ml-auto shrink-0"><StatusTag tone={itemStatus(r.item).tone}>{itemStatus(r.item).label}</StatusTag></span>}
                    </div>
                    {r.item?.reject_reason && <div className="break-all text-ink2">{r.item.reject_reason}</div>}
                    {m && <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-ink2 tabular-nums">
                      <span>{MODE_NAMES[m.mode]}</span><Copy m={m} />
                      {m.version > 0 && m.mode !== 'off' && <span className="text-xs text-ink3">{materialPeriod(m)} · v{m.version}</span>}
                      <span className="ml-auto">{button(r)}</span>
                    </div>}
                  </li>
                )
              })}
            </ul>
          ) : (
            <Table density="compact" stickyHeader>
              <TableCaption>手机版资源中心组件：网易资格与推广素材</TableCaption>
              <TableHeader><TableRow>
                {columns.map((key) => <SortHead key={key} by={sort} col={key}>{LABELS[key]}</SortHead>)}
                {edit && materials && <TableHead className="text-right">操作</TableHead>}
              </TableRow></TableHeader>
              <TableBody>
                {visible.map((r) => {
                  const m = r.material
                  return (
                    <TableRow key={r.key} detail>
                      <TableRowHeader>
                        <div className="flex items-center gap-3 py-1">
                          {materials && (m ? <Art id={id} m={m} /> : <span className="w-20 shrink-0" />)}
                          <WorkName row={{ item_name: r.name, item_id: r.item_id, appliedWeeks: r.item?.appliedWeeks }} />
                        </div>
                      </TableRowHeader>
                      {eligibility && <TableCell className="min-w-24 max-w-64"><Eligibility row={r} /></TableCell>}
                      {materials && <>
                        <TableCell>{m ? MODE_NAMES[m.mode] : <span className="text-ink3">—</span>}</TableCell>
                        <TableCell className="max-w-56">{m ? <Copy m={m} /> : <span className="text-ink3">—</span>}</TableCell>
                        <TableCell className="max-w-52 whitespace-normal text-ink2 tabular-nums">{m ? <Period m={m} /> : <span className="text-ink3">—</span>}</TableCell>
                        <TableCell>{m?.version ? <><Stamp at={m.updated_at} now={now} /><span className="ml-2 text-xs text-ink3">v{m.version}</span></> : '—'}</TableCell>
                      </>}
                      {edit && materials && <TableCell className="text-right">{button(r)}</TableCell>}
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          )}
          <Pager count={list.length} page={page} setPage={setIndex} />
        </>
      )}
    </Panel>
  )
}
