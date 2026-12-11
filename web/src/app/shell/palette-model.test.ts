import assert from 'node:assert/strict'
import { test } from 'node:test'

import { pageSearchText } from './palette-model.ts'

test('页面按名字、地址、关键词搜：「设置 · 工具」搜旧叫法「个人设置」也能找到', () => {
  const text = pageSearchText({ label: '设置 · 工具', href: '/account', keywords: '个人设置 我的账号 访问令牌' })
  assert.equal(text, '设置 · 工具 /account 个人设置 我的账号 访问令牌')
  for (const q of ['设置 · 工具', '个人设置', '/account', '访问令牌']) assert.ok(text.includes(q), q)
  assert.equal(pageSearchText({ label: '流水', href: '/flow' }), '流水 /flow')
})
