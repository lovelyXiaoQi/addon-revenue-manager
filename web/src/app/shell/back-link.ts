/*
 * 详情页顶栏的返回链接（路由 handle 的 back）要不要带上列表页的查询参数（筛选、搜索、标签页）。
 * 纯函数，node --test 直接加载。
 *
 * 规则：从列表页点进详情时，记下列表当时的地址参数，返回时原样带回去；直接打开详情页、
 * 或者从别的页面链过来时，返回不带参数的列表。在同一个列表下的详情之间切换（结算期的上一期 / 下一期、
 * 组件列表里换一个）不算离开，记下的参数照样保留。
 */

export type Visit = { pathname: string; search: string }

/** 记下的列表地址参数：to 是列表的路径，search 是当时的 ?…（可能为空串）。 */
export type BackMemory = { to: string; search: string } | null

/**
 * 地址的路径变了之后（从 previous 来到 back 指向 backTo 的页面）该记住什么。
 * backTo 为空表示新页面没有返回链接，什么都不用记。
 */
export function nextBackMemory(previous: Visit, memory: BackMemory, backTo: string | undefined): BackMemory {
  if (!backTo) return null
  if (previous.pathname === backTo) return { to: backTo, search: previous.search }
  if (memory?.to === backTo && previous.pathname.startsWith(`${backTo}/`)) return memory
  return null
}

/**
 * 返回链接的地址，交给路由的 <Link>（应用内跳转）。路径永远是路由配置里写死的 backTo，
 * 记下的只是查询串：只接受空串或 ? 开头的（路由给的 location.search 本来就是这样），别的不带。
 */
export function backHref(backTo: string, memory: BackMemory): string {
  if (memory?.to !== backTo) return backTo
  return memory.search === '' || memory.search.startsWith('?') ? `${backTo}${memory.search}` : backTo
}
