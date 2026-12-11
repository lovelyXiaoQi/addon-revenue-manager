import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { manualCopyHint, manualCopyRows, placeManualCopy, runCopy, type CopyEnv } from './clipboard.ts'

/** 假的环境：记下走过哪几步。 */
function env(over: { secure?: boolean; clipboard?: 'ok' | 'reject' | 'none'; legacy?: 'ok' | 'fail' | 'throw' } = {}) {
  const calls: string[] = []
  const mode = over.clipboard ?? 'ok'
  const value: CopyEnv = {
    secure: over.secure ?? true,
    clipboard:
      mode === 'none'
        ? undefined
        : {
            writeText: async (text) => {
              calls.push(`clipboard:${text}`)
              if (mode === 'reject') throw new Error('NotAllowedError')
            },
          },
    legacy: (text) => {
      calls.push(`legacy:${text}`)
      if (over.legacy === 'throw') throw new Error('execCommand gone')
      return over.legacy !== 'fail'
    },
  }
  return { value, calls }
}

describe('复制走哪一路', () => {
  test('安全上下文、剪贴板接口能用：只用它', async () => {
    const e = env()
    assert.equal(await runCopy('abc', e.value), 'clipboard')
    assert.deepEqual(e.calls, ['clipboard:abc'])
  })

  test('不是安全上下文（局域网 IP 走 http）：浏览器不给剪贴板接口，退回旧办法', async () => {
    const none = env({ secure: false, clipboard: 'none' })
    assert.equal(await runCopy('abc', none.value), 'legacy')
    assert.deepEqual(none.calls, ['legacy:abc'])
    // 给了也不在不安全的页面上用
    const given = env({ secure: false })
    assert.equal(await runCopy('abc', given.value), 'legacy')
    assert.deepEqual(given.calls, ['legacy:abc'])
  })

  test('剪贴板接口被拒绝：退回旧办法', async () => {
    const e = env({ clipboard: 'reject' })
    assert.equal(await runCopy('abc', e.value), 'legacy')
    assert.deepEqual(e.calls, ['clipboard:abc', 'legacy:abc'])
  })

  test('旧办法也不行（返回 false、抛错）：要人自己复制', async () => {
    assert.equal(await runCopy('abc', env({ secure: false, clipboard: 'none', legacy: 'fail' }).value), 'manual')
    assert.equal(await runCopy('abc', env({ clipboard: 'reject', legacy: 'throw' }).value), 'manual')
  })
})

describe('要人自己复制的时候', () => {
  test('提示一句：苹果写 ⌘C，别的 Ctrl+C，触屏长按', () => {
    assert.equal(manualCopyHint('Mozilla/5.0 (Windows NT 10.0; Win64; x64)', false), '按 Ctrl+C 复制')
    assert.equal(manualCopyHint('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)', false), '按 ⌘C 复制')
    assert.equal(manualCopyHint('Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X)', true), '长按复制')
  })

  test('框的行数：有几行几行，至少 1、最多 8', () => {
    assert.equal(manualCopyRows('abc'), 1)
    assert.equal(manualCopyRows('a\nb\nc'), 3)
    assert.equal(manualCopyRows(Array.from({ length: 20 }, (_, i) => String(i)).join('\n')), 8)
  })

  test('摆在按钮下面左对齐；下面放不下放上面；不出容器', () => {
    const viewport = { left: 0, top: 0, width: 1000, height: 800 }
    const box = { width: 300, height: 80 }
    assert.deepEqual(placeManualCopy({ left: 100, top: 100, width: 60, height: 28 }, viewport, box), { left: 100, top: 134 })
    // 靠右：往左挪，不出右边
    assert.deepEqual(placeManualCopy({ left: 900, top: 100, width: 60, height: 28 }, viewport, box), { left: 692, top: 134 })
    // 靠下：放到上面
    assert.deepEqual(placeManualCopy({ left: 100, top: 750, width: 60, height: 28 }, viewport, box), { left: 100, top: 664 })
    // 对话框里：坐标相对于对话框
    const dialog = { left: 200, top: 100, width: 400, height: 300 }
    assert.deepEqual(placeManualCopy({ left: 250, top: 150, width: 60, height: 28 }, dialog, box), { left: 50, top: 84 })
    // 容器比框还窄：贴着左边
    assert.equal(placeManualCopy({ left: 10, top: 10, width: 20, height: 20 }, { left: 0, top: 0, width: 200, height: 800 }, box).left, 8)
  })
})
