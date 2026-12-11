import { useEffect, useRef } from 'react'
import { useSearchParams } from 'react-router'

import { clearParams, memoryKey, pickParams, readMemory, restoreFrom, writeMemory } from './remembered-params'

function load(list: string, keys: readonly string[]): Record<string, string> | null {
  try {
    return readMemory(window.localStorage.getItem(memoryKey(list)), keys)
  } catch {
    return null
  }
}

function save(list: string, values: Record<string, string>) {
  try {
    if (Object.keys(values).length === 0) window.localStorage.removeItem(memoryKey(list))
    else window.localStorage.setItem(memoryKey(list), writeMemory(values))
  } catch {
    // 存不了（隐私模式、满了）：只是下次不还原
  }
}

/**
 * 一张列表记住上次的条件（规则见 remembered-params.ts）：进来时地址栏没带就套用上次的；之后条件一变就记下。
 * 返回 custom：此刻和默认不一样（工具栏右侧出「恢复默认」）；reset：恢复默认。clearAlso：不记、但「恢复默认」时一并去掉的（搜索词）。
 */
export function useRememberedParams(list: string, keys: readonly string[], clearAlso: readonly string[] = []): { custom: boolean; reset: () => void } {
  const [params, setParams] = useSearchParams()
  const current = pickParams(params, keys)
  const signature = JSON.stringify(current)
  const started = useRef(false)
  const latest = useRef({ params, setParams, keys })
  useEffect(() => {
    latest.current = { params, setParams, keys }
  })
  useEffect(() => {
    const { params: now, setParams: set, keys: names } = latest.current
    if (!started.current) {
      started.current = true
      const restored = restoreFrom(now, names, load(list, names))
      if (restored) {
        set(restored, { replace: true, preventScrollReset: true })
        return
      }
    }
    save(list, JSON.parse(signature) as Record<string, string>)
  }, [list, signature])
  return {
    custom: Object.keys(current).length > 0 || Object.keys(pickParams(params, clearAlso)).length > 0,
    reset: () => setParams((prev) => clearParams(prev, [...keys, ...clearAlso]), { replace: true, preventScrollReset: true }),
  }
}
