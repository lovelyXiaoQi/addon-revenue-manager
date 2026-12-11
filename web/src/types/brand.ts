/** GET /api/brand（要登录，受限会话也能取）：团队名称和图标的版本。 */
export type Brand = {
  /** 团队名称；没设过时是空字符串（界面上显示「组件管理平台」）。 */
  name: string
  /** 上传过图标时是 12 位十六进制（规范化 PNG 的 SHA-256 前 12 位）；没传过是 "default"（内置的默认图标）。 */
  icon_version: string
  /** 界面主色：没设过是 ""（默认的那一套），否则是小写的 "#rrggbb"（见 lib/accent.ts）。后端还没给时没有这个键（当 ""）。 */
  accent?: string
}
