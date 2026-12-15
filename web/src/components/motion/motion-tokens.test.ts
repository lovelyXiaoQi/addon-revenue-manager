import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'
import { describe, test } from 'node:test'

import { DURATION_MS, EASE_ENTER, EASE_EXIT } from './tokens.ts'

const read = (path: string) => readFileSync(new URL(path, import.meta.url), 'utf8')

/** tokens.css 里亮色（:root 开头到 @variant dark）一段的 --名字: 值。 */
function lightTokens(): Map<string, string> {
  const css = read('../../styles/tokens.css')
  const light = css.slice(0, css.indexOf('@variant dark'))
  return new Map([...light.matchAll(/--([a-z0-9-]+):\s*([^;]+);/g)].map((m) => [m[1] ?? '', (m[2] ?? '').trim()]))
}

const ms = (value: string | undefined) => {
  const m = /^(\d+)ms$/.exec(value ?? '')
  return m ? Number(m[1]) : Number.NaN
}

const bezier = (value: string | undefined) => {
  const m = /^cubic-bezier\(([^)]+)\)$/.exec(value ?? '')
  return m ? (m[1] ?? '').split(',').map((n) => Number(n.trim())) : []
}

describe('动效令牌', () => {
  const tokens = lightTokens()

  test('CSS 的 --dur-* 和 Motion 用的 DURATION_MS 一致', () => {
    const css = Object.fromEntries([...tokens].filter(([name]) => name.startsWith('dur-')).map(([name, value]) => [name.slice(4), ms(value)]))
    assert.deepEqual(css, { ...DURATION_MS })
  })

  test('缓动：进场减速、退场加速，两边一致', () => {
    assert.deepEqual(bezier(tokens.get('ease-enter')), [...EASE_ENTER])
    assert.deepEqual(bezier(tokens.get('ease-exit')), [...EASE_EXIT])
  })

  test('时长：弹层进出和折叠 150、对话框换步 200（和改之前的弹层一致），整行高亮 800、数字提示 600', () => {
    assert.equal(DURATION_MS.fast, 150)
    assert.equal(DURATION_MS.base, 200)
    assert.equal(DURATION_MS.quick, 100)
    assert.equal(DURATION_MS.highlight, 800)
    assert.equal(DURATION_MS.flash, 600)
  })

  test('暗色不另写时长和缓动（亮暗共用）', () => {
    const css = read('../../styles/tokens.css')
    const dark = css.slice(css.indexOf('@variant dark'))
    assert.doesNotMatch(dark, /--(dur|ease)-/)
  })
})

describe('CSS 动效用令牌', () => {
  const css = read('../../styles/motion.css')

  test('整行高亮从 --sel 渐隐、--dur-highlight；数字提示从 --flash 渐隐、--dur-flash', () => {
    assert.match(css, /@keyframes motion-highlight\s*\{\s*from\s*\{\s*background-color:\s*var\(--sel\);/)
    assert.match(css, /@keyframes motion-flash\s*\{\s*from\s*\{\s*background-color:\s*var\(--flash\);/)
    assert.match(css, /@utility motion-highlight\s*\{\s*animation:\s*motion-highlight var\(--dur-highlight\) var\(--ease-exit\) 1;/)
    assert.match(css, /@utility motion-flash\s*\{\s*animation:\s*motion-flash var\(--dur-flash\) var\(--ease-exit\) 1;/)
  })

  test('<details> 的展开收起 --dur-fast', () => {
    assert.match(css, /block-size var\(--dur-fast\) var\(--ease-enter\)/)
  })

  test('base.css 的全局规则：减少动态效果时 CSS 动画、过渡压到 0.01ms，* 匹配不到的伪元素（进度条、<details> 内容区）各列一条', () => {
    const base = read('../../styles/base.css')
    const reduce = base.slice(base.indexOf('@media (prefers-reduced-motion: reduce)'))
    assert.match(reduce, /^@media \(prefers-reduced-motion: reduce\)\s*\{\s*\*,\s*::before,\s*::after\s*\{\s*animation-duration: 0\.01ms !important;/)
    for (const pseudo of ['::-webkit-progress-value', '::-moz-progress-bar', '::details-content']) {
      // 单独一条（和别的伪元素写在一个列表里，不认识前缀的浏览器会整条丢掉）
      assert.match(reduce, new RegExp(`\\n\\s*${pseudo}\\s*\\{\\s*(animation-duration: 0\\.01ms !important;\\s*)?transition-duration: 0\\.01ms !important;`), pseudo)
    }
  })

  test('没写时长的过渡（transition-colors 这类）接到 --dur-fast', () => {
    assert.match(read('../../styles/theme.css'), /--default-transition-duration: var\(--dur-fast\);/)
  })

  test('components/ui 里的过渡都用令牌，不写死毫秒数', () => {
    const dir = new URL('../ui/', import.meta.url)
    for (const name of readdirSync(dir).filter((f) => f.endsWith('.tsx') || f.endsWith('.ts'))) {
      const source = readFileSync(new URL(name, dir), 'utf8')
      assert.doesNotMatch(source, /(?<![\w-])(duration-\d+|ease-(out|in|in-out))(?![\w-])/, name)
    }
  })
})

describe('Motion 只在 components/motion 里引', () => {
  const src = new URL('../../', import.meta.url)
  const files = (readdirSync(src, { recursive: true }) as string[]).filter((f) => /\.(ts|tsx)$/.test(f) && !f.endsWith('.test.ts'))
  const importing = (pkg: string) =>
    files.filter((f) => new RegExp(`from '${pkg}'`).test(readFileSync(new URL(f.replaceAll('\\', '/'), src), 'utf8'))).map((f) => f.replaceAll('\\', '/'))

  test('motion/react 只在 scope、list、features 三处；motion/react-mini 只在 dialog-step', () => {
    assert.deepEqual(importing('motion/react').toSorted(), ['components/motion/features.ts', 'components/motion/list.tsx', 'components/motion/scope.tsx'])
    assert.deepEqual(importing('motion/react-mini'), ['components/motion/dialog-step.tsx'])
  })

  test('MotionScope 里是 LazyMotion（strict）加 MotionConfig reducedMotion="user"；列表的 AnimatePresence、m 都在它里面', () => {
    const scope = read('./scope.tsx')
    assert.match(scope, /<LazyMotion features=\{loadFeatures\} strict>\s*<MotionConfig reducedMotion="user">\{children\}<\/MotionConfig>\s*<\/LazyMotion>/)
    const list = read('./list.tsx')
    assert.match(list, /<MotionScope>\s*<AnimatePresence initial=\{false\} custom=\{removed\}>/)
  })

  test('入口不引 Motion：应用根和 main 里没有 components/motion', () => {
    for (const f of ['app/app.tsx', 'main.tsx']) assert.doesNotMatch(read(`../../${f}`), /components\/motion|from 'motion/, f)
  })
})
