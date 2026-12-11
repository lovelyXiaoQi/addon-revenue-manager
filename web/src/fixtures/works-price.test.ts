/*
 * 示例的假服务端：改价（同 internal/works/selftest_price.go、lifecycle.go，提交 384a8e0、c6656d8、2026295）——能做什么、预览（读网易：
 * 现价、两种口径都相邻的档、规矩与平台记得的改价、定价设置里的原文）、400 bad_price / bad_confirm_price、折扣与活动、写完读详情
 * （三个字段都对上才算生效）、冷却、结果不明（price_mismatch）的核对。单独一个文件：从没动过的示例数据开始。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { NOW } from './now.ts'
import { WorkRejection, checkWorkStart, sampleCheckWork, sampleStartWork, sampleWork, sampleWorkPreview, type WorkViewer } from './works.ts'

const ADMIN: WorkViewer = { id: 1, name: '管理员', operate: true }
const GEAR = '4620358102664791375'

function rejected(run: () => unknown): { status: number; code: string; reasons: unknown } {
  try {
    run()
  } catch (error) {
    if (error instanceof WorkRejection) return { status: error.status, code: error.code, reasons: error.extra?.reasons }
    throw error
  }
  throw new Error('没有被拒')
}

const price = (p: number, rank: number) => ({ price_type: 'diamond', price: p, price_rank: rank })

describe('能做什么、预览', () => {
  test('已上架、钻石定价的能改价；别的状态、有没定结论的操作、账号在写、账号 3（定价档位没读到）不能', () => {
    assert.equal(sampleWork(ADMIN, 11).can.change_price, true)
    assert.deepEqual(
      sampleWork(ADMIN, 31).can.blockers.change_price.map((b) => b.code),
      ['account_busy'],
    )
    assert.deepEqual(
      sampleWork(ADMIN, 21).can.blockers.change_price.map((b) => b.code),
      ['account_busy', 'operation_open'],
    )
    assert.deepEqual(
      sampleWork(ADMIN, 151).can.blockers.change_price.map((b) => b.code),
      ['status_not_allowed'],
    )
    // 免费的：平台记的定价方式不是钻石
    assert.ok(sampleWork(ADMIN, 61).can.blockers.change_price.some((b) => b.code === 'price_type_fixed'))
    // 账号 3 的定价档位表没读到：can 直接为假（不用点了才知道），发起、预览都只列一遍
    const star = sampleWork(ADMIN, 51)
    assert.equal(star.can.change_price, false)
    assert.deepEqual(
      star.can.blockers.change_price.filter((b) => b.code === 'price_options_unavailable').map((b) => b.detail),
      ['这个网易账号的定价档位（表单配置）还没读到：等平台读到之后再改价'],
    )
    const r = rejected(() => checkWorkStart(ADMIN, 51, { kind: 'change_price', price_rank: 1, confirm_price: 600 }))
    assert.equal(r.code, 'work_blocked')
    assert.ok(Array.isArray(r.reasons) && r.reasons.filter((c) => c === 'price_options_unavailable').length === 1)
    const codes = sampleWorkPreview(ADMIN, 51, { kind: 'change_price' }).blockers.map((b) => b.code)
    assert.equal(codes.filter((c) => c === 'price_options_unavailable').length, 1)
    assert.equal(new Set(codes).size, codes.length)
  })

  test('预览（不带档位）：POST …/change_price，正文 null；现价、能改成的两档、规矩与上一次改价、定价设置的原文、未核实六条', () => {
    const p = sampleWorkPreview(ADMIN, 11, { kind: 'change_price' })
    assert.deepEqual([p.method, p.path, p.body, p.price_new], ['POST', `items/categories/pe/${GEAR}/change_price`, null, null])
    assert.deepEqual([p.work?.price_type, p.work?.price, p.work?.price_rank, p.work?.sync_pc], ['diamond', 600, 1, true])
    assert.deepEqual(p.price_choices, [price(300, 0), price(1000, 2)])
    assert.equal(p.price_ranks?.length, 11)
    assert.deepEqual(p.reads, ['作品列表', '这件作品的详情'])
    const rules = p.price_rules
    assert.deepEqual([rules?.cooldown_hours, rules?.quota, rules?.quota_days, rules?.changes_30d, rules?.next_allowed_at, rules?.last_changed_at], [24, 3, 30, 0, null, null])
    // 旅行背包 8 天前做成过一次
    const bag = sampleWorkPreview(ADMIN, 31, { kind: 'change_price' }).price_rules
    assert.deepEqual([bag?.changes_30d, bag?.last_changed_at], [1, NOW - 8 * 24 * 3600 + 2])
    assert.equal(rules?.adjust_tip, '快速修改价格功能只能修改上架临近价格档位，并免除审核，修改调整后24小时后才可以再次修改')
    assert.equal(p.blockers.length, 0)
    assert.deepEqual(
      p.unverified.map((u) => u.key),
      ['change_price 的方法与正文', '一次只能调一档（相邻的口径）', '档位表', '限时折扣、折扣活动、促销、联合活动、渠道价', '改价的冷却与次数', '同步了电脑版的作品'],
    )
  })

  test('带档位：要改成的、要发的正文；同档、不相邻的挡住；档位不存在、确认的钻石数不对 400', () => {
    const p = sampleWorkPreview(ADMIN, 11, { kind: 'change_price', price_rank: 2 })
    assert.deepEqual([p.price_new, p.body, p.blockers], [price(1000, 2), { price: 1000, price_rank: 2, price_type: 'diamond' }, []])
    assert.deepEqual(
      sampleWorkPreview(ADMIN, 11, { kind: 'change_price', price_rank: 1 }).blockers.map((b) => b.code),
      ['price_unchanged'],
    )
    // 下标差 1、价格中间隔着别的档（2000 和 5000 之间有 3000、4000）也不放行
    const far = sampleWorkPreview(ADMIN, 11, { kind: 'change_price', price_rank: 5 }).blockers
    assert.deepEqual(
      far.map((b) => b.code),
      ['price_step_too_large'],
    )
    assert.match(far[0]?.detail ?? '', /按价格 \/ 按档位不都相邻/)
    assert.equal(rejected(() => sampleWorkPreview(ADMIN, 11, { kind: 'change_price', price_rank: 99 })).code, 'bad_price')
    assert.equal(rejected(() => sampleWorkPreview(ADMIN, 11, { kind: 'change_price', price_rank: 2, confirm_price: 600 })).code, 'bad_confirm_price')
    assert.equal(rejected(() => sampleWorkPreview(ADMIN, 11, { kind: 'online', price_rank: 2 })).code, 'bad_price')
  })

  test('矿灯扩展：2000 钻两边都隔着别的档（没有能直接改到的）；联合活动期间挡住，说明里点出读到的键和值', () => {
    const p = sampleWorkPreview(ADMIN, 191, { kind: 'change_price' })
    assert.deepEqual([p.work?.price, p.work?.price_rank, p.price_choices], [2000, 3, []])
    const b = p.blockers.find((x) => x.code === 'has_discount')
    assert.equal(b?.detail, '详情里的 is_joint_activity 是 true：网易自己的折扣活动、促销、联合活动期间不改价（会怎样没见过）')
  })
})

describe('流转', () => {
  test('发起：档位、确认的钻石数先在身份确认之前回答；→ 排队中 → 读详情、记写之前的定价 → 已生效（三个字段都对上）；之后 24 小时内挡住', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    assert.equal(rejected(() => checkWorkStart(ADMIN, 11, { kind: 'change_price' })).code, 'bad_price')
    assert.equal(rejected(() => checkWorkStart(ADMIN, 11, { kind: 'change_price', price_rank: 2 })).code, 'bad_confirm_price')
    assert.equal(rejected(() => checkWorkStart(ADMIN, 11, { kind: 'change_price', price_rank: 2, confirm_price: 600 })).code, 'bad_confirm_price')
    const started = sampleStartWork(ADMIN, 11, { kind: 'change_price', price_rank: 2, confirm_price: 1000 })
    assert.deepEqual([started.state, started.kind_label, started.price_new, started.price_before], ['pending', '改价', price(1000, 2), null])
    t.mock.timers.tick(1600)
    const writing = sampleWork(ADMIN, 11).operations[0]
    assert.deepEqual([writing?.state, writing?.method, writing?.request, writing?.price_before], ['writing', 'POST', { price: 1000, price_rank: 2, price_type: 'diamond' }, price(600, 1)])
    t.mock.timers.tick(2100)
    const w = sampleWork(ADMIN, 11)
    const done = w.operations[0]
    assert.deepEqual([done?.state, done?.price_after, done?.status_changed, done?.reason], ['done', price(1000, 2), false, '定价是 1000 钻石（档位 2）'])
    assert.deepEqual(
      w.can.blockers.change_price.map((b) => b.code),
      ['price_cooldown'],
    )
    const rules = sampleWorkPreview(ADMIN, 11, { kind: 'change_price' }).price_rules
    assert.deepEqual([rules?.changes_30d, rules?.last_changed_at], [1, done?.written_at])
    assert.equal(rules?.next_allowed_at, (done?.written_at ?? 0) + 24 * 3600)
    // 旅行背包 8 天前那一次：写完读到的状态是上架准备中
    const bag = sampleWork(ADMIN, 31).operations[0]
    assert.deepEqual([bag?.kind, bag?.state, bag?.status_changed, bag?.status_after], ['change_price', 'done', true, 'online_preparing'])
  })

  test('结果不明（读到的钻石数对、档位不对：price_mismatch）→ 核对：看不出来，读到的定价照记', () => {
    const op = sampleWork(ADMIN, 21).operations[0]
    assert.deepEqual([op?.kind, op?.state, op?.error_code, op?.price_after], ['change_price', 'unknown', 'price_mismatch', price(1600, 7)])
    const checked = sampleCheckWork(ADMIN, 21, 27)
    assert.deepEqual([checked.check?.outcome, checked.check?.price, checked.can.resolve_needs_web], ['unclear', price(1600, 7), true])
    assert.match(checked.check?.reason ?? '', /^价格对不上：读到 1600 钻石（档位 7），发出去的是 1600 钻石（档位 8）$/)
  })
})
