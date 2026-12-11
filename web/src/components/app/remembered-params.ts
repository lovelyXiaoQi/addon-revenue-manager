/*
 * 回到列表还是上次的样子（纯函数，node --test 直接加载；接到页面上的是 use-remembered-params.ts）：
 * 每张列表在本机（localStorage）记住上次的筛选、排序、时间范围、标签页——只存这些条件的键值（编号、日期、排序的写法），
 * 不存任何金额和名字，搜索词也不存。存的东西带版本号，读不懂的就丢掉。地址栏仍是唯一的来源：只在进来时地址栏没带这些条件的
 * 那一刻读一次本机的。
 */

export const MEMORY_VERSION = 1

/** 一个值最长多少字（筛选条件的键值都很短；超出的当成读不懂）。 */
const MAX_VALUE_LENGTH = 64

export const memoryKey = (list: string) => `arris.list.${list}`

/** 地址栏里属于这张列表的条件（keys 以外的不管）。 */
export function pickParams(params: URLSearchParams, keys: readonly string[]): Record<string, string> {
  const out: Record<string, string> = {}
  for (const key of keys) {
    const value = params.get(key)
    if (value !== null && value !== '') out[key] = value
  }
  return out
}

/** 本机存的 → 条件；版本不对、格式不对、有不认识的键、值不是短字符串的，一律当没有（null）。 */
export function readMemory(raw: string | null, keys: readonly string[]): Record<string, string> | null {
  if (!raw) return null
  let data: unknown
  try {
    data = JSON.parse(raw)
  } catch {
    return null
  }
  if (!data || typeof data !== 'object' || (data as { v?: unknown }).v !== MEMORY_VERSION) return null
  const params = (data as { params?: unknown }).params
  if (!params || typeof params !== 'object' || Array.isArray(params)) return null
  const out: Record<string, string> = {}
  for (const [key, value] of Object.entries(params as Record<string, unknown>)) {
    if (!keys.includes(key) || typeof value !== 'string' || value === '' || value.length > MAX_VALUE_LENGTH) return null
    out[key] = value
  }
  return Object.keys(out).length > 0 ? out : null
}

/** 条件 → 本机存的写法。 */
export function writeMemory(values: Record<string, string>): string {
  return JSON.stringify({ v: MEMORY_VERSION, params: values })
}

/** 进来时该不该套用上次的：地址栏没带这张列表的任何条件、本机有上次的。 */
export function restoreFrom(params: URLSearchParams, keys: readonly string[], memory: Record<string, string> | null): URLSearchParams | null {
  if (!memory || Object.keys(pickParams(params, keys)).length > 0) return null
  const next = new URLSearchParams(params)
  for (const [key, value] of Object.entries(memory)) next.set(key, value)
  return next
}

/** 恢复默认：去掉这张列表的条件，别的参数原样留着。 */
export function clearParams(params: URLSearchParams, keys: readonly string[]): URLSearchParams {
  const next = new URLSearchParams(params)
  for (const key of keys) next.delete(key)
  return next
}
