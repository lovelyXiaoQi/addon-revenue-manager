/*
 * 命令面板里不涉及 React 的部分（node --test 直接加载）。
 */

/** 一个页面在命令面板里按什么搜：侧栏上的名字、地址，再加上关键词（旧叫法、页里的几块）。 */
export function pageSearchText(page: { label: string; href: string; keywords?: string }): string {
  return [page.label, page.href, page.keywords].filter(Boolean).join(' ')
}
