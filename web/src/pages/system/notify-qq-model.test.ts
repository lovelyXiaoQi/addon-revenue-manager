import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { Notification, NotifyDelivery, QqBot, QqPanel } from '@/types/notify'

import {
  activeRetry,
  activeTag,
  channelEntryPlace,
  confirmSentence,
  connectionTag,
  countsText,
  grantTag,
  panelFailure,
  panelLine,
  panelOffReason,
  panelRetry,
  panelRetryText,
  panelSyncAvailable,
  panelSyncError,
  panelSyncToast,
  problemLabel,
  qqBotInput,
  qqChannelEntry,
  qqErrorField,
  qqFormInitial,
  qqFormProblem,
  qqPollMs,
  remainingText,
  reviewLines,
  secretRequired,
  targetActionLabel,
  targetCodeBlock,
  targetConfirmedSince,
  targetConfirmedText,
  targetTag,
  type QqForm,
} from './notify-qq-model.ts'

/** 2026-12-07 13:10 北京时间。 */
const NOW = 1_796_620_200

function bot(over: Partial<QqBot> = {}): QqBot {
  return {
    configured: true,
    app_id: '102345678',
    secret_set: true,
    enabled: true,
    running: true,
    max_replies: 5,
    active_send: true,
    updated_at: NOW - 86_400,
    channel_id: null,
    connection: {
      state: 'online',
      reason: '',
      close_code: 0,
      since: NOW - 3600,
      next_attempt_at: null,
      last_ready_at: NOW - 3600,
      last_resumed_at: null,
      last_ack_at: NOW - 20,
      ack_latency_ms: 40,
    },
    gap: null,
    sessions: { remaining: 999, total: 1000, reset_at: NOW + 3600 },
    target: { state: 'confirmed', group_tail: '7315', confirmed_at: NOW - 600, problem: '', problem_code: null, problem_at: null },
    anchor: null,
    held: 0,
    sending: 0,
    review: 0,
    active: { state: 'unknown', last_ok_at: null, code: null, at: null, retry_at: null },
    grant: { state: 'allowed', checked_at: NOW - 600, denied_since: null, queried_at: NOW - 600, queryable: true, error: '' },
    last_error: null,
    counts: { other_group: 0, c2c: 0, from_bot: 0, duplicate: 0, busy: 0 },
    problems: [],
    ...over,
  }
}

const UNCONFIGURED = bot({ configured: false, app_id: '', secret_set: false, enabled: false, running: false, max_replies: 0, active_send: false, updated_at: null })

const reviewDelivery = (over: Partial<NotifyDelivery>): NotifyDelivery => ({
  channel_id: 5,
  channel_name: 'QQ 群',
  channel_type: 'qq',
  status: 'held',
  attempts: 1,
  next_attempt_at: null,
  last_attempt_at: NOW - 60,
  sent_at: null,
  expires_at: NOW + 86_400,
  last_error: 'QQ 消息的结果待核（HTTP 504）',
  note: 'QQ 回复结果待核',
  manual: false,
  needs_review: true,
  provider_code: null,
  qq_reply_id: 11,
  ...over,
})
const notification = (id: number, deliveries: NotifyDelivery[]): Notification => ({
  id,
  kind: 'sync_failed',
  category: 'sync',
  title: '流水拉取连续失败',
  lines: [],
  link: '',
  action: '',
  created_at: NOW - 600,
  audience: 'group',
  items: [],
  deliveries,
  waiting_for_channel: false,
})

const form = (over: Partial<QqForm> = {}): QqForm => ({ appId: '102345678', secret: '', enabled: false, maxReplies: '5', activeSend: true, ...over })

describe('QQ 机器人：状态的叫法', () => {
  test('长连接六种；没在用时离线不算问题；后端以后加的原样给出', () => {
    assert.deepEqual(connectionTag('online', true), { tone: 'ok', label: '在线' })
    assert.deepEqual(connectionTag('terminal', true), { tone: 'bad', label: '终态' })
    assert.deepEqual(connectionTag('waiting_quota', true), { tone: 'warn', label: '等待配额' })
    assert.equal(connectionTag('connecting', true).label, '连接中')
    assert.equal(connectionTag('resuming', true).label, '恢复中')
    assert.deepEqual(connectionTag('offline', true), { tone: 'warn', label: '离线' })
    assert.deepEqual(connectionTag('offline', false), { tone: 'neutral', label: '离线' })
    assert.deepEqual(connectionTag('something_new', true), { tone: 'neutral', label: 'something_new' })
  })

  test('目标群四种、主动发送五种', () => {
    assert.deepEqual(targetTag('none'), { tone: 'warn', label: '未确认' })
    assert.deepEqual(targetTag('confirmed'), { tone: 'ok', label: '已确认' })
    assert.equal(targetTag('unavailable').tone, 'bad')
    assert.deepEqual(targetTag('removed'), { tone: 'bad', label: '已移出' })
    assert.equal(activeTag('off').label, '关')
    assert.equal(activeTag('unknown').label, '未试')
    assert.equal(activeTag('ok').tone, 'ok')
    // restricted 含没有权限和不认识的错误码，都是停下等人处理；backoff 含超频和接口故障的退避
    assert.deepEqual(activeTag('restricted'), { tone: 'bad', label: '暂停' })
    assert.deepEqual(activeTag('backoff'), { tone: 'warn', label: '退避' })
  })

  test('目标群授权：未授权在主动发送开着时是问题，关着时只是提醒', () => {
    assert.deepEqual(grantTag({ state: 'allowed' }, true), { tone: 'ok', label: '已授权' })
    assert.deepEqual(grantTag({ state: 'denied' }, true), { tone: 'bad', label: '未授权' })
    assert.deepEqual(grantTag({ state: 'denied' }, false), { tone: 'warn', label: '未授权' })
    assert.deepEqual(grantTag({ state: 'unknown' }, true), { tone: 'neutral', label: '不明' })
  })

  test('问题的类别（设置页、总览共用）', () => {
    assert.equal(problemLabel('terminal'), '长连接终态')
    assert.equal(problemLabel('target'), '目标群不可用')
    assert.equal(problemLabel('offline'), '长连接断开')
    assert.equal(problemLabel('proactive_denied'), '目标群未授权主动发言')
    assert.equal(problemLabel('active_stopped'), '主动发送暂停')
    assert.equal(problemLabel('channel_missing'), '没有 QQ 渠道，通知不会发到群里')
    assert.equal(problemLabel('channel_disabled'), 'QQ 渠道已停用，通知不会发到群里')
    assert.equal(problemLabel('something_new'), 'something_new')
  })

  test('群里要发的那一句；确认、换目标群的叫法', () => {
    assert.equal(confirmSentence('12345678'), '确认群 12345678')
    assert.equal(targetActionLabel('none'), '确认目标群')
    assert.equal(targetActionLabel('removed'), '确认目标群')
    assert.equal(targetActionLabel('confirmed'), '换目标群')
    assert.equal(targetActionLabel('unavailable'), '换目标群')
  })

  test('还能用多久、只计数的消息', () => {
    assert.equal(remainingText(30), '<1 分钟')
    assert.equal(remainingText(41 * 60 + 59), '41 分钟')
    assert.equal(remainingText(3600), '1 小时')
    assert.equal(remainingText(3900), '1 小时 5 分')
    assert.equal(countsText({ other_group: 0, c2c: 0, from_bot: 0, duplicate: 0, busy: 0 }), '')
    assert.equal(countsText({ other_group: 3, c2c: 1, from_bot: 0, duplicate: 2, busy: 0 }), '别的群 3 · 单聊 1 · 重复 2')
    // busy：处理不过来丢下的
    assert.equal(countsText({ other_group: 0, c2c: 0, from_bot: 1, duplicate: 0, busy: 4 }), '机器人 1 · 丢弃 4')
  })
})

describe('QQ 机器人：配置表单', () => {
  test('初始值：没保存过照默认值（停用、5、主动发送开）；保存过照现在的；AppSecret 从不回填', () => {
    assert.deepEqual(qqFormInitial(UNCONFIGURED), { appId: '', secret: '', enabled: false, maxReplies: '5', activeSend: true })
    assert.deepEqual(qqFormInitial(bot({ active_send: false, max_replies: 12 })), {
      appId: '102345678',
      secret: '',
      enabled: true,
      maxReplies: '12',
      activeSend: false,
    })
  })

  test('AppSecret 必填：第一次保存、换了 AppID、原来的用不了', () => {
    assert.equal(secretRequired(UNCONFIGURED, '102345678'), true)
    assert.equal(secretRequired(bot(), '102345678'), false)
    assert.equal(secretRequired(bot(), ' 102345678 '), false)
    assert.equal(secretRequired(bot(), '999'), true)
    assert.equal(secretRequired(bot({ secret_set: false }), '102345678'), true)
  })

  test('检查（说法同后端）：AppID、AppSecret、回复上限', () => {
    const b = bot()
    assert.equal(qqFormProblem(form(), b), null)
    assert.deepEqual(qqFormProblem(form({ appId: '' }), b), { field: 'app_id', message: 'AppID 应为数字' })
    assert.equal(qqFormProblem(form({ appId: '12a' }), b)?.field, 'app_id')
    assert.equal(qqFormProblem(form({ appId: '1'.repeat(21) }), b)?.field, 'app_id')
    assert.deepEqual(qqFormProblem(form(), UNCONFIGURED), { field: 'secret', message: '须填写 AppSecret' })
    assert.deepEqual(qqFormProblem(form({ appId: '42' }), b), { field: 'secret', message: '须填写 AppSecret' })
    assert.equal(qqFormProblem(form({ secret: 'ok-Secret_1' }), UNCONFIGURED), null)
    for (const bad of ['a b', '密钥', 'x'.repeat(129)]) assert.equal(qqFormProblem(form({ secret: bad }), b)?.field, 'secret', bad)
    for (const bad of ['0', '1', '2', '51', '', '2.5', 'x']) {
      assert.deepEqual(qqFormProblem(form({ maxReplies: bad }), b), { field: 'max_replies', message: '每条 @ 的回复条数应为 3–50' }, bad)
    }
    assert.equal(qqFormProblem(form({ maxReplies: '3' }), b), null)
    assert.equal(qqFormProblem(form({ maxReplies: ' 50 ' }), b), null)
  })

  test('请求体：四项都带；AppSecret 空着是沿用，不带', () => {
    assert.deepEqual(qqBotInput(form({ appId: ' 102345678 ', maxReplies: ' 8 ' })), { app_id: '102345678', enabled: false, max_replies: 8, active_send: true })
    assert.deepEqual(qqBotInput(form({ secret: ' S3cret ' })), { app_id: '102345678', enabled: false, max_replies: 5, active_send: true, app_secret: 'S3cret' })
  })

  test('服务端的错误落到对应的框', () => {
    assert.equal(qqErrorField('bad_app_id'), 'app_id')
    assert.equal(qqErrorField('bad_secret'), 'secret')
    assert.equal(qqErrorField('bad_max_replies'), 'max_replies')
    assert.equal(qqErrorField('reauth_required'), null)
  })
})

describe('QQ 机器人：入口、刷新、群确认码、重试', () => {
  test('新建 QQ 渠道的入口：配置过、目标群已确认、还没有 QQ 渠道', () => {
    assert.deepEqual(qqChannelEntry(undefined, []), { available: false, reason: null })
    assert.deepEqual(qqChannelEntry(UNCONFIGURED, []), { available: false, reason: '未配置机器人' })
    // 先后同服务端：已有 QQ 渠道排第一
    assert.deepEqual(qqChannelEntry(UNCONFIGURED, [{ type: 'qq' }]), { available: false, reason: '已有 QQ 渠道' })
    assert.deepEqual(qqChannelEntry(bot({ target: { ...bot().target, state: 'none', confirmed_at: null } }), []), { available: false, reason: '目标群未确认' })
    assert.deepEqual(qqChannelEntry(bot({ target: { ...bot().target, state: 'removed' } }), []), { available: false, reason: '目标群未确认' })
    assert.deepEqual(qqChannelEntry(bot({ channel_id: 5 }), []), { available: false, reason: '已有 QQ 渠道' })
    assert.deepEqual(qqChannelEntry(bot(), [{ type: 'qq' }]), { available: false, reason: '已有 QQ 渠道' })
    assert.deepEqual(qqChannelEntry(bot(), [{ type: 'feishu' }]), { available: true, reason: null })
  })

  test('「新建 QQ 渠道」只摆一处：有「没有 QQ 渠道」的问题时跟在那一条后面，否则在配置那一组；不能用时没有', () => {
    const missing = { problem: 'channel_missing', reason: '', since: NOW - 600 }
    const offline = { problem: 'offline', reason: '', since: NOW - 600 }
    assert.equal(channelEntryPlace(bot({ problems: [offline, missing] }), { available: true }), 'problem')
    assert.equal(channelEntryPlace(bot({ problems: [offline] }), { available: true }), 'config')
    assert.equal(channelEntryPlace(bot({ problems: [] }), { available: true }), 'config')
    assert.equal(channelEntryPlace(bot({ problems: [missing] }), { available: false }), null)
  })

  test('生成群确认码：机器人没在用这份配置时不能用，写出原因', () => {
    assert.equal(targetCodeBlock(bot()), null)
    assert.equal(targetCodeBlock(bot({ running: false, enabled: false })), '机器人已停用')
    assert.equal(targetCodeBlock(bot({ running: false, secret_set: false })), 'AppSecret 不可用')
    assert.equal(targetCodeBlock(bot({ running: false })), '机器人未运行')
  })

  test('刷新间隔：等群确认 3 秒，正在连、恢复 5 秒，别的 15 秒', () => {
    assert.equal(qqPollMs(undefined, true), 3_000)
    assert.equal(qqPollMs(bot(), false), 15_000)
    assert.equal(qqPollMs(bot({ connection: { ...bot().connection, state: 'connecting' } }), false), 5_000)
    assert.equal(qqPollMs(bot({ connection: { ...bot().connection, state: 'resuming' } }), false), 5_000)
    assert.equal(qqPollMs(undefined, false), 15_000)
  })

  test('生成码之后目标群确认了没有：已确认且确认时刻变了（换目标群时原来就是已确认）', () => {
    assert.equal(targetConfirmedSince({ confirmed_at: null }, bot()), true)
    assert.equal(targetConfirmedSince({ confirmed_at: NOW - 600 }, bot()), false)
    assert.equal(targetConfirmedSince({ confirmed_at: NOW - 600 }, bot({ target: { ...bot().target, confirmed_at: NOW } })), true)
    assert.equal(targetConfirmedSince({ confirmed_at: null }, bot({ target: { ...bot().target, state: 'none', confirmed_at: null } })), false)
  })

  test('确认之后的提示：生成码时没有 QQ 渠道、此刻有了（服务端确认时自动建的）才带上「已建 QQ 渠道」', () => {
    assert.equal(targetConfirmedText(null, bot({ channel_id: 7 })), '目标群已确认，已建 QQ 渠道')
    // 原来就有的：服务端不动它，不提
    assert.equal(targetConfirmedText(5, bot({ channel_id: 5 })), '目标群已确认')
    // 还没取到渠道（或者没建）：只说确认了
    assert.equal(targetConfirmedText(null, bot({ channel_id: null })), '目标群已确认')
  })

  test('重试主动发送：受限、超频时；授权不是已授权时它就是重新查询；没配置、没目标群时没有', () => {
    assert.equal(activeRetry(UNCONFIGURED), null)
    assert.equal(activeRetry(bot()), null)
    assert.equal(activeRetry(bot({ active: { ...bot().active, state: 'restricted', code: 40034105 } })), '重试主动发送')
    assert.equal(activeRetry(bot({ active: { ...bot().active, state: 'backoff' } })), '重试主动发送')
    assert.equal(activeRetry(bot({ grant: { ...bot().grant, state: 'denied' } })), '重新查询授权')
    assert.equal(activeRetry(bot({ grant: { ...bot().grant, state: 'unknown' } })), '重新查询授权')
    // 主动发送关着也能重查（设置页要显示开了能不能发）
    assert.equal(activeRetry(bot({ active_send: false, active: { ...bot().active, state: 'off' }, grant: { ...bot().grant, state: 'unknown' } })), '重新查询授权')
    assert.equal(activeRetry(bot({ target: { ...bot().target, state: 'none' }, grant: { ...bot().grant, state: 'unknown' } })), null)
  })

  test('待核的记录：QQ 渠道上 needs_review 的那一条', () => {
    const list = [
      notification(1, [reviewDelivery({ channel_id: 1, channel_type: 'feishu', needs_review: false, status: 'sent' }), reviewDelivery({})]),
      notification(2, [reviewDelivery({ needs_review: false })]),
    ]
    const lines = reviewLines(list, 5)
    assert.equal(lines.length, 1)
    assert.equal(lines[0]?.notification.id, 1)
    assert.equal(lines[0]?.delivery.qq_reply_id, 11)
    assert.deepEqual(reviewLines(list, 9), [])
  })
})

const withPanel = (p: QqPanel, over: Partial<QqBot> = {}) => ({ ...bot(over), panel: p })
const rejected = (code: number | null) => panelFailure({ error: 'rejected', code, http_status: 400 })

describe('指令面板', () => {
  const items = [
    { name: '今日流水', desc: '今天全部可见组件的流水' },
    { name: '帮助', desc: '能用的指令和写法' },
  ]
  const panel = (over: Partial<QqPanel> = {}): QqPanel => ({
    state: 'ok',
    error: '',
    code: null,
    http_status: null,
    ok_at: NOW - 3600,
    attempt_at: NOW - 3600,
    retry_at: null,
    current: true,
    version: 1,
    items,
    ...over,
  })
  const failed = (over: Partial<QqPanel>) => panel({ state: 'failed', current: false, ...over })

  test('状态行：每种状态的字', () => {
    assert.deepEqual(panelLine(withPanel(panel()), false), { state: 'ok', tag: { tone: 'ok', label: '已同步' }, at: NOW - 3600 })
    // 正在跑的自动同步（腾讯那边已经是这一版）、这里点了重新同步：同步中
    assert.equal(panelLine(withPanel(panel({ state: 'pending' })), false).tag.label, '同步中')
    assert.equal(panelLine(withPanel(panel({ state: 'pending', current: false })), true).tag.label, '同步中')
    assert.equal(panelLine(withPanel(panel()), true).tag.label, '同步中')
    // 还没同步上这一版、这个目标群：待同步
    assert.deepEqual(panelLine(withPanel(panel({ state: 'pending', current: false })), false).tag, { tone: 'warn', label: '待同步' })
    assert.deepEqual(panelLine(withPanel(failed({ error: 'rejected', code: 11253, http_status: 403 })), false), {
      state: 'failed',
      tag: { tone: 'bad', label: '同步失败' },
      reason: '没有指令面板接口的权限（11253）',
      retry: null,
    })
    const retrying = panelLine(withPanel(failed({ error: 'timeout', retry_at: NOW + 300 })), false)
    assert.ok(retrying.state === 'failed' && retrying.retry === NOW + 300 && retrying.reason === '超时')
    // 凭证一类：长连接下一次上线时再试
    const online = panelLine(withPanel(failed({ error: 'rejected', code: 11243, http_status: 401, retry_on_online: true })), false)
    assert.ok(online.state === 'failed' && online.retry === 'online' && online.reason === '凭证校验不过（11243）')
    // off：机器人没在跑在先，再是没有目标群；点了重新同步也还是未启用
    const off = panel({ state: 'off', current: false })
    assert.deepEqual(panelLine(withPanel(off, { running: false }), true), { state: 'off', tag: { tone: 'neutral', label: '未启用' }, lock: '机器人未运行' })
    const terminal = { connection: { ...bot().connection, state: 'terminal' as const } }
    assert.deepEqual(panelLine(withPanel(off, terminal), false), { state: 'off', tag: { tone: 'neutral', label: '未启用' }, lock: '机器人未运行' })
    assert.deepEqual(panelLine(withPanel(off, { target: { ...bot().target, state: 'none' } }), false), { state: 'off', tag: { tone: 'neutral', label: '未启用' }, lock: '先确认目标群' })
    assert.equal(panelOffReason(bot({ target: { ...bot().target, state: 'none' } })), '先确认目标群')
    assert.equal(panelOffReason(bot({ target: { ...bot().target, state: 'removed' } })), '先确认目标群')
    assert.equal(panelOffReason(bot({ running: false, target: { ...bot().target, state: 'none' } })), '机器人未运行')
  })

  test('失败的原因：表里每一行', () => {
    assert.equal(rejected(11253), '没有指令面板接口的权限（11253）')
    assert.equal(rejected(40030020), '腾讯判定内容有风险（40030020）')
    assert.equal(rejected(40030013), '面板数量已达上限（40030013）')
    assert.equal(rejected(40030009), '腾讯正在处理（40030009）')
    assert.equal(rejected(11243), '凭证校验不过（11243）')
    assert.equal(panelFailure({ error: 'http', code: null, http_status: 401 }), '凭证校验不过（HTTP 401）')
    assert.equal(rejected(40030016), '腾讯拒绝（40030016）')
    assert.equal(rejected(null), '腾讯拒绝')
    assert.equal(panelFailure({ error: 'http', code: null, http_status: 502 }), '腾讯返回 HTTP 502')
    assert.equal(panelFailure({ error: 'http', code: null, http_status: null }), '腾讯返回 HTTP 错误')
    assert.equal(panelFailure({ error: 'timeout', code: null, http_status: null }), '超时')
    assert.equal(panelFailure({ error: 'network', code: null, http_status: null }), '连不上腾讯')
    assert.equal(panelFailure({ error: 'bad_reply', code: null, http_status: 200 }), '腾讯的回复不完整')
    // 后端以后加的类别原样给出
    assert.equal(panelFailure({ error: 'quota', code: null, http_status: null }), 'quota')
  })

  test('什么时候自动再试：retry_at 有值 > 机器人上线时 > 不会自动重试', () => {
    assert.equal(panelRetry({ retry_at: NOW + 300, retry_on_online: true }), NOW + 300)
    assert.equal(panelRetry({ retry_at: NOW + 300, retry_on_online: false }), NOW + 300)
    assert.equal(panelRetry({ retry_at: null, retry_on_online: true }), 'online')
    assert.equal(panelRetry({ retry_at: null, retry_on_online: false }), null)
    // 后端还没给这个键时当 false
    assert.equal(panelRetry({ retry_at: null }), null)
    assert.deepEqual(panelRetryText(NOW + 300), { at: NOW + 300, text: '自动重试' })
    assert.deepEqual(panelRetryText('online'), { at: null, text: '机器人上线时自动重试' })
    assert.deepEqual(panelRetryText(null), { at: null, text: '不会自动重试' })
  })

  test('重新同步：off 不能点，没有 settings.notify 不给按钮', () => {
    assert.equal(panelSyncAvailable({ state: 'ok' }, true), true)
    assert.equal(panelSyncAvailable({ state: 'failed' }, true), true)
    assert.equal(panelSyncAvailable({ state: 'pending' }, true), true)
    assert.equal(panelSyncAvailable({ state: 'off' }, true), false)
    assert.equal(panelSyncAvailable({ state: 'ok' }, false), null)
  })

  test('同步回来的提示：成了、失败写原因；别的不提示', () => {
    assert.deepEqual(panelSyncToast(panel()), { ok: true, text: '指令面板已同步' })
    assert.deepEqual(panelSyncToast(failed({ error: 'rejected', code: 11253 })), { ok: false, text: '指令面板同步失败：没有指令面板接口的权限（11253）' })
    assert.deepEqual(panelSyncToast(failed({ error: 'network' })), { ok: false, text: '指令面板同步失败：连不上腾讯' })
    assert.equal(panelSyncToast(panel({ state: 'pending' })), null)
    assert.equal(panelSyncToast(panel({ state: 'off' })), null)
  })

  test('接口错误按代号写', () => {
    assert.equal(panelSyncError('qq_not_configured', '未配置 QQ 机器人'), 'QQ 机器人未配置')
    assert.equal(panelSyncError('qq_not_running', 'QQ 机器人未运行'), 'QQ 机器人未运行')
    assert.equal(panelSyncError('qq_target_unconfirmed', 'QQ 目标群未确认'), '目标群未确认')
    assert.equal(panelSyncError('rate_limited', '请求太频繁'), '操作太频繁')
    assert.equal(panelSyncError('forbidden', '没有权限执行此操作'), '没有权限执行此操作')
    assert.equal(panelSyncError(null, '重新同步失败'), '重新同步失败')
  })
})
