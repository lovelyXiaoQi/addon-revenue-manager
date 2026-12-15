import { useSearchParams } from 'react-router'

import { nextSort, parseSort, sortedAs, sortRows, writeSortParam, type SortColumns, type SortDir, type SortState, type SortValue } from './sort'

/*
 * 表格的排序存在地址栏的查询串里（param=列.方向，如 ?records_sort=net.desc）：刷新、发给别人、离开再回来都还在；
 * 和页面默认一样时不写。同一页上的几张表各用各的参数名（页面只有一张表时用 sort）。规则见 sort.ts。
 */

export type TableSort<K extends string> = {
  /** 能排的列和第一次点的方向（窄屏的排序选择器从这里列出选项）。 */
  columns: SortColumns<K>
  /** 此刻的排序；null 是页面默认的先后（没有哪一列亮着）。 */
  sort: SortState<K> | null
  /** 这一列此刻的方向（给 TableSortHead 的 sorted）。 */
  sorted: (key: K) => SortDir | false
  /** 点这一列的表头。 */
  toggle: (key: K) => void
  /** 按此刻的排序排好的新数组；默认的先后时原样（复制一份）。tie：值相等时按它升序（稳定的编号）。 */
  apply: <T>(rows: readonly T[], value: (row: T, key: K) => SortValue, tie?: (row: T) => number | string) => T[]
}

/**
 * columns：能排的列和第一次点的方向（此刻不显示的列别放进来，地址栏里写着它也按默认）；fallback：页面默认的排序，
 * 默认的先后不是按某一列排的时候为 null。reset：换排序时一并去掉的参数（分页的表的页码：换了排序回到第 1 页）。
 */
export function useTableSort<K extends string>(
  param: string,
  columns: SortColumns<K>,
  fallback: SortState<NoInfer<K>> | null = null,
  reset: readonly string[] = [],
): TableSort<K> {
  const [params, setParams] = useSearchParams()
  const sort = parseSort(params.get(param), columns) ?? fallback
  return {
    columns,
    sort,
    sorted: (key) => sortedAs(sort, key),
    toggle: (key) => {
      const next = nextSort(sort, key, columns[key] ?? 'desc')
      setParams(
        (prev) => {
          const out = writeSortParam(prev, param, next, fallback)
          for (const name of reset) out.delete(name)
          return out
        },
        { replace: true, preventScrollReset: true },
      )
    },
    apply: (rows, value, tie) => (sort ? sortRows(rows, sort, value, tie) : [...rows]),
  }
}
