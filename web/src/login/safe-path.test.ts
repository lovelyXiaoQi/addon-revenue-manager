import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { normalizedPathname, sameOriginPath } from './safe-path.ts'

/** 浏览器拿这个值做 location.replace / pushState 之后落在哪个站（按当前页解析，和浏览器一样）。 */
const SITE = 'https://site.example'
const landsOnSite = (to: string) => new URL(to, `${SITE}/some/page?x=1`).origin === SITE

describe('本站地址的校验', () => {
  test('正常的应用内地址：原样或规范化后交出去', () => {
    assert.equal(sameOriginPath('/'), '/')
    assert.equal(sameOriginPath('/periods/3?tab=members'), '/periods/3?tab=members')
    assert.equal(sameOriginPath('/components?q=%E9%BD%BF#top'), '/components?q=%E9%BD%BF#top')
    assert.equal(sameOriginPath('/a/./b/../c'), '/a/c')
    assert.equal(sameOriginPath('/%2e/account'), '/account')
    assert.equal(sameOriginPath('/%2F%2Fevil.example'), '/%2F%2Fevil.example')
    assert.equal(sameOriginPath('/%5Cevil.example'), '/%5Cevil.example')
    assert.equal(sameOriginPath('/@evil.example'), '/@evil.example')
    assert.equal(sameOriginPath('/?u=//evil.example#//x'), '/?u=//evil.example#//x')
  })

  test('协议相对地址和带协议的地址', () => {
    for (const raw of ['//evil.example', '///evil.example', 'https://evil.example/', 'http:evil.example', 'javascript:alert(1)', 'data:text/html,x', 'evil.example', '?x=1', '#x', '']) {
      assert.equal(sameOriginPath(raw), null, raw)
    }
  })

  test('规范化以后才变成 // 开头的写法', () => {
    for (const raw of [
      '/.//evil.example',
      '/x/..//evil.example',
      '/..//evil.example/path?x=1',
      '/%2e//evil.example',
      '/%2E%2E//evil.example',
      '/.%2e//evil.example',
      '/%2e.//evil.example',
      '/..;/..//evil.example',
      '/a/b/c/../../..//evil.example',
    ]) {
      assert.equal(sameOriginPath(raw), null, raw)
    }
  })

  test('反斜杠、空白、控制字符、非 ASCII、太长：一律不认', () => {
    for (const raw of [
      '/\\evil.example',
      '/.\\/evil.example',
      '/./\\evil.example',
      '/x/..\\\\evil.example',
      '/\t/evil.example',
      '/\n/evil.example',
      ' /account',
      '/account\u0000',
      '/ /evil.example',
      '/／／evil.example',
      '/账号',
      `/${'a'.repeat(2048)}`,
    ]) {
      assert.equal(sameOriginPath(raw), null, JSON.stringify(raw))
    }
  })

  test('排列组合：结果要么是 null，要么是一个 / 开头、跳过去还在本站、再解析不变的地址', () => {
    const tokens = ['', '.', '..', '%2e', '%2E%2e', '.%2e', '..;', 'a', 'evil.example', '\\', '%5c', '%2f', '@x', ':80', '?', '#', ' ']
    let accepted = 0
    let checked = 0
    const walk = (parts: string[]) => {
      if (parts.length > 0) {
        for (const raw of [`/${parts.join('/')}`, `/${parts.join('\\')}`, `/${parts.join('')}`, parts.join('/')]) {
          checked++
          const out = sameOriginPath(raw)
          if (out === null) continue
          accepted++
          assert.ok(out.startsWith('/') && !out.startsWith('//'), `${JSON.stringify(raw)} → ${out}`)
          assert.ok(!out.includes('\\'), `${JSON.stringify(raw)} → ${out}`)
          assert.ok(landsOnSite(out), `${JSON.stringify(raw)} → ${out} 跳到站外`)
          const again = new URL(out, `${SITE}/login.html`)
          assert.equal(`${again.pathname}${again.search}${again.hash}`, out, JSON.stringify(raw))
        }
      }
      if (parts.length === 4) return
      for (const token of tokens) walk([...parts, token])
    }
    walk([])
    assert.ok(checked > 300_000 && accepted > 1000, `检查了 ${checked} 个写法，接受了 ${accepted} 个`)
  })
})

test('比较页面用的路径：去掉查询和片段、解码、转小写；坏的编码返回 null', () => {
  assert.equal(normalizedPathname('/Login.html?next=/'), '/login.html')
  assert.equal(normalizedPathname('/login%2Ehtml#x'), '/login.html')
  assert.equal(normalizedPathname('/SETUP/totp'), '/setup/totp')
  assert.equal(normalizedPathname('/%E0%A4%A'), null)
})
