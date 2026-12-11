import type * as React from 'react'

/*
 * 整行可点（列表里一行就是一个对象：提交、结算期、成员、待处理事项）：行里放一个指向对象的链接（键盘 Tab 到它按回车打开；
 * 读屏读它），行上接 openRowLink：点行里别的地方等于点了这个链接。不再用盖满整行的 ::after——那样拖选不了数字和编号，
 * 一拖就成了拖链接。拖选文字（松手时会有一次 click）、点到行里别的按钮和链接、按着 Ctrl / ⌘ / Shift 时不跳。
 * 悬停、键盘聚焦时整行有底色和焦点框。
 *
 *   <TableRow className={ROW_LINK_ROW} onClick={openRowLink}>
 *     <TableCell><Link to="…" data-row-link className={ROW_LINK} draggable={false}>名称</Link></TableCell>
 *     <TableCell><Button>编辑</Button></TableCell>
 *   </TableRow>
 */

/** 行：手形光标；链接聚焦（键盘）时整行有底色和焦点框。 */
export const ROW_LINK_ROW =
  'cursor-pointer has-[[data-row-link]:focus-visible]:bg-hover has-[[data-row-link]:focus-visible]:outline-2 has-[[data-row-link]:focus-visible]:-outline-offset-2 has-[[data-row-link]:focus-visible]:outline-acc'

/** 行里那个链接（要同时带 data-row-link）：焦点框画在行上，它自己不画。 */
export const ROW_LINK = 'outline-none'

/** 行里别的按钮、链接（以前要浮在盖满整行的 ::after 上面；现在点它们本来就不会打开这一行，留着不碍事）。 */
export const ROW_LINK_ABOVE = 'relative'

/** 交互的元素：点到它们时不打开这一行。 */
const INTERACTIVE = 'a, button, input, select, textarea, label, summary, [role="button"], [role="menuitem"], [role="checkbox"]'

/** 行的 onClick：点行里别的地方等于点了行里那个链接（data-row-link）；在选字、点到别的交互元素、带修饰键时不跳。 */
export function openRowLink(event: React.MouseEvent<HTMLElement>) {
  if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  const target = event.target
  if (!(target instanceof Element) || target.closest(INTERACTIVE)) return
  if ((window.getSelection()?.toString() ?? '') !== '') return
  event.currentTarget.querySelector<HTMLAnchorElement>('a[data-row-link]')?.click()
}
