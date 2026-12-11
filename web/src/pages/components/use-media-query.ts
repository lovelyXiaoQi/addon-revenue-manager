import { useCallback, useSyncExternalStore } from 'react'

/** 与 styles/theme.css 的 --breakpoint-split 一致：1100px 起组件列表和详情左右并排。 */
export const SPLIT_QUERY = '(min-width: 68.75rem)'

/** 窗口是否满足某个媒体查询，窗口大小变了会跟着变。 */
export function useMediaQuery(query: string): boolean {
  const subscribe = useCallback(
    (onChange: () => void) => {
      const list = window.matchMedia(query)
      list.addEventListener('change', onChange)
      return () => list.removeEventListener('change', onChange)
    },
    [query],
  )
  return useSyncExternalStore(
    subscribe,
    () => window.matchMedia(query).matches,
    () => false,
  )
}
