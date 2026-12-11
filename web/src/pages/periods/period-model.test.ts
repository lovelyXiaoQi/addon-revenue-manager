import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type {
  AccountRow,
  Coverage,
  MemberShare,
  PeriodDetail,
  PeriodEvent,
  PeriodProgress,
  PeriodSyncedEvent,
  PeriodSyncState,
  RecordRow,
} from '@/types/periods'
import type { SyncJobResult } from '@/types/sync'

import { periodDetailById } from '../../fixtures/periods.ts'
import { periodStatusTag } from '../../lib/period.ts'
import {
  BANK_STATE_TAG,
  MAX_BANK_FEN,
  bankState,
  calcAck,
  calcPlan,
  describeEvents,
  describeSynced,
  driftTag,
  gapLines,
  earnedView,
  flowCheck,
  gapDaysText,
  gapRangeText,
  listedBankTotal,
  multiPlatformAccounts,
  parseBankInput,
  payoutProgress,
  payoutTotals,
  payoutVisible,
  pendingSharesNote,
  periodPreview,
  periodSpanText,
  periodSteps,
  periodSyncOutcome,
  recordDrift,
  redistributePreview,
  bankEditEffect,
  recalcEffect,
  rowBlocks,
  shareStatus,
  sharesNote,
  suggestNewPeriod,
  uncountedGaps,
  yearOptions,
} from './period-model.ts'

/** 版式稿里的「现在」：2026-12-07 13:10 北京时间。 */
const NOW = 1_796_620_200
const TODAY = '2026-12-07'

function sample(id: number): PeriodDetail {
  const detail = periodDetailById(id)
  assert.ok(detail)
  return detail
}
const nov = () => sample(3)

type BankRow = Pick<AccountRow, 'bank_amount_fen' | 'calculated' | 'total_diamonds' | 'unverified'>

const bankRow = (bank: number | null, calculatedAt: number, total = 100, unverified = false): BankRow => ({
  bank_amount_fen: bank,
  calculated: calculatedAt !== 0,
  total_diamonds: total,
  unverified,
})

/** 2026-11 那样的四项、三个账号；没给的字段都是 0。 */
const pendingProgress = (p: Partial<PeriodProgress>): PeriodProgress => ({
  rows: 4,
  entered: 0,
  calculated: 0,
  unverified: 0,
  accounts: 3,
  accounts_entered: 0,
  calculated_at: 0,
  ...p,
})

const NOV_PERIOD = { start_day: '2026-10-23', end_day: '2026-11-21' }

const statusLabel = (status: 'pending' | 'partial' | 'settled', p?: Partial<PeriodProgress>, today = TODAY) =>
  periodStatusTag({ ...NOV_PERIOD, status, progress: p ? pendingProgress(p) : undefined }, today).label

/** 列表里的一期（只有「到账合计」一格用到的字段）。 */
const summary = (bank: number | null, entered: number) => ({
  bank_total_fen: bank,
  progress: pendingProgress({ entered }),
})

const coverage = (c: Partial<Coverage> = {}): Coverage => ({
  components: 2,
  incomplete: 0,
  missing_days: 0,
  first_missing: '',
  vanished: 0,
  vanished_missing_days: 0,
  gaps: [],
  disputed_days: 0,
  disputes: [],
  linked_days: 0,
  links: [],
  ...c,
})

/** 一行「账号 × 平台」：没给的字段按「已录入、没计算、流水齐全」。 */
const account = (a: Partial<AccountRow>): AccountRow => ({
  account_id: 1,
  account_label: '账号 1',
  account_active: true,
  email_masked: '',
  platform: 'pe',
  total_diamonds: 1000,
  registered_diamonds: 800,
  bank_amount_fen: 330,
  distributable_fen: null,
  company_fen: null,
  calculated: (a.calculated_at ?? 0) !== 0,
  calculated_at: 0,
  unverified: false,
  bank_source: 'manual',
  bank_statement_id: null,
  statement_check: { state: 'none', statement_id: null, amount_fen: null, count: 0 },
  tax_fen: 0,
  cost_fen: 0,
  after_tax_fen: null,
  net_fen: null,
  component_cost_fen: 0,
  deductions: [],
  deductions_preview: false,
  unregistered_components: 0,
  shares_drift: null,
  item_list_complete_at: NOW,
  item_list_after_end: true,
  coverage: coverage(),
  drift: null,
  statement: null,
  statements: [],
  ...a,
})

describe('到账金额的输入', () => {
  test('常见写法都能解析成整数分', () => {
    assert.deepEqual(parseBankInput('6634.32'), { ok: true, fen: 663_432 })
    assert.deepEqual(parseBankInput(' 6,634.3 '), { ok: true, fen: 663_430 })
    assert.deepEqual(parseBankInput('¥ 6634'), { ok: true, fen: 663_400 })
    assert.deepEqual(parseBankInput('￥6634.32'), { ok: true, fen: 663_432 })
    assert.deepEqual(parseBankInput('６６３４．３２'), { ok: true, fen: 663_432 })
    assert.deepEqual(parseBankInput('6634.32元'), { ok: true, fen: 663_432 })
    assert.deepEqual(parseBankInput('0'), { ok: true, fen: 0 })
  })

  test('不经过浮点（0.29、19.99 这类浮点乘 100 会出错的数）', () => {
    assert.deepEqual(parseBankInput('0.29'), { ok: true, fen: 29 })
    assert.deepEqual(parseBankInput('19.99'), { ok: true, fen: 1999 })
    assert.deepEqual(parseBankInput('0.1'), { ok: true, fen: 10 })
    assert.deepEqual(parseBankInput('999999999.99'), { ok: true, fen: MAX_BANK_FEN - 1 })
  })

  test('不对的写法说清楚哪里不对', () => {
    assert.deepEqual(parseBankInput(''), { ok: false, error: '请填写到账金额' })
    assert.deepEqual(parseBankInput('   '), { ok: false, error: '请填写到账金额' })
    assert.deepEqual(parseBankInput('6634.321'), { ok: false, error: '最多两位小数' })
    assert.deepEqual(parseBankInput('12a'), { ok: false, error: '格式应为 6634.32' })
    assert.deepEqual(parseBankInput('1e5'), { ok: false, error: '格式应为 6634.32' })
    assert.deepEqual(parseBankInput('-5'), { ok: false, error: '不能是负数' })
    const tooBig = parseBankInput('1000000000')
    assert.equal(tooBig.ok, false)
    assert.match('error' in tooBig ? tooBig.error : '', /^超出上限 [\d,]+\.99$/)
  })
})

describe('状态', () => {
  test('「账号 × 平台」的状态分得清：没流水的不算待录入', () => {
    assert.equal(bankState(bankRow(null, 0)), 'missing')
    assert.equal(bankState(bankRow(100, 0)), 'entered')
    assert.equal(bankState(bankRow(100, NOW)), 'calculated')
    assert.equal(bankState(bankRow(null, 0, 0)), 'idle')
    assert.equal(bankState(bankRow(0, 0, 0)), 'entered')
    // 没录到账、一钻都没有、又有拦计算的缺口或争议：待核对（不是「无流水」）
    assert.equal(bankState(bankRow(null, 0, 0, true)), 'unverified')
    assert.equal(BANK_STATE_TAG.unverified.label, '待核对')
  })

  test('结算期状态标签：给了进度就说清楚差什么', () => {
    assert.equal(statusLabel('pending', {}), '待录入')
    assert.equal(statusLabel('pending', { rows: 0 }), '无流水')
    assert.equal(statusLabel('partial', { entered: 3, calculated: 3 }), '待录入') // 稿 B：账号 3 还没录
    assert.equal(statusLabel('partial', { entered: 4, calculated: 3 }), '待计算')
    assert.equal(statusLabel('partial'), '结算中') // 只给了 status（旧的调用方式）
    assert.equal(statusLabel('settled', { entered: 4, calculated: 4 }), '已结算')
    assert.equal(statusLabel('pending', {}, '2026-11-21'), '进行中') // 结算日当天还没结束
    assert.equal(statusLabel('pending', {}, '2026-10-22'), '未开始')
  })

  test('列表里的到账合计：没录过、看不到的不显示', () => {
    assert.equal(listedBankTotal(summary(132_821, 3)), 132_821)
    assert.equal(listedBankTotal(summary(0, 2)), 0) // 真的录了 0
    assert.equal(listedBankTotal(summary(0, 0)), null) // 一项都没录
    assert.equal(listedBankTotal(summary(null, 3)), null) // 只看自己的人拿不到金额
  })
})

/** 一个没拉全的组件：缺 11-20 至 11-21 两天。 */
const gap = (component_id: number, vanished = false, blocking = !vanished) => ({
  component_id,
  name: `组件 ${component_id}`,
  item_id: `i${component_id}`,
  vanished,
  blocking,
  missing_days: 2,
  ranges: ['2026-11-20~2026-11-21'],
})

describe('流水齐不齐、算过之后变没变', () => {
  test('缺的日子的写法', () => {
    assert.equal(gapRangeText('2026-11-20~2026-11-21', 2026), '11-20 至 11-21')
    assert.equal(gapRangeText('2026-11-21', 2026), '11-21')
    assert.equal(gapRangeText('2025-12-30~2026-01-02', 2026), '2025-12-30 至 01-02')
    assert.equal(gapDaysText({ ranges: ['2026-11-01', '2026-11-03~2026-11-04', '2026-11-08', '2026-11-10'], missing_days: 5 }, 2026), '11-01、11-03 至 11-04、11-08 等 4 段')
  })

  test('示例的 2026-11：只有争议的行不算没拉全（incomplete 为 0）；账号 2 · PC 待核对；旧版材质包今天才消失、卖过（消失之前的缺口照样拦）', () => {
    const check = flowCheck(nov())
    assert.deepEqual(
      check.incomplete.map((a) => [a.account_id, a.platform]),
      [
        [2, 'pc'],
        [3, 'pe'],
      ],
    )
    assert.deepEqual(check.vanished, [])
    assert.deepEqual(
      check.disputed.map((a) => [a.account_id, a.platform, a.coverage?.disputed_days]),
      [
        [1, 'pe', 3],
        [2, 'pe', 1],
        // 像素旗帜电脑版 11-21：相邻日不可信
        [2, 'pc', 1],
      ],
    )
    assert.deepEqual([check.drifted.length, check.unfinished], [0, 0])
  })

  test('流水检查表：拦不拦看 gap.blocking——录了到账的拦计算、没录的待补拉、只提醒的排后面；没列出来的个数', () => {
    // 组件 8 已经消失、卖过：消失之前的缺口照样拦（blocking），和还在列表里的排在一起
    const entered = account({
      coverage: coverage({ incomplete: 4, vanished: 1, gaps: [gap(1), gap(2), gap(8, true, true), gap(9, true)] }),
    })
    const unentered = account({ account_id: 2, bank_amount_fen: null, coverage: coverage({ incomplete: 1, gaps: [gap(3)] }) })
    const { lines, unlisted } = gapLines({ incomplete: [entered, unentered], vanished: [entered] })
    assert.deepEqual(
      lines.map((l) => [l.row.account_id, l.gap.component_id, l.state]),
      [
        [1, 1, 'blocking'],
        [1, 2, 'blocking'],
        [1, 8, 'blocking'],
        [2, 3, 'pending'],
        [1, 9, 'vanished'],
      ],
    )
    // 账号 1 拦计算的有 4 个，只列了 3 个
    assert.equal(unlisted, 1)
  })

  test('算过之后流水变了：账号那一行的标签、组件明细的差', () => {
    const oct = sample(2)
    const drifted = flowCheck(oct).drifted
    assert.deepEqual(drifted.map((a) => [a.account_id, a.platform]), [[3, 'pe']])
    const row = drifted[0]
    assert.ok(row?.drift)
    assert.match(driftTag(row) ?? '', /^实时 \+[\d,]+ 钻$/)
    const record = oct.records.find((r) => r.component_id === 5)
    assert.ok(record)
    assert.equal(recordDrift(record), row.drift.diff_diamonds)
    const steady = oct.records.find((r) => r.component_id === 1 && r.platform === 'pe')
    assert.ok(steady)
    assert.equal(recordDrift(steady), null)
    assert.equal(recordDrift({ frozen: false, live_net_diamonds: null, totals: steady.totals }), null)
    const calculated = { calculated_at: 1_765_000_000 }
    assert.equal(driftTag(account({ ...calculated, drift: { live_total_diamonds: 900, diff_diamonds: -100, components: 2 } })), '实时 -100 钻')
    // 合计没变、只是有的组件变了
    assert.equal(driftTag(account({ ...calculated, drift: { live_total_diamonds: 1000, diff_diamonds: 0, components: 1 } })), '实时 ±0 钻')
    // 没算过、没变的没有标签
    assert.equal(driftTag(account({ drift: { live_total_diamonds: 900, diff_diamonds: -100, components: 2 } })), null)
    assert.equal(driftTag(account({ ...calculated, drift: { live_total_diamonds: 1000, diff_diamonds: 0, components: 0 } })), null)
  })
})

describe('计算前的检查', () => {
  test('流水没拉全：要确认（服务端会 409 flow_incomplete）', () => {
    const detail = {
      unfinished_days: 0,
      accounts: [account({ coverage: coverage({ incomplete: 1, missing_days: 2, first_missing: '2026-11-20' }) }), account({ account_id: 2, bank_amount_fen: null })],
    }
    const plan = calcPlan(detail)
    assert.equal(plan.verdict, 'confirm')
    assert.deepEqual([plan.rows.length, plan.incomplete.length, plan.missing.length, plan.notEnded], [1, 1, 1, false])
  })

  test('没裁决的流水争议：同样要确认（409 flow_incomplete），单列出有争议的行', () => {
    const plan = calcPlan({ unfinished_days: 0, accounts: [account({ coverage: coverage({ disputed_days: 2 }) }), account({ account_id: 2 })] })
    assert.equal(plan.verdict, 'confirm')
    assert.deepEqual([plan.incomplete.length, plan.disputed.length, plan.itemList.length], [1, 1, 0])
    // 示例的 2026-11：账号 1 · PE 只有争议（incomplete 为 0、争议日不算缺失），照样在要确认的行里
    const novPlan = calcPlan(nov())
    const a1 = novPlan.incomplete.find((a) => a.account_id === 1 && a.platform === 'pe')
    assert.deepEqual([a1?.coverage?.incomplete, a1?.coverage?.missing_days, a1?.coverage?.disputed_days, novPlan.verdict], [0, 0, 3, 'confirm'])
  })

  test('还没结束：不管下面有没有要拉流水的组件都要确认（409 period_not_ended）；没结束的不查作品列表', () => {
    assert.equal(calcPlan({ unfinished_days: 3, accounts: [account({})] }).verdict, 'confirm')
    assert.equal(calcPlan({ unfinished_days: 3, accounts: [account({})] }).notEnded, true)
    // 全是跳过拉取的也一样
    const skipped = calcPlan({ unfinished_days: 3, accounts: [account({ coverage: coverage({ components: 0 }), item_list_after_end: false })] })
    assert.deepEqual([skipped.verdict, skipped.notEnded, skipped.itemList.length], ['confirm', true, 0])
  })

  test('结束之后没拿到过完整的作品列表：要确认（409 item_list_unverified），只看要算的行', () => {
    const plan = calcPlan({
      unfinished_days: 0,
      accounts: [account({ item_list_after_end: false, item_list_complete_at: 0 }), account({ account_id: 2, bank_amount_fen: null, item_list_after_end: false })],
    })
    assert.equal(plan.verdict, 'confirm')
    assert.deepEqual(plan.itemList.map((a) => a.account_id), [1])
    assert.equal(calcPlan({ unfinished_days: 0, accounts: [account({})] }).verdict, 'ok')
  })

  test('勾选框的文字按待确认内容里有的几样拼起来', () => {
    const none = { gaps: [], disputes: [], links: [], unfinished_days: 0, item_lists: [] }
    const gapItem = { component_id: 5, platform: 'pe' as const, ranges: ['2026-11-20~2026-11-21'] }
    const dispute = { id: 3, version: 1 }
    const link = {
      batch: 'b',
      component_id: 1,
      platform: 'pe' as const,
      day: '2026-12-01',
      old_orders: 240,
      new_orders: 246,
      old_net_diamonds: 81_600,
      new_net_diamonds: 83_640,
      disputes: [{ id: 3, version: 1 }],
    }
    const itemList = { account_id: 3, platform: 'pe' as const }
    assert.equal(calcAck({ ...none, gaps: [gapItem] }), '按现有流水照算，缺失记入审计日志')
    assert.equal(calcAck({ ...none, gaps: [gapItem], disputes: [dispute] }), '按现有流水照算，缺失、争议记入审计日志')
    assert.equal(calcAck({ ...none, disputes: [dispute], links: [link] }), '按现有流水照算，争议、关联日记入审计日志')
    assert.equal(calcAck({ ...none, unfinished_days: 14 }), '照算，本期结束后需重新计算')
    assert.equal(calcAck({ ...none, item_lists: [itemList] }), '照算，未发现的作品不计入')
    assert.equal(calcAck({ ...none, gaps: [gapItem], item_lists: [itemList] }), '按现有流水照算，缺失记入审计日志，未发现的作品不计入')
  })

  test('要不要确认看待确认内容（服务端算的）：为空就直接算；没有它（没有那两种权限）时按各行推', () => {
    const empty = { empty: true, gaps: [], disputes: [], links: [], unfinished_days: 0, item_lists: [] }
    const gappy = account({ coverage: coverage({ incomplete: 1, missing_days: 2 }) })
    assert.equal(calcPlan({ unfinished_days: 0, accounts: [gappy], confirm: empty }).verdict, 'ok')
    assert.equal(calcPlan({ unfinished_days: 0, accounts: [account({})], confirm: { ...empty, empty: false, disputes: [{ id: 3, version: 2 }] } }).verdict, 'confirm')
    assert.equal(calcPlan({ unfinished_days: 0, accounts: [gappy], confirm: null }).verdict, 'confirm')
    // 关联日同样拦计算（ledger.Coverage.Blocks）
    const linked = account({ coverage: coverage({ linked_days: 1 }) })
    assert.deepEqual([rowBlocks(linked), calcPlan({ unfinished_days: 0, accounts: [linked] }).incomplete.length], [true, 1])
  })

  test('没录到账：没得算；已经算过的是重算', () => {
    assert.equal(calcPlan({ unfinished_days: 0, accounts: [account({ bank_amount_fen: null })] }).verdict, 'nothing')
    const mixed = calcPlan({
      unfinished_days: 0,
      accounts: [account({ calculated_at: NOW, drift: { live_total_diamonds: 1100, diff_diamonds: 100, components: 1 } }), account({ account_id: 2 })],
    })
    assert.equal(mixed.verdict, 'ok')
    assert.deepEqual([mixed.rows.length, mixed.recalculating.length, mixed.drifted.length], [2, 1, 1])
  })

  test('示例的 2026-11（账号 3 还没录）：账号 1、2 下有没裁决的争议，重新计算要确认；待核对的不参与', () => {
    const plan = calcPlan(nov())
    assert.equal(plan.verdict, 'confirm')
    assert.deepEqual(plan.missing.map((a) => a.account_id), [3])
    assert.deepEqual(plan.unverified.map((a) => [a.account_id, a.platform]), [[2, 'pc']])
    assert.deepEqual(plan.disputed.map((a) => [a.account_id, a.platform]), [
      [1, 'pe'],
      [2, 'pe'],
    ])
    assert.equal(plan.recalculating.length, 3)
    assert.deepEqual(plan.itemList, [])
  })
})

describe('改到账的预览', () => {
  test('改已计算的到账、重新计算：确认里的那一句（金额按元写，不带 ¥）', () => {
    assert.equal(bankEditEffect('账号 3 · PE', 663_432), '「账号 3 · PE」将按定格的流水和比例，以新到账 6,634.32 元重新分配。')
    assert.equal(recalcEffect(2), '将用当前流水和结算日比例覆盖 2 项定格结果，并更新成员应得和结余。')
  })

  test('按定格的钻石重新分配，与服务端一分不差', () => {
    // 稿 B 账号 1 · PE：全部 2,010,400 钻，参与分成 1,932,400 钻；到账 6,634.32 元时可分配 6,376.92 元
    const row = { total_diamonds: 2_010_400, registered_diamonds: 1_932_400 }
    assert.deepEqual(redistributePreview(row, 663_432), { distributable: 637_692, company: 25_740 })
    assert.deepEqual(redistributePreview(row, 0), { distributable: 0, company: 0 })
    assert.deepEqual(redistributePreview({ total_diamonds: 500, registered_diamonds: 0 }, 1_000), { distributable: 0, company: 1_000 })
    // 全部钻石比参与分成的还少（数据缺失）：按全部参与
    assert.deepEqual(redistributePreview({ total_diamonds: 10, registered_diamonds: 1_000 }, 999), { distributable: 999, company: 0 })
    // 大数不丢精度：到账接近 10 亿元、钻石上亿
    assert.deepEqual(redistributePreview({ total_diamonds: 300_000_001, registered_diamonds: 100_000_000 }, MAX_BANK_FEN - 1), {
      distributable: 33_333_333_222,
      company: 66_666_666_777,
    })
  })
})

type Payout = Pick<MemberShare, 'earned_fen' | 'paid_fen' | 'unpaid_fen'>

/** 一个人这一期的应得和服务端分摊好的已付（未付 = 应得 − 已付）。 */
const share = (earned: number, paid: number): Payout => ({ earned_fen: earned, paid_fen: paid, unpaid_fen: earned - paid })

/** 几个人这一期都应得 100，分别已付这么多。 */
const owed = (paid: number[]): Payout[] => paid.map((p) => share(100, p))

const syncState = (s: Partial<PeriodSyncState> = {}): PeriodSyncState => ({
  last_success_at: NOW,
  synced_to: '2026-11-21',
  failing: 0,
  incomplete: 0,
  missing_days: 0,
  disputed_days: 0,
  linked_days: 0,
  ...s,
})

/** 四项都录入、都算完；没给的字段按这个。 */
const fullProgress = (p: Partial<PeriodProgress>): PeriodProgress => ({
  rows: 4,
  entered: 4,
  calculated: 4,
  unverified: 0,
  accounts: 3,
  accounts_entered: 3,
  calculated_at: NOW - 3600,
  ...p,
})

/** 看不到打款情况的一个人（服务端给的已付、未付是 null）。 */
const hiddenShare = (earned = 100): Payout => ({ earned_fen: earned, paid_fen: null, unpaid_fen: null })

describe('打款情况', () => {
  test('按服务端分摊的已付、未付', () => {
    assert.equal(shareStatus(share(100, 100)), 'paid')
    assert.equal(shareStatus(share(100, 40)), 'partial')
    assert.equal(shareStatus(share(100, 0)), 'unpaid')
    assert.equal(shareStatus(share(-1, -1)), 'none') // 应得为负（-1 分）
    assert.equal(shareStatus(share(0, 0)), 'none')
    assert.deepEqual(payoutProgress([share(100, 100), share(200, 50), share(0, 0), share(-1, -1)]), { paid: 1, total: 2, hidden: 0 })
  })

  test('看不到打款情况的（已付、未付为 null）：不出标签、不当成没付，合计里不加', () => {
    assert.equal(payoutVisible(hiddenShare()), false)
    assert.equal(payoutVisible(share(100, 40)), true)
    assert.equal(shareStatus(hiddenShare()), null)
    assert.equal(shareStatus(hiddenShare(-1)), 'none') // 应得不是正数的不用打，看不看得到打款都一样
    assert.deepEqual(payoutProgress([share(100, 100), hiddenShare(), share(0, 0)]), { paid: 1, total: 2, hidden: 1 })
    assert.deepEqual(payoutTotals([share(100, 100), share(200, 50)]), { earned: 300, paid: 150, unpaid: 150 })
    assert.deepEqual(payoutTotals([share(100, 100), hiddenShare(200)]), { earned: 300, paid: null, unpaid: null })
    assert.deepEqual(payoutTotals([]), { earned: 0, paid: 0, unpaid: 0 })
  })
})

describe('页头没算进去的缺口', () => {
  test('计算前的检查会拦、页头「拉取数据」不算的（停用的网易账号下的组件）', () => {
    const d = nov()
    // 旧版材质包今天从作品列表消失（卖过，消失之前的缺口照样拦计算）：页头不再拉它、不算，各行的 coverage 照样算
    assert.equal(uncountedGaps(d), 1)
    // 页头只算还在定时拉取的：账号停用了，页头说拉全了，各行的 coverage 照样有缺口
    assert.equal(uncountedGaps({ ...d, sync: { ...d.sync, incomplete: 0, missing_days: 0 } }), 3)
    // 只看自己的人没有 accounts
    assert.equal(uncountedGaps({ accounts: [], sync: syncState({ incomplete: 2 }) }), 0)
  })
})

describe('进度条', () => {
  const sync = syncState
  const progress = fullProgress
  const base = { period: NOV_PERIOD, today: TODAY, shares: [] as Payout[] }

  test('示例的 2026-11：流水没拉全（按实际拉全的日子，争议另算）、录入进行中（有待核对的）、计算未完、打款未开始', () => {
    const d = nov()
    const steps = periodSteps({ period: d.period, progress: d.progress, sync: d.sync, today: TODAY, shares: d.member_shares })
    assert.deepEqual(
      steps.map((s) => [s.title, s.status, s.detail]),
      [
        ['拉取数据', 'current', '没拉全 · 2 个组件缺 4 天 · 争议 5 天 · 1 个在失败'],
        ['到账', 'upcoming', '进行中 · 3 个账号已填入 1 个 · 待核对 1 项'],
        ['计算分成', 'upcoming', '已算 3 / 5 项，其余待录入'],
        ['打款', 'upcoming', '未开始'],
      ],
    )
  })

  const syncStep = (s: Partial<PeriodSyncState>) => periodSteps({ ...base, progress: progress({}), sync: sync(s) })[0]

  test('拉全了才算完成；「拉到过今天」不代表拉全了', () => {
    const at = syncStep
    assert.deepEqual([at({})?.status, at({})?.detail], ['done', '已拉全 · 12-07 13:10'])
    assert.equal(at({ synced_to: '2026-11-20' })?.detail, '还没拉全 · 已拉全到 11-20')
    assert.equal(at({ synced_to: '', incomplete: 2, missing_days: 5, failing: 1 })?.detail, '没拉全 · 2 个组件缺 5 天 · 1 个在失败')
    assert.equal(at({ last_success_at: 0, synced_to: '' })?.detail, '没有要拉的流水')
    // 只剩没裁决的争议：照样没做完
    assert.deepEqual([at({ disputed_days: 2 })?.status, at({ disputed_days: 2 })?.detail], ['current', '流水争议 2 天待裁决'])
  })

  test('都录入了、还有没算的：当前步骤是计算分成', () => {
    const steps = periodSteps({ ...base, progress: progress({ calculated: 3 }), sync: sync() })
    assert.deepEqual(
      steps.map((s) => s.status),
      ['done', 'done', 'current', 'upcoming'],
    )
    assert.equal(steps[2]?.detail, '已算 3 项，1 项待计算')
    assert.equal(steps[3]?.detail, '未开始')
  })

  const payoutStep = (shares: Payout[], own = false) => periodSteps({ ...base, progress: progress({}), sync: sync(), shares, own })[3]

  test('算完以后按服务端分摊的已付、未付判断最后一步', () => {
    const at = payoutStep
    assert.deepEqual(at(owed([100, 0, 0, 0])), { id: 'payout', title: '打款', status: 'current', detail: '已付清 1 / 4 位' })
    assert.equal(at(owed([0, 0, 0, 0]))?.detail, '待打款 · 4 位成员')
    assert.equal(at(owed([100, 100]))?.status, 'done')
    assert.equal(at([])?.detail, '本期没有应得')
    assert.equal(at(owed([40]), true)?.detail, '本期的应得还没付清')
    assert.equal(at(owed([100]), true)?.detail, '已完成 · 本期的应得已付清')
  })

  test('看不到打款情况的成员：最后一步说不出付清了没有，不算做完', () => {
    const at = payoutStep
    assert.deepEqual(at([hiddenShare(), hiddenShare()]), { id: 'payout', title: '打款', status: 'current', detail: '看不到打款情况' })
    assert.equal(at([hiddenShare()], true)?.detail, '看不到打款情况')
    assert.deepEqual(
      [at([share(100, 100), hiddenShare(), hiddenShare()])?.status, at([share(100, 100), hiddenShare(), hiddenShare()])?.detail],
      ['current', '已付清 1 / 1 位，另有 2 位看不到'],
    )
    // 看不到的人应得不是正数：不用打，照样算做完
    assert.equal(at([share(100, 100), hiddenShare(0)])?.status, 'done')
  })

  test('还没结束、还没开始', () => {
    const period = { start_day: '2026-11-22', end_day: '2026-12-22' }
    const open = periodSteps({ ...base, period, progress: progress({ rows: 0, entered: 0, calculated: 0 }), sync: sync({ synced_to: '2026-12-07' }) })
    assert.deepEqual(
      open.map((s) => [s.status, s.detail]),
      [
        ['current', '进行中 · 已拉全到 12-07'],
        ['upcoming', '结束后按结算单填入'],
        ['upcoming', '到账后计算'],
        ['upcoming', '未开始'],
      ],
    )
    const future = periodSteps({ ...base, period: { start_day: '2026-12-23', end_day: '2027-01-22' }, progress: progress({ rows: 0 }), sync: sync() })
    assert.ok(future.every((s) => s.status === 'upcoming'))
    assert.equal(future[0]?.detail, '12-23 开始')
  })
})

describe('说明文字', () => {
  test('页头的时间范围', () => {
    assert.equal(periodSpanText(nov().period), '10-23 00:00 至 11-21 23:59（北京时间）')
  })

  test('成员分成里「未并入」那一行（稿 B）', () => {
    assert.equal(pendingSharesNote(nov()), '账号 3 待录入：星辉矿业、方块家具；账号 2 PC 待核对')
    assert.equal(pendingSharesNote(sample(2)), null)
    // 只有 .own：没有账号明细
    assert.equal(pendingSharesNote({ ...nov(), accounts: [] }), '2 项未计算')
  })

  test('还没结束的结算期只写结束日', () => {
    assert.equal(sharesNote(sample(4), TODAY), '本期 12-22 结束')
    assert.equal(sharesNote(nov(), TODAY), '未并入：账号 3 待录入：星辉矿业、方块家具；账号 2 PC 待核对')
    assert.equal(sharesNote(sample(2), TODAY), null)
  })

  test('本期记录（稿 B）：同一个人连着录的同一账号合成一行；拉取按「组件 × 平台」计数', () => {
    const d = nov()
    const events: PeriodEvent[] = [
      synced(-9, null, { total: 8, components: 7, failed: 1, errors: ['连接网易开发者平台失败：请求超时'] }),
      { id: 8, kind: 'calculated', at: NOW - 57_840, actor: '成员乙（财务）', actor_deleted: false, rows: 3, distributable_fen: 1_272_612, company_fen: 55_605 },
      { id: 7, kind: 'bank_set', at: NOW - 57_960, actor: '成员乙（财务）', actor_deleted: false, account_id: 2, account_label: '账号 2', platform: 'pe', amount_fen: 528_561 },
      { id: 6, kind: 'bank_set', at: NOW - 58_320, actor: '成员乙（财务）', actor_deleted: false, account_id: 1, account_label: '账号 1', platform: 'pc', amount_fen: 136_224 },
      { id: 5, kind: 'bank_set', at: NOW - 58_320, actor: '成员乙（财务）', actor_deleted: false, account_id: 1, account_label: '账号 1', platform: 'pe', amount_fen: 663_432 },
      { id: 4, kind: 'bank_set', at: NOW - 60_000, actor: '管理员', actor_deleted: false, account_id: 1, account_label: '账号 1', platform: 'pe', amount_fen: null },
      { id: 3, kind: 'notes_updated', at: NOW - 70_000, actor: '管理员', actor_deleted: false },
      { ...synced(2, '管理员', { total: 8, components: 8 }), at: NOW - 80_000 },
      { id: 1, kind: 'created', at: NOW - 90_000, actor: '管理员', actor_deleted: false },
    ]
    const lines = describeEvents(events, multiPlatformAccounts(d.accounts))
    assert.deepEqual(
      lines.map((l) => `${l.actor}：${l.text}`),
      [
        '系统：自动拉取完成：成功 7 个、失败 1 个（组件 × 平台）',
        // 金额里的「¥」后面是不换行的空格
        '成员乙（财务）：计算分成（3 项），分给成员 ¥ 12,726.12、进公账 ¥ 556.05',
        '成员乙（财务）：录入账号 2 PE 到账 ¥ 5,285.61',
        '成员乙（财务）：录入账号 1 到账（PE、PC）',
        '管理员：清除账号 1 PE 的到账金额',
        '管理员：修改备注',
        '管理员：重新拉取这一期完成：8 个（组件 × 平台）',
        '管理员：新建结算期',
      ],
    )
    // 失败的原因另起一行；别的记录没有补充说明
    assert.deepEqual(lines[0]?.notes, ['原因：连接网易开发者平台失败：请求超时'])
    assert.deepEqual([lines[0]?.tone, lines[6]?.tone, lines[2]?.tone], ['warn', 'neutral', 'neutral'])
    assert.ok(lines.slice(1).every((l) => l.notes.length === 0))
  })

  test('操作人的账号已删除：写「已删除的账号」带上当时的用户名；定时拉取（actor 为 null、标志为假）是系统', () => {
    const lines = describeEvents(
      [
        { id: 2, kind: 'notes_updated', at: NOW, actor: 'ren', actor_deleted: true },
        { ...synced(-1, null), at: NOW - 60 },
      ],
      new Set(),
    )
    assert.deepEqual(
      lines.map((l) => l.actor),
      ['已删除的账号（ren）', '系统'],
    )
  })

  test('有两个平台的账号单独录一笔时带上平台', () => {
    const lines = describeEvents(
      [{ id: 1, kind: 'bank_set', at: NOW, actor: '管理员', actor_deleted: false, account_id: 1, account_label: '账号 1', platform: 'pc', amount_fen: 100 }],
      new Set([1]),
    )
    assert.equal(lines[0]?.text, '录入账号 1 PC 到账 ¥ 1.00')
  })
})

/** 本期记录里的一次拉取：没给的字段是「什么都没有」，没拉的个数照服务端按 total − 成功 − 失败算。 */
function synced(
  id: number,
  actor: string | null,
  over: Partial<Omit<PeriodSyncedEvent, 'kind'>> = {},
): PeriodSyncedEvent & { id: number; at: number; actor: string | null; actor_deleted: boolean } {
  const event = { components: 0, failed: 0, total: 0, unavailable: [], errors: [], aborted: false, error: '', ...over }
  return { id, at: NOW, actor, actor_deleted: false, kind: 'synced', skipped: Math.max(0, event.total - event.components - event.failed), ...event }
}

describe('本期记录里的拉取', () => {
  const reason = '网易账号未登录'

  test('账号不可用没拉的：写出是哪个账号、为什么、没拉几个（这不是出错）', () => {
    const unavailable = [{ account_id: 3, account_label: '账号 3', reason, skipped: 3 }]
    assert.deepEqual(describeSynced(synced(1, '管理员', { total: 9, components: 6, unavailable, errors: [reason] })), {
      text: '重新拉取这一期完成：成功 6 个、3 个没拉（组件 × 平台）',
      notes: [`账号 3 不可用，3 个没拉：${reason}`],
      tone: 'warn',
    })
    // 一个也没拉成；账号已删除时没有名字，退回编号
    assert.deepEqual(
      describeSynced(synced(1, '管理员', { total: 3, unavailable: [{ account_id: 9, account_label: '', reason, skipped: 3 }], errors: [reason] })),
      { text: '重新拉取这一期：3 个都没拉（组件 × 平台）', notes: [`账号 #9 不可用，3 个没拉：${reason}`], tone: 'bad' },
    )
  })

  test('出错、被中止、没有要拉的各有说法', () => {
    assert.deepEqual(describeSynced(synced(1, '管理员', { total: 9, error: '服务器内部错误', errors: ['服务器内部错误'] })), {
      text: '重新拉取这一期出错：服务器内部错误',
      notes: [],
      tone: 'bad',
    })
    assert.deepEqual(describeSynced(synced(1, '管理员', { total: 9, components: 2, error: '服务器内部错误' })).notes, [
      '出错之前成功的 2 个（组件 × 平台）照样算数',
    ])
    assert.deepEqual(describeSynced(synced(1, '管理员', { total: 9, components: 4, aborted: true })), {
      text: '重新拉取这一期被中止（服务重启或退出），已拉的算数：成功 4 个、5 个没拉（组件 × 平台）',
      notes: [],
      tone: 'warn',
    })
    assert.deepEqual(describeSynced(synced(1, '管理员')), { text: '重新拉取这一期：没有要拉的', notes: [], tone: 'neutral' })
    assert.equal(describeSynced(synced(-1, null)).text, '自动拉取：没有要拉的')
  })

  test('失败、没拉的原因去掉重复的；旧的记录没有 total 时照样按个数说', () => {
    const line = describeSynced(
      synced(-1, null, { total: 8, components: 5, failed: 3, errors: ['连接网易开发者平台失败：请求超时', '连接网易开发者平台失败：请求超时', ''] }),
    )
    assert.deepEqual(line, { text: '自动拉取完成：成功 5 个、失败 3 个（组件 × 平台）', notes: ['原因：连接网易开发者平台失败：请求超时'], tone: 'warn' })
    assert.deepEqual(describeSynced(synced(1, '管理员', { components: 8 })), {
      text: '重新拉取这一期完成：8 个（组件 × 平台）',
      notes: [],
      tone: 'neutral',
    })
  })
})

describe('组件明细的「分得金额」', () => {
  const d = nov()
  const record = (componentId: number, platform: 'pe' | 'pc' = 'pe'): RecordRow => {
    const r = d.records.find((x) => x.component_id === componentId && x.platform === platform)
    assert.ok(r)
    return r
  }

  test('能看全部：已算的金额、没设比例的进公账、待到账', () => {
    assert.deepEqual(earnedView(record(1), { accounts: d.accounts }), { kind: 'amount', fen: 637_692 })
    // 没设比例的（结算期详情已经不列，旧数据可能还有）
    assert.deepEqual(earnedView({ ...record(4), shares: [] }, { accounts: d.accounts }), { kind: 'muted', text: '进公账' })
    assert.deepEqual(earnedView(record(4), { accounts: d.accounts }), { kind: 'muted', text: '待到账' }) // 账号 3 还没录
    const entered = d.accounts.map((a) => (a.account_id === 3 ? { ...a, bank_amount_fen: 1 } : a))
    assert.deepEqual(earnedView(record(4), { accounts: entered }), { kind: 'muted', text: '待计算' })
  })

  test('只看自己：已算的是自己分到的部分', () => {
    const own = d.member_shares.find((s) => s.member_id === 1) ?? null
    assert.deepEqual(earnedView(record(1), { accounts: [], own }), { kind: 'amount', fen: 255_077 })
    assert.deepEqual(earnedView(record(2), { accounts: [], own }), { kind: 'muted', text: '不参与' })
    assert.deepEqual(earnedView(record(4), { accounts: [], own }), { kind: 'muted', text: '未计算' })
  })
})

describe('新建结算期', () => {
  test('预览按结算日规则算出起止日期', () => {
    assert.deepEqual(periodPreview({ year: 2027, month: 1 }), {
      label: '2027-01',
      start: '2026-12-23',
      end: '2027-01-22',
      settlement_day: 22,
    })
    assert.deepEqual(periodPreview({ year: 2026, month: 3 }), {
      label: '2026-03',
      start: '2026-02-20',
      end: '2026-03-22',
      settlement_day: 22,
    })
  })

  test('默认选今天所在的结算期，已经有了就往后找', () => {
    const existing = [
      { year: 2026, month: 11 },
      { year: 2026, month: 12 },
    ]
    assert.deepEqual(suggestNewPeriod(existing, TODAY), { year: 2027, month: 1 })
    assert.deepEqual(suggestNewPeriod([], TODAY), { year: 2026, month: 12 })
    assert.deepEqual(suggestNewPeriod([], '2026-12-23'), { year: 2027, month: 1 })
  })

  test('年份选项从明年到最早的结算期', () => {
    assert.deepEqual(yearOptions([{ year: 2026, month: 9 }], TODAY), [2027, 2026, 2025, 2024])
    assert.deepEqual(yearOptions([{ year: 2021, month: 9 }], TODAY), [2027, 2026, 2025, 2024, 2023, 2022, 2021])
  })
})

const result = (over: Partial<SyncJobResult> = {}): SyncJobResult => ({
  total: 0,
  succeeded: 0,
  failed: 0,
  skipped: 0,
  unavailable: [],
  errors: [],
  aborted: false,
  error: '',
  error_code: '',
  run_ids: [],
  listings: null,
  ...over,
})

describe('重新拉取这一期的结果', () => {
  test('都成功：写共几个、成功几个', () => {
    assert.deepEqual(periodSyncOutcome(result({ total: 10, succeeded: 10 })), {
      tone: 'ok',
      description: '共 10 个组件 × 平台：成功 10，失败 0',
    })
  })

  test('账号不可用没拉的：写出是哪个账号、为什么，不算失败；一个都没拉到是「没有成功」', () => {
    const reason = '网易账号未登录'
    const unavailable = [{ account_id: 2, account_label: '账号 B', reason, skipped: 3 }]
    assert.deepEqual(periodSyncOutcome(result({ total: 10, succeeded: 7, skipped: 3, unavailable, errors: [reason] })), {
      tone: 'warn',
      description: `共 10 个组件 × 平台：成功 7，失败 0，未拉 3 · 网易账号不可用：账号 B（${reason}；3 个）`,
    })
    const all = periodSyncOutcome(
      result({ total: 3, skipped: 3, unavailable: [{ account_id: 9, account_label: '', reason, skipped: 3 }], errors: [reason] }),
    )
    assert.equal(all.tone, 'bad')
    assert.match(all.description, /账号 #9（/)
  })

  test('失败的写出原因；整个任务没做下去、被中止、没有要拉的各有说法', () => {
    assert.deepEqual(periodSyncOutcome(result({ total: 4, succeeded: 3, failed: 1, errors: ['连接网易开发者平台失败：请求超时'] })), {
      tone: 'warn',
      description: '共 4 个组件 × 平台：成功 3，失败 1 · 失败原因：连接网易开发者平台失败：请求超时',
    })
    assert.deepEqual(periodSyncOutcome(result({ total: 4, error: '服务器内部错误' })), { tone: 'bad', description: '拉取失败：服务器内部错误' })
    assert.equal(periodSyncOutcome(result({ total: 4, succeeded: 1, skipped: 3, aborted: true })).tone, 'warn')
    assert.equal(periodSyncOutcome(result()).tone, 'neutral')
  })
})
