import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { ListingsFast, SyncJob, SyncJobResult, SyncRun, SyncStateRow } from '@/types/sync'

import {
  elapsedText,
  filterStates,
  NO_JOB_RESULT,
  coverageText,
  finishedJobs,
  isFailingRow,
  jobOutcome,
  jobProgressText,
  jobRangeText,
  jobScopeText,
  listingsFastText,
  listingsNoteOf,
  nextPullText,
  parseSettingsForm,
  readStateFilter,
  runDuration,
  runOutcome,
  runRequester,
  runsOfJob,
  settingsBody,
  settingsChanged,
  settingsErrorField,
  settingsToForm,
  shouldPoll,
  sortStates,
  stateStatus,
  summarizeRuns,
  writeStateFilter,
  type Names,
} from './sync-model.ts'

/** 版式稿里的「现在」：2026-12-07 13:10 北京时间。 */
const NOW = 1_796_620_200

const job = (over: Partial<SyncJob> = {}): SyncJob => ({
  id: '00000000000000a1',
  status: 'running',
  scope: 'all',
  account_id: null,
  period_id: null,
  period_label: null,
  component_id: null,
  component_name: null,
  component_item_id: null,
  from: '2026-11-03',
  to: '2026-12-07',
  started_at: NOW,
  finished_at: null,
  requested_by: 1,
  requested_by_name: '管理员',
  result: null,
  ...over,
})

const run = (over: Partial<SyncRun> = {}): SyncRun => ({
  id: 1,
  kind: 'manual',
  account_id: 1,
  requested_by: 1,
  requested_by_name: '管理员',
  requested_by_deleted: false,
  job_id: '00000000000000a1',
  started_at: NOW + 1,
  finished_at: NOW + 20,
  total: 3,
  succeeded: 3,
  failed: 0,
  error: '',
  ...over,
})

const row = (over: Partial<SyncStateRow> = {}): SyncStateRow => ({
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

/** 一个任务结束后的结果摘要。 */
const result = (over: Partial<SyncJobResult> = {}): SyncJobResult => ({
  total: 3,
  succeeded: 3,
  failed: 0,
  skipped: 0,
  unavailable: [],
  errors: [],
  aborted: false,
  error: '',
  error_code: '',
  run_ids: [1],
  listings: null,
  ...over,
})

const names: Names = {
  account: (id) => `账号 ${id}`,
  component: (id) => (id === 1 ? '齿轮工坊' : undefined),
}

describe('后台任务的轮询', () => {
  test('有任务才轮询；没有任务、还没取到时都不轮询', () => {
    assert.equal(shouldPoll([job()]), true)
    assert.equal(shouldPoll([]), false)
    assert.equal(shouldPoll(undefined), false)
  })

  test('上一次还在、这一次不在的任务算结束（按任务编号认）；新出现的、还在的不算', () => {
    const a = job()
    const b = job({ id: '00000000000000b2', scope: 'account', account_id: 2 })
    const c = job({ id: '00000000000000c3', scope: 'listings', account_id: 1, from: '', to: '' })
    assert.deepEqual(finishedJobs([a, b], [b, c]), [a])
    assert.deepEqual(finishedJobs([], [a]), [])
    assert.deepEqual(finishedJobs([a], [a]), [])
    // 同一范围、同一时刻又发起了一个：编号不同，旧的算结束
    assert.deepEqual(finishedJobs([a], [{ ...a, id: '00000000000000d4' }]), [a])
  })
})

describe('任务的进度和结果', () => {
  const runs = [
    run({ id: 5, account_id: 1, succeeded: 2, failed: 1, error: '连接网易开发者平台失败：请求超时' }),
    run({ id: 6, account_id: 2, total: 2, succeeded: 0, failed: 0, error: '网易账号未登录' }),
    run({ id: 4, job_id: '00000000000000ff' }), // 别的任务的
    run({ id: 7, requested_by: null, requested_by_name: null, job_id: null }), // 定时的
    run({ id: 8, kind: 'listings', account_id: 1, job_id: '00000000000000c3' }),
  ]

  test('属于任务的记录：记录上带着这个任务的编号', () => {
    assert.deepEqual(
      runsOfJob(job(), runs).map((r) => r.id),
      [5, 6],
    )
    assert.deepEqual(
      runsOfJob(job({ id: '00000000000000c3', scope: 'listings', account_id: 1 }), runs).map((r) => r.id),
      [8],
    )
  })

  test('汇总：账号不可用没拉的单独算，错误去重，「已中止」不算错误', () => {
    const s = summarizeRuns([...runsOfJob(job(), runs), run({ id: 9, finished_at: null, total: 0, succeeded: 0 })])
    assert.deepEqual(s, {
      finished: 2,
      running: 1,
      total: 5,
      succeeded: 2,
      failed: 1,
      skipped: 2,
      errors: ['连接网易开发者平台失败：请求超时', '网易账号未登录'],
      aborted: false,
    })
    assert.equal(summarizeRuns([run({ error: '已中止', succeeded: 1 })]).aborted, true)
    assert.deepEqual(summarizeRuns([run({ error: '已中止', succeeded: 1 })]).errors, [])
    // 服务重启时收尾的记录也是「已中止」（改写法之前写下的也认）
    assert.equal(summarizeRuns([run({ error: '已中止：服务重启' })]).aborted, true)
    assert.equal(summarizeRuns([run({ error: '已中止：服务重启时这次拉取还没有结束' })]).aborted, true)
  })

  test('范围、日期、进行了多久', () => {
    assert.equal(jobScopeText(job(), names), '全部组件')
    assert.equal(jobScopeText(job({ scope: 'account', account_id: 2 }), names), '账号 2 下的组件')
    assert.equal(jobScopeText(job({ scope: 'listings', account_id: 3 }), names), '账号 3 的作品列表')
    // 组件名、结算期名任务里就带着；没有时再按编号去找
    assert.equal(jobScopeText(job({ scope: 'component', component_id: 7, component_name: '星辉矿业' }), names), '组件「星辉矿业」')
    assert.equal(jobScopeText(job({ scope: 'component', component_id: 7, component_name: '', component_item_id: '4620358102664791375' }), names), '组件「4620358102664791375」')
    assert.equal(jobScopeText(job({ scope: 'component', component_id: 1 }), names), '组件「齿轮工坊」')
    assert.equal(jobScopeText(job({ scope: 'component', component_id: 5 }), names), '组件「#5」')
    assert.equal(jobScopeText(job({ scope: 'period', period_id: 3, period_label: '2026-11' }), names), '2026-11 结算期的日期范围')
    assert.equal(jobScopeText(job({ scope: 'period', period_id: 3 }), names), '结算期（编号 3）的日期范围')
    assert.equal(jobRangeText(job()), '11-03 至 12-07 的流水')
    assert.equal(jobRangeText(job({ from: '', to: '' })), '')
    assert.equal(elapsedText(NOW, NOW + 59), '不到 1 分钟')
    assert.equal(elapsedText(NOW, NOW + 180), '3 分钟')
    assert.equal(elapsedText(NOW, NOW + 3900), '1 小时 5 分钟')
  })

  test('进行中的说法', () => {
    assert.equal(jobProgressText(job(), summarizeRuns([])), '等待中')
    assert.equal(
      jobProgressText(job(), summarizeRuns([run({ succeeded: 2, failed: 1 }), run({ id: 2, finished_at: null })])),
      '已拉完 1 个账号（成功 2 个，失败 1 个）；1 个账号正在拉',
    )
  })

  test('结束后的结果（按编号查到的结果摘要）：全成功、有失败、账号不可用没拉、什么都没有、被中止、出错', () => {
    const done = (r: Partial<SyncJobResult>, over: Partial<SyncJob> = {}) => jobOutcome(job({ status: 'finished', result: result(r), ...over }))
    assert.deepEqual(done({}), { tone: 'ok', description: '成功 3 · 失败 0' })
    const partial = done({
      total: 5,
      succeeded: 2,
      failed: 1,
      skipped: 2,
      unavailable: [{ account_id: 2, account_label: '账号 2', reason: '网易账号未登录', skipped: 2 }],
      errors: ['连接网易开发者平台失败：请求超时', '网易账号未登录'],
    })
    assert.equal(partial.tone, 'warn')
    assert.equal(partial.description, '成功 2 · 失败 1 · 未拉 2；账号 2 不可用：网易账号未登录；连接网易开发者平台失败：请求超时')
    assert.equal(done({ succeeded: 0, failed: 3 }).tone, 'bad')
    assert.equal(done({ total: 0, succeeded: 0 }).description, '没有要拉的')
    assert.equal(done({ aborted: true, succeeded: 1 }).tone, 'warn')
    assert.deepEqual(done({ error: '服务器内部错误', error_code: 'internal' }), { tone: 'bad', description: '出错；服务器内部错误' })
    // 结束了却查不到结果（服务重启过）
    assert.deepEqual(jobOutcome(null), { tone: 'neutral', description: NO_JOB_RESULT })
    assert.deepEqual(jobOutcome(job({ status: 'finished', result: null })), { tone: 'neutral', description: NO_JOB_RESULT })
  })

  test('刷新作品列表的结果：做完了、列表不完整（拿到的已更新）、没刷新、查不到', () => {
    const counts = { new_components: 1, added: 2, updated: 5, renamed: 0, missing: 0, unseen: 0, mismatched: 0 }
    const listings = (r: Partial<SyncJobResult>) => jobOutcome(job({ scope: 'listings', account_id: 1, status: 'finished', result: result({ total: 2, succeeded: 2, ...r }) }))
    assert.deepEqual(listings({ listings: counts }), { tone: 'ok', description: '新组件 1 · 新上架 2 · 更新 5' })
    assert.equal(listings({ listings: { ...counts, mismatched: 1 } }).tone, 'warn')
    // 这次完整的列表里没看到、还没记消失的：单独一个数
    assert.deepEqual(listings({ listings: { ...counts, unseen: 2 } }), { tone: 'ok', description: '新组件 1 · 新上架 2 · 更新 5 · 未看到 2' })
    // 按 error_code 认列表不完整，不看说明的文字
    const incomplete = '网易作品列表不完整：网易说有 30 件，只拿到 20 件。拿到的已经更新，没拿到的这次不标成消失'
    assert.deepEqual(listingsNoteOf(result({ error: incomplete, error_code: 'netease_list_incomplete', listings: counts })), {
      kind: 'partial',
      message: incomplete,
      counts,
    })
    assert.equal(listings({ error: incomplete, error_code: 'netease_list_incomplete', listings: counts }).tone, 'warn')
    assert.equal(listingsNoteOf(result({ error: '列表不全（换了一种说法）', error_code: 'netease_list_incomplete' })).kind, 'partial')
    assert.equal(listingsNoteOf(result({ error: incomplete, error_code: 'internal' })).kind, 'failed')
    assert.deepEqual(listingsNoteOf(result({ error: '网易出错了', error_code: 'netease_error' })), { kind: 'failed', message: '网易出错了' })
    assert.equal(listingsNoteOf(result({ aborted: true })).kind, 'failed')
    assert.deepEqual(listingsNoteOf(null), { kind: 'unknown' })
  })

  test('刷新作品列表碰到网易账号不可用：结果里是 unavailable、error 为空——说成账号不可用、没拉，和一批拉取一致', () => {
    const r = result({
      total: 2,
      succeeded: 0,
      failed: 0,
      skipped: 2,
      unavailable: [{ account_id: 2, account_label: '账号 2', reason: '网易账号未登录', skipped: 2 }],
      errors: [],
      error: '',
      error_code: '',
    })
    assert.deepEqual(listingsNoteOf(r), { kind: 'unavailable', account: '账号 2', reason: '网易账号未登录' })
    assert.deepEqual(jobOutcome(job({ scope: 'listings', account_id: 2, status: 'finished', result: r })), {
      tone: 'warn',
      description: '未拉；账号 2 不可用：网易账号未登录',
    })
  })
})

const by = (requested_by: number | null, requested_by_name: string | null) => ({ requested_by, requested_by_name, requested_by_deleted: false })

describe('拉取记录', () => {
  test('谁发起的：记录里带着发起人现在的名字', () => {
    assert.equal(runRequester(by(null, null), 1), '系统')
    assert.equal(runRequester(by(1, '管理员'), 1), '你')
    assert.equal(runRequester(by(3, '财务小王'), 1), '财务小王')
    assert.equal(runRequester(by(9, ''), 1), '用户 #9')
  })

  test('结果标签', () => {
    assert.deepEqual(runOutcome(run({ finished_at: null })), { tone: 'neutral', label: '进行中' })
    assert.deepEqual(runOutcome(run({ error: '已中止' })), { tone: 'warn', label: '已中止' })
    assert.deepEqual(runOutcome(run({ error: '已中止：服务重启' })), { tone: 'warn', label: '已中止' })
    assert.deepEqual(runOutcome(run({ error: '已中止：服务重启时这次拉取还没有结束' })), { tone: 'warn', label: '已中止' })
    assert.deepEqual(runOutcome(run()), { tone: 'ok', label: '成功 3 / 3' })
    assert.deepEqual(runOutcome(run({ succeeded: 2, failed: 1 })), { tone: 'bad', label: '失败 1 / 3' })
    assert.deepEqual(runOutcome(run({ succeeded: 0, failed: 0, error: '网易账号已停用' })), { tone: 'bad', label: '账号不可用，没拉' })
    assert.deepEqual(runOutcome(run({ succeeded: 1, failed: 0 })), { tone: 'warn', label: '成功 1，没拉 2' })
    assert.deepEqual(runOutcome(run({ total: 0, succeeded: 0 })), { tone: 'neutral', label: '没有要拉的' })
    assert.deepEqual(runOutcome(run({ kind: 'listings', total: 2, succeeded: 2 })), { tone: 'ok', label: '读了 2 个平台' })
    assert.deepEqual(runOutcome(run({ kind: 'listings', total: 2, succeeded: 1, failed: 1 })), { tone: 'bad', label: '1 个平台失败' })
  })

  test('用了多久', () => {
    assert.equal(runDuration({ started_at: NOW, finished_at: NOW }, NOW), '不到 1 秒')
    assert.equal(runDuration({ started_at: NOW, finished_at: NOW + 12 }, NOW), '12 秒')
    assert.equal(runDuration({ started_at: NOW, finished_at: NOW + 185 }, NOW), '3 分 5 秒')
    assert.equal(runDuration({ started_at: NOW, finished_at: null }, NOW + 120), '2 分钟')
  })
})

/** 示例里从未上架的两个组件。 */
const isUnlisted = (r: { component_id: number }) => r.component_id === 11 || r.component_id === 12

describe('拉取状态', () => {
  const rows = [
    row({ component_id: 1, platform: 'pc' }),
    row({ component_id: 1, platform: 'pe' }),
    row({ component_id: 3, component_name: '旅行背包', failures: 2, last_error: '超时' }),
    row({ component_id: 6, component_name: '核心前置库', skip_sync: true }),
    row({ component_id: 9, component_name: '旧版材质包', missing_since: NOW - 600, failures: 4 }),
    row({ component_id: 4, component_name: '星辉矿业', account_id: 3, failures: 1, last_error: '网易返回错误' }),
    row({ component_id: 10, component_name: '', item_id: '4620827364519203847', account_id: 2, platform: 'pc' }),
  ]

  test('失败的在前（次数多的更前），其余按组件、手机版在前；找不到的、跳过的不算失败', () => {
    assert.equal(isFailingRow(rows[4] as SyncStateRow), false)
    assert.deepEqual(
      sortStates(rows).map((r) => `${r.component_id}${r.platform}`),
      ['3pe', '4pe', '1pe', '1pc', '6pe', '9pe', '10pc'],
    )
  })

  test('筛选：账号、只看失败的、按名称或这个平台的作品 ID 搜（全角数字、空格都行）', () => {
    assert.deepEqual(
      filterStates(rows, { account: 3, failing: false, q: '' }).map((r) => r.component_id),
      [4],
    )
    assert.deepEqual(
      filterStates(rows, { account: null, failing: true, q: '' }).map((r) => r.component_id),
      [3, 4],
    )
    assert.deepEqual(
      filterStates(rows, { account: null, failing: false, q: '背包' }).map((r) => r.component_id),
      [3],
    )
    assert.deepEqual(
      filterStates(rows, { account: null, failing: false, q: '４６２０ 8273' }).map((r) => r.component_id),
      [10],
    )
  })

  test('状态：跳过、找不到（带时间）、没拉过、连续失败（原因完整）、成功', () => {
    assert.deepEqual(stateStatus(rows[3] as SyncStateRow), { tone: 'neutral', label: '跳过拉取', reason: '' })
    assert.equal(stateStatus(rows[4] as SyncStateRow).label, '作品已消失')
    assert.equal(stateStatus(rows[4] as SyncStateRow).reason, '消失于 2026-12-07 13:00')
    assert.deepEqual(stateStatus(row({ last_attempt_at: 0, last_success_at: 0 })), { tone: 'neutral', label: '从未拉取', reason: '' })
    assert.deepEqual(stateStatus(rows[2] as SyncStateRow), { tone: 'bad', label: '连续失败 2 次', reason: '超时' })
    assert.deepEqual(stateStatus(rows[5] as SyncStateRow), { tone: 'bad', label: '失败 1 次', reason: '网易返回错误' })
    assert.deepEqual(stateStatus(row()), { tone: 'ok', label: '成功', reason: '' })
  })

  test('从未上架的：只标「未上架」，不算失败、不显示成「还没拉取过」，排序和「只看失败的」都不算它', () => {
    const never = row({ component_id: 11, component_name: '星空观测台', last_attempt_at: 0, last_success_at: 0 })
    const failingNever = row({ component_id: 12, component_name: '未上架又失败', failures: 3, last_error: '超时' })
    assert.deepEqual(stateStatus(never, true), { tone: 'neutral', label: '未上架', reason: '' })
    assert.deepEqual(stateStatus(failingNever, true), { tone: 'neutral', label: '未上架', reason: '' })
    // 跳过拉取、网易上找不到的照旧
    assert.equal(stateStatus(row({ skip_sync: true }), true).label, '跳过拉取')
    assert.equal(isFailingRow(failingNever, true), false)
    const all = [...rows, never, failingNever]
    assert.deepEqual(filterStates(all, { account: null, failing: true, q: '' }, isUnlisted).map((r) => r.component_id), [3, 4])
    assert.equal(sortStates(all, isUnlisted)[0]?.component_id, 3)
    // 不传判断时照原来的规则（失败的排最前）
    assert.equal(sortStates(all)[0]?.component_id, 12)
  })

  test('下次拉取：跳过、找不到、账号停用或不正常、定时拉取关了、到点了、失败重试', () => {
    const on = { enabled: true }
    assert.equal(nextPullText(rows[3] as SyncStateRow, on, NOW), '不拉取')
    assert.equal(nextPullText(rows[4] as SyncStateRow, on, NOW), '不再拉取')
    assert.equal(nextPullText(row(), { enabled: true, account: { is_active: false, session_state: 'ok' } }, NOW), '不拉取（账号已停用）')
    assert.equal(nextPullText(row(), { enabled: true, account: { is_active: true, session_state: 'expired' } }, NOW), '暂停（账号登录失效）')
    // 发现过另一个网易身份：取数暂停，会话再正常也一样
    assert.equal(nextPullText(row(), { enabled: true, account: { is_active: true, session_state: 'ok', identity_blocked: true } }, NOW), '暂停（身份不符）')
    assert.equal(nextPullText(row(), { enabled: true, account: { is_active: true, session_state: 'none' } }, NOW), '暂停（账号无凭据）')
    assert.equal(nextPullText(row(), { enabled: false }, NOW), '定时拉取已停用')
    assert.equal(nextPullText(row({ next_due_at: NOW - 1 }), on, NOW), '排队中')
    assert.equal(nextPullText(row(), on, NOW), '13:40')
    assert.equal(nextPullText(row({ failures: 2, next_due_at: NOW + 5400 }), on, NOW), '14:40（重试）')
  })

  test('筛选条件存在地址栏里，别的参数原样保留，默认值不写', () => {
    assert.deepEqual(readStateFilter(new URLSearchParams('account=2&failing=1&q=齿轮')), { account: 2, failing: true, q: '齿轮' })
    assert.deepEqual(readStateFilter(new URLSearchParams('account=x&failing=yes')), { account: null, failing: false, q: '' })
    const written = writeStateFilter(new URLSearchParams('tab=runs&account=3'), { account: null, failing: true, q: ' ' })
    assert.equal(written.toString(), 'tab=runs&failing=1')
  })

  test('已拉全到：按最近 62 天实际拉全的情况说，有缺口时说缺几天（不看「拉过的范围」）', () => {
    assert.deepEqual(coverageText(row(), NOW), { tone: 'neutral', text: '拉全到今天' })
    assert.deepEqual(coverageText(row({ covered_through: '2026-12-06' }), NOW), { tone: 'neutral', text: '拉全到 12-06' })
    // 拉过的范围到今天，可中间有没拉全的日子
    assert.deepEqual(coverageText(row({ covered_through: '2026-11-20', recent_missing_days: 3 }), NOW), {
      tone: 'warn',
      text: '拉全到 11-20，之后缺 3 天',
    })
    assert.deepEqual(coverageText(row({ covered_through: '', recent_missing_days: 61 }), NOW), { tone: 'warn', text: '最近 62 天缺 61 天' })
    assert.equal(coverageText(row({ covered_through: '2025-12-30' }), NOW).text, '拉全到 2025-12-30')
  })
})

const fastLabel = (id: number) => `账号 ${id}`
const fast = (over: Partial<ListingsFast>): ListingsFast => ({ account_id: 1, every_minutes: 5, reasons: [], awaiting: 0, until: null, ...over })

describe('拉取设置', () => {
  const saved = { enabled: true, default_interval_minutes: 30, backfill_days: 35, backfill_hour: 4, listings_refresh_minutes: 15 }

  test('表单 → 设置：只查是不是整数（范围以服务端为准），全角数字也认', () => {
    assert.deepEqual(parseSettingsForm(settingsToForm(saved)), { ok: true, settings: saved })
    const form = { ...settingsToForm(saved), backfill_days: ' １２０ ', default_interval_minutes: '3' }
    assert.deepEqual(parseSettingsForm(form), { ok: true, settings: { ...saved, backfill_days: 120, default_interval_minutes: 3 } })
    assert.deepEqual(parseSettingsForm({ ...form, backfill_hour: '' }), { ok: false, field: 'backfill_hour', message: '请填写每日回补时间' })
    assert.deepEqual(parseSettingsForm({ ...form, backfill_hour: '4.5' }), { ok: false, field: 'backfill_hour', message: '每日回补时间要填整数' })
    assert.deepEqual(parseSettingsForm({ ...form, listings_refresh_minutes: '-5' }), {
      ok: false,
      field: 'listings_refresh_minutes',
      message: '作品列表刷新间隔要填整数',
    })
  })

  test('有没有改过', () => {
    assert.equal(settingsChanged(settingsToForm(saved), saved), false)
    assert.equal(settingsChanged({ ...settingsToForm(saved), enabled: false }, saved), true)
    assert.equal(settingsChanged({ ...settingsToForm(saved), backfill_hour: '04' }, saved), false)
    assert.equal(settingsChanged({ ...settingsToForm(saved), backfill_hour: '5' }, saved), true)
  })

  test('服务端的错误按代号落到对应的框（bad_ 加字段名），格式不对的按参数位置', () => {
    assert.equal(settingsErrorField('bad_default_interval_minutes', '默认拉取间隔应在 5 分钟到 24 小时之间'), 'default_interval_minutes')
    assert.equal(settingsErrorField('bad_listings_refresh_minutes', '作品列表刷新间隔应在 10 分钟到 24 小时之间'), 'listings_refresh_minutes')
    assert.equal(settingsErrorField('bad_backfill_days', '回补天数应在 1 到 120 天之间'), 'backfill_days')
    assert.equal(settingsErrorField('bad_backfill_hour', '回补时间应为 0 到 23 点'), 'backfill_hour')
    assert.equal(settingsErrorField('invalid_input', '请求参数不正确：回补时间（body.backfill_hour）'), 'backfill_hour')
    // 说明里的文字不再拿来猜
    assert.equal(settingsErrorField('bad_interval', '作品列表刷新间隔应在 10 分钟到 24 小时之间'), null)
    assert.equal(settingsErrorField('forbidden', '没有权限执行此操作'), null)
  })

  test('PUT 只带五项：回答里的 listings_fast 不发回去', () => {
    const view = { ...saved, listings_fast: [{ account_id: 1, every_minutes: 5, reasons: ['awaiting_result'], awaiting: 2, until: null }] }
    assert.deepEqual(settingsBody(view), saved)
    assert.deepEqual(Object.keys(settingsBody(view)).toSorted(), ['backfill_days', 'backfill_hour', 'default_interval_minutes', 'enabled', 'listings_refresh_minutes'])
    // 表单改过、回答带着 listings_fast：都只比五项
    assert.equal(settingsChanged(settingsToForm(view), view), false)
  })

  test('此刻按 5 分钟刷新作品列表的账号：账号 · 间隔 · 原因（· 至几点）', () => {
    assert.equal(listingsFastText(fast({ reasons: ['awaiting_result'], awaiting: 2 }), fastLabel, NOW), '账号 1 · 5 分钟 · 2 件等结果')
    assert.equal(
      listingsFastText(fast({ account_id: 2, reasons: ['recent_operation'], until: NOW + 38 * 60 }), fastLabel, NOW),
      '账号 2 · 5 分钟 · 平台刚提审或申请自测 · 至 13:48',
    )
    assert.equal(listingsFastText(fast({ reasons: ['recent_apply_review'], until: NOW + 60 }), fastLabel, NOW), '账号 1 · 5 分钟 · 网易上刚提审 · 至 13:11')
    assert.equal(
      listingsFastText(fast({ reasons: ['awaiting_result', 'recent_operation', 'something_new'], awaiting: 1 }), fastLabel, NOW),
      '账号 1 · 5 分钟 · 1 件等结果 · 平台刚提审或申请自测 · something_new',
    )
  })
})
