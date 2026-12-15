import { cn } from 'cn'
import { MoveIcon, RotateCcwIcon, ScanIcon, ZoomInIcon } from 'lucide-react'
import { useEffect, useRef, useState, type PointerEvent } from 'react'

import { Button } from '@/components/ui/button'
import { Dialog, DialogBody, DialogContent, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import type { Crop } from '@/types/promotions'

import { BANNER_WIDTH, initialCrop, magnification, MAX_ZOOM, moveCrop, nativeZoom, sameCrop, stepCrop, zoomCropAt, zoomOf, type Size } from './crop-model'

type Props = {
  src: string
  size: Size
  crop: Crop
  onChange: (crop: Crop) => void
  onError: () => void
  disabled: boolean
}

type Point = { x: number; y: number }
// 一次手势：一根手指（或鼠标）拖动；两根手指缩放，同时跟着两指中点平移。
type Gesture =
  | { kind: 'drag'; id: number; from: Point; initial: Crop }
  | { kind: 'pinch'; distance: number; mid: Point; initial: Crop; zoom: number; u: number; v: number }

const between = (a: Point, b: Point) => ({ x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 })
const distance = (a: Point, b: Point) => Math.hypot(a.x - b.x, a.y - b.y)
/** 键盘、滚轮一格的缩放步长。 */
const ZOOM_STEP = 1.1
// 游戏里的信息条始终是深色：遮挡层、辅助线用和主题无关的固定颜色（主题色在暗色下会反过来）。主题清掉了白和黑，这里写死。
const COVER = 'border-[rgb(255_255_255/0.6)] bg-[rgb(0_0_0/0.72)] text-[rgb(255_255_255)]'
const GUIDE = 'border-[rgb(255_255_255/0.55)]'
// 只有「重置」带过渡（见下面 data-crop-change 的说明）。
const RESET_EASE = 'transition-[left,top,width,height] duration-(--dur-fast) ease-(--ease-enter)'

/**
 * 宣传图取景：拖动、滚轮或双指缩放（中心跟着光标或两指中点）、方向键挪取景框宽度的 1%（Shift 10%）、+ / - 缩放、0 重置。
 * 拖动和双指时显示三分线和底部 94 像素信息区的分界线。取景换算到工作图上不够 940 宽时写「将放大 N 倍」。
 * 图片上的 data-crop-change 是这一次是怎么变的：reset（「重置」、0 键）用 --dur-fast 过渡回到居中；拖动、滚轮、双指、
 * 方向键、+ / -、滑杆是 direct，跟手、不加缓动（下一次直接改动和过渡的拿掉在同一次渲染里，不会被拖着慢半拍）。
 * 取景区上的 data-moving 是正在拖动或双指。减少动态效果时 base.css 把过渡压到 0.01ms。
 */
export function BannerCrop({ src, size, crop, onChange, onError, disabled }: Props) {
  const [cover, setCover] = useState(true)
  const [moving, setMoving] = useState(false)
  const [change, setChange] = useState<'direct' | 'reset'>('direct')
  const [actual, setActual] = useState(false)
  const area = useRef<HTMLButtonElement>(null)
  const points = useRef(new Map<number, Point>())
  const gesture = useRef<Gesture | null>(null)
  const full = initialCrop(size)
  const zoom = zoomOf(size, crop)
  const scale = Math.min(MAX_ZOOM * 100, Math.round(zoom * 100))
  const mag = magnification(size, crop)
  const upscale = mag >= 1.05
  const tick = nativeZoom(size)
  const update = (frame: Crop, how: 'direct' | 'reset' = 'direct') => {
    if (disabled || sameCrop(frame, crop)) return
    setChange(how)
    onChange(frame)
  }

  // 滚轮缩放要拦住页面滚动：React 的 onWheel 是被动监听，preventDefault 无效，这里挂一个非被动的。
  useEffect(() => {
    const el = area.current
    if (!el || disabled) return
    const onWheel = (e: WheelEvent) => {
      e.preventDefault()
      const box = el.getBoundingClientRect()
      const factor = Math.exp(-e.deltaY * (e.deltaMode === 1 ? 0.05 : 0.002))
      const next = zoomCropAt(size, crop, zoomOf(size, crop) * factor, (e.clientX - box.left) / box.width, (e.clientY - box.top) / box.height)
      if (!sameCrop(next, crop)) {
        setChange('direct')
        onChange(next)
      }
    }
    el.addEventListener('wheel', onWheel, { passive: false })
    return () => el.removeEventListener('wheel', onWheel)
  }, [crop, disabled, onChange, size])

  // 按下的手指数变了就重新起一个手势：一根是拖动，两根是缩放；松开一根后剩下那根接着拖。
  function restart(el: HTMLElement) {
    const list = [...points.current.entries()]
    const [first, second] = list
    if (first && second) {
      const box = el.getBoundingClientRect()
      const mid = between(first[1], second[1])
      gesture.current = { kind: 'pinch', distance: Math.max(1, distance(first[1], second[1])), mid, initial: crop, zoom: zoomOf(size, crop),
        u: (mid.x - box.left) / box.width, v: (mid.y - box.top) / box.height }
    } else if (first) {
      gesture.current = { kind: 'drag', id: first[0], from: first[1], initial: crop }
    } else {
      gesture.current = null
    }
    setMoving(gesture.current !== null)
  }
  function release(e: PointerEvent<HTMLButtonElement>) {
    if (!points.current.delete(e.pointerId)) return
    restart(e.currentTarget)
  }

  return (
    <div className="flex min-w-0 flex-col gap-2">
      <button ref={area} type="button" disabled={disabled} aria-label="拖动、滚轮缩放或用方向键移动宣传图，+ - 缩放，0 重置"
        title="拖动、滚轮或双指缩放；方向键移动，+ - 缩放，0 重置" data-moving={moving || undefined}
        className="group relative block aspect-[94/45] w-full touch-none overflow-hidden rounded-lg border border-line2 bg-side select-none focus-visible:outline-2 focus-visible:outline-acc enabled:cursor-grab active:cursor-grabbing"
        onPointerDown={(e) => {
          if (e.pointerType === 'mouse' && e.button !== 0) return
          e.currentTarget.setPointerCapture(e.pointerId)
          points.current.set(e.pointerId, { x: e.clientX, y: e.clientY })
          restart(e.currentTarget)
        }}
        onPointerMove={(e) => {
          if (!points.current.has(e.pointerId)) return
          points.current.set(e.pointerId, { x: e.clientX, y: e.clientY })
          const g = gesture.current
          const el = e.currentTarget
          if (g?.kind === 'drag' && g.id === e.pointerId) {
            update(moveCrop(size, g.initial, (e.clientX - g.from.x) * g.initial.width / el.clientWidth, (e.clientY - g.from.y) * g.initial.height / el.clientHeight))
          } else if (g?.kind === 'pinch') {
            const [a, b] = [...points.current.values()]
            if (!a || !b) return
            const mid = between(a, b)
            const zoomed = zoomCropAt(size, g.initial, g.zoom * distance(a, b) / g.distance, g.u, g.v)
            update(moveCrop(size, zoomed, (mid.x - g.mid.x) * zoomed.width / el.clientWidth, (mid.y - g.mid.y) * zoomed.height / el.clientHeight))
          }
        }}
        onPointerUp={release} onPointerCancel={release} onLostPointerCapture={release}
        onKeyDown={(e) => {
          const step = stepCrop(size, crop, e.key, e.shiftKey)
          const next = step ?? (e.key === '+' || e.key === '=' ? zoomCropAt(size, crop, zoom * ZOOM_STEP)
            : e.key === '-' || e.key === '_' ? zoomCropAt(size, crop, zoom / ZOOM_STEP) : e.key === '0' ? full : null)
          if (!next) return
          e.preventDefault()
          update(next, e.key === '0' ? 'reset' : 'direct')
        }}>
        <img key={src} src={src} onError={onError} alt="宣传图预览" draggable={false} data-crop-change={change} className={cn('pointer-events-none absolute max-w-none', change === 'reset' && RESET_EASE)}
          style={{ width: size.width / crop.width * 100 + '%', height: size.height / crop.height * 100 + '%',
            left: -crop.x / crop.width * 100 + '%', top: -crop.y / crop.height * 100 + '%' }} />
        {cover && <span className={cn('pointer-events-none absolute inset-x-0 bottom-0 grid h-[20.8889%] place-items-center border-t border-dashed text-xs', COVER)}>
          底部信息区
        </span>}
        {/* 拖动、双指时：三分线，加一条底部 94 像素信息区的分界线（不开遮挡也画）。 */}
        {moving && <span aria-hidden className="pointer-events-none absolute inset-0">
          <span className={cn('absolute inset-y-0 left-1/3 border-l', GUIDE)} /><span className={cn('absolute inset-y-0 left-2/3 border-l', GUIDE)} />
          <span className={cn('absolute inset-x-0 top-1/3 border-t', GUIDE)} /><span className={cn('absolute inset-x-0 top-2/3 border-t', GUIDE)} />
          <span className="absolute inset-x-0 bottom-[20.8889%] border-t-2 border-dashed border-[rgb(255_255_255/0.9)]" />
        </span>}
      </button>
      <div className="flex items-center gap-2 text-sm text-ink2">
        <ZoomInIcon className="size-4 shrink-0" aria-hidden />
        <span className="relative min-w-0 flex-1">
          <input type="range" aria-label="宣传图缩放" min={100} max={MAX_ZOOM * 100} step={1} value={scale} disabled={disabled}
            className="block h-6 w-full cursor-pointer accent-brand"
            onChange={(e) => update(zoomCropAt(size, crop, Number(e.currentTarget.value) / 100))} />
          {/* 「取景正好 940 宽」的刻度：再往右成图就是拉大的。滑块中心在左右各 0.5rem 之间走。 */}
          {tick !== null && <span aria-hidden title={'取景 ' + BANNER_WIDTH + ' 宽'} className="pointer-events-none absolute bottom-0 h-1.5 w-0.5 rounded-full bg-ink3"
            style={{ left: `calc(0.5rem + (100% - 1rem) * ${(tick - 100) / ((MAX_ZOOM - 1) * 100)})` }} />}
        </span>
        <span className="w-10 text-right tabular-nums">{scale}%</span>
        <Button size="xs" variant="ghost" onClick={() => update(full, 'reset')} disabled={disabled || sameCrop(crop, full)}><RotateCcwIcon />重置</Button>
      </div>
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5 text-xs text-ink2">
        <span className={cn('flex items-center gap-1 tabular-nums', upscale && 'text-warn')}>
          <MoveIcon className="size-3.5" aria-hidden />取景 {crop.width} × {crop.height}{upscale && <> · 将放大 {mag.toFixed(1)} 倍</>}
        </span>
        <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
          <Button size="xs" variant="ghost" onClick={() => setActual(true)}><ScanIcon />按 {BANNER_WIDTH} 宽预览</Button>
          <label className="flex items-center gap-1.5">
            <input type="checkbox" checked={cover} onChange={(e) => setCover(e.target.checked)} />预览底部遮挡
          </label>
        </span>
      </div>
      {actual && <Dialog open onOpenChange={(open) => { if (!open) setActual(false) }}>
        <DialogContent className="sm:max-w-[min(61.5rem,calc(100vw-2rem))]">
          <DialogHeader><DialogTitle>按 {BANNER_WIDTH} 宽预览</DialogTitle></DialogHeader>
          {/* 一个 CSS 像素对一个成图像素（940 × 450）：窄屏上横着滑看。 */}
          <DialogBody className="overflow-x-auto">
            <div className="relative overflow-hidden rounded-md border border-line" style={{ width: BANNER_WIDTH, height: BANNER_WIDTH * 45 / 94 }}>
              <img src={src} alt="按成图尺寸预览" draggable={false} className="pointer-events-none absolute max-w-none"
                style={{ width: size.width * BANNER_WIDTH / crop.width, height: size.height * BANNER_WIDTH / crop.width,
                  left: -crop.x * BANNER_WIDTH / crop.width, top: -crop.y * BANNER_WIDTH / crop.width }} />
              {cover && <span className={cn('pointer-events-none absolute inset-x-0 bottom-0 grid h-[94px] place-items-center border-t border-dashed text-sm', COVER)}>
                底部信息区
              </span>}
            </div>
          </DialogBody>
        </DialogContent>
      </Dialog>}
    </div>
  )
}
