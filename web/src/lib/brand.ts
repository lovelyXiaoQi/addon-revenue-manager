/*
 * 团队名称和图标（GET /api/brand）不涉及 React 的部分：显示用的名称、浏览器标签的标题、图标地址、名称和图标文件的检查。
 * 只换显示的名称和图标，技术代号 Arris 不变。本文件没有运行时依赖，node --test 可以直接加载。
 */
import type { Brand } from '@/types/brand'

/** 没设过团队名称时显示的。 */
export const DEFAULT_BRAND_NAME = '组件管理平台'

/** 没设过、读不到时当作这样。 */
export const DEFAULT_BRAND: Brand = { name: '', icon_version: 'default', accent: '' }

/**
 * 用的是不是内置的默认图标（没传过、恢复了默认）。默认图标的版本号要改成随内容变（「default」加一段哈希，避免换了默认图标后
 * 浏览器还用一年前缓存的），所以按前缀认，不按整串相等；上传的图标是 12 位十六进制，不会以 default 开头。
 */
export function isDefaultIcon(version: string): boolean {
  return version === 'default' || version.startsWith('default-')
}

/** 显示用的团队名称：没设过时是「组件管理平台」。 */
export function brandName(brand: Pick<Brand, 'name'> | undefined): string {
  const name = brand?.name.trim() ?? ''
  return name === '' ? DEFAULT_BRAND_NAME : name
}

/** 浏览器标签的标题：「页面 · 名称」；没有页面标题时只有名称。 */
export function tabTitle(page: string | undefined, brand: Pick<Brand, 'name'> | undefined): string {
  const name = brandName(brand)
  return page ? `${page} · ${name}` : name
}

/** 图标地址：带上当前版本（换了图标地址就变，浏览器可以长期缓存）。 */
export function brandIconPath(version: string): string {
  return `/api/brand/icon?v=${encodeURIComponent(version)}`
}

/** 团队名称最多几个字（按 Unicode 字符数，同服务端）。 */
export const MAX_BRAND_NAME = 20

/** 控制字符、格式字符（含双向控制符、零宽字符）、换行（含 U+2028、U+2029）。 */
const FORBIDDEN = /[\p{Cc}\p{Cf}\u2028\u2029]/u

/** 团队名称的检查（同服务端）：去掉首尾空白后 1–20 个字，不能有控制字符、格式字符、换行。没问题时返回 null。 */
export function brandNameProblem(raw: string): string | null {
  const name = raw.trim()
  if (name === '') return '请填写团队名称'
  if ([...name].length > MAX_BRAND_NAME) return `团队名称最多 ${MAX_BRAND_NAME} 个字`
  if (FORBIDDEN.test(name)) return '团队名称不能含控制字符或换行'
  return null
}

/**
 * 改团队名称前要提醒的那一句：飞书消息的标题以团队名称开头，群机器人设了自定义关键词的，关键词跟不上就收不到。有启用中的飞书渠道
 * 才提醒；没有（或者看不到渠道）时为 null，照常直接保存。
 */
export function feishuKeywordNotice(channels: readonly { type: string; is_active: boolean }[] | undefined, next: string): string | null {
  if (!channels?.some((c) => c.type === 'feishu' && c.is_active)) return null
  return `飞书群机器人的自定义关键词要改成「${next.trim()}」。`
}

/** 图标文件最大多少字节（1 MiB，同服务端；超了回 413）。 */
export const MAX_ICON_BYTES = 1024 * 1024
/** 图标的宽、高各在这个范围里（像素）。 */
export const MIN_ICON_SIDE = 32
export const MAX_ICON_SIDE = 2048

/** 图标文件选好时能查的：格式（PNG、JPEG）和大小。尺寸要读了图片才知道，见 iconSizeProblem。没问题时返回 null。 */
export function iconFileProblem(file: { type: string; size: number }): string | null {
  if (file.type !== 'image/png' && file.type !== 'image/jpeg') return '图标只能是 PNG 或 JPEG'
  if (file.size > MAX_ICON_BYTES) return '图标不能超过 1 MB'
  return null
}

/** 图标的尺寸：宽、高各 32–2048 像素。 */
export function iconSizeProblem(width: number, height: number): string | null {
  const ok = (n: number) => Number.isInteger(n) && n >= MIN_ICON_SIDE && n <= MAX_ICON_SIDE
  return ok(width) && ok(height) ? null : `图标的宽、高要在 ${MIN_ICON_SIDE}–${MAX_ICON_SIDE} 像素之间`
}

/**
 * 改团队名称（PUT /api/brand）出错时落在哪：校验错误（400 invalid_input）在名称框下面，别的（权限、网络、服务器）在按钮上面。
 * 图标请求（PUT /api/brand/icon）的错误不经过这里，一律落在图标框（bad_image、413、请求体为空的 400 都是）。
 */
export function nameErrorField(status: number): 'name' | null {
  return status === 400 ? 'name' : null
}
