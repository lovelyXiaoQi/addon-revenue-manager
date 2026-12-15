/*
 * 审计日志页的纯逻辑：动作的中文说明和分类、筛选条件与地址栏的互转、操作人是谁（人、系统、命令行、不存在的用户名）、
 * 来访 IP 的说法、操作对象的说法、详情 JSON 的整理（每个字段说成人话，同时保留原文）、按天分组。
 * 动作和详情的字段来自后端各处写审计的地方（internal/iam、catalog、ledger、flow、api/routes_netease.go、
 * routes_sync.go、cmd/arris/events.go）。
 * node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { AuditItem, AuditQuery } from '@/types/admin'
import type { Day, UnixSeconds } from '@/types/common'

import type { TokenScope } from '@/types/auth'

import { addDays, dayOf, isDay, startOfDay } from '../../lib/bjtime.ts'
import { SCOPE_LABEL, reasonText, tokenLabel } from '../account/token-model.ts'
import { DELETED_ACCOUNT } from '../../lib/deleted.ts'
import { formatBps, formatDateTime, formatDayWithWeekday, formatFen, formatMinutes } from '../../lib/format.ts'
import { accentLabel } from '../../lib/accent.ts'
import { isDefaultIcon } from '../../lib/brand.ts'
import { formatBytes } from '../uploads/upload-model.ts'

/** 与 components/app/status-tag 的 tone 相同（这里不能引用 .tsx）。 */
export type Tone = 'neutral' | 'ok' | 'warn' | 'bad'

// ───────────────────────── 动作 ─────────────────────────

const ACTION_LABELS: Record<string, string> = {
  // 登录与本人
  'auth.login': '登录',
  'auth.login_failed': '登录失败',
  // 登录限次自动锁定（internal/iam 的 recordLocks：每次锁定只记一行「开始锁定」，详情里 until 是锁到什么时候）
  'auth.user_locked': '账号被锁定（陌生设备登录失败太多）',
  'auth.ip_blocked': '来访地址被封（登录失败太多）',
  'auth.device_locked': '已识别的浏览器被锁（在它上面登录失败太多）',
  'auth.reauth_locked': '身份确认被锁（改密码、双因素身份认证输错太多）',
  'auth.factor_locked': '身份确认被锁（动态验证码或恢复码输错太多）',
  // 成功的登录太频繁（7fb6b4a 起）：同一账号 10 分钟内成功登录到上限，暂停这个账号的登录
  'auth.user_throttled': '登录限速（成功的登录太频繁）',
  // 身份确认（4519a0f 起）：高危的管理操作之前再输一次密码和动态验证码；再输一次密码的操作（改密码、设置和停用双因素
  // 身份认证、重新生成恢复码、身份确认）输错每次记一行 auth.reauth_failed，详情 op 是哪个操作、reason 错的是哪一样
  'auth.reauth': '身份确认',
  'auth.reauth_failed': '身份确认失败',
  'auth.logout': '退出登录',
  'auth.password_changed': '修改自己的密码',
  'auth.totp_enabled': '启用双因素身份认证',
  'auth.totp_disabled': '停用双因素身份认证',
  'auth.recovery_codes_regenerated': '重新生成恢复码',
  'auth.sessions_revoked': '退出其他地方的登录',
  'auth.session_revoked': '退出某一处登录',
  // 账号与角色
  'admin.user_created': '新建账号',
  'admin.user_updated': '修改账号',
  'admin.password_reset': '重置密码',
  'admin.totp_reset': '重置双因素身份认证',
  'admin.user_unlocked': '解除登录锁定',
  'admin.user_deleted': '删除账号',
  'admin.sessions_revoked': '让账号在所有地方退出登录',
  'admin.role_created': '新建角色',
  'admin.role_updated': '修改角色',
  'admin.role_deleted': '删除角色',
  'auth.token_created': '新建访问令牌',
  'auth.token_revoked': '吊销访问令牌',
  'admin.token_revoked': '吊销账号的访问令牌',
  'auth.tokens_revoked_all': '访问令牌全部吊销',
  'uploads.submission_created': '新建提交',
  'uploads.form_updated': '修改提交的资料',
  'uploads.form_prefilled': '按现状预填资料',
  'uploads.file_added': '上传文件',
  'uploads.file_deleted': '删除文件',
  'uploads.submitted': '提交审批',
  'uploads.withdrawn': '撤回提交',
  'uploads.approved': '审批通过',
  'uploads.returned': '退回提交',
  'uploads.cancelled': '撤销提交',
  'uploads.submission_deleted': '删除提交',
  'uploads.submissions_deleted': '全部删除已撤销的提交',
  'uploads.send_started': '发往网易',
  'uploads.send_file_uploaded': '传文件到网易',
  'uploads.send_committed': '确认写作品',
  'uploads.send_result': '写作品的结果',
  'uploads.send_cancelled': '取消发送',
  'uploads.send_checked': '核对发送结果',
  'uploads.send_resolved': '核对后定结论',
  'uploads.send_queue_confirmed': '确认排队',
  'uploads.sent': '已传到网易',
  'uploads.uncertain_create_resolved': '了结账号名下的未了结的新建',
  'works.operation_started': '发起作品操作',
  'works.operation_result': '作品操作的结果',
  'works.operation_checked': '核对作品操作',
  'works.operation_resolved': '作品操作定结论',
  'works.operation_queue_confirmed': '确认排队（作品操作）',
  'works.operation_detached': '副包已从主包摘下（删除前读到）',
  // 成员与组件
  'members.created': '新建成员',
  'members.updated': '修改成员',
  'members.deleted': '删除成员',
  'items.updated': '修改组件（负责人、拉取间隔、备注）',
  'items.skip_sync_set': '设置跳过拉取',
  'items.ratios_set': '设置分成比例',
  'items.ratios_deleted': '删除一套分成比例',
  // 结算与打款
  'income.period_created': '新建结算期',
  'income.bank_amounts_set': '录入到账金额',
  'income.calculated': '计算分成',
  'income.deductions_set': '修改扣除项',
  'income.period_notes_set': '修改结算期备注',
  // 网易结算单（internal/statements）：读到的结算单金额变了，系统记一行；收益预估的设定（时间窗、手动费率）
  'income.statement_changed': '网易结算单金额变动',
  'income.estimate_settings_updated': '修改收益预估设定',
  'flow.disputes_resolved': '裁决流水争议',
  'payments.created': '记一笔打款',
  'payments.deleted': '删除打款记录',
  // 推广位
  'promotions.material_saved': '保存推广素材',
  'promotions.rule_saved': '修改推广位预演规则',
  'promotions.application_started': '发起单件推广位申请',
  'promotions.application_expedited': '立即申请待执行的推广位',
  'promotions.application_retried': '重新申请未提交的推广位',
  'promotions.application_progress': '更新推广位申请进度',
  'promotions.application_confirmed': '确认继续申请推广位',
  'promotions.application_cancelled': '取消继续申请推广位',
  'promotions.application_resolved': '人工核实推广位未受理',
  'promotions.application_matched': '人工核实推广位受理编号',
  'promotions.schedule_enabled': '授权每周自动申请推广位',
  'promotions.schedule_paused': '暂停自动申请推广位',
  'promotions.slot_skipped': '跳过本时段的推广位申请',
  // 拉取
  'sync.settings_updated': '修改拉取计划',
  'sync.component_synced': '立即拉取一个组件',
  'sync.all_synced': '立即拉取全部',
  'sync.account_synced': '立即拉取一个网易账号',
  'sync.period_synced': '重新拉取一个结算期',
  'sync.listings_refreshed': '刷新作品列表',
  // 网易账号（人做的）
  'settings.netease_account_created': '新建网易账号',
  'settings.netease_account_updated': '修改网易账号（名称、顺序、停用启用）',
  'settings.netease_account_saved': '网易账号登录并保存',
  'settings.netease_account_rejected': '网易账号登录被拒',
  'settings.netease_login': '网易账号重新登录',
  'settings.netease_login_failed': '网易账号重新登录被拒',
  'settings.netease_cookie_updated': '导入网易 Cookie',
  'settings.netease_account_cleared': '清除网易账号的凭据',
  'settings.netease_checked': '检查网易账号的登录状态',
  'settings.netease_connection_updated': '修改网易连接（出口、请求间隔）',
  // 网易账号（系统发现、系统做的）
  'netease.session_expired': '发现网易账号登录失效',
  'netease.auto_relogin': '网易账号自动重新登录',
  'netease.auto_relogin_failed': '网易账号自动重新登录失败',
  'netease.keepalive_failed': '网易账号保活检查失败',
  // 通知（internal/notify 写的）
  'settings.notify_updated': '修改通知设置（安静时段、每日汇总）',
  'settings.notify_channel_created': '新建通知渠道',
  'settings.notify_channel_updated': '修改通知渠道',
  'settings.notify_channel_deleted': '删除通知渠道',
  'settings.notify_channel_tested': '给通知渠道发测试消息',
  'settings.notify_resent': '手动重发通知',
  // 团队信息
  'settings.brand_updated': '修改团队名称',
  'settings.brand_icon_updated': '更换图标',
  'settings.brand_icon_removed': '恢复默认图标',
  'settings.brand_accent_updated': '修改主色',
  // 命令行
  'cli.user_created': '新建账号（命令行）',
  'cli.password_reset': '重置密码（命令行）',
  'cli.totp_reset': '重置双因素身份认证（命令行）',
  'cli.user_unlocked': '解除登录锁定（命令行）',
}

/** 动作的中文说明；不认识的动作原样给出。 */
export function actionLabel(action: string): string {
  return ACTION_LABELS[action] ?? action
}

export function isKnownAction(action: string): boolean {
  return Object.hasOwn(ACTION_LABELS, action)
}

/** 登录限次自动锁定的几种动作（审计页的快捷筛选、操作人的说法都按它认）。 */
export const LOCK_ACTIONS: readonly string[] = [
  'auth.user_locked',
  'auth.ip_blocked',
  'auth.device_locked',
  'auth.reauth_locked',
  'auth.factor_locked',
  'auth.user_throttled',
]

/** 失败、被拒、被锁、发现失效的标出来（文字本身已经说清楚，颜色只是辅助）。 */
export function actionTone(action: string): Tone {
  if (action.endsWith('_failed') || action.endsWith('_rejected')) return 'bad'
  if (action === 'auth.reauth_locked') return 'warn'
  if (LOCK_ACTIONS.includes(action)) return 'bad'
  if (action === 'netease.session_expired') return 'warn'
  return 'neutral'
}

// ───────────────────────── 筛选（后端：动作前缀、动作精确、操作人、对象、时间段，同时满足）─────────────────────────

export type ActionFilterOption = { value: string; label: string; group: string }

/**
 * 动作筛选的选项。后端按前缀匹配，所以每一项都写成前缀，说明里写清楚它包含什么；
 * 「登录」不单列（auth.login 这个前缀也会匹配到登录失败），想看登录失败用单独的一项。
 */
export const ACTION_FILTERS: readonly ActionFilterOption[] = [
  { value: '', label: '全部操作', group: '' },
  { value: 'auth.', label: '登录与本人（全部）', group: '登录与本人' },
  { value: 'auth.login_failed', label: '登录失败', group: '登录与本人' },
  { value: 'auth.reauth', label: '身份确认（确认、失败、密码输错被锁）', group: '登录与本人' },
  { value: 'auth.password_changed', label: '修改自己的密码', group: '登录与本人' },
  { value: 'auth.totp_', label: '启用、停用双因素身份认证', group: '登录与本人' },
  { value: 'auth.session', label: '退出别处的登录', group: '登录与本人' },
  { value: 'auth.token', label: '访问令牌（新建、吊销、全部吊销）', group: '登录与本人' },
  { value: 'admin.', label: '账号与角色（全部）', group: '账号与角色' },
  { value: 'admin.user_created', label: '新建账号', group: '账号与角色' },
  { value: 'admin.user_updated', label: '修改账号（角色、权限、绑定、停用启用）', group: '账号与角色' },
  { value: 'admin.password_reset', label: '重置密码', group: '账号与角色' },
  { value: 'admin.totp_reset', label: '重置双因素身份认证', group: '账号与角色' },
  { value: 'admin.user_unlocked', label: '解除登录锁定', group: '账号与角色' },
  { value: 'admin.user_deleted', label: '删除账号', group: '账号与角色' },
  { value: 'admin.sessions_revoked', label: '让账号在所有地方退出登录', group: '账号与角色' },
  { value: 'admin.token_revoked', label: '吊销账号的访问令牌', group: '账号与角色' },
  { value: 'admin.role_', label: '角色（新建、修改、删除）', group: '账号与角色' },
  { value: 'payments.', label: '打款（记一笔、删除）', group: '钱' },
  { value: 'income.', label: '结算期（新建、到账、扣除项、计算分成、备注、网易结算单、预估设定）', group: '钱' },
  { value: 'flow.', label: '流水争议（裁决）', group: '钱' },
  { value: 'members.', label: '成员（新建、修改、删除）', group: '成员与组件' },
  { value: 'items.', label: '组件与分成比例', group: '成员与组件' },
  { value: 'sync.', label: '拉取（立即拉取、拉取计划、刷新作品列表）', group: '拉取与网易账号' },
  { value: 'settings.netease', label: '网易账号：人做的（登录、导入 Cookie、停用、连接设置……）', group: '拉取与网易账号' },
  { value: 'netease.', label: '网易账号：系统发现的（登录失效、自动重新登录、保活失败）', group: '拉取与网易账号' },
  { value: 'uploads.', label: '上传（提交、审批、撤销、删除、发往网易、未了结的新建）', group: '其他' },
  { value: 'promotions.', label: '推广位（素材、每周授权、申请与核对）', group: '其他' },
  { value: 'works.', label: '作品操作（提审、撤回提审、自测、挂到主包、上架、预约、改价、删除）', group: '其他' },
  { value: 'settings.notify', label: '通知（设置、渠道、测试消息、重发）', group: '其他' },
  { value: 'settings.brand', label: '团队信息（名称、图标）', group: '其他' },
  { value: 'cli.', label: '服务器命令行', group: '其他' },
]

/**
 * 筛选条件的说法（地址栏里不在选项里的前缀也照实说）。后端按前缀匹配，所以「auth.login」也会匹配到「auth.login_failed」：
 * 这种情况把一起匹配到的动作也写出来。
 */
export function actionFilterLabel(value: string): string {
  const option = ACTION_FILTERS.find((o) => o.value === value)
  if (option) return option.label
  if (!isKnownAction(value)) return `动作以「${value}」开头`
  const also = Object.keys(ACTION_LABELS).filter((a) => a !== value && a.startsWith(value))
  return also.length > 0 ? `${actionLabel(value)}（含${also.map(actionLabel).join('、')}）` : `${actionLabel(value)}（${value}）`
}

/**
 * 「登录安全」的快捷筛选：按动作精确筛（这几种动作没有共同的前缀，后端的精确筛选一次只认一个）。
 * 在账号管理页点「他的登录失败记录」「锁定记录」也是这几项，再加上对象（用户名）。
 */
export const SECURITY_FILTERS: readonly { exact: string; label: string }[] = [
  { exact: 'auth.login_failed', label: '登录失败' },
  { exact: 'auth.reauth_failed', label: '身份确认失败' },
  { exact: 'auth.user_locked', label: '账号被锁' },
  { exact: 'auth.ip_blocked', label: '地址被封' },
  { exact: 'auth.device_locked', label: '浏览器被锁' },
  { exact: 'auth.reauth_locked', label: '身份确认被锁' },
  { exact: 'auth.factor_locked', label: '动态验证码被锁' },
  { exact: 'auth.user_throttled', label: '登录限速' },
]

/** 筛选条件的长度上限（后端：动作、操作人超过 64 个字符是 400，对象 200 个）。 */
export const MAX_FILTER_LENGTH = 64
export const MAX_TARGET_LENGTH = 200

export type AuditView = {
  /** 动作前缀；空 = 不筛。 */
  action: string
  /** 动作，精确匹配；空 = 不筛。 */
  exact: string
  /** 操作人（用户名，精确、不区分大小写）；空 = 不筛。 */
  user: string
  /** 操作对象（用户名、角色标识、来访地址……，精确、不区分大小写）；空 = 不筛。 */
  target: string
  /** 时间段（北京日期，两头都含）；空 = 不限。 */
  from: Day | ''
  to: Day | ''
}

/** 清除全部筛选时用。 */
export const CLEARED_VIEW: AuditView = { action: '', exact: '', user: '', target: '', from: '', to: '' }

const clean = (value: string | null, max = MAX_FILTER_LENGTH) => {
  const v = (value ?? '').trim()
  return [...v].length > max ? '' : v
}

const cleanDay = (value: string | null): Day | '' => {
  const v = (value ?? '').trim()
  return isDay(v) ? v : ''
}

const VIEW_KEYS = ['action', 'exact', 'user', 'target', 'from', 'to'] as const

export function readAuditView(params: URLSearchParams): AuditView {
  return {
    action: clean(params.get('action')),
    exact: clean(params.get('exact')),
    user: clean(params.get('user')),
    target: clean(params.get('target'), MAX_TARGET_LENGTH),
    from: cleanDay(params.get('from')),
    to: cleanDay(params.get('to')),
  }
}

/** 写回地址栏，空的不写，别的参数原样保留。 */
export function writeAuditView(prev: URLSearchParams, change: Partial<AuditView>): URLSearchParams {
  const next = new URLSearchParams(prev)
  for (const key of VIEW_KEYS) {
    const value = change[key]
    if (value === undefined) continue
    const v = value.trim()
    if (v === '') next.delete(key)
    else next.set(key, v)
  }
  return next
}

/** 带着筛选条件打开审计页的地址（账号管理页的「他的登录失败记录」之类）。 */
export function auditHref(change: Partial<AuditView>): string {
  const search = writeAuditView(new URLSearchParams(), change).toString()
  return search ? `/system/audit?${search}` : '/system/audit'
}

export const isFiltering = (view: AuditView) => VIEW_KEYS.some((key) => view[key] !== '')

/**
 * 地址栏里的筛选 → 接口的查询条件。时间段按北京日期：从开始那天的 0 点（含）到结束那天的第二天 0 点（不含）；
 * 两头写反了就对调（「12-07 至 12-01」当作「12-01 至 12-07」）。
 */
export function auditQueryOf(view: AuditView): Required<Pick<AuditQuery, 'action' | 'exact_action' | 'username' | 'target'>> &
  Pick<AuditQuery, 'from' | 'to'> {
  let { from, to } = view
  if (from !== '' && to !== '' && from > to) [from, to] = [to, from]
  return {
    action: view.action,
    exact_action: view.exact,
    username: view.user,
    target: view.target,
    from: from === '' ? undefined : startOfDay(from),
    to: to === '' ? undefined : startOfDay(addDays(to, 1)),
  }
}

/** 时间段的说法：「12-01 至 12-07」「12-01 起」「到 12-07 为止」；不限时为空字符串。 */
export function rangeText(view: Pick<AuditView, 'from' | 'to'>): string {
  let { from, to } = view
  if (from !== '' && to !== '' && from > to) [from, to] = [to, from]
  if (from !== '' && to !== '') return from === to ? `${from} 这一天` : `${from} 至 ${to}`
  if (from !== '') return `${from} 起`
  if (to !== '') return `到 ${to} 为止`
  return ''
}

/** 当前筛选条件的一句话（空状态里说「这些条件下一条都没有」）。 */
export function filterSummary(view: AuditView): string {
  const parts: string[] = []
  if (view.exact) parts.push(`动作「${actionLabel(view.exact)}」`)
  if (view.action) parts.push(actionFilterLabel(view.action))
  if (view.user) parts.push(`操作人 ${view.user}`)
  if (view.target) parts.push(`对象 ${view.target}`)
  const range = rangeText(view)
  if (range) parts.push(range)
  return parts.join('、')
}

// ───────────────────────── 操作人、来源、对象 ─────────────────────────

/** 系统任务、命令行的固定写法（internal/audit）。 */
export const SYSTEM_USERNAME = 'system'
export const CLI_USERNAME = 'cli'

export type ActorKind = 'user' | 'system' | 'cli' | 'throttle' | 'visitor' | 'unknown' | 'deleted' | 'unmatched'

export type ActorView = {
  kind: ActorKind
  /** 显示的名字。 */
  name: string
  /** 补充说明。 */
  note: string | null
}

/**
 * 是谁做的：
 * - 系统（用户名 system、没有账号 id）：定时拉取、网易账号的保活和自动重新登录、定期清理；
 * - 命令行（cli）：在服务器上用 arris user ... 做的；
 * - 登录限次（锁定类动作、没有操作人）：失败次数到了上限，服务端自动锁上的；
 * - 登录失败（新写法，7071b9b 起）：没有操作人（还没有人登录，试的人不一定是账号本人），来访地址在 ip，被试的在对象里，
 *   见 loginAttemptOf；
 * - 账号已删除（user_deleted：审计的 user_id 置空，用户名是当时的）；
 * - 没有账号 id 的其他名字：旧写法的登录失败里输入的、不存在的用户名；别的动作是 0027 之前删掉的账号
 *   （「无对应账号」，不说成已删除）；
 * - 其余是平台账号本人。旧写法的登录失败那一行记的是被试的账号，不一定是他本人在试。
 */
export function actorOf(
  item: Pick<AuditItem, 'user_id' | 'username' | 'user_deleted' | 'action' | 'target' | 'detail' | 'ip'>,
  displayNames?: ReadonlyMap<number, string>,
): ActorView {
  const name = item.username ?? ''
  if (item.user_id === null && item.user_deleted) return { kind: 'deleted', name: name || '—', note: null }
  if (item.user_id === null && name === SYSTEM_USERNAME) return { kind: 'system', name: '系统', note: '平台自己做的（定时任务、网易账号保活）' }
  if (item.user_id === null && name === CLI_USERNAME) return { kind: 'cli', name: '命令行', note: '在服务器上用命令行做的' }
  if (item.user_id === null && name === '' && LOCK_ACTIONS.includes(item.action)) {
    return { kind: 'throttle', name: '登录限次', note: '失败次数到了上限，服务端自动锁上的' }
  }
  // 新写法的登录失败：还没有人登录，操作人一栏只放「—」和「未登录」徽标，来访地址在 IP 一栏
  if (item.user_id === null && name === '' && item.action === 'auth.login_failed') return { kind: 'visitor', name: '—', note: null }
  if (item.user_id === null) {
    if (item.action === 'auth.login_failed') return { kind: 'unknown', name, note: '登录时输入的用户名，没有这个账号' }
    if (name !== '') return { kind: 'unmatched', name, note: '没有对应的账号' }
    return { kind: 'unknown', name: '—', note: '没有对应的账号' }
  }
  const display = displayNames?.get(item.user_id)
  if (item.action === 'auth.login_failed') {
    return { kind: 'user', name, note: `用这个账号名登录失败，不一定是${display && display !== name ? `「${display}」` : '他'}本人在试` }
  }
  return { kind: 'user', name, note: display && display !== name ? display : null }
}

/** 不是平台账号本人做的，名字旁边的标签。 */
export const ACTOR_BADGE: Record<Exclude<ActorKind, 'user'>, string> = {
  system: '系统',
  cli: '命令行',
  throttle: '自动锁定',
  visitor: '未登录',
  unknown: '不存在的用户名',
  deleted: DELETED_ACCOUNT,
  unmatched: '无对应账号',
}

/**
 * 登录失败（新写法：没有操作人）试的是什么：
 * - account：详情里带着 user_id，这个账号存在，账号在对象里；
 * - unknown：没对上任何账号。对象是「~」加 12 位十六进制（输入的用户名带服务器密钥的摘要，认不出原文，同一个输入每次一样，
 *   7fb6b4a 起）；迁移 0002 把以前记的原文抹成了单独的「~」，更早的、输入不合格式的对象是空的。
 */
export type LoginAttempt = 'account' | 'unknown'

export function loginAttemptOf(item: Pick<AuditItem, 'target' | 'detail'>): LoginAttempt {
  const target = item.target ?? ''
  return detailUserId(item.detail) !== null && target !== '' && !target.startsWith('~') ? 'account' : 'unknown'
}

/** 登录失败的对象旁边的徽标：没对上账号的才有（对上了账号的不用标）。 */
export const LOGIN_ATTEMPT_BADGE: Record<Exclude<LoginAttempt, 'account'>, string> = {
  unknown: '无此账号',
}

/** 没对上账号的登录失败记下的摘要（「~」加 12 位十六进制），等宽显示、可以按它筛；旧记录只有「~」或为空，返回 null。 */
export function unknownLoginDigest(target: string | null): string | null {
  return target !== null && /^~[0-9a-f]{12}$/i.test(target) ? target : null
}

/** 登录失败的详情里对上的账号 id（后端写成字符串）；没有时为 null。 */
function detailUserId(detail: string | null): string | null {
  const parsed = parseDetail(detail)
  if (!parsed.ok || !isRecord(parsed.value)) return null
  const id = parsed.value.user_id
  if (typeof id === 'string' && /^\d+$/.test(id)) return id
  if (typeof id === 'number' && Number.isSafeInteger(id)) return String(id)
  return null
}

/** 来访 IP 的说法（系统任务记 server、命令行记 cli）。 */
export function ipText(ip: string | null): string {
  if (ip === null || ip === '') return '—'
  if (ip === 'server') return '服务器自身'
  if (ip === 'cli') return '服务器（命令行）'
  return ip
}

export type NameLookups = {
  roles?: ReadonlyMap<number, string>
  members?: ReadonlyMap<number, string>
  components?: ReadonlyMap<number, string>
}

/** 操作对象的说法（target 的含义随动作而变：用户名、角色标识、组件 id、结算期 id、网易账号名称……）。 */
export function targetText(item: Pick<AuditItem, 'action' | 'target' | 'detail' | 'user_id'>, lookups: NameLookups = {}): string | null {
  const { action, target } = item
  if (target === null || target === '') return null
  const [domain] = action.split('.')
  if (action.startsWith('admin.role_')) return `角色 ${target}`
  if (domain === 'admin' || domain === 'cli') return `账号 ${target}`
  if (action === 'auth.session_revoked') return `会话 #${target}`
  // 登录失败：对上了账号的是用户名；没对上的是摘要（unknownLoginDigest），由页面配「无此账号」徽标等宽显示
  if (action === 'auth.login_failed') return target === '~' ? null : target
  if (action === 'auth.ip_blocked') return `来访地址 ${target}`
  // 本人新建、吊销访问令牌：对象是令牌编号；全部吊销：对象是用户名
  if (action === 'auth.token_created' || action === 'auth.token_revoked') return `访问令牌 #${target}`
  if (action === 'auth.tokens_revoked_all') return `账号 ${target}`
  if (LOCK_ACTIONS.includes(action)) return `账号 ${target}`
  if (action === 'promotions.rule_saved' || action.startsWith('promotions.schedule_') || action === 'promotions.slot_skipped') return `网易账号 #${target}`
  if (action.startsWith('promotions.application_')) return `推广位申请 #${target}`
  if (domain === 'items' || action === 'sync.component_synced' || action === 'promotions.material_saved') {
    const id = Number(target)
    const name = Number.isSafeInteger(id) ? lookups.components?.get(id) : undefined
    return name ? `组件「${name}」（#${target}）` : `组件 #${target}`
  }
  if (action === 'income.period_created') return `结算期 ${target}`
  if (action === 'income.statement_changed') return statementTarget(target, item.detail)
  if (domain === 'income' || action === 'sync.period_synced') {
    const period = periodOf(item.detail)
    return period ? `结算期 ${period}（#${target}）` : `结算期 #${target}`
  }
  if (domain === 'members' || domain === 'payments') return `成员 ${target}`
  // 账号名下未了结的新建：对象是那一条的编号
  if (action === 'uploads.uncertain_create_resolved') return `未了结的新建 #${target}`
  // 提交：对象是提交编号（批量删除没有对象）
  if (domain === 'uploads') return `提交 #${target}`
  // 作品操作：对象是操作编号
  if (domain === 'works') return `作品操作 #${target}`
  if (domain === 'settings' || domain === 'netease' || action === 'sync.account_synced' || action === 'sync.listings_refreshed') {
    return `网易账号 ${target}`
  }
  return target
}

/** 网易结算单的对象「3/pe/2026-11」→「网易结算单 2026-11（账号 3 · 手机版）」；账号名取详情里的，没有时写编号。 */
function statementTarget(target: string, detail: string | null): string {
  const m = /^(\d+)\/(pe|pc)\/(\d{4}-\d{2})$/.exec(target)
  if (!m) return `网易结算单 ${target}`
  const parsed = parseDetail(detail)
  const label = parsed.ok && isRecord(parsed.value) && typeof parsed.value.account_label === 'string' ? parsed.value.account_label : `网易账号 #${m[1]}`
  return `网易结算单 ${m[3]}（${label} · ${PLATFORMS[m[2] ?? ''] ?? m[2]}）`
}

function periodOf(detail: string | null): string | null {
  const parsed = parseDetail(detail)
  if (!parsed.ok || !isRecord(parsed.value)) return null
  const period = parsed.value.period
  return typeof period === 'string' ? period : null
}

// ───────────────────────── 详情 ─────────────────────────

type Json = null | boolean | number | string | Json[] | { [key: string]: Json }

const isRecord = (v: unknown): v is Record<string, Json> => typeof v === 'object' && v !== null && !Array.isArray(v)

function parseDetail(detail: string | null): { ok: true; value: Json } | { ok: false } {
  if (detail === null) return { ok: false }
  try {
    return { ok: true, value: JSON.parse(detail) as Json }
  } catch {
    return { ok: false }
  }
}

export type DetailField = { key: string; label: string; value: string }

export type DetailView = {
  /** 每个字段说成人话（顺序与原文一致）；详情不是一个 JSON 对象时为空。 */
  fields: DetailField[]
  /** 原文排好缩进的样子；不是合法 JSON 时是原文本身；没有详情时为 null。 */
  pretty: string | null
  /** 原文（一行）。 */
  raw: string | null
}

const yesNo = (v: Json) => (v === true ? '是' : v === false ? '否' : compactJson(v))
const compactJson = (v: Json) => (typeof v === 'string' ? v : JSON.stringify(v))
const ids = (v: Json): number[] => (Array.isArray(v) ? v.filter((x): x is number => typeof x === 'number') : [])

/** id 说成名字；有名单而名单里没有（例如角色后来删了）写「已删除」，没有名单（没权限读）只写编号。 */
function idName(id: number, names: ReadonlyMap<number, string> | undefined, what: string): string {
  if (!names) return `${what} #${id}`
  return names.get(id) ?? `${what} #${id}（已删除）`
}

function nameList(v: Json, names: ReadonlyMap<number, string> | undefined, what: string, withId = false): string {
  if (!Array.isArray(v)) return compactJson(v)
  if (v.length === 0) return '（无）'
  return ids(v)
    .map((id) => (withId && names?.has(id) ? `${idName(id, names, what)} #${id}` : idName(id, names, what)))
    .join('、')
}

const nameOf = (v: Json, names: ReadonlyMap<number, string> | undefined, what: string, none: string) =>
  v === null ? none : typeof v === 'number' ? idName(v, names, what) : compactJson(v)

const fen = (v: Json, none = '—') => (v === null ? none : typeof v === 'number' ? formatFen(v) : compactJson(v))
const minutes = (v: Json, none: string) => (v === null ? none : typeof v === 'number' ? formatMinutes(v) : compactJson(v))
/** 钟点（北京时间）：8 → 08:00。 */
const clock = (v: Json) => (typeof v === 'number' ? `${String(v).padStart(2, '0')}:00` : compactJson(v))

const PLATFORMS: Record<string, string> = { pe: '手机版', pc: '电脑版' }
/** 登录失败的原因（internal/iam 的 Login、loginFailed）。 */
const LOGIN_FAILURE_REASONS: Record<string, string> = {
  totp: '密码对了，动态验证码不对',
  recovery: '密码对了，恢复码不对或者用过了',
  code_missing: '密码对了，一直没填动态验证码（到了上限之后按失败记）',
  code_reused: '密码对了，动态验证码是刚用过的（到了上限之后按失败记）',
  too_frequent: '密码对了，成功登录太频繁（到了上限之后按失败记）',
  malformed_username: '输入的用户名不合格式（多半是把密码填进了用户名框），原文没有记',
}
/** 身份确认失败时错的是哪一样（internal/iam 的 reauthFailed）。 */
const REAUTH_FAILURE_REASONS: Record<string, string> = {
  password: '密码不对',
  totp: '动态验证码不对',
  recovery: '恢复码不对或者用过了',
}
/** 身份确认失败时在做什么（internal/iam 的 op*）。 */
const REAUTH_OPS: Record<string, string> = {
  password_change: '修改自己的密码',
  totp_setup: '设置双因素身份认证',
  totp_enable: '确认设置双因素身份认证',
  totp_disable: '停用双因素身份认证',
  recovery_codes: '重新生成恢复码',
  reauth: '身份确认（管理操作之前）',
}
const SESSION_STATES: Record<string, string> = { ok: '正常', expired: '已失效', error: '出错', none: '没有凭据' }
const CAPTCHAS: Record<string, string> = { slide: '滑块', click: '点选', smart: '智能' }
const EVENT_KINDS: Record<string, string> = {
  session_expired: '发现登录失效',
  auto_relogin: '自动重新登录成功',
  auto_relogin_failed: '自动重新登录失败',
  keepalive_failed: '保活检查失败',
}
const mapped = (table: Record<string, string>, v: Json) => (typeof v === 'string' ? (table[v] ?? v) : compactJson(v))
/** 网易结算单金额变了的项（internal/statements 的 amountFields，网易回复里的字段名；data_month 是月份变了）。 */
const STATEMENT_FIELDS: Record<string, string> = {
  income: '税前收益',
  tax: '税',
  play_plan_income: '畅玩计划收益',
  incentive_income: '激励收益',
  available_income: '可结算',
  tech_service_fee: '技术服务费',
  total_usage_price: '总消费',
  total_diamond: '总钻石',
  adjust_diamond: '调整钻石',
  data_month: '月份',
}
const WINDOWS: Record<string, string> = { period: '结算期', natural: '自然月' }
/** 百万分之 → 百分数（去掉末尾的 0）：352500 → 35.25%。 */
function ppmPercent(v: Json): string {
  if (typeof v !== 'number' || !Number.isSafeInteger(v)) return compactJson(v)
  const whole = Math.floor(v / 10_000)
  const frac = String(v % 10_000).padStart(4, '0').replace(/0+$/, '')
  return `${whole}${frac ? `.${frac}` : ''}%`
}

type Formatter = { label: string | ((action: string) => string); format: (v: Json, lookups: NameLookups, action: string) => string }

const DISPUTE_DECISIONS: Record<string, string> = { keep: '保留库里的', accept: '采用上游的' }

/** 提交的状态（uploads.* 的 from、to）。 */
const SUBMISSION_STATES: Record<string, string> = {
  draft: '草稿',
  pending: '待审批',
  returned: '已退回',
  approved: '已批准',
  cancelled: '已撤销',
  sending: '发送中',
  sent: '已传到网易',
  failed: '发送失败',
  unknown: '结果不明',
  confirm_queue: '等确认排队',
}
/** 发往网易的阶段、结果、核对的结论、定结论（uploads.send_*）。 */
const SEND_PHASES: Record<string, string> = { uploading: '传文件中', awaiting_commit: '待确认', committing: '写作品中', writing: '写作品中' }
const SEND_RESULTS: Record<string, string> = {
  ok: '成功',
  rejected: '网易拒绝',
  no_login: '网易账号未登录',
  unknown: '结果不明',
  queued: '要排队确认',
  not_sent: '没发出去',
  failed: '准备步骤失败',
}
const SEND_OUTCOMES: Record<string, string> = { created: '作品编号已落库', found: '有写之后新出现的作品', none: '没有新出现的作品', applied: '已生效', not_applied: '没生效', partial: '部分生效' }
const SEND_DECISIONS: Record<string, string> = { sent: '算成功', retry: '再发一次', abandon: '放弃', different_work: '另一件作品', not_created: '没建成', matched: '就是这一件' }
/** 作品操作（works.*）：种类、状态、核对的结论、定结论、网易作品的状态。 */
/** 作品操作的审计里少了的副包：[{item_id: 后 4 位, in_list}] →「…0902、…0016（不在作品列表里）」；旧的记成个数的写「N 个」。 */
function missingText(v: Json): string {
  if (typeof v === 'number') return `${v} 个`
  if (!Array.isArray(v)) return compactJson(v)
  if (v.length === 0) return '无'
  return v
    .map((x) => {
      if (typeof x !== 'object' || x === null || Array.isArray(x) || !('item_id' in x)) return compactJson(x)
      return `…${String(x.item_id)}${x.in_list === false ? '（不在作品列表里）' : ''}`
    })
    .join('、')
}

const WORK_KINDS: Record<string, string> = {
  apply_review: '提审',
  cancel_review: '撤回提审',
  attach_master: '挂到主包',
  online: '上架',
  appoint_online: '预约上架',
  cancel_appoint: '取消预约',
  delete: '删除作品',
  self_test: '自测',
  cancel_self_test: '取消自测',
  change_price: '改价',
}
const WORK_STATES: Record<string, string> = {
  pending: '排队中',
  writing: '发送中',
  done: '已生效',
  rejected: '网易拒绝',
  failed: '没发出',
  unknown: '结果不明',
  queue_confirm: '等确认排队',
  not_done: '没生效',
}
const WORK_OUTCOMES: Record<string, string> = { effective: '生效了', not_effective: '没生效', unclear: '看不出来' }
const WORK_DECISIONS: Record<string, string> = { done: '生效了', not_done: '没生效' }
const NET_STATUSES: Record<string, string> = {
  init: '待提交审核',
  preparing: '审核准备中',
  reviewing: '审核中',
  accept: '审核通过，待上架',
  reject: '审核未通过',
  online: '已上架',
  offline: '已下架',
  self_test: '自测中',
  self_test_prepare: '自测准备中',
  appoint_online: '定时上架',
}
/** 改价的定价 {price_type, price, price_rank} →「600 钻（档位 1）」；免费写「免费」。 */
function priceValue(v: Json): string {
  if (!isRecord(v) || typeof v.price !== 'number') return compactJson(v)
  const rank = typeof v.price_rank === 'number' ? `（档位 ${v.price_rank}）` : ''
  if (v.price_type === 'diamond') return `${v.price} 钻${rank}`
  if (v.price_type === 'free') return '免费'
  return `${compactJson(v.price_type ?? null)} ${v.price}${rank}`
}

/** 副包已从主包摘下（works.operation_detached）：在哪里看到的、读到的是哪一种。 */
const DETACHED_SEEN_BY: Record<string, string> = { delete: '删除作品', delete_check: '删除前读主包' }
const DETACHED_HOW: Record<string, string> = { not_in_list: '主包名单里已经没有它', master_gone: '主包已在网易删除' }

const FILE_ROLES: Record<string, string> = { package: '资源包', image: '宣传图', video: '视频', video_cover: '视频封面', proof: '授权证明', detail_image: '详情插图', pc_image: '电脑版宣传图' }
const SUBMISSION_KINDS: Record<string, string> = { new: '新建', update: '更新' }
/** 撤销提交的原因（删账号时自动撤销的是 user_deleted）。 */
const CANCEL_REASONS: Record<string, string> = { user_deleted: '账号已删除' }
const pieces = (v: Json, unit: string) => (typeof v === 'number' ? `${v} ${unit}` : compactJson(v))

const EGRESS: Record<string, string> = { direct: '直连', relay: '经中转' }

/** 改了的一项 {from, to}：「直连 → 经中转」「2000 → 800 毫秒」。 */
function fromTo(v: Json, word: (x: Json) => string, unit = ''): string {
  if (!isRecord(v) || !('from' in v) || !('to' in v)) return compactJson(v)
  return `${word(v.from ?? null)} → ${word(v.to ?? null)}${unit}`
}

/** 网易的事件（登录失效、自动重新登录失败、保活失败）发生在切换出口之后 10 分钟内（详情的 egress_switched）。 */
export function egressSwitched(item: Pick<AuditItem, 'action' | 'detail'>): boolean {
  if (!item.action.startsWith('netease.')) return false
  const parsed = parseDetail(item.detail)
  return parsed.ok && isRecord(parsed.value) && parsed.value.egress_switched === true
}

/** 裁决流水争议的每一天：「2026-11-01 10→7 单」（裁决前后的订单数）；裁决之前库里没有这一天的写「库里没有→7 单」。 */
function disputeDays(v: Json): string {
  if (!Array.isArray(v)) return compactJson(v)
  const orders = (t: Json | undefined) =>
    t !== null && typeof t === 'object' && !Array.isArray(t) && typeof t.order_count === 'number' ? t.order_count : '?'
  return v
    .map((d) => {
      if (d === null || typeof d !== 'object' || Array.isArray(d)) return compactJson(d)
      return `${typeof d.day === 'string' ? d.day : '?'} ${d.stored_missing === true ? '库里没有' : orders(d.before)}→${orders(d.after)} 单`
    })
    .join('；')
}

const DEDUCTION_STAGES: Record<string, string> = { tax: '税费', cost: '共有成本' }

/** 一份扣除项：「增值税 税费 6%、宣传 组件成本（齿轮工坊）¥ 200.00」。 */
function deductionList(v: Json, l: NameLookups): string {
  if (!Array.isArray(v)) return compactJson(v)
  if (v.length === 0) return '（无）'
  return v
    .map((d) => {
      if (!isRecord(d)) return compactJson(d)
      const stage = d.component_id !== undefined && d.component_id !== null ? '组件成本' : mapped(DEDUCTION_STAGES, d.stage ?? null)
      const value = d.kind === 'percent' && typeof d.value === 'number' ? formatBps(d.value) : fen(d.value ?? null)
      const scope =
        typeof d.component_id === 'number'
          ? `（${nameOf(d.component_id, l.components, '组件', '—')}）`
          : typeof d.account_id === 'number'
            ? `（#${d.account_id} ${mapped(PLATFORMS, d.platform ?? null)}）`
            : ''
      return `${compactJson(d.name ?? null)} ${stage}${scope} ${value}`
    })
    .join('、')
}

/** 计算时各「账号 × 平台」扣了多少：「#1 手机版 税费 ¥ 398.06 · 共有成本 ¥ 150.00」。 */
function deductionRows(v: Json): string {
  if (v === true) return '扣过扣除项（这一行的计算作废）'
  if (!Array.isArray(v)) return compactJson(v)
  return v
    .map((r) => {
      if (!isRecord(r)) return compactJson(r)
      const parts = [`税费 ${fen(r.tax_fen ?? null)}`, `共有成本 ${fen(r.cost_fen ?? null)}`]
      if (typeof r.component_cost_fen === 'number' && r.component_cost_fen > 0) parts.push(`组件成本 ${fen(r.component_cost_fen)}`)
      return `#${compactJson(r.account_id ?? null)} ${mapped(PLATFORMS, r.platform ?? null)} ${parts.join(' · ')}`
    })
    .join('；')
}

/** 一组「账号 × 平台」：「#1 手机版、#2 电脑版」。 */
function rowRefs(v: Json): string {
  if (!Array.isArray(v)) return compactJson(v)
  if (v.length === 0) return '（无）'
  return v.map((r) => (isRecord(r) ? `#${compactJson(r.account_id ?? null)} ${mapped(PLATFORMS, r.platform ?? null)}` : compactJson(r))).join('、')
}

/** 重新计算前后各成员的差：有前值的「成员甲 3,000.00 → 2,900.00（-100.00）」，没有前值的「成员甲 新增 2,900.00」。 */
function memberChanges(v: Json, l: NameLookups): string {
  if (!Array.isArray(v)) return compactJson(v)
  if (v.length === 0) return '（无变化）'
  return v
    .map((m) => {
      if (!isRecord(m)) return compactJson(m)
      const name = nameOf(m.member_id ?? null, l.members, '成员', '—')
      const before = m.before_fen
      if (typeof before !== 'number') return `${name} 新增 ${fen(m.after_fen ?? null)}`
      const diff = typeof m.diff_fen === 'number' ? m.diff_fen : typeof m.after_fen === 'number' ? m.after_fen - before : null
      return `${name} ${fen(before)} → ${fen(m.after_fen ?? null)}${diff === null ? '' : `（${diff > 0 ? '+' : ''}${fen(diff)}）`}`
    })
    .join('、')
}

/** 已知字段的说法；没列的字段原样显示键名和值。 */
const FIELDS: Record<string, Formatter> = {
  // 角色可以删，删掉之后编号可能被新建的角色重新用（roles 表没有 AUTOINCREMENT）：名字后面带上编号，好对照
  role_ids: { label: '角色', format: (v, l) => nameList(v, l.roles, '角色', true) },
  nodes: {
    label: (a) => (a.startsWith('admin.role_') ? '权限写法' : '单独写法'),
    format: (v) => (Array.isArray(v) ? (v.length === 0 ? '（无）' : v.map(compactJson).join('、')) : compactJson(v)),
  },
  member_id: { label: (a) => (a.startsWith('admin.') ? '绑定的成员' : '成员'), format: (v, l, a) => nameOf(v, l.members, '成员', a.startsWith('admin.') ? '不绑定' : '—') },
  component_ids: { label: '授权组件', format: (v, l) => nameList(v, l.components, '组件') },
  display_name: { label: '显示名', format: compactJson },
  is_active: { label: '状态', format: (v) => (v === true ? '启用' : v === false ? '停用' : compactJson(v)) },
  // 修改账号时改的是自己的账号（显示名、绑定的成员）
  self: { label: '本人操作', format: (v) => (v === true ? '是' : compactJson(v)) },
  second_factor: { label: '认证方式', format: (v) => (v === 'totp' ? '动态验证码' : v === 'recovery' ? '恢复码' : compactJson(v)) },
  reason: {
    label: '原因',
    format: (v, _l, a) =>
      a === 'auth.tokens_revoked_all'
        ? reasonText(typeof v === 'string' ? v : null) || compactJson(v)
        : mapped(a === 'auth.reauth_failed' ? REAUTH_FAILURE_REASONS : a.startsWith('uploads.') ? CANCEL_REASONS : LOGIN_FAILURE_REASONS, v),
  },
  op: { label: '操作', format: (v) => mapped(REAUTH_OPS, v) },
  device: { label: '浏览器', format: (v) => (v === 'recognized' ? '已识别的浏览器（以前在这里登录成功过）' : compactJson(v)) },
  until: { label: '锁到', format: (v) => (typeof v === 'number' ? formatDateTime(v) : compactJson(v)) },
  count: {
    label: (a) => (a === 'auth.tokens_revoked_all' ? '吊销的访问令牌' : a === 'uploads.submissions_deleted' ? '删除的提交' : '退出的登录'),
    format: (v, _l, a) => pieces(v, a === 'auth.tokens_revoked_all' ? '个' : a === 'uploads.submissions_deleted' ? '份' : '处'),
  },
  // 访问令牌（auth.token_*、admin.token_revoked；强制退出、停用双因素身份认证、重置双因素身份认证时一并吊销的个数）
  tokens: { label: (a) => (a === 'admin.user_deleted' ? '失效的访问令牌' : '一并吊销的访问令牌'), format: (v) => pieces(v, '个') },
  prefix: { label: '令牌', format: (v) => (typeof v === 'string' ? `${v}…` : compactJson(v)) },
  scopes: { label: '范围', format: (v) => (Array.isArray(v) ? v.map((x) => (typeof x === 'string' ? (SCOPE_LABEL[x as TokenScope] ?? x) : compactJson(x))).join('、') : compactJson(v)) },
  expires_at: { label: '到期', format: (v) => (typeof v === 'number' ? formatDateTime(v) : compactJson(v)) },
  token_id: { label: '访问令牌', format: (v) => (typeof v === 'number' ? `#${v}` : compactJson(v)) },
  devices: { label: '作废的已识别浏览器', format: (v) => pieces(v, '个') },
  // 网易连接（settings.netease_connection_updated）：出口、中转地址、请求间隔；网易事件的 egress_switched
  egress: { label: '出口', format: (v) => fromTo(v, (x) => mapped(EGRESS, x)) },
  relay: { label: '中转', format: compactJson },
  min_interval_ms: { label: '请求间隔', format: (v) => fromTo(v, compactJson, ' 毫秒') },
  egress_switched: { label: '出口刚切换', format: yesNo },
  // 删除账号（admin.user_deleted）：连带没了的
  username: { label: '用户名', format: compactJson },
  roles: { label: '角色', format: (v) => (Array.isArray(v) ? (v.length === 0 ? '（无）' : v.map(compactJson).join('、')) : compactJson(v)) },
  sessions: { label: '失效的会话', format: (v) => pieces(v, '个') },
  qq_bindings: { label: '解除的 QQ 绑定', format: (v) => pieces(v, '个') },
  submissions_cancelled: { label: '撤销的提交', format: (v) => pieces(v, '份') },
  // 删除成员（members.deleted）
  unbound_accounts: { label: '解除绑定的账号', format: (v) => (Array.isArray(v) ? (v.length === 0 ? '（无）' : v.map(compactJson).join('、')) : compactJson(v)) },
  cleared_components: { label: '不再有负责人的组件', format: (v, l) => nameList(v, l.components, '组件') },
  // 删除提交（uploads.submission_deleted 的摘要；批量的 count、ids、all）
  submission_id: { label: '提交', format: (v) => (typeof v === 'number' ? `#${v}` : compactJson(v)) },
  title: { label: '作品名', format: (v) => (v === '' ? '（未填）' : compactJson(v)) },
  item_id: { label: '作品 ID', format: compactJson },
  created_by: { label: '提交人账号', format: (v) => (v === null ? DELETED_ACCOUNT : `#${compactJson(v)}`) },
  creator_name: { label: '提交人', format: (v) => (v === '' || v === null ? DELETED_ACCOUNT : compactJson(v)) },
  ended_at: { label: '撤销于', format: (v) => (typeof v === 'number' ? formatDateTime(v) : compactJson(v)) },
  ids: { label: '编号', format: (v) => (Array.isArray(v) ? v.map((x) => `#${compactJson(x)}`).join('、') : compactJson(v)) },
  all: { label: '范围', format: (v) => (v === true ? '所有人的' : v === false ? '自己建的' : compactJson(v)) },
  cleared: { label: '清掉的失败记录', format: (v) => (typeof v === 'number' ? `${v} 条` : compactJson(v)) },
  decision: {
    label: (a) => (a.startsWith('uploads.') || a.startsWith('works.') ? '结论' : '裁决'),
    format: (v, _l, a) => mapped(a.startsWith('uploads.') ? SEND_DECISIONS : a.startsWith('works.') ? WORK_DECISIONS : DISPUTE_DECISIONS, v),
  },
  days: { label: '日子', format: disputeDays },
  rebind: { label: '方式', format: (v) => (v === true ? '更换身份验证器' : v === false ? '首次设置' : compactJson(v)) },
  name: { label: '名称', format: compactJson },
  payout_cycle_days: { label: '打款提醒', format: (v) => (v === null ? '不提醒' : typeof v === 'number' ? `每 ${v} 天` : compactJson(v)) },
  owner_member_id: { label: '负责人', format: (v, l) => nameOf(v, l.members, '成员', '不指定') },
  sync_interval_minutes: { label: '拉取间隔', format: (v) => minutes(v, '跟随全局') },
  notes: { label: '备注', format: (v) => (v === '' ? '（空）' : compactJson(v)) },
  platform: { label: '平台', format: (v) => mapped(PLATFORMS, v) },
  // 网易结算单、收益预估的设定
  account_label: { label: '账号名称', format: compactJson },
  month: { label: '月份', format: compactJson },
  netease_id: { label: '网易编号', format: compactJson },
  fields: { label: '变了的项', format: (v) => (Array.isArray(v) ? v.map((f) => mapped(STATEMENT_FIELDS, f)).join('、') : compactJson(v)) },
  window: { label: '结算单月份对应', format: (v) => mapped(WINDOWS, v) },
  eco_rate_ppm: { label: '生态费率', format: (v) => (v === null ? '自动' : ppmPercent(v)) },
  skip_sync: { label: '跳过拉取', format: yesNo },
  effective_from: { label: '生效日期', format: compactJson },
  ratios: {
    label: '比例',
    format: (v, l) =>
      Array.isArray(v)
        ? v
            .map((r) => (isRecord(r) ? `${nameOf(r.member_id ?? null, l.members, '成员', '—')} ${typeof r.ratio_bps === 'number' ? formatBps(r.ratio_bps) : '—'}` : compactJson(r)))
            .join('、')
        : compactJson(v),
  },
  note: { label: (a) => (a.startsWith('works.') ? '审核备注' : '说明'), format: compactJson },
  replaced: { label: '替换了同一天的那一套', format: yesNo },
  set_id: { label: '比例编号', format: compactJson },
  start_day: { label: '开始日期', format: compactJson },
  end_day: { label: '结束日期', format: compactJson },
  period: { label: '结算期', format: compactJson },
  account_id: { label: '网易账号', format: (v) => (typeof v === 'number' ? `#${v}` : compactJson(v)) },
  amount_fen: { label: '金额', format: (v) => fen(v, '清除') },
  previous_fen: { label: '原来的金额', format: (v) => fen(v, '没有') },
  calculation_cleared: { label: '原来算好的分成', format: (v) => (v === true ? '作废，要重新计算' : compactJson(v)) },
  period_cleared: { label: '整期的计算', format: (v) => (v === true ? '作废，整期需重新计算' : compactJson(v)) },
  cleared_rows: { label: '作废的行', format: (v) => rowRefs(v) },
  previous_missing: { label: '没有前值的行', format: (v) => rowRefs(v) },
  source: { label: '来源', format: (v) => mapped({ statement: '网易结算单', manual: '手动录入' }, v) },
  statement_id: { label: '结算单', format: (v) => (typeof v === 'number' ? `#${v}` : compactJson(v)) },
  deductions: { label: '扣除', format: (v) => deductionRows(v) },
  items: { label: (a) => (a === 'income.deductions_set' ? '扣除项' : '项目'), format: (v, l) => deductionList(v, l) },
  previous: { label: (a) => (a === 'income.deductions_set' ? '原来的扣除项' : '原来的'), format: (v, l) => deductionList(v, l) },
  revision: { label: '版本', format: compactJson },
  previous_members: {
    label: '重算前各成员应得',
    format: (v, l) =>
      Array.isArray(v)
        ? v.map((m) => (isRecord(m) ? `${nameOf(m.member_id ?? null, l.members, '成员', '—')} ${fen(m.earned_fen ?? null)}` : compactJson(m))).join('、')
        : compactJson(v),
  },
  member_changes: { label: '各成员的变化', format: (v, l) => memberChanges(v, l) },
  rows: { label: '到账行数', format: compactJson },
  distributable_fen: { label: '可分配', format: (v) => fen(v) },
  company_fen: { label: '公账', format: (v) => fen(v) },
  members: {
    label: '各成员应得',
    format: (v, l) =>
      Array.isArray(v)
        ? v.map((m) => (isRecord(m) ? `${nameOf(m.member_id ?? null, l.members, '成员', '—')} ${fen(m.earned_fen ?? null)}` : compactJson(m))).join('、')
        : compactJson(v),
  },
  id: { label: '记录编号', format: compactJson },
  post_tax_fen: { label: '税后金额', format: (v) => fen(v, '不填') },
  payment_date: { label: '打款日期', format: compactJson },
  enabled: { label: '定时拉取', format: (v) => (v === true ? '开' : v === false ? '关' : compactJson(v)) },
  default_interval_minutes: { label: '默认拉取间隔', format: (v) => minutes(v, '—') },
  backfill_days: { label: '每日回补天数', format: (v) => (typeof v === 'number' ? `${v} 天` : compactJson(v)) },
  backfill_hour: { label: '每日回补时刻', format: (v) => (typeof v === 'number' ? `${String(v).padStart(2, '0')}:00` : compactJson(v)) },
  listings_refresh_minutes: { label: '作品列表刷新间隔', format: (v) => minutes(v, '—') },
  from: { label: '从', format: (v, _l, a) => (a.startsWith('uploads.') ? mapped(SUBMISSION_STATES, v) : a.startsWith('works.') ? mapped(WORK_STATES, v) : compactJson(v)) },
  to: { label: '到', format: (v, _l, a) => (a.startsWith('uploads.') ? mapped(SUBMISSION_STATES, v) : a.startsWith('works.') ? mapped(WORK_STATES, v) : compactJson(v)) },
  total: { label: '组件×平台', format: compactJson },
  succeeded: { label: '成功', format: compactJson },
  failed: { label: '失败', format: compactJson },
  errors: { label: '错误', format: (v) => (Array.isArray(v) ? v.map(compactJson).join('；') : compactJson(v)) },
  unavailable: {
    label: '没拉的账号',
    format: (v) =>
      Array.isArray(v)
        ? v.map((u) => (isRecord(u) ? `${compactJson(u.label ?? null)}：${compactJson(u.reason ?? null)}` : compactJson(u))).join('；')
        : compactJson(v),
  },
  aborted: { label: '被中止', format: (v) => (v === true ? '是（服务退出时被打断）' : compactJson(v)) },
  error: { label: '错误', format: compactJson },
  component_id: { label: '组件', format: (v, l) => nameOf(v, l.components, '组件', '—') },
  new_components: { label: '新组件', format: compactJson },
  added: { label: '新上架的平台', format: compactJson },
  updated: { label: '更新', format: compactJson },
  renamed: { label: '改名', format: compactJson },
  // 作品操作（挂到主包）的结果、核对、定结论一致：missing_count 是少了几个，missing 是前 20 项的编号后 4 位和此刻在不在作品列表里
  missing: {
    label: (a) => (a.startsWith('works.') ? '少了的副包' : '看不到了'),
    format: (v, _l, a) => (a.startsWith('works.') ? missingText(v) : compactJson(v)),
  },
  missing_count: { label: '少了几个副包', format: (v) => (typeof v === 'number' ? `${v} 个` : compactJson(v)) },
  residue_dropped: { label: '清掉的残留', format: (v) => (typeof v === 'number' ? `${v} 项` : compactJson(v)) },
  related_changed: { label: '主包或副包变了的', format: (v) => (typeof v === 'number' ? `${v} 项` : compactJson(v)) },
  list_digest: { label: '名单摘要', format: (v) => (typeof v === 'string' ? v.slice(0, 12) : compactJson(v)) },
  lost_acknowledged: { label: '放行以前挂过的副包不在名单里', format: yesNo },
  missing_acknowledged: { label: '知道少了的副包还没挂回', format: yesNo },
  master_item_id: { label: '主包', format: compactJson },
  // 删除作品：发起时输入的作品名有几个字（原文不记）
  confirm_name_runes: { label: '输入的作品名', format: (v) => (typeof v === 'number' ? `${v} 个字` : compactJson(v)) },
  appoint_time: { label: '预约时刻（北京时间）', format: compactJson },
  // 自测：发起时选的方式（false 机审自测、true 免机审自测）
  pass_check: { label: '自测方式', format: (v) => (v === true ? '免机审自测' : v === false ? '机审自测' : compactJson(v)) },
  // 改价：要改成的、写之前读到的、写完（或核对时）读到的定价；发起时平台记的定价
  price_new: { label: '要改成', format: priceValue },
  price_before: { label: '写之前', format: priceValue },
  price_after: { label: '读到的定价', format: priceValue },
  price_type_recorded: { label: '平台记的定价方式', format: (v) => (v === 'diamond' ? '钻石' : v === 'free' ? '免费' : compactJson(v)) },
  price_recorded: { label: '平台记的价格', format: (v) => (typeof v === 'number' ? `${v} 钻` : compactJson(v)) },
  // 副包已从主包摘下：主包此刻的名单有几项、在哪里看到的
  master_slaves: { label: '主包名单', format: (v) => (typeof v === 'number' ? `${v} 项` : compactJson(v)) },
  seen_by: { label: '看到于', format: (v) => mapped(DETACHED_SEEN_BY, v) },
  how: { label: '读到', format: (v) => mapped(DETACHED_HOW, v) },
  delete_operation: { label: '那次删除', format: (v) => (typeof v === 'number' ? `作品操作 #${v}` : compactJson(v)) },
  unseen: { label: '这次没看到', format: compactJson },
  mismatched: { label: '对不上关联', format: compactJson },
  sort_order: { label: '排序号', format: compactJson },
  label: { label: '名称', format: compactJson },
  email: { label: '登录邮箱（已打码）', format: compactJson },
  save_password: { label: '保存密码', format: yesNo },
  captcha: { label: '安全验证种类', format: (v) => mapped(CAPTCHAS, v) },
  ret: { label: '网易返回码', format: compactJson },
  session_state: { label: '登录状态', format: (v) => mapped(SESSION_STATES, v) },
  kind: {
    label: (a) => (a.startsWith('settings.notify') ? '通知的种类' : a.startsWith('uploads.') ? '种类' : a.startsWith('works.') ? '操作' : '事件'),
    format: (v, _l, a) => mapped(a.startsWith('uploads.') ? SUBMISSION_KINDS : a.startsWith('works.') ? WORK_KINDS : EVENT_KINDS, v),
  },
  // 确认是同一个网易账号（settings.netease_same_account_confirmed）：换凭据的途径
  via: { label: '途径', format: (v) => mapped({ login: '邮箱密码登录', cookie: '导入 Cookie' }, v) },
  // 登录失败（新写法）：对上的账号；确认是同一个网易账号：接受的网易身份（网易没给编号时为空字符串）
  user_id: {
    label: (a) => (a === 'settings.netease_same_account_confirmed' ? '网易身份' : '对上的账号'),
    format: (v, _l, a) =>
      a === 'settings.netease_same_account_confirmed' ? (v === '' ? '网易没给编号' : compactJson(v)) : `#${compactJson(v)}（这个账号存在）`,
  },
  // 通知（settings.notify_*）
  channel_id: { label: '通知渠道', format: (v) => (typeof v === 'number' ? `#${v}` : compactJson(v)) },
  channel_ids: { label: '重发的渠道', format: (v) => (Array.isArray(v) ? v.map((x) => `#${compactJson(x)}`).join('、') : compactJson(v)) },
  notification_id: { label: '通知编号', format: compactJson },
  type: { label: '渠道种类', format: compactJson },
  categories: { label: '订的类别', format: (v) => (Array.isArray(v) ? v.map(compactJson).join('、') : compactJson(v)) },
  webhook: { label: 'Webhook 地址（脱敏）', format: compactJson },
  secret_set: { label: '签名密钥', format: (v) => (v === true ? '设了' : v === false ? '没设' : compactJson(v)) },
  secret: { label: '签名密钥', format: (v) => (v === 'changed' ? '换了' : v === 'removed' ? '去掉了' : compactJson(v)) },
  ok: { label: '测试结果', format: (v) => (v === true ? '对方确认收到了' : v === false ? '没发出去' : compactJson(v)) },
  code: { label: '失败代号', format: compactJson },
  quiet_enabled: { label: '安静时段', format: (v) => (v === true ? '开' : v === false ? '关' : compactJson(v)) },
  quiet_from_hour: { label: '安静时段开始', format: (v) => clock(v) },
  quiet_to_hour: { label: '安静时段结束', format: (v) => clock(v) },
  digest_enabled: { label: '每日汇总', format: (v) => (v === true ? '开' : v === false ? '关' : compactJson(v)) },
  digest_hour: { label: '每日汇总时刻', format: (v) => clock(v) },
  message: { label: '说明', format: compactJson },
  at: { label: '时间', format: (v) => (typeof v === 'number' ? formatDateTime(v) : compactJson(v)) },
  // 推广位
  version: { label: '版本', format: compactJson },
  mode: { label: '参与方式', format: (v) => mapped({ priority: '优先', rotate: '轮换', off: '不参与' }, v) },
  has_image: { label: '有宣传图', format: yesNo },
  weeks: { label: '指定周文案', format: (v) => pieces(v, '份') },
  weekly_cap: { label: '每周上限', format: (v) => pieces(v, '件') },
  automatic: { label: '自动申请', format: yesNo },
  grants: { label: '授权素材', format: (v) => Array.isArray(v) ? v.map((g) => isRecord(g) ? '#' + compactJson(g.component_id ?? null) + ' v' + compactJson(g.version ?? null) : compactJson(g)).join('、') : compactJson(v) },
  accept_recent: { label: '允许已核对的近期提示', format: yesNo },
  accept_repeat: { label: '允许固定的同周期提示', format: yesNo },
  end_time: { label: '结束时间', format: compactJson },
  through: { label: '授权截止日', format: compactJson },
  run_at: { label: '计划提交时间', format: (v) => typeof v === 'number' ? formatDateTime(v) : compactJson(v) },
  lead_weeks: { label: '提前', format: (v) => pieces(v, '周') },
  weekday: { label: '模拟执行日', format: (v) => typeof v === 'number' && v >= 1 && v <= 7 && Number.isInteger(v) ? '周' + '一二三四五六日'[v - 1] : compactJson(v) },
  run_time: { label: '北京时间', format: compactJson },
  start_time: { label: '展示周起点', format: (v) => typeof v === 'number' ? formatDateTime(v) : compactJson(v) },
  application_id: { label: '网易申请号', format: (v) => v === '' ? '—' : compactJson(v) },
  retry_of: { label: '上次操作', format: compactJson },
  attempt: { label: '提交次数', format: (v) => pieces(v, '次') },
  state: { label: '进度', format: (v) => mapped({
    checking: '核对条件', uploading: '上传宣传图', submitting: '提交申请', verifying: '回查记录', confirm: '等待二次确认',
    unknown: '结果不明', done: '已受理', failed: '未受理', cancelled: '已取消继续申请',
  }, v) },
  // 发往网易（uploads.send_*、uploads.sent）
  pause_before_commit: { label: '传完文件后停下确认', format: yesNo },
  files: { label: '要传的文件', format: (v) => pieces(v, '个') },
  warnings: { label: '提示', format: (v) => (Array.isArray(v) ? (v.length === 0 ? '（无）' : v.map(compactJson).join('、')) : compactJson(v)) },
  phase: { label: '阶段', format: (v) => mapped(SEND_PHASES, v) },
  result: { label: '结果', format: (v) => mapped(SEND_RESULTS, v) },
  error_code: { label: '代号', format: compactJson },
  http_status: { label: 'HTTP 状态', format: compactJson },
  netease_status: { label: '网易的 status', format: compactJson },
  file_id: { label: '文件', format: (v) => (typeof v === 'number' ? `#${v}` : compactJson(v)) },
  role: { label: '用途', format: (v) => mapped(FILE_ROLES, v) },
  slot: { label: '图位', format: (v) => (v === null ? '—' : compactJson(v)) },
  size: { label: '大小', format: (v) => (typeof v === 'number' ? `${v.toLocaleString('zh-CN')} 字节` : compactJson(v)) },
  file_type: { label: 'file_type', format: compactJson },
  secure: { label: '传到', format: (v) => (v === true ? '私有主机' : v === false ? '公开主机' : compactJson(v)) },
  outcome: { label: (a) => (a.startsWith('works.') ? '核对' : '结论'), format: (v, _l, a) => mapped(a.startsWith('works.') ? WORK_OUTCOMES : SEND_OUTCOMES, v) },
  status: { label: '网易状态', format: (v) => (v === '' ? '（没读到）' : mapped(NET_STATUSES, v)) },
  apply_review_time: { label: '提审时刻', format: (v) => (v === '' ? '—' : compactJson(v)) },
  attempts: { label: '写的次数', format: compactJson },
  queue_length: { label: '排队', format: compactJson },
  found: { label: '新出现的作品', format: (v) => pieces(v, '件') },
  diffs: { label: '不一样的键', format: (v) => pieces(v, '个') },
  version_before: { label: '写之前的版本', format: (v) => (v === '' ? '—' : compactJson(v)) },
  version_now: { label: '现在的版本', format: (v) => (v === '' ? '—' : compactJson(v)) },
  can_retry: { label: '能再发', format: yesNo },
  confirmed_not_on_netease: { label: '已在网页上确认没有建成', format: yesNo },
  confirmed_abandon: { label: '确认放弃', format: yesNo },
  confirmed_different_work: { label: '确认是另一件作品', format: yesNo },
  uncertain_create_id: { label: '未了结的新建', format: (v) => (typeof v === 'number' ? `#${v}` : compactJson(v)) },
  listed: { label: '当时列出的作品', format: (v) => pieces(v, '件') },
  list_complete: { label: '作品列表完整', format: yesNo },
  // 作品操作：核对看不出来、由人在网页上看过之后定结论（记下当时核对读到的）
  confirmed_on_netease_web: { label: '已在网页上看过', format: yesNo },
  check_status: { label: '核对时的网易状态', format: (v) => (v === '' ? '（没读到）' : mapped(NET_STATUSES, v)) },
  check_apply_review_time: { label: '核对时的提审时刻', format: (v) => (v === '' ? '—' : compactJson(v)) },
  check_reason: { label: '核对的说明', format: compactJson },
  checked_at: { label: '核对于', format: (v) => (typeof v === 'number' ? formatDateTime(v) : compactJson(v)) },
  item_name: { label: '作品名', format: compactJson },
  check_missing: { label: '核对时少了的副包', format: (v) => (typeof v === 'number' ? `${v} 个` : compactJson(v)) },
  listing_id: { label: '上架项', format: (v) => (v === null ? '—' : `#${compactJson(v)}`) },
}

/** 把详情整理成一个个字段（说成人话），同时给出排好缩进的原文。 */
/** 这些动作的详情先列哪几项（列表里的摘要只显示前两项）；对象里已经写了的账号、月份排在后面。 */
const FIRST_FIELDS: Record<string, readonly string[]> = {
  'promotions.material_saved': ['account_id', 'version', 'mode', 'has_image', 'weeks'],
  'promotions.rule_saved': ['weekly_cap', 'lead_weeks', 'weekday', 'run_time', 'version'],
  'promotions.schedule_enabled': ['weekly_cap', 'through', 'weekday', 'run_time', 'end_time', 'lead_weeks'],
  'income.statement_changed': ['fields', 'netease_id'],
  'uploads.cancelled': ['reason', 'note'],
  'uploads.submission_deleted': ['title', 'creator_name'],
  'uploads.submissions_deleted': ['count', 'all'],
  'uploads.send_result': ['result', 'error_code'],
  'uploads.send_checked': ['outcome', 'found'],
  'uploads.send_resolved': ['decision', 'item_id'],
  'uploads.uncertain_create_resolved': ['decision', 'item_id'],
  'works.operation_resolved': ['decision', 'confirmed_on_netease_web'],
  'works.operation_detached': ['how', 'master_item_id'],
  'uploads.sent': ['item_id', 'listing_id'],
  'uploads.send_file_uploaded': ['role', 'size'],
  'members.deleted': ['unbound_accounts', 'cleared_components'],
  'admin.user_deleted': ['display_name', 'submissions_cancelled'],
}

/** 改价的作品操作（各个 works.* 动作）先列种类和定价：要改成的、写之前的、读到的。 */
const PRICE_FIRST: readonly string[] = ['kind', 'price_new', 'price_before', 'price_after']

/** 和别的字段说的是同一件事、不必再列的：删账号时自动撤销的提交，说明「账号已删除」就是原因。 */
function redundant(action: string, key: string, detail: Record<string, Json>): boolean {
  return action === 'uploads.cancelled' && key === 'note' && detail.reason === 'user_deleted'
}

/** 团队名称：原来没设过（空字符串）写「（未设置）」。 */
const brandNameText = (v: Json | undefined) => (typeof v === 'string' ? (v === '' ? '（未设置）' : v) : compactJson(v ?? null))

/**
 * 团队信息的几条（internal/brand 写的，详情的键只有这几个）合起来说：改名称「原名称 → 新名称」，换图标「宽×高，大小」和新的版本，
 * 恢复默认写去掉的那一版。别的动作、键不认识时返回 null，照通用的逐个字段列。
 */
function brandFields(action: string, d: Record<string, Json>): DetailField[] | null {
  switch (action) {
    case 'settings.brand_updated':
      return 'from' in d || 'to' in d ? [{ key: 'name', label: '团队名称', value: `${brandNameText(d.from)} → ${brandNameText(d.to)}` }] : null
    case 'settings.brand_icon_updated': {
      const { width, height, bytes, version } = d
      if (typeof width !== 'number' || typeof height !== 'number' || typeof bytes !== 'number') return null
      const fields: DetailField[] = [{ key: 'icon', label: '图标', value: `${width}×${height}，${formatBytes(bytes)}` }]
      if (typeof version === 'string') fields.push({ key: 'version', label: '版本', value: version })
      return fields
    }
    case 'settings.brand_accent_updated':
      return typeof d.from === 'string' && typeof d.to === 'string'
        ? [{ key: 'accent', label: '主色', value: `${accentLabel(d.from)} → ${accentLabel(d.to)}` }]
        : null
    case 'settings.brand_icon_removed':
      return typeof d.version === 'string' ? [{ key: 'version', label: '去掉的版本', value: isDefaultIcon(d.version) ? '（默认图标）' : d.version }] : null
    default:
      return null
  }
}

export function describeDetail(item: Pick<AuditItem, 'action' | 'detail'>, lookups: NameLookups = {}): DetailView {
  if (item.detail === null) return { fields: [], pretty: null, raw: item.detail }
  const parsed = parseDetail(item.detail)
  if (!parsed.ok) return { fields: [], pretty: item.detail, raw: item.detail }
  const pretty = JSON.stringify(parsed.value, null, 2)
  if (!isRecord(parsed.value)) return { fields: [], pretty, raw: item.detail }
  const detail = parsed.value
  const brand = brandFields(item.action, detail)
  if (brand) return { fields: brand, pretty, raw: item.detail }
  const first = item.action.startsWith('promotions.application_') ? ['state', 'item_id', 'start_time', 'account_id', 'application_id']
    : item.action.startsWith('works.') && detail.kind === 'change_price' ? PRICE_FIRST : (FIRST_FIELDS[item.action] ?? [])
  const rank = (key: string) => (first.includes(key) ? first.indexOf(key) : first.length)
  const entries = Object.entries(detail)
    .filter(([key]) => !redundant(item.action, key, detail))
    .toSorted(([a], [b]) => rank(a) - rank(b))
  const fields = entries.map(([key, value]) => {
    const f = FIELDS[key]
    if (!f) return { key, label: key, value: compactJson(value) }
    return { key, label: typeof f.label === 'function' ? f.label(item.action) : f.label, value: f.format(value, lookups, item.action) }
  })
  return { fields, pretty, raw: item.detail }
}

/** 详情里有角色编号时的提醒：名字是按现在的角色列表对照的。 */
export const ROLE_ID_NOTE = '角色名按当前角色列表对照，以编号为准'

/** 列表里那一行的详情摘要：前几个字段，「角色：财务、成员 · 状态：停用」。 */
export function detailSummary(view: DetailView, max = 2): string {
  if (view.fields.length === 0) return view.raw ?? ''
  const shown = view.fields.slice(0, max).map((f) => `${f.label}：${f.value}`)
  const rest = view.fields.length - max
  return rest > 0 ? `${shown.join(' · ')} · 另 ${rest} 项` : shown.join(' · ')
}

// ───────────────────────── 按天分组 ─────────────────────────

export type DayGroup = { day: Day; label: string; items: AuditItem[] }

/** 按北京日期分组（保持新的在前）：今天、昨天、12-05 周六（不是今年的带上年份）。 */
export function groupByDay(items: readonly AuditItem[], now: UnixSeconds): DayGroup[] {
  const today = dayOf(now)
  const yesterday = dayOf(now - 86_400)
  const out: DayGroup[] = []
  for (const item of items) {
    const day = dayOf(item.created_at)
    let group = out.at(-1)
    if (!group || group.day !== day) {
      const label =
        day === today
          ? `今天 · ${formatDayWithWeekday(day)}`
          : day === yesterday
            ? `昨天 · ${formatDayWithWeekday(day)}`
            : day.slice(0, 4) === today.slice(0, 4)
              ? formatDayWithWeekday(day)
              : `${day.slice(0, 4)}-${formatDayWithWeekday(day)}`
      group = { day, label, items: [] }
      out.push(group)
    }
    group.items.push(item)
  }
  return out
}

// ───────────────────────── 排序 ─────────────────────────
/*
 * 接口按时间倒序（记录编号倒序）一页页给。按这个先后看时照常一页页往下加载，按天分组；按别的先后看时先把符合条件的全部取回来
 * 再排（api/queries/admin.ts 的 useAuditEverything，条数太多时不取），排的是全部记录，不是已经加载的那几页。
 */

export type AuditSortKey = 'time' | 'actor' | 'action'

/** 时间第一次点倒序，操作人、动作第一次点升序。 */
export const AUDIT_SORT_COLUMNS = { time: 'desc', actor: 'asc', action: 'asc' } as const

/** 页面默认的先后（就是接口的先后）。 */
export const AUDIT_DEFAULT_SORT = { key: 'time', dir: 'desc' } as const satisfies { key: AuditSortKey; dir: 'asc' | 'desc' }

/** 是不是接口自己的先后（时间倒序）：是的话照常一页页往下加载。 */
export function auditServerOrdered(sort: { key: AuditSortKey; dir: 'asc' | 'desc' } | null): boolean {
  return sort === null || (sort.key === AUDIT_DEFAULT_SORT.key && sort.dir === AUDIT_DEFAULT_SORT.dir)
}

/** 按时间排的（不论升降）照常按天分组；按操作人、动作排的不分组，时间一栏写到日期。 */
export function auditGroupsByDay(sort: { key: AuditSortKey } | null): boolean {
  return sort === null || sort.key === 'time'
}

/**
 * 一条记录在某一列上用来比较的值。操作人：平台账号写用户名，不是账号本人做的写那个标签（系统、命令行、未登录……），
 * 和表格里看到的一致；动作：表格里的中文说法。
 */
export function auditSortValue(item: AuditItem, key: AuditSortKey, displayNames?: ReadonlyMap<number, string>): string | number {
  switch (key) {
    case 'time':
      return item.created_at
    case 'actor': {
      const actor = actorOf(item, displayNames)
      return actor.kind === 'user' ? actor.name : ACTOR_BADGE[actor.kind]
    }
    case 'action':
      return actionLabel(item.action)
  }
}

/** 经访问令牌做的：「经令牌 名称（arris_pat_xxxxxxxx…）」；不是经令牌的为 null。 */
export function viaToken(item: Pick<AuditItem, 'token_name' | 'token_prefix'>): string | null {
  if (item.token_name === null || item.token_prefix === null) return null
  return `经令牌 ${tokenLabel(item.token_name, item.token_prefix)}`
}
