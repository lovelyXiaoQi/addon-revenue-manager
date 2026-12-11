/*
 * 结算期以外各张表排序时各列的取值：总览、流水、打款与年终结算、成员、组件、上传、设置 · 工具、系统。每张表至少一条，
 * 示例行排得出区别（空值在最后、状态「要处理的在前」、默认的先后不变）。结算期的几张见 periods/period-sort.test.ts。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { SortState } from '@/components/app/sort'
import type { AdminRole, AdminUser } from '@/types/admin'
import type { AccessToken, SessionView } from '@/types/auth'
import type { Component, ShareSet } from '@/types/components'
import type { ComponentFlow } from '@/types/flow'
import type { Balance, MemberComponentShare, MemberListItem, MemberPeriod } from '@/types/members'
import type { PendingNotification } from '@/types/notify'
import type { YearRow } from '@/types/payments'
import type { SubmissionSummary } from '@/types/submissions'
import type { SyncRun, SyncStateRow } from '@/types/sync'

import { sortRows } from '../components/app/sort.ts'
import { sessionSortValue } from './account/account-model.ts'
import { tokenColumns, tokenSortValue } from './account/token-model.ts'
import { listColumns, listSortValue, sortForList } from './components/component-model.ts'
import { shareHistorySortValue, type SetUsage } from './components/share-model.ts'
import { flowSortValue, type FlowRow } from './flow/flow-model.ts'
import { memberColumns, memberComponentSortValue, memberPeriodSortValue, memberSortValue } from './members/members-model.ts'
import { overviewFlowSortValue } from './overview/overview-sort.ts'
import { balanceSortValue } from './payments/payments-model.ts'
import { settlementSortValue } from './settlement/settlement-model.ts'
import { pendingSortValue } from './system/notify-model.ts'
import { roleSortValue } from './system/roles-model.ts'
import { runSortValue, stateSortValue } from './system/sync-model.ts'
import { userSortValue } from './system/users-model.ts'
import { uploadSortValue } from './uploads/upload-model.ts'

const asc = <K extends string>(key: K): SortState<K> => ({ key, dir: 'asc' })
const desc = <K extends string>(key: K): SortState<K> => ({ key, dir: 'desc' })
const NOW = 1_796_620_200

/** 第 i 项（没有就报错，不用非空断言）。 */
function nth<T>(items: readonly T[], i: number): T {
  const item = items[i]
  if (item === undefined) throw new Error(`没有第 ${i} 项`)
  return item
}

const totals = (net: number, orders: number) => ({ net_diamonds: net, order_count: orders, refund_count: 0, refund_diamonds: 0, gross_diamonds: net })

const flowOf = (id: number, name: string, account: string, net: number, orders: number, platforms: ('pe' | 'pc')[], success: number): ComponentFlow =>
  ({
    component_id: id,
    name,
    item_id: `46200${id}`,
    account_id: 1,
    account_label: account,
    totals: totals(net, orders),
    has_shares: true,
    platforms: platforms.map((platform) => ({ platform, totals: totals(net, orders), sync: success ? { last_success_at: success, last_attempt_at: success, failures: 0 } : null })),
  }) as unknown as ComponentFlow

const balanceOf = (id: number, name: string, fen: number, last: string, next: string, cycle: number | null): Balance =>
  ({
    member_id: id,
    name,
    is_active: true,
    earned_fen: fen * 2,
    paid_fen: fen,
    balance_fen: fen,
    last_payment_date: last,
    days_since_payment: 0,
    next_deadline: next,
    payout_cycle_days: cycle,
    overdue_soon: false,
    in_current_shares: true,
  }) as Balance

const yearRowOf = (id: number, earned: number, paid: number): YearRow => ({ member_id: id, name: `成员${id}`, is_active: true, earned_fen: earned, paid_fen: paid, surplus_fen: earned - paid })
const memberOf = (id: number, name: string, active: boolean, cycle: number | null): MemberListItem => ({ id, name, is_active: active, payout_cycle_days: cycle }) as MemberListItem
const memberShareOf = (id: number, ratio: number | null, from: string | null): MemberComponentShare =>
  ({ component_id: id, name: `组件${id}`, item_id: String(id), account_id: 1, account_label: '账号 1', ratio_bps: ratio, effective_from: from, is_owner: ratio === null }) as MemberComponentShare
const memberPeriodOf = (id: number, year: number, month: number, earned: number, paid: number): MemberPeriod =>
  ({ period_id: id, label: `${year}-${month}`, year, month, earned_fen: earned, paid_fen: paid, unpaid_fen: earned - paid }) as MemberPeriod
const componentOf = (id: number, name: string, skip = false): Component =>
  ({ id, name, item_id: `4620${id}`, account_id: 1, account_label: '账号 1', platforms: [{ platform: 'pe', skip_sync: skip, price_type: skip ? 'free' : 'diamond' }] }) as unknown as Component
const shareSetOf = (id: number, from: string, created: number): ShareSet => ({
  id,
  component_id: 1,
  effective_from: from,
  note: '',
  created_at: created,
  created_by: null,
  created_by_name: null,
  created_by_deleted: false,
  entries: [],
})
const usageOf = (calculated: number | null): SetUsage => ({ state: 'past', first: null, last: null, calculated }) as unknown as SetUsage
const submissionOf = (id: number, title: string, state: string, updated: number): SubmissionSummary =>
  ({ id, kind: 'create', title, component_name: '', account_label: '账号 1', platform: 'pe', state, creator_name: '成员甲', updated_at: updated, submitted_at: null }) as unknown as SubmissionSummary
const tokenOf = (id: number, status: 'active' | 'expired' | 'revoked', used: number | null): AccessToken =>
  ({
    id,
    name: `令牌${id}`,
    prefix: 'ab',
    scopes: ['uploads.read'],
    effective_scopes: ['uploads.read'],
    created_at: id,
    expires_at: id * 10,
    last_used_at: used,
    last_used_ip: null,
    revoked_at: null,
    revoke_reason: null,
    status,
  }) as AccessToken
const sessionOf = (id: number, last: number, ua: string): SessionView => ({ id, created_at: 0, last_seen_at: last, expires_at: 0, ip: '', user_agent: ua, current: false })
const userOf = (id: number, over: Partial<AdminUser>): AdminUser =>
  ({
    id,
    username: `u${id}`,
    display_name: `账号${id}`,
    member_id: null,
    member_name: null,
    is_active: true,
    must_change_password: false,
    totp_enabled: true,
    totp_required: false,
    locked: false,
    locked_until: null,
    failed_logins_24h: 0,
    reauth_locked_until: null,
    throttled_until: null,
    device_locked_until: null,
    known_devices: 0,
    last_login_at: null,
    last_login_ip: null,
    roles: [],
    nodes: [],
    component_ids: [],
    active_sessions: 0,
    ...over,
  }) as AdminUser
const userValue = (x: AdminUser, k: Parameters<typeof userSortValue>[1]) => userSortValue(x, k, NOW)
const roleOf = (id: number, users: number, permissions: number, description: string): AdminRole =>
  ({
    id,
    name: `r${id}`,
    display_name: `角色${id}`,
    description,
    is_system: false,
    nodes: [],
    permissions: Array.from({ length: permissions }, (_, i) => `p${i}`),
    user_count: users,
  }) as unknown as AdminRole
const stateRowOf = (id: number, over: Partial<SyncStateRow>): SyncStateRow =>
  ({
    component_id: id,
    component_name: `组件${id}`,
    item_id: String(id),
    account_id: 1,
    platform: 'pe',
    skip_sync: false,
    missing_since: null,
    never_listed: false,
    last_attempt_at: 10,
    last_success_at: 10,
    last_error: '',
    last_error_code: '',
    failures: 0,
    next_due_at: NOW + 600,
    covered_through: '',
    recent_missing_days: 0,
    recent_disputed_days: 0,
    ...over,
  }) as unknown as SyncStateRow
/** 组件 1 所在的账号登录失效了（下次拉取暂停）。 */
const stateCtx = (r: SyncStateRow) => ({
  label: () => '账号 1',
  unlisted: false,
  enabled: true,
  now: NOW,
  account: r.component_id === 1 ? { is_active: true, session_state: 'expired' as const } : undefined,
})
const stateValue = (r: SyncStateRow, k: Parameters<typeof stateSortValue>[1]) => stateSortValue(r, k, stateCtx(r))
const runOf = (id: number, started: number, finished: number | null, failed: number): SyncRun =>
  ({
    id,
    kind: 'scheduled',
    started_at: started,
    finished_at: finished,
    account_id: null,
    requested_by: null,
    requested_by_name: null,
    requested_by_deleted: false,
    total: 2,
    succeeded: 2 - failed,
    failed,
    skipped: 0,
    error: '',
    job_id: null,
  }) as unknown as SyncRun
const runValue = (r: SyncRun, k: Parameters<typeof runSortValue>[1]) => runSortValue(r, k, { label: () => '账号 1', meId: 1, now: NOW })
const pendingOf = (kind: string, send: number, deliver: number, count: number): PendingNotification =>
  ({ kind, category: 'system', count, waiting: 'gather', note: '', send_at: send, deliver_at: deliver, title: kind, lines: [], action: '' }) as PendingNotification
const CATEGORIES = [{ key: 'system', label: '系统问题', description: '', default: true }]
const pendingValue = (x: PendingNotification, k: Parameters<typeof pendingSortValue>[1]) => pendingSortValue(x, k, CATEGORIES)

const FLOWS = [flowOf(1, '齿轮工坊', '账号 1', 300, 2, ['pe', 'pc'], 900), flowOf(2, '', '账号 2', 900, 1, ['pe'], 0), flowOf(3, '方块家具', '账号 1', 100, 9, ['pc'], 1200)]
const COMPONENTS = [componentOf(1, '齿轮工坊'), componentOf(2, '方块家具'), componentOf(3, '星辉矿业', true), componentOf(4, '')]
const NET = new Map([
  [1, 300],
  [2, 900],
])

describe('总览、流水', () => {
  test('总览的组件净钻石：净钻石、订单、名字（没有名字的是作品 ID）、上次拉取（没拉过的在最后）', () => {
    assert.deepEqual(sortRows(FLOWS, desc('net'), overviewFlowSortValue, (r) => r.component_id).map((r) => r.component_id), [2, 1, 3])
    assert.deepEqual(sortRows(FLOWS, desc('orders'), overviewFlowSortValue, (r) => r.component_id).map((r) => r.component_id), [3, 1, 2])
    assert.deepEqual(sortRows(FLOWS, asc('name'), overviewFlowSortValue, (r) => r.component_id).map((r) => r.component_id), [2, 1, 3])
    assert.deepEqual(sortRows(FLOWS, asc('synced'), overviewFlowSortValue, (r) => r.component_id).map((r) => r.component_id), [1, 3, 2])
    assert.equal(overviewFlowSortValue(nth(FLOWS, 0), 'platform'), 'PE PC')
  })
  test('流水表：账号、平台、占比（同净钻石）', () => {
    const flowRows: FlowRow[] = FLOWS.map((r) => ({ flow: r, platforms: r.platforms, totals: r.totals }))
    assert.deepEqual(sortRows(flowRows, asc('account'), flowSortValue, (r) => r.flow.component_id).map((r) => r.flow.component_id), [1, 3, 2])
    assert.deepEqual(sortRows(flowRows, asc('platform'), flowSortValue, (r) => r.flow.component_id).map((r) => r.flow.component_id), [3, 2, 1])
    assert.deepEqual(sortRows(flowRows, desc('share'), flowSortValue).map((r) => r.flow.component_id), [2, 1, 3])
  })
})

describe('打款、年终结算', () => {
  test('结余降序（超付的负数在后）；上次打款没打过的、下次打款不提醒的是空值', () => {
    const balances = [balanceOf(1, '成员甲', 300, '2026-11-08', '2026-12-08', 30), balanceOf(2, '成员乙', -50, '', '', 30), balanceOf(3, '成员丙', 900, '2026-10-01', '2026-12-31', null)]
    assert.deepEqual(sortRows(balances, desc('balance'), balanceSortValue).map((b) => b.name), ['成员丙', '成员甲', '成员乙'])
    assert.deepEqual(sortRows(balances, desc('last'), balanceSortValue).map((b) => b.name), ['成员甲', '成员丙', '成员乙'])
    assert.deepEqual(sortRows(balances, asc('next'), balanceSortValue).map((b) => b.name), ['成员甲', '成员乙', '成员丙'])
  })
  test('年终结算：状态待付的在前，没有往来的是空值', () => {
    const rows = [yearRowOf(1, 100, 100), yearRowOf(2, 0, 0), yearRowOf(3, 100, 300), yearRowOf(4, 500, 100)]
    assert.deepEqual(sortRows(rows, asc('status'), settlementSortValue).map((r) => r.member_id), [4, 3, 1, 2])
    assert.deepEqual(sortRows(rows, desc('surplus'), settlementSortValue).map((r) => r.member_id), [4, 1, 2, 3])
  })
})

describe('成员', () => {
  test('成员表：状态已启用的在前；打款周期不提醒的在最后；结余由页面算好传进来', () => {
    const members = [memberOf(1, '成员甲', false, 30), memberOf(2, '成员乙', true, null), memberOf(3, '成员丙', true, 7)]
    const none = { balance: null, shared: null }
    assert.deepEqual(sortRows(members, asc('status'), (x, k) => memberSortValue(x, k, none), (x) => x.id).map((x) => x.id), [2, 3, 1])
    assert.deepEqual(sortRows(members, asc('cycle'), (x, k) => memberSortValue(x, k, none), (x) => x.id).map((x) => x.id), [3, 1, 2])
    const owed = new Map([
      [1, 50],
      [2, -10],
      [3, 900],
    ])
    assert.deepEqual(sortRows(members, desc('balance'), (x, k) => memberSortValue(x, k, { balance: owed.get(x.id) ?? null, shared: null })).map((x) => x.id), [3, 1, 2])
    assert.equal(memberColumns({ balance: false, shared: false, accounts: false }).balance, undefined)
  })
  test('成员详情：有份的组件按比例（只是负责人的在最后）；各结算期按年月、按未付、按状态', () => {
    const shares = [memberShareOf(1, 3000, '2026-01-01'), memberShareOf(2, null, null), memberShareOf(3, 5000, '2026-06-01')]
    assert.deepEqual(sortRows(shares, desc('ratio'), memberComponentSortValue).map((s) => s.component_id), [3, 1, 2])
    assert.deepEqual(sortRows(shares, desc('from'), memberComponentSortValue).map((s) => s.component_id), [3, 1, 2])
    const periods = [memberPeriodOf(1, 2025, 12, 100, 100), memberPeriodOf(2, 2026, 2, 300, 0), memberPeriodOf(3, 2026, 1, 200, 50)]
    assert.deepEqual(sortRows(periods, desc('period'), memberPeriodSortValue).map((p) => p.period_id), [2, 3, 1])
    assert.deepEqual(sortRows(periods, desc('unpaid'), memberPeriodSortValue).map((p) => p.period_id), [2, 3, 1])
    assert.deepEqual(sortRows(periods, asc('status'), memberPeriodSortValue).map((p) => p.period_id), [2, 3, 1])
  })
})

describe('组件', () => {
  test('列表：名称、净钻石（全部跳过拉取的、看不到的在最后；看得到全部时没有流水的是 0）', () => {
    assert.deepEqual(sortRows(COMPONENTS, asc('name'), (c, k) => listSortValue(c, k, NET, true), (c) => c.id).map((c) => c.id), [4, 1, 2, 3])
    assert.deepEqual(sortRows(COMPONENTS, desc('net'), (c, k) => listSortValue(c, k, NET, true), (c) => c.id).map((c) => c.id), [2, 1, 4, 3])
    assert.equal(listSortValue(nth(COMPONENTS, 3), 'net', NET, false), null)
    assert.deepEqual(listColumns(false), { name: 'asc' })
    // 没点之前仍是 sortForList 的先后
    assert.deepEqual(sortForList(COMPONENTS, NET).map((c) => c.id), [2, 1, 4, 3])
  })
  test('分成比例的历史：生效日、设置的时刻、已计算的期数', () => {
    const sets = [shareSetOf(1, '2026-01-01', 30), shareSetOf(2, '2026-06-01', 10)]
    assert.deepEqual(sortRows(sets, desc('from'), (s, k) => shareHistorySortValue(s, k, undefined)).map((s) => s.id), [2, 1])
    assert.deepEqual(sortRows(sets, desc('created'), (s, k) => shareHistorySortValue(s, k, undefined)).map((s) => s.id), [1, 2])
    assert.deepEqual(sortRows(sets, desc('calculated'), (s, k) => shareHistorySortValue(s, k, usageOf(s.id === 1 ? 5 : 2))).map((s) => s.id), [1, 2])
    assert.equal(shareHistorySortValue(nth(sets, 0), 'calculated', undefined), null)
  })
})

describe('上传、设置 · 工具', () => {
  test('提交：编号降序是默认；作品名没填的在最后；状态退回、失败的在前', () => {
    const submissions = [submissionOf(3, '', 'draft', 100), submissionOf(7, '星空观测台', 'returned', 50), submissionOf(5, '齿轮工坊', 'sent', 300)]
    assert.deepEqual(sortRows(submissions, desc('id'), uploadSortValue, (x) => x.id).map((x) => x.id), [7, 5, 3])
    assert.deepEqual(sortRows(submissions, asc('title'), uploadSortValue, (x) => x.id).map((x) => x.id), [5, 7, 3])
    assert.deepEqual(sortRows(submissions, asc('state'), uploadSortValue, (x) => x.id).map((x) => x.id), [7, 3, 5])
    assert.deepEqual(sortRows(submissions, desc('updated'), uploadSortValue, (x) => x.id).map((x) => x.id), [5, 3, 7])
  })
  test('访问令牌：最近使用（没用过的在最后）、状态有效的在前；窄表没有「建于」', () => {
    const tokens = [tokenOf(1, 'revoked', 500), tokenOf(2, 'active', null), tokenOf(3, 'expired', 900)]
    assert.deepEqual(sortRows(tokens, desc('used'), tokenSortValue, (x) => x.id).map((x) => x.id), [3, 1, 2])
    assert.deepEqual(sortRows(tokens, asc('status'), tokenSortValue, (x) => x.id).map((x) => x.id), [2, 3, 1])
    assert.equal(tokenSortValue(nth(tokens, 0), 'scopes'), '查看提交')
    assert.equal(tokenColumns(true).created, undefined)
  })
  test('登录会话：最近活动、设备（按显示的名字）', () => {
    const sessions = [sessionOf(1, 100, 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/130.0'), sessionOf(2, 300, 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) Safari/605.1')]
    assert.deepEqual(sortRows(sessions, desc('last'), sessionSortValue).map((x) => x.id), [2, 1])
    assert.equal(sessionSortValue(nth(sessions, 0), 'ip'), null)
    assert.equal(typeof sessionSortValue(nth(sessions, 0), 'device'), 'string')
  })
})

describe('系统', () => {
  test('平台账号：状态待处理的在前、已停用的在后；登录限制多的在前；没登录过的在最后', () => {
    const users = [userOf(1, { is_active: false, last_login_at: 50 }), userOf(2, { must_change_password: true }), userOf(3, { locked: true, throttled_until: NOW + 60, last_login_at: 900 })]
    assert.deepEqual(sortRows(users, asc('status'), userValue, (x) => x.id).map((x) => x.id), [2, 3, 1])
    assert.deepEqual(sortRows(users, desc('limits'), userValue, (x) => x.id).map((x) => x.id), [3, 1, 2])
    assert.deepEqual(sortRows(users, desc('login'), userValue, (x) => x.id).map((x) => x.id), [3, 1, 2])
  })
  test('角色：持有人数、权限项数；没有说明的在最后', () => {
    const roles = [roleOf(1, 2, 9, ''), roleOf(2, 5, 3, '财务'), roleOf(3, 0, 12, '上传')]
    assert.deepEqual(sortRows(roles, desc('holders'), roleSortValue).map((x) => x.id), [2, 1, 3])
    assert.deepEqual(sortRows(roles, desc('permissions'), roleSortValue).map((x) => x.id), [3, 1, 2])
    assert.deepEqual(sortRows(roles, asc('description'), roleSortValue).map((x) => x.id), [2, 3, 1])
  })
  test('拉取状态：连续失败的（次数多的更前）在前；下次拉取暂停的、跳过的是空值；没拉过的上次成功在最后', () => {
    const rows = [stateRowOf(1, {}), stateRowOf(2, { failures: 1, last_success_at: 0 }), stateRowOf(3, { failures: 4 }), stateRowOf(4, { skip_sync: true })]
    assert.deepEqual(sortRows(rows, asc('status'), stateValue).map((r) => r.component_id), [3, 2, 1, 4])
    assert.deepEqual(sortRows(rows, desc('success'), stateValue).map((r) => r.component_id), [1, 3, 4, 2])
    assert.equal(stateValue(nth(rows, 0), 'next'), null)
    assert.equal(stateValue(nth(rows, 3), 'next'), null)
    assert.equal(stateValue(nth(rows, 1), 'next'), NOW + 600)
  })
  test('拉取记录：用时（进行中的算到现在）、结果失败的在前、开始时间', () => {
    const runs = [runOf(1, NOW - 100, NOW - 90, 0), runOf(2, NOW - 50, null, 0), runOf(3, NOW - 300, NOW - 100, 2)]
    assert.deepEqual(sortRows(runs, desc('duration'), runValue).map((r) => r.id), [3, 2, 1])
    assert.equal(nth(sortRows(runs, asc('outcome'), runValue), 0).id, 3)
    assert.deepEqual(sortRows(runs, desc('started'), runValue).map((r) => r.id), [2, 1, 3])
  })
  test('排着的通知：默认预计先发的在前；送达只有推迟的才有', () => {
    const pending = [pendingOf('b', NOW + 60, NOW + 60, 1), pendingOf('a', NOW + 30, NOW + 9000, 3)]
    assert.deepEqual(sortRows(pending, asc('send'), pendingValue).map((x) => x.kind), ['a', 'b'])
    assert.deepEqual(sortRows(pending, desc('count'), pendingValue).map((x) => x.kind), ['a', 'b'])
    assert.equal(pendingValue(nth(pending, 0), 'deliver'), null)
    assert.equal(pendingValue(nth(pending, 0), 'category'), '系统问题')
  })
})
