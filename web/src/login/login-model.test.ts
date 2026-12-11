import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import {
  MAX_BUSY_RETRIES,
  afterLogin,
  describeFailure,
  formatWait,
  initialLoginState,
  loginBody,
  loginReducer,
  safeNextPath,
  shouldClearCode,
  validateLogin,
  waiting,
  type LoginEvent,
  type LoginState,
} from './login-model.ts'

const run = (events: LoginEvent[], from: LoginState = initialLoginState) => events.reduce(loginReducer, from)

/** 收到结果的本机时刻（毫秒）。 */
const AT = 1_000_000

const err = (status: number, code: string, detail: string, retryAfter: number | null = null) =>
  ({ type: 'outcome', outcome: { kind: 'error', status, code, detail, retryAfter }, at: AT }) as const

describe('本地检查', () => {
  const ok = { username: 'admin', password: 'secret', code: '' }
  test('用户名和密码不能空', () => {
    assert.deepEqual(validateLogin('credentials', 'totp', { ...ok, username: '  ' }), { field: 'username', message: '请输入用户名' })
    assert.deepEqual(validateLogin('credentials', 'totp', { ...ok, password: '' }), { field: 'password', message: '请输入密码' })
    assert.equal(validateLogin('credentials', 'totp', ok), null)
  })
  test('密码里的空格是密码的一部分', () => {
    assert.equal(validateLogin('credentials', 'totp', { ...ok, password: '   ' }), null)
  })
  test('第一步不看动态验证码', () => {
    assert.equal(validateLogin('credentials', 'totp', { ...ok, code: '12' }), null)
  })
  test('第二步动态验证码要填满位数，不浪费一次失败次数', () => {
    assert.equal(validateLogin('code', 'totp', { ...ok, code: '' })?.message, '请输入动态验证码')
    assert.equal(validateLogin('code', 'totp', { ...ok, code: '12345' })?.field, 'code')
    assert.equal(validateLogin('code', 'totp', { ...ok, code: '123456' }), null)
    assert.equal(validateLogin('code', 'recovery', { ...ok, code: 'abcde' })?.field, 'code')
    assert.equal(validateLogin('code', 'recovery', { ...ok, code: 'abcde-fghjk' }), null)
  })
})

describe('请求体', () => {
  test('第一步只有用户名和密码，用户名去掉首尾空白，密码原样', () => {
    assert.deepEqual(loginBody('credentials', 'totp', { username: ' admin ', password: ' p w ', code: '123456' }), {
      username: 'admin',
      password: ' p w ',
    })
  })
  test('第二步带上规整过的动态验证码或恢复码', () => {
    assert.deepEqual(loginBody('code', 'totp', { username: 'a', password: 'p', code: '123 456' }), {
      username: 'a',
      password: 'p',
      code: '123456',
    })
    assert.equal(loginBody('code', 'recovery', { username: 'a', password: 'p', code: 'ABCDEFGHJK' }).code, 'abcde-fghjk')
  })
})

describe('步骤', () => {
  test('提交时清掉旧错误、进入进行中', () => {
    const s = run([{ type: 'invalid', error: { field: 'username', message: '请输入用户名' } }, { type: 'submit' }])
    assert.equal(s.busy, true)
    assert.equal(s.error, null)
  })

  test('totp_required：换到动态验证码这一步，不当成错误，焦点到动态验证码框', () => {
    const s = run([{ type: 'submit' }, err(401, 'totp_required', '请输入动态验证码')])
    assert.equal(s.step, 'code')
    assert.equal(s.codeKind, 'totp')
    assert.equal(s.busy, false)
    assert.equal(s.error, null)
    assert.equal(s.focus?.field, 'code')
  })

  test('用户名或密码错误：停在第一步，焦点回到密码框并全选', () => {
    const s = run([{ type: 'submit' }, err(401, 'invalid_credentials', '用户名或密码错误')])
    assert.equal(s.step, 'credentials')
    assert.deepEqual(s.error, { message: '用户名或密码错误', field: 'password' })
    assert.equal(s.focus?.field, 'password')
    assert.equal(s.focus?.select, true)
  })

  test('同样的错误连着出现两次，提示和焦点都会再来一次', () => {
    const first = run([{ type: 'submit' }, err(401, 'invalid_credentials', '用户名或密码错误')])
    const second = run([{ type: 'submit' }, err(401, 'invalid_credentials', '用户名或密码错误')], first)
    assert.notEqual(first.seq, second.seq)
    assert.notEqual(first.focus?.seq, second.focus?.seq)
  })

  test('动态验证码不正确：停在第二步，焦点回到动态验证码框，动态验证码要清空', () => {
    const outcome = { kind: 'error', status: 401, code: 'invalid_totp', detail: '动态验证码不正确', retryAfter: null } as const
    const s = run([{ type: 'submit' }, err(401, 'totp_required', ''), { type: 'submit' }, { type: 'outcome', outcome, at: AT }])
    assert.equal(s.step, 'code')
    assert.deepEqual(s.error, { message: '动态验证码不正确', field: 'code' })
    assert.equal(s.focus?.field, 'code')
    assert.equal(shouldClearCode(outcome), true)
    assert.equal(shouldClearCode({ kind: 'network' }), false)
  })

  test('恢复码不对和动态验证码不对分开说：用服务端的说明，同样落在动态验证码框、清空重输', () => {
    const detail = '恢复码不正确或已使用'
    const atCode = run([{ type: 'submit' }, err(401, 'totp_required', ''), { type: 'switchCode', kind: 'recovery' }, { type: 'submit' }])
    const s = loginReducer(atCode, err(401, 'invalid_recovery_code', detail))
    assert.equal(s.step, 'code')
    assert.equal(s.codeKind, 'recovery')
    assert.deepEqual(s.error, { message: detail, field: 'code' })
    assert.equal(shouldClearCode({ kind: 'error', status: 401, code: 'invalid_recovery_code', detail, retryAfter: null }), true)
  })

  test('刚用过的动态验证码（400 totp_code_reused）：服务端的一行写在动态验证码框下面，停在第二步，清空等下一组', () => {
    const outcome = { kind: 'error', status: 400, code: 'totp_code_reused', detail: '此动态验证码已使用过', retryAfter: null } as const
    const s = run([{ type: 'submit' }, err(401, 'totp_required', ''), { type: 'submit' }, { type: 'outcome', outcome, at: AT }])
    assert.equal(s.step, 'code')
    assert.deepEqual(s.error, { message: '此动态验证码已使用过', field: 'code' })
    assert.equal(s.focus?.field, 'code')
    assert.equal(s.wait, null)
    assert.equal(shouldClearCode(outcome), true)
  })

  test('第二步重发时密码不对了：回到第一步', () => {
    const s = run([{ type: 'submit' }, err(401, 'totp_required', ''), { type: 'submit' }, err(401, 'invalid_credentials', '用户名或密码错误')])
    assert.equal(s.step, 'credentials')
    assert.equal(s.error?.field, 'password')
  })

  test('被限次（输错太多、成功的登录太频繁都是这个）：服务端的一行加代号，按 retry_after 倒计时，到点之前不能再提交；停在原来那一步', () => {
    const atCode = run([{ type: 'submit' }, err(401, 'totp_required', ''), { type: 'submit' }, err(429, 'too_many_attempts', '尝试次数过多，请 9 分钟后再试', 515)])
    assert.equal(atCode.step, 'code')
    assert.deepEqual(atCode.error, { message: '尝试次数过多，请 9 分钟后再试', field: null, code: 'too_many_attempts' })
    assert.deepEqual(atCode.wait, { reason: 'limited', until: AT + 515_000 })
    assert.equal(waiting(atCode, AT + 514_999), true)
    assert.equal(waiting(atCode, AT + 515_000), false)
    // 没说要等多久（例如代理的 429）：不倒计时，只给说明
    const noWait = run([{ type: 'submit' }, err(429, 'too_many_attempts', '')])
    assert.equal(noWait.wait, null)
    assert.equal(noWait.error?.message, '尝试次数过多')
    // 成功的登录太频繁：代号相同，说明是服务端的另一句，照样原样显示、倒计时
    const throttled = run([{ type: 'submit' }, err(429, 'too_many_attempts', '登录过于频繁，请 3 分钟后再试', 180)])
    assert.deepEqual(throttled.error, { message: '登录过于频繁，请 3 分钟后再试', field: null, code: 'too_many_attempts' })
    assert.deepEqual(throttled.wait, { reason: 'limited', until: AT + 180_000 })
  })

  test('被限次时换了用户名：按钮放开，提示收起（服务端还拦着会再说）；改密码不影响', () => {
    const limited = run([{ type: 'submit' }, err(429, 'too_many_attempts', '尝试次数过多，请 12 分钟后再试', 900)])
    assert.equal(loginReducer(limited, { type: 'edited', field: 'password' }), limited)
    const renamed = loginReducer(limited, { type: 'edited', field: 'username' })
    assert.equal(renamed.wait, null)
    assert.equal(renamed.error, null)
  })

  test('服务器正忙（含同一账号同时登录的太多）：按 retry_after 自动再试，状态一行写第几次；连着几次都忙就停下请人自己再点', () => {
    let s = run([{ type: 'submit' }, err(503, 'busy', '服务器正忙，请稍后再试', 2)])
    assert.deepEqual(s.error, { message: '服务器正忙 · 自动重试 1/3', field: null, code: 'busy', status: true })
    assert.deepEqual(s.wait, { reason: 'busy', until: AT + 2000 })
    assert.equal(s.busyRetries, 1)
    for (let i = 1; i < MAX_BUSY_RETRIES; i++) s = run([{ type: 'submit', auto: true }, err(503, 'busy', '', 2)], s)
    assert.equal(s.busyRetries, MAX_BUSY_RETRIES)
    assert.notEqual(s.wait, null)
    // 第 MAX_BUSY_RETRIES 次自动重试还是忙：不再自动重试
    s = run([{ type: 'submit', auto: true }, err(503, 'busy', '', 2)], s)
    assert.equal(s.wait, null)
    assert.equal(s.error?.message, '服务器正忙 · 已重试 3 次')
    // 不再自动重试了：是错误，标红
    assert.equal(s.error?.status, undefined)
    // 人自己点：从头算；没说要等多久时等 2 秒
    const manual = run([{ type: 'submit' }, err(503, 'busy', '', null)], s)
    assert.equal(manual.busyRetries, 1)
    assert.deepEqual(manual.wait, { reason: 'busy', until: AT + 2000 })
    // 成功、别的错误都清零
    assert.equal(run([{ type: 'submit', auto: true }, { type: 'outcome', outcome: { kind: 'ok' }, at: AT }], manual).busyRetries, 0)
  })

  test('要等多久的说法', () => {
    assert.equal(formatWait(1500), '2 秒')
    assert.equal(formatWait(59_000), '59 秒')
    assert.equal(formatWait(60_000), '1 分 00 秒')
    assert.equal(formatWait(515_000), '8 分 35 秒')
    assert.equal(formatWait(-1), '0 秒')
  })

  test('输入超长：按说明找到是哪个框，用户名和密码的问题回到第一步', () => {
    const s = run([{ type: 'submit' }, err(400, 'invalid_input', '用户名不能超过 64 个字符')])
    assert.deepEqual(s.error, { message: '用户名不能超过 64 个字符', field: 'username' })
    assert.equal(s.focus?.field, 'username')
    const atCode = run([{ type: 'submit' }, err(401, 'totp_required', ''), { type: 'submit' }, err(400, 'invalid_input', '密码不能超过 256 个字符')])
    assert.equal(atCode.step, 'credentials')
    assert.equal(atCode.error?.field, 'password')
    const code = describeFailure({ kind: 'error', status: 400, code: 'invalid_input', detail: '动态验证码或恢复码不能超过 32 个字符', retryAfter: null }, 'code')
    assert.equal(code.field, 'code')
    assert.equal(code.step, 'code')
  })

  test('网络不通、服务器出错、没有说明的错误', () => {
    assert.deepEqual(run([{ type: 'submit' }, { type: 'outcome', outcome: { kind: 'network' }, at: AT }]).error, {
      message: '连不上服务器',
      field: null,
    })
    assert.equal(run([{ type: 'submit' }, err(500, 'internal', '服务器内部错误')]).error?.message, '服务器内部错误')
    assert.equal(run([{ type: 'submit' }, err(502, '', '')]).error?.message, '服务器错误 · HTTP 502')
    assert.equal(run([{ type: 'submit' }, err(404, '', '')]).error?.message, '登录失败 · HTTP 404')
    assert.equal(run([{ type: 'submit' }, err(403, 'bad_origin', '跨站请求被拒绝')]).error?.message, '跨站请求被拒绝')
  })

  test('成功：进入中，不再接受操作', () => {
    const s = run([{ type: 'submit' }, { type: 'outcome', outcome: { kind: 'ok' }, at: AT }])
    assert.equal(s.done, true)
    assert.equal(s.busy, false)
  })

  test('切换恢复码、返回上一步', () => {
    const atCode = run([{ type: 'submit' }, err(401, 'totp_required', '')])
    const recovery = loginReducer(atCode, { type: 'switchCode', kind: 'recovery' })
    assert.equal(recovery.codeKind, 'recovery')
    assert.equal(recovery.focus?.field, 'code')
    const back = loginReducer(recovery, { type: 'back' })
    assert.equal(back.step, 'credentials')
    assert.equal(back.codeKind, 'totp')
    assert.equal(back.focus?.field, 'password')
    // 第一步没有这两个动作
    assert.equal(loginReducer(initialLoginState, { type: 'back' }), initialLoginState)
    assert.equal(loginReducer(initialLoginState, { type: 'switchCode', kind: 'recovery' }), initialLoginState)
  })

  test('请求进行中不能切换或返回', () => {
    const busy = run([{ type: 'submit' }, err(401, 'totp_required', ''), { type: 'submit' }])
    assert.equal(loginReducer(busy, { type: 'back' }), busy)
  })

  test('改了出错的框，错误就收起；改别的框不影响', () => {
    const s = run([{ type: 'submit' }, err(401, 'invalid_credentials', '用户名或密码错误')])
    assert.equal(loginReducer(s, { type: 'edited', field: 'username' }).error?.field, 'password')
    assert.equal(loginReducer(s, { type: 'edited', field: 'password' }).error, null)
  })
})

/** 浏览器拿这个值做 location.replace 之后落在哪个站（按当前的登录页地址解析，和浏览器一样）。 */
const SITE = 'https://site.example'
function landsOnSite(to: string): boolean {
  return new URL(to, `${SITE}/login.html?next=x`).origin === SITE
}

/** 开发服务器上直接打开 /login.html?…、登录成功之后去哪。 */
function devAfterLogin(search: string) {
  return afterLogin({ pathname: '/login.html', search }, { acceptNext: true })
}

describe('登录以后去哪', () => {
  test('服务器在原地址给的登录页：重新加载（正式构建、开发服务器都一样）', () => {
    for (const acceptNext of [false, true]) {
      assert.deepEqual(afterLogin({ pathname: '/periods/3', search: '?tab=members' }, { acceptNext }), { kind: 'reload' })
      assert.deepEqual(afterLogin({ pathname: '/', search: '' }, { acceptNext }), { kind: 'reload' })
      // 浏览器规范化过的怪地址（/.//evil.example 打开后路径是 //evil.example）：重新加载还是同一个地址，在本站
      assert.deepEqual(afterLogin({ pathname: '//evil.example', search: '' }, { acceptNext }), { kind: 'reload' })
    }
  })
  test('正式构建：直接打开 /login.html 登录后一律去首页，不认 ?next=', () => {
    for (const search of [
      '',
      '?next=%2Fperiods%3Ftab%3Dx',
      '?next=/account',
      '?next=/.//evil.example/',
      '?next=%2F.%2F%2Fevil.example%2F',
      '?next=https://evil.example/',
    ]) {
      assert.deepEqual(afterLogin({ pathname: '/login.html', search }, { acceptNext: false }), { kind: 'go', to: '/' }, search)
    }
  })
  test('开发服务器：认校验过的 ?next=，不合格的去首页', () => {
    assert.deepEqual(devAfterLogin('?next=%2Fperiods%3Ftab%3Dx'), { kind: 'go', to: '/periods?tab=x' })
    assert.deepEqual(devAfterLogin('?next=%2Fcomponents%3Fq%3D%25E9%25BD%25BF'), { kind: 'go', to: '/components?q=%E9%BD%BF' })
    assert.deepEqual(devAfterLogin(''), { kind: 'go', to: '/' })
    assert.deepEqual(devAfterLogin('?next=/.//evil.example/'), { kind: 'go', to: '/' })
    assert.deepEqual(devAfterLogin('?next=%2F.%2F%2Fevil.example%2F'), { kind: 'go', to: '/' })
    assert.deepEqual(devAfterLogin('?next=https://evil.example/'), { kind: 'go', to: '/' })
    assert.deepEqual(devAfterLogin('?next=%2Flogin.html'), { kind: 'go', to: '/' })
  })
  test('登录页地址的大小写不同也算直接打开（服务端不分大小写）', () => {
    assert.deepEqual(afterLogin({ pathname: '/LOGIN.HTML', search: '?next=/account' }, { acceptNext: false }), { kind: 'go', to: '/' })
    assert.deepEqual(afterLogin({ pathname: '/Login.html', search: '?next=/account' }, { acceptNext: true }), { kind: 'go', to: '/account' })
  })
})

describe('?next= 的校验', () => {
  test('本站的路径照常用，交出去的是规范化之后的写法', () => {
    assert.equal(safeNextPath('/account'), '/account')
    assert.equal(safeNextPath('/'), '/')
    assert.equal(safeNextPath('/components/3?q=x#top'), '/components/3?q=x#top')
    assert.equal(safeNextPath('/components?q=%E9%BD%BF'), '/components?q=%E9%BD%BF')
    assert.equal(safeNextPath('/a/./b/../c'), '/a/c')
    assert.equal(safeNextPath('/x/../account'), '/account')
    // 编码过的斜杠不会被解码，只是一段路径里的字，仍在本站
    assert.equal(safeNextPath('/%2F%2Fevil.example'), '/%2F%2Fevil.example')
    // 查询和片段里出现 // 没关系
    assert.equal(safeNextPath('/?next=//evil.example'), '/?next=//evil.example')
    assert.equal(safeNextPath('/#//evil.example'), '/#//evil.example')
  })
  test('不是一个 / 开头的路径', () => {
    for (const raw of [null, '', 'account', '//evil.example/x', '///evil.example', 'https://evil.example', 'javascript:alert(1)', 'http:evil.example', 'http:/evil.example', './/evil.example', '../evil.example']) {
      assert.equal(safeNextPath(raw), null, String(raw))
    }
  })
  test('. 和 .. 段规范化以后变成 // 开头（含 %2e 的写法）', () => {
    for (const raw of [
      '/.//evil.example',
      '/x/..//evil.example',
      '/..//evil.example/path?x=1',
      '/./..//evil.example',
      '/a/b/../..//evil.example',
      '/%2e//evil.example',
      '/%2E//evil.example',
      '/%2e%2e//evil.example',
      '/%2E%2E//evil.example',
      '/.%2e//evil.example',
      '/%2e.//evil.example',
      '/x/%2e%2e//evil.example',
      '/..;/..//evil.example',
      '/././/evil.example',
      '/.//.//evil.example',
    ]) {
      assert.equal(safeNextPath(raw), null, raw)
    }
  })
  test('反斜杠的各种写法（浏览器把 \\ 当成 /）', () => {
    for (const raw of [
      '/\\evil.example',
      '/\\/evil.example',
      '/.\\/evil.example',
      '/./\\evil.example',
      '/x/..\\\\evil.example',
      '/x/..\\evil.example',
      '/%2e\\/evil.example',
      '/account\\x',
    ]) {
      assert.equal(safeNextPath(raw), null, raw)
    }
  })
  test('控制字符、空白、非 ASCII、太长的', () => {
    for (const raw of [
      '/\t/evil.example',
      '/\n/evil.example',
      '/\r/evil.example',
      '/\u0000/evil.example',
      '/\u007f/evil.example',
      ' /account',
      '/account ',
      '/ /evil.example',
      '　/account',
      '/．/．//evil.example',
      '/账号',
      `/${'a'.repeat(3000)}`,
    ]) {
      assert.equal(safeNextPath(raw), null, JSON.stringify(raw))
    }
  })
  test('不回登录页自己', () => {
    for (const raw of ['/login.html', '/login.html?next=/', '/LOGIN.HTML', '/x/../login.html', '/login.html/', '/login%2Ehtml']) {
      assert.equal(safeNextPath(raw), null, raw)
    }
  })
  test('排列组合各种写法：结果要么是 null，要么跳过去一定还在本站', () => {
    const tokens = ['', '.', '..', '%2e', '%2E%2e', '.%2e', '..;', 'x', 'evil.example', '\\', '%5c', '%2f', '@evil.example', ':443', '?', '#']
    let accepted = 0
    const walk = (parts: string[]) => {
      if (parts.length > 0) {
        for (const raw of [`/${parts.join('/')}`, `/${parts.join('\\')}`, parts.join('/')]) {
          const out = safeNextPath(raw)
          if (out === null) continue
          accepted++
          assert.ok(out.startsWith('/') && !out.startsWith('//') && !out.includes('\\'), `${raw} → ${out}`)
          assert.ok(landsOnSite(out), `${raw} → ${out} 跳到站外`)
          // 交出去的值已经规范化过：浏览器再解析一次不会变成别的
          const again = new URL(out, `${SITE}/login.html`)
          assert.equal(`${again.pathname}${again.search}${again.hash}`, out, raw)
        }
      }
      if (parts.length === 4) return
      for (const token of tokens) walk([...parts, token])
    }
    walk([])
    assert.ok(accepted > 1000, `应该有不少正常的写法被接受（实际 ${accepted} 个）`)
  })
})
