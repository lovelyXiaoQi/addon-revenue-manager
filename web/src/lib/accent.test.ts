import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { describe, test } from 'node:test'

import {
  ACCENT_PRESETS,
  ACCENT_TOKENS,
  DEFAULT_PRESET_ID,
  accentCss,
  accentLabel,
  contrast,
  generatePalette,
  hexToOklch,
  normalizeHex,
  oklchToHex,
  paletteFor,
  presetOf,
  type Palette,
  type TokenSet,
} from './accent.ts'

/** 改之前 tokens.css 里的取值（「粉」要和它逐个相同）。 */
const OLD_TOKENS: Palette = {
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
    // 暗色里没有单独写 --brand：沿用亮色的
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

/** 说明里要求的对比度（亮色、暗色都要）；正文三档不比「粉」差。 */
function problems(p: Palette): string[] {
  const out: string[] = []
  for (const mode of ['light', 'dark'] as const) {
    const s = p[mode]
    const old = OLD_TOKENS[mode]
    const need = (ok: boolean, what: string) => {
      if (!ok) out.push(`${mode} ${what}`)
    }
    need(contrast(s.acc, s.surf) >= 4.5, `acc/surf ${contrast(s.acc, s.surf).toFixed(2)}`)
    need(contrast(s.acc, s.bg) >= 4.5, `acc/bg ${contrast(s.acc, s.bg).toFixed(2)}`)
    need(contrast(s.brandink, s.brand) >= 4.5, `brandink/brand ${contrast(s.brandink, s.brand).toFixed(2)}`)
    need(contrast(s.mark, s.surf) >= 3, `mark/surf ${contrast(s.mark, s.surf).toFixed(2)}`)
    for (const ink of ['ink', 'ink2', 'ink3'] as const) {
      for (const ground of ['surf', 'bg', 'side'] as const) {
        need(contrast(s[ink], s[ground]) >= contrast(old[ink], old[ground]) - 1e-9, `${ink}/${ground}`)
      }
    }
  }
  return out
}

/** tokens.css 里亮色（:root）、暗色（@variant dark）两段的取值；暗色没写的沿用亮色。 */
function tokensCss(): Palette {
  const css = readFileSync(new URL('../styles/tokens.css', import.meta.url), 'utf8')
  const darkStart = css.indexOf('@variant dark')
  const light = declared(css.slice(0, darkStart)) as TokenSet
  return { light, dark: { ...light, ...declared(css.slice(darkStart)) } }
}

function declared(text: string): Partial<TokenSet> {
  const out: Partial<TokenSet> = {}
  for (const m of text.matchAll(/--([a-z0-9-]+):\s*([^;]+);/g)) {
    if ((ACCENT_TOKENS as readonly string[]).includes(m[1] ?? '')) out[m[1] as keyof TokenSet] = (m[2] ?? '').trim()
  }
  return out
}

describe('预设', () => {
  test('「粉」和改之前的 tokens.css 逐个相同（亮色、暗色）', () => {
    assert.deepEqual(paletteFor('#b04aa6'), OLD_TOKENS)
    assert.equal(presetOf('#b04aa6')?.name, '粉')
  })

  test('没设过用默认的那一套（不是粉），tokens.css 写的就是它（登录页也用它）', () => {
    const preset = presetOf('')
    assert.equal(preset?.id, DEFAULT_PRESET_ID)
    assert.notEqual(preset?.name, '粉')
    assert.deepEqual(paletteFor(''), paletteFor(preset?.color ?? ''))
    assert.deepEqual(tokensCss(), paletteFor(''))
  })

  test('至少 8 套，按颜色命名，代表色互不相同，每套都满足对比度', () => {
    assert.ok(ACCENT_PRESETS.length >= 8)
    assert.equal(new Set(ACCENT_PRESETS.map((p) => p.color)).size, ACCENT_PRESETS.length)
    for (const preset of ACCENT_PRESETS) {
      assert.equal(normalizeHex(preset.color), preset.color)
      assert.deepEqual(problems(paletteFor(preset.color)), [], preset.name)
    }
  })

  test('说法：默认、预设的名字、自定义的颜色', () => {
    assert.equal(accentLabel(''), '默认')
    assert.equal(accentLabel('#b04aa6'), '粉')
    assert.equal(accentLabel('#123456'), '#123456')
  })
})

describe('自定义颜色', () => {
  test('色相 0–359 × 几种明度和彩度：生成的都满足对比度', () => {
    const bad: string[] = []
    for (let h = 0; h < 360; h++) {
      for (const l of [0.15, 0.45, 0.7, 0.95]) {
        for (const c of [0, 0.04, 0.12, 0.3]) {
          const hex = oklchToHex({ l, c, h })
          const found = problems(generatePalette(hex))
          if (found.length > 0) bad.push(`${hex}（h ${h}, l ${l}, c ${c}）：${found.join('、')}`)
        }
      }
    }
    assert.deepEqual(bad.slice(0, 5), [])
  })

  test('极端的颜色：接近白、接近黑、灰、纯色都能用', () => {
    for (const hex of ['#ffffff', '#000000', '#808080', '#fefefe', '#010101', '#ff0000', '#00ff00', '#0000ff', '#ffff00', '#00ffff', '#ff00ff']) {
      const p = generatePalette(hex)
      for (const set of [p.light, p.dark]) for (const t of ACCENT_TOKENS) assert.ok(set[t].length > 0, `${hex} ${t}`)
      assert.deepEqual(problems(p), [], hex)
    }
  })

  test('色相跟着所选的颜色走', () => {
    const p = generatePalette('#2e7d32')
    assert.ok(Math.abs(hexToOklch(p.light.mark).h - hexToOklch('#2e7d32').h) < 8)
  })

  test('格式不对的当默认', () => {
    assert.deepEqual(paletteFor('#abc'), paletteFor(''))
    assert.deepEqual(paletteFor('blue'), paletteFor(''))
    assert.equal(normalizeHex(' #ABCDEF '), '#abcdef')
    assert.equal(normalizeHex('abcdef'), null)
  })
})

describe('写到页面上', () => {
  test('亮色写在 html:root，暗色写在 html:root.dark，令牌一个不少', () => {
    const css = accentCss(paletteFor('#b04aa6'))
    assert.ok(css.startsWith('html:root{--bg:#faf8fa;'))
    assert.ok(css.includes('}html:root.dark{--bg:#151216;'))
    for (const t of ACCENT_TOKENS) assert.equal(css.split(`--${t}:`).length - 1, 2, t)
  })
})
