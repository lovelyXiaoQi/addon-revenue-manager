import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { Notification, NotifyCategory, NotifyChannel, NotifyDelivery } from '@/types/notify'

import {
  EMPTY_FILTER,
  canResend,
  categoriesText,
  channelErrorField,
  channelFormProblem,
  channelHealth,
  channelInput,
  channelNameProblem,
  channelPatch,
  defaultChannelCategories,
  deliveryLines,
  deliveryTag,
  historyQueryOf,
  hourText,
  needsPolling,
  notificationPath,
  notificationState,
  pendingPollMs,
  pendingTimes,
  quietRangeText,
  readHistoryFilter,
  resendable,
  secretProblem,
  selectDefaultCategories,
  settingsChanged,
  settingsErrorField,
  settingsProblem,
  testOutcome,
  waitingLabel,
  webhookProblem,
  writeHistoryFilter,
  type ChannelForm,
} from './notify-model.ts'

/** 2026-12-07 13:10 北京时间。 */
const NOW = 1_796_620_200
const HOOK = 'https://open.feishu.cn/open-apis/bot/v2/hook/abcdef1234567890'

const CATEGORIES: NotifyCategory[] = [
  { key: 'account', label: '网易账号', description: '', default: true },
  { key: 'sync', label: '流水拉取', description: '', default: true },
  { key: 'period', label: '结算期', description: '', default: true },
]

const channel = (over: Partial<NotifyChannel> = {}): NotifyChannel => ({
  id: 1,
  type: 'feishu',
  name: '团队群',
  is_active: true,
  categories: ['account', 'sync', 'period'],
  webhook: 'https://open.feishu.cn/open-apis/bot/v2/hook/ab…90',
  secret_set: true,
  config_error: '',
  last_sent_at: NOW - 600,
  last_error: '',
  last_error_at: null,
  created_at: NOW - 86_400,
  updated_at: NOW - 86_400,
  ...over,
})

const delivery = (over: Partial<NotifyDelivery> = {}): NotifyDelivery => ({
  channel_id: 1,
  channel_name: '团队群',
  channel_type: 'feishu',
  status: 'sent',
  attempts: 1,
  next_attempt_at: null,
  last_attempt_at: NOW - 60,
  sent_at: NOW - 60,
  expires_at: NOW + 86_000,
  last_error: '',
  note: '',
  manual: false,
  needs_review: false,
  provider_code: null,
  qq_reply_id: null,
  ...over,
})

const form = (over: Partial<ChannelForm> = {}): ChannelForm => ({
  name: '团队群',
  categories: ['account', 'sync'],
  webhook: HOOK,
  secret: '',
  removeSecret: false,
  active: true,
  ...over,
})

describe('安静时段、每日汇总', () => {
  test('钟点和时段的写法：跨过午夜写「次日」', () => {
    assert.equal(hourText(8), '08:00')
    assert.equal(quietRangeText(23, 8), '23:00 到次日 08:00')
    assert.equal(quietRangeText(1, 6), '01:00 到 06:00')
  })

  test('检查：开着时开始和结束不能相同；关着时可以；钟点 0–23', () => {
    const s = { quiet_enabled: true, quiet_from_hour: 8, quiet_to_hour: 8, digest_enabled: true, digest_hour: 10 }
    assert.deepEqual(settingsProblem(s), { field: 'quiet', message: '安静时段的开始和结束不能是同一个钟点' })
    assert.equal(settingsProblem({ ...s, quiet_enabled: false }), null)
    assert.equal(settingsProblem({ ...s, quiet_to_hour: 24 })?.field, 'quiet')
    assert.equal(settingsProblem({ ...s, quiet_to_hour: 7, digest_hour: -1 })?.field, 'digest')
  })

  test('服务端的错误落点；改没改过', () => {
    assert.equal(settingsErrorField('bad_quiet_hours'), 'quiet')
    assert.equal(settingsErrorField('bad_digest_hour'), 'digest')
    assert.equal(settingsErrorField('rate_limited'), null)
    const s = { quiet_enabled: true, quiet_from_hour: 23, quiet_to_hour: 8, digest_enabled: true, digest_hour: 10 }
    assert.equal(settingsChanged(s, { ...s }), false)
    assert.equal(settingsChanged(s, { ...s, digest_hour: 9 }), true)
  })
})

describe('渠道表单', () => {
  test('名称：1–32 个字符、一行、不重名（修改时不和自己比）', () => {
    const list = [channel({ id: 1, name: '团队群' }), channel({ id: 2, name: '运营群' })]
    assert.equal(channelNameProblem('  ', list, null), '请填写渠道名称')
    assert.equal(channelNameProblem('群'.repeat(33), list, null), '渠道名称应为 1–32 个字符、一行')
    assert.equal(channelNameProblem('a\nb', list, null), '渠道名称应为 1–32 个字符、一行')
    assert.equal(channelNameProblem(' 运营群 ', list, null), '渠道名称已存在')
    assert.equal(channelNameProblem('运营群', list, 2), null)
  })

  test('Webhook 地址：和后端同样的规则、同样的说明；说明里不回显填的地址', () => {
    assert.equal(webhookProblem(HOOK, true), null)
    assert.equal(webhookProblem('https://open.larksuite.com/open-apis/bot/v2/hook/abcdefgh', true), null)
    assert.equal(webhookProblem('', true), 'Webhook 地址为空')
    assert.equal(webhookProblem(`${HOOK}${'a'.repeat(512)}`, true), 'Webhook 地址超过 512 个字符')
    assert.equal(webhookProblem('http://open.feishu.cn/open-apis/bot/v2/hook/abcdef1234567890', true), 'Webhook 地址须为 https')
    assert.equal(webhookProblem('https://evil.example/open-apis/bot/v2/hook/abcdef1234567890', true), '主机须为 open.feishu.cn 或 open.larksuite.com')
    assert.equal(webhookProblem('https://open.feishu.cn/somewhere/else', true), '不是群机器人的 Webhook 地址')
    assert.equal(webhookProblem('', false), null)
    const bad = [
      'http://open.feishu.cn/open-apis/bot/v2/hook/abcdef1234567890',
      'https://evil.example/open-apis/bot/v2/hook/abcdef1234567890',
      'https://open.feishu.cn:8443/open-apis/bot/v2/hook/abcdef1234567890',
      'https://open.feishu.cn:443/open-apis/bot/v2/hook/abcdef1234567890',
      'https://u:p@open.feishu.cn/open-apis/bot/v2/hook/abcdef1234567890',
      'https://open.feishu.cn/open-apis/bot/v2/hook/abcdef1234567890?x=1',
      'https://open.feishu.cn/open-apis/bot/v2/hook/abcdef1234567890#a',
      'https://open.feishu.cn/open-apis/bot/v2/hook/short',
      'https://open.feishu.cn/somewhere/else',
      'not a url secret-token-123',
    ]
    for (const url of bad) {
      const problem = webhookProblem(url, true)
      assert.ok(problem, url)
      assert.ok(!problem.includes('abcdef1234567890') && !problem.includes('secret-token'), `回显了地址：${problem}`)
    }
    assert.match(webhookProblem(bad[2] ?? '', true) ?? '', /端口/)
    assert.match(webhookProblem(bad[3] ?? '', true) ?? '', /端口/)
  })

  test('签名密钥：可以不填；填了是 1–128 个可见 ASCII 字符（同后端的 checkFeishuSecret）', () => {
    assert.equal(secretProblem(''), null)
    assert.equal(secretProblem(' SEC123 '), null)
    assert.equal(secretProblem('x'.repeat(128)), null)
    for (const bad of ['a\nb', 'a b', '密钥', 'x'.repeat(129)]) assert.equal(secretProblem(bad), '签名密钥应为 1–128 个可见 ASCII 字符', bad)
  })

  test('整张表：先名称、再类别、地址、密钥；新建时地址必填，修改时可以空着', () => {
    assert.equal(channelFormProblem(form(), [], null), null)
    assert.equal(channelFormProblem(form({ categories: [] }), [], null)?.field, 'categories')
    assert.equal(channelFormProblem(form({ webhook: '' }), [], null)?.field, 'webhook')
    assert.equal(channelFormProblem(form({ webhook: '' }), [channel()], 1), null)
    // QQ 渠道没有地址和密钥两项：空着、填了什么都不查
    assert.equal(channelFormProblem(form({ webhook: '', secret: '密钥' }), [], null, 'qq'), null)
    assert.equal(channelFormProblem(form({ webhook: '', categories: [] }), [], null, 'qq')?.field, 'categories')
    assert.equal(channelFormProblem(form({ secret: 'a\tb' }), [], null)?.field, 'secret')
  })

  test('服务端的错误落到对应的框', () => {
    assert.equal(channelErrorField('bad_name'), 'name')
    assert.equal(channelErrorField('name_exists'), 'name')
    assert.equal(channelErrorField('bad_webhook_url'), 'webhook')
    assert.equal(channelErrorField('bad_secret'), 'secret')
    assert.equal(channelErrorField('bad_categories'), 'categories')
    assert.equal(channelErrorField('rate_limited'), null)
  })

  test('新建的请求体：类别按设置页的顺序，密钥空着不带', () => {
    assert.deepEqual(channelInput(form({ categories: ['sync', 'account'], name: ' 团队群 ' }), 'feishu', CATEGORIES), {
      type: 'feishu',
      name: '团队群',
      is_active: true,
      categories: ['account', 'sync'],
      webhook_url: HOOK,
    })
    assert.equal(channelInput(form({ secret: ' SEC ' }), 'feishu', CATEGORIES).secret, 'SEC')
    // QQ 渠道：不带地址和密钥
    assert.deepEqual(channelInput(form({ name: 'QQ 群', secret: 'SEC' }), 'qq', CATEGORIES), {
      type: 'qq',
      name: 'QQ 群',
      is_active: true,
      categories: ['account', 'sync'],
    })
  })

  test('修改的请求体：只带改了的；地址、密钥空着是不改；去掉密钥单独一项；什么都没改是 null', () => {
    const c = channel()
    const same = form({ categories: c.categories, webhook: '' })
    assert.equal(channelPatch(c, same, CATEGORIES), null)
    assert.deepEqual(channelPatch(c, { ...same, name: '运营群' }, CATEGORIES), { name: '运营群' })
    assert.deepEqual(channelPatch(c, { ...same, categories: ['period', 'account'] }, CATEGORIES), { categories: ['account', 'period'] })
    assert.deepEqual(channelPatch(c, { ...same, webhook: ` ${HOOK} ` }, CATEGORIES), { webhook_url: HOOK })
    assert.deepEqual(channelPatch(c, { ...same, removeSecret: true }, CATEGORIES), { remove_secret: true })
    // 填了新密钥就是换密钥，不再去掉
    assert.deepEqual(channelPatch(c, { ...same, removeSecret: true, secret: 'NEW' }, CATEGORIES), { secret: 'NEW' })
    // 本来就没设密钥，勾了去掉也不发
    assert.equal(channelPatch(channel({ secret_set: false }), { ...same, removeSecret: true }, CATEGORIES), null)
    // QQ 渠道：地址、密钥、去掉密钥都不带
    const qq = channel({ type: 'qq', webhook: '', secret_set: false })
    assert.equal(channelPatch(qq, { ...same, webhook: HOOK, secret: 'NEW', removeSecret: true }, CATEGORIES), null)
    assert.deepEqual(channelPatch(qq, { ...same, name: 'QQ 群', webhook: HOOK }, CATEGORIES), { name: 'QQ 群' })
  })

  test('订了哪几类的说法', () => {
    assert.equal(categoriesText(['account', 'sync', 'period'], CATEGORIES), '全部 3 类')
    assert.equal(categoriesText(['period', 'account'], CATEGORIES), '网易账号、结算期')
    assert.equal(categoriesText(['unknown'], CATEGORIES), '一类都没订')
  })

  test('新建渠道按类别的 default 预先勾选（不按键名、中文名猜）；「全选」只勾默认的，已经勾了的不默认的留着', () => {
    const withPayout: NotifyCategory[] = [
      ...CATEGORIES,
      { key: 'payout', label: '打款提醒', description: '', default: false },
      { key: 'digest', label: '每日汇总', description: '', default: true },
      { key: 'something_new', label: '以后加的', description: '', default: false },
    ]
    assert.deepEqual(defaultChannelCategories(withPayout), ['account', 'sync', 'period', 'digest'])
    assert.deepEqual(defaultChannelCategories(CATEGORIES), ['account', 'sync', 'period'])
    assert.deepEqual(selectDefaultCategories(['payout'], withPayout), ['account', 'sync', 'period', 'digest', 'payout'])
    assert.deepEqual(selectDefaultCategories(['sync'], withPayout), ['account', 'sync', 'period', 'digest'])
  })
})

describe('渠道的情况', () => {
  test('配置用不了最要紧；停用；最近失败比成功晚；正常；还没发过（只给标签，原因在渠道的其余几项里）', () => {
    assert.deepEqual(channelHealth(channel({ config_error: '渠道凭据无法用当前服务器密钥解密', is_active: false })), { tone: 'bad', label: '配置用不了' })
    assert.deepEqual(channelHealth(channel({ is_active: false })), { tone: 'neutral', label: '已停用' })
    assert.deepEqual(channelHealth(channel({ last_error: '签名校验未通过（飞书 19021）', last_error_at: NOW - 60 })), { tone: 'bad', label: '最近发送失败' })
    // 失败之后又成功了：算正常
    assert.equal(channelHealth(channel({ last_error: '签名校验未通过（飞书 19021）', last_error_at: NOW - 6000 })).label, '正常')
    assert.equal(channelHealth(channel({ last_sent_at: null })).label, '还没发过')
  })

  test('测试消息：成功只有状态；失败是代号、服务端的原因（原样）和可不可以重试（看 retryable，不看文字）', () => {
    assert.deepEqual(testOutcome({ ok: true, code: '', error: '', retryable: false }), { ok: true, code: '', text: '', retryable: false })
    const keyword = testOutcome({ ok: false, code: 'keyword_mismatch', error: '关键词校验未通过（飞书 19024），关键词必须设成「某某工作室」', retryable: false })
    assert.deepEqual(keyword, { ok: false, code: 'keyword_mismatch', text: '关键词校验未通过（飞书 19024），关键词必须设成「某某工作室」', retryable: false, label: '失败' })
    assert.deepEqual(testOutcome({ ok: false, code: 'timeout', error: '连接飞书超时', retryable: true }), { ok: false, code: 'timeout', text: '连接飞书超时', retryable: true, label: '失败' })
    // 后端以后加的代号：照样显示
    assert.deepEqual(testOutcome({ ok: false, code: 'something_new' as never, error: '新的原因', retryable: true }), {
      ok: false,
      code: 'something_new',
      text: '新的原因',
      retryable: true,
      label: '失败',
    })
    // QQ 渠道：只能被动回复，不算失败、不带服务端的那句话
    assert.deepEqual(testOutcome({ ok: false, code: 'passive_only', error: 'QQ 渠道只在群里有人 @机器人 时回复', retryable: false }), {
      ok: false,
      code: 'passive_only',
      text: '',
      retryable: false,
      passive: true,
      label: '仅被动回复',
    })
    // 这次没有真发的另外三种：中性的标签，可重试的照样标出
    assert.deepEqual(testOutcome({ ok: false, code: 'grant_unchecked', error: '还没查到目标群的主动发言授权', retryable: true }, 'qq'), {
      ok: false,
      code: 'grant_unchecked',
      text: '',
      retryable: true,
      passive: true,
      label: '授权未查到',
    })
    assert.equal(testOutcome({ ok: false, code: 'active_paused', error: '主动发送暂停中', retryable: false }, 'qq').label, '主动发送暂停中')
    assert.equal(testOutcome({ ok: false, code: 'active_paused', error: '', retryable: false }, 'qq').passive, true)
    assert.deepEqual(
      [testOutcome({ ok: false, code: 'active_backoff', error: '主动发送退避中', retryable: true }, 'qq')].map((o) => [o.passive, o.label, o.retryable]),
      [[true, '主动发送退避中', true]],
    )
    // QQ 渠道真发了：成功同飞书；失败的标签按代号给短说法，服务端的原因照样一行
    assert.deepEqual(testOutcome({ ok: true, code: '', error: '', retryable: false }, 'qq'), { ok: true, code: '', text: '', retryable: false })
    assert.deepEqual(testOutcome({ ok: false, code: 'rejected', error: 'QQ 返回未识别的错误（40034999）', retryable: false }, 'qq'), {
      ok: false,
      code: 'rejected',
      text: 'QQ 返回未识别的错误（40034999）',
      retryable: false,
      label: '腾讯拒绝',
    })
    assert.equal(testOutcome({ ok: false, code: 'network', error: 'QQ 消息的结果不明（网络）', retryable: true }, 'qq').label, '网络错误')
    assert.equal(testOutcome({ ok: false, code: 'timeout', error: '', retryable: true }, 'qq').label, '超时')
    assert.equal(testOutcome({ ok: false, code: 'http_status', error: '', retryable: true }, 'qq').label, 'HTTP 错误')
    assert.equal(testOutcome({ ok: false, code: 'rate_limited', error: 'QQ 主动消息每分钟最多 10 条', retryable: true }, 'qq').label, '限频')
    assert.equal(testOutcome({ ok: false, code: 'passive_only', error: '', retryable: false }, 'qq').passive, true)
    assert.equal(testOutcome({ ok: false, code: 'something_new' as never, error: '', retryable: false }, 'qq').label, '失败')
  })
})

describe('送达情况', () => {
  test('标签：手动重发排队、等重试、已送达、发送失败、过期', () => {
    assert.deepEqual(deliveryTag(delivery({ status: 'pending', attempts: 0 })), { tone: 'neutral', label: '等着发' })
    assert.deepEqual(deliveryTag(delivery({ status: 'pending', attempts: 2 })), { tone: 'warn', label: '等着重试' })
    assert.equal(deliveryTag(delivery({ status: 'pending', manual: true })).label, '重发排队中')
    assert.equal(deliveryTag(delivery({ status: 'sent' })).tone, 'ok')
    assert.equal(deliveryTag(delivery({ status: 'failed' })).tone, 'bad')
    assert.equal(deliveryTag(delivery({ status: 'expired' })).label, '过期没发出去')
    assert.equal(deliveryTag(delivery({ status: 'held' })).label, '暂存')
    // QQ 渠道上结果待核的（status 还是 held）
    assert.deepEqual(deliveryTag(delivery({ status: 'held', needs_review: true })), { tone: 'warn', label: '待核' })
  })

  test('说明：后端写好的现状原样在前；前端不另写一句状态（标签上有），只补时刻、等重试的次数和原因', () => {
    const quiet = deliveryLines(delivery({ status: 'pending', attempts: 0, sent_at: null, next_attempt_at: NOW + 3600, note: '安静时段 23:00–08:00，08:00 发送' }), NOW)
    assert.deepEqual(quiet, ['安静时段 23:00–08:00，08:00 发送'])
    const retrying = deliveryLines(delivery({ status: 'pending', attempts: 2, sent_at: null, next_attempt_at: NOW + 600, last_error: '连接飞书超时' }), NOW)
    assert.deepEqual(retrying, ['13:20 发', '已试 2 次', '原因：连接飞书超时'])
    assert.deepEqual(deliveryLines(delivery(), NOW), ['13:09 送达'])
    const noRetry = deliveryLines(delivery({ status: 'failed', attempts: 1, sent_at: null, note: '不可重试的错误，不再自动重试', last_error: '签名校验未通过（飞书 19021）' }), NOW)
    assert.deepEqual(noRetry, ['不可重试的错误，不再自动重试', '原因：签名校验未通过（飞书 19021）'])
    const gaveUp = deliveryLines(delivery({ status: 'failed', attempts: 6, sent_at: null, note: '发送 6 次未成功，不再自动重试', last_error: '飞书限流（HTTP 429）' }), NOW)
    assert.deepEqual(gaveUp, ['发送 6 次未成功，不再自动重试', '原因：飞书限流（HTTP 429）'])
    // 没有说明的失败、过期：标签已经说了，不补「不再自动重试」「24 小时未送达」之类的话
    assert.deepEqual(deliveryLines(delivery({ status: 'failed', attempts: 6, sent_at: null, last_error: '连接飞书失败：dial tcp: i/o timeout' }), NOW), ['原因：连接飞书失败：dial tcp: i/o timeout'])
    assert.deepEqual(deliveryLines(delivery({ status: 'expired', attempts: 0, sent_at: null }), NOW), [])
  })

  test('能不能重发：失败、过期的，渠道还在且启用，这种通知还在往外发', () => {
    const channels = [channel({ id: 1 }), channel({ id: 2, is_active: false })]
    const live = { kind: 'statement_new' }
    assert.equal(canResend(live, delivery({ status: 'failed' }), channels), true)
    assert.equal(canResend(live, delivery({ status: 'expired' }), channels), true)
    assert.equal(canResend(live, delivery({ status: 'sent' }), channels), false)
    assert.equal(canResend(live, delivery({ status: 'failed', channel_id: 2 }), channels), false)
    assert.equal(canResend(live, delivery({ status: 'failed', channel_id: 9 }), channels), false)
    const n = { kind: 'listing_new', deliveries: [delivery({ status: 'failed' }), delivery({ channel_id: 2, status: 'failed' }), delivery({ status: 'sent' })] }
    assert.equal(resendable(n, channels).length, 1)
    // 不再往外发的两种（后端重发回 409 kind_retired）：过期、失败的都不给重发
    const expired = delivery({ status: 'expired', attempts: 0, sent_at: null, note: '这种通知已不再发送' })
    for (const kind of ['bank_missing', 'bank_filled']) {
      assert.equal(canResend({ kind }, expired, channels), false, kind)
      assert.equal(canResend({ kind }, delivery({ status: 'failed' }), channels), false, kind)
      assert.deepEqual(resendable({ kind, deliveries: [expired, delivery({ status: 'failed' })] }, channels), [], kind)
    }
    // 说明照后端的原样显示
    assert.deepEqual(deliveryTag(expired), { tone: 'warn', label: '过期没发出去' })
    assert.deepEqual(deliveryLines(expired, NOW), ['这种通知已不再发送'])
  })

  test('一条通知总的情况；有正在发、刚重发的就接着刷新', () => {
    assert.equal(notificationState({ deliveries: [], waiting_for_channel: true }).label, '等渠道')
    assert.equal(notificationState({ deliveries: [], waiting_for_channel: false }).label, '没有渠道收')
    assert.equal(notificationState({ deliveries: [delivery(), delivery({ status: 'failed' })], waiting_for_channel: false }).tone, 'bad')
    assert.equal(notificationState({ deliveries: [delivery({ status: 'pending' })], waiting_for_channel: false }).label, '等着发')
    assert.equal(notificationState({ deliveries: [delivery({ status: 'pending' }), delivery({ status: 'sending' })], waiting_for_channel: false }).label, '正在发')
    assert.equal(notificationState({ deliveries: [delivery()], waiting_for_channel: false }).label, '已送达')
    assert.deepEqual(notificationState({ deliveries: [delivery(), delivery({ status: 'held', needs_review: true })], waiting_for_channel: false }), {
      tone: 'warn',
      label: '有待核',
    })
    // 发送失败比待核要紧
    assert.equal(notificationState({ deliveries: [delivery({ status: 'failed' }), delivery({ status: 'held', needs_review: true })], waiting_for_channel: false }).label, '有渠道没发出去')
    const items: Pick<Notification, 'deliveries'>[] = [{ deliveries: [delivery()] }]
    assert.equal(needsPolling(items, NOW), false)
    assert.equal(needsPolling([{ deliveries: [delivery({ status: 'pending', manual: true, next_attempt_at: NOW + 3600 })] }], NOW), true)
    assert.equal(needsPolling([{ deliveries: [delivery({ status: 'sending' })] }], NOW), true)
    // 新建渠道补发的、马上到点的：盯着刷新
    assert.equal(needsPolling([{ deliveries: [delivery({ status: 'pending', next_attempt_at: NOW + 20 })] }], NOW), true)
    assert.equal(needsPolling([{ deliveries: [delivery({ status: 'pending', next_attempt_at: null })] }], NOW), true)
    // 安静时段推迟到早上、半小时后才重试的：不用一直刷新
    assert.equal(needsPolling([{ deliveries: [delivery({ status: 'pending', next_attempt_at: NOW + 9 * 3600 })] }], NOW), false)
    assert.equal(needsPolling([{ deliveries: [delivery({ status: 'pending', attempts: 3, next_attempt_at: NOW + 1800 })] }], NOW), false)
  })
})

describe('最近的通知：筛选', () => {
  test('地址栏读写；不合规的当作没写；别的参数原样留着', () => {
    assert.deepEqual(readHistoryFilter(new URLSearchParams('category=sync&channel=3&failed=1')), { category: 'sync', channel: 3, failed: true, review: false })
    assert.equal(readHistoryFilter(new URLSearchParams('review=1')).review, true)
    assert.equal(readHistoryFilter(new URLSearchParams('review=true')).review, false)
    assert.deepEqual(readHistoryFilter(new URLSearchParams('category=Bad!&channel=0&failed=yes')), EMPTY_FILTER)
    const next = writeHistoryFilter(new URLSearchParams('x=1&category=sync'), { channel: 2, category: '' })
    assert.equal(next.toString(), 'x=1&channel=2')
    assert.equal(writeHistoryFilter(next, { channel: null, failed: true }).toString(), 'x=1&failed=1')
    assert.equal(writeHistoryFilter(new URLSearchParams('review=1'), { review: false }).toString(), '')
    assert.equal(writeHistoryFilter(new URLSearchParams(), { review: true }).toString(), 'review=1')
  })

  test('筛选 → 查询参数', () => {
    assert.deepEqual(historyQueryOf(EMPTY_FILTER), {})
    assert.deepEqual(historyQueryOf({ category: 'sync', channel: 2, failed: true, review: false }), { category: 'sync', channel_id: 2, failed: true })
    assert.deepEqual(historyQueryOf({ ...EMPTY_FILTER, channel: 5, review: true }), { channel_id: 5, review: true })
  })
})

describe('排着的通知', () => {
  test('在等什么：认识的四种有中文标签，后端以后加的原样给出', () => {
    assert.equal(waitingLabel('confirm'), '确认中')
    assert.equal(waitingLabel('reason'), '待取原因')
    assert.equal(waitingLabel('gather'), '合并中')
    assert.equal(waitingLabel('cooldown'), '间隔中')
    assert.equal(waitingLabel('something_new'), 'something_new')
  })

  test('预计几点发出；安静时段里推迟送到渠道时多说一句', () => {
    assert.deepEqual(pendingTimes({ send_at: NOW + 60, deliver_at: NOW + 60 }, NOW), { send: '13:11', deliver: null })
    assert.deepEqual(pendingTimes({ send_at: NOW + 60, deliver_at: NOW + 3600 }, NOW), { send: '13:11', deliver: '14:10' })
  })

  test('多久再取一次：没有排着的不取；到最早那件预计建成后 5 秒，最短 5 秒、最长 30 秒', () => {
    const nowMs = NOW * 1000
    assert.equal(pendingPollMs([], nowMs), false)
    assert.equal(pendingPollMs(undefined, nowMs), false)
    assert.equal(pendingPollMs([{ send_at: NOW + 10 }, { send_at: NOW + 600 }], nowMs), 15_000)
    assert.equal(pendingPollMs([{ send_at: NOW - 100 }], nowMs), 5_000)
    assert.equal(pendingPollMs([{ send_at: NOW + 3600 }], nowMs), 30_000)
  })
})

/** 只带一件事的通知。 */
const n = (kind: string, item: Notification['items'][number]) => ({ kind, items: [item] })

describe('通知点过去的页面', () => {
  test('发往网易的几种去提交详情；作品操作结果不明去组件页的发布标签并定位到那次操作；未了结的新建去上传页顶上的面板；别的用后端的地址', () => {
    assert.equal(notificationPath(n('send_unknown', { submission_id: 45 })), '/uploads/45')
    assert.equal(notificationPath(n('send_failed', { submission_id: 41, code: 'netease_rejected', fields: ['item_name'] })), '/uploads/41')
    assert.equal(notificationPath(n('send_commit_waiting', { submission_id: 38, valid_until: 1 })), '/uploads/38')
    assert.equal(notificationPath(n('work_op_unknown', { component_id: 5, operation_id: 21, operation: 'cancel_appoint', code: 'unexpected_online' })), '/components/5?tab=release#work-op-21')
    assert.equal(notificationPath(n('uncertain_create_open', { account_id: 2, count: 5 })), '/uploads?uncertain_account=2')
    assert.equal(notificationPath(n('submission_sent', { submission_id: 40 })), null)
    assert.equal(notificationPath({ kind: 'send_failed', items: [] }), null)
  })
})
