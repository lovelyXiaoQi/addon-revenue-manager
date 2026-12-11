import assert from 'node:assert/strict'
import { test } from 'node:test'

import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'

import { FeedbackText } from './feedback-text.ts'

test('审核意见只当纯文字显示：<script>、<b>、解开过的 &lt;b&gt; 都是字面文字，换行照留', () => {
  const text = '<script>alert(1)</script>\n简介里有「<b>官方推荐</b>」字样\n&lt;b&gt;加粗&lt;/b&gt; & <img src=x onerror=alert(2)>'
  const html = renderToStaticMarkup(createElement(FeedbackText, { text }))
  assert.equal(
    html,
    '<p class="text-sm break-words whitespace-pre-wrap text-ink">' +
      '&lt;script&gt;alert(1)&lt;/script&gt;\n简介里有「&lt;b&gt;官方推荐&lt;/b&gt;」字样\n&amp;lt;b&amp;gt;加粗&amp;lt;/b&amp;gt; &amp; &lt;img src=x onerror=alert(2)&gt;</p>',
  )
  // 没有生出任何标签：页面上看到的就是原文
  assert.equal(/<(script|b|img)\b/i.test(html), false)
  assert.equal(renderToStaticMarkup(createElement(FeedbackText, { text: 'x', className: 'text-ink2' })), '<p class="text-sm break-words whitespace-pre-wrap text-ink2">x</p>')
})
