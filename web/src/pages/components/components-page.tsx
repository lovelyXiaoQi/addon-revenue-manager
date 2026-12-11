import { ComponentsWorkbench } from './workbench'

/**
 * /components：组件工作台，还没选组件（宽屏右边是提示，窄屏只有列表）。
 * 与 /components/:componentId 导出的是同一个组件：React 在两个路由之间切换时把它当成同一个，
 * 列表不会因为选中一个组件而重新挂载（滚动、焦点、搜索框都留着）。
 */
export const ComponentsPage = ComponentsWorkbench
