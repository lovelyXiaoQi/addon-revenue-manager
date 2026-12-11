import { ACCENT_CACHE_KEY, accentCache, accentCss, paletteFor } from '@/lib/accent'

/*
 * 把界面主色盖到页面上（取值见 lib/accent.ts）：head 里一个 <style id="arris-accent">，亮色、暗色两段。
 * 没设过主色（""）时不要这一层，tokens.css 写的就是默认的那一套。
 *
 * 首帧之前 public/theme.js 已经按上一次缓存的取值放好了同一个元素（不先闪一下默认色）；取到 /api/brand 以后这里核对一遍，
 * 不一样才换，并更新缓存。设置页挑颜色时的预览也走这里，只换页面、不写缓存。登录页不读缓存（不暴露是谁的平台）。
 */

const STYLE_ID = 'arris-accent'

/** 页面上现在用哪个主色（"" = 默认）。 */
export function applyAccent(accent: string): void {
  const existing = document.getElementById(STYLE_ID)
  if (accent === '') {
    existing?.remove()
    return
  }
  const css = accentCss(paletteFor(accent))
  const style = existing instanceof HTMLStyleElement ? existing : document.head.appendChild(document.createElement('style'))
  style.id = STYLE_ID
  if (style.textContent !== css) style.textContent = css
}

/** 记下保存的主色，下次打开时 theme.js 首帧前套上；默认的不用记。 */
export function cacheAccent(accent: string): void {
  try {
    if (accent === '') window.localStorage.removeItem(ACCENT_CACHE_KEY)
    else window.localStorage.setItem(ACCENT_CACHE_KEY, JSON.stringify(accentCache(accent, paletteFor(accent))))
  } catch {
    // 存不了：下次打开先是默认色，取到 /api/brand 以后再换
  }
}

// ───────────────────────── 设置页的预览 ─────────────────────────

let preview: string | null = null
const listeners = new Set<() => void>()

export function subscribeAccentPreview(listener: () => void): () => void {
  listeners.add(listener)
  return () => listeners.delete(listener)
}

export function accentPreview(): string | null {
  return preview
}

/** 设置页挑颜色时先在整个页面上看效果（null = 不预览，用保存的）。 */
export function setAccentPreview(accent: string | null): void {
  if (preview === accent) return
  preview = accent
  for (const listener of listeners) listener()
}
