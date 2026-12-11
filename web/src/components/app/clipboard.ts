import { runCopy } from '@/lib/clipboard'

/*
 * 平台里所有的「复制」都走这里（规则见 lib/clipboard.ts）：剪贴板接口 → 旧办法（execCommand）→ 在按钮旁边放好选中的文字等人
 * 自己复制（components/app/manual-copy.tsx，挂在应用根上）。内容只在浏览器里，不进存储、不打日志。
 */

/** 按钮在对话框、抽屉、浮层里时，临时的文本框和要人自己复制的那一块都放进同一个弹层：弹层外面的东西拿不到焦点。 */
const LAYERS = '[data-slot="dialog-content"], [data-slot="sheet-content"], [data-slot="popover-content"]'

export function copyLayer(anchor: Element | null): HTMLElement {
  return anchor?.closest<HTMLElement>(LAYERS) ?? document.body
}

/** 旧办法：临时放一个只读文本框，选中、execCommand('copy')，用完拿掉，焦点还给原来的地方。真的选中了、复制了才算成。 */
function legacyCopy(text: string, layer: HTMLElement): boolean {
  const before = document.activeElement instanceof HTMLElement ? document.activeElement : null
  const area = document.createElement('textarea')
  area.value = text
  area.readOnly = true
  area.setAttribute('aria-hidden', 'true')
  area.tabIndex = -1
  Object.assign(area.style, { position: 'fixed', top: '0', left: '0', width: '1px', height: '1px', opacity: '0', fontSize: '16px' })
  layer.append(area)
  let copied = false
  try {
    area.focus({ preventScroll: true })
    area.select()
    area.setSelectionRange(0, text.length)
    copied = document.activeElement === area && document.execCommand('copy')
  } catch {
    copied = false
  } finally {
    area.remove()
    before?.focus({ preventScroll: true })
  }
  return copied
}

// ───────────────────────── 要人自己复制的那一块（manual-copy.tsx 读）─────────────────────────

export type ManualCopy = { id: number; text: string; anchor: HTMLElement | null }

let manual: ManualCopy | null = null
let seq = 0
const listeners = new Set<() => void>()
const emit = () => {
  for (const listener of listeners) listener()
}

export function subscribeManualCopy(listener: () => void): () => void {
  listeners.add(listener)
  return () => listeners.delete(listener)
}

export function manualCopySnapshot(): ManualCopy | null {
  return manual
}

/** 收起要人自己复制的那一块，连同里面的文字（复制了、Esc、点到别处、所在的弹层或按钮不在文档里了）。 */
export function dismissManualCopy(): void {
  if (manual === null) return
  manual = null
  emit()
}

/**
 * 复制一段文字。anchor 是按下的那个按钮（复制不了时文字放在它旁边）。返回 true：已经在剪贴板里了（调用方照常提示「已复制」）；
 * false：复制不了，文字已经在按钮旁边选中、写着按 Ctrl/⌘+C，调用方不用再提示。
 */
export async function copyText(text: string, anchor: HTMLElement | null): Promise<boolean> {
  const layer = copyLayer(anchor)
  // 不是安全上下文时浏览器根本不给 navigator.clipboard（类型上它总在）
  const clipboard = (navigator as { clipboard?: Clipboard }).clipboard
  const outcome = await runCopy(text, { secure: window.isSecureContext, clipboard, legacy: (value) => legacyCopy(value, layer) })
  if (outcome !== 'manual') return true
  manual = { id: ++seq, text, anchor }
  emit()
  return false
}
