import { LazyMotion, MotionConfig } from 'motion/react'
import type * as React from 'react'

/*
 * 用 Motion 的地方都包这一层（只在用到它的路由分块里，入口不带 Motion）：
 * - MotionConfig reducedMotion="user"：跟随系统的「减少动态效果」（Motion 默认不管它，base.css 那条 CSS 规则也管不到 Motion）；
 * - LazyMotion + m 组件：动画的功能包（domAnimation）第一次用到时才下载，之后各处共用。strict：不许混用全量的 motion 组件
 *   （会把整个包带进来）。
 * 只从 motion/react 引 LazyMotion、m、AnimatePresence、MotionConfig、useReducedMotion，而且只在这个目录里引（motion-tokens.test.ts 核对）。
 * 弹窗换步（dialog-step.tsx）用的是 motion/react-mini 的命令式 animate，不经过 MotionConfig，自己读同一个媒体查询。
 */
const loadFeatures = () => import('./features').then((mod) => mod.default)

export function MotionScope({ children }: { children: React.ReactNode }) {
  return (
    <LazyMotion features={loadFeatures} strict>
      <MotionConfig reducedMotion="user">{children}</MotionConfig>
    </LazyMotion>
  )
}
