import assert from 'node:assert/strict'
import { test } from 'node:test'

import { SETUP_TITLES, pendingSetup, returnPath, setupPath, setupSteps } from './setup-model.ts'

const user = { must_change_password: false, totp_required: false, totp_enabled: false }

test('先改初始密码，再设置双因素身份认证', () => {
  assert.equal(pendingSetup({ ...user, must_change_password: true, totp_required: true }), 'password')
  assert.equal(pendingSetup({ ...user, totp_required: true }), 'totp')
  assert.equal(pendingSetup({ ...user, totp_required: true, totp_enabled: true }), null)
  assert.equal(pendingSetup(user), null)
  // 不要求双因素身份认证的账号开没开都不用设置
  assert.equal(pendingSetup({ ...user, totp_enabled: true }), null)
})

test('设置页地址', () => {
  assert.equal(setupPath('password'), '/setup/password')
  assert.equal(setupPath('totp'), '/setup/totp')
})

test('做完回到本来要去的应用内地址', () => {
  assert.equal(returnPath({ from: '/periods/3?tab=members' }), '/periods/3?tab=members')
  assert.equal(returnPath({ from: '/components?q=%E9%BD%BF#top' }), '/components?q=%E9%BD%BF#top')
  assert.equal(returnPath({ from: '/' }), '/')
  assert.equal(returnPath(null), '/')
  assert.equal(returnPath(undefined), '/')
  assert.equal(returnPath('x'), '/')
  assert.equal(returnPath({ from: 3 }), '/')
  assert.equal(returnPath({ from: 'periods' }), '/')
  assert.equal(returnPath({ from: '//evil.example' }), '/')
  assert.equal(returnPath({ from: '/\\evil.example' }), '/')
  assert.equal(returnPath({ from: '/setup/totp' }), '/')
  assert.equal(returnPath({ from: '/setup' }), '/')
  assert.equal(returnPath({ from: '/setup?x=1' }), '/')
})

test('记下的来处规范化以后不是本站路径、或者是设置页：回首页', () => {
  for (const from of [
    '/.//evil.example',
    '/x/..//evil.example',
    '/%2e%2e//evil.example',
    '/..;/..//evil.example',
    '/.\\/evil.example',
    '/./\\evil.example',
    '/x/..\\\\evil.example',
    '/\t/evil.example',
    '/./setup/totp',
    '/x/../setup/password',
    '/SETUP/totp',
    '/login.html',
    '/login',
    '/Login/',
    '/login?next=%2Fuploads',
  ]) {
    assert.equal(returnPath({ from }), '/', from)
  }
})

test('团队信息：在改密码、设置双因素身份认证之后；只给能改、还没设过名称的', () => {
  const brand = { canEdit: true, named: false }
  assert.equal(pendingSetup({ ...user, must_change_password: true, totp_required: true }, brand), 'password')
  assert.equal(pendingSetup({ ...user, totp_required: true }, brand), 'totp')
  assert.equal(pendingSetup({ ...user, totp_required: true, totp_enabled: true }, brand), 'brand')
  assert.equal(pendingSetup(user, brand), 'brand')
  // 设过了、没有 settings.brand、还没取到（不传）：不受影响
  assert.equal(pendingSetup(user, { canEdit: true, named: true }), null)
  assert.equal(pendingSetup(user, { canEdit: false, named: false }), null)
  assert.equal(pendingSetup(user), null)
  assert.deepEqual(setupSteps({ ...user, must_change_password: true, totp_required: true }, brand), ['password', 'totp', 'brand'])
  assert.deepEqual(setupSteps({ ...user, must_change_password: true }, { canEdit: false, named: false }), ['password'])
  assert.equal(setupPath('brand'), '/setup/brand')
  assert.equal(SETUP_TITLES.brand, '团队信息')
  assert.equal(returnPath({ from: '/setup/brand' }), '/')
})
