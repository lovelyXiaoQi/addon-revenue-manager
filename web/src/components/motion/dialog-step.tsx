import { useAnimate } from 'motion/react-mini'
import { useEffect, useLayoutEffect, useRef } from 'react'
import type * as React from 'react'

import { DURATION_MS, EASE_ENTER, prefersReducedMotion, seconds } from './tokens'

/*
 * 对话框换步时高度平滑过渡（Motion）：step 变了，整个对话框从原来的高度过渡到新的高度（--dur-base），中间部分（DialogBody）
 * 跟着伸缩，底部操作栏跟着走、不跳。超过对话框最大高度时照旧在中间部分里滚动。放在 DialogContent 里面、各步骤外面：
 *
 *   <DialogContent>
 *     <DialogStepHeight step={step}>{step === 'review' ? <ReviewStep … /> : <FormStep … />}</DialogStepHeight>
 *   </DialogContent>
 *
 * 本身不占版面（display: contents）。只在 step 变的那一次过渡，步骤里面内容变高变矮（报错、展开）不管。用 Motion 的迷你
 * animate（WAAPI），不用加载功能包；减少动态效果时直接到位。
 */
export function DialogStepHeight({ step, children }: { step: string | number; children: React.ReactNode }) {
  const [scope, animate] = useAnimate<HTMLDivElement>()
  const height = useRef<number | null>(null)
  const shown = useRef(step)

  // 一直记着对话框现在的高度：换步那一刻（新内容已经在 DOM 里、还没画出来）拿它当起点
  useEffect(() => {
    const popup = scope.current?.closest<HTMLElement>('[data-slot="dialog-content"]')
    if (!popup || typeof ResizeObserver === 'undefined') return
    height.current = popup.getBoundingClientRect().height
    const observer = new ResizeObserver(() => {
      height.current = popup.getBoundingClientRect().height
    })
    observer.observe(popup)
    return () => observer.disconnect()
  }, [scope])

  useLayoutEffect(() => {
    if (shown.current === step) return
    shown.current = step
    const popup = scope.current?.closest<HTMLElement>('[data-slot="dialog-content"]')
    const from = height.current
    if (!popup || from === null || prefersReducedMotion()) return
    const to = popup.getBoundingClientRect().height
    if (Math.abs(to - from) < 2) return
    // 放完把高度交还给版面（Motion 会把最后一帧留在 style 上；留着的话之后内容再变，对话框就不跟着变了）
    void animate(popup, { height: [`${from}px`, `${to}px`] }, { duration: seconds(DURATION_MS.base), ease: EASE_ENTER }).then(() =>
      popup.style.removeProperty('height'),
    )
  }, [step, scope, animate])

  return (
    <div ref={scope} className="contents">
      {children}
    </div>
  )
}
