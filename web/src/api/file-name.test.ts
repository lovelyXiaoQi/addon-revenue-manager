import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { fileNameFromDisposition } from './file-name.ts'

describe('下载文件的文件名（Content-Disposition）', () => {
  test('有 filename* 时用它（UTF-8 百分号编码的中文名），这是导出流水时服务端给的样子', () => {
    const header =
      `attachment; filename="flow_2026-10-23_2026-11-21.csv"; filename*=UTF-8''` +
      encodeURIComponent('流水_2026-10-23_2026-11-21.csv')
    assert.equal(fileNameFromDisposition(header), '流水_2026-10-23_2026-11-21.csv')
  })

  test('只有 filename 时用它（带不带引号都行）', () => {
    assert.equal(fileNameFromDisposition('attachment; filename="flow.csv"'), 'flow.csv')
    assert.equal(fileNameFromDisposition('attachment; filename=flow.csv'), 'flow.csv')
  })

  test('filename* 编码坏了、或者不是 UTF-8 时退回 filename', () => {
    assert.equal(fileNameFromDisposition(`attachment; filename="a.csv"; filename*=UTF-8''%E6%B5`), 'a.csv')
    assert.equal(fileNameFromDisposition(`attachment; filename="a.csv"; filename*=ISO-8859-1''b.csv`), 'a.csv')
  })

  test('没有头、没有文件名时返回 null，由调用方用自己的名字', () => {
    assert.equal(fileNameFromDisposition(null), null)
    assert.equal(fileNameFromDisposition('attachment'), null)
    assert.equal(fileNameFromDisposition('attachment; filename=""'), null)
  })
})
