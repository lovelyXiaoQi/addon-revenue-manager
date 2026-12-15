/*
 * 「读取××失败（代号）」的写法（纯函数，node --test 直接加载）。××以字母、数字开头或结尾时和汉字之间空一格（「读取 QQ 绑定失败」）。
 */

const LATIN = /[A-Za-z0-9]/

export function readFailedText(what: string, code: string | null): string {
  const head = LATIN.test(what.at(0) ?? '') ? ' ' : ''
  const tail = LATIN.test(what.at(-1) ?? '') ? ' ' : ''
  return `读取${head}${what}${tail}失败${code ? `（${code}）` : ''}`
}
