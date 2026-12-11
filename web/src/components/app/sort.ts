/*
 * 表格的排序（纯函数，node --test 直接加载）。表头用 components/ui/table 的 TableSortHead：
 *
 *   const [sort, setSort] = useState<SortState<'last' | 'created'>>({ key: 'last', dir: 'desc' })
 *   const rows = sortRows(list, sort, (row, key) => (key === 'last' ? row.last_seen_at : row.created_at))
 *   <TableSortHead sorted={sortedAs(sort, 'last')} onSort={() => setSort(nextSort(sort, 'last'))}>最近活动</TableSortHead>
 *
 * 规则（全站界面规范第 2 节）：点当前排序的列换方向；点别的列按这一列排，方向用这一列的默认值
 * （名称第一次点升序，数额和时间第一次点降序：nextSort 的 firstDir）。值相等的按稳定的编号（tieBreak，升序）排，
 * 没给编号时保持原来的先后；空值（null、undefined、NaN）不论升降都排在最后。
 */

export type SortDir = 'asc' | 'desc'

export type SortState<K extends string = string> = { key: K; dir: SortDir }

export type SortValue = number | string | null | undefined

/** 点了某一列之后的排序。firstDir：这一列第一次点时的方向。 */
export function nextSort<K extends string>(current: SortState<K> | null, key: K, firstDir: SortDir = 'desc'): SortState<K> {
  if (current && current.key === key) return { key, dir: current.dir === 'asc' ? 'desc' : 'asc' }
  return { key, dir: firstDir }
}

/** 这一列现在的排序方向；不是按它排时为 false（给 TableSortHead 的 sorted）。 */
export function sortedAs<K extends string>(current: SortState<K> | null, key: K): SortDir | false {
  return current && current.key === key ? current.dir : false
}

/** th 的 aria-sort。 */
export function ariaSort(dir: SortDir | false): 'ascending' | 'descending' | 'none' {
  return dir === 'asc' ? 'ascending' : dir === 'desc' ? 'descending' : 'none'
}

const collator = new Intl.Collator('zh-Hans-CN', { numeric: true, sensitivity: 'base' })

function isEmpty(v: SortValue): v is null | undefined {
  return v === null || v === undefined || (typeof v === 'number' && Number.isNaN(v))
}

/** 两个值的先后（升序）：数字按大小，文字按中文排序规则（数字部分按数值），数字排在文字前面；空值在最后。 */
export function compareValues(a: SortValue, b: SortValue): number {
  const ea = isEmpty(a)
  const eb = isEmpty(b)
  if (ea || eb) return ea === eb ? 0 : ea ? 1 : -1
  if (typeof a === 'number' && typeof b === 'number') return a === b ? 0 : a < b ? -1 : 1
  if (typeof a === 'number') return -1
  if (typeof b === 'number') return 1
  return collator.compare(a, b)
}

/**
 * 按 sort 排好的新数组（不改原数组）。value 取出每一行在某一列上用来比较的值；tieBreak 取出稳定的编号（记录 ID），
 * 值相等时按它升序。
 */
export function sortRows<T, K extends string>(
  rows: readonly T[],
  sort: SortState<K>,
  value: (row: T, key: K) => SortValue,
  tieBreak?: (row: T) => number | string,
): T[] {
  const sign = sort.dir === 'asc' ? 1 : -1
  const tie = (x: { row: T; index: number }, y: { row: T; index: number }) =>
    (tieBreak ? compareValues(tieBreak(x.row), tieBreak(y.row)) : 0) || x.index - y.index
  return rows
    .map((row, index) => ({ row, index, v: value(row, sort.key) }))
    .toSorted((x, y) => {
      const ex = isEmpty(x.v)
      const ey = isEmpty(y.v)
      // 空值不跟着方向翻转，始终在最后
      if (ex || ey) return ex === ey ? tie(x, y) : ex ? 1 : -1
      return sign * compareValues(x.v, y.v) || tie(x, y)
    })
    .map((x) => x.row)
}

// ───────────────────────── 地址栏里的排序 ─────────────────────────

/** 一张表能排的列，和每一列第一次点时的方向（名称 asc，数额、时间 desc）。不在这里的列不能排。 */
export type SortColumns<K extends string> = Partial<Record<K, SortDir>>

/**
 * 地址栏里的排序「列.方向」（net.desc、name.asc）→ 排序；只写列名时用这一列第一次点的方向。
 * 认不出的列（包括这张表此刻没有的列）、方向，返回 null（按页面的默认）。
 */
export function parseSort<K extends string>(raw: string | null, columns: SortColumns<K>): SortState<K> | null {
  if (!raw) return null
  const [key = '', dir, ...rest] = raw.split('.')
  if (rest.length > 0 || !Object.hasOwn(columns, key)) return null
  const first = columns[key as K]
  if (first === undefined) return null
  if (dir === undefined) return { key: key as K, dir: first }
  return dir === 'asc' || dir === 'desc' ? { key: key as K, dir } : null
}

/** 排序 → 地址栏里的写法。 */
export function formatSort(sort: SortState): string {
  return `${sort.key}.${sort.dir}`
}

/** 两个排序是不是一样（null 只和 null 一样）。 */
export function sameSort(a: SortState | null, b: SortState | null): boolean {
  return a === null || b === null ? a === b : a.key === b.key && a.dir === b.dir
}

/**
 * 点了表头之后地址栏的参数：和页面默认一样时去掉（默认值不写），别的参数原样留着。
 */
export function writeSortParam(params: URLSearchParams, param: string, next: SortState, fallback: SortState | null): URLSearchParams {
  const out = new URLSearchParams(params)
  if (sameSort(next, fallback)) out.delete(param)
  else out.set(param, formatSort(next))
  return out
}

/**
 * 分组的表（同一批的几天之类）：组整体跟着排——按组里排在最前的那一行——组内的行也按这一列排；组头跟着自己的组走。
 * 合计、小计不在 groups 里（留在原位）。sort 为 null 时原样。
 */
export function sortGroups<G, T, K extends string>(
  groups: readonly G[],
  sort: SortState<K> | null,
  rowsOf: (group: G) => readonly T[],
  rebuild: (group: G, rows: T[]) => G,
  value: (row: T, key: K) => SortValue,
  tieBreak?: (row: T) => number | string,
): G[] {
  if (!sort) return [...groups]
  const sorted = groups.map((g) => {
    const rows = sortRows(rowsOf(g), sort, value, tieBreak)
    return { group: rebuild(g, rows), lead: rows[0] }
  })
  const withLead = sorted.filter((x): x is { group: G; lead: T } => x.lead !== undefined)
  const empty = sorted.filter((x) => x.lead === undefined).map((x) => x.group)
  return [...sortRows(withLead, sort, (x, key) => value(x.lead, key), tieBreak && ((x) => tieBreak(x.lead))).map((x) => x.group), ...empty]
}
