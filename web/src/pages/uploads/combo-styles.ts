/** 可输入筛选的下拉（modAPI 版本、主包、前置组件）共用的样子。 */
export const comboField =
  'flex h-8 w-full min-w-0 items-center gap-1 rounded-md border border-line2 bg-surf pr-1 pl-2.5 text-base text-ink transition-colors duration-(--dur-fast) hover:border-ink3 focus-within:border-acc focus-within:outline-1 focus-within:outline-offset-0 focus-within:outline-acc data-[invalid=true]:border-bad'
export const comboPopup =
  'max-h-[min(var(--available-height),18rem)] w-(--anchor-width) max-w-(--available-width) overflow-y-auto overscroll-contain rounded-lg border border-line2 bg-surf p-1 text-ink shadow-overlay outline-none'
export const comboItem = 'grid min-h-8 cursor-default grid-cols-[1rem_1fr] items-center gap-2 rounded-md px-2 py-1 text-base outline-none select-none data-highlighted:bg-hover data-selected:font-medium'
