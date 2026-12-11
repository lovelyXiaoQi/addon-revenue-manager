import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { NeteaseAccount, NeteaseChallenge } from '@/types/system'
import type { SyncStateRow } from '@/types/sync'

import {
  accountActions,
  accountSyncSummary,
  challengeDeadline,
  confirmConsequence,
  formatCountdown,
  hasCredentials,
  initialLoginFlow,
  labelProblem,
  loginErrorField,
  loginFormProblem,
  loginReducer,
  moveAccount,
  nextSortOrder,
  parseCaptchaMessage,
  remainingMs,
  sessionTag,
  sortAccounts,
  type LoginEvent,
  type LoginFlow,
} from './accounts-model.ts'

/** 版式稿里的「现在」：2026-12-07 13:10 北京时间。 */
const NOW = 1_796_620_200

const account = (over: Partial<NeteaseAccount> = {}): NeteaseAccount => ({
  id: 1,
  label: '账号 1',
  email_masked: 'a1***@163.com',
  has_password: true,
  session_state: 'ok',
  nickname: '开发一号',
  last_login_at: NOW - 86_400,
  last_ok_at: NOW,
  last_error: '',
  last_error_code: '',
  last_error_at: null,
  is_active: true,
  sort_order: 1,
  identity_blocked: false,
  component_count: 3,
  uncertain_creates_open: 0,
  ...over,
})

/** 安全验证页发来的 validate 消息。 */
const msg = (validate: unknown) => parseCaptchaMessage({ source: 'netease-captcha', type: 'validate', validate })

/** 依次把事件交给状态机。 */
const step = (flow: LoginFlow, ...events: LoginEvent[]) => events.reduce(loginReducer, flow)

const challenge = (over: Partial<NeteaseChallenge> = {}): NeteaseChallenge => ({
  id: 'CH1',
  kind: 'slide',
  captcha_id: '0123456789abcdef0123456789abcdef',
  expires_at: NOW + 300,
  expires_in: 300,
  ...over,
})

describe('登录状态', () => {
  test('四种状态的标签：失效和出错都是要处理的', () => {
    assert.deepEqual(sessionTag('none'), { tone: 'neutral', label: '无凭据' })
    assert.deepEqual(sessionTag('ok'), { tone: 'ok', label: '登录正常' })
    assert.deepEqual(sessionTag('expired'), { tone: 'bad', label: '登录失效' })
    assert.deepEqual(sessionTag('error'), { tone: 'bad', label: '检查失败' })
  })

  test('卡片上的操作：要处理的状态只露出一个恢复动作；没保存密码就没有「重新登录」；刷新作品列表要 sync.manage', () => {
    assert.deepEqual(accountActions(account({ session_state: 'ok' }), true), {
      buttons: ['check', 'refresh'],
      primary: null,
      more: ['login', 'cookie', 'relogin'],
    })
    assert.deepEqual(accountActions(account({ session_state: 'ok' }), false).buttons, ['check'])
    assert.deepEqual(accountActions(account({ session_state: 'expired', has_password: true }), true), {
      buttons: ['relogin'],
      primary: 'relogin',
      more: ['login', 'cookie', 'check'],
    })
    const noPassword = accountActions(account({ session_state: 'expired', has_password: false }), true)
    assert.deepEqual(noPassword.buttons, ['login', 'cookie'])
    assert.ok(!noPassword.more.includes('relogin'))
    assert.deepEqual(accountActions(account({ session_state: 'none', has_password: false }), true), {
      buttons: ['login', 'cookie'],
      primary: 'login',
      more: [],
    })
    assert.deepEqual(accountActions(account({ session_state: 'error', has_password: false }), true), {
      buttons: ['check'],
      primary: 'check',
      more: ['login', 'cookie', 'refresh'],
    })
    // 停用的：只露出「启用」，刷新作品列表不可用（服务端会说已停用）
    assert.deepEqual(accountActions(account({ is_active: false, session_state: 'ok' }), true), {
      buttons: ['activate'],
      primary: 'activate',
      more: ['login', 'cookie', 'relogin', 'check'],
    })
  })

  test('停用、清除凭据的后果：一句，带组件个数；不知道个数时不说', () => {
    assert.equal(confirmConsequence('deactivate', '账号 2', 4), '「账号 2」下 4 个组件将停止拉取流水和登录检查，凭据与已拉到的流水保留。')
    assert.equal(confirmConsequence('deactivate', '账号 2', null), '「账号 2」将停止拉取流水和登录检查，凭据与已拉到的流水保留。')
    assert.equal(confirmConsequence('clear', '账号 2', 4), '将清除「账号 2」的邮箱、密码和会话，待完成的安全验证也将失效，4 个组件拉不到流水。')
    assert.equal(confirmConsequence('clear', '账号 2', 0), '将清除「账号 2」的邮箱、密码和会话，待完成的安全验证也将失效。')
  })

  test('有凭据才能清除', () => {
    assert.equal(hasCredentials(account({ session_state: 'none', has_password: false, email_masked: '' })), false)
    assert.equal(hasCredentials(account({ session_state: 'expired', has_password: false, email_masked: '' })), true)
    assert.equal(hasCredentials(account({ session_state: 'none', has_password: true })), true)
  })
})

describe('排序与调整顺序', () => {
  const list = [
    account({ id: 3, sort_order: 2 }),
    account({ id: 1, sort_order: 1 }),
    account({ id: 2, sort_order: 2 }),
  ]

  test('排序号小的在前，相同的按 id', () => {
    assert.deepEqual(
      sortAccounts(list).map((a) => a.id),
      [1, 2, 3],
    )
  })

  test('往后挪：按新顺序重新编号，只改变了的那几个；排序号重复时也换得了位置', () => {
    // 原顺序 1(1) 2(2) 3(2) → 2 往后挪 → 1 3 2 → 编号 1 2 3：账号 2 → 3（账号 3 原来就是 2，不用改）
    assert.deepEqual(moveAccount(list, 2, 1), [{ id: 2, sort_order: 3 }])
    // 3 往前挪 → 1 3 2
    assert.deepEqual(moveAccount(list, 3, -1), [{ id: 2, sort_order: 3 }])
  })

  test('排序号乱的时候整体重新编号', () => {
    const messy = [account({ id: 1, sort_order: 0 }), account({ id: 2, sort_order: 0 }), account({ id: 3, sort_order: 50 })]
    assert.deepEqual(moveAccount(messy, 3, -1), [
      { id: 1, sort_order: 1 },
      { id: 3, sort_order: 2 },
      { id: 2, sort_order: 3 },
    ])
  })

  test('到头了、找不到时什么也不改', () => {
    assert.deepEqual(moveAccount(list, 1, -1), [])
    assert.deepEqual(moveAccount(list, 3, 1), [])
    assert.deepEqual(moveAccount(list, 99, 1), [])
  })

  test('新建的排在最后', () => {
    assert.equal(nextSortOrder(list), 3)
    assert.equal(nextSortOrder([]), 1)
    assert.equal(nextSortOrder([account({ sort_order: -5 })]), 1)
  })
})

describe('账号名称与登录表单', () => {
  const list = [account({ id: 1, label: '账号 1' }), account({ id: 2, label: '账号 2' })]

  test('名称：去掉首尾空白后 1–32 个字、一行、不重名（改名时不和自己比）', () => {
    assert.equal(labelProblem('  ', list, null), '请填写账号名称')
    assert.equal(labelProblem('账'.repeat(32), list, null), null)
    assert.equal(labelProblem('账'.repeat(33), list, null), '账号名称最多 32 个字')
    assert.equal(labelProblem('a\nb', list, null), '账号名称只能是一行文本')
    assert.equal(labelProblem(' 账号 2 ', list, null), '已经有叫「账号 2」的账号了')
    assert.equal(labelProblem('账号 2', list, 2), null)
  })

  test('表单：邮箱 3–100 个字符、一行；密码不能空、最多 128 个字符（空格算密码的一部分）', () => {
    assert.deepEqual(loginFormProblem('', 'x'), { field: 'email', message: '请填写网易账号（邮箱）' })
    assert.deepEqual(loginFormProblem('ab', 'x'), { field: 'email', message: '邮箱应为 3–100 个字符' })
    assert.deepEqual(loginFormProblem('a@b.c', ''), { field: 'password', message: '请输入密码' })
    assert.deepEqual(loginFormProblem('a@b.c', 'p'.repeat(129)), { field: 'password', message: '密码不能超过 128 个字符' })
    assert.equal(loginFormProblem(' a@b.c ', '  '), null)
  })

  test('服务端的 invalid_input 落到邮箱或密码框；网易拒绝不落到框上', () => {
    assert.equal(loginErrorField('invalid_input', '邮箱应为 3–100 个字符'), 'email')
    assert.equal(loginErrorField('invalid_input', '请输入密码'), 'password')
    assert.equal(loginErrorField('netease_login_failed', '密码错误'), null)
  })
})

describe('安全验证页的消息', () => {
  test('只认 source 为 netease-captcha、五种 type（挑战已经不在时服务端那一页发 expired）', () => {
    assert.deepEqual(parseCaptchaMessage({ source: 'netease-captcha', type: 'ready' }), { type: 'ready' })
    assert.deepEqual(parseCaptchaMessage({ source: 'netease-captcha', type: 'expired' }), { type: 'expired' })
    assert.deepEqual(parseCaptchaMessage({ source: 'netease-captcha', type: 'failed' }), { type: 'failed' })
    assert.deepEqual(parseCaptchaMessage({ source: 'netease-captcha', type: 'error' }), { type: 'error' })
    assert.deepEqual(parseCaptchaMessage({ source: 'netease-captcha', type: 'validate', validate: ' tok ' }), {
      type: 'validate',
      validate: 'tok',
    })
  })

  test('来源字段不对、类型不认识、不是对象的一律不理', () => {
    assert.equal(parseCaptchaMessage({ source: 'other', type: 'ready' }), null)
    assert.equal(parseCaptchaMessage({ type: 'ready' }), null)
    assert.equal(parseCaptchaMessage({ source: 'netease-captcha', type: 'done' }), null)
    assert.equal(parseCaptchaMessage('netease-captcha'), null)
    assert.equal(parseCaptchaMessage(null), null)
    assert.equal(parseCaptchaMessage([{ source: 'netease-captcha', type: 'ready' }]), null)
  })

  test('validate 要是非空、不超过 4096 个字符、一行的字符串', () => {
    assert.equal(msg(''), null)
    assert.equal(msg('   '), null)
    assert.equal(msg(42), null)
    assert.equal(msg('a\nb'), null)
    assert.equal(msg('x'.repeat(4097)), null)
    assert.deepEqual(msg('x'.repeat(4096)), { type: 'validate', validate: 'x'.repeat(4096) })
  })
})

describe('挑战的截止时间与倒计时', () => {
  const received = NOW * 1000

  test('从收到挑战时起算服务端说的剩余秒数（expires_in），不看本机时钟', () => {
    assert.equal(challengeDeadline(300, received), received + 300_000)
    // 第二道题、或者回答慢了：服务端说只剩 180 秒就是 180 秒
    assert.equal(challengeDeadline(180, received), received + 180_000)
    // 服务端说已经没时间了（最少 0）：马上到点
    assert.equal(challengeDeadline(0, received), received)
    assert.equal(challengeDeadline(-5, received), received)
  })

  test('倒计时：不足一秒按一秒算，到 0 才算到点', () => {
    assert.equal(formatCountdown(300_000), '5:00')
    assert.equal(formatCountdown(299_001), '5:00')
    assert.equal(formatCountdown(299_000), '4:59')
    assert.equal(formatCountdown(65_000), '1:05')
    assert.equal(formatCountdown(500), '0:01')
    assert.equal(formatCountdown(0), '0:00')
    assert.equal(formatCountdown(-5), '0:00')
    assert.equal(remainingMs(1000, 400), 600)
    assert.equal(remainingMs(1000, 4000), 0)
  })
})

describe('登录流程', () => {
  const at = NOW * 1000

  test('邮箱密码登录：填表 → 发送 → 直接登录好由调用方关掉；要安全验证时进入第一道', () => {
    const flow = step(initialLoginFlow('login'), { type: 'send' })
    assert.equal(flow.phase, 'sending')
    const captcha = loginReducer(flow, { type: 'challenge', challenge: challenge(), receivedAt: at })
    assert.equal(captcha.phase, 'captcha')
    assert.equal(captcha.round, 1)
    assert.equal(captcha.frame, 'loading')
    assert.equal(captcha.deadline, at + 300_000)
    assert.equal(captcha.notice, null)
  })

  test('网易拒绝：邮箱密码登录回到表单，原因原样写出来；重新登录停在失败', () => {
    const login = step(initialLoginFlow('login'), { type: 'send' }, { type: 'error', code: 'netease_login_failed', message: '账号或密码错误' })
    assert.equal(login.phase, 'form')
    assert.deepEqual(login.problem, { field: null, message: '账号或密码错误' })
    const field = step(initialLoginFlow('login'), { type: 'send' }, { type: 'error', code: 'invalid_input', message: '邮箱应为 3–100 个字符' })
    assert.deepEqual(field.problem, { field: 'email', message: '邮箱应为 3–100 个字符' })
    const relogin = step(initialLoginFlow('relogin'), { type: 'error', code: 'netease_login_failed', message: '未保存密码' })
    assert.equal(relogin.phase, 'failed')
    assert.equal(relogin.problem?.message, '未保存密码')
  })

  test('原来的会话核对不了网易身份（netease_identity_unverified）：回到表单，原话写在按钮上面，出现「确认是同一个网易账号」', () => {
    const message = '这个账号已有作品，未记录网易身份，原来的会话无法核对网易身份，未保存'
    assert.equal(initialLoginFlow('login').sameAccount, false)
    const flow = step(initialLoginFlow('login'), { type: 'send' }, { type: 'error', code: 'netease_identity_unverified', message })
    assert.deepEqual([flow.phase, flow.problem, flow.sameAccount], ['form', { field: null, message }, true])
    // 勾上重发：还在这一次登录里，勾选框一直在；重新打开对话框才没有
    assert.equal(step(flow, { type: 'send' }).sameAccount, true)
    assert.equal(loginReducer(flow, { type: 'open', via: 'login' }).sameAccount, false)
    // 交安全验证时才说：这次登录结束、回到表单，同样出现勾选框
    const answering = step(initialLoginFlow('login'), { type: 'send' }, { type: 'challenge', challenge: challenge(), receivedAt: at }, { type: 'send' })
    const back = loginReducer(answering, { type: 'error', code: 'netease_identity_unverified', message })
    assert.deepEqual([back.phase, back.challenge, back.sameAccount], ['form', null, true])
  })

  test('安全验证页：ready 之后可以做；无感验证没通过要重新加载，滑块没通过只提醒一句', () => {
    const slide = step(initialLoginFlow('relogin'), { type: 'challenge', challenge: challenge(), receivedAt: at })
    assert.equal(loginReducer(slide, { type: 'frame', message: { type: 'ready' } }).frame, 'ready')
    assert.equal(loginReducer(slide, { type: 'frame', message: { type: 'error' } }).frame, 'error')
    const missed = loginReducer(slide, { type: 'frame', message: { type: 'failed' } })
    assert.equal(missed.frame, 'ready')
    assert.equal(missed.notice, '未通过，已换一道')
    const smart = step(initialLoginFlow('relogin'), { type: 'challenge', challenge: challenge({ kind: 'smart' }), receivedAt: at })
    assert.equal(loginReducer(smart, { type: 'frame', message: { type: 'failed' } }).frame, 'failed')
  })

  test('迟迟收不到 ready 时提示；已经 ready 的不受影响；重新加载换一个 frameKey', () => {
    const flow = step(initialLoginFlow('login'), { type: 'send' }, { type: 'challenge', challenge: challenge(), receivedAt: at })
    const slow = loginReducer(flow, { type: 'frame-slow' })
    assert.equal(slow.frame, 'slow')
    const ready = loginReducer(flow, { type: 'frame', message: { type: 'ready' } })
    assert.equal(loginReducer(ready, { type: 'frame-slow' }).frame, 'ready')
    const reloaded = loginReducer(slow, { type: 'reload-frame' })
    assert.equal(reloaded.frame, 'loading')
    assert.equal(reloaded.frameKey, slow.frameKey + 1)
  })

  test('回答之后又来一道：第二道换新的挑战和截止时间，轮次加一', () => {
    const first = step(initialLoginFlow('login'), { type: 'send' }, { type: 'challenge', challenge: challenge(), receivedAt: at })
    const answering = loginReducer(first, { type: 'send' })
    assert.equal(answering.phase, 'answering')
    const second = loginReducer(answering, {
      type: 'challenge',
      challenge: challenge({ id: 'CH2', kind: 'click', expires_at: NOW + 500, expires_in: 400 }),
      receivedAt: at + 100_000,
    })
    assert.equal(second.phase, 'captcha')
    assert.equal(second.round, 2)
    assert.equal(second.challenge?.id, 'CH2')
    // 收到第二道的时刻（at + 100 秒）加上它的 expires_in（400 秒）
    assert.equal(second.deadline, at + 500_000)
    assert.notEqual(second.frameKey, first.frameKey)
    assert.equal(second.notice, null)
  })

  test('到点就过期；正在交验证结果时不算（以服务端的回答为准）；服务端说过期也过期', () => {
    const flow = step(initialLoginFlow('login'), { type: 'send' }, { type: 'challenge', challenge: challenge(), receivedAt: at })
    assert.equal(loginReducer(flow, { type: 'tick', now: at + 299_999 }).phase, 'captcha')
    assert.equal(loginReducer(flow, { type: 'tick', now: at + 300_000 }).phase, 'expired')
    const answering = loginReducer(flow, { type: 'send' })
    assert.equal(loginReducer(answering, { type: 'tick', now: at + 999_999 }).phase, 'answering')
    const expired = loginReducer(answering, { type: 'error', code: 'netease_challenge_expired', message: '安全验证已过期' })
    assert.equal(expired.phase, 'expired')
    // 过期后重新发起：邮箱密码登录回到空表单，重新登录直接再发
    assert.deepEqual(loginReducer(expired, { type: 'restart' }), initialLoginFlow('login'))
    const relogin = step(initialLoginFlow('relogin'), { type: 'challenge', challenge: challenge(), receivedAt: at }, { type: 'tick', now: at + 400_000 })
    assert.equal(loginReducer(relogin, { type: 'restart' }).phase, 'sending')
  })

  test('回答时网易拒绝、凭据中途被改：这次登录结束；格式不对、连不上：换一页安全验证再做', () => {
    const answering = step(initialLoginFlow('login'), { type: 'send' }, { type: 'challenge', challenge: challenge(), receivedAt: at }, { type: 'send' })
    const refused = loginReducer(answering, { type: 'error', code: 'netease_login_failed', message: '密码错误' })
    assert.equal(refused.phase, 'form')
    assert.equal(refused.challenge, null)
    const changed = loginReducer(answering, { type: 'error', code: 'netease_credentials_changed', message: '等待验证期间…' })
    assert.equal(changed.phase, 'form')
    const retry = loginReducer(answering, { type: 'error', code: 'network_error', message: '无法连接服务器，请检查网络后重试' })
    assert.equal(retry.phase, 'captcha')
    assert.equal(retry.frame, 'loading')
    assert.equal(retry.frameKey, answering.frameKey + 1)
    assert.equal(retry.problem?.message, '无法连接服务器，请检查网络后重试')
  })

  test('取消了身份确认：邮箱密码登录回到表单、不写错误；交安全验证时换一页安全验证、挑战不变；重新登录不动（由对话框关掉）', () => {
    const sending = loginReducer(initialLoginFlow('login'), { type: 'send' })
    const form = loginReducer(sending, { type: 'cancelled' })
    assert.equal(form.phase, 'form')
    assert.equal(form.problem, null)
    const answering = step(initialLoginFlow('login'), { type: 'send' }, { type: 'challenge', challenge: challenge(), receivedAt: at }, { type: 'send' })
    const back = loginReducer(answering, { type: 'cancelled' })
    assert.equal(back.phase, 'captcha')
    assert.equal(back.challenge, answering.challenge)
    assert.equal(back.round, answering.round)
    assert.equal(back.frameKey, answering.frameKey + 1)
    assert.equal(back.problem, null)
    const relogin = initialLoginFlow('relogin')
    assert.equal(loginReducer(relogin, { type: 'cancelled' }), relogin)
  })

  test('安全验证页说这道验证已经不在了（expired）：不等倒计时，直接进「已过期」', () => {
    const flow = step(initialLoginFlow('login'), { type: 'send' }, { type: 'challenge', challenge: challenge(), receivedAt: at })
    const expired = loginReducer(flow, { type: 'frame', message: { type: 'expired' } })
    assert.equal(expired.phase, 'expired')
    assert.equal(expired.problem, null)
  })

  test('用保存的密码重新登录、可账号没保存密码（netease_no_password）：改成邮箱密码登录的表单，上方是服务端原话', () => {
    const flow = loginReducer(initialLoginFlow('relogin'), {
      type: 'error',
      code: 'netease_no_password',
      message: '未保存密码',
    })
    assert.equal(flow.via, 'login')
    assert.equal(flow.phase, 'form')
    assert.equal(flow.problem, null)
    assert.equal(flow.notice, '未保存密码')
  })

  test('安全验证页的消息只在等人做题时才理（交答案的路上、过期以后都不理）', () => {
    const answering = step(initialLoginFlow('login'), { type: 'send' }, { type: 'challenge', challenge: challenge(), receivedAt: at }, { type: 'send' })
    assert.equal(loginReducer(answering, { type: 'frame', message: { type: 'error' } }), answering)
  })
})

describe('账号下组件的拉取摘要', () => {
  const row = (over: Partial<SyncStateRow>): SyncStateRow => ({
    component_id: 1,
    component_name: '齿轮工坊',
    item_id: '4620358102664791375',
    account_id: 1,
    platform: 'pe',
    skip_sync: false,
    missing_since: null,
    never_listed: false,
    last_attempt_at: NOW,
    last_success_at: NOW,
    last_error: '',
    last_error_code: '',
    failures: 0,
    next_due_at: NOW + 1800,
    synced_from: '2026-08-23',
    synced_to: '2026-12-07',
    covered_through: '2026-12-07',
    recent_missing_days: 0,
    recent_disputed_days: 0,
    ...over,
  })
  const rows = [
    row({ component_id: 1, platform: 'pe' }),
    row({ component_id: 1, platform: 'pc', last_success_at: NOW - 600 }),
    row({ component_id: 6, skip_sync: true, last_success_at: 0 }),
    row({ component_id: 3, failures: 2, last_success_at: NOW - 5400 }),
    row({ component_id: 9, account_id: 2, last_success_at: NOW + 60 }),
  ]

  test('组件个数用接口给的；失败按「组件 × 平台」、最近成功取最新的', () => {
    assert.deepEqual(accountSyncSummary(account({ id: 1, component_count: 3 }), rows), {
      components: 3,
      unlisted: 0,
      sync: { pulled: 3, failing: 1, lastSuccessAt: NOW },
    })
  })

  test('没有拉取状态（没有 sync.manage、还没取到）时只说组件个数', () => {
    assert.deepEqual(accountSyncSummary(account({ component_count: 5 }), undefined), { components: 5, unlisted: 0, sync: null })
  })

  test('从未上架的单数，不算进组件个数；它们的「组件 × 平台」失败了也不算连续失败', () => {
    const withNever = [...rows, row({ component_id: 11, failures: 3, last_success_at: 0 })]
    const listing = { unlisted: 1, isUnlisted: (r: { component_id: number }) => r.component_id === 11 }
    const s = accountSyncSummary(account({ id: 1, component_count: 4 }), withNever, listing)
    assert.deepEqual([s.components, s.unlisted, s.sync?.failing], [3, 1, 1])
  })

  test('没有组件、都不拉、从没成功过：按字段给出，不拼句子', () => {
    assert.deepEqual(accountSyncSummary(account({ id: 7, component_count: 0 }), rows), { components: 0, unlisted: 0, sync: { pulled: 0, failing: 0, lastSuccessAt: 0 } })
    const skipped = [row({ skip_sync: true, last_success_at: 0 })]
    assert.deepEqual(accountSyncSummary(account({ component_count: 1 }), skipped).sync, { pulled: 0, failing: 0, lastSuccessAt: 0 })
    const never = [row({ last_success_at: 0, last_attempt_at: 0 })]
    assert.deepEqual(accountSyncSummary(account({ component_count: 1 }), never).sync, { pulled: 1, failing: 0, lastSuccessAt: 0 })
  })
})
