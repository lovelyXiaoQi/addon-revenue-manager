import { ApiError, apiFetch } from '@/api/http'
import { sampleForbidden, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import {
  resetSampleBrandIcon,
  sampleBrand,
  sampleBrandIconUrl,
  setSampleBrandAccent,
  setSampleBrandIcon,
  setSampleBrandName,
} from '@/fixtures/brand'
import { normalizeHex } from '@/lib/accent'
import { brandIconPath, brandNameProblem, iconFileProblem, iconSizeProblem, MAX_ICON_BYTES } from '@/lib/brand'
import type { Brand } from '@/types/brand'

/*
 * 团队名称和图标（internal/api 的 /api/brand*）。读要登录（还没做完首次设置的受限会话也能取）；改要 settings.brand，不要身份确认。
 * 改的三个接口都回答改完之后的 GET /api/brand。
 *
 * 开发服务器上选了示例身份时改用示例数据（src/fixtures/brand.ts，只在内存里），分支写成 `if (import.meta.env.DEV && …)`，
 * 生产构建里连同示例数据被删掉。
 */

type Options = { signal?: AbortSignal }

/** GET /api/brand。 */
export async function fetchBrand(options: Options = {}): Promise<Brand> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(sampleBrand)
  return apiFetch<Brand>('/api/brand', { signal: options.signal })
}

/** 图标的地址（img 的 src）：GET /api/brand/icon?v=版本。 */
export function brandIconSrc(version: string): string {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleBrandIconUrl()
  return brandIconPath(version)
}

/** PUT /api/brand：改团队名称（去掉首尾空白后 1–20 个字）。400 校验错误（字段 name）。 */
export async function saveBrandName(name: string): Promise<Brand> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireBrand()
      const problem = brandNameProblem(name)
      if (problem) throw new ApiError(400, 'invalid_input', problem)
      setSampleBrandName(name.trim())
      return sampleBrand()
    })
  }
  return apiFetch<Brand>('/api/brand', { method: 'PUT', body: { name } })
}

/** PUT /api/brand/icon：请求体就是图片文件本身。≤ 1 MiB（超了 413）；PNG 或 JPEG；宽、高各 32–2048 像素（不合格 400 bad_image）。 */
export async function uploadBrandIcon(file: Blob): Promise<Brand> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    // 示例里按浏览器认的格式、读出的尺寸查（服务端按文件头认）
    const size = await createImageBitmap(file).then(
      (bitmap) => {
        const wh = { width: bitmap.width, height: bitmap.height }
        bitmap.close()
        return wh
      },
      () => null,
    )
    const dataUrl = await new Promise<string>((resolve) => {
      const reader = new FileReader()
      reader.addEventListener('load', () => resolve(typeof reader.result === 'string' ? reader.result : ''), { once: true })
      reader.addEventListener('error', () => resolve(''), { once: true })
      reader.readAsDataURL(file)
    })
    return sampleResponse(() => {
      requireBrand()
      if (file.size > MAX_ICON_BYTES) throw new ApiError(413, 'body_too_large', '请求内容太大')
      const problem = iconFileProblem(file) ?? (size ? iconSizeProblem(size.width, size.height) : '图片解不开')
      if (problem) throw new ApiError(400, 'bad_image', problem)
      setSampleBrandIcon(dataUrl)
      return sampleBrand()
    })
  }
  return apiFetch<Brand>('/api/brand/icon', { method: 'PUT', raw: file })
}

/** PUT /api/brand/accent：界面主色，"" 是回到默认，别的是 #rrggbb（存成小写）。400 invalid_input（参数 body.accent）。 */
export async function saveBrandAccent(accent: string): Promise<Brand> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireBrand()
      const value = accent === '' ? '' : normalizeHex(accent)
      if (value === null || accent !== accent.trim()) throw new ApiError(400, 'invalid_input', '请求参数不正确：主色（body.accent）')
      setSampleBrandAccent(value)
      return sampleBrand()
    })
  }
  return apiFetch<Brand>('/api/brand/accent', { method: 'PUT', body: { accent } })
}

/** DELETE /api/brand/icon：回到默认图标（没传过也是 200）。 */
export async function removeBrandIcon(): Promise<Brand> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireBrand()
      resetSampleBrandIcon()
      return sampleBrand()
    })
  }
  return apiFetch<Brand>('/api/brand/icon', { method: 'DELETE' })
}

function requireBrand() {
  if (!sampleViewer().permissions.has('settings.brand')) sampleForbidden()
}
