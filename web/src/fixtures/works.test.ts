/*
 * 示例的假服务端：作品操作（同 internal/works，提交 c836da8、640cadd）——能做什么、不能做的原因、预览、发起 → 排队中 → 发送中 →
 * 结果、等确认排队 → 确认 → 已生效、结果不明 → 核对（看不出来 / 没生效 / 生效了）→ 定结论；挂到主包（主包候选、预览读到的名单、
 * 要发的 dlc_info、slaves_missing、已挂）。单独一个文件：从没动过的示例数据开始。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import {
  WorkRejection,
  checkWorkConfirm,
  checkWorkResolve,
  checkWorkStart,
  sampleCheckWork,
  sampleConfirmWorkQueue,
  sampleResolveWork,
  sampleStartWork,
  sampleWork,
  sampleWorkPreview,
  sampleWorkSummary,
  type WorkViewer,
} from './works.ts'

const ADMIN: WorkViewer = { id: 1, name: '管理员', operate: true }
const READER: WorkViewer = { id: 2, name: '成员甲', operate: false }

function rejected(run: () => unknown): { status: number; code: string; extra: unknown } {
  try {
    run()
  } catch (error) {
    if (error instanceof WorkRejection) return { status: error.status, code: error.code, extra: error.extra }
    throw error
  }
  throw new Error('没有被拒')
}

const codes = (listingId: number, kind: 'apply_review' | 'cancel_review' | 'attach_master') => sampleWork(ADMIN, listingId).can.blockers[kind].map((b) => b.code)

describe('能做什么、不能做的原因', () => {
  test('没有 works.operate：403', () => {
    assert.equal(rejected(() => sampleWork(READER, 11)).status, 403)
    assert.equal(sampleWorkSummary(READER, 81), undefined)
  })

  test('状态：已上架不能提审也不能撤回；审核未通过能提审；状态没读到；作品列表里看不到；不是手机版', () => {
    const gear = sampleWork(ADMIN, 11)
    assert.deepEqual([gear.status, gear.status_label, gear.can.apply_review, gear.can.cancel_review], ['online', '已上架', false, false])
    assert.deepEqual(codes(11, 'apply_review'), ['status_not_allowed'])
    assert.match(gear.can.blockers.apply_review[0]?.detail ?? '', /提审只在「待提交审核、审核未通过」时能做/)
    assert.deepEqual([sampleWork(ADMIN, 71).can.apply_review, codes(71, 'cancel_review')], [true, ['status_not_allowed']])
    assert.ok(codes(121, 'apply_review').includes('status_unknown'))
    assert.ok(codes(91, 'apply_review').includes('listing_missing'))
    assert.ok(codes(12, 'apply_review').includes('not_supported'))
  })

  test('账号在写（账号 2 有提交在发）、这件作品有提交没了结、有没定结论的操作', () => {
    assert.ok(codes(81, 'cancel_review').includes('account_busy'))
    assert.ok(codes(51, 'apply_review').includes('submission_open'))
    assert.ok(codes(61, 'apply_review').includes('operation_open'))
    assert.ok(codes(111, 'apply_review').includes('operation_open'))
    // 提交详情里的 work：迷你农场（#40）最近一次是从提交上点的提审
    const summary = sampleWorkSummary(ADMIN, 81)
    assert.deepEqual([summary?.status, summary?.last_operation?.state, summary?.can.cancel_review], ['reviewing', 'done', false])
  })

  test('操作列表新的在前、按 before 往前翻；操作级的 can；等确认排队时 blockers 是此刻确认会被什么挡住', () => {
    const page = sampleWork(ADMIN, 11, 0, 2)
    assert.deepEqual([page.operations.map((o) => o.id), page.has_more], [[4, 3], true])
    assert.deepEqual(
      sampleWork(ADMIN, 11, 3, 2).operations.map((o) => o.state),
      ['failed', 'rejected'],
    )
    // 等确认排队：离第一次请求不到 3 分钟（confirm_after 之前）不能确认
    const queue = sampleWork(ADMIN, 111).operations[0]
    assert.deepEqual([queue?.state, queue?.queue_length, queue?.can.confirm_queue, queue?.blockers], ['queue_confirm', 8, false, []])
    assert.equal(queue?.confirm_after, (queue?.written_at ?? 0) + 180)
    assert.match(queue?.unverified.find((u) => u.key.startsWith('确认排队'))?.check ?? '', /第一次遇到先别确认/)
    assert.equal(rejected(() => checkWorkConfirm(ADMIN, 111, 7)).code, 'confirm_too_soon')
    // 从提交上点的、确认过排队的一次；发起人的账号已删除的一次
    const farm = sampleWork(ADMIN, 81).operations[0]
    assert.deepEqual([farm?.submission_id, farm?.check_apply, farm?.attempts, farm?.started_by_name], [40, true, 2, '管理员'])
    assert.equal(sampleWork(ADMIN, 11).operations.find((o) => o.id === 1)?.started_by_deleted, true)
  })
})

describe('预览', () => {
  test('提审：PUT、正文带审核备注、未核实的写法（审核未通过时多一条）；撤回提审不带备注；不对的备注、种类 400', () => {
    const p = sampleWorkPreview(ADMIN, 71, { kind: 'apply_review', note: '  修了贴图。 ' })
    assert.deepEqual([p.method, p.path, p.body, p.note, p.blockers], ['PUT', 'items/categories/pe/4620993018475629104/apply_review', { apply_review_text: '修了贴图。', is_check_apply: false }, '修了贴图。', []])
    assert.deepEqual(
      p.unverified.map((u) => u.key),
      ['apply_review_text、is_check_apply', '列表多久反映提审', 'data.need_check_apply、data.queue_length', '状态 reject 时提审', '确认排队（is_check_apply: true）'],
    )
    const c = sampleWorkPreview(ADMIN, 11, { kind: 'cancel_review' })
    assert.deepEqual([c.body, c.allowed_statuses, c.unverified.length], [{}, ['preparing', 'reviewing'], 1])
    assert.equal(rejected(() => sampleWorkPreview(ADMIN, 11, { kind: 'cancel_review', note: '理由' })).code, 'bad_note')
    assert.equal(rejected(() => sampleWorkPreview(ADMIN, 71, { kind: 'apply_review', note: '<b>粗</b>' })).code, 'bad_note')
    assert.equal(rejected(() => sampleWorkPreview(ADMIN, 71, { kind: 'apply_review', note: '字'.repeat(501) })).code, 'bad_note')
    assert.equal(rejected(() => sampleWorkPreview(ADMIN, 71, { kind: 'publish' })).code, 'bad_kind')
  })

  test('发起时不能做：409 work_blocked（reasons 是代号）；submission_id 不是这件作品的已传到网易的提交：400 bad_submission', () => {
    const r = rejected(() => checkWorkStart(ADMIN, 11, { kind: 'apply_review' }))
    assert.deepEqual([r.status, r.code, r.extra], [409, 'work_blocked', { reasons: ['status_not_allowed'] }])
    assert.equal(rejected(() => checkWorkStart(ADMIN, 71, { kind: 'apply_review', submission_id: 40 })).code, 'bad_submission')
  })
})

describe('流转', () => {
  test('结果不明 → 核对看不出来：要在网页上看过（confirmed_on_netease_web）、满 10 分钟后两种都能定', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    assert.equal(rejected(() => checkWorkResolve(ADMIN, 61, 6, 'done')).code, 'check_required')
    const unclear = sampleCheckWork(ADMIN, 61, 6)
    assert.deepEqual([unclear.check?.outcome, unclear.can.resolve_needs_web, unclear.can.resolve_done, unclear.can.resolve_not_done], ['unclear', true, false, false])
    assert.equal(rejected(() => checkWorkResolve(ADMIN, 61, 6, 'done')).code, 'confirmation_required')
    const soon = rejected(() => checkWorkResolve(ADMIN, 61, 6, 'not_done', true))
    assert.equal(soon.code, 'resolve_too_soon')
    assert.ok(((soon.extra as { retry_after?: number }).retry_after ?? 0) > 0)
    t.mock.timers.tick(60 * 1000)
    const ready = sampleWork(ADMIN, 61).operations[0]
    assert.deepEqual([ready?.can.resolve_done, ready?.can.resolve_not_done], [true, true])
    const done = sampleResolveWork(ADMIN, 61, 6, 'done', true)
    assert.deepEqual([done.state, done.resolution, done.resolved_by], ['done', 'done', 1])
  })

  test('等确认排队 → 核对没生效（等够 10 分钟之后）→ 定成没生效；之后能再发起', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    t.mock.timers.tick(8 * 60 * 1000)
    const not = sampleCheckWork(ADMIN, 111, 7)
    assert.deepEqual([not.check?.outcome, not.can.resolve_not_done, not.can.resolve_needs_web], ['not_effective', true, false])
    assert.equal(sampleResolveWork(ADMIN, 111, 7, 'not_done').state, 'not_done')
    assert.equal(sampleWork(ADMIN, 111).can.apply_review, true)
  })

  test('发起提审 → 排队中 → 发送中 → 等确认排队 → 确认排队 → 排队中 → 发送中 → 已生效', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    const started = sampleStartWork(ADMIN, 111, { kind: 'apply_review', note: '首次提审。' })
    assert.deepEqual([started.state, started.attempts, started.started_by_name], ['pending', 0, '管理员'])
    // 同一个账号有操作在排着：别的作品不能做
    assert.ok(codes(11, 'cancel_review').includes('account_busy'))
    t.mock.timers.tick(1600)
    const writing = sampleWork(ADMIN, 111).operations[0]
    assert.deepEqual([writing?.state, writing?.request], ['writing', { apply_review_text: '首次提审。', is_check_apply: false }])
    t.mock.timers.tick(2100)
    const queue = sampleWork(ADMIN, 111).operations[0]
    assert.deepEqual([queue?.state, queue?.queue_length, queue?.can.confirm_queue], ['queue_confirm', 5, false])
    // 离第一次请求满 3 分钟才能确认
    assert.equal(rejected(() => checkWorkConfirm(ADMIN, 111, queue?.id ?? 0)).code, 'confirm_too_soon')
    t.mock.timers.tick(3 * 60 * 1000)
    assert.equal(sampleWork(ADMIN, 111).operations[0]?.can.confirm_queue, true)
    const confirmed = sampleConfirmWorkQueue(ADMIN, 111, queue?.id ?? 0)
    assert.deepEqual([confirmed.state, confirmed.check_apply], ['pending', true])
    t.mock.timers.tick(1600)
    assert.equal(sampleWork(ADMIN, 111).operations[0]?.state, 'writing')
    t.mock.timers.tick(2100)
    const done = sampleWork(ADMIN, 111).operations[0]
    assert.deepEqual([done?.state, done?.attempts, done?.request, done?.status_after], ['done', 2, { apply_review_text: '首次提审。', is_check_apply: true }, 'reviewing'])
  })

  test('像素画框：提审 → 已生效（审核中）→ 撤回提审 → 已生效（回到待提交审核）', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    sampleStartWork(ADMIN, 71, { kind: 'apply_review', note: '修了贴图。' })
    t.mock.timers.tick(1600)
    assert.equal(sampleWork(ADMIN, 71).operations[0]?.state, 'writing')
    t.mock.timers.tick(2100)
    assert.deepEqual([sampleWork(ADMIN, 71).status, sampleWork(ADMIN, 71).can.cancel_review], ['reviewing', true])
    sampleStartWork(ADMIN, 71, { kind: 'cancel_review' })
    t.mock.timers.tick(1600)
    sampleWork(ADMIN, 71)
    t.mock.timers.tick(2100)
    const w = sampleWork(ADMIN, 71)
    assert.deepEqual([w.operations[0]?.state, w.status, w.can.apply_review], ['done', 'init', true])
  })
})

const GEAR = '4620358102664791375'
const CONVEYOR = '4620358102665120015'
const CLOCKWORK = '4620358102663380902'

describe('挂到主包', () => {
  test('能做什么：只对待提交审核的手机版 add-ons；主包候选是同账号在架的 add-ons；前置模组不行；提交详情给资料里的主包', () => {
    const conveyor = sampleWork(ADMIN, 151)
    assert.deepEqual([conveyor.can.attach_master, conveyor.dlc, conveyor.master_candidates.map((c) => [c.item_id, c.name, c.listing_id])], [true, null, [[GEAR, '齿轮工坊', 11]]])
    assert.ok(codes(61, 'attach_master').includes('not_supported'))
    assert.ok(codes(161, 'attach_master').includes('operation_open'))
    assert.ok(codes(11, 'attach_master').includes('status_not_allowed'))
    const summary = sampleWorkSummary(ADMIN, 151, 52)
    assert.deepEqual([summary?.suggested_master, summary?.dlc, summary?.can.attach_master], [{ item_id: GEAR, item_name: '齿轮工坊' }, null, true])
    assert.equal(sampleWorkSummary(ADMIN, 81, 40)?.suggested_master, null)
    // 更早的：后台真发之前名单变了（list_changed）、排了超过 10 分钟没开始发
    assert.deepEqual(
      conveyor.operations.map((o) => [o.kind, o.state, o.error_code, o.method, o.path]),
      [
        ['attach_master', 'failed', 'list_changed', 'POST', `items/categories/pe/${CONVEYOR}/update`],
        ['attach_master', 'failed', 'stale_pending', 'POST', `items/categories/pe/${CONVEYOR}/update`],
      ],
    )
  })

  test('预览：读作品列表、这件作品、主包；主包现有的名单、名单摘要；以前挂过、现在不在名单里的要放行（master_lost_slaves）', () => {
    const p = sampleWorkPreview(ADMIN, 151, { kind: 'attach_master', submission_id: 52 })
    assert.deepEqual([p.method, p.body, p.reads], ['POST', null, ['作品列表', '这件作品的详情', '主包的详情']])
    assert.deepEqual(
      [p.master?.name, p.master?.status, p.master?.count, p.master?.slaves.map((x) => [x.item_name, x.in_list, x.status])],
      ['齿轮工坊', 'online', 3, [['齿轮工坊 · 旧版扩展', false, ''], ['蒸汽机关扩展', true, 'init'], ['风车扩展', true, 'init']]],
    )
    assert.deepEqual(
      p.dlc_info?.slave_list?.map((x) => x.item_name),
      ['齿轮工坊 · 旧版扩展', '蒸汽机关扩展', '风车扩展', '传送带扩展包'],
    )
    assert.match(p.list_digest, /^[0-9a-f]{64}$/)
    assert.deepEqual([p.lost.map((x) => x.item_id), p.blockers.map((b) => b.code)], [[CLOCKWORK], ['master_lost_slaves']])
    const ok = sampleWorkPreview(ADMIN, 151, { kind: 'attach_master', submission_id: 52, lost_acknowledged: true })
    assert.deepEqual([ok.blockers, ok.list_digest, ok.unverified.length], [[], p.list_digest, 3])
    assert.equal(rejected(() => sampleWorkPreview(ADMIN, 151, { kind: 'attach_master' })).code, 'bad_master')
    assert.equal(rejected(() => sampleWorkPreview(ADMIN, 151, { kind: 'attach_master', master_item_id: '123' })).code, 'bad_master')
    assert.equal(rejected(() => sampleWorkPreview(ADMIN, 151, { kind: 'attach_master', master_item_id: CONVEYOR })).code, 'bad_master')
    assert.equal(rejected(() => sampleWorkPreview(ADMIN, 151, { kind: 'apply_review', master_item_id: GEAR })).code, 'bad_master')
    assert.equal(rejected(() => sampleWorkPreview(ADMIN, 151, { kind: 'attach_master', master_item_id: GEAR, note: '备注' })).code, 'bad_note')
    // 选一件不在候选里、还不是主包的：发起时 409，预览里另有读网易之后的判断
    const frame = '4620993018475629104'
    const q = sampleWorkPreview(ADMIN, 151, { kind: 'attach_master', master_item_id: frame })
    assert.ok(['master_not_candidate', 'master_not_master'].every((c) => q.blockers.some((b) => b.code === c)))
    assert.equal(q.dlc_info, null)
    assert.deepEqual(rejected(() => checkWorkStart(ADMIN, 151, { kind: 'attach_master', master_item_id: frame, list_digest: p.list_digest })).extra, { reasons: ['master_not_candidate'] })
  })

  test('结果不明：主包或原有副包变了（related_changed）、被拒之后没读到主包（rejected_unverified）；定结论之后代号放进 resolved_from', () => {
    const windmill = sampleWork(ADMIN, 171).operations[0]
    assert.deepEqual([windmill?.state, windmill?.error_code, windmill?.related_changed.map((c) => [c.role, c.key, c.before, c.after])], [
      'unknown',
      'related_changed',
      [
        ['master', 'item_version', '1.4', '1.5'],
        ['slave', 'apply_review_time', '', '2026-12-07T04:58:30.000000+00:00'],
      ],
    ])
    const checked = sampleCheckWork(ADMIN, 171, 12)
    assert.deepEqual([checked.check?.outcome, checked.check?.related_changed?.length, checked.error_code], ['effective', 2, 'related_changed'])
    const waterwheel = sampleWork(ADMIN, 181).operations[0]
    assert.deepEqual([waterwheel?.state, waterwheel?.error_code, waterwheel?.netease_msg], ['unknown', 'rejected_unverified', '参数错误'])
    assert.equal(sampleCheckWork(ADMIN, 181, 13).check?.outcome, 'not_effective')
    // 定过结论的：代号在 resolved_from、定结论的人的名字；确认过排队的：谁、什么时候
    const gear3 = sampleWork(ADMIN, 11).operations.find((o) => o.id === 3)
    assert.deepEqual([gear3?.error_code, gear3?.reason, gear3?.resolved_from, gear3?.resolved_by_name], ['', '人工定结论：没生效', 'write_unknown', '管理员'])
    const farm = sampleWork(ADMIN, 81).operations[0]
    assert.deepEqual([farm?.confirmed_by, farm?.confirmed_by_name, typeof farm?.confirmed_at], [1, '管理员', 'number'])
  })

  test('slaves_missing：少了的带写之前的状态；定结论要放行（missing_unacknowledged）；之后主包已挂、标出有副包缺失，还能核对', () => {
    const steam = sampleWork(ADMIN, 161)
    assert.deepEqual(
      steam.operations.map((o) => [o.id, o.state, o.error_code]),
      [
        [11, 'unknown', 'slaves_missing'],
        [9, 'rejected', 'netease_rejected'],
        [8, 'failed', 'master_not_master'],
      ],
    )
    const op = steam.operations[0]
    assert.deepEqual([op?.missing.map((x) => [x.item_name, x.in_list, x.status]), op?.list_before.length], [[['齿轮工坊 · 发条玩具', true, 'online']], 2])
    const checked = sampleCheckWork(ADMIN, 161, 11)
    assert.deepEqual([checked.check?.outcome, checked.check?.missing.map((x) => x.item_id), checked.can.resolve_done], ['effective', [CLOCKWORK], true])
    const r = rejected(() => sampleResolveWork(ADMIN, 161, 11, 'done'))
    assert.deepEqual([r.code, r.extra], ['missing_unacknowledged', { reasons: [CLOCKWORK] }])
    const done = sampleResolveWork(ADMIN, 161, 11, 'done', false, true)
    assert.deepEqual([done.state, done.error_code, done.reason, done.resolved_from, done.resolved_by_name, done.can.check], ['done', '', '人工定结论：生效了', 'slaves_missing', '管理员', true])
    const after = sampleWork(ADMIN, 161)
    assert.deepEqual([after.dlc?.master_item_id, after.dlc?.has_missing, after.dlc?.missing.map((x) => x.item_id), after.can.attach_master], [GEAR, true, [CLOCKWORK], false])
    // 还没补回：核对一次照旧少着
    assert.equal(sampleCheckWork(ADMIN, 161, 11).missing.length, 1)
  })

  test('发起：要带名单摘要（bad_list_digest）；名单变了不发（list_changed）；以前挂过的没放行不发（master_lost_slaves）；放行后已生效、残留被清掉', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    const run = () => {
      t.mock.timers.tick(1600)
      sampleWork(ADMIN, 151)
      t.mock.timers.tick(2100)
      return sampleWork(ADMIN, 151).operations[0]
    }
    assert.equal(rejected(() => sampleStartWork(ADMIN, 151, { kind: 'attach_master', submission_id: 52 })).code, 'bad_list_digest')
    const p = sampleWorkPreview(ADMIN, 151, { kind: 'attach_master', submission_id: 52, lost_acknowledged: true })
    sampleStartWork(ADMIN, 151, { kind: 'attach_master', submission_id: 52, list_digest: '0'.repeat(64), lost_acknowledged: true })
    assert.deepEqual([run()?.state, run()?.error_code], ['failed', 'list_changed'])
    sampleStartWork(ADMIN, 151, { kind: 'attach_master', submission_id: 52, list_digest: p.list_digest })
    assert.deepEqual([run()?.state, run()?.error_code], ['failed', 'master_lost_slaves'])
    const started = sampleStartWork(ADMIN, 151, { kind: 'attach_master', submission_id: 52, list_digest: p.list_digest, lost_acknowledged: true })
    assert.deepEqual([started.state, started.master_item_id, started.master_name, started.lost_acknowledged], ['pending', GEAR, '齿轮工坊', true])
    t.mock.timers.tick(1600)
    const writing = sampleWork(ADMIN, 151).operations[0]
    assert.deepEqual([writing?.state, writing?.list_before.map((x) => x.in_list)], ['writing', [false, true, true]])
    t.mock.timers.tick(2100)
    const w = sampleWork(ADMIN, 151)
    const done = w.operations[0]
    assert.deepEqual([done?.state, done?.residue_dropped.map((x) => x.item_name), done?.missing], ['done', ['齿轮工坊 · 旧版扩展'], []])
    assert.deepEqual([w.dlc?.master_name, w.dlc?.has_missing, w.can.attach_master], ['齿轮工坊', false, false])
    assert.equal(sampleWorkSummary(ADMIN, 151, 52)?.dlc?.master_item_id, GEAR)
  })
})
