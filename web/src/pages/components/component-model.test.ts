import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { Component, ComponentPlatform } from '@/types/components'
import type { SyncState } from '@/types/flow'
import type { SyncJobResult } from '@/types/sync'

import { PERIOD_DETAILS } from '../../fixtures/periods.ts'
import {
  accountsOf,
  backgroundOutcome,
  backgroundStartedOutcome,
  componentEarned,
  componentJobOutcome,
  componentName,
  defaultFlowRange,
  flowRangeOptions,
  headerStatuses,
  isFailing,
  lastSyncText,
  hiddenUnlisted,
  listCount,
  listHints,
  listingTags,
  matchesFilter,
  needsShares,
  nextSyncText,
  parseInterval,
  pullablePlatforms,
  readListFilter,
  resolveFlowRange,
  skipText,
  sortForList,
  syncCoverageText,
  syncErrorOutcome,
  syncResultOutcome,
  writeListFilter,
  type ListFilter,
} from './component-model.ts'

/** 版式稿里的「现在」：2026-12-07 13:10 北京时间。 */
const NOW = 1_796_620_200
const TODAY = '2026-12-07'

/** 一个后台任务的结果摘要（GET /api/sync/jobs/{id} 的 result）。 */
const jobResult = (over: Partial<SyncJobResult> = {}): SyncJobResult => ({
  total: 2,
  succeeded: 2,
  failed: 0,
  skipped: 0,
  unavailable: [],
  errors: [],
  aborted: false,
  error: '',
  error_code: '',
  run_ids: [7],
  listings: null,
  ...over,
})

const sync = (over: Partial<SyncState> = {}): SyncState => ({
  component_id: 1,
  platform: 'pe',
  last_attempt_at: NOW,
  last_success_at: NOW,
  last_error: '',
  last_error_code: '',
  failures: 0,
  next_due_at: NOW + 30 * 60,
  synced_from: '2026-08-23',
  synced_to: TODAY,
  covered_through: TODAY,
  recent_missing_days: 0,
  recent_disputed_days: 0,
  ...over,
})

const platform = (over: Partial<ComponentPlatform> = {}): ComponentPlatform => ({
  deleted_on_netease: null,
  platform: 'pe',
  listing_id: 11,
  item_id: '4620358102664791375',
  status: 'online',
  price_type: 'diamond',
  price: 340,
  online_time: '2025-08-30 10:00:00',
  listed_from: '',
  skip_sync: false,
  missing_since: null,
  never_listed: false,
  free: false,
  sync: sync(),
  ...over,
})

const shares = {
  id: 1,
  component_id: 1,
  effective_from: '2026-03-01',
  note: '',
  created_at: 0,
  created_by: 1,
  created_by_name: '管理员',
  created_by_deleted: false,
  entries: [{ member_id: 1, member_name: '成员甲', ratio_bps: 10_000 }],
}

const component = (over: Partial<Component> = {}): Component => ({
  id: 1,
  account_id: 1,
  account_label: '账号 1',
  item_id: '4620358102664791375',
  name: '齿轮工坊',
  owner_member_id: 1,
  owner_member_name: '成员甲',
  sync_interval_minutes: null,
  notes: '',
  platforms: [platform(), platform({ platform: 'pc', item_id: '4620471935520649902' })],
  current_shares: shares,
  never_listed: false,
  free: false,
  needs_shares: false,
  ...over,
})

const NO_FILTER: ListFilter = { q: '', account: null, unshared: false, unlisted: false }

describe('地址栏里的筛选', () => {
  test('读出来、写回去，别的参数原样保留', () => {
    const params = new URLSearchParams('q=齿轮&account=2&filter=unshared&tab=shares&range=90d')
    assert.deepEqual(readListFilter(params), { q: '齿轮', account: 2, unshared: true, unlisted: false })
    assert.equal(readListFilter(new URLSearchParams('unlisted=1')).unlisted, true)
    const cleared = writeListFilter(params, NO_FILTER)
    assert.equal(cleared.toString(), 'tab=shares&range=90d')
    assert.equal(writeListFilter(new URLSearchParams(), { q: '  ', account: 3, unshared: false, unlisted: false }).toString(), 'account=3')
    assert.equal(writeListFilter(new URLSearchParams(), { ...NO_FILTER, unlisted: true }).toString(), 'unlisted=1')
  })

  test('不认识的值当没有', () => {
    assert.deepEqual(readListFilter(new URLSearchParams('account=abc&filter=all')), NO_FILTER)
    assert.deepEqual(readListFilter(new URLSearchParams('account=-1')), NO_FILTER)
  })
})

describe('列表的筛选', () => {
  const gears = component()

  test('按名称、任何一个平台的作品 ID 搜，全角数字和空格也行', () => {
    assert.ok(matchesFilter(gears, { ...NO_FILTER, q: '齿轮' }))
    assert.ok(matchesFilter(gears, { ...NO_FILTER, q: '1375' }))
    assert.ok(matchesFilter(gears, { ...NO_FILTER, q: '4620471935520649902' }), '电脑版的 ID 也算')
    assert.ok(matchesFilter(gears, { ...NO_FILTER, q: '９９０２' }))
    assert.ok(matchesFilter(gears, { ...NO_FILTER, q: '4620 3581' }))
    assert.ok(!matchesFilter(gears, { ...NO_FILTER, q: '背包' }))
  })

  test('按账号、只看没设分成的', () => {
    assert.ok(!matchesFilter(gears, { ...NO_FILTER, account: 2 }))
    assert.ok(matchesFilter(gears, { ...NO_FILTER, account: 1 }))
    assert.ok(!matchesFilter(gears, { ...NO_FILTER, unshared: true }))
    assert.ok(matchesFilter(component({ current_shares: null, needs_shares: true }), { ...NO_FILTER, unshared: true }))
  })

  test('要不要设分成用接口给的 needs_shares（今天没有比例、却有过流水），不按平台自己算', () => {
    const free = component({
      current_shares: null,
      free: true,
      platforms: [platform({ skip_sync: true, price_type: 'free', price: 0, sync: null, free: true })],
    })
    assert.equal(needsShares(free), false)
    assert.equal(needsShares(component({ current_shares: null, needs_shares: true })), true)
    // 设了跳过拉取、库里有流水、没设比例的：接口说要设，就要设
    const skipped = component({ current_shares: null, needs_shares: true, platforms: [platform({ skip_sync: true, sync: null })] })
    assert.equal(needsShares(skipped), true)
  })

  test('顺序：净钻石从多到少，全部跳过拉取的放最后，没有数字时按 id', () => {
    const a = component({ id: 1 })
    const b = component({ id: 2 })
    const c = component({ id: 3 })
    const free = component({ id: 4, platforms: [platform({ skip_sync: true, sync: null })] })
    const net = new Map([
      [1, 100],
      [2, 300],
      [3, 100],
    ])
    assert.deepEqual(sortForList([free, a, b, c], net).map((x) => x.id), [2, 1, 3, 4])
    assert.deepEqual(sortForList([c, a, b], null).map((x) => x.id), [3, 1, 2])
  })

  test('列表里出现过的账号', () => {
    assert.deepEqual(
      accountsOf([component({ account_id: 2, account_label: '账号 2' }), component(), component()]),
      [
        { id: 1, label: '账号 1' },
        { id: 2, label: '账号 2' },
      ],
    )
  })
})

describe('每行的提示', () => {
  test('拉取失败、未设分成、网易上找不到', () => {
    const failing = component({ platforms: [platform({ sync: sync({ failures: 2, last_error: '超时' }) })] })
    assert.deepEqual(listHints(failing), [{ tone: 'bad', label: '拉取失败' }])
    assert.equal(isFailing(failing), true)
    assert.deepEqual(listHints(component({ current_shares: null, needs_shares: true })), [{ tone: 'warn', label: '未设分成' }])
    const gone = component({ platforms: [platform({ missing_since: NOW - 600 })] })
    assert.deepEqual(listHints(gone), [{ tone: 'neutral', label: '网易上找不到' }])
    const halfGone = component({ platforms: [platform(), platform({ platform: 'pc', missing_since: NOW - 600 })] })
    assert.deepEqual(listHints(halfGone), [{ tone: 'neutral', label: 'PC 网易上找不到' }])
    // 平台在网易上删掉了的：写「已在网易删除」，不写网易上找不到
    const deleted = component({ platforms: [platform({ missing_since: NOW - 600, deleted_on_netease: 20 })] })
    assert.deepEqual(listHints(deleted), [{ tone: 'neutral', label: '已在网易删除' }])
    assert.deepEqual(listHints(component()), [])
  })

  test('跳过拉取的平台失败过也不算拉取失败', () => {
    const skipped = component({ platforms: [platform({ skip_sync: true, sync: sync({ failures: 3 }) })] })
    assert.equal(isFailing(skipped), false)
  })

  test('全部跳过拉取时代替数字的说明', () => {
    assert.equal(skipText(component({ platforms: [platform({ skip_sync: true, price_type: 'free' })] })), '免费，不拉流水')
    assert.equal(skipText(component({ platforms: [platform({ skip_sync: true })] })), '不拉流水')
    assert.equal(skipText(component({ platforms: [platform({ skip_sync: true }), platform({ platform: 'pc' })] })), null)
  })

  test('没名字时退回作品 ID', () => {
    assert.equal(componentName({ name: '', item_id: '4620827364519203847' }), '4620827364519203847')
    assert.equal(componentName({ name: '齿轮工坊', item_id: '1' }), '齿轮工坊')
  })
})

describe('上架状态', () => {
  test('两个平台一样时只写一次', () => {
    assert.deepEqual(headerStatuses(component()), [{ tone: 'ok', label: '已上架' }])
  })

  test('不一样时分平台写；网易上找不到优先', () => {
    const mixed = component({ platforms: [platform(), platform({ platform: 'pc', status: 'reviewing' })] })
    assert.deepEqual(headerStatuses(mixed), [
      { tone: 'ok', label: 'PE 已上架' },
      { tone: 'warn', label: 'PC 审核中' },
    ])
    const gone = component({ platforms: [platform({ missing_since: NOW })] })
    assert.deepEqual(headerStatuses(gone), [{ tone: 'warn', label: '网易上找不到' }])
    const deleted = component({ never_listed: true, platforms: [platform({ status: 'init', missing_since: NOW, deleted_on_netease: 20 })] })
    assert.deepEqual(headerStatuses(deleted), [{ tone: 'neutral', label: '作品已在网易删除' }])
    assert.deepEqual(headerStatuses(component({ platforms: [platform({ status: 'init' })] })), [
      { tone: 'neutral', label: '未提审' },
    ])
    assert.deepEqual(headerStatuses(component({ platforms: [platform({ status: 'weird' })] })), [
      { tone: 'neutral', label: 'weird' },
    ])
  })
})

describe('拉取状态的文字', () => {
  test('上次拉取', () => {
    assert.deepEqual(lastSyncText(sync()), { tone: 'ok', text: '12-07 13:10 · 成功', error: '' })
    assert.deepEqual(lastSyncText(sync({ failures: 2, last_error: '超时' })), {
      tone: 'bad',
      text: '12-07 13:10 · 失败（连续 2 次）',
      error: '超时',
    })
    assert.equal(lastSyncText(sync({ failures: 1, last_error: '超时' })).text, '12-07 13:10 · 失败')
    assert.equal(lastSyncText(null).text, '还没拉取过')
    assert.equal(lastSyncText(sync({ last_attempt_at: 0 })).text, '还没拉取过')
  })

  test('下次拉取', () => {
    const on = { enabled: true }
    assert.equal(nextSyncText(platform(), on, NOW), '12-07 13:40')
    assert.match(nextSyncText(platform({ sync: sync({ failures: 2 }) }), on, NOW), /失败后重试/)
    assert.match(nextSyncText(platform({ skip_sync: true }), on, NOW), /跳过拉取/)
    assert.match(nextSyncText(platform({ missing_since: NOW }), on, NOW), /看不到它，不再拉取/)
    assert.match(nextSyncText(platform(), { enabled: false }, NOW), /定时拉取已停用/)
    assert.match(nextSyncText(platform({ sync: sync({ next_due_at: NOW - 60 }) }), on, NOW), /排队等待/)
  })

  test('「立即拉取」拉的平台：没跳过、网易上还看得到', () => {
    const c = component({
      platforms: [platform({ skip_sync: true }), platform({ platform: 'pc', missing_since: NOW })],
    })
    assert.equal(pullablePlatforms(c).length, 0)
    assert.equal(pullablePlatforms(component()).length, 2)
  })
})

describe('拉取间隔的输入', () => {
  test('整数分钟，5 到 1440', () => {
    assert.deepEqual(parseInterval('60'), { ok: true, minutes: 60 })
    assert.deepEqual(parseInterval(' ６０ '), { ok: true, minutes: 60 })
    assert.deepEqual(parseInterval('90 分钟'), { ok: true, minutes: 90 })
    assert.deepEqual(parseInterval('5'), { ok: true, minutes: 5 })
    assert.deepEqual(parseInterval('1440'), { ok: true, minutes: 1440 })
    for (const bad of ['', '4', '1441', '1.5', 'abc', '-30', '999999999999']) {
      assert.equal(parseInterval(bad).ok, false, bad)
    }
  })
})

describe('流水的时间范围', () => {
  test('默认是最近一个已经结束的结算期（与总览一致）', () => {
    const range = defaultFlowRange(TODAY)
    assert.equal(range.value, '2026-11')
    assert.equal(range.from, '2026-10-23')
    assert.equal(range.to, '2026-11-21')
    assert.equal(range.open, false)
    assert.equal(range.span, '10-23 至 11-21')
  })

  test('选项：进行中的这一期、之前 6 期、近 90 天', () => {
    const options = flowRangeOptions(TODAY)
    assert.deepEqual(
      options.map((o) => o.value),
      ['2026-12', '2026-11', '2026-10', '2026-09', '2026-08', '2026-07', '2026-06', '90d'],
    )
    const open = options[0]
    assert.equal(open?.open, true)
    assert.equal(open?.to, TODAY)
    assert.equal(open?.label, '2026-12 结算期（进行中）')
    assert.equal(options.at(-1)?.from, '2026-09-09')
  })

  test('地址栏里不认识的值退回默认', () => {
    assert.equal(resolveFlowRange('2026-10', TODAY).from, '2026-09-22')
    assert.equal(resolveFlowRange('2019-01', TODAY).value, '2026-11')
    assert.equal(resolveFlowRange(null, TODAY).value, '2026-11')
  })
})

describe('本期分得（稿 C「本期分得 ¥ 7,739.16 · 账号 1 到账已录入」）', () => {
  const nov = PERIOD_DETAILS.find((d) => d.period.year === 2026 && d.period.month === 11)
  const dec = PERIOD_DETAILS.find((d) => d.period.year === 2026 && d.period.month === 12)

  test('两个平台都算好了', () => {
    assert.ok(nov)
    assert.deepEqual(componentEarned(nov, 1, TODAY), { fen: 773_916, note: '账号 1 已录入' })
  })

  test('所在账号还没录入到账', () => {
    assert.ok(nov)
    assert.deepEqual(componentEarned(nov, 4, TODAY), { fen: null, note: '账号 3 待录入' })
  })

  test('没设分成比例的', () => {
    assert.ok(nov)
    // 结算期详情不列没设分成的组件：靠调用方说它在结算日有没有生效的比例
    assert.deepEqual(componentEarned(nov, 7, TODAY, false), { fen: null, note: '未设分成 · 进公账' })
    assert.deepEqual(componentEarned(nov, 9, TODAY, false), { fen: null, note: '未设分成 · 进公账' })
    assert.deepEqual(componentEarned(nov, 9, TODAY), { fen: null, note: '无流水' })
  })

  test('还没结束的结算期', () => {
    assert.ok(dec)
    assert.deepEqual(componentEarned(dec, 1, TODAY), { fen: null, note: '进行中 · 12-22 结束' })
  })

  test('这一期没有它的流水', () => {
    assert.ok(nov)
    assert.deepEqual(componentEarned(nov, 6, TODAY), { fen: null, note: '无流水' })
  })
})

describe('下次拉取要看所在的网易账号', () => {
  const on = { enabled: true }
  test('账号停用、没登录、登录失效、检查出错时定时拉取不碰它', () => {
    assert.match(nextSyncText(platform(), on, NOW, { is_active: false, session_state: 'ok' }), /账号已停用/)
    assert.match(nextSyncText(platform(), on, NOW, { is_active: true, session_state: 'none' }), /还没登录/)
    assert.match(nextSyncText(platform(), on, NOW, { is_active: true, session_state: 'expired' }), /登录已失效/)
    assert.match(nextSyncText(platform(), on, NOW, { is_active: true, session_state: 'error' }), /检查出错/)
  })

  test('账号正常、或者拿不到账号（没有 settings.netease）时照常说时间', () => {
    assert.equal(nextSyncText(platform(), on, NOW, { is_active: true, session_state: 'ok' }), '12-07 13:40')
    assert.equal(nextSyncText(platform(), on, NOW, undefined), '12-07 13:40')
  })

  test('跳过拉取、网易上找不到的优先于账号的状态', () => {
    const off = { is_active: false, session_state: 'none' } as const
    assert.match(nextSyncText(platform({ skip_sync: true }), on, NOW, off), /跳过拉取/)
    assert.match(nextSyncText(platform({ missing_since: NOW }), on, NOW, off), /看不到它/)
  })
})

/** 拉完了（200）的回答：默认两个平台都成功。 */
const done = (over: Partial<{ total: number; succeeded: number; failed: number; errors: string[] }> = {}) => ({
  done: true as const,
  total: 2,
  succeeded: 2,
  failed: 0,
  errors: [],
  ...over,
})

describe('立即拉取的回答', () => {

  test('拉完了：成功、部分失败、全部失败、没有要拉的', () => {
    assert.equal(syncResultOutcome('齿轮工坊', done()).kind, 'ok')
    assert.match(syncResultOutcome('齿轮工坊', done()).description, /2 个平台都已更新/)
    assert.match(syncResultOutcome('齿轮工坊', done({ total: 1, succeeded: 1 })).description, /^最近的流水都已更新/)
    const partial = syncResultOutcome('齿轮工坊', done({ succeeded: 1, failed: 1, errors: ['连接网易开发者平台失败：请求超时'] }))
    assert.equal(partial.kind, 'partial')
    assert.equal(partial.title, '齿轮工坊：1 个平台拉取成功，1 个失败')
    assert.match(partial.description, /^连接网易开发者平台失败：请求超时。/)
    const failed = syncResultOutcome('齿轮工坊', done({ succeeded: 0, failed: 2, errors: [] }))
    assert.equal(failed.kind, 'failed')
    assert.match(failed.description, /没有给出原因/)
    assert.equal(syncResultOutcome('齿轮工坊', done({ total: 0, succeeded: 0 })).kind, 'nothing')
  })

  test('转到后台（202）：不当成功，只说转到后台了', () => {
    const outcome = backgroundStartedOutcome('齿轮工坊')
    assert.equal(outcome.kind, 'background')
    assert.match(outcome.title, /已转到后台/)
  })

  test('后台拉完以后按任务编号查到的结果摘要说：拉完了、账号不可用没拉、被中止、没做下去', () => {
    const result = jobResult
    assert.equal(componentJobOutcome('齿轮工坊', result()).kind, 'ok')
    assert.equal(componentJobOutcome('齿轮工坊', result({ succeeded: 1, failed: 1, errors: ['超时'] })).kind, 'partial')
    const unavailable = componentJobOutcome(
      '齿轮工坊',
      result({
        succeeded: 0,
        skipped: 2,
        unavailable: [{ account_id: 2, account_label: '账号 2', reason: '网易账号未登录', skipped: 2 }],
        errors: ['网易账号未登录'],
      }),
    )
    assert.deepEqual(unavailable, { kind: 'unavailable', title: '没能拉取齿轮工坊', description: '网易账号未登录' })
    assert.match(componentJobOutcome('齿轮工坊', result({ aborted: true, succeeded: 0 })).title, /被中止了/)
    assert.deepEqual(componentJobOutcome('齿轮工坊', result({ error: '服务器内部错误' })), {
      kind: 'error',
      title: '齿轮工坊的后台拉取没能做下去',
      description: '服务器内部错误',
    })
  })

  test('出错：账号不可用的原因原样给出；已经在拉的要等；其余给出服务端的说明', () => {
    const unavailable = syncErrorOutcome('齿轮工坊', { status: 409, code: 'netease_unavailable', message: '网易账号未登录' })
    assert.deepEqual(unavailable, { kind: 'unavailable', title: '没能拉取齿轮工坊', description: '网易账号未登录' })
    const running = syncErrorOutcome('齿轮工坊', { status: 409, code: 'sync_running', message: '同一范围的拉取正在进行（12-08 10:00 开始），等它结束后再试' })
    assert.equal(running.kind, 'running')
    assert.match(running.description, /^同一范围的拉取正在进行（12-08 10:00 开始）/)
    const shutting = syncErrorOutcome('齿轮工坊', { status: 503, code: 'shutting_down', message: '服务正在退出，请稍后再试' })
    assert.deepEqual(shutting, { kind: 'error', title: '没能拉取齿轮工坊', description: '服务正在退出，请稍后再试' })
  })

  test('后台拉完以后按拉取状态说结果：只看任务开始之后的', () => {
    const started = NOW - 60
    const ok = [platform({ sync: sync({ last_attempt_at: NOW, last_success_at: NOW }) })]
    assert.equal(backgroundOutcome('齿轮工坊', ok, started).kind, 'ok')
    const failing = [
      platform({ sync: sync({ last_attempt_at: NOW, last_success_at: NOW }) }),
      platform({ platform: 'pc', sync: sync({ last_attempt_at: NOW, failures: 1, last_error: '超时' }) }),
    ]
    const result = backgroundOutcome('齿轮工坊', failing, started)
    assert.equal(result.kind, 'partial')
    assert.match(result.description, /^超时。/)
    // 失败是任务开始之前的旧事、这次也没拉成功（例如后台也因为账号不可用没拉）：只说结束了
    const stale = [platform({ sync: sync({ last_attempt_at: started - 600, last_success_at: started - 600, failures: 2 }) })]
    assert.equal(backgroundOutcome('齿轮工坊', stale, started).kind, 'nothing')
    // 跳过拉取的平台不算
    const skipped = [...ok, platform({ platform: 'pc', skip_sync: true, sync: null })]
    assert.equal(backgroundOutcome('齿轮工坊', skipped, started).kind, 'ok')
  })
})

test('已拉全到：按这个平台最近 62 天实际拉全的情况说；跳过拉取、没拉过的另说', () => {
  assert.deepEqual(syncCoverageText(sync(), NOW), { tone: 'neutral', text: '拉全到今天' })
  assert.deepEqual(syncCoverageText(sync({ covered_through: '2026-11-29', recent_missing_days: 2 }), NOW), {
    tone: 'warn',
    text: '拉全到 11-29，之后缺 2 天',
  })
  assert.deepEqual(syncCoverageText(null, NOW), { tone: 'neutral', text: '跳过拉取' })
  assert.deepEqual(syncCoverageText(sync({ last_attempt_at: 0, covered_through: '', recent_missing_days: 61 }), NOW), {
    tone: 'neutral',
    text: '还没拉取过',
  })
  assert.equal(syncCoverageText(sync({ covered_through: '', recent_missing_days: 61 }), NOW).text, '最近 62 天缺 61 天')
})

describe('从未上架、免费的组件', () => {
  const unlisted = component({
    id: 9,
    name: '红石工具箱',
    platforms: [platform({ status: 'init', online_time: '', never_listed: true })],
    current_shares: null,
    never_listed: true,
  })
  const free = component({ id: 10, name: '免费前置', platforms: [platform({ price_type: 'free', free: true })], current_shares: null, free: true })

  test('默认不显示从未上架的；打开开关后显示，带「未上架」标记；搜索只在它们里面有匹配时数得出来', () => {
    assert.equal(matchesFilter(unlisted, NO_FILTER), false)
    assert.equal(matchesFilter(unlisted, { ...NO_FILTER, unlisted: true }), true)
    assert.deepEqual(listHints(unlisted), [{ tone: 'neutral', label: '未上架' }])
    assert.equal(hiddenUnlisted([unlisted, free], { ...NO_FILTER, q: '红石' }), 1)
    assert.equal(hiddenUnlisted([unlisted, free], { ...NO_FILTER, q: '红石', unlisted: true }), 0)
  })

  test('免费的不算「未设分成」，标「免费」；从未上架的也不算', () => {
    assert.equal(needsShares(free), false)
    assert.equal(needsShares(unlisted), false)
    assert.ok(listHints(free).some((h) => h.label === '免费'))
    assert.ok(!listHints(free).some((h) => h.label === '未设分成'))
    // 一个平台没上过架：只标那个平台
    const half = component({ platforms: [platform(), platform({ platform: 'pc', status: 'init', online_time: '', never_listed: true })] })
    assert.ok(listHints(half).some((h) => h.label === 'PC 未上架'))
    assert.equal(matchesFilter(half, NO_FILTER), true)
  })

  test('页头徽标：未上架、免费各用状态字典的键；从未上架的不再重复「未提审」', () => {
    assert.deepEqual(listingTags(unlisted), ['unlisted'])
    assert.deepEqual(listingTags(free), ['free'])
    assert.deepEqual(listingTags(component()), [])
    assert.deepEqual(headerStatuses(unlisted), [])
    const reviewing = component({ platforms: [platform({ status: 'reviewing', online_time: '', never_listed: true })], never_listed: true })
    assert.deepEqual(listingTags(reviewing), ['unlisted'])
    assert.deepEqual(headerStatuses(reviewing), [{ tone: 'warn', label: '审核中' }])
  })

  test('列表标题的个数：默认不显示的从未上架的不算进总数，打开开关时算', () => {
    const list = [component({ id: 1 }), free, unlisted]
    assert.deepEqual(listCount(list, NO_FILTER), { shown: 2, total: 2 })
    assert.deepEqual(listCount(list, { ...NO_FILTER, unlisted: true }), { shown: 3, total: 3 })
    assert.deepEqual(listCount(list, { ...NO_FILTER, q: '免费' }), { shown: 1, total: 2 })
  })
})
