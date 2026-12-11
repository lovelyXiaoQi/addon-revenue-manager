import { ComponentsWorkbench } from './workbench'

/**
 * /components/:componentId：组件工作台，选中了一个组件（宽屏左边列表、右边详情，窄屏只有详情）。
 * 与 /components 导出的是同一个组件（见 components-page.tsx）。地址里的编号不合法、或接口回 404 时，
 * 详情那一栏显示「找不到这个组件」。
 */
export const ComponentDetailPage = ComponentsWorkbench
