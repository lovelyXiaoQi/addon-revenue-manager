import { matchesQuery } from '../../components/app/search.ts'
import type { MaterialSummary, Participation } from '../../types/promotions.ts'
import { materialPeriod, MODE_NAMES } from './material-model.ts'
import type { ItemRow } from './promotions-model.ts'

export type ComponentRow = {
  key: string
  item_id: string
  name: string
  /** 网易给的候选（资格、限制原因、已申请的开放周）；网易没列出、或没有查看权限时没有。 */
  item?: ItemRow
  /** 本地素材；不能维护这一件时没有。 */
  material?: MaterialSummary
}

export type ComponentFilter = 'all' | 'eligible' | 'blocked' | 'missing' | 'off'

// 「组件与素材」合成一张表：网易的候选组件和本地素材按完整作品 ID 对上（不按名字）。先按网易给的先后，网易没列出的本地组件排在后面。
export function componentRows(items: readonly ItemRow[] | undefined, library: readonly MaterialSummary[] | undefined): ComponentRow[] {
  const byItem = new Map((library ?? []).filter((m) => m.item_id).map((m) => [m.item_id, m]))
  const rows = (items ?? []).map((item): ComponentRow => ({ key: item.item_id, item_id: item.item_id, name: item.item_name, item, material: byItem.get(item.item_id) }))
  const listed = new Set(rows.map((r) => r.item_id))
  for (const m of library ?? []) {
    if (m.item_id && listed.has(m.item_id)) continue
    rows.push({ key: m.item_id || 'component:' + m.component_id, item_id: m.item_id, name: m.name, material: m })
  }
  return rows
}

// 可申请、受限看网易的资格；待补、不参与看本地素材。两组各自分开，一件可以既可申请又待补。
export function componentMatches(row: ComponentRow, filter: ComponentFilter) {
  switch (filter) {
    case 'all': return true
    case 'eligible': return !!row.item && !row.item.reject_reason
    case 'blocked': return !!row.item?.reject_reason
    case 'missing': return !!row.material && row.material.mode !== 'off' && row.material.missing.length > 0
    case 'off': return !!row.material && row.material.mode === 'off'
  }
}

export function filterComponents(rows: readonly ComponentRow[], filter: ComponentFilter, q: string) {
  return rows.filter((r) => componentMatches(r, filter) && matchesQuery(q, r.name, r.item_id, r.item?.reject_reason, r.item?.appliedWeeks,
    r.material && MODE_NAMES[r.material.mode], r.material && materialPeriod(r.material), ...(r.material?.weeks ?? []), ...(r.material?.missing ?? [])))
}

export type ComponentSortKey = 'name' | 'eligible' | 'mode' | 'status' | 'period' | 'time'
const MODE_ORDER: Record<Participation, number> = { priority: 0, rotate: 1, off: 2 }

// 排序取值：读不到的（网易没列出、没有素材）排最后。图文按缺几项排，备齐的在前。
export function componentSortValue(row: ComponentRow, key: ComponentSortKey): number | string | null {
  const m = row.material
  switch (key) {
    case 'name': return row.name
    case 'eligible': return row.item ? (row.item.reject_reason ? 1 : 0) : null
    case 'mode': return m ? MODE_ORDER[m.mode] : null
    case 'status': return m?.version ? m.missing.length : null
    case 'period': return m?.version && m.mode !== 'off' ? materialPeriod(m) : null
    case 'time': return m?.updated_at || null
  }
}
