import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import {
  errorCodeShown,
  groupSecret,
  passwordErrorField,
  passwordFormProblem,
  reauthErrorField,
  recoveryCodesText,
  recoveryFileName,
  totpDeadline,
} from './account-model.ts'

/** 2026-12-07 13:10 北京时间。 */
const AT = 1_796_620_200

describe('密钥与恢复码', () => {
  test('密钥每 4 个字符一组', () => {
    assert.equal(groupSecret('GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ'), 'GEZD GNBV GY3T QOJQ GEZD GNBV GY3T QOJQ')
    assert.equal(groupSecret('ABCDEF'), 'ABCD EF')
    assert.equal(groupSecret(' AB CD '), 'ABCD')
    assert.equal(groupSecret(''), '')
  })

  test('文件名带账号和北京日期，账号里的怪字符换掉', () => {
    assert.equal(recoveryFileName('admin', AT), 'arris-recovery-codes-admin-20261207.txt')
    assert.equal(recoveryFileName('a/b c', AT), 'arris-recovery-codes-a_b_c-20261207.txt')
    // 北京时间 12-08 00:30，UTC 还是 12-07
    assert.equal(recoveryFileName('x', AT + 11 * 3600 + 20 * 60), 'arris-recovery-codes-x-20261208.txt')
  })

  test('文本里只有账号、生成时间和带序号的恢复码', () => {
    const codes = ['abcde-fghjk', 'mnpqr-stuvw', 'xyz23-45678', 'aaaaa-bbbbb', 'ccccc-ddddd', 'eeeee-fffff', 'ggggg-hhhhh', 'jjjjj-kkkkk', 'mmmmm-nnnnn', 'ppppp-qqqqq']
    const text = recoveryCodesText({ team: '某某工作室', username: 'admin', codes, generatedAt: AT })
    assert.equal(
      text,
      [
        '某某工作室 · 恢复码',
        '账号：admin',
        '生成时间：2026-12-07 13:10（北京时间）',
        '',
        ...codes.map((c, i) => `${String(i + 1).padStart(2, ' ')}. ${c}`),
        '',
      ].join('\n'),
    )
    assert.ok(text.includes(' 1. abcde-fghjk'))
    assert.ok(text.includes('10. ppppp-qqqqq'))
  })
})

describe('改密码', () => {
  const ok = { current: 'old-pass', next: 'correct horse battery', confirm: 'correct horse battery' }
  test('都要填，两次新密码要一样', () => {
    assert.deepEqual(passwordFormProblem({ ...ok, current: '' }, '临时密码'), { field: 'current', message: '请输入临时密码' })
    assert.deepEqual(passwordFormProblem({ ...ok, next: '', confirm: '' }, '当前密码'), { field: 'next', message: '请输入新密码' })
    assert.deepEqual(passwordFormProblem({ ...ok, confirm: '' }, '当前密码'), { field: 'confirm', message: '请再输入一次新密码' })
    assert.deepEqual(passwordFormProblem({ ...ok, confirm: 'correct horse batterY' }, '当前密码'), { field: 'confirm', message: '两次输入不一致' })
    assert.equal(passwordFormProblem(ok, '当前密码'), null)
  })
  test('没给规则时只查填没填、两次一样不一样', () => {
    assert.equal(passwordFormProblem({ current: 'a', next: 'b', confirm: 'b' }, '当前密码'), null)
  })

  test('照服务端给的规则先查长度（按字符数）和用户名，不满足时才出现一行；强度交给服务端', () => {
    const rules = { policy: { min_length: 12, max_length: 128 }, username: 'Admin' }
    assert.deepEqual(passwordFormProblem({ current: 'x', next: 'short-one', confirm: 'short-one' }, '当前密码', rules), {
      field: 'next',
      message: '至少 12 位',
    })
    // 最短长度来自服务端（部署时可以改）
    assert.equal(passwordFormProblem({ current: 'x', next: 'fifteen-chars!!', confirm: 'fifteen-chars!!' }, '当前密码', { ...rules, policy: { min_length: 16, max_length: 128 } })?.message, '至少 16 位')
    // 中文按字符数算
    assert.equal(passwordFormProblem({ current: 'x', next: '一二三四五六七八九十十一', confirm: '一二三四五六七八九十十一' }, '当前密码', rules), null)
    assert.equal(passwordFormProblem({ current: 'x', next: 'p'.repeat(129), confirm: 'p'.repeat(129) }, '当前密码', rules)?.message, '最多 128 位')
    assert.equal(passwordFormProblem({ current: 'x', next: 'my-admin-password', confirm: 'my-admin-password' }, '当前密码', rules)?.message, '不能包含用户名')
    // 用户名太短不查
    assert.equal(passwordFormProblem({ current: 'x', next: 'xx-correct-horse', confirm: 'xx-correct-horse' }, '当前密码', { ...rules, username: 'xx' }), null)
    // 规则先于「再输一次」检查：新密码不行就不必再核对第二遍
    assert.equal(passwordFormProblem({ current: 'x', next: 'short', confirm: '' }, '当前密码', rules)?.field, 'next')
  })
  test('启用了双因素身份认证：动态验证码那一栏最后查，位数不对在本地拦下；没有那一栏时不查', () => {
    const totp = (value: string) => ({ ...ok, secondFactor: { kind: 'totp' as const, value } })
    assert.deepEqual(passwordFormProblem(totp(''), '当前密码'), { field: 'code', message: '请输入动态验证码' })
    assert.deepEqual(passwordFormProblem(totp('12345'), '当前密码'), { field: 'code', message: '动态验证码应为 6 位' })
    assert.equal(passwordFormProblem(totp('123456'), '当前密码'), null)
    const recovery = { ...ok, secondFactor: { kind: 'recovery' as const, value: 'abcde-fghj' } }
    assert.deepEqual(passwordFormProblem(recovery, '临时密码'), { field: 'code', message: '恢复码应为 10 个字母或数字' })
    assert.equal(passwordFormProblem({ ...recovery, secondFactor: { kind: 'recovery', value: 'abcde-fghjk' } }, '临时密码'), null)
    // 前面的框先说：新密码两次不一致时不先报动态验证码
    assert.equal(passwordFormProblem({ ...totp(''), confirm: 'x' }, '当前密码')?.field, 'confirm')
  })
  test('服务端的错误落到哪个框', () => {
    assert.equal(passwordErrorField('invalid_password', '登录密码不正确'), 'current')
    assert.equal(passwordErrorField('weak_password', '密码太容易被猜到'), 'next')
    assert.equal(passwordErrorField('weak_password', '新密码不能与当前密码相同'), 'next')
    assert.equal(passwordErrorField('invalid_input', '新密码不能超过 256 个字符'), 'next')
    assert.equal(passwordErrorField('invalid_input', '当前密码不能超过 256 个字符'), 'current')
    assert.equal(passwordErrorField('invalid_totp', '动态验证码不正确'), 'code')
    assert.equal(passwordErrorField('invalid_recovery_code', '恢复码不正确或已使用'), 'code')
    assert.equal(passwordErrorField('second_factor_required', '请输入动态验证码或恢复码'), 'code')
    assert.equal(passwordErrorField('totp_code_reused', '此动态验证码已使用过'), 'code')
    assert.equal(passwordErrorField('invalid_input', '动态验证码或恢复码不能超过 32 个字符'), 'code')
    assert.equal(passwordErrorField('too_many_attempts', '尝试次数过多，请 12 分钟后再试'), null)
    assert.equal(passwordErrorField('busy', '服务器正忙，请稍后再试'), null)
    assert.equal(passwordErrorField('network_error', ''), null)
  })
})

test('身份确认的错误落到哪个框（说明用后端现在的写法）', () => {
  assert.equal(reauthErrorField('invalid_password', '登录密码不正确'), 'password')
  assert.equal(reauthErrorField('invalid_totp', '动态验证码不正确'), 'code')
  assert.equal(reauthErrorField('invalid_recovery_code', '恢复码不正确或已使用'), 'code')
  assert.equal(reauthErrorField('second_factor_required', '请输入动态验证码或恢复码'), 'code')
  // 刚用过的那一组（刚登录、刚确认过）：写在动态验证码下面，表单清空这一栏等下一组
  assert.equal(reauthErrorField('totp_code_reused', '此动态验证码已使用过'), 'code')
  assert.equal(errorCodeShown('totp_code_reused'), null)
  assert.equal(reauthErrorField('invalid_input', '动态验证码或恢复码不能超过 32 个字符'), 'code')
  assert.equal(reauthErrorField('invalid_input', '请输入密码'), 'password')
  assert.equal(reauthErrorField('totp_mandatory', '此账号必须启用双因素身份认证'), null)
  assert.equal(reauthErrorField('totp_not_enabled', '尚未启用双因素身份认证'), null)
  assert.equal(reauthErrorField('too_many_attempts', ''), null)
  assert.equal(reauthErrorField('busy', '服务器正忙，请稍后再试'), null)
})

test('不属于哪个框的错误：被限次、服务器正忙、写请求限速带代号，其余不带', () => {
  assert.equal(errorCodeShown('too_many_attempts'), 'too_many_attempts')
  assert.equal(errorCodeShown('busy'), 'busy')
  assert.equal(errorCodeShown('rate_limited'), 'rate_limited')
  assert.equal(errorCodeShown('totp_mandatory'), null)
})

describe('设置双因素身份认证：待确认的密钥的时限', () => {
  const received = AT * 1000
  test('从收到回答时起算服务端说的剩余秒数（expires_in），不看本机时钟', () => {
    assert.equal(totpDeadline(600, received), received + 600_000)
    assert.equal(totpDeadline(420, received), received + 420_000)
    // 服务端说已经没时间了（最少 0）：马上到点
    assert.equal(totpDeadline(0, received), received)
    assert.equal(totpDeadline(-3, received), received)
  })
})
