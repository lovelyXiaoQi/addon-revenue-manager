/*
 * 界面主色（GET /api/brand 的 accent）：调色板的预设、从一个颜色生成整套取值、对比度、写到页面上的样式。
 * 纯函数，没有运行时依赖，node --test 可以直接加载；接到页面上的是 app/accent-style.ts。
 *
 * accent 是 "" 或小写的 "#rrggbb"。"" = 没设过，用默认的那一套（靛蓝，tokens.css 里写的就是它，登录页也一直用它）；
 * 等于某个预设的代表色时用那一套（「粉」是手调好的、和改之前的 tokens.css 逐个相同）；别的颜色在 OKLCH 里按「粉」那一套的
 * 结构生成：每个令牌保留「粉」里的明度和相对彩度，换成所选的色相和彩度，再按对比度要求调明度。
 */

/** 跟着主色变的令牌（亮色、暗色各一份）。--surf 在亮色里是纯白，暗色里带一点色调。 */
export const ACCENT_TOKENS = [
  'bg',
  'side',
  'surf',
  'line',
  'line2',
  'ink',
  'ink2',
  'ink3',
  'brand',
  'brandhov',
  'brandink',
  'sel',
  'acc',
  'mark',
  'track',
  'hover',
  'scrim',
  'overlay-shadow',
] as const

export type AccentToken = (typeof ACCENT_TOKENS)[number]
export type TokenSet = Record<AccentToken, string>
export type Palette = { light: TokenSet; dark: TokenSet }

// ───────────────────────── 颜色换算（sRGB ↔ OKLab ↔ OKLCH）─────────────────────────

type Rgb = [number, number, number]
export type Oklch = { l: number; c: number; h: number }

const HEX = /^#[0-9a-f]{6}$/

/** 规整成小写的 #rrggbb；不是这个格式的返回 null。 */
export function normalizeHex(raw: string): string | null {
  const value = raw.trim().toLowerCase()
  return HEX.test(value) ? value : null
}

function hexToRgb(hex: string): Rgb {
  return [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255) as Rgb
}

const toLinear = (c: number) => (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4)
const toGamma = (c: number) => (c <= 0.0031308 ? 12.92 * c : 1.055 * c ** (1 / 2.4) - 0.055)

function linearToOklab([r, g, b]: Rgb): Rgb {
  const l = Math.cbrt(0.4122214708 * r + 0.5363325363 * g + 0.0514459929 * b)
  const m = Math.cbrt(0.2119034982 * r + 0.6806995451 * g + 0.1073969566 * b)
  const s = Math.cbrt(0.0883024619 * r + 0.2817188376 * g + 0.6299787005 * b)
  return [
    0.2104542553 * l + 0.793617785 * m - 0.0040720468 * s,
    1.9779984951 * l - 2.428592205 * m + 0.4505937099 * s,
    0.0259040371 * l + 0.7827717662 * m - 0.808675766 * s,
  ]
}

function oklabToLinear([L, a, b]: Rgb): Rgb {
  const l = (L + 0.3963377774 * a + 0.2158037573 * b) ** 3
  const m = (L - 0.1055613458 * a - 0.0638541728 * b) ** 3
  const s = (L - 0.0894841775 * a - 1.291485548 * b) ** 3
  return [
    4.0767416621 * l - 3.3077115913 * m + 0.2309699292 * s,
    -1.2684380046 * l + 2.6097574011 * m - 0.3413193965 * s,
    -0.0041960863 * l - 0.7034186147 * m + 1.707614701 * s,
  ]
}

export function hexToOklch(hex: string): Oklch {
  const [L, a, b] = linearToOklab(hexToRgb(hex).map(toLinear) as Rgb)
  const c = Math.hypot(a, b)
  const h = c < 1e-6 ? 0 : ((Math.atan2(b, a) * 180) / Math.PI + 360) % 360
  return { l: L, c, h }
}

function oklchToLinear({ l, c, h }: Oklch): Rgb {
  const rad = (h * Math.PI) / 180
  return oklabToLinear([l, c * Math.cos(rad), c * Math.sin(rad)])
}

const inGamut = (rgb: Rgb) => rgb.every((v) => v >= -1e-4 && v <= 1 + 1e-4)

/** OKLCH → #rrggbb：超出 sRGB 时保持明度和色相、降彩度到刚好放得下。 */
export function oklchToHex(color: Oklch): string {
  const l = Math.min(Math.max(color.l, 0), 1)
  let c = Math.max(color.c, 0)
  if (!inGamut(oklchToLinear({ l, c, h: color.h }))) {
    let lo = 0
    let hi = c
    for (let i = 0; i < 24; i++) {
      const mid = (lo + hi) / 2
      if (inGamut(oklchToLinear({ l, c: mid, h: color.h }))) lo = mid
      else hi = mid
    }
    c = lo
  }
  const rgb = oklchToLinear({ l, c, h: color.h })
  return `#${rgb
    .map((v) => Math.round(Math.min(Math.max(toGamma(Math.min(Math.max(v, 0), 1)), 0), 1) * 255))
    .map((v) => v.toString(16).padStart(2, '0'))
    .join('')}`
}

/** WCAG 的相对亮度。 */
function luminance(hex: string): number {
  const [r, g, b] = hexToRgb(hex).map(toLinear) as Rgb
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

/** 两个颜色的对比度（WCAG 2，1–21）。 */
export function contrast(a: string, b: string): number {
  const la = luminance(a)
  const lb = luminance(b)
  return (Math.max(la, lb) + 0.05) / (Math.min(la, lb) + 0.05)
}

// ───────────────────────── 预设 ─────────────────────────

/** 「粉」：手调好的那一套，和改之前的 tokens.css 逐个相同。 */
const PINK: Palette = {
  light: {
    bg: '#faf8fa',
    side: '#f3eff3',
    surf: '#ffffff',
    line: '#e7e1e7',
    line2: '#d6ced6',
    ink: '#1e1a1f',
    ink2: '#5f5862',
    ink3: '#6e6672',
    brand: '#f5d1f1',
    brandhov: '#edbbe8',
    brandink: '#5b2157',
    sel: '#fbeaf9',
    acc: '#9a3c92',
    mark: '#b04aa6',
    track: '#efe9ef',
    hover: '#f1ecf1',
    scrim: 'rgb(30 26 31 / 0.32)',
    'overlay-shadow': '0 12px 28px -12px rgb(30 26 31 / 0.28), 0 2px 6px -2px rgb(30 26 31 / 0.1)',
  },
  dark: {
    bg: '#151216',
    side: '#19151a',
    surf: '#1c181d',
    line: '#2e2830',
    line2: '#40373f',
    ink: '#efeaf0',
    ink2: '#b9b0bc',
    ink3: '#978e9b',
    brand: '#f5d1f1',
    brandhov: '#fbe3f8',
    brandink: '#3a1237',
    sel: '#33212f',
    acc: '#edb3e7',
    mark: '#cf6ac4',
    track: '#2a242b',
    hover: '#241f25',
    scrim: 'rgb(0 0 0 / 0.5)',
    'overlay-shadow': '0 16px 32px -12px rgb(0 0 0 / 0.6), 0 2px 8px -2px rgb(0 0 0 / 0.4)',
  },
}

/** 「粉」里主色（--mark，亮色）的彩度：别的令牌的彩度按它折算。 */
const KEY_CHROMA = hexToOklch(PINK.light.mark).c

/** 预设：按颜色命名；color 是代表色（色块上画的、存进 accent 的就是它）。 */
export type AccentPreset = { id: string; name: string; color: string }

/** 代表色和「粉」的 --mark 同一个明度，色相、彩度各取各的（放不进 sRGB 的降彩度）。 */
const presetColor = (h: number, c: number) => oklchToHex({ l: hexToOklch(PINK.light.mark).l, c, h })

export const DEFAULT_PRESET_ID = 'indigo'

export const ACCENT_PRESETS: readonly AccentPreset[] = [
  { id: 'indigo', name: '靛蓝', color: presetColor(276, 0.17) },
  { id: 'blue', name: '蓝', color: presetColor(252, 0.15) },
  { id: 'cyan', name: '青', color: presetColor(212, 0.11) },
  { id: 'green', name: '绿', color: presetColor(150, 0.14) },
  { id: 'orange', name: '橙', color: presetColor(48, 0.16) },
  { id: 'red', name: '红', color: presetColor(25, 0.17) },
  { id: 'pink', name: '粉', color: PINK.light.mark },
  { id: 'purple', name: '紫', color: presetColor(302, 0.17) },
  { id: 'graphite', name: '石墨', color: presetColor(260, 0.012) },
]

export function presetById(id: string): AccentPreset | undefined {
  return ACCENT_PRESETS.find((p) => p.id === id)
}

/** 存的 accent 是哪个预设（"" 是默认的那一个）；自定义的颜色为 undefined。 */
export function presetOf(accent: string): AccentPreset | undefined {
  if (accent === '') return presetById(DEFAULT_PRESET_ID)
  return ACCENT_PRESETS.find((p) => p.color === accent)
}

/** 审计、提示里的说法：默认、预设的名字，或者自定义的 #rrggbb。 */
export function accentLabel(accent: string): string {
  if (accent === '') return '默认'
  return ACCENT_PRESETS.find((p) => p.color === accent)?.name ?? accent
}

// ───────────────────────── 生成 ─────────────────────────

/** 正文三档对比度的下限：不能比「粉」差（对 --surf、--bg、--side）。 */
function inkFloor(set: TokenSet, ink: 'ink' | 'ink2' | 'ink3', against: 'surf' | 'bg' | 'side'): number {
  return contrast(set[ink], set[against])
}

const INKS = ['ink', 'ink2', 'ink3'] as const
const GROUNDS = ['surf', 'bg', 'side'] as const

/** 中性色（底、线、字）：只带一点所选的色相，彩度按「粉」折算，不超过「粉」。 */
const NEUTRALS = ['bg', 'side', 'surf', 'line', 'line2', 'ink', 'ink2', 'ink3', 'track', 'hover'] as const

/**
 * 按明度一步步调一个颜色，直到满足 ok（亮色里往暗调、暗色里往亮调，看 step 的正负）；到头了还不行就用最极端的那个。
 */
function adjust(base: Oklch, step: number, ok: (hex: string) => boolean): string {
  let color = { ...base }
  let hex = oklchToHex(color)
  for (let i = 0; i < 100 && !ok(hex); i++) {
    color = { ...color, l: Math.min(Math.max(color.l + step, 0), 1) }
    hex = oklchToHex(color)
    if (color.l === 0 || color.l === 1) break
  }
  return hex
}

function rgbOf(hex: string): string {
  const [r, g, b] = hexToRgb(hex).map((v) => Math.round(v * 255))
  return `${r} ${g} ${b}`
}

function generateSet(mode: 'light' | 'dark', hue: number, factor: number, neutralFactor: number): TokenSet {
  const pink = PINK[mode]
  const out = {} as TokenSet
  const tone = (token: AccentToken, f: number) => {
    const t = hexToOklch(pink[token])
    return { l: t.l, c: t.c * f, h: hue }
  }
  for (const token of NEUTRALS) out[token] = oklchToHex(tone(token, neutralFactor))
  if (mode === 'light') out.surf = '#ffffff'
  for (const token of ['brand', 'brandhov', 'sel'] as const) out[token] = oklchToHex(tone(token, factor))

  const darkening = mode === 'light' ? -0.01 : 0.01
  // 正文：不比「粉」差
  for (const ink of INKS) {
    out[ink] = adjust(tone(ink, neutralFactor), darkening, (hex) => GROUNDS.every((g) => contrast(hex, out[g]) >= inkFloor(pink, ink, g)))
  }
  // 链接、焦点框：对 --surf、--bg 至少 4.5
  out.acc = adjust(tone('acc', factor), darkening, (hex) => contrast(hex, out.surf) >= 4.5 && contrast(hex, out.bg) >= 4.5)
  // 图表、标记：对 --surf 至少 3
  out.mark = adjust(tone('mark', factor), darkening, (hex) => contrast(hex, out.surf) >= 3)
  // 主色块上的字：对 --brand 至少 4.5（两种模式里都是浅底深字）
  out.brandink = adjust(tone('brandink', factor), -0.01, (hex) => contrast(hex, out.brand) >= 4.5)

  if (mode === 'light') {
    const ink = rgbOf(out.ink)
    out.scrim = `rgb(${ink} / 0.32)`
    out['overlay-shadow'] = `0 12px 28px -12px rgb(${ink} / 0.28), 0 2px 6px -2px rgb(${ink} / 0.1)`
  } else {
    out.scrim = pink.scrim
    out['overlay-shadow'] = pink['overlay-shadow']
  }
  return out
}

/** 从一个颜色生成整套亮色、暗色的取值（极端的颜色——接近白、接近黑、灰——也给出能用的结果）。 */
export function generatePalette(hex: string): Palette {
  const { c, h } = hexToOklch(normalizeHex(hex) ?? '#808080')
  // 彩度按「粉」的主色折算：灰的几乎不带色，太艳的封顶（放不进 sRGB 的再由换算降下来）
  const factor = Math.min(c / KEY_CHROMA, 1.3)
  const neutralFactor = Math.min(factor, 1)
  return { light: generateSet('light', h, factor, neutralFactor), dark: generateSet('dark', h, factor, neutralFactor) }
}

/** accent（"" 或 #rrggbb）对应的整套取值：默认、预设（「粉」用手调的那一套）、或者生成的。 */
export function paletteFor(accent: string): Palette {
  const hex = accent === '' ? (presetById(DEFAULT_PRESET_ID)?.color ?? '') : normalizeHex(accent)
  if (hex === null) return paletteFor('')
  if (hex === PINK.light.mark) return PINK
  return generatePalette(hex)
}

// ───────────────────────── 写到页面上 ─────────────────────────

/**
 * 盖在 tokens.css 上的样式：亮色写在 html:root、暗色写在 html:root.dark（比 tokens.css 的 :root 和暗色那一段都更具体，
 * 不管样式表的先后）。public/theme.js 首帧之前从缓存里拼的是同一个样子。
 */
export function accentCss(palette: Palette): string {
  return `html:root{${declarations(palette.light)}}html:root.dark{${declarations(palette.dark)}}`
}

function declarations(set: TokenSet): string {
  return ACCENT_TOKENS.map((t) => `--${t}:${set[t]}`).join(';')
}

/** 本地存储里的缓存：public/theme.js 读它（格式改了要一起改，版本号跟着加）。 */
export const ACCENT_CACHE_KEY = 'arris-accent'
export const ACCENT_CACHE_VERSION = 1

export type AccentCache = { v: number; accent: string; light: TokenSet; dark: TokenSet }

export function accentCache(accent: string, palette: Palette): AccentCache {
  return { v: ACCENT_CACHE_VERSION, accent, light: palette.light, dark: palette.dark }
}
