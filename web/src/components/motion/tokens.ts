/*
 * 动效令牌（同 styles/tokens.css 的 --dur-*、--ease-*，motion-tokens.test.ts 核对两边一致）：给 Motion 和 JS 动画用。
 * 不依赖别名导入，node --test 可以直接加载。
 */

/** 时长（毫秒）：quick 悬停变色、fast 弹层进出和折叠、base 抽屉和对话框换步、flash 数字变化提示、highlight 整行变化高亮。 */
export const DURATION_MS = { quick: 100, fast: 150, base: 200, flash: 600, highlight: 800 } as const

/** 进场减速（同 Tailwind 默认的 ease-out）、退场加速（同 ease-in），Motion 的三次贝塞尔写法。 */
export const EASE_ENTER = [0, 0, 0.2, 1] as const
export const EASE_EXIT = [0.4, 0, 1, 1] as const

/** Motion 的时长单位是秒。 */
export const seconds = (ms: number) => ms / 1000

/** 系统要求减少动态效果：JS 动画（WAAPI、Motion 的命令式动画）不受 base.css 那条 CSS 规则管，各自读它。 */
export function prefersReducedMotion(): boolean {
  return typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia('(prefers-reduced-motion: reduce)').matches
}
