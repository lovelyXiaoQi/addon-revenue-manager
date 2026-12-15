import { cn } from 'cn'
import { AnimatePresence, m, useReducedMotion, type Variants } from 'motion/react'
import type * as React from 'react'

import type { Key } from './list-changes'
import { MotionScope } from './scope'
import { DURATION_MS, EASE_ENTER, EASE_EXIT, seconds } from './tokens'

/*
 * 列表里用户亲手做的增删（Motion）：亲手新增的那一行进场时淡入、底色高亮一次（motion-highlight）；亲手删掉的那一行先淡出再收起
 * （表格行收不了高度，只淡出）。别的原因带来的进出（轮询、翻页、筛选、排序）一律瞬时，不做重排动画。哪些是亲手做的由
 * ./list-changes.ts 的 useUserListChanges 记：
 *
 *   const changes = useUserListChanges(items.map((p) => p.id), { adding: creating, removing: deleting?.id ?? null })
 *   <TableBody>
 *     <AnimatedRows removed={changes.removed}>
 *       {items.map((p) => <AnimatedRow as="tr" key={p.id} rowKey={p.id} fresh={changes.isFresh(p.id)}>…</AnimatedRow>)}
 *     </AnimatedRows>
 *   </TableBody>
 *
 * 减少动态效果时一律瞬时（Motion 的 reducedMotion="user" 只关位移，透明度和颜色照动，这里自己关掉）。底色高亮是 CSS 动画，
 * 只在 motion-safe 下挂：减少动态效果时 base.css 只把动画压到 0.01ms，挂着就会露出一帧起始的底色。
 */

/** 一组行：AnimatePresence（首次出现的不动），removed 是亲手删掉的那几行的键。不加任何元素。 */
export function AnimatedRows({ removed, children }: { removed: ReadonlySet<Key>; children: React.ReactNode }) {
  return (
    <MotionScope>
      <AnimatePresence initial={false} custom={removed}>
        {children}
      </AnimatePresence>
    </MotionScope>
  )
}

type RowTag = 'li' | 'div' | 'tr'

type AnimatedRowProps<T extends RowTag> = {
  as: T
  /** 和 React 的 key 一样的值：退场时按它判断是不是亲手删的。 */
  rowKey: Key
  /** 亲手新增的：进场淡入、高亮一次。 */
  fresh?: boolean
  className?: string
  children?: React.ReactNode
  ref?: React.Ref<HTMLElement>
} & Omit<React.ComponentProps<T>, 'ref' | 'children' | 'className' | 'onAnimationStart' | 'onDrag' | 'onDragStart' | 'onDragEnd' | 'style'>

/** 淡出 fast；块状的行淡出之后再收起（高度、上下内边距、边框、最小高度），也是 fast。 */
function removedVariant(tag: RowTag, instant: boolean) {
  const fade = { duration: instant ? 0 : seconds(DURATION_MS.fast), ease: EASE_EXIT }
  if (tag === 'tr') return { opacity: 0, transition: fade }
  const collapse = { duration: instant ? 0 : seconds(DURATION_MS.fast), ease: EASE_EXIT, delay: instant ? 0 : seconds(DURATION_MS.fast) }
  return {
    overflow: 'hidden',
    opacity: 0,
    height: 0,
    minHeight: 0,
    paddingTop: 0,
    paddingBottom: 0,
    borderTopWidth: 0,
    borderBottomWidth: 0,
    transition: { opacity: fade, height: collapse, minHeight: collapse, paddingTop: collapse, paddingBottom: collapse, borderTopWidth: collapse, borderBottomWidth: collapse },
  }
}

/** 列表里的一行。 */
export function AnimatedRow<T extends RowTag>({ as, rowKey, fresh = false, className, children, ...rest }: AnimatedRowProps<T>) {
  const reduce = useReducedMotion() ?? false
  const variants: Variants = {
    shown: { opacity: 1, transition: { duration: reduce ? 0 : seconds(DURATION_MS.fast), ease: EASE_ENTER } },
    // 亲手删掉的才淡出收起，别的离开（翻页、筛选、轮询）瞬时
    gone: (removed: ReadonlySet<Key>) => (removed.has(rowKey) ? removedVariant(as, reduce) : { opacity: 0, transition: { duration: 0 } }),
  }
  const Tag = m[as] as React.ElementType
  return (
    <Tag
      {...rest}
      className={cn(fresh && 'motion-safe:motion-highlight', className)}
      variants={variants}
      initial={fresh ? { opacity: 0 } : false}
      animate="shown"
      exit="gone"
    >
      {children}
    </Tag>
  )
}
