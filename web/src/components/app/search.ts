/*
 * 列表、表格上方的即时搜索（components/app/search-box.tsx）的匹配规则（纯函数，node --test 直接加载）：
 * 全角数字换成半角、去掉空白（复制来的作品 ID 常带空格）、不分大小写，任何一个字段包含就算匹配。
 */

export function normalizeQuery(q: string): string {
  return q
    .replace(/[０-９]/g, (d) => String.fromCharCode(d.charCodeAt(0) - 0xfee0))
    .replace(/\s+/g, '')
    .toLowerCase()
}

/** 搜索词（空的算都匹配）是否出现在某一个字段里。 */
export function matchesQuery(query: string, ...fields: readonly (string | null | undefined)[]): boolean {
  const q = normalizeQuery(query)
  if (q === '') return true
  return fields.some((f) => f !== null && f !== undefined && normalizeQuery(f).includes(q))
}
