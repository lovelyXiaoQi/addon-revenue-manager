import { normalizeHex } from '../lib/accent.ts'
import type { Brand } from '@/types/brand'

/*
 * 团队名称、图标、主色的示例数据（开发服务器上选了示例身份时用；生产构建里没有）。只在内存里，刷新页面复原。
 * 地址里带 ?brand=unset 时从「没设过」开始（看第一次设置那一步）；带 ?accent=b04aa6（不写「#」）时从这个主色开始。
 *
 * 图标：没传过时是仿服务端内置默认图标的样子（深灰蓝圆角方块里白色的 2×2 小方块）；传过的存成 data: 地址（内容安全策略的
 * img-src 允许 data:、不允许 blob:，示例里也照正式环境的限制）。
 * 下面凡是要计算的都写成函数、按需才算（见 fixtures/admin.ts 开头的说明）。
 */

type SampleBrand = { name: string; version: string; iconUrl: string | null; accent: string }

let state: SampleBrand | null = null

function initial(): SampleBrand {
  let unset = false
  let accent = ''
  try {
    const params = new URL(window.location.href).searchParams
    unset = params.get('brand') === 'unset'
    accent = normalizeHex(`#${params.get('accent') ?? ''}`) ?? ''
  } catch {
    // 拿不到地址就照常
  }
  return { name: unset ? '' : '星火工作室', version: 'default', iconUrl: null, accent }
}

function current(): SampleBrand {
  state ??= initial()
  return state
}

/** 仿服务端的默认图标（128×128）。 */
function defaultIcon(): string {
  const cells = [
    [34, 34],
    [70, 34],
    [34, 70],
    [70, 70],
  ]
    .map(([x, y]) => `<rect x="${x}" y="${y}" width="24" height="24" rx="4" fill="#fff"/>`)
    .join('')
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="128" height="128" viewBox="0 0 128 128"><rect width="128" height="128" rx="26" fill="#3d4a5c"/>${cells}</svg>`
  return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`
}

export function sampleBrand(): Brand {
  const s = current()
  return { name: s.name, icon_version: s.version, accent: s.accent }
}

/** accent：已经规整好的 "" 或小写 #rrggbb。 */
export function setSampleBrandAccent(accent: string): void {
  current().accent = accent
}

/** 示例里图标的地址（img 的 src）。 */
export function sampleBrandIconUrl(): string {
  return current().iconUrl ?? defaultIcon()
}

/** 显示用的团队名称（通知、验证器的示例数据跟着它）：没设过时是「组件管理平台」。 */
export function sampleBrandName(): string {
  return current().name || '组件管理平台'
}

export function setSampleBrandName(name: string): void {
  current().name = name
}

const hex12 = () => Array.from({ length: 12 }, () => Math.floor(Math.random() * 16).toString(16)).join('')

/** dataUrl：上传的图片读成的 data: 地址。 */
export function setSampleBrandIcon(dataUrl: string): void {
  const s = current()
  s.iconUrl = dataUrl
  s.version = hex12()
}

export function resetSampleBrandIcon(): void {
  const s = current()
  s.iconUrl = null
  s.version = 'default'
}
