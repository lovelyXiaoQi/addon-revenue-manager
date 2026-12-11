import assert from 'node:assert/strict'
import { test } from 'node:test'

import type { WorkBlocker, WorkOperationKind } from '@/types/works'

import {
  appointCheck,
  appointRange,
  NAME_CHANGED_TEXT,
  appointShort,
  blockLabel,
  blockersFor,
  canConfirmNow,
  canResolveNow,
  confirmPriceOk,
  confirmWait,
  defaultAppoint,
  diamondText,
  fetchText,
  opErrorLabel,
  priceShift,
  rankShift,
  roundTone,
  entryRows,
  relatedLabel,
  relatedValue,
  errorLabel,
  errorStage,
  isActive,
  isOpen,
  kindLabel,
  missingOf,
  netStatusLabel,
  notDoneWait,
  noteProblem,
  offersAttach,
  outcomeTag,
  priceText,
  queueUnverified,
  queueWords,
  SELF_TEST_HINT,
  isSelfTesting,
  selfTestBlocked,
  statusText,
  realStatusLabel,
  relevantKinds,
  reviewTimeOf,
  slaveRows,
  tailOf,
  workStateTag,
} from './work-model.ts'

const NO_BLOCKERS: Record<WorkOperationKind, WorkBlocker[]> = {
  apply_review: [],
  cancel_review: [],
  self_test: [],
  cancel_self_test: [],
  attach_master: [],
  online: [],
  appoint_online: [],
  cancel_appoint: [],
  delete: [],
  change_price: [],
}

/** 一件作品此刻能做什么：默认都不能做、没有原因。 */
function canOf(over: Partial<Record<WorkOperationKind, boolean>> = {}) {
  return {
    apply_review: false,
    cancel_review: false,
    self_test: false,
    cancel_self_test: false,
    attach_master: false,
    online: false,
    appoint_online: false,
    cancel_appoint: false,
    delete: false,
    change_price: false,
    ...over,
    blockers: NO_BLOCKERS,
  }
}

test('状态、种类、核对结论的叫法；不认识的原样', () => {
  assert.deepEqual(
    ['pending', 'writing', 'done', 'rejected', 'failed', 'unknown', 'queue_confirm', 'not_done'].map((s) => workStateTag(s).label),
    ['排队中', '发送中', '已生效', '网易拒绝', '没发出', '结果不明', '等确认排队', '没生效'],
  )
  assert.deepEqual(workStateTag('later'), { tone: 'neutral', label: 'later' })
  assert.deepEqual([kindLabel('apply_review'), kindLabel('cancel_review'), kindLabel('attach_master'), kindLabel('x')], ['提审', '撤回提审', '挂到主包', 'x'])
  assert.deepEqual(['effective', 'not_effective', 'unclear'].map((o) => outcomeTag(o).label), ['生效了', '没生效', '看不出来'])
  assert.deepEqual([isActive('pending'), isActive('writing'), isActive('unknown'), isOpen('unknown'), isOpen('queue_confirm'), isOpen('done')], [true, true, false, true, true, false])
})

test('不能做的原因、失败代号与停在哪一步', () => {
  assert.deepEqual([blockLabel('account_busy'), blockLabel('status_not_allowed'), blockLabel('later')], ['账号在写', '状态不允许', 'later'])
  assert.deepEqual([errorLabel('write_unknown'), errorStage('write_unknown'), errorStage('list_failed'), errorStage('later'), errorLabel('later')], ['写的结果不明', '写', '准备', '', 'later'])
  assert.deepEqual([blockLabel('master_not_master'), blockLabel('already_attached'), errorLabel('slaves_missing'), errorStage('slaves_missing'), errorLabel('stale_pending'), errorStage('stale_pending')], ['选的不是主包', '已挂到主包', '原有的副包少了', '写', '排了太久没发', '准备'])
  const can = { blockers: { ...NO_BLOCKERS, apply_review: [{ code: 'status_not_allowed', detail: '' }] } }
  assert.deepEqual([blockersFor(can, 'apply_review').length, blockersFor(can, 'cancel_review').length], [1, 0])
})

test('网易的提审时刻：六位小数的 UTC 原文；空的、认不出的为 null', () => {
  assert.equal(reviewTimeOf('2026-12-07T03:12:40.123456+00:00'), Date.UTC(2026, 11, 7, 3, 12, 40) / 1000)
  assert.equal(reviewTimeOf('2026-12-07T03:12:40+00:00'), Date.UTC(2026, 11, 7, 3, 12, 40) / 1000)
  assert.equal(reviewTimeOf(''), null)
  assert.equal(reviewTimeOf('不是时间'), null)
})

test('确认排队那一条未核实的写法；没生效还要等几秒', () => {
  const list = [
    { key: 'apply_review_text、is_check_apply', how: '', basis: '', check: '' },
    { key: '确认排队（is_check_apply: true）', how: '同样的备注再发一次', basis: '', check: '' },
  ]
  assert.equal(queueUnverified(list)?.how, '同样的备注再发一次')
  assert.equal(queueUnverified(list.slice(0, 1)), null)
  // 自测的那一条叫「自测的确认排队（…）」
  assert.equal(queueUnverified([{ key: '自测的确认排队（is_check_apply: true）', how: '同样的正文再发一次', basis: '', check: '' }])?.how, '同样的正文再发一次')
  assert.deepEqual([notDoneWait({ resolve_after: 1000 }, 400), notDoneWait({ resolve_after: 1000 }, 1200), notDoneWait({ resolve_after: null }, 0)], [600, 0, 0])
})

test('审核备注：最多 500 个字（按字算，去掉首尾空白）、不能有 HTML 标签', () => {
  assert.equal(noteProblem(''), null)
  assert.equal(noteProblem(`  ${'字'.repeat(500)}  `), null)
  assert.equal(noteProblem('字'.repeat(501)), '审核备注最多 500 个字')
  assert.equal(noteProblem('😀'.repeat(500)), null)
  assert.equal(noteProblem('看 <b>这里</b>'), '审核备注里不能有 HTML 标签')
  assert.equal(noteProblem('3 < 5，5 > 3'), null)
  assert.equal(noteProblem('a < b'), '审核备注里不能有 HTML 标签')
  assert.equal(noteProblem('第一行\r\n第二行\t完'), null)
  assert.equal(noteProblem('响\u0007铃'), '审核备注里不能有控制字符')
})

test('网易作品状态的中文；空的写「（没读到）」', () => {
  assert.deepEqual([netStatusLabel('reviewing'), netStatusLabel('reject'), netStatusLabel(''), netStatusLabel('later')], ['审核中', '审核未通过', '（没读到）', 'later'])
})

const SELF = '4620358102665120015'
const residue = { item_id: '4620358102663380901', item_name: '旧版扩展' }
const steam = { item_id: '4620358102665120016', item_name: '蒸汽机关扩展' }

test('挂到主包要发的名单：dlc_info 的原样 + 末尾自己，状态和「列表里没有」从主包此刻的名单里取；读不全时是主包的名单', () => {
  const master = { item_id: '4620358102664791375', name: '齿轮工坊', status: 'online', count: 2, slaves: [{ ...residue, in_list: false, status: '' }, { ...steam, in_list: true, status: 'init' }] }
  const rows = slaveRows({ master, dlc_info: { slave_list: [residue, steam, { item_id: SELF, item_name: '传送带扩展包' }] } }, SELF)
  assert.deepEqual(
    rows.map((r) => [r.item_name, r.in_list, r.status, r.self]),
    [
      ['旧版扩展', false, '', false],
      ['蒸汽机关扩展', true, 'init', false],
      ['传送带扩展包', null, '', true],
    ],
  )
  assert.equal(slaveRows({ master, dlc_info: null }, SELF).length, 2)
  assert.deepEqual(slaveRows({ master: null, dlc_info: null }, SELF), [])
  assert.equal(tailOf(SELF), '…0015')
})

const can = (attach: boolean, codes: string[] = []) => ({ ...canOf({ attach_master: attach }), blockers: { ...NO_BLOCKERS, attach_master: codes.map((code) => ({ code, detail: '' })) } })

test('少了的副包：核对过看核对的，没核对过看写完时的；给不给「挂到主包」', () => {
  const check = { checked_at: 0, status: 'init', apply_review_time: '', outcome: 'effective', reason: '', missing: [] }
  const gone = { ...residue, in_list: true, status: 'online' }
  const back = { ...steam, in_list: true, status: 'init' }
  assert.deepEqual(missingOf({ missing: [gone], check: null }), [gone])
  assert.deepEqual(missingOf({ missing: [gone], check }), [])
  assert.deepEqual(missingOf({ missing: [], check: { ...check, missing: [back] } }), [back])
  const dlc = { type: 'slave', master_item_id: '4620358102664791375', master_name: '齿轮工坊', operation_id: 11, confirmed_at: 0, has_missing: false, missing: [] }
  assert.equal(offersAttach({ dlc: null, status: 'init', can: can(true) }), true)
  assert.equal(offersAttach({ dlc: null, status: 'init', can: can(false, ['operation_open']) }), true)
  assert.equal(offersAttach({ dlc: null, status: 'online', can: can(false, ['status_not_allowed']) }), false)
  assert.equal(offersAttach({ dlc: null, status: 'init', can: can(false, ['not_supported']) }), false)
  assert.equal(offersAttach({ dlc, status: 'init', can: can(false, ['already_attached']) }), false)
})

test('确认排队还要等几秒、此刻能不能确认（倒计时走完不用等重取）；看不出来时满 10 分钟两种都能定', () => {
  const base = { state: 'queue_confirm' as const, blockers: [] as { code: string; detail: string }[], confirm_after: 1000, can: { confirm_queue: false, check: true, resolve_done: false, resolve_not_done: false, resolve_needs_web: false } }
  assert.deepEqual([confirmWait(base, 900), confirmWait(base, 1100), confirmWait({ confirm_after: null }, 0)], [100, 0, 0])
  assert.deepEqual([canConfirmNow(base, 900), canConfirmNow(base, 1000), canConfirmNow({ ...base, blockers: [{ code: 'account_busy', detail: '' }] }, 1100)], [false, true, false])
  const web = { resolve_after: 2000, can: { ...base.can, resolve_needs_web: true } }
  assert.deepEqual([canResolveNow(web, 'done', 1999), canResolveNow(web, 'done', 2000), canResolveNow(web, 'not_done', 2000)], [false, true, true])
  const effective = { resolve_after: 2000, can: { ...base.can, resolve_done: true } }
  assert.deepEqual([canResolveNow(effective, 'done', 0), canResolveNow(effective, 'not_done', 0)], [true, false])
})

test('主包或原有副包变了的：哪一件、哪一项、值怎么写；名单的行带写之前在不在作品列表里', () => {
  assert.deepEqual(relatedLabel({ role: 'master', key: 'item_version' }), { role: '主包', key: '版本' })
  assert.deepEqual(relatedLabel({ role: 'slave', key: 'in_list' }), { role: '副包', key: '在不在作品列表里' })
  assert.deepEqual([relatedValue('status', 'reviewing'), relatedValue('in_list', 'false'), relatedValue('item_version', '1.5'), relatedValue('apply_review_time', '')], ['审核中', '不在', '1.5', '—'])
  assert.deepEqual(entryRows([{ ...residue, in_list: false, status: '' }, steam]).map((r) => [r.in_list, r.self]), [
    [false, false],
    [null, false],
  ])
  // 不在这个账号的列表里、平台记着是别的账号的作品：带账号名（不是残留）
  assert.deepEqual(
    entryRows([{ ...residue, in_list: false, status: '', other_account: '账号 1' }]).map((r) => r.other_account),
    ['账号 1'],
  )
  const master = { item_id: '4620192837465019284', name: '田园厨房', status: 'online', count: 1, slaves: [{ ...residue, in_list: false, status: '', other_account: '账号 1' }] }
  assert.deepEqual(
    slaveRows({ master, dlc_info: { slave_list: [residue, { item_id: SELF, item_name: '滑轮扩展' }] } }, SELF).map((r) => [r.other_account, r.self]),
    [
      ['账号 1', false],
      ['', true],
    ],
  )
})

test('上架、预约上架、取消预约、删除作品的叫法与代号', () => {
  assert.deepEqual(['online', 'appoint_online', 'cancel_appoint', 'delete'].map(kindLabel), ['上架', '预约上架', '取消预约', '删除作品'])
  assert.deepEqual(['deleted_on_netease', 'has_slaves', 'is_slave', 'name_changed', 'has_pc_twin'].map(blockLabel), ['已在网易删除', '主包名下有副包', '副包', '作品名变了', '同步过电脑版'])
  assert.deepEqual(
    ['appoint_time_passed', 'has_pc_twin', 'unexpected_online', 'appoint_time_mismatch'].map((c) => [errorLabel(c), errorStage(c)]),
    [
      ['预约时刻已过', '准备'],
      ['同步过电脑版', '准备'],
      ['取消预约后作品已上架', '写'],
      ['网易记的预约时刻不一样', '写'],
    ],
  )
  assert.deepEqual([realStatusLabel(1), realStatusLabel(8), realStatusLabel(99), realStatusLabel(100), realStatusLabel(null), realStatusLabel(3)], ['在架', '上过架、现在不在架', '从未上架', '自测', '—', '3'])
  assert.deepEqual([priceText('free', 0), priceText('diamond', 300), priceText('', 0)], ['免费', '钻石 300', '—'])
  assert.deepEqual([appointShort('2026-12-12 10:00:00'), appointShort('2026-12-12T10:00'), appointShort('明天')], ['12-12 10:00', '12-12 10:00', '明天'])
  // 带时区的、Unix 秒按那一刻换成北京时间
  assert.deepEqual(
    [appointShort('2026-12-12T02:00:00Z'), appointShort('2026-12-12T02:00:00.000000+00:00'), appointShort('2026-12-12 10:00:00+08:00'), appointShort(String(Date.UTC(2026, 11, 12, 2) / 1000))],
    ['12-12 10:00', '12-12 10:00', '12-12 10:00', '12-12 10:00'],
  )
  assert.deepEqual([blockLabel('no_appointment'), NAME_CHANGED_TEXT], ['没有预约', '作品名和网易上的不一样：重新预览后照预览里的名字输入'])
})

const view = (status: string, over: Partial<Record<WorkOperationKind, boolean>> = {}, deleted: number | null = null, appoint = '') => ({
  status,
  can: canOf(over),
  deleted_on_netease: deleted,
  appoint_online_time: appoint,
})

test('只摆此刻状态下说得通的动作（照 can；有预约的给取消预约）；在网易删掉了的什么都不给', () => {
  assert.deepEqual(relevantKinds(view('init')), ['apply_review', 'self_test', 'delete'])
  assert.deepEqual(relevantKinds(view('reject')), ['apply_review'])
  assert.deepEqual(relevantKinds(view('reviewing')), ['cancel_review'])
  assert.deepEqual(relevantKinds(view('accept')), ['online', 'appoint_online'])
  // 网易上记着预约时刻（网页上预约的也有）：审核通过的也给取消预约
  assert.deepEqual(relevantKinds(view('accept', {}, null, '2026-12-12 10:00:00')), ['online', 'appoint_online', 'cancel_appoint'])
  assert.deepEqual(relevantKinds(view('accept', { cancel_appoint: true })), ['online', 'appoint_online', 'cancel_appoint'])
  assert.deepEqual(relevantKinds(view('appoint_online')), ['cancel_appoint'])
  assert.deepEqual(relevantKinds(view('online', { apply_review: true })), ['apply_review', 'change_price'])
  assert.deepEqual(relevantKinds(view('online')), ['change_price'])
  // 免费的（平台记的定价方式不是钻石）、不是手机版的不给改价
  for (const code of ['price_type_fixed', 'not_supported']) {
    const free = view('online')
    free.can.blockers.change_price = [{ code, detail: '' }]
    assert.deepEqual(relevantKinds(free), [])
  }
  assert.deepEqual(relevantKinds(view('init', { apply_review: true, delete: true }, 20)), [])
})

/** 北京时间 2026-12-10 10:00。 */
const BJ_10 = Date.UTC(2026, 11, 10, 2, 0) / 1000
/** 北京时间 2026-12-10 23:55（UTC 还是 12-10 15:55）。 */
const BJ_2355 = Date.UTC(2026, 11, 10, 15, 55) / 1000

/** 预约的几个纯函数在某个时区下的结果。 */
function appointResults() {
  return {
    def: [defaultAppoint(BJ_10), defaultAppoint(BJ_2355)],
    range: [appointRange(BJ_10), appointRange(BJ_2355)],
    checks: [
      appointCheck('2026-12-10', '10:05', BJ_10),
      appointCheck('2026-12-10', '10:10', BJ_10),
      appointCheck('2027-03-10', '10:00', BJ_10),
      appointCheck('2027-03-10', '10:01', BJ_10),
      appointCheck('2026-02-30', '10:00', BJ_10),
      appointCheck('', '10:00', BJ_10),
      appointCheck('2026-12-11', '00:04', BJ_2355),
      appointCheck('2026-12-11', '00:05', BJ_2355),
    ],
  }
}

test('预约的时刻：北京时间的墙上时间，默认明天 10:00，10 分钟之后、90 天以内', () => {
  const r = appointResults()
  assert.deepEqual(r.def, [
    { date: '2026-12-11', time: '10:00' },
    { date: '2026-12-11', time: '10:00' },
  ])
  assert.deepEqual(r.range, [
    { min: '2026-12-10', max: '2027-03-10' },
    { min: '2026-12-11', max: '2027-03-10' },
  ])
  assert.deepEqual(
    r.checks.map((c) => c.value ?? c.problem),
    ['要在 10 分钟之后', '2026-12-10 10:10', '2027-03-10 10:00', '不能超过 90 天之后', '没有这个时刻', '选日期和时分', '要在 10 分钟之后', '2026-12-11 00:05'],
  )
})

test('预约的时刻不跟着浏览器的时区变（东九区、西五区、UTC 结果一样）', () => {
  const saved = process.env.TZ
  try {
    const out = ['Asia/Tokyo', 'America/New_York', 'UTC'].map((tz) => {
      process.env.TZ = tz
      return { local: new Date(0).getHours(), results: appointResults() }
    })
    // 时区真的换了（本地的钟点不一样）
    assert.deepEqual(
      out.map((o) => o.local),
      [9, 19, 0],
    )
    assert.deepEqual(out[1]?.results, out[0]?.results)
    assert.deepEqual(out[2]?.results, out[0]?.results)
  } finally {
    if (saved === undefined) delete process.env.TZ
    else process.env.TZ = saved
  }
})

test('自测：未提审的给自测，自测中、自测准备中的给取消自测、不给提审与删除作品（说「自测中：先取消自测」）', () => {
  assert.deepEqual(relevantKinds(view('init')), ['apply_review', 'self_test', 'delete'])
  assert.deepEqual(relevantKinds(view('self_test')), ['cancel_self_test'])
  assert.deepEqual(relevantKinds(view('self_test_prepare', { cancel_self_test: true })), ['cancel_self_test'])
  assert.deepEqual(relevantKinds(view('online', { change_price: true })), ['change_price'])
  assert.deepEqual([isSelfTesting('self_test'), isSelfTesting('self_test_prepare'), isSelfTesting('init')], [true, true, false])
  assert.deepEqual(
    (['apply_review', 'delete', 'attach_master'] as const).map((k) => selfTestBlocked('self_test', k)),
    [true, true, false],
  )
  assert.equal(selfTestBlocked('init', 'apply_review'), false)
  assert.equal(SELF_TEST_HINT, '自测中：先取消自测')
  assert.deepEqual(['self_test', 'cancel_self_test', 'change_price'].map(kindLabel), ['自测', '取消自测', '改价'])
})

test('状态的说法统一：自测中、自测准备中；认识的不照后端的 status_label', () => {
  assert.deepEqual([netStatusLabel('self_test'), netStatusLabel('self_test_prepare')], ['自测中', '自测准备中'])
  // 用后端给的 status_label；没给时用页面自己的叫法
  assert.deepEqual([statusText('self_test', '自测中'), statusText('self_test', ''), statusText('later', '以后的状态'), statusText('later', ''), statusText('', '')], ['自测中', '自测中', '以后的状态', 'later', '（没读到）'])
})

test('等确认排队按种类取词：自测说「自测申请」，提审说「审核备注」', () => {
  assert.deepEqual(queueWords('self_test'), { field: '方式', resend: '同样的自测申请带 is_check_apply: true 再发一次。' })
  assert.deepEqual(queueWords('apply_review'), { field: '审核备注', resend: '同样的审核备注带 is_check_apply: true 再发一次。' })
})

/** 一个定价（改价）。 */
const p = (price: number, rank: number, type = 'diamond') => ({ price_type: type, price, price_rank: rank })

test('改价：「300 → 600 钻」、档位、输入的钻石数要和选的那一档一样；改价的代号说法', () => {
  assert.deepEqual([diamondText(p(600, 1)), diamondText(p(0, -4, 'free')), diamondText(null)], ['600 钻', '免费', '—'])
  assert.deepEqual([priceShift(p(300, 0), p(600, 1)), priceShift(null, p(600, 1)), priceShift(p(0, -4, 'free'), p(300, 0))], ['300 → 600 钻', '→ 600 钻', '免费 → 300 钻'])
  assert.deepEqual([rankShift(p(300, 0), p(600, 1)), rankShift(null, p(600, 1)), rankShift(p(300, 0), null)], ['档位 0 → 1', '档位 1', ''])
  // 只认人自己输入的整数：前后空白不算，小数、带单位、空的都不算
  assert.deepEqual(
    ['600', ' 600 ', '600.0', '600钻', '', '0600', '1000'].map((t) => confirmPriceOk(t, 600)),
    [true, true, false, false, false, true, false],
  )
  assert.equal(confirmPriceOk('600', null), false)
  assert.deepEqual(
    ['price_cooldown', 'price_quota', 'price_step_too_large', 'has_discount', 'price_table_mismatch'].map(blockLabel),
    ['改价冷却中', '30 天内次数已满', '不是相邻的一档', '有折扣或活动', '和档位表对不上'],
  )
  // not_reflected 不另写短词（说明照后端的）；price_mismatch 停在写
  assert.deepEqual([opErrorLabel('not_reflected'), errorStage('not_reflected'), opErrorLabel('price_mismatch'), errorStage('price_mismatch')], ['', '写', '读到的定价不是发出去的', '写'])
})

test('审核：一轮的颜色、读网易的结果', () => {
  assert.deepEqual(['reject', 'reviewing', 'preparing', 'accept', 'online', 'init'].map(roundTone), ['bad', 'warn', 'warn', 'ok', 'ok', 'neutral'])
  assert.deepEqual(['ok', 'none', 'failed', ''].map(fetchText), ['', '网易说没有', '没读成', ''])
})
