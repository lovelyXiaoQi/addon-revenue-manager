import { useTransition } from 'react'
import { useSearchParams } from 'react-router'

/*
 * 存在地址栏里的搜索词（param，空的不写）：刷新、发给别人都还在。写的时候放在过渡里，打字不卡。
 */
export function useUrlQuery(param: string): [string, (q: string) => void] {
  const [params, setParams] = useSearchParams()
  const [, startTransition] = useTransition()
  const value = params.get(param) ?? ''
  const set = (q: string) =>
    startTransition(() =>
      setParams(
        (prev) => {
          const next = new URLSearchParams(prev)
          if (q.trim() === '') next.delete(param)
          else next.set(param, q)
          return next
        },
        { replace: true, preventScrollReset: true },
      ),
    )
  return [value, set]
}
