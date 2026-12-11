/*
 * 复制到剪贴板的规则（纯函数，node --test 直接加载；接到页面上的是 components/app/clipboard.ts）：
 *
 * 1. 剪贴板接口（navigator.clipboard）能用就用：只在安全上下文里有（HTTPS、本机地址）；被拒绝（没有焦点、没有权限）算失败。
 * 2. 不能用或失败：退回旧办法，临时放一个文本框选中、document.execCommand('copy')。`arris local --lan` 用局域网 IP 走 http
 *    时就是这一路。
 * 3. 还是不行：把要复制的文字放在按钮旁边、选中，提示一句按 Ctrl/⌘+C（触屏上长按复制）。
 */

/** 一次复制用到的环境：调用方给（页面上是真的浏览器，测试里是假的）。 */
export type CopyEnv = {
  /** window.isSecureContext。 */
  secure: boolean
  /** navigator.clipboard；不是安全上下文时浏览器不提供。 */
  clipboard: { writeText: (text: string) => Promise<void> } | undefined
  /** 旧办法：成了返回 true。 */
  legacy: (text: string) => boolean
}

/** 走的哪一路：clipboard、legacy 都是已经复制好了；manual 是要人自己复制。 */
export type CopyOutcome = 'clipboard' | 'legacy' | 'manual'

export async function runCopy(text: string, env: CopyEnv): Promise<CopyOutcome> {
  if (env.secure && env.clipboard) {
    try {
      await env.clipboard.writeText(text)
      return 'clipboard'
    } catch {
      // 被拒绝：试旧办法
    }
  }
  try {
    if (env.legacy(text)) return 'legacy'
  } catch {
    // 旧办法也会抛（例如浏览器已经拿掉了 execCommand）：交给人自己复制
  }
  return 'manual'
}

/** 要人自己复制时的那一句：苹果的系统写 ⌘C，别的写 Ctrl+C；触屏上长按。 */
export function manualCopyHint(userAgent: string, coarse: boolean): string {
  if (coarse) return '长按复制'
  return /Mac|iPhone|iPad/.test(userAgent) ? '按 ⌘C 复制' : '按 Ctrl+C 复制'
}

/** 放文字的框几行高：有几行就几行，最多 8 行（再多就在框里滚）。 */
export function manualCopyRows(text: string): number {
  return Math.min(Math.max(text.split('\n').length, 1), 8)
}

export type Rect = { left: number; top: number; width: number; height: number }

/** 夹在 min–max 之间；max 比 min 还小（容器比框还窄）时取 min。 */
const clamp = (value: number, min: number, max: number) => Math.min(Math.max(value, min), Math.max(min, max))

/**
 * 放文字的那一块摆在哪（相对于容器：页面上是可见区域，对话框里是对话框本身）：在按钮下面、左边对齐；下面放不下就放到按钮上面；
 * 左右、上下都不出容器（四周留 margin）。
 */
export function placeManualCopy(anchor: Rect, container: Rect, box: { width: number; height: number }, gap = 6, margin = 8): { left: number; top: number } {
  const x = anchor.left - container.left
  const below = anchor.top - container.top + anchor.height + gap
  const above = anchor.top - container.top - gap - box.height
  const fitsBelow = below + box.height <= container.height - margin
  const top = fitsBelow || above < margin ? below : above
  return {
    left: clamp(x, margin, container.width - box.width - margin),
    top: clamp(top, margin, container.height - box.height - margin),
  }
}
