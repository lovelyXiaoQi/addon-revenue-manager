import type { Crop } from '../../types/promotions.ts'

export type Size = Pick<Crop, 'width' | 'height'>
const clamp = (v: number, limit: number) => Math.max(0, Math.min(limit, Math.round(v)))

/** 成图的宽度（网易资源中心宣传图 940 × 450）。 */
export const BANNER_WIDTH = 940
/** 缩放的上限：取景框最窄是完整取景框的四分之一。 */
export const MAX_ZOOM = 4
// 和服务端 internal/promotions/image.go 的 workFrame、maxWorkPixels 一致：保存时整张图先缩成工作图（94:45 取景框最宽 1880、
// 总像素不超过 250 万，只缩不放），成图再从工作图的取景框缩成 940 × 450。
const WORK_FRAME = 2 * BANNER_WIDTH
const MAX_WORK_PIXELS = 2_500_000

// 与服务端 centered 相同。先取最大可见框，按像素取整，缩放和拖动都不能越出原图。
export function initialCrop(size: Size): Crop {
  let { width, height } = size
  if (width * 45 > height * 94) width = Math.round(height * 94 / 45)
  else height = Math.round(width * 45 / 94)
  return { x: Math.floor((size.width - width) / 2), y: Math.floor((size.height - height) / 2), width, height }
}

// dx、dy 是图片要挪的距离（原图像素）：图片往右挪，取景框就往左。
export function moveCrop(size: Size, frame: Crop, dx: number, dy: number): Crop {
  return { ...frame, x: clamp(frame.x - dx, size.width - frame.width), y: clamp(frame.y - dy, size.height - frame.height) }
}

/** 此刻的缩放倍数：完整取景框的宽度 / 取景框的宽度（1 是不放大）。 */
export function zoomOf(size: Size, frame: Crop) {
  return initialCrop(size).width / frame.width
}

// 以取景框里 (u, v) 这一点为中心缩放（0–1，框内的相对位置；滚轮、双指缩放时是光标或两指的中点，按钮和键盘是中心）：
// 缩放前后这一点落在框里的同一位置，出边时贴边。zoom 是相对完整取景框的倍数，限制在 1–4；到 1 时是完整大小的取景框，
// 宽图、长图上仍留在原来的位置（回到居中用 initialCrop，那是「重置」）。
export function zoomCropAt(size: Size, frame: Crop, zoom: number, u = 0.5, v = 0.5): Crop {
  const full = initialCrop(size)
  const width = zoom <= 1 ? full.width : Math.min(full.width, Math.max(2, Math.round(full.width / Math.min(zoom, MAX_ZOOM))))
  const height = zoom <= 1 ? full.height : Math.min(full.height, Math.max(1, Math.round(width * 45 / 94)))
  const px = frame.x + u * frame.width
  const py = frame.y + v * frame.height
  return { width, height, x: clamp(px - u * width, size.width - width), y: clamp(py - v * height, size.height - height) }
}

export function zoomCrop(size: Size, frame: Crop, zoom: number): Crop {
  return zoomCropAt(size, frame, zoom)
}

// 方向键：每次挪取景框宽度的 1%，按住 Shift 是 10%，至少 1 像素（原来按原图 1 像素挪，大图上连按几下都看不出来）。
// 和拖动同一个方向：按左键图片往左走。
export function stepCrop(size: Size, frame: Crop, key: string, shift: boolean): Crop | null {
  const step = Math.max(1, Math.round(frame.width * (shift ? 0.1 : 0.01)))
  switch (key) {
    case 'ArrowLeft': return moveCrop(size, frame, -step, 0)
    case 'ArrowRight': return moveCrop(size, frame, step, 0)
    case 'ArrowUp': return moveCrop(size, frame, 0, -step)
    case 'ArrowDown': return moveCrop(size, frame, 0, step)
  }
  return null
}

/** 和服务端 workSize 一样：这张图保存时缩成工作图的比例（1 是不缩）。 */
export function workScale(size: Size) {
  const s = Math.min(1, WORK_FRAME / initialCrop(size).width, Math.sqrt(MAX_WORK_PIXELS / (size.width * size.height)))
  return s > 0.99 ? 1 : s
}

// 成图要放大几倍：取景框换算到工作图上不到 940 宽时，成图是把它拉大的（会糊）。1 表示不放大。
export function magnification(size: Size, frame: Crop) {
  return Math.max(1, BANNER_WIDTH / (frame.width * workScale(size)))
}

// 滑杆（100%–400%）上「取景正好 940 宽」的位置：再往右放大就开始拉大成图。整张图都不够 940 宽（从 100% 起就拉大）或
// 超出滑杆时为 null。
export function nativeZoom(size: Size) {
  const percent = Math.round(initialCrop(size).width * workScale(size) / BANNER_WIDTH * 100)
  return percent < 100 || percent > MAX_ZOOM * 100 ? null : percent
}

/** 整张图的 94:45 取景框都不够 940 宽：选图后就提示，成图一定会放大。 */
export function smallSource(size: Size) {
  return initialCrop(size).width < BANNER_WIDTH
}

export function sameCrop(a: Crop, b: Crop) {
  return a.x === b.x && a.y === b.y && a.width === b.width && a.height === b.height
}
