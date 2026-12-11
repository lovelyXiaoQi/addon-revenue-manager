import { useEffect, useState } from 'react'

import type { UnixSeconds } from '@/types/common'

/** 每秒走一下的「现在」（Unix 秒）。 */
export function useNowSeconds(): UnixSeconds {
  const [now, setNow] = useState(() => Math.floor(Date.now() / 1000))
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Math.floor(Date.now() / 1000)), 1000)
    return () => window.clearInterval(timer)
  }, [])
  return now
}
