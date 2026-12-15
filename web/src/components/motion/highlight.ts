import { useEffect, useRef } from 'react'

import { DURATION_MS, prefersReducedMotion } from './tokens'

/*
 * 「这里变了」的颜色提示（不用 Motion，WAAPI）：轮询带来的状态变化整行底色从 --sel 渐隐（row，800ms）；数字变化底色从 --flash
 * 渐隐（value，600ms）。只变底色，不位移。挂载时不闪，之后 signal 变了才闪一次；减少动态效果时不闪。
 * 新加的那一行要在挂载时就闪：直接给它 motion-safe:motion-highlight 类（styles/motion.css）。要带 motion-safe：减少动态效果时
 * base.css 只把动画压到 0.01ms，直接挂 motion-highlight 还会露出一帧起始的底色。
 */
export type HighlightKind = 'row' | 'value'

const COLOR: Record<HighlightKind, string> = { row: '--sel', value: '--flash' }
const DURATION: Record<HighlightKind, number> = { row: DURATION_MS.highlight, value: DURATION_MS.flash }

/** 在元素上闪一次（底色从令牌的颜色渐隐回它本来的底色）。 */
export function flashElement(el: HTMLElement, kind: HighlightKind) {
  if (prefersReducedMotion() || typeof el.animate !== 'function') return
  const root = getComputedStyle(document.documentElement)
  const from = root.getPropertyValue(COLOR[kind]).trim()
  if (!from) return
  el.animate([{ backgroundColor: from }, { backgroundColor: getComputedStyle(el).backgroundColor }], {
    duration: DURATION[kind],
    easing: root.getPropertyValue('--ease-exit').trim() || 'ease-in',
  })
}

/**
 * signal 变了（Object.is 比较）就在 ref 指的元素上闪一次。signal 用能代表「这一条变了」的值：状态、金额、拼起来的字符串。
 *
 *   const ref = useHighlightOnChange<HTMLTableRowElement>(s.state)
 *   <TableRow ref={ref}>…
 */
export function useHighlightOnChange<T extends HTMLElement>(signal: unknown, kind: HighlightKind = 'row') {
  const ref = useRef<T>(null)
  const last = useRef(signal)
  useEffect(() => {
    if (Object.is(last.current, signal)) return
    last.current = signal
    if (ref.current) flashElement(ref.current, kind)
  }, [signal, kind])
  return ref
}
