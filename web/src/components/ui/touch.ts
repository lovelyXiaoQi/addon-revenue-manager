/*
 * 触屏（pointer: coarse）上可点的东西命中区至少 44（全站界面规范第 2 节、WCAG 2.5.8）：样子不变，透明的 ::after 往外扩。
 * 规则写在 styles/base.css 的 .touch-target（和手写的 <button>、表格里的链接、下拉框的触发框用同一套）：上下扩到 44；左右
 * 扩到 44，但紧挨着另一个可点目标的那一侧不往外扩，两个命中区不重叠，免得点错。
 */
export const TOUCH_TARGET = 'touch-target'
