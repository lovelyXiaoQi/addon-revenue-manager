/*
 * 导出 CSV 时的防公式注入。规则与后端 internal/api/routes_flow.go 的 csvText 逐条一致（以后端为准，改了两边一起改）：
 * 第一个字符是 = + - @、全角的 ＝ ＋ － ＠，或者是空白的文本，前面加一个单引号，表格软件就只把它当文本。
 * 「空白」照 Go 的 unicode.IsSpace：制表、换行、竖制表、换页、回车、空格、U+0085、U+00A0，以及 U+1680、U+2000–U+200A、
 * U+2028、U+2029、U+202F、U+205F、U+3000（有的软件先去掉开头的空白再看第一个字符）。
 * 作品名来自网易、账号名和成员名由人填写，都不可信；数字列由程序生成，不经过这里。
 * 本文件没有运行时依赖，node --test 可以直接加载。
 */

const FORMULA_STARTS = new Set(['=', '+', '-', '@', '＝', '＋', '－', '＠'])

/** Go 的 unicode.IsSpace 认的码点（U+2000–U+200A 另外按区间判断）。比 JS 的 \s 多 U+0085，少 U+FEFF。 */
const GO_SPACES = new Set([0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x20, 0x85, 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000])

/** 一个码点是不是 Go 的 unicode.IsSpace 认的空白。 */
export function isGoSpaceCode(code: number): boolean {
  return GO_SPACES.has(code) || (code >= 0x2000 && code <= 0x200a)
}

/** 会被表格软件当成公式的文本前面加一个单引号；别的原样。只看第一个字符（按码点，同 Go 的 utf8.DecodeRuneInString）。 */
export function csvText(s: string): string {
  const code = s.codePointAt(0)
  if (code === undefined) return s
  return FORMULA_STARTS.has(String.fromCodePoint(code)) || isGoSpaceCode(code) ? `'${s}` : s
}

/** 以空白开头（Go 的 encoding/csv 会给这样的字段加引号）。 */
export function startsWithSpace(s: string): boolean {
  const code = s.codePointAt(0)
  return code !== undefined && isGoSpaceCode(code)
}
