/*
 * 平台账号页的纯逻辑：账号的状态标签、列表的筛选与地址栏、每个操作现在能不能做（为什么不能）、
 * 新建和编辑的表单检查、请求体、改动的说明、保存后的权限和对对方登录的影响、每个危险操作的后果、
 * 服务端错误对应的规则。规则来自 internal/iam（users.go 开头的防提权规则、errors.go 的文案）。
 * node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type {
  AdminRole,
  AdminUser,
  ComponentOption,
  CreateUserInput,
  DeletedUser,
  MemberOption,
  PermissionNodeInfo,
  UserPatch,
} from '@/types/admin'
import type { UnixSeconds } from '@/types/common'

import { formatStamp } from '../../lib/format.ts'
import { coverageGaps, normalizePattern, resolveWith } from '../../lib/perm.ts'
import {
  accountPatterns,
  labelsOf,
  manageProblem,
  patternsOf,
  permissionDiff,
  privilegedKeys,
  type ActorInfo,
} from './roles-model.ts'

/** 与 components/app/status-tag 的 tone 相同（这里不能引用 .tsx）。 */
export type Tone = 'neutral' | 'ok' | 'warn' | 'bad'

/**
 * 最近 24 小时陌生设备登录失败多少次就提醒「可能有人在撞密码」。服务端每 15 分钟内满 5 次就锁、被锁期间的尝试不记，
 * 所以连着锁了两轮（10 次）就不像是本人手滑了。
 */
export const SUSPICIOUS_FAILURES = 10

// ───────────────────────── 状态 ─────────────────────────

export type UserFlag = 'inactive' | 'locked' | 'deviceLocked' | 'attacked' | 'throttled' | 'reauthLocked' | 'mustChange' | 'totpPending'

/** 状态标签的名字和颜色（列表上「留意」那一排、筛选、详情的标题行）。 */
export const USER_FLAGS: Record<UserFlag, { label: string; tone: Tone }> = {
  inactive: { label: '已停用', tone: 'neutral' },
  locked: { label: '已锁定', tone: 'bad' },
  deviceLocked: { label: '已识别设备锁定', tone: 'warn' },
  attacked: { label: '24 小时失败 ≥ 10', tone: 'bad' },
  throttled: { label: '登录限速', tone: 'warn' },
  reauthLocked: { label: '身份确认锁定', tone: 'warn' },
  mustChange: { label: '待改初始密码', tone: 'warn' },
  totpPending: { label: '待设置双因素认证', tone: 'warn' },
}

type FlagFields = Pick<
  AdminUser,
  | 'is_active'
  | 'locked'
  | 'device_locked_until'
  | 'failed_logins_24h'
  | 'throttled_until'
  | 'reauth_locked_until'
  | 'must_change_password'
  | 'totp_required'
  | 'totp_enabled'
>

export function userFlags(u: FlagFields): UserFlag[] {
  const out: UserFlag[] = []
  if (!u.is_active) out.push('inactive')
  if (u.locked) out.push('locked')
  if (u.device_locked_until !== null) out.push('deviceLocked')
  if (u.failed_logins_24h >= SUSPICIOUS_FAILURES) out.push('attacked')
  if (u.throttled_until !== null) out.push('throttled')
  if (u.reauth_locked_until !== null) out.push('reauthLocked')
  if (u.must_change_password) out.push('mustChange')
  if (u.totp_required && !u.totp_enabled) out.push('totpPending')
  return out
}

/** 一项登录限制：哪一种、颜色、到什么时候（列表的「登录限制」一列和详情里各一个标签）。 */
export type LoginLimit = { key: 'locked' | 'deviceLocked' | 'throttled' | 'reauthLocked'; tone: Tone; text: string }

/** 正在生效的登录限制：陌生设备登录锁定、已识别设备锁定、成功登录限速、身份确认锁定，各带到期时刻；没有时为空数组。 */
export function loginLimits(
  u: Pick<AdminUser, 'locked' | 'locked_until' | 'device_locked_until' | 'throttled_until' | 'reauth_locked_until'>,
  now: UnixSeconds,
): LoginLimit[] {
  const at = (ts: UnixSeconds | null) => (ts ? ` 至 ${formatStamp(ts, now)}` : '')
  const out: LoginLimit[] = []
  if (u.locked) out.push({ key: 'locked', tone: 'bad', text: `锁定${at(u.locked_until)}` })
  if (u.device_locked_until !== null) out.push({ key: 'deviceLocked', tone: 'warn', text: `已识别设备锁定${at(u.device_locked_until)}` })
  if (u.throttled_until !== null) out.push({ key: 'throttled', tone: 'warn', text: `限速${at(u.throttled_until)}` })
  if (u.reauth_locked_until !== null) out.push({ key: 'reauthLocked', tone: 'warn', text: `身份确认锁定${at(u.reauth_locked_until)}` })
  return out
}

/** 双因素身份认证那一列。 */
export function totpStatus(u: Pick<AdminUser, 'totp_required' | 'totp_enabled'>): { label: string; tone: Tone } {
  if (u.totp_enabled) return { label: '已启用', tone: 'ok' }
  if (u.totp_required) return { label: '未设置', tone: 'warn' }
  return { label: '未启用', tone: 'neutral' }
}

// ───────────────────────── 列表的筛选（存在地址栏）─────────────────────────

export type UsersShow = 'all' | 'active' | UserFlag

export const SHOW_OPTIONS: readonly { value: UsersShow; label: string }[] = [
  { value: 'all', label: '全部账号' },
  { value: 'active', label: '已启用' },
  ...(['inactive', 'locked', 'deviceLocked', 'attacked', 'throttled', 'reauthLocked', 'mustChange', 'totpPending'] as const).map((f) => ({ value: f, label: USER_FLAGS[f].label })),
]

export type UsersView = {
  /** 搜用户名、显示名、绑定的成员。 */
  q: string
  show: UsersShow
  /** 只看持有这个角色的（从角色页的「在用」链过来）。 */
  role: number | null
}

const isShow = (value: string | null): value is UsersShow => SHOW_OPTIONS.some((o) => o.value === value)

export function readUsersView(params: URLSearchParams): UsersView {
  const show = params.get('show')
  const role = params.get('role')
  const roleId = role !== null && /^\d{1,9}$/.test(role) ? Number(role) : null
  return { q: (params.get('q') ?? '').slice(0, 64), show: isShow(show) ? show : 'all', role: roleId && roleId > 0 ? roleId : null }
}

/** 写回地址栏，默认值（空搜索、全部、不限角色）不写。 */
export function writeUsersView(prev: URLSearchParams, change: Partial<UsersView>): URLSearchParams {
  const next = new URLSearchParams(prev)
  if (change.q !== undefined) {
    if (change.q.trim() === '') next.delete('q')
    else next.set('q', change.q)
  }
  if (change.show !== undefined) {
    if (change.show === 'all') next.delete('show')
    else next.set('show', change.show)
  }
  if (change.role !== undefined) {
    if (change.role === null) next.delete('role')
    else next.set('role', String(change.role))
  }
  return next
}

export function filterUsers(users: readonly AdminUser[], view: UsersView): AdminUser[] {
  const q = view.q.trim().toLowerCase()
  return users.filter((u) => {
    if (q && ![u.username, u.display_name, u.member_name ?? ''].some((s) => s.toLowerCase().includes(q))) return false
    if (view.role !== null && !u.roles.some((r) => r.id === view.role)) return false
    if (view.show === 'all') return true
    if (view.show === 'active') return u.is_active
    return userFlags(u).includes(view.show)
  })
}

export function flagCounts(users: readonly AdminUser[]): Record<UserFlag, number> {
  const out: Record<UserFlag, number> = { inactive: 0, locked: 0, deviceLocked: 0, attacked: 0, throttled: 0, reauthLocked: 0, mustChange: 0, totpPending: 0 }
  for (const u of users) for (const f of userFlags(u)) out[f] += 1
  return out
}

/** 启用的在前，各自按 id（与服务端顺序一致）。 */
export function sortUsers(users: readonly AdminUser[]): AdminUser[] {
  return users.toSorted((a, b) => Number(b.is_active) - Number(a.is_active) || a.id - b.id)
}

/** 拥有全部权限的启用账号（「至少留一个」那条规则数的就是它们）。 */
export function fullAdminIds(users: readonly AdminUser[], registry: readonly PermissionNodeInfo[]): Set<number> {
  const keys = registry.map((n) => n.key)
  return new Set(users.filter((u) => u.is_active && keys.length > 0 && keys.every((k) => u.permissions.includes(k))).map((u) => u.id))
}

// ───────────────────────── 每个操作现在能不能做 ─────────────────────────

export type UserAction = 'edit' | 'resetPassword' | 'resetTotp' | 'unlock' | 'revokeSessions' | 'deactivate' | 'activate' | 'delete'

export type Availability = { ok: true } | { ok: false; reason: string }

const yes: Availability = { ok: true }
const no = (reason: string): Availability => ({ ok: false, reason })

/**
 * 每个操作对这个账号能不能做、不能的话是哪一条事实（服务端的拒绝提前在菜单上标出来，原因一行）：
 * - 管理不了权限比自己多的账号（含授权组件那一条）；
 * - 不能对自己改角色、写法、绑定、授权组件、启用状态，不能重置自己的密码、双因素身份认证和会话，不能给自己解锁（改显示名除外）；
 * - 至少要保留一个拥有全部权限的启用账号。
 * 删除以服务端给的 can_delete、delete_blocker 为准（自己、最后一个全权限账号、管不了），自己、最后一个全权限账号的写法和
 * 别的操作一致，管不了只写「权限不足」；后端还没给这两个键时按上面三条自己判断。
 */
export function userActions(
  target: AdminUser,
  ctx: { actor: ActorInfo; registry: readonly PermissionNodeInfo[]; fullAdmins: ReadonlySet<number> },
): Record<UserAction, Availability> {
  const self = target.id === ctx.actor.id
  const problem = self ? null : manageProblem(target, ctx.actor, ctx.registry)
  const blocked = problem === null ? null : no(problem)
  const notSelf = no('自己的账号')

  const lastAdmin = ctx.fullAdmins.has(target.id) && ctx.fullAdmins.size === 1
  // 解锁解的是登录锁定、已识别设备锁定和身份确认锁定（清掉已结算的失败）；成功登录的限速不归它管
  const lockedOut = target.locked || target.reauth_locked_until !== null || target.device_locked_until !== null
  return {
    edit: blocked ?? yes,
    resetPassword: self ? notSelf : (blocked ?? yes),
    resetTotp: self ? notSelf : (blocked ?? (target.totp_enabled ? yes : no('未启用双因素身份认证'))),
    unlock: self ? notSelf : (blocked ?? (lockedOut ? yes : no('未锁定'))),
    revokeSessions: self
      ? notSelf
      : (blocked ?? (target.active_sessions > 0 || target.known_devices > 0 ? yes : no('无会话和已识别浏览器'))),
    deactivate: self ? notSelf : (blocked ?? (!target.is_active ? no('已停用') : lastAdmin ? no(LAST_ADMIN) : yes)),
    activate: self ? notSelf : (blocked ?? (target.is_active ? no('已启用') : yes)),
    delete: deleteAvailability(target, { self, blocked, lastAdmin, notSelf }),
  }
}

const LAST_ADMIN = '唯一的全权限启用账号'
/** 删除的「管不了」只写短词：差在哪些权限，别的操作那几行已经写了。 */
const NOT_MANAGEABLE: Availability = no('权限不足')

function deleteAvailability(
  target: Pick<AdminUser, 'can_delete' | 'delete_blocker'>,
  local: { self: boolean; blocked: Availability | null; lastAdmin: boolean; notSelf: Availability },
): Availability {
  if (target.can_delete === true) return yes
  switch (target.delete_blocker) {
    case 'self':
      return local.notSelf
    case 'last_admin':
      return no(LAST_ADMIN)
    case 'not_manageable':
      return NOT_MANAGEABLE
  }
  if (target.can_delete === false) return no('不能删除')
  return local.self ? local.notSelf : local.blocked ? NOT_MANAGEABLE : local.lastAdmin ? no(LAST_ADMIN) : yes
}

// ───────────────────────── 新建、编辑的表单 ─────────────────────────

export type UserDraft = {
  /** 只在新建时用（用户名建好后不能改）。 */
  username: string
  display_name: string
  member_id: number | null
  role_ids: number[]
  /** 单独加给账号的写法。 */
  nodes: string[]
  component_ids: number[]
}

export function draftOf(user: AdminUser | null): UserDraft {
  if (!user) return { username: '', display_name: '', member_id: null, role_ids: [], nodes: [], component_ids: [] }
  return {
    username: user.username,
    display_name: user.display_name,
    member_id: user.member_id,
    role_ids: user.roles.map((r) => r.id),
    nodes: [...user.nodes],
    component_ids: [...user.component_ids],
  }
}

export const USERNAME_RE = /^[A-Za-z0-9_.-]{2,32}$/
export const MAX_DISPLAY_NAME = 32
export const MAX_NODES = 64

export type DraftField = 'username' | 'display_name' | 'nodes' | 'member' | 'roles' | 'components'
export type DraftErrors = Partial<Record<DraftField, string>>

/** 表单检查（文案与服务端一致；用户名重名按不区分大小写比较）。 */
export function checkDraft(draft: UserDraft, mode: 'create' | 'edit', usernames: readonly string[], keys: readonly string[]): DraftErrors {
  const errors: DraftErrors = {}
  if (mode === 'create') {
    const username = draft.username.trim()
    if (!USERNAME_RE.test(username)) errors.username = '用户名只能用 2-32 位字母、数字、下划线、点或短横线'
    else if (usernames.some((u) => u.toLowerCase() === username.toLowerCase())) errors.username = '用户名已存在'
  }
  const name = draft.display_name.trim()
  if ([...name].length < 1 || [...name].length > MAX_DISPLAY_NAME) errors.display_name = `显示名应为 1–${MAX_DISPLAY_NAME} 个字符`
  if (draft.nodes.length > MAX_NODES) errors.nodes = `权限节点最多 ${MAX_NODES} 条`
  else {
    for (const raw of draft.nodes) {
      const result = normalizePattern(raw, keys)
      if (!result.ok) {
        errors.nodes = result.error
        break
      }
    }
  }
  return errors
}

function sameSet<T>(a: readonly T[], b: readonly T[]): boolean {
  const sa = new Set(a)
  const sb = new Set(b)
  return sa.size === sb.size && [...sa].every((x) => sb.has(x))
}
const sortedIds = (ids: readonly number[]) => [...new Set(ids)].toSorted((x, y) => x - y)

/** 编辑自己时绑定的成员能怎么改：any 可选可清；unbind 只能清掉（已绑了成员、self_member 是 unbind_only）；locked 不能改。 */
export type SelfMemberMode = 'any' | 'unbind' | 'locked'

/** 按服务端给的 self_member 定（没给、或者是 null 时不能改）。 */
export function selfMemberMode(user: Pick<AdminUser, 'member_id' | 'self_member'>): SelfMemberMode {
  if (user.self_member === 'any') return 'any'
  if (user.self_member === 'unbind_only' && user.member_id !== null) return 'unbind'
  return 'locked'
}

/**
 * 编辑的请求体：只带改了的字段。改自己时只带显示名和绑定的成员（成员按 selfMemberMode：unbind 只带解绑，locked 不带）；
 * 没有「查看全部流水」的人不带授权组件（改它需要这个权限）。什么都没改时返回 null。
 */
export function userPatchOf(user: AdminUser, draft: UserDraft, options: { self: boolean; canGrantComponents: boolean }): UserPatch | null {
  const patch: UserPatch = {}
  const name = draft.display_name.trim()
  if (name !== user.display_name) patch.display_name = name
  if (options.self) {
    const mode = selfMemberMode(user)
    const allowed = mode === 'any' || (mode === 'unbind' && draft.member_id === null)
    if (allowed && draft.member_id !== user.member_id) patch.member_id = draft.member_id
  } else {
    if (draft.member_id !== user.member_id) patch.member_id = draft.member_id
    if (!sameSet(draft.role_ids, user.roles.map((r) => r.id))) patch.role_ids = sortedIds(draft.role_ids)
    const nodes = draft.nodes.map((n) => n.trim())
    if (!sameSet(nodes, user.nodes)) patch.nodes = [...new Set(nodes)].toSorted()
    if (options.canGrantComponents && !sameSet(draft.component_ids, user.component_ids)) patch.component_ids = sortedIds(draft.component_ids)
  }
  return Object.keys(patch).length > 0 ? patch : null
}

/** 新建的请求体（没有「查看全部流水」的人不带授权组件）。 */
export function createInputOf(draft: UserDraft, options: { canGrantComponents: boolean }): CreateUserInput {
  const input: CreateUserInput = {
    username: draft.username.trim(),
    display_name: draft.display_name.trim(),
    member_id: draft.member_id,
    role_ids: sortedIds(draft.role_ids),
    nodes: [...new Set(draft.nodes.map((n) => n.trim()))].toSorted(),
  }
  if (options.canGrantComponents && draft.component_ids.length > 0) input.component_ids = sortedIds(draft.component_ids)
  return input
}

/** 改的是不是「能看到什么、能做什么」：这些要身份确认、先到核对那一步；只改显示名时直接保存。 */
export function touchesAccess(patch: UserPatch): boolean {
  return ['member_id', 'role_ids', 'nodes', 'component_ids', 'is_active'].some((k) => k in patch)
}

// ───────────────────────── 改动的说明（核对那一步）─────────────────────────

export type Lookups = {
  roles: readonly AdminRole[]
  members: readonly MemberOption[] | undefined
  components: readonly ComponentOption[] | undefined
}

export const memberText = (id: number | null, members: readonly MemberOption[] | undefined) =>
  id === null ? '不绑定' : (members?.find((m) => m.id === id)?.name ?? `成员 #${id}`)

export function componentText(id: number, components: readonly ComponentOption[] | undefined): string {
  const c = components?.find((x) => x.id === id)
  if (!c) return `组件 #${id}`
  return `${c.name || c.item_id}（${c.account_label}）`
}

const roleText = (id: number, roles: readonly AdminRole[]) => {
  const role = roles.find((r) => r.id === id)
  return role ? role.display_name : `角色 #${id}`
}

/** 核对里的一行：一个字段从什么变成什么（列表类的字段给出加了哪些、去掉哪些）。 */
export type ChangeRow =
  | { kind: 'value'; label: string; before: string | null; after: string }
  | { kind: 'list'; label: string; added: string[]; removed: string[]; after: string[] }

/** user 为 null 时是新建：列出填了的每一项。 */
export function describeChanges(user: AdminUser | null, draft: UserDraft, lookups: Lookups): ChangeRow[] {
  const rows: ChangeRow[] = []
  const before = draftOf(user)
  if (!user) rows.push({ kind: 'value', label: '用户名', before: null, after: draft.username.trim() })
  const name = draft.display_name.trim()
  if (!user || name !== user.display_name) rows.push({ kind: 'value', label: '显示名', before: user ? user.display_name : null, after: name })
  if (!user || draft.member_id !== before.member_id) {
    rows.push({
      kind: 'value',
      label: '绑定的成员',
      before: user ? memberText(before.member_id, lookups.members) : null,
      after: memberText(draft.member_id, lookups.members),
    })
  }
  const list = (label: string, b: readonly (number | string)[], a: readonly (number | string)[], text: (v: number | string) => string) => {
    const bs = new Set(b)
    const as = new Set(a)
    const added = [...as].filter((v) => !bs.has(v)).map(text)
    const removed = [...bs].filter((v) => !as.has(v)).map(text)
    if (user ? added.length + removed.length > 0 : a.length > 0) rows.push({ kind: 'list', label, added, removed, after: [...as].map(text) })
  }
  list('角色', before.role_ids, draft.role_ids, (v) => roleText(Number(v), lookups.roles))
  list('单独写法', before.nodes, draft.nodes.map((n) => n.trim()), String)
  list('授权组件', before.component_ids, draft.component_ids, (v) => componentText(Number(v), lookups.components))
  return rows
}

// ───────────────────────── 保存后的权限 ─────────────────────────

export type AccessPreview = {
  /** 现在的生效权限（新建时为空）。 */
  before: Set<string>
  /** 保存后的生效权限。 */
  after: Set<string>
  gained: string[]
  lost: string[]
  /** 保存后有特权节点、又还没开双因素身份认证。 */
  needsTotp: boolean
  /** 现在不需要、保存后需要双因素身份认证（而他没开）。 */
  newlyNeedsTotp: boolean
  /** 服务端一定会拒绝的地方（防提权）：保存后有操作人没有的权限，或者 .own 指向别的成员。 */
  problems: string[]
}

export function previewAccess(
  user: AdminUser | null,
  draft: UserDraft,
  roles: readonly AdminRole[],
  registry: readonly PermissionNodeInfo[],
  actor: ActorInfo,
): AccessPreview {
  const keys = registry.map((n) => n.key)
  const privileged = privilegedKeys(registry)
  const before = new Set(user ? resolveWith(patternsOf(accountPatterns(user.roles.map((r) => r.id), user.nodes, roles)), keys) : [])
  const after = resolveWith(patternsOf(accountPatterns(draft.role_ids, draft.nodes, roles)), keys)
  const { gained, lost } = permissionDiff(before, after, keys)
  const totpOn = user?.totp_enabled ?? false
  const needsTotp = !totpOn && [...after].some((k) => privileged.has(k))
  const neededBefore = !totpOn && [...before].some((k) => privileged.has(k))
  const problems: string[] = []
  if (!user || user.id !== actor.id) {
    const gaps = coverageGaps(actor.perms, actor.memberId, after, draft.member_id, keys)
    if (gaps.missing.length > 0) problems.push(`超出你的权限：${labelsOf(registry, gaps.missing)}`)
    if (gaps.ownConflicts.length > 0) problems.push(`指向别的成员：${labelsOf(registry, gaps.ownConflicts)}`)
  }
  return { before, after, gained, lost, needsTotp, newlyNeedsTotp: needsTotp && !neededBefore, problems }
}

/** 授权组件的改动被拦住时那一行（服务端：授权组件需要「查看全部流水」权限）。 */
export const COMPONENT_GRANT_RULE = '需要「查看全部流水」权限'

/**
 * 保存后对他意味着什么，每条是一个事实（核对那一步的标签）：要设置双因素身份认证、特权不生效、本人数据范围换人、
 * 账号停用中、没有任何权限。实际权限的增减另有列表，这里不重复。
 */
export function editConsequences(user: AdminUser | null, draft: UserDraft, preview: AccessPreview, lookups: Lookups): string[] {
  const out: string[] = []
  if (preview.newlyNeedsTotp || (!user && preview.needsTotp)) out.push('需设置双因素身份认证')
  else if (preview.needsTotp) out.push('特权未生效（未设置双因素身份认证）')
  if (user && draft.member_id !== user.member_id && [...preview.after].some((k) => k.endsWith('.own'))) {
    out.push(draft.member_id === null ? '本人数据为空' : `本人数据改看「${memberText(draft.member_id, lookups.members)}」`)
  }
  if (preview.after.size === 0) out.push('无权限')
  if (user && !user.is_active) out.push('账号已停用')
  return out
}

// ───────────────────────── 危险操作的后果 ─────────────────────────

export type ConfirmAction = Exclude<UserAction, 'edit'>

export type ActionPlan = {
  title: string
  /** 一句后果：涉及谁、什么失效、什么保留。 */
  consequence: string
  /** 按钮上的字。 */
  confirm: string
  danger: boolean
}

/** 「2 个会话和 1 个已识别浏览器」：会立刻失效的东西，分开计数；都没有时为空字符串。 */
function revokedText(u: Pick<AdminUser, 'active_sessions' | 'known_devices'>): string {
  const parts: string[] = []
  if (u.active_sessions > 0) parts.push(`${u.active_sessions} 个会话`)
  if (u.known_devices > 0) parts.push(`${u.known_devices} 个已识别浏览器`)
  return parts.join('和 ')
}

/** 有可清的：锁定、已识别设备锁定、身份确认锁定、失败记录（成功登录的限速不清）。 */
const hasCounters = (u: Pick<AdminUser, 'locked' | 'reauth_locked_until' | 'device_locked_until' | 'failed_logins_24h'>) =>
  u.locked || u.reauth_locked_until !== null || u.device_locked_until !== null || u.failed_logins_24h > 0

/**
 * 账号操作的确认：标题写动词和对象，正文一句后果（全站界面规范第 6 节），按钮写实际动作。
 * tokens：这个账号有效的访问令牌个数。重置密码、重置双因素身份认证、强制退出、停用会一并吊销它们，后果里写上（是 0 不写）；
 * 删除的后果里写会话与访问令牌一并失效（有令牌时带个数）、没结束的提交撤销、审计记录保留。
 */
export function actionPlan(action: ConfirmAction, u: AdminUser, tokens = 0): ActionPlan {
  if (action === 'delete') return deletePlan(u, tokens)
  const plan = basePlan(action, u)
  if (tokens <= 0 || !TOKEN_REVOKING.includes(action)) return plan
  return { ...plan, consequence: `${plan.consequence.replace(/。$/, '')}；同时吊销 ${tokens} 个访问令牌。` }
}

/** 会一并吊销全部访问令牌的操作（iam：重置密码、重置双因素身份认证、强制退出、停用账号）。 */
const TOKEN_REVOKING: readonly ConfirmAction[] = ['resetPassword', 'resetTotp', 'revokeSessions', 'deactivate']

function deletePlan(u: AdminUser, tokens: number): ActionPlan {
  const who = `「${u.display_name}」`
  const access = tokens > 0 ? `会话与 ${tokens} 个访问令牌` : '会话与访问令牌'
  return {
    title: `删除${who}`,
    consequence: `${access}一并失效，没结束的提交将被撤销，审计记录保留；删除后不可恢复。`,
    confirm: '删除',
    danger: true,
  }
}

/** 删掉之后的提示：连带没了的个数（非 0 的才写）。 */
export function userDeletedText(result: DeletedUser): string {
  const gone = [
    result.sessions > 0 ? `${result.sessions} 个会话` : '',
    result.devices > 0 ? `${result.devices} 个已识别浏览器` : '',
    result.tokens > 0 ? `${result.tokens} 个访问令牌` : '',
    result.qq_bindings > 0 ? `${result.qq_bindings} 个 QQ 绑定` : '',
  ].filter(Boolean)
  const parts = [`已删除「${result.display_name}」`]
  if (gone.length > 0) parts.push(`${gone.join('、')}失效`)
  if (result.submissions_cancelled > 0) parts.push(`撤销 ${result.submissions_cancelled} 份提交`)
  return parts.join('；')
}

function basePlan(action: Exclude<ConfirmAction, 'delete'>, u: AdminUser): ActionPlan {
  const who = `「${u.display_name}」`
  const revoked = revokedText(u)
  const gone = revoked ? `，${revoked}立即失效` : ''
  switch (action) {
    case 'resetPassword': {
      const extras = [
        hasCounters(u) ? '登录失败计数清除' : '',
        u.throttled_until !== null ? '登录限速保留' : '',
        u.totp_enabled ? '双因素身份认证保留' : '',
      ].filter(Boolean)
      return {
        title: `重置${who}的密码`,
        consequence: `${who}的密码将换成临时密码${gone}${extras.length > 0 ? `；${extras.join('，')}` : ''}。`,
        confirm: '重置密码',
        danger: true,
      }
    }
    case 'resetTotp':
      return {
        title: `重置${who}的双因素身份认证`,
        consequence: `${who}的身份验证器和恢复码将失效${gone}${u.totp_required ? '；下次登录须重新设置' : ''}。`,
        confirm: '重置双因素身份认证',
        danger: true,
      }
    case 'unlock':
      return {
        title: `解锁${who}`,
        consequence: `将清除${who}的登录失败计数${u.failed_logins_24h > 0 ? `（24 小时 ${u.failed_logins_24h} 次）` : ''}，${u.throttled_until !== null ? '登录限速、' : ''}会话和已识别浏览器不受影响。`,
        confirm: '解锁',
        danger: false,
      }
    case 'revokeSessions':
      return { title: `让${who}全部退出`, consequence: `${who}的${revoked ? ` ${revoked}` : '会话'}将立即失效。`, confirm: '全部退出', danger: true }
    case 'deactivate':
      return { title: `停用${who}`, consequence: `${who}将不能登录${gone}。`, confirm: '停用', danger: true }
    case 'activate': {
      const first = u.must_change_password ? '须先改临时密码' : u.totp_required && !u.totp_enabled ? '须先设置双因素身份认证' : ''
      return { title: `启用${who}`, consequence: `${who}可用原密码登录${first ? `，${first}` : ''}。`, confirm: '启用', danger: false }
    }
  }
}

// ───────────────────────── 服务端的错误是哪条规则 ─────────────────────────

export type AdminErrorView = {
  /** 这条错误对应的规则（短名字，显示成标签）；格式、重名这类字段错误为 null。 */
  rule: string | null
  /** 服务端的原话（一字不改地显示）。 */
  detail: string
  /** 应该写在哪个框下面（字段错误）。 */
  field: DraftField | 'name' | null
}

const ANTI_ESCALATION = '防提权'

/**
 * 把服务端的错误（代号 + 原话）对应到规则：原话照登，另外标出是哪条规则（短名字）、该落在哪个框。
 * 服务端的原话已经写明了具体内容（差哪些权限节点「不能授予你自己没有的权限：payments.manage」、哪个字段「不能对自己修改角色（role_ids）」、
 * 哪个编号「角色不存在：#7」），这里不再自己推算细节，也不加解释。
 */
export function explainAdminError(status: number, code: string, detail: string): AdminErrorView {
  const view = (rule: string | null, field: AdminErrorView['field'] = null): AdminErrorView => ({ rule, detail, field })
  switch (code) {
    case 'last_admin':
      return view('最后一个全权限账号')
    case 'self_change':
      return view('自己的账号')
    case 'system_role':
      return view('系统角色')
    case 'username_taken':
    case 'bad_username':
      return view(null, 'username')
    case 'bad_node':
      return view(null, 'nodes')
    case 'bad_member':
      return view(null, 'member')
    case 'bad_role':
      return view(null, 'roles')
    case 'bad_component':
      return view(null, 'components')
    case 'role_exists':
    case 'bad_role_name':
      return view(null, 'name')
  }
  if (status === 403 && code === 'forbidden') {
    if (detail.startsWith('授权组件需要')) return view('授权组件')
    // 给自己绑定、换绑成员会多看到数据：写在「绑定的成员」下面
    if (detail.startsWith('不能把自己绑定')) return view(ANTI_ESCALATION, 'member')
    if (detail === '没有权限执行此操作') return view('权限不够')
    return view(ANTI_ESCALATION)
  }
  return view(null)
}

// ───────────────────────── 账号表的排序 ─────────────────────────

export type UserSortKey = 'name' | 'username' | 'roles' | 'member' | 'status' | 'totp' | 'limits' | 'failures' | 'sessions' | 'devices' | 'login'

export const USER_COLUMNS = {
  name: 'asc',
  username: 'asc',
  roles: 'asc',
  member: 'asc',
  status: 'asc',
  totp: 'asc',
  limits: 'desc',
  failures: 'desc',
  sessions: 'desc',
  devices: 'desc',
  login: 'desc',
} as const

/** 状态一列的先后：待改初始密码、待设置双因素认证在前，正常的居中，已停用的在后。 */
function statusRank(u: FlagFields): number {
  const flags = userFlags(u)
  if (flags.includes('mustChange') || flags.includes('totpPending')) return 0
  return flags.includes('inactive') ? 2 : 1
}

const TOTP_RANK: Record<string, number> = { 未设置: 0, 未启用: 1, 已启用: 2 }

/**
 * 账号一行的值：角色按显示名（几个用「、」连起来；没有的是空值）；没绑成员的、没登录过的是空值；登录限制按此刻有几项
 * （第一次点多的在前，没有的在后）；状态、双因素认证按「要处理的在前」。
 */
export function userSortValue(u: AdminUser, key: UserSortKey, now: UnixSeconds): string | number | null {
  switch (key) {
    case 'name':
      return u.display_name
    case 'username':
      return u.username
    case 'roles':
      return u.roles.map((r) => r.display_name).join('、') || null
    case 'member':
      return u.member_name
    case 'status':
      return statusRank(u)
    case 'totp':
      return TOTP_RANK[totpStatus(u).label] ?? null
    case 'limits':
      return loginLimits(u, now).length || null
    case 'failures':
      return u.failed_logins_24h
    case 'sessions':
      return u.active_sessions
    case 'devices':
      return u.known_devices
    case 'login':
      return u.last_login_at || null
  }
}
