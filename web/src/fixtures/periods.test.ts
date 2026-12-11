/*
 * 示例数据模式下的结算期（src/api/endpoints/periods.ts 调的那几个函数）：改的是内存里的示例数据，
 * 口径与 internal/ledger 的 Detail、SetBankAmount、CalculateWith、coverage.go 一致。
 * 这些测试会改动模块里的状态，所以按顺序写在一个文件里（node --test 每个文件单独一个进程，不影响别的测试文件）。
 */
import assert from 'node:assert/strict'
import { test } from 'node:test'

import type { PeriodDetail, PeriodEvent, PeriodSyncedEvent } from '@/types/periods'

import type { SampleDeduction } from './deductions.ts'
import { listDisputes, markSamplePulledToday, resolveDisputes } from './disputes.ts'
import { NOW } from './now.ts'
import {
  PERIODS,
  SampleRejection,
  calculatePeriod,
  createPeriod,
  finishPeriodSync,
  periodByMonth,
  periodDetailById,
  periodEvents,
  periodSyncRange,
  setBankAmount,
  setPeriodDeductions,
  setPeriodNotes,
} from './periods.ts'
import { runningSampleJobs, startSampleJob } from './sync.ts'

const sum = (values: readonly number[]) => values.reduce((a, b) => a + b, 0)

/** 本期记录里有人点的「重新拉取这一期」，旧的在前。 */
function manualSyncs(id: number): (PeriodSyncedEvent & PeriodEvent)[] {
  return (periodEvents(id) ?? [])
    .filter((e): e is PeriodSyncedEvent & PeriodEvent => e.kind === 'synced' && e.actor !== null)
    .toReversed()
}

/**
 * 走一遍示例的「重新拉取这一期」（同 api/endpoints/periods.ts）：fixtures/sync 的示例任务算出结果摘要，结束时照着它补上
 * 没拉全的日子、记一条本期记录。
 */
function pullPeriod(periodId: number, from: string, to: string, at: number): void {
  startSampleJob(
    {
      scope: 'period',
      account_id: null,
      period_id: periodId,
      period_label: null,
      component_id: null,
      component_name: null,
      component_item_id: null,
      from,
      to,
      started_at: at,
      requested_by: 1,
      requested_by_name: '管理员',
    },
    `period:${periodId}`,
    0,
    0,
    (result) => finishPeriodSync(periodId, from, to, '管理员', at, result),
  )
  runningSampleJobs(1)
}

function detail(id: number): PeriodDetail {
  const d = periodDetailById(id)
  assert.ok(d)
  return d
}

const row = (d: PeriodDetail, account: number, platform: 'pe' | 'pc') => {
  const r = d.accounts.find((a) => a.account_id === account && a.platform === platform)
  assert.ok(r, `${account} ${platform}`)
  return r
}

/** 每人应得 + 公账 = 已计算部分的到账；每人的明细加起来等于他的应得。 */
function assertBalanced(d: PeriodDetail) {
  // 逐行：到账 = 税费 + 共有成本 + 组件成本 + 成员应得 + 公账
  const calculated = d.accounts.filter((a) => a.calculated_at)
  const calculatedBank = sum(calculated.map((a) => a.bank_amount_fen ?? 0))
  const deducted = sum(calculated.map((a) => (a.tax_fen ?? 0) + (a.cost_fen ?? 0) + (a.component_cost_fen ?? 0)))
  assert.equal(sum(d.member_shares.map((s) => s.earned_fen)) + d.company_fen + deducted, calculatedBank)
  for (const s of d.member_shares) assert.equal(sum(s.items.map((i) => i.earned_fen)), s.earned_fen, s.member_name)
}

/** 期望抛出某个代号的拒绝，返回整个拒绝（说明和另带的内容）。 */
function rejectionOf(run: () => unknown, code: string): SampleRejection {
  try {
    run()
  } catch (error) {
    assert.ok(error instanceof SampleRejection, String(error))
    assert.equal(error.code, code)
    return error
  }
  assert.fail(`应当拒绝（${code}）`)
}

/** 期望抛出某个代号的拒绝，返回说明。 */
function rejection(run: () => unknown, code: string): string {
  try {
    run()
  } catch (error) {
    assert.ok(error instanceof SampleRejection, String(error))
    assert.equal(error.code, code)
    return error.message
  }
  assert.fail(`应当被拒绝：${code}`)
}

test('2026-09 已结算；建平台那天点过一次「重新拉取这一期」', () => {
  const d = detail(1)
  assert.equal(d.status, 'settled')
  // 已付、未付由 api/endpoints 按看的人的权限补上，这里还没有
  assert.ok(d.member_shares.every((s) => s.paid_fen === null && s.unpaid_fen === null))
  assertBalanced(d)
  // 建平台那天点过一次「重新拉取这一期」：没有要拉的
  assert.deepEqual(
    manualSyncs(1).map((e) => [e.total, e.components, e.skipped, e.error]),
    [[0, 0, 0, '']],
  )
})

test('2026-10：网易出了一张 0 元的结算单，按结算单填了 0、一起算了', () => {
  const d = detail(2)
  assert.deepEqual([row(d, 2, 'pc').bank_amount_fen, row(d, 2, 'pc').bank_source, row(d, 2, 'pc').bank_statement_id], [0, 'statement', 15])
  assert.equal(d.status, 'settled')
  assert.deepEqual([d.progress.rows, d.progress.entered, d.progress.calculated, d.progress.accounts_entered], [5, 5, 5, 3])
  // 合计只算录了到账的行（同 ledger.statusOf）
  const pc = row(d, 1, 'pc')
  assert.equal(d.bank_total_fen, sum(d.accounts.map((a) => a.bank_amount_fen ?? 0)))
  assert.equal(d.company_fen, sum(d.accounts.filter((a) => a.bank_amount_fen !== null).map((a) => a.company_fen ?? 0)))
  assert.ok(pc.distributable_fen !== null && pc.distributable_fen > 0)
  // 本期记录：算完后重新拉取过两次，一次被中止、一次出错
  assert.deepEqual(
    manualSyncs(2).map((e) => [e.total, e.components, e.skipped, e.aborted, e.error]),
    [
      [9, 4, 5, true, ''],
      [9, 0, 9, false, '服务器内部错误'],
    ],
  )
})

test('扣除项的示例：2026-10 算后改过、算不下去（组件成本超过分到的）、有一项没落到行上、分成已变；2026-11 算后改过；2026-12 照抄了按比例的税费', () => {
  const oct = detail(2)
  assert.deepEqual(
    [oct.deductions?.revision, oct.deductions?.changed_after_calculation, oct.deductions?.error?.code],
    [2, true, 'component_cost_exceeds'],
  )
  assert.equal(oct.deductions?.error?.detail, '组件「星辉矿业」本期分到 863.54 元，共有成本要扣 5000.00 元（到「宣传」为止），超过了分到的')
  assert.deepEqual(
    oct.deductions?.items.map((x) => [x.name, x.applied, x.component_name]),
    [
      ['增值税', true, null],
      ['服务器', false, null],
      ['宣传', true, '星辉矿业'],
    ],
  )
  assert.deepEqual(row(oct, 2, 'pe').shares_drift, { components: 1, component_ids: [2] })
  // 算过的行是定格的（当时没有扣除项）：税费、共有成本是 0，不是预览
  assert.deepEqual([row(oct, 2, 'pe').tax_fen, row(oct, 2, 'pe').deductions_preview, row(oct, 2, 'pe').deductions], [0, false, []])
  const nov = detail(3)
  assert.deepEqual([nov.deductions?.changed_after_calculation, nov.deductions?.error, nov.deductions?.items.length], [true, null, 3])
  // 没设分成的组件不在明细里列，个数记在账号行上；它们流水不齐的缺口照列、带 unregistered
  assert.ok(!nov.records.some((r) => r.shares.length === 0))
  assert.equal(row(nov, 3, 'pe').unregistered_components, 1)
  assert.deepEqual(
    row(nov, 3, 'pe').coverage?.gaps.map((g) => [g.component_id, g.unregistered ?? false]),
    [
      [5, false],
      [9, true],
    ],
  )
  assert.equal(row(nov, 3, 'pe').coverage?.unregistered_incomplete, 1)
  assert.deepEqual(detail(4).deductions?.items.map((x) => [x.name, x.kind]), [['增值税', 'percent']])
})

test('2026-10 计算时方块家具最后 3 天没拉全，之后补上了：现在的流水和计算时不一样', () => {
  const d = detail(2)
  const r = row(d, 3, 'pe')
  assert.ok(r.drift)
  assert.equal(r.drift.components, 1)
  assert.ok(r.drift.diff_diamonds > 0)
  assert.equal(r.drift.live_total_diamonds - r.total_diamonds, r.drift.diff_diamonds)
  const record = d.records.find((x) => x.component_id === 5)
  assert.ok(record?.live_net_diamonds !== null && record?.live_net_diamonds !== undefined)
  assert.equal((record?.live_net_diamonds ?? 0) - (record?.totals.net_diamonds ?? 0), r.drift.diff_diamonds)
  // 其余算过的行没变
  assert.equal(row(d, 2, 'pe').drift?.components, 0)
  // 全部拉全了：覆盖情况都齐
  assert.ok(d.accounts.every((a) => a.coverage?.incomplete === 0))
})

test('2026-11（稿 B）：进度、拉取情况（按实际拉全的日子）、账号 3 · PE 的缺口', () => {
  const d = detail(3)
  // 账号 2 · PC（像素旗帜）一钻都没有、11-19、11-20 没拉全、11-21 是相邻日不可信的争议：待核对，算进 rows、不算录入，整期不算结清
  assert.deepEqual(d.progress, {
    rows: 5,
    entered: 3,
    calculated: 3,
    unverified: 1,
    accounts: 3,
    accounts_entered: 1,
    calculated_at: d.accounts[0]?.calculated_at,
  })
  assert.equal(d.status, 'partial')
  assert.deepEqual(
    d.accounts.map((a) => [a.account_id, a.platform, a.unverified, a.item_list_after_end]),
    [
      [1, 'pe', false, true],
      [1, 'pc', false, true],
      [2, 'pe', false, true],
      [2, 'pc', true, true],
      [3, 'pe', false, false],
    ],
  )
  // 拉取情况：没裁决的争议那几天只算争议、不算缺失，也不打断「已拉全到」（像素旗帜 11-19 起没拉全）
  assert.deepEqual(d.sync, { last_success_at: NOW, synced_to: '2026-11-18', failing: 1, incomplete: 2, missing_days: 4, disputed_days: 5, linked_days: 0 })
  assert.equal(d.unfinished_days, 0)
  // 账号 3 · PE 照常拉取的：星辉矿业、方块家具，加上免费但没设跳过的方块路标（免费只是不用设分成，流水照拉）；
  // 旧版材质包今天才从作品列表消失、卖过：消失之前的缺口照样拦计算
  assert.deepEqual(row(d, 3, 'pe').coverage, {
    components: 3,
    incomplete: 2,
    missing_days: 3,
    first_missing: '2026-11-20',
    vanished: 0,
    vanished_missing_days: 0,
    gaps: [
      { component_id: 5, name: '方块家具', item_id: '4620884410293857761', vanished: false, blocking: true, missing_days: 2, ranges: ['2026-11-20~2026-11-21'] },
      { component_id: 9, name: '旧版材质包', item_id: '4620275519304618847', vanished: true, blocking: true, missing_days: 1, ranges: ['2026-11-21'], unregistered: true },
    ],
    disputed_days: 0,
    disputes: [],
    linked_days: 0,
    links: [],
    unregistered_incomplete: 1,
  })
  // 账号 1 · PE：齿轮工坊 11-14、11-15（同一次拉取）和像素画框 11-03 有争议：只算争议、不算缺失
  const a1 = row(d, 1, 'pe').coverage
  assert.deepEqual(
    a1?.disputes.map((x) => [x.component_id, x.day, x.kind, x.batch, x.stored_orders - x.upstream_orders]),
    [
      [1, '2026-11-14', 'shrunk', '7c1e9a40d2b35f86', 3],
      [1, '2026-11-15', 'shrunk', '7c1e9a40d2b35f86', 3],
      [7, '2026-11-03', 'shrunk', '2f84b1c09e6d7a35', 1],
    ],
  )
  assert.deepEqual([a1?.incomplete, a1?.missing_days, a1?.disputed_days], [0, 0, 3])
  const gears = d.records.find((r) => r.component_id === 1 && r.platform === 'pc')
  assert.deepEqual([gears?.item_id, gears?.covered_through, gears?.missing_days, gears?.live_net_diamonds], ['4620471935520649902', '2026-11-21', 0, 412_800])
  assertBalanced(d)
  assert.equal(d.accounts[0]?.email_masked, 'a1***@163.com')
  // 拉全了的才列「自动拉取完成」：这一期还有缺口，不列
  assert.ok(!periodEvents(3)?.some((e) => e.kind === 'synced' && e.actor === null))
  // 录入之前那次重新拉取：账号 3 没有凭据，它下面的 3 个没拉
  const [pull] = manualSyncs(3)
  assert.deepEqual(
    [pull?.total, pull?.components, pull?.skipped, pull?.unavailable.map((u) => [u.account_label, u.skipped])],
    [9, 6, 3, [['账号 3', 3]]],
  )
})

test('流水没拉全时计算被拒绝并说清缺了什么（开头照实际有的写）；确认照算要带上待确认内容，带的过时了是 confirm_stale；带此刻的就照算', () => {
  // 先去掉这一期的扣除项：没有扣除项时结果和原来一分不差
  setPeriodDeductions(3, detail(3).deductions?.revision ?? 0, [])
  setBankAmount(3, 3, 'pe', 144_837, NOW, '管理员')
  const message = rejection(() => calculatePeriod(3, false, NOW + 60, '管理员'), 'flow_incomplete')
  assert.match(message, /^流水没拉全，有没裁决的流水争议：/)
  assert.match(message, /账号 3 手机版：2 个组件缺 3 天（方块家具 2026-11-20 至 2026-11-21；旧版材质包 2026-11-21）/)
  // 只有争议的「账号 × 平台」只说争议，不说缺几天
  assert.match(message, /账号 1 手机版：3 天流水有争议（齿轮工坊 2026-11-14 库里 \d+ 单、上游 \d+ 单/)
  assert.match(message, /另有 1 个「账号 × 平台」在这一期结束之后没有拿到过完整的作品列表。$/)
  // 待确认内容：要算的四项里的缺口（全部日子）、争议（编号和版本）、作品列表
  const confirm = detail(3).confirm
  assert.ok(confirm)
  assert.deepEqual(
    [confirm.empty, confirm.gaps, confirm.disputes.map((x) => x.version), confirm.links, confirm.unfinished_days, confirm.item_lists],
    [
      false,
      [
        { component_id: 5, platform: 'pe', ranges: ['2026-11-20~2026-11-21'] },
        { component_id: 9, platform: 'pe', ranges: ['2026-11-21'] },
      ],
      [1, 2, 1, 1],
      [],
      0,
      [{ account_id: 3, platform: 'pe' }],
    ],
  )
  // 只发 confirm_incomplete、不带待确认内容：拒绝，带上此刻的
  assert.deepEqual(rejectionOf(() => calculatePeriod(3, true, NOW + 60, '管理员'), 'confirm_stale').extra, { confirm })
  // 看过之后争议的候选值又变了（版本不一样）：同样拒绝
  const old = { ...confirm, disputes: confirm.disputes.map((x) => ({ ...x, version: x.version + 1 })) }
  rejection(() => calculatePeriod(3, true, NOW + 60, '管理员', old), 'confirm_stale')
  const result = calculatePeriod(3, true, NOW + 60, '管理员', confirm)
  assert.equal(result.rows, 4)
  assert.deepEqual(
    result.incomplete.map((r) => [r.account_id, r.platform, r.components, r.missing_days, r.first_missing, r.disputed_days, r.linked_days]),
    [
      [1, 'pe', 0, 0, '', 3, 0],
      [2, 'pe', 0, 0, '', 1, 0],
      [3, 'pe', 2, 3, '2026-11-20', 0, 0],
    ],
  )
  assert.deepEqual(result.vanished, [])
  assert.deepEqual(
    result.item_list_unverified.map((c) => [c.account_id, c.platform, c.complete_at > 0]),
    [[3, 'pe', true]],
  )
  assert.equal(result.unfinished_days, 0)
  const d = detail(3)
  // 账号 2 · PC 待核对：整期不算结清
  assert.equal(d.status, 'partial')
  // 144,837 × 411,600 ÷ 438,900 正好是 135,828
  assert.deepEqual([row(d, 3, 'pe').distributable_fen, row(d, 3, 'pe').company_fen], [135_828, 9_009])
  assert.equal(sum(result.by_member.map((m) => m.earned_fen)), result.distributable_fen)
  assertBalanced(d)
})

test('改已计算的到账：在定格的数据上重新分配，一直是已计算；改成 0、再改回来，每一笔都回到原样', () => {
  const before = detail(3)
  const pc = row(before, 1, 'pc')
  const calculatedAt = pc.calculated_at
  const original = before.member_shares.map((s) => [s.member_id, s.earned_fen])
  const events = periodEvents(3)?.length ?? 0

  setBankAmount(3, 1, 'pc', 200_000, NOW + 120, '管理员')
  let d = detail(3)
  assert.deepEqual([row(d, 1, 'pc').bank_amount_fen, row(d, 1, 'pc').calculated_at, row(d, 1, 'pc').distributable_fen], [200_000, calculatedAt, 200_000])
  assert.equal(d.status, 'partial')
  assert.equal(d.records.find((r) => r.component_id === 1 && r.platform === 'pc')?.earned_fen, 200_000)
  assertBalanced(d)

  setBankAmount(3, 1, 'pc', 0, NOW + 180, '管理员')
  d = detail(3)
  assert.deepEqual([row(d, 1, 'pc').distributable_fen, row(d, 1, 'pc').company_fen, row(d, 1, 'pc').calculated_at], [0, 0, calculatedAt])
  const pcItems = d.member_shares.flatMap((s) => s.items.filter((i) => i.account_id === 1 && i.platform === 'pc'))
  assert.equal(pcItems.length, 3, '到账为 0 时参与分成的每一笔照样在，金额 0')
  assert.ok(pcItems.every((i) => i.earned_fen === 0))
  assertBalanced(d)

  setBankAmount(3, 1, 'pc', 136_224, NOW + 240, '管理员')
  d = detail(3)
  assert.deepEqual(
    d.member_shares.map((s) => [s.member_id, s.earned_fen]),
    original,
  )
  // 金额没变：什么都不做，也不记
  const count = periodEvents(3)?.length ?? 0
  assert.equal(count, events + 3)
  setBankAmount(3, 1, 'pc', 136_224, NOW + 300, '管理员')
  assert.equal(periodEvents(3)?.length, count)
})

test('清除到账才作废那一行算好的分成', () => {
  setBankAmount(3, 1, 'pc', null, NOW + 360, '管理员')
  const d = detail(3)
  const pc = row(d, 1, 'pc')
  assert.deepEqual([pc.bank_amount_fen, pc.calculated, pc.calculated_at, pc.distributable_fen], [null, false, 0, null])
  assert.ok(!d.member_shares.some((s) => s.items.some((i) => i.account_id === 1 && i.platform === 'pc')))
  assert.equal(d.status, 'partial')
  assertBalanced(d)
})

test('一项到账都没有的结算期不能计算；不存在的结算期是 404', () => {
  rejection(() => calculatePeriod(4, false, NOW, '管理员'), 'no_bank_amount')
  rejection(() => calculatePeriod(99, false, NOW, '管理员'), 'not_found')
  rejection(() => setBankAmount(99, 1, 'pe', 1, NOW, '管理员'), 'not_found')
  rejection(() => setBankAmount(3, 99, 'pe', 1, NOW, '管理员'), 'not_found')
})

test('还没结束的结算期：缺口和「还没结束」都要确认；重新拉取补上了缺口之后只剩「还没结束」', () => {
  const dec = detail(4)
  assert.equal(dec.unfinished_days, 16)
  assert.equal(row(dec, 1, 'pe').coverage?.incomplete, 1)
  setBankAmount(4, 1, 'pe', 100_000, NOW, '管理员')
  assert.match(rejection(() => calculatePeriod(4, false, NOW, '管理员'), 'flow_incomplete'), /这一期还有 16 天没到/)

  // 重新拉取这一期：账号 1 正常，像素画框 12-03 补上了；本期记录里多一条（有发起人），和任务的结果摘要一样
  const range = periodSyncRange(4, false)
  assert.deepEqual(range, { from: '2026-11-22', to: '2026-12-07', label: '2026-12' })
  pullPeriod(4, range.from, range.to, NOW + 30)
  assert.equal(row(detail(4), 1, 'pe').coverage?.incomplete, 0)
  // 只拉到会话正常的账号 1 下的 16 个「组件 × 平台」（含从未上架的星空观测台、传送带扩展包、蒸汽机关扩展、风车扩展、水车扩展和演示上架、预约、删除的六件、演示自测的两件：没设跳过就照拉，只是没有流水）；
  // 账号 2（已失效，含像素旗帜电脑版、滑轮扩展、风扇扩展）、3（没有凭据，含免费的方块路标）的拉不到，也不算失败：记成不可用，写明原因和没拉几个
  const [synced] = manualSyncs(4)
  assert.deepEqual([synced?.total, synced?.components, synced?.failed, synced?.skipped], [25, 16, 0, 9])
  assert.deepEqual(
    synced?.unavailable.map((u) => [u.account_id, u.skipped]),
    [
      [2, 6],
      [3, 3],
    ],
  )
  assert.ok(synced?.errors.includes('网易账号未登录'))
  // 齿轮工坊手机版 12-01 是 2026-11 那批争议的关联日：那批裁决完之前照样拦计算，「自动拉取完成」也不列
  assert.equal(row(detail(4), 1, 'pe').coverage?.linked_days, 1)
  assert.ok(!periodEvents(4)?.some((e) => e.kind === 'synced' && e.actor === null))
  assert.equal(
    rejection(() => calculatePeriod(4, false, NOW, '管理员'), 'flow_incomplete'),
    '有没裁决的流水争议的关联日：账号 1 手机版：1 天是没裁决的流水争议的关联日（齿轮工坊 2026-12-01 多 6 单，对应的争议在 2026-11 期 2026-11-14、2026-11 期 2026-11-15）。这一期还有 16 天没到。',
  )
  // 那批争议整组裁决之后关联日了结（保留之前齿轮工坊手机版要拉到今天：示例里那批是今天早些时候拉出来的，先拉）
  const gears = listDisputes({ openOnly: true }).filter((x) => x.batch === '7c1e9a40d2b35f86')
  const seenGears = new Map(gears.map((x) => [x.id, x.version] as [number, number]))
  assert.deepEqual(resolveDisputes({ batch: '7c1e9a40d2b35f86' }, 'keep', { id: 1, name: '管理员' }, NOW, seenGears), { needsPull: gears })
  markSamplePulledToday(1, 'pe')
  resolveDisputes({ batch: '7c1e9a40d2b35f86' }, 'keep', { id: 1, name: '管理员' }, NOW, seenGears)
  assert.equal(row(detail(4), 1, 'pe').coverage?.linked_days, 0)
  // 都拉全了：最近的定时拉取也列出来（旅行背包在连续失败，带着出错说明；定时拉取不记不可用的账号）
  const auto = periodEvents(4)?.find((e): e is PeriodSyncedEvent & PeriodEvent => e.kind === 'synced' && e.actor === null)
  assert.deepEqual([auto?.failed, auto?.errors, auto?.unavailable], [1, ['连接网易开发者平台失败：请求超时'], []])
  // 定时拉取：操作人是 null，不是删掉的账号
  assert.equal(auto?.actor_deleted, false)
  assert.equal(auto?.total, (auto?.components ?? 0) + (auto?.failed ?? 0))

  assert.match(rejection(() => calculatePeriod(4, false, NOW, '管理员'), 'period_not_ended'), /这一期到 2026-12-22 结束，还有 16 天没到/)
  const confirm = detail(4).confirm
  assert.deepEqual(confirm, { empty: false, gaps: [], disputes: [], links: [], unfinished_days: 16, item_lists: [] })
  const result = calculatePeriod(4, true, NOW, '管理员', confirm ?? undefined)
  assert.deepEqual([result.rows, result.unfinished_days, result.incomplete.length], [1, 16, 0])
})

test('重新拉取这一期：结束超过 60 天要确认（说明是写给人看的），还没开始的不能拉；账号不可用的补不上', () => {
  const old = rejection(() => periodSyncRange(1, false), 'old_period_confirm')
  assert.match(old, /已经过去 77 天/)
  assert.doesNotMatch(old, /confirm_old/) // 不写请求参数（界面原样显示这段话）
  assert.deepEqual(periodSyncRange(1, true), { from: '2026-08-23', to: '2026-09-21', label: '2026-09' })
  const jan = createPeriod({ year: 2027, month: 1 }, NOW, '管理员')
  rejection(() => periodSyncRange(jan.id, false), 'period_not_started')
  // 账号 3 没有凭据：方块家具的缺口拉不回来
  pullPeriod(3, '2026-10-23', '2026-11-21', NOW + 400)
  assert.equal(row(detail(3), 3, 'pe').coverage?.incomplete, 2)
})

test('新建结算期：起止日期按结算日规则，追加在列表后面', () => {
  assert.equal(periodByMonth(2027, 2), undefined)
  const p = createPeriod({ year: 2027, month: 2 }, NOW, '管理员')
  assert.deepEqual([p.start_day, p.end_day, p.settlement_day, p.created_at], ['2027-01-23', '2027-02-19', 19, NOW])
  assert.equal(PERIODS.at(-1)?.id, p.id)
  const d = detail(p.id)
  assert.deepEqual([d.status, d.member_shares.length, d.unfinished_days], ['pending', 0, 28])
  assert.deepEqual(periodEvents(p.id)?.map((e) => e.kind), ['created'])
})

test('备注记在本期记录里，新的在前', () => {
  const updated = setPeriodNotes(3, '账号 3 的到账月底再核对一次', NOW + 500, '管理员')
  assert.equal(updated.notes, '账号 3 的到账月底再核对一次')
  assert.equal(detail(3).period.notes, '账号 3 的到账月底再核对一次')
  const kinds = periodEvents(3)?.map((e) => e.kind)
  assert.deepEqual(kinds?.slice(0, 2), ['notes_updated', 'synced'])
  assert.equal(kinds?.at(-1), 'created')
})

const ded = (o: Partial<SampleDeduction>): SampleDeduction => ({
  name: '税',
  stage: 'tax',
  kind: 'percent',
  value: 600,
  account_id: null,
  platform: null,
  component_id: null,
  ...o,
})

test('扣除项：整表替换（版本不对、检查同服务端）；没算的行按现在的扣除项预览；计算时定格；定格了扣除的期改任何一行的到账整期作废；组件成本超过分到的算不下去', () => {
  const rev = detail(3).deductions?.revision ?? 0
  rejection(() => setPeriodDeductions(3, rev + 5, []), 'deductions_stale')
  rejection(() => setPeriodDeductions(3, rev, [ded({ name: ' ' })]), 'bad_deduction_name')
  // 错误体带 index：重名的指向后出现的那一项
  assert.deepEqual(rejectionOf(() => setPeriodDeductions(3, rev, [ded({}), ded({})]), 'duplicate_deduction_name').extra, { index: 1 })
  assert.deepEqual(rejectionOf(() => setPeriodDeductions(3, rev, [ded({}), ded({ name: '另一项', value: 10_001 })]), 'bad_deduction_value').extra, { index: 1 })
  rejection(() => setPeriodDeductions(3, rev, [ded({ value: 10_001 })]), 'bad_deduction_value')
  rejection(() => setPeriodDeductions(3, rev, [ded({ kind: 'fixed', value: 0 })]), 'bad_deduction_value')
  rejection(() => setPeriodDeductions(3, rev, [ded({ component_id: 1 })]), 'bad_deduction_scope')
  rejection(() => setPeriodDeductions(3, rev, [ded({ stage: 'cost', component_id: 9 })]), 'component_not_registered')
  const items = [
    ded({ name: '增值税' }),
    ded({ name: '广告费', stage: 'cost', kind: 'fixed', value: 30_000 }),
    ded({ name: '宣传', stage: 'cost', kind: 'fixed', value: 20_000, component_id: 1 }),
  ]
  assert.equal(setPeriodDeductions(3, rev, items).revision, rev + 1)
  // 和现在一样：版本不变
  assert.equal(setPeriodDeductions(3, rev + 1, items).revision, rev + 1)
  // 录了到账、没算的行按现在的扣除项预览
  setBankAmount(3, 1, 'pc', 136_224, NOW + 400, '管理员')
  let d = detail(3)
  assert.equal(d.deductions?.changed_after_calculation, true)
  const pc = row(d, 1, 'pc')
  assert.deepEqual([pc.calculated, pc.deductions_preview, pc.tax_fen, pc.after_tax_fen], [false, true, 8_173, 136_224 - 8_173])
  assert.deepEqual(
    pc.deductions.map((x) => x.name),
    ['增值税', '广告费', '宣传'],
  )
  // 期一级每项的全期合计：算后改过时是预览的（各行预览合计）
  const previewTax = sum(d.accounts.flatMap((a) => (a.deductions_preview ? a.deductions.filter((x) => x.name === '增值税').map((x) => x.amount_fen) : [])))
  assert.ok((d.deductions?.items[0]?.amount_fen ?? 0) >= previewTax && previewTax > 0)
  calculatePeriod(3, true, NOW + 600, '管理员', detail(3).confirm ?? undefined)
  d = detail(3)
  assert.equal(d.deductions?.changed_after_calculation, false)
  const calculated = d.accounts.filter((a) => a.calculated)
  assert.ok(calculated.every((a) => !a.deductions_preview && (a.tax_fen ?? 0) > 0))
  assertBalanced(d)
  // 算过、算后没改过：每项的全期合计是定格的各行合计
  assert.deepEqual(
    d.deductions?.items.map((x) => x.amount_fen),
    ['增值税', '广告费', '宣传'].map((name) => sum(calculated.flatMap((a) => a.deductions.filter((x) => x.name === name).map((x) => x.amount_fen)))),
  )
  assert.equal(d.deductions?.items[1]?.amount_fen, 30_000)
  // 组件成本记在齿轮工坊的两个平台上：分到 − 组件成本 = 分得
  const gear = d.records.filter((r) => r.component_id === 1)
  assert.equal(sum(gear.map((r) => r.component_cost_fen ?? 0)), 20_000)
  for (const r of gear) assert.equal((r.allotted_fen ?? 0) - (r.component_cost_fen ?? 0), r.earned_fen)
  assert.equal(d.deductions?.frozen, true)
  // 给没算过的行录到账：别的行不受影响
  setBankAmount(3, 2, 'pc', 1, NOW + 650, '管理员')
  assert.equal(detail(3).accounts.filter((a) => a.calculated).length, calculated.length)
  // 定格了扣除：改的这一行本身算过时，这一期算过的行都作废
  setBankAmount(3, 2, 'pe', 500_000, NOW + 700, '管理员')
  d = detail(3)
  assert.ok(d.accounts.every((a) => !a.calculated))
  assert.deepEqual(d.member_shares, [])
  // 组件成本超过它分到的：详情里标出来，计算以同样的错误拒绝
  setPeriodDeductions(3, d.deductions?.revision ?? 0, [ded({ name: '宣传', stage: 'cost', kind: 'fixed', value: 99_999_999, component_id: 1 })])
  const broken = detail(3).deductions
  assert.deepEqual([broken?.error?.code, broken?.error?.index, broken?.items[0]?.amount_fen], ['component_cost_exceeds', 0, null])
  assert.deepEqual(rejectionOf(() => calculatePeriod(3, true, NOW + 800, '管理员', detail(3).confirm ?? undefined), 'component_cost_exceeds').extra, { index: 0 })
})
