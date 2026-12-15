import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { AuditItem } from '@/types/admin'

import { auditItems } from '../../fixtures/admin.ts'
import { NOW } from '../../fixtures/now.ts'
import {
  ACTION_FILTERS,
  ACTOR_BADGE,
  CLEARED_VIEW,
  LOCK_ACTIONS,
  LOGIN_ATTEMPT_BADGE,
  SECURITY_FILTERS,
  actionFilterLabel,
  actionLabel,
  actionTone,
  actorOf,
  AUDIT_DEFAULT_SORT,
  auditGroupsByDay,
  auditHref,
  auditQueryOf,
  auditServerOrdered,
  auditSortValue,
  describeDetail,
  detailSummary,
  filterSummary,
  groupByDay,
  ipText,
  isFiltering,
  loginAttemptOf,
  unknownLoginDigest,
  rangeText,
  viaToken,
  readAuditView,
  targetText,
  writeAuditView,
} from './audit-model.ts'

const item = (patch: Partial<AuditItem>): AuditItem => ({
  id: 1,
  user_id: 1,
  username: 'admin',
  user_deleted: false,
  action: 'auth.login',
  target: null,
  detail: null,
  ip: '10.0.0.1',
  created_at: NOW,
  token_id: null,
  token_name: null,
  token_prefix: null,
  ...patch,
})

/** 一条审计详情整理出来的各项：「标签=值」。 */
const values = (action: string, detail: string) => describeDetail(item({ action, detail })).fields.map((f) => `${f.label}=${f.value}`)

/** 审计详情里的一个定价（改价）。 */
const priceJson = (price: number, rank: number) => `{"price_type":"diamond","price":${price},"price_rank":${rank}}`

describe('动作', () => {
  test('推广申请区分发起、继续确认和已核实的受理回执', () => {
    assert.equal(actionLabel('promotions.application_confirmed'), '确认继续申请推广位')
    assert.equal(actionLabel('promotions.application_matched'), '人工核实推广位受理编号')
    assert.equal(targetText(item({ action: 'promotions.application_started', target: 'abc' })), '推广位申请 #abc')
    assert.deepEqual(values('promotions.application_progress', '{"item_id":"4600000000000000001","application_id":"req1","state":"done","attempt":2}'),
      ['进度=已受理', '作品 ID=4600000000000000001', '网易申请号=req1', '提交次数=2 次'])
  })

  test('推广素材的对象是组件，预演规则的对象是网易账号', () => {
    const mat = 'promotions.material_saved'
    const rule = 'promotions.rule_saved'
    assert.equal(targetText(item({ action: mat, target: '81' })), '组件 #81')
    assert.equal(targetText(item({ action: rule, target: '91' })), '网易账号 #91')
    assert.deepEqual(values(mat, '{"mode":"rotate","has_image":true,"account_id":91,"weeks":2,"version":3}'),
      ['网易账号=#91', '版本=3', '参与方式=轮换', '有宣传图=是', '指定周文案=2 份'])
    assert.deepEqual(values(rule, '{"version":1,"weekly_cap":3,"lead_weeks":2,"weekday":7,"run_time":"10:15"}'),
      ['每周上限=3 件', '提前=2 周', '模拟执行日=周日', '北京时间=10:15', '版本=1'])
  })

  test('中文说明；不认识的原样给出', () => {
    assert.equal(actionLabel('admin.user_updated'), '修改账号')
    assert.equal(actionLabel('netease.keepalive_failed'), '网易账号保活检查失败')
    assert.equal(actionLabel('something.new'), 'something.new')
  })

  test('示例数据里的每个动作都有说明', () => {
    for (const a of new Set(auditItems().map((i) => i.action))) assert.notEqual(actionLabel(a), a, a)
  })

  test('失败、被拒、被锁标红，身份确认被锁、发现失效标黄', () => {
    assert.equal(actionTone('auth.login_failed'), 'bad')
    assert.equal(actionTone('settings.netease_account_rejected'), 'bad')
    assert.equal(actionTone('auth.user_locked'), 'bad')
    assert.equal(actionTone('auth.ip_blocked'), 'bad')
    assert.equal(actionTone('auth.device_locked'), 'bad')
    assert.equal(actionTone('auth.reauth_locked'), 'warn')
    assert.equal(actionTone('netease.session_expired'), 'warn')
    assert.equal(actionTone('auth.login'), 'neutral')
  })

  test('锁定类动作都有说明，也都在「登录安全」的快捷筛选里', () => {
    for (const a of LOCK_ACTIONS) {
      assert.notEqual(actionLabel(a), a, a)
      assert.ok(SECURITY_FILTERS.some((f) => f.exact === a), a)
    }
    assert.equal(SECURITY_FILTERS[0]?.exact, 'auth.login_failed')
  })

  test('身份确认（4519a0f 起）：确认、失败的说法；失败标红、在快捷筛选里；按前缀能一起筛出确认、失败和被锁', () => {
    assert.equal(actionLabel('auth.reauth'), '身份确认')
    assert.equal(actionLabel('auth.reauth_failed'), '身份确认失败')
    assert.equal(actionTone('auth.reauth'), 'neutral')
    assert.equal(actionTone('auth.reauth_failed'), 'bad')
    assert.ok(SECURITY_FILTERS.some((f) => f.exact === 'auth.reauth_failed'))
    assert.ok(ACTION_FILTERS.some((o) => o.value === 'auth.reauth'))
    assert.equal(actionLabel('auth.user_throttled'), '登录限速（成功的登录太频繁）')
    // 没有 auth.ip_throttled 这个动作（按来访地址的成功限额已经去掉）
    assert.ok(!LOCK_ACTIONS.includes('auth.ip_throttled'))
    // 身份确认失败没有对象，是本人的操作
    const failed = item({ user_id: 3, username: 'caiwu', action: 'auth.reauth_failed', detail: '{"op":"password_change","reason":"password"}' })
    assert.equal(targetText(failed), null)
    assert.equal(actorOf(failed).kind, 'user')
  })

  test('筛选项：都是前缀，说法清楚；不在选项里的照实说', () => {
    assert.equal(ACTION_FILTERS[0]?.value, '')
    // 「登录」不单列：auth.login 这个前缀会把登录失败也算进去
    assert.ok(!ACTION_FILTERS.some((o) => o.value === 'auth.login'))
    assert.equal(actionFilterLabel('admin.role_'), '角色（新建、修改、删除）')
    assert.equal(actionFilterLabel('auth.login'), '登录（含登录失败）')
    assert.equal(actionFilterLabel('admin.totp_reset'), '重置双因素身份认证')
    assert.equal(actionFilterLabel('auth.logout'), '退出登录（auth.logout）')
    assert.equal(actionFilterLabel('foo.'), '动作以「foo.」开头')
  })
})

describe('筛选条件与地址栏', () => {
  test('读：去掉首尾空白，太长的、不是日期的不要', () => {
    assert.deepEqual(readAuditView(new URLSearchParams('action=admin.&user=%20caiwu%20')), { ...CLEARED_VIEW, action: 'admin.', user: 'caiwu' })
    assert.deepEqual(readAuditView(new URLSearchParams(`user=${'x'.repeat(65)}`)), CLEARED_VIEW)
    assert.deepEqual(
      readAuditView(new URLSearchParams('exact=auth.user_locked&target=Bing&from=2026-12-01&to=2026-12-07')),
      { ...CLEARED_VIEW, exact: 'auth.user_locked', target: 'Bing', from: '2026-12-01', to: '2026-12-07' },
    )
    // 对象可以长一些（组件名之类），但也有上限；日期格式不对的当没填
    assert.equal(readAuditView(new URLSearchParams(`target=${'名'.repeat(200)}`)).target.length, 200)
    assert.equal(readAuditView(new URLSearchParams(`target=${'名'.repeat(201)}`)).target, '')
    assert.deepEqual(readAuditView(new URLSearchParams('from=2026-13-01&to=12-07')), CLEARED_VIEW)
    assert.ok(!isFiltering(readAuditView(new URLSearchParams())))
    assert.ok(isFiltering({ ...CLEARED_VIEW, to: '2026-12-07' }))
  })

  test('写：空的不写，别的参数保留；能拼出带条件的地址', () => {
    const next = writeAuditView(new URLSearchParams('x=1'), { action: 'payments.', user: ' system ' })
    assert.equal(next.toString(), 'x=1&action=payments.&user=system')
    assert.equal(writeAuditView(next, { user: '' }).toString(), 'x=1&action=payments.')
    assert.equal(auditHref({ exact: 'auth.login_failed', target: 'bing' }), '/system/audit?exact=auth.login_failed&target=bing')
    assert.equal(auditHref({}), '/system/audit')
  })

  test('查询条件：时间段按北京日期，到结束那天的第二天 0 点为止；写反了对调', () => {
    // 2026-12-01 00:00 北京时间 = 1796054400
    const q = auditQueryOf({ ...CLEARED_VIEW, exact: 'auth.user_locked', target: 'bing', from: '2026-12-01', to: '2026-12-07' })
    assert.deepEqual(q, { action: '', exact_action: 'auth.user_locked', username: '', target: 'bing', from: 1_796_054_400, to: 1_796_054_400 + 7 * 86_400 })
    const swapped = auditQueryOf({ ...CLEARED_VIEW, from: '2026-12-07', to: '2026-12-01' })
    assert.deepEqual([swapped.from, swapped.to], [q.from, q.to])
    const open = auditQueryOf({ ...CLEARED_VIEW, from: '2026-12-07' })
    assert.deepEqual([open.from, open.to], [1_796_054_400 + 6 * 86_400, undefined])
  })

  test('条件的说法', () => {
    assert.equal(rangeText({ from: '2026-12-01', to: '2026-12-07' }), '2026-12-01 至 2026-12-07')
    assert.equal(rangeText({ from: '2026-12-07', to: '2026-12-07' }), '2026-12-07 这一天')
    assert.equal(rangeText({ from: '2026-12-01', to: '' }), '2026-12-01 起')
    assert.equal(rangeText({ from: '', to: '2026-12-07' }), '到 2026-12-07 为止')
    assert.equal(rangeText({ from: '', to: '' }), '')
    assert.equal(
      filterSummary({ ...CLEARED_VIEW, exact: 'auth.user_locked', target: 'bing', from: '2026-12-07', to: '2026-12-07' }),
      '动作「账号被锁定（陌生设备登录失败太多）」、对象 bing、2026-12-07 这一天',
    )
  })
})

describe('操作人、来源、对象', () => {
  test('人、系统、命令行、不存在的用户名分得开', () => {
    assert.deepEqual(actorOf(item({ user_id: null, username: 'system' })), { kind: 'system', name: '系统', note: '平台自己做的（定时任务、网易账号保活）' })
    assert.equal(actorOf(item({ user_id: null, username: 'cli' })).kind, 'cli')
    const unknown = actorOf(item({ user_id: null, username: 'root', action: 'auth.login_failed' }))
    assert.deepEqual([unknown.kind, unknown.name], ['unknown', 'root'])
    assert.match(unknown.note ?? '', /没有这个账号/)
    // 叫 system 的真账号（有 id）仍然是人
    assert.equal(actorOf(item({ user_id: 9, username: 'system' })).kind, 'user')
    assert.equal(actorOf(item({}), new Map([[1, '管理员']])).note, '管理员')
  })

  test('登录限次自动锁定没有操作人；登录失败记的是被试的账号，不一定是本人；格式不对的用户名没记原文', () => {
    const lock = actorOf(item({ user_id: null, username: null, action: 'auth.user_locked' }))
    assert.deepEqual([lock.kind, lock.name], ['throttle', '登录限次'])
    // 身份确认被锁是他自己的操作（服务端记了操作人）
    assert.equal(actorOf(item({ user_id: 3, username: 'caiwu', action: 'auth.reauth_locked' })).kind, 'user')
    const tried = actorOf(item({ user_id: 5, username: 'bing', action: 'auth.login_failed' }), new Map([[5, '成员丙']]))
    assert.deepEqual([tried.kind, tried.note], ['user', '用这个账号名登录失败，不一定是「成员丙」本人在试'])
    const malformed = actorOf(item({ user_id: null, username: null, action: 'auth.login_failed' }))
    assert.deepEqual([malformed.kind, malformed.name], ['visitor', '—'])
  })

  test('新写法的登录失败（没有操作人）：操作人一栏只有「—」和「未登录」徽标；对上了账号的是用户名，没对上的是「~」加摘要', () => {
    const base = { user_id: null, username: null, action: 'auth.login_failed', ip: '198.51.100.77' } as const
    const account = item({ ...base, target: 'bing', detail: '{"user_id":"5"}' })
    assert.deepEqual(actorOf(account), { kind: 'visitor', name: '—', note: null })
    assert.equal(ACTOR_BADGE.visitor, '未登录')
    assert.equal(loginAttemptOf(account), 'account')
    assert.equal(targetText(account), 'bing')
    // 没对上账号（7fb6b4a 起）：对象是「~」加 12 位十六进制的摘要，详情里没有 user_id
    const unknown = item({ ...base, target: '~3f9a1c07b2d4', detail: null })
    assert.equal(loginAttemptOf(unknown), 'unknown')
    assert.equal(LOGIN_ATTEMPT_BADGE.unknown, '无此账号')
    assert.equal(unknownLoginDigest(unknown.target), '~3f9a1c07b2d4')
    // 按对象筛选用的就是这串摘要
    assert.equal(auditHref({ exact: 'auth.login_failed', target: '~3f9a1c07b2d4' }), '/system/audit?exact=auth.login_failed&target=%7E3f9a1c07b2d4')
    // 迁移 0002 抹掉原文的旧记录：只剩「~」，没有可显示的摘要；更早的、对象为空的也算没对上账号
    const scrubbed = item({ ...base, target: '~', detail: null })
    assert.deepEqual([loginAttemptOf(scrubbed), unknownLoginDigest(scrubbed.target), targetText(scrubbed)], ['unknown', null, null])
    assert.equal(loginAttemptOf(item({ ...base, target: null, detail: null })), 'unknown')
    // 摘要的样子不对（不是 12 位十六进制）的不当摘要
    assert.equal(unknownLoginDigest('~xyz'), null)
    assert.equal(unknownLoginDigest('bing'), null)
    // 旧写法（操作人是被试的账号）照原来显示
    const old = item({ user_id: 5, username: 'bing', action: 'auth.login_failed', target: 'bing' })
    assert.equal(actorOf(old).kind, 'user')
    assert.deepEqual(values('auth.login_failed', '{"user_id":"5"}')[0], '对上的账号=#5（这个账号存在）')
  })

  test('锁定的对象：账号或来访地址', () => {
    assert.equal(targetText(item({ action: 'auth.user_locked', target: 'bing' })), '账号 bing')
    assert.equal(targetText(item({ action: 'auth.reauth_locked', target: 'caiwu' })), '账号 caiwu')
    assert.equal(targetText(item({ action: 'auth.ip_blocked', target: '203.0.113.50' })), '来访地址 203.0.113.50')
  })

  test('来访 IP', () => {
    assert.equal(ipText('server'), '服务器自身')
    assert.equal(ipText('cli'), '服务器（命令行）')
    assert.equal(ipText(null), '—')
    assert.equal(ipText('203.0.113.7'), '203.0.113.7')
  })

  test('对象随动作说成人话', () => {
    const t = (action: string, target: string, detail: string | null = null) => targetText(item({ action, target, detail }), { components: new Map([[2, '田园厨房']]) })
    assert.equal(t('admin.user_updated', 'ding'), '账号 ding')
    assert.equal(t('admin.role_deleted', 'review'), '角色 review')
    assert.equal(t('auth.session_revoked', '35'), '会话 #35')
    assert.equal(t('items.updated', '2'), '组件「田园厨房」（#2）')
    assert.equal(t('items.updated', '9'), '组件 #9')
    assert.equal(t('income.calculated', '3', '{"period":"2026-11"}'), '结算期 2026-11（#3）')
    assert.equal(t('income.period_created', '2026-11'), '结算期 2026-11')
    // 网易结算单：对象是「账号编号/平台/月份」，账号名取详情里的
    assert.equal(t('income.statement_changed', '3/pe/2026-11', '{"account_label":"账号 3"}'), '网易结算单 2026-11（账号 3 · 手机版）')
    assert.equal(t('income.statement_changed', '1/pc/2026-10'), '网易结算单 2026-10（网易账号 #1 · 电脑版）')
    assert.equal(t('income.statement_changed', '奇怪的'), '网易结算单 奇怪的')
    assert.equal(t('payments.created', '成员甲'), '成员 成员甲')
    assert.equal(t('netease.session_expired', '账号 2'), '网易账号 账号 2')
    assert.equal(targetText(item({ target: null })), null)
  })
})

describe('网易结算单、收益预估的设定', () => {
  test('动作认得：系统记的金额变动、改设定', () => {
    assert.equal(actionLabel('income.statement_changed'), '网易结算单金额变动')
    assert.equal(actionLabel('income.estimate_settings_updated'), '修改收益预估设定')
    assert.match(actionFilterLabel('income.'), /网易结算单/)
  })

  test('金额变动的详情：变了的项说成中文、排在前面（摘要里先看到它）', () => {
    const view = describeDetail(
      item({
        action: 'income.statement_changed',
        detail: '{"account_id":3,"account_label":"账号 3","fields":["tax","available_income","data_month"],"month":"2026-11","netease_id":"abc","platform":"pe"}',
      }),
    )
    assert.deepEqual(
      view.fields.map((f) => `${f.label}=${f.value}`),
      ['变了的项=税、可结算、月份', '网易编号=abc', '网易账号=#3', '账号名称=账号 3', '月份=2026-11', '平台=手机版'],
    )
    assert.equal(detailSummary(view), '变了的项：税、可结算、月份 · 网易编号：abc · 另 4 项')
  })

  test('改设定的详情：时间窗、费率（null 是自动）', () => {
    assert.deepEqual(values('income.estimate_settings_updated', '{"eco_rate_ppm":352500,"window":"natural"}'), ['生态费率=35.25%', '结算单月份对应=自然月'])
    assert.deepEqual(values('income.estimate_settings_updated', '{"eco_rate_ppm":null}'), ['生态费率=自动'])
    assert.deepEqual(values('income.estimate_settings_updated', '{"eco_rate_ppm":300000}'), ['生态费率=30%'])
  })
})

describe('详情', () => {
  const lookups = { roles: new Map([[2, '财务'], [3, '成员']]), members: new Map([[1, '成员甲']]), components: new Map([[1, '齿轮工坊']]) }

  test('账号的改动：角色、成员、组件说成名字，停用说成停用', () => {
    const view = describeDetail(item({ action: 'admin.user_updated', detail: '{"member_id":null,"role_ids":[2,3],"component_ids":[1,7],"is_active":false}' }), lookups)
    assert.deepEqual(
      view.fields.map((f) => `${f.label}=${f.value}`),
      ['绑定的成员=不绑定', '角色=财务 #2、成员 #3', '授权组件=齿轮工坊、组件 #7（已删除）', '状态=停用'],
    )
    assert.equal(view.pretty?.split('\n')[0], '{')
    assert.equal(view.raw, '{"member_id":null,"role_ids":[2,3],"component_ids":[1,7],"is_active":false}')
    // 给自己绑定成员：带 self
    const self = describeDetail(item({ action: 'admin.user_updated', detail: '{"member_id":1,"self":true}' }), lookups)
    assert.deepEqual(self.fields.map((f) => `${f.label}=${f.value}`), ['绑定的成员=成员甲', '本人操作=是'])
  })

  test('团队信息：名称「原名称 → 新名称」（原来没设过写（未设置）），图标「宽×高，大小」', () => {
    const named = describeDetail(item({ action: 'settings.brand_updated', detail: '{"from":"","to":"北斗工作室"}' }))
    assert.deepEqual(named.fields, [{ key: 'name', label: '团队名称', value: '（未设置） → 北斗工作室' }])
    const renamed = describeDetail(item({ action: 'settings.brand_updated', detail: '{"from":"北斗工作室","to":"北斗"}' }))
    assert.equal(renamed.fields[0]?.value, '北斗工作室 → 北斗')
    const icon = describeDetail(item({ action: 'settings.brand_icon_updated', detail: '{"width":512,"height":512,"bytes":23552,"version":"3f2a9c01b7de"}' }))
    assert.deepEqual(icon.fields, [
      { key: 'icon', label: '图标', value: '512×512，23 KB' },
      { key: 'version', label: '版本', value: '3f2a9c01b7de' },
    ])
    const removed = describeDetail(item({ action: 'settings.brand_icon_removed', detail: '{"version":"3f2a9c01b7de"}' }))
    assert.deepEqual(removed.fields, [{ key: 'version', label: '去掉的版本', value: '3f2a9c01b7de' }])
    assert.equal(describeDetail(item({ action: 'settings.brand_icon_removed', detail: '{"version":"default"}' })).fields[0]?.value, '（默认图标）')
    // 键不对（后端改了）：照通用的逐个列
    assert.deepEqual(describeDetail(item({ action: 'settings.brand_icon_updated', detail: '{"w":1}' })).fields, [{ key: 'w', label: 'w', value: '1' }])
    assert.equal(actionLabel('settings.brand_updated'), '修改团队名称')
    // 主色：默认、预设的名字、自定义的颜色
    const accent = (from: string, to: string) =>
      describeDetail(item({ action: 'settings.brand_accent_updated', detail: JSON.stringify({ from, to }) })).fields
    assert.deepEqual(accent('', '#b04aa6'), [{ key: 'accent', label: '主色', value: '默认 → 粉' }])
    assert.equal(accent('#b04aa6', '#123abc')[0]?.value, '粉 → #123abc')
    assert.equal(accent('#123abc', '')[0]?.value, '#123abc → 默认')
    assert.equal(actionLabel('settings.brand_accent_updated'), '修改主色')
  })

  test('角色的写法、钱、比例、时间', () => {
    const role = describeDetail(item({ action: 'admin.role_created', detail: '{"nodes":["-income.manage","income.*"]}' }))
    assert.deepEqual(role.fields, [{ key: 'nodes', label: '权限写法', value: '-income.manage、income.*' }])
    const pay = describeDetail(item({ action: 'payments.created', detail: '{"amount_fen":309566,"post_tax_fen":null,"member_id":1}' }), lookups)
    assert.deepEqual(pay.fields.map((f) => f.value), ['¥ 3,095.66', '不填', '成员甲'])
    const ratios = describeDetail(item({ action: 'items.ratios_set', detail: '{"ratios":[{"member_id":1,"ratio_bps":6000},{"member_id":2,"ratio_bps":4000}]}' }), lookups)
    assert.equal(ratios.fields[0]?.value, '成员甲 60.0%、成员 #2（已删除） 40.0%')
    // 没有名单（没权限读）时只写编号
    assert.equal(describeDetail(item({ action: 'admin.user_updated', detail: '{"role_ids":[9]}' })).fields[0]?.value, '角色 #9')
    const ev = describeDetail(item({ action: 'netease.auto_relogin', detail: `{"kind":"auto_relogin","at":${NOW}}` }))
    assert.deepEqual(ev.fields.map((f) => f.value), ['自动重新登录成功', '2026-12-07 13:10'])
  })

  test('作品操作：上架、预约上架、取消预约、删除作品的种类名；删除只记输入的作品名有几个字、预约记时刻', () => {
    assert.deepEqual(
      ['online', 'appoint_online', 'cancel_appoint', 'delete'].map((k) => values('works.operation_result', `{"kind":"${k}"}`)[0]),
      ['操作=上架', '操作=预约上架', '操作=取消预约', '操作=删除作品'],
    )
    assert.ok(values('works.operation_started', '{"kind":"delete","confirm_name_runes":10}').includes('输入的作品名=10 个字'))
    assert.ok(values('works.operation_started', '{"kind":"appoint_online","appoint_time":"2026-12-12 20:00:00"}').includes('预约时刻（北京时间）=2026-12-12 20:00:00'))
  })

  test('作品操作：自测、取消自测、改价的种类名；自测记下选的方式', () => {
    assert.deepEqual(
      ['self_test', 'cancel_self_test', 'change_price'].map((k) => values('works.operation_result', `{"kind":"${k}"}`)[0]),
      ['操作=自测', '操作=取消自测', '操作=改价'],
    )
    assert.ok(values('works.operation_started', '{"kind":"self_test","pass_check":true}').includes('自测方式=免机审自测'))
    assert.ok(values('works.operation_started', '{"kind":"self_test","pass_check":false}').includes('自测方式=机审自测'))
  })

  test('作品操作：改价记下要改成的、写之前与读到的钻石数和档位；副包已从主包摘下', () => {
    assert.deepEqual(values('works.operation_result', `{"price_new":${priceJson(600, 1)},"price_before":${priceJson(300, 0)},"price_after":${priceJson(600, 1)}}`), [
      '要改成=600 钻（档位 1）',
      '写之前=300 钻（档位 0）',
      '读到的定价=600 钻（档位 1）',
    ])
    assert.deepEqual(values('works.operation_started', '{"price_type_recorded":"diamond","price_recorded":330}'), ['平台记的定价方式=钻石', '平台记的价格=330 钻'])
    // 改价的那几条先列种类和定价（列表里的摘要就是这两项）
    assert.deepEqual(values('works.operation_result', `{"from":"writing","to":"done","kind":"change_price","price_after":${priceJson(600, 1)},"price_before":${priceJson(300, 0)},"price_new":${priceJson(600, 1)}}`).slice(0, 4), [
      '操作=改价',
      '要改成=600 钻（档位 1）',
      '写之前=300 钻（档位 0）',
      '读到的定价=600 钻（档位 1）',
    ])
    assert.equal(actionLabel('works.operation_detached'), '副包已从主包摘下（删除前读到）')
    assert.deepEqual(
      values('works.operation_detached', '{"listing_id":291,"item_id":"4620358102665120029","master_item_id":"4620358102664791375","how":"not_in_list","seen_by":"delete","delete_operation":30,"master_slaves":2}'),
      ['读到=主包名单里已经没有它', '主包=4620358102664791375', '上架项=#291', '作品 ID=4620358102665120029', '看到于=删除作品', '那次删除=作品操作 #30', '主包名单=2 项'],
    )
    assert.deepEqual(values('works.operation_detached', '{"how":"master_gone","seen_by":"delete_check"}'), ['读到=主包已在网易删除', '看到于=删除前读主包'])
    assert.equal(targetText({ action: 'works.operation_detached', target: '23', detail: null, user_id: 1 }), '作品操作 #23')
  })

  test('作品操作里少了的副包：missing_count 是个数，missing 是编号后 4 位和在不在作品列表里；旧的个数照写', () => {
    assert.deepEqual(values('works.operation_result', '{"missing_count":2,"missing":[{"item_id":"0902","in_list":true},{"item_id":"0016","in_list":false}]}'), [
      '少了几个副包=2 个',
      '少了的副包=…0902、…0016（不在作品列表里）',
    ])
    assert.deepEqual(values('works.operation_checked', '{"missing_count":0,"missing":[]}'), ['少了几个副包=0 个', '少了的副包=无'])
    assert.deepEqual(values('works.operation_result', '{"missing":1}'), ['少了的副包=1 个'])
  })

  test('登录与锁定的详情：锁到几点、退出几处、作废几个浏览器、清掉几条、失败原因', () => {
    assert.deepEqual(values('auth.user_locked', `{"until":${NOW + 7 * 60}}`), ['锁到=2026-12-07 13:17'])
    assert.deepEqual(values('admin.sessions_revoked', '{"count":2,"devices":1}'), ['退出的登录=2 处', '作废的已识别浏览器=1 个'])
    assert.deepEqual(values('admin.user_unlocked', '{"cleared":6}'), ['清掉的失败记录=6 条'])
    // 裁决流水争议：裁决、平台、每一天前后的订单数
    assert.deepEqual(
      values('flow.disputes_resolved', '{"decision":"accept","platform":"pe","days":[{"day":"2026-11-01","before":{"order_count":10},"after":{"order_count":7}}]}'),
      ['裁决=采用上游的', '平台=手机版', '日子=2026-11-01 10→7 单'],
    )
    // 裁决之前库里没有这一天（相邻日不可信）
    assert.deepEqual(
      values('flow.disputes_resolved', '{"decision":"accept","days":[{"day":"2026-11-21","stored_missing":true,"before":{"order_count":0},"after":{"order_count":2}}]}'),
      ['裁决=采用上游的', '日子=2026-11-21 库里没有→2 单'],
    )
    // 确认是同一个网易账号：接受的网易身份（网易没给编号时为空字符串）
    assert.deepEqual(values('settings.netease_same_account_confirmed', '{"account_id":2,"via":"login","user_id":"8821004"}'), ['网易账号=#2', '途径=邮箱密码登录', '网易身份=8821004'])
    assert.deepEqual(values('settings.netease_same_account_confirmed', '{"user_id":""}'), ['网易身份=网易没给编号'])
    assert.deepEqual(values('auth.login', '{"second_factor":"totp","device":"recognized"}'), [
      '认证方式=动态验证码',
      '浏览器=已识别的浏览器（以前在这里登录成功过）',
    ])
    assert.deepEqual(values('auth.login_failed', '{"reason":"recovery"}'), ['原因=密码对了，恢复码不对或者用过了'])
    assert.match(values('auth.login_failed', '{"reason":"malformed_username"}')[0] ?? '', /把密码填进了用户名框/)
    assert.deepEqual(values('auth.login_failed', '{"user_id":"7","reason":"code_missing"}'), [
      '对上的账号=#7（这个账号存在）',
      '原因=密码对了，一直没填动态验证码（到了上限之后按失败记）',
    ])
    assert.deepEqual(values('auth.login_failed', '{"reason":"code_reused"}'), ['原因=密码对了，动态验证码是刚用过的（到了上限之后按失败记）'])
    assert.deepEqual(values('auth.login_failed', '{"reason":"too_frequent"}'), ['原因=密码对了，成功登录太频繁（到了上限之后按失败记）'])
  })

  test('身份确认失败的详情：在做什么、错的是哪一样（同一个 reason 在登录失败里说法不同）', () => {
    assert.deepEqual(values('auth.reauth_failed', '{"op":"reauth","reason":"totp"}'), ['操作=身份确认（管理操作之前）', '原因=动态验证码不对'])
    assert.deepEqual(values('auth.reauth_failed', '{"op":"password_change","reason":"password"}'), ['操作=修改自己的密码', '原因=密码不对'])
    assert.deepEqual(values('auth.reauth_failed', '{"op":"recovery_codes","reason":"recovery"}'), ['操作=重新生成恢复码', '原因=恢复码不对或者用过了'])
    assert.deepEqual(values('auth.reauth_failed', '{"op":"totp_setup","reason":"password"}')[0], '操作=设置双因素身份认证')
    // 不认识的值原样给出
    assert.deepEqual(values('auth.reauth_failed', '{"op":"later_op","reason":"other"}'), ['操作=later_op', '原因=other'])
  })

  test('不认识的字段原样显示；不是 JSON 的详情给原文', () => {
    assert.deepEqual(describeDetail(item({ detail: '{"weird":{"a":1}}' })).fields, [{ key: 'weird', label: 'weird', value: '{"a":1}' }])
    const broken = describeDetail(item({ detail: 'not json' }))
    assert.deepEqual([broken.fields.length, broken.pretty, broken.raw], [0, 'not json', 'not json'])
    assert.deepEqual(describeDetail(item({ detail: null })), { fields: [], pretty: null, raw: null })
  })

  test('摘要：前两个字段，其余计数', () => {
    const view = describeDetail(item({ action: 'admin.user_created', detail: '{"role_ids":[2],"nodes":[],"member_id":null,"component_ids":[]}' }), lookups)
    assert.equal(detailSummary(view), '角色：财务 #2 · 单独写法：（无） · 另 2 项')
  })
})

test('按北京日期分组：今天、昨天、更早', () => {
  const groups = groupByDay(auditItems().toReversed(), NOW)
  assert.match(groups[0]?.label ?? '', /^今天 · 12-07/)
  assert.ok(groups.some((g) => g.label.startsWith('昨天')))
  assert.equal(groups.reduce((n, g) => n + g.items.length, 0), auditItems().length)
  assert.ok(auditItems().length >= 40)
})

describe('结算期的扣除项、到账来源、重新计算', () => {
  const members = new Map([
    [1, '成员甲'],
    [2, '成员乙'],
  ])
  const components = new Map([[1, '齿轮工坊']])
  const view = (action: string, detail: unknown) => describeDetail({ action, detail: JSON.stringify(detail) }, { members, components })
  const field = (v: ReturnType<typeof view>, key: string) => v.fields.find((f) => f.key === key)

  test('修改扣除项：新旧两份、版本', () => {
    assert.equal(actionLabel('income.deductions_set'), '修改扣除项')
    const v = view('income.deductions_set', {
      period: '2026-11',
      revision: 2,
      items: [
        { name: '增值税', stage: 'tax', kind: 'percent', value: 600 },
        { name: '宣传', stage: 'cost', kind: 'fixed', value: 20_000, component_id: 1 },
        { name: '服务器', stage: 'cost', kind: 'fixed', value: 12_000, account_id: 1, platform: 'pe' },
      ],
      previous: [],
    })
    assert.equal(field(v, 'items')?.label, '扣除项')
    assert.equal(field(v, 'items')?.value, '增值税 税费 6.0%、宣传 组件成本（齿轮工坊） ¥ 200.00、服务器 共有成本（#1 手机版） ¥ 120.00')
    assert.deepEqual([field(v, 'previous')?.label, field(v, 'previous')?.value, field(v, 'revision')?.value], ['原来的扣除项', '（无）', '2'])
  })

  test('按结算单填到账；整期作废；计算时的扣除、重算前后的差（没有前值的写新增）', () => {
    const bank = view('income.bank_amounts_set', {
      period: '2026-11',
      amount_fen: 100,
      source: 'statement',
      statement_id: 10,
      period_cleared: true,
      cleared_rows: [
        { account_id: 1, platform: 'pe' },
        { account_id: 2, platform: 'pc' },
      ],
    })
    assert.deepEqual(
      ['source', 'statement_id', 'period_cleared', 'cleared_rows'].map((k) => field(bank, k)?.value),
      ['网易结算单', '#10', '作废，整期需重新计算', '#1 手机版、#2 电脑版'],
    )
    const calc = view('income.calculated', {
      deductions: [{ account_id: 1, platform: 'pe', bank_fen: 100_000, tax_fen: 6_000, cost_fen: 1_000, component_cost_fen: 0 }],
      member_changes: [
        { member_id: 1, before_fen: 3_000, after_fen: 2_900, diff_fen: -100 },
        { member_id: 2, after_fen: 500 },
      ],
      previous_missing: [{ account_id: 3, platform: 'pe' }],
    })
    assert.equal(field(calc, 'previous_missing')?.value, '#3 手机版')
    assert.equal(field(calc, 'deductions')?.value, '#1 手机版 税费 ¥ 60.00 · 共有成本 ¥ 10.00')
    assert.equal(field(calc, 'member_changes')?.value, '成员甲 ¥ 30.00 → ¥ 29.00（-¥ 1.00）、成员乙 新增 ¥ 5.00')
  })
})

describe('访问令牌', () => {
  test('经令牌做的：操作人旁写「经令牌 名称（前缀…）」；新动作的显示名与对象', () => {
    assert.equal(viaToken(item({ token_id: 107, token_name: '素材机', token_prefix: 'arris_pat_Mx9Fs3Gj' })), '经令牌 素材机（arris_pat_Mx9Fs3Gj…）')
    assert.equal(viaToken(item({})), null)
    assert.deepEqual(
      ['auth.token_created', 'auth.token_revoked', 'admin.token_revoked', 'auth.tokens_revoked_all'].map(actionLabel),
      ['新建访问令牌', '吊销访问令牌', '吊销账号的访问令牌', '访问令牌全部吊销'],
    )
    assert.equal(targetText(item({ action: 'auth.token_created', target: '107' })), '访问令牌 #107')
    assert.equal(targetText(item({ action: 'auth.tokens_revoked_all', target: 'jia' })), '账号 jia')
    assert.equal(targetText(item({ action: 'admin.token_revoked', target: 'ding' })), '账号 ding')
  })

  test('详情：全部吊销的个数与原因、新建的范围与前缀、强制退出一并吊销的个数', () => {
    assert.deepEqual(values('auth.tokens_revoked_all', JSON.stringify({ count: 2, reason: 'password_reset' })), ['吊销的访问令牌=2 个', '原因=重置密码'])
    assert.deepEqual(values('auth.token_created', JSON.stringify({ name: '素材机', prefix: 'arris_pat_Mx9Fs3Gj', scopes: ['uploads.write', 'income.read'] })), [
      '名称=素材机',
      '令牌=arris_pat_Mx9Fs3Gj…',
      '范围=准备和提交上传、查询流水',
    ])
    assert.deepEqual(values('admin.sessions_revoked', JSON.stringify({ count: 3, tokens: 2 })), ['退出的登录=3 处', '一并吊销的访问令牌=2 个'])
  })
})

describe('审计：排序', () => {
  test('时间倒序照常一页页加载；别的先后要先取回全部', () => {
    assert.equal(auditServerOrdered(null), true)
    assert.equal(auditServerOrdered(AUDIT_DEFAULT_SORT), true)
    assert.equal(auditServerOrdered({ key: 'time', dir: 'asc' }), false)
    assert.equal(auditServerOrdered({ key: 'actor', dir: 'asc' }), false)
    assert.equal(auditServerOrdered({ key: 'action', dir: 'desc' }), false)
  })

  test('按时间排的（不论升降）按天分组；按操作人、动作排的不分组', () => {
    assert.equal(auditGroupsByDay(null), true)
    assert.equal(auditGroupsByDay({ key: 'time' }), true)
    assert.equal(auditGroupsByDay({ key: 'actor' }), false)
    assert.equal(auditGroupsByDay({ key: 'action' }), false)
  })

  test('操作人：账号写用户名，不是账号本人做的写表格里那个标签；动作：中文说法；时间：记录时刻', () => {
    const mine = item({ id: 7, username: 'admin', action: 'auth.login', created_at: 1_765_000_000 })
    assert.equal(auditSortValue(mine, 'actor'), 'admin')
    assert.equal(auditSortValue(mine, 'action'), actionLabel('auth.login'))
    assert.equal(auditSortValue(mine, 'time'), 1_765_000_000)
    const system = item({ user_id: null, username: 'system', action: 'sync.run_finished' })
    assert.equal(auditSortValue(system, 'actor'), ACTOR_BADGE.system)
  })
})
