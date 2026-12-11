import assert from 'node:assert/strict'
import { test } from 'node:test'

import { csvText, isGoSpaceCode, startsWithSpace } from './csv.ts'

/** 按码点写特殊空白，源文件里不放看不见的字符。 */
const ch = (code: number) => String.fromCodePoint(code)
const IDEOGRAPHIC_SPACE = ch(0x3000)
const NBSP = ch(0xa0)

// 用例照搬 internal/api/flow_test.go 的 TestCSVTextGuardsWidePrefixesAndLeadingSpace（第 14 条），一条不少。
test('与后端 csvText 相同：全角的 ＝＋－＠ 开头、空白开头的也加单引号；别的照旧', () => {
  const cases: [string, string][] = [
    ['＝HYPERLINK("http://evil.test")', '\'＝HYPERLINK("http://evil.test")'],
    ['＋1', "'＋1"],
    ['－1', "'－1"],
    ['＠SUM(1,2)', "'＠SUM(1,2)"],
    [' =1+1', "' =1+1"],
    ['\t=1+1', "'\t=1+1"],
    ['\r=1+1', "'\r=1+1"],
    ['\n=1+1', "'\n=1+1"],
    [`${IDEOGRAPHIC_SPACE}=1+1`, `'${IDEOGRAPHIC_SPACE}=1+1`],
    [`${NBSP}=1+1`, `'${NBSP}=1+1`],
    ['=1', "'=1"],
    ['齿轮工坊', '齿轮工坊'],
    ['账号 1', '账号 1'],
    ['1=1', '1=1'],
    ['', ''],
  ]
  for (const [input, want] of cases) assert.equal(csvText(input), want, JSON.stringify(input))
})

test('半角的 = + - @ 照旧；只看第一个字符', () => {
  assert.equal(csvText('+1'), "'+1")
  assert.equal(csvText('-x'), "'-x")
  assert.equal(csvText('@who'), "'@who")
  assert.equal(csvText('a=1'), 'a=1')
  assert.equal(csvText('🌸=1'), '🌸=1')
})

test('空白按 Go 的 unicode.IsSpace：有 U+0085，没有 U+FEFF、U+200B', () => {
  const spaces = [0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x20, 0x85, 0xa0, 0x1680, 0x2000, 0x2005, 0x200a, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000]
  for (const code of spaces) assert.ok(isGoSpaceCode(code), `U+${code.toString(16)}`)
  for (const code of [0xfeff, 0x200b, 0x61, 0x1fff, 0x200c]) assert.ok(!isGoSpaceCode(code), `U+${code.toString(16)}`)
  assert.equal(csvText(`${ch(0x85)}x`), `'${ch(0x85)}x`)
  assert.equal(csvText(`${ch(0xfeff)}x`), `${ch(0xfeff)}x`)
  assert.equal(startsWithSpace(' x'), true)
  assert.equal(startsWithSpace('x '), false)
  assert.equal(startsWithSpace(''), false)
})
