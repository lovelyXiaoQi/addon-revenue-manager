/*
 * 示例的假服务端：上架、预约上架、取消预约、删除作品（同 internal/works/lifecycle.go，提交 0d5093e）——预览读到的作品、各种 blocker、
 * 发起时的 400、排队中 → 发送中 → 已生效 / 网易拒绝 / 结果不明 → 核对 → 定结论、删除之后什么都不能做；后端下一件里的
 * unexpected_online、appoint_time_mismatch、has_pc_twin、sync_pc。单独一个文件：从没动过的示例数据开始。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { NOW } from './now.ts'
import {
  WorkRejection,
  checkWorkResolve,
  checkWorkStart,
  sampleCheckWork,
  sampleResolveWork,
  sampleStartWork,
  sampleWork,
  sampleWorkPreview,
  sampleWorkSummary,
  type WorkViewer,
} from './works.ts'

const ADMIN: WorkViewer = { id: 1, name: '管理员', operate: true }

function rejected(run: () => unknown): { status: number; code: string; extra: unknown } {
  try {
    run()
  } catch (error) {
    if (error instanceof WorkRejection) return { status: error.status, code: error.code, extra: error.extra }
    throw error
  }
  throw new Error('没有被拒')
}

/** Unix 秒 → 北京时间的日期。 */
const bjDate = (t: number) => new Date((t + 8 * 3600) * 1000).toISOString().slice(0, 10)
/** 后天北京时间 15:00（请求里的写法）。 */
const LATER = `${bjDate(NOW + 2 * 24 * 3600)} 15:00`

const LAMP = '4620358102665120019'
const DRAFT = '4620358102665120021'
const KINDS = ['apply_review', 'cancel_review', 'attach_master', 'online', 'appoint_online', 'cancel_appoint', 'delete'] as const
const blockerCodes = (p: { blockers: { code: string }[] }) => p.blockers.map((b) => b.code)

describe('预览：读作品列表和这件作品的详情', () => {
  test('上架：PUT …/online、{op_platform: all}；读到的名字、定价、前置、同步了电脑版；未核实一条', () => {
    const p = sampleWorkPreview(ADMIN, 191, { kind: 'online' })
    assert.deepEqual([p.method, p.path, p.body, p.reads], ['PUT', `items/categories/pe/${LAMP}/online`, { op_platform: 'all' }, ['作品列表', '这件作品的详情']])
    const w = p.work
    assert.deepEqual(
      [w?.name, w?.status, w?.item_real_status, w?.price_type, w?.price, w?.dlc_type, w?.prerequisites.map((x) => x.item_name), w?.sync_pc],
      ['矿灯扩展', 'accept', 99, 'diamond', 2000, 'off', ['核心前置库'], true],
    )
    assert.deepEqual([p.blockers, p.unverified.length, p.appoint_time], [[], 1, ''])
    assert.equal(sampleWorkPreview(ADMIN, 201, { kind: 'online' }).work?.sync_pc, false)
  })

  test('预约上架：带时刻时给出发给网易的写法（北京时间、补 :00）；时刻不对 400 bad_appoint_time', () => {
    const p = sampleWorkPreview(ADMIN, 201, { kind: 'appoint_online', appoint_time: LATER })
    assert.deepEqual([p.method, p.path, p.appoint_time, p.body], ['PUT', 'items/categories/pe/4620358102665120020/appoint_online', `${LATER}:00`, { appoint_online_time: `${LATER}:00`, op_platform: 'all' }])
    assert.equal(sampleWorkPreview(ADMIN, 201, { kind: 'appoint_online' }).appoint_time, '')
    for (const bad of [`${bjDate(NOW - 24 * 3600)} 10:00`, `${bjDate(NOW + 100 * 24 * 3600)} 10:00`, '2026-02-30 10:00', `${LATER}:00`]) {
      assert.equal(rejected(() => sampleWorkPreview(ADMIN, 201, { kind: 'appoint_online', appoint_time: bad })).code, 'bad_appoint_time', bad)
    }
  })

  test('取消预约：读到现有的预约；审核通过而没有预约的不能取消（no_appointment，can 也是假）；作品信息给出网易上的预约时刻', () => {
    const p = sampleWorkPreview(ADMIN, 221, { kind: 'cancel_appoint' })
    assert.match(p.work?.appoint_online_time ?? '', /^\d{4}-\d{2}-\d{2} 10:00:00$/)
    assert.deepEqual(p.body, { appoint_online_time: null, op_platform: 'all' })
    assert.ok(blockerCodes(sampleWorkPreview(ADMIN, 201, { kind: 'cancel_appoint' })).includes('no_appointment'))
    const snow = sampleWork(ADMIN, 201)
    assert.deepEqual([snow.appoint_online_time, snow.can.cancel_appoint, snow.can.blockers.cancel_appoint.map((b) => b.code)], ['', false, ['no_appointment']])
    assert.equal(sampleWork(ADMIN, 221).appoint_online_time, p.work?.appoint_online_time)
    assert.equal(sampleWorkSummary(ADMIN, 221)?.appoint_online_time, p.work?.appoint_online_time)
  })

  test('删除：DELETE、没有正文、从未上架；不是待提交审核、主包、副包、名字对不上、同步过电脑版的挡住', () => {
    const p = sampleWorkPreview(ADMIN, 211, { kind: 'delete' })
    assert.deepEqual([p.method, p.path, p.body, p.work?.name, p.work?.item_real_status, p.blockers], ['DELETE', `items/categories/pe/${DRAFT}`, null, '测试作品 · 草稿', 99, []])
    assert.deepEqual(blockerCodes(sampleWorkPreview(ADMIN, 211, { kind: 'delete', confirm_name: '测试作品 草稿' })), ['name_changed'])
    assert.deepEqual(blockerCodes(sampleWorkPreview(ADMIN, 11, { kind: 'delete' })).filter((c) => c !== 'operation_open'), ['status_not_allowed', 'status_not_allowed', 'has_slaves', 'has_pc_twin'])
    assert.ok(blockerCodes(sampleWorkPreview(ADMIN, 171, { kind: 'delete' })).includes('is_slave'))
    assert.ok(blockerCodes(sampleWorkPreview(ADMIN, 111, { kind: 'delete' })).includes('has_pc_twin'))
    assert.deepEqual(blockerCodes(sampleWorkPreview(ADMIN, 151, { kind: 'delete' })), [])
    assert.deepEqual(blockerCodes(sampleWorkPreview(ADMIN, 241, { kind: 'delete' })), ['has_pc_twin'])
    assert.equal(sampleWork(ADMIN, 241).can.delete, true)
    // 平台挂过它到主包（风扇扩展）：发起时不再按「平台挂过」挡，预览照读到的（详情里还是副包）挡住
    assert.equal(sampleWork(ADMIN, 261).can.blockers.delete.some((b) => b.code === 'is_slave'), false)
    const fan = sampleWorkPreview(ADMIN, 261, { kind: 'delete' }).blockers.find((b) => b.code === 'is_slave')
    assert.match(fan?.detail ?? '', /^这件是副包（主包 4620192837465019284）/)
    // 平台挂过它到齿轮工坊下、在网页上摘掉了（链条扩展）：预览只给判断（已不在主包名下），不挡、不改平台记的；真删的时候才标成已摘
    const chain = sampleWorkPreview(ADMIN, 291, { kind: 'delete' })
    assert.deepEqual([chain.blockers, chain.work?.detached, chain.reads], [[], { operation_id: 29, master_item_id: '4620358102664791375', master_name: '齿轮工坊', how: 'not_in_list' }, ['作品列表', '这件作品的详情', '主包的详情']])
    assert.equal(sampleWork(ADMIN, 291).dlc?.operation_id, 29)
    assert.equal(sampleWorkPreview(ADMIN, 211, { kind: 'delete' }).work?.detached, null)
    // 上过架的（item_real_status 8）
    assert.ok(sampleWorkPreview(ADMIN, 61, { kind: 'delete' }).blockers.some((b) => b.code === 'status_not_allowed' && b.detail.includes('99')))
  })

  test('在网易删掉了的：所有种类都带 deleted_on_netease，什么都不能做；提交详情的 work 也标出', () => {
    const w = sampleWork(ADMIN, 231)
    assert.deepEqual([w.deleted_on_netease, w.missing, w.operations[0]?.kind, w.operations[0]?.state], [20, true, 'delete', 'done'])
    for (const k of KINDS) {
      assert.equal(w.can[k], false, k)
      assert.ok(w.can.blockers[k].some((b) => b.code === 'deleted_on_netease'), k)
    }
    assert.equal(sampleWorkSummary(ADMIN, 231)?.deleted_on_netease, 20)
    assert.equal(sampleWorkSummary(ADMIN, 211)?.deleted_on_netease, null)
  })
})

describe('发起', () => {
  test('删除要带作品名（发起时只看不空、不超过 200 个字）；预约要带时刻；别的种类带了这两样 400', () => {
    assert.equal(rejected(() => checkWorkStart(ADMIN, 211, { kind: 'delete' })).code, 'bad_confirm_name')
    assert.equal(rejected(() => checkWorkStart(ADMIN, 211, { kind: 'delete', confirm_name: '   ' })).code, 'bad_confirm_name')
    assert.equal(rejected(() => checkWorkStart(ADMIN, 211, { kind: 'delete', confirm_name: '字'.repeat(201) })).code, 'bad_confirm_name')
    assert.doesNotThrow(() => checkWorkStart(ADMIN, 211, { kind: 'delete', confirm_name: '测试作品 · 草稿 ' }))
    assert.equal(rejected(() => checkWorkStart(ADMIN, 191, { kind: 'online', confirm_name: '矿灯扩展' })).code, 'bad_confirm_name')
    assert.equal(rejected(() => checkWorkStart(ADMIN, 201, { kind: 'appoint_online' })).code, 'bad_appoint_time')
    assert.equal(rejected(() => checkWorkStart(ADMIN, 191, { kind: 'online', appoint_time: LATER })).code, 'bad_appoint_time')
    // 状态不允许：409 work_blocked
    assert.deepEqual(rejected(() => checkWorkStart(ADMIN, 211, { kind: 'online' })).extra, { reasons: ['status_not_allowed'] })
  })

  test('名字和网易上的不一样：后台紧挨着写之前比，没发出（name_changed）', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    sampleStartWork(ADMIN, 151, { kind: 'delete', confirm_name: '传送带扩展' })
    t.mock.timers.tick(1600)
    const failed = sampleWork(ADMIN, 151).operations[0]
    assert.deepEqual([failed?.kind, failed?.state, failed?.error_code, failed?.attempts], ['delete', 'failed', 'name_changed', 0])
  })
})

describe('流转', () => {
  test('删除平台挂过、网页上已摘掉的：预览不改平台记的；真删、确认能删时才标成已摘（主包已挂不再显示），之后已在网易删除', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    sampleWorkPreview(ADMIN, 291, { kind: 'delete' })
    assert.equal(sampleWork(ADMIN, 291).dlc?.operation_id, 29)
    sampleStartWork(ADMIN, 291, { kind: 'delete', confirm_name: '链条扩展 · 测试' })
    t.mock.timers.tick(1600)
    assert.deepEqual([sampleWork(ADMIN, 291).operations[0]?.state, sampleWork(ADMIN, 291).dlc], ['writing', null])
    t.mock.timers.tick(2100)
    const w = sampleWork(ADMIN, 291)
    assert.deepEqual([w.operations[0]?.state, w.deleted_on_netease], ['done', w.operations[0]?.id])
  })

  test('上架：排队中 → 发送中 → 已生效（网易上已上架）', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    const started = sampleStartWork(ADMIN, 191, { kind: 'online' })
    assert.deepEqual([started.state, started.kind_label], ['pending', '上架'])
    t.mock.timers.tick(1600)
    const writing = sampleWork(ADMIN, 191).operations[0]
    assert.deepEqual([writing?.state, writing?.request, writing?.item_real_status_before], ['writing', { op_platform: 'all' }, 99])
    t.mock.timers.tick(2100)
    const w = sampleWork(ADMIN, 191)
    assert.deepEqual([w.operations[0]?.state, w.operations[0]?.status_after, w.status, w.can.online], ['done', 'online', 'online', false])
  })

  test('预约上架 → 已生效（定时上架）→ 取消预约第一次网易拒绝、再来一次已生效（回到审核通过）', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    const run = (listingId: number) => {
      t.mock.timers.tick(1600)
      sampleWork(ADMIN, listingId)
      t.mock.timers.tick(2100)
      return sampleWork(ADMIN, listingId)
    }
    assert.equal(sampleStartWork(ADMIN, 201, { kind: 'appoint_online', appoint_time: LATER }).appoint_time, `${LATER}:00`)
    const appointed = run(201)
    const a = appointed.operations[0]
    assert.deepEqual([a?.state, a?.appoint_online_time_after, appointed.status, appointed.can.cancel_appoint], ['done', `${LATER}:00`, 'appoint_online', true])
    sampleStartWork(ADMIN, 201, { kind: 'cancel_appoint' })
    const refused = run(201).operations[0]
    assert.deepEqual([refused?.state, refused?.netease_msg, refused?.appoint_online_time_before], ['rejected', '作品当前没有定时上架', `${LATER}:00`])
    sampleStartWork(ADMIN, 201, { kind: 'cancel_appoint' })
    const cancelled = run(201)
    assert.deepEqual([cancelled.operations[0]?.state, cancelled.status, sampleWorkPreview(ADMIN, 201, { kind: 'online' }).work?.appoint_online_time], ['done', 'accept', ''])
  })

  test('删除：结果不明（网易回了 ok、列表里还有它）→ 核对生效了 → 定结论 → 已在网易删除，什么都不能做', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    const started = sampleStartWork(ADMIN, 211, { kind: 'delete', confirm_name: '测试作品 · 草稿' })
    assert.equal(started.confirm_name, '测试作品 · 草稿')
    t.mock.timers.tick(1600)
    assert.equal(sampleWork(ADMIN, 211).operations[0]?.request, null)
    t.mock.timers.tick(2100)
    const open = sampleWork(ADMIN, 211).operations[0]
    assert.deepEqual([open?.state, open?.error_code, open?.method, open?.path], ['unknown', 'not_reflected', 'DELETE', `items/categories/pe/${DRAFT}`])
    const checked = sampleCheckWork(ADMIN, 211, open?.id ?? 0)
    assert.deepEqual([checked.check?.outcome, checked.can.resolve_done], ['effective', true])
    sampleResolveWork(ADMIN, 211, open?.id ?? 0, 'done')
    const w = sampleWork(ADMIN, 211)
    assert.deepEqual([w.deleted_on_netease, w.missing, w.operations[0]?.resolved_from, w.can.apply_review, w.can.delete], [open?.id, true, 'not_reflected', false, false])
    assert.ok(w.can.blockers.apply_review.some((b) => b.code === 'deleted_on_netease'))
  })

  test('取消预约结果不明 → 核对没生效（预约还在）→ 定成没生效', () => {
    const checked = sampleCheckWork(ADMIN, 221, 18)
    assert.deepEqual([checked.check?.outcome, checked.can.resolve_not_done], ['not_effective', true])
    assert.equal(sampleResolveWork(ADMIN, 221, 18, 'not_done').state, 'not_done')
  })

  test('结果不明：取消预约后网易把它上架了（unexpected_online）、网易记的预约时刻不一样（appoint_time_mismatch）；核对看不出来', () => {
    const tile = sampleWork(ADMIN, 51).operations[0]
    assert.deepEqual([tile?.kind, tile?.state, tile?.error_code, tile?.status_before, tile?.status_after], ['cancel_appoint', 'unknown', 'unexpected_online', 'appoint_online', 'online'])
    assert.equal(sampleCheckWork(ADMIN, 51, 21).check?.outcome, 'unclear')
    const star = sampleWork(ADMIN, 41)
    const op = star.operations[0]
    assert.deepEqual([star.status, op?.kind, op?.error_code], ['appoint_online', 'appoint_online', 'appoint_time_mismatch'])
    assert.match(op?.appoint_time ?? '', / 20:00:00$/)
    assert.match(op?.appoint_online_time_after ?? '', / 21:00:00$/)
    const checked = sampleCheckWork(ADMIN, 41, 22)
    assert.deepEqual([checked.check?.outcome, checked.can.resolve_needs_web, checked.appoint_online_time_after], ['unclear', true, op?.appoint_online_time_after])
    assert.equal(rejected(() => checkWorkResolve(ADMIN, 41, 22, 'done')).code, 'confirmation_required')
  })
})
