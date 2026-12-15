import { useEffect, useState } from 'react'

import { liveNowSeconds } from '@/api/clock'

/** 每秒走一次的「现在」（核对单、二次确认的倒计时用）。active 为假时不走，免得没有截止的时候白白重画。 */
export function useNow(active = true) {
  const [now, setNow] = useState(liveNowSeconds)
  useEffect(() => {
    if (!active) return
    const id = window.setInterval(() => setNow(liveNowSeconds()), 1000)
    return () => window.clearInterval(id)
  }, [active])
  return now
}
