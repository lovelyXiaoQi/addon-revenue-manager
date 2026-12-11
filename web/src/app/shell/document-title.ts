import { createContext, use, useEffect } from 'react'

/** 外壳给详情页的：报上这一页的对象名（null 时用路由的标题）。 */
export const DocumentTitleContext = createContext<(text: string | null) => void>(() => {})

/**
 * 详情页让浏览器标签的标题带上对象名（开几个标签页时分得出来）：标签标题是「页面 · 团队名称」（lib/brand 的 tabTitle），
 * text 是「· 团队名称」前面的那一段，例如「2026-11 结算期」「齿轮工坊 · 组件」；离开这一页时回到路由的标题。
 */
export function useDocumentTitle(text: string | null): void {
  const set = use(DocumentTitleContext)
  useEffect(() => {
    if (text === null) return undefined
    set(text)
    return () => set(null)
  }, [set, text])
}
