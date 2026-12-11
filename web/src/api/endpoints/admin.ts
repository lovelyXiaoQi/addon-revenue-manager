import { ApiError, apiFetch, withReauth } from '@/api/http'
import { sampleForbidden, sampleNotFound, samplePrincipal, sampleRequireStepUp, sampleResponse, usesBackendAuth } from '@/api/sample'
import {
  auditItems,
  PERMISSION_REGISTRY,
  registryKeys,
  ROLES,
  USERS,
  addRole,
  addUser,
  appendAudit,
  markAuditUserDeleted,
  patchRole,
  patchUser,
  removeRole,
  removeUser,
  roleRecordById,
  roleView,
  sampleTempPassword,
  userPatterns,
  userRecordById,
  userView,
  type UserRecord,
} from '@/fixtures/admin'
import { COMPONENTS, markShareCreatorDeleted } from '@/fixtures/components'
import { markDisputeResolverDeleted } from '@/fixtures/disputes'
import { closeForDeletedUser } from '@/fixtures/submissions'
import { dropSampleTokens, revokeAllSampleTokens, revokeSampleToken, sampleTokens } from '@/fixtures/tokens'
import { MEMBERS } from '@/fixtures/members'
import { markRunRequesterDeleted } from '@/fixtures/sync'
import { coverageGaps, normalizePattern, resolveWith } from '@/lib/perm'
import type {
  AdminRole,
  AdminUser,
  AuditPage,
  AuditQuery,
  CreatedUser,
  DeletedUser,
  CreateRoleInput,
  CreateUserInput,
  PermissionNodeInfo,
  RolePatch,
  SelfMemberRule,
  TempPassword,
  UserDeleteBlocker,
  UserPatch,
} from '@/types/admin'
import type { AccessToken, TokenRevokeReason } from '@/types/auth'

/*
 * 管理：平台账号、角色、权限节点登记表、审计日志。每个函数对应 internal/api/routes_admin.go 里的一个接口，
 * 错误代号和文案见 internal/iam（users.go、roles.go、errors.go、validate.go）和 internal/audit 各方法的注释。
 *
 * 这一组已经接上真接口。开发服务器上选了示例身份时（见 api/sample.ts）改用示例数据，
 * 那些分支都写成 `if (import.meta.env.DEV && !usesBackendAuth())`：生产构建里条件是常量 false，整段连同示例数据被删掉。
 *
 * 临时密码只经过新建账号、重置密码这两个函数的返回值：不写日志、不进存储，调用方也不放进查询缓存。
 *
 * 高危操作要这个会话 10 分钟内完成过身份确认，没确认时服务端回答 403 reauth_required（什么都没改）：新建带权限的账号；
 * 改账号显示名以外的字段；重置密码、重置双因素身份认证、强制退出；改角色的权限；删除有人持有的角色。
 * 请求层（api/http.ts）会弹出身份确认、确认后自动重发，调用方只看到最后的结果；取消时以 isReauthCancelled 的错误结束。
 */

type Options = { signal?: AbortSignal }

const USERS_PATH = '/api/admin/users'
const ROLES_PATH = '/api/admin/roles'

const userPath = (id: number, action = '') => `${USERS_PATH}/${id}${action ? `/${action}` : ''}`

/** GET /api/auth/permission-nodes：全部权限节点（key、说明、分组、是否要双因素身份认证），按后台的展示顺序。需要 admin.users 或 admin.roles。 */
export async function fetchPermissionNodes(options: Options = {}): Promise<PermissionNodeInfo[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireAny('admin.users', 'admin.roles')
      return [...PERMISSION_REGISTRY]
    })
  }
  return apiFetch<PermissionNodeInfo[]>('/api/auth/permission-nodes', { signal: options.signal })
}

// ───────────────────────── 账号 ─────────────────────────

/** GET /api/admin/users：全部账号（含停用的），按 id。需要 admin.users。 */
export async function fetchAdminUsers(options: Options = {}): Promise<AdminUser[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireAny('admin.users')
      const a = actor()
      return USERS.map((u) => viewFor(a, u))
    })
  }
  return apiFetch<AdminUser[]>(USERS_PATH, { signal: options.signal })
}

/**
 * POST /api/admin/users：新建账号，用临时密码（只在这次返回值里出现），首次登录必须修改。
 * 错误：400 invalid_input（显示名、写法条数、角色或组件个数超限）；400 bad_username；400 bad_node；400 bad_role；
 * 400 bad_member；400 bad_component；403 forbidden「授权组件需要「查看全部流水」权限」；400 username_taken；
 * 403 forbidden「不能授予你自己没有的权限」；403 reauth_required（新账号带权限时）；503 busy（操作人自己同时在算的密码太多）。
 */
export async function createAdminUser(input: CreateUserInput): Promise<CreatedUser> {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sampleResponse(() => sampleCreateUser(input)))
  return apiFetch<CreatedUser>(USERS_PATH, { method: 'POST', body: input })
}

/**
 * PATCH /api/admin/users/{id}：只改带了的字段（见 UserPatch）。只改显示名时可以对自己，其余改动不能对自己。
 * 停用时服务端吊销这个账号的全部会话；改角色、写法、绑定、授权组件不动会话，对方下一次请求就按新的权限算。
 * 错误：400 invalid_input；404 not_found「账号不存在」；400 self_change；403 forbidden「不能管理权限比你多的账号」；
 * 400 bad_member / bad_role / bad_node / bad_component；403 forbidden「授权组件需要「查看全部流水」权限」；
 * 403 forbidden「不能授予你自己没有的权限」；400 last_admin。
 */
export async function updateAdminUser(id: number, patch: UserPatch): Promise<AdminUser> {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sampleResponse(() => sampleUpdateUser(id, patch)))
  return apiFetch<AdminUser>(userPath(id), { method: 'PATCH', body: patch })
}

/**
 * POST /api/admin/users/{id}/reset-password：换成临时密码（只在这次返回值里出现，下次登录必须修改），
 * 吊销它的全部会话和已识别浏览器，并清掉已结算的登录失败（锁定随之解除；成功登录的限速不变；双因素身份认证不变：
 * 首次改密时还要动态验证码）。不能对自己。
 * 错误：404；400 self_change；403「不能管理权限比你多的账号」；403 reauth_required；503 busy（操作人自己同时在算的密码太多）。
 */
export async function resetAdminUserPassword(id: number): Promise<TempPassword> {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sampleResponse(() => sampleResetPassword(id)))
  return apiFetch<TempPassword>(userPath(id, 'reset-password'), { method: 'POST' })
}

/**
 * POST /api/admin/users/{id}/reset-totp：清除双因素身份认证（身份验证器应用和恢复码都作废）并吊销它的全部会话；
 * 持有特权节点的账号下次登录后必须重新设置双因素身份认证。不能对自己。错误同重置密码。
 */
export async function resetAdminUserTotp(id: number): Promise<void> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    await withReauth(() => sampleResponse(() => sampleResetTotp(id)))
    return
  }
  await apiFetch<unknown>(userPath(id, 'reset-totp'), { method: 'POST' })
}

/**
 * POST /api/admin/users/{id}/unlock：清掉已结算的登录失败（陌生设备按用户名的、已识别浏览器的、身份确认的），锁定随之解除。
 * 成功登录的限速、按 IP 的封禁不变。不能对自己，要身份确认。
 * 错误：404；400 self_change；403「不能管理权限比你多的账号」；403 reauth_required。
 */
export async function unlockAdminUser(id: number): Promise<void> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    await withReauth(() => sampleResponse(() => sampleUnlock(id)))
    return
  }
  await apiFetch<unknown>(userPath(id, 'unlock'), { method: 'POST' })
}

/** POST /api/admin/users/{id}/revoke-sessions：让账号在所有地方退出登录（密码、双因素身份认证不变）。不能对自己。错误同重置密码。 */
export async function revokeAdminUserSessions(id: number): Promise<void> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    await withReauth(() => sampleResponse(() => sampleRevokeSessions(id)))
    return
  }
  await apiFetch<unknown>(userPath(id, 'revoke-sessions'), { method: 'POST' })
}

/**
 * DELETE /api/admin/users/{id}：删除账号。先回答不用确认身份就能判定的：404、409 delete_self、409 last_admin、
 * 403 forbidden（管不了）；都没有才要身份确认（403 reauth_required，请求层弹出、确认后重发）。他建的没结束的提交自动撤销；
 * 会话、已识别设备、访问令牌、QQ 绑定跟着没了；绑定的成员不动；审计日志保留。回答连带没了的个数。
 */
export async function deleteAdminUser(id: number): Promise<DeletedUser> {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sampleResponse(() => sampleDeleteUser(id)))
  return apiFetch<DeletedUser>(userPath(id), { method: 'DELETE' })
}

// ───────────────────────── 账号的访问令牌（internal/api/routes_tokens.go）─────────────────────────

/** GET /api/admin/users/{id}/tokens：这个账号的访问令牌（同「我的访问令牌」）。要 admin.users；账号不存在 404。 */
export async function fetchAdminUserTokens(userId: number, options: Options = {}): Promise<AccessToken[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleUserTokens(userId))
  return apiFetch<AccessToken[]>(userPath(userId, 'tokens'), { signal: options.signal })
}

/**
 * POST /api/admin/users/{id}/tokens/{token_id}/revoke：吊销这个账号的一个访问令牌（已经吊销的原样回答）。
 * 账号或令牌不存在 404、权限比你多的账号 403 forbidden；都没有才要身份确认（403 reauth_required）。
 */
export async function revokeAdminUserToken(userId: number, tokenId: number): Promise<AccessToken> {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sampleResponse(() => sampleRevokeUserToken(userId, tokenId)))
  return apiFetch<AccessToken>(userPath(userId, `tokens/${encodeURIComponent(String(tokenId))}/revoke`), { method: 'POST' })
}

// ───────────────────────── 角色 ─────────────────────────

/** GET /api/admin/roles：全部角色，系统角色在前，其余按 id。需要 admin.roles 或 admin.users（给账号分配角色时要看）。 */
export async function fetchAdminRoles(options: Options = {}): Promise<AdminRole[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireAny('admin.roles', 'admin.users')
      return ROLES.toSorted((a, b) => Number(b.is_system) - Number(a.is_system) || a.id - b.id).map(roleView)
    })
  }
  return apiFetch<AdminRole[]>(ROLES_PATH, { signal: options.signal })
}

/**
 * POST /api/admin/roles：新建角色；写法放行的节点必须是自己有的。
 * 错误：400 invalid_input；400 bad_role_name；400 role_exists；400 bad_node；403 forbidden「不能授予你自己没有的权限」。
 */
export async function createAdminRole(input: CreateRoleInput): Promise<AdminRole> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleCreateRole(input))
  return apiFetch<AdminRole>(ROLES_PATH, { method: 'POST', body: input })
}

/**
 * PATCH /api/admin/roles/{id}：只改带了的字段。系统角色不能改；持有者里有权限比操作人多的不能改；
 * 改完的写法、每个持有者改完后的权限都必须被操作人覆盖；不能让完整管理员归零。持有者的会话不动，下一次请求就按新的权限算。
 * 错误：400 invalid_input；404「角色不存在」；400 system_role；403「这个角色分配给了权限比你多的账号，不能修改」；
 * 400 bad_node；403「不能授予你自己没有的权限」；400 last_admin。
 */
export async function updateAdminRole(id: number, patch: RolePatch): Promise<AdminRole> {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sampleResponse(() => sampleUpdateRole(id, patch)))
  return apiFetch<AdminRole>(`${ROLES_PATH}/${id}`, { method: 'PATCH', body: patch })
}

/**
 * DELETE /api/admin/roles/{id}：删除角色，持有者随之失去它。规则同修改；另外删掉之后每个原持有者的权限也必须被操作人覆盖
 * （角色里的否定写法随角色一起消失时，持有者会多出权限）。
 * 错误：404；400 system_role「系统角色不能删除」；403「这个角色分配给了权限比你多的账号，不能删除」；403「不能授予你自己没有的权限」；400 last_admin。
 */
export async function deleteAdminRole(id: number): Promise<void> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    await withReauth(() => sampleResponse(() => sampleDeleteRole(id)))
    return
  }
  await apiFetch<unknown>(`${ROLES_PATH}/${id}`, { method: 'DELETE' })
}

// ───────────────────────── 审计 ─────────────────────────

/**
 * GET /api/admin/audit：一页审计记录，新的在前，带符合条件的总条数。next_before_id 不为 null 时还有更早的，
 * 作为下一页的 before_id。action 是前缀（admin.role_ 只看角色相关），exact_action 精确匹配（如 auth.user_locked），
 * username、target 精确匹配、不区分大小写，from（含）、to（不含）是 Unix 秒；各条件同时满足。需要 admin.audit。
 * 错误：400 invalid_input（每页条数不在 1–200、筛选条件超过 64 个字符、对象超过 200 个字符、开始不早于结束）。
 */
export async function fetchAuditPage(query: AuditQuery, options: Options = {}): Promise<AuditPage> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleAudit(query))
  return apiFetch<AuditPage>('/api/admin/audit', {
    signal: options.signal,
    query: {
      limit: query.limit,
      before_id: query.before_id,
      action: query.action || undefined,
      exact_action: query.exact_action || undefined,
      username: query.username || undefined,
      target: query.target || undefined,
      from: query.from || undefined,
      to: query.to || undefined,
    },
  })
}

// 选成员、选组件用的名单就是成员、组件两组的列表接口，见 queries/admin.ts 的 memberOptionsQuery、componentOptionsQuery。

// ───────────────────────── 示例身份下的行为（只在开发服务器上）─────────────────────────
/*
 * 照 internal/iam 模拟服务端的检查（顺序、代号和文案相同），让开发时也能看到各种拒绝的样子：
 * 防提权（覆盖、授予、授权组件）、不能对自己、至少留一个完整管理员、系统角色、格式和重名。
 * 先在副本上算出修改后的样子，检查都通过了才写回示例数据（相当于事务）。
 */

function requireAny(...nodes: string[]): void {
  if (!nodes.some((node) => actor().perms.has(node))) sampleForbidden()
}

type Actor = { id: number; username: string; memberId: number | null; perms: Set<string> }

function actor(): Actor {
  const principal = samplePrincipal()
  return {
    id: principal.user.id,
    username: principal.user.username,
    memberId: principal.user.member_id,
    perms: resolveWith(principal.permissions, registryKeys()),
  }
}

function badRequest(code: string, detail: string): never {
  throw new ApiError(400, code, detail)
}

function forbidden(detail: string): never {
  throw new ApiError(403, 'forbidden', detail)
}

const MSG_CANNOT_MANAGE = '不能管理权限比你多的账号'
const MSG_CANNOT_GRANT = '不能授予你自己没有的权限'
const MSG_COMPONENT_GRANTS = '授权组件需要「查看全部流水」权限'
const MSG_CANNOT_BIND_SELF = '不能把自己绑定到这位成员（会多看到这位成员的数据）'
/** 「组件负责人」这一项差的写法（iam.gapOwner）。 */
const GAP_OWNER = '组件负责人（看审核意见，需要 works.operate）'
const runes = (s: string) => [...s].length

function cleanDisplayName(raw: string): string {
  const name = raw.trim()
  if (runes(name) < 1 || runes(name) > 32) badRequest('invalid_input', '显示名应为 1–32 个字符')
  return name
}

function checkNodeLimits(nodes: readonly string[]): void {
  if (nodes.length > 64) badRequest('invalid_input', '权限节点最多 64 条')
  if (nodes.some((n) => runes(n) > 64)) badRequest('invalid_input', '单条权限节点不能超过 64 个字符')
}

function normalizeNodes(raw: readonly string[]): string[] {
  const out = new Set<string>()
  for (const r of raw) {
    const result = normalizePattern(r, registryKeys())
    if (!result.ok) badRequest('bad_node', result.error)
    out.add(result.pattern)
  }
  return [...out].toSorted()
}

const uniqueIds = (ids: readonly number[]) => [...new Set(ids)].toSorted((a, b) => a - b)

/** 「#3、#7」（iam.idList）。 */
const idList = (ids: readonly number[]) => ids.map((id) => `#${id}`).join('、')

function checkRoleIds(ids: readonly number[]): number[] {
  if (ids.length > 32) badRequest('invalid_input', '角色最多 32 个')
  const unique = uniqueIds(ids)
  const missing = unique.filter((id) => !roleRecordById(id))
  if (missing.length > 0) badRequest('bad_role', `角色不存在：${idList(missing)}`)
  return unique
}

function checkComponentIds(ids: readonly number[]): number[] {
  if (ids.length > 200) badRequest('invalid_input', '授权组件最多 200 个')
  const unique = uniqueIds(ids)
  const missing = unique.filter((id) => !COMPONENTS.some((c) => c.id === id))
  if (missing.length > 0) badRequest('bad_component', `组件不存在：${idList(missing)}`)
  return unique
}

function checkMember(id: number | null): void {
  if (id !== null && !MEMBERS.some((m) => m.id === id)) badRequest('bad_member', `成员不存在：${idList([id])}`)
}

const permsOf = (user: Pick<UserRecord, 'role_ids' | 'nodes'>) => resolveWith(userPatterns(user), registryKeys())

/** 防提权的核心判断（iam.denyUnlessCovers）：不通过时文案里列出差在哪些节点上。owner：另算「组件负责人」这一项（见 ownerGap）。 */
function denyUnlessCovers(a: Actor, target: Set<string>, member: number | null, hasGrants: boolean, message: string, owner = false): void {
  const gaps = coverageGaps(a.perms, a.memberId, target, member, registryKeys())
  const missing = [...gaps.missing, ...gaps.ownConflicts.map((n) => `${n}（指向的不是你绑定的成员）`)]
  if (hasGrants && !a.perms.has('income.view.all')) missing.push('授权组件（需要 income.view.all）')
  if (owner) missing.push(GAP_OWNER)
  if (missing.length > 0) forbidden(`${message}：${missing.join('、')}`)
}

/**
 * 给账号绑定 member 会让它多出操作人没有的「组件负责人」（看审核意见原文）时为真（iam.ownerGap）：member 名下有负责的组件，
 * 操作人、目标账号都没有 works.operate，操作人也不是绑着同一位。
 */
function ownerGap(a: Actor, target: Set<string>, member: number | null): boolean {
  if (member === null || a.perms.has('works.operate') || target.has('works.operate') || a.memberId === member) return false
  return COMPONENTS.some((c) => c.owner_member_id === member)
}

/** 给账号绑定成员时的覆盖判断（iam.denyUnlessCoversBinding）：组件负责人也算。 */
function denyUnlessCoversBinding(a: Actor, target: Set<string>, member: number | null, message: string): void {
  denyUnlessCovers(a, target, member, false, message, ownerGap(a, target, member))
}

/** 启用账号里拥有全部权限的个数（iam.countFullAdmins）。 */
function countFullAdmins(list: readonly UserRecord[]): number {
  return list.filter((u) => u.is_active && permsOf(u).size === registryKeys().length).length
}

/** selfWhat：不能对自己做的是什么（iam.errSelfChange 的写法：「不能对自己重置密码」）。 */
function manageableUser(a: Actor, id: number, allowSelf: boolean, selfWhat = ''): UserRecord {
  const user = userRecordById(id) ?? sampleNotFound('账号')
  if (!allowSelf && user.id === a.id) badRequest('self_change', selfWhat ? `不能对自己${selfWhat}` : '不能对自己执行此操作')
  denyUnlessCovers(a, permsOf(user), user.member_id, user.component_ids.length > 0, MSG_CANNOT_MANAGE)
  return user
}

/** 能不能管理（denyUnlessCovers 不抛的版本）。 */
function covers(a: Actor, user: UserRecord): boolean {
  const gaps = coverageGaps(a.perms, a.memberId, permsOf(user), user.member_id, registryKeys())
  return gaps.missing.length === 0 && gaps.ownConflicts.length === 0 && (user.component_ids.length === 0 || a.perms.has('income.view.all'))
}

const isFullAdmin = (u: UserRecord) => u.is_active && permsOf(u).size === registryKeys().length

/** 删账号会被什么挡住（iam.deleteBlocker，顺序同 DeleteUser）：自己、最后一个拥有全部权限的启用账号、管不了。 */
function deleteBlocker(a: Actor, user: UserRecord): UserDeleteBlocker | null {
  if (user.id === a.id) return 'self'
  if (isFullAdmin(user) && countFullAdmins(USERS) <= 1) return 'last_admin'
  if (!covers(a, user)) return 'not_manageable'
  return null
}

/**
 * 自己绑定的成员能怎么改（iam.selfMemberFlag）：绑到哪位都能过才是 any，否则 unbind_only（页面只给解绑）——
 * 按成员的 .own 要有对应的 .all（或 *）；没有 works.operate 时，现在绑定的那位以外还有成员负责着组件也不行。
 */
function selfMemberFlag(a: Actor, user: UserRecord): SelfMemberRule {
  const perms = permsOf(user)
  const gaps = coverageGaps(a.perms, a.memberId, perms, -1, registryKeys())
  if (gaps.missing.length > 0 || gaps.ownConflicts.length > 0) return 'unbind_only'
  // 组件负责人：没有 works.operate 时，现在绑定的那位以外只要还有成员负责着组件，绑到那位就会被拒
  if (!a.perms.has('works.operate') && !perms.has('works.operate') && COMPONENTS.some((c) => c.owner_member_id !== null && c.owner_member_id !== a.memberId)) {
    return 'unbind_only'
  }
  return 'any'
}

/** 账号列表、新建、修改的回答：带上看的人能不能删它；看的人自己那一行再带 self_member。 */
function viewFor(a: Actor, user: UserRecord): AdminUser {
  const blocker = deleteBlocker(a, user)
  const selfMember = user.id === a.id ? selfMemberFlag(a, user) : null
  return { ...userView(user), can_delete: blocker === null, delete_blocker: blocker, self_member: selfMember }
}

/** 高危操作要最近完成过身份确认（iam.requireStepUp）。 */
const requireStepUp = sampleRequireStepUp

function record(a: Actor, action: string, target: string, detail?: Record<string, unknown>): void {
  appendAudit({
    user_id: a.id,
    username: a.username,
    action,
    target,
    detail: detail && Object.keys(detail).length > 0 ? JSON.stringify(detail) : null,
    ip: '10.8.0.12',
  })
}

function sampleCreateUser(input: CreateUserInput): CreatedUser {
  requireAny('admin.users')
  const a = actor()
  const displayName = cleanDisplayName(input.display_name)
  checkNodeLimits(input.nodes ?? [])
  const username = input.username.trim()
  if (!/^[A-Za-z0-9_.-]{2,32}$/.test(username)) badRequest('bad_username', '用户名只能用 2-32 位字母、数字、下划线、点或短横线')
  const nodes = normalizeNodes(input.nodes ?? [])
  const roleIds = checkRoleIds(input.role_ids ?? [])
  const memberId = input.member_id ?? null
  checkMember(memberId)
  const componentIds = checkComponentIds(input.component_ids ?? [])
  if (componentIds.length > 0 && !a.perms.has('income.view.all')) forbidden(MSG_COMPONENT_GRANTS)
  if (USERS.some((u) => u.username.toLowerCase() === username.toLowerCase())) badRequest('username_taken', '用户名已存在')
  const perms = permsOf({ role_ids: roleIds, nodes })
  denyUnlessCoversBinding(a, perms, memberId, MSG_CANNOT_GRANT)
  // 新账号带任何权限（或授权组件）都要身份确认
  if (perms.size > 0 || componentIds.length > 0) requireStepUp()
  const user = addUser({
    username,
    display_name: displayName,
    member_id: memberId,
    is_active: true,
    must_change_password: true,
    totp_enabled: false,
    locked_until: null,
    failed_logins_24h: 0,
    reauth_locked_until: null,
    throttled_until: null,
    device_locked_until: null,
    known_devices: 0,
    last_login_at: null,
    last_login_ip: null,
    created_at: Math.floor(Date.now() / 1000),
    role_ids: roleIds,
    nodes,
    component_ids: componentIds,
    active_sessions: 0,
  })
  record(a, 'admin.user_created', username, { role_ids: roleIds, nodes, member_id: memberId, component_ids: componentIds })
  return { user: viewFor(a, user), temp_password: sampleTempPassword() }
}

/** 两个值（数字、数组、null……）一样不一样。 */
const same = (x: unknown, y: unknown) => JSON.stringify(x) === JSON.stringify(y)

function sampleUpdateUser(id: number, patch: UserPatch): AdminUser {
  requireAny('admin.users')
  const a = actor()
  const displayName = patch.display_name === undefined ? undefined : cleanDisplayName(patch.display_name)
  if (patch.nodes) checkNodeLimits(patch.nodes)
  // 不能对自己改的字段（iam.UpdateUserInput.accessFields 的写法）；显示名、绑定的成员可以
  const fieldNames: Record<string, string> = {
    role_ids: '角色（role_ids）',
    nodes: '单独的权限节点（nodes）',
    component_ids: '授权组件（component_ids）',
    is_active: '启用状态（is_active）',
  }
  const touched = Object.keys(fieldNames).filter((k) => k in patch)
  const before = manageableUser(a, id, touched.length === 0, `修改${touched.map((k) => fieldNames[k]).join('、')}`)
  const self = before.id === a.id
  const next: UserRecord = { ...before }
  const changes: Record<string, unknown> = {}
  if (displayName !== undefined) next.display_name = changes.display_name = displayName
  let rebound = false
  if ('member_id' in patch) {
    const member = patch.member_id ?? null
    checkMember(member)
    rebound = member !== null && member !== before.member_id
    // 对自己绑定、换绑：自己此刻的权限指向新的成员之后不能多看到东西，成为组件负责人也算；解绑不用查
    if (self && rebound) denyUnlessCoversBinding(a, permsOf(before), member, MSG_CANNOT_BIND_SELF)
    next.member_id = changes.member_id = member
  }
  if (patch.role_ids) next.role_ids = changes.role_ids = checkRoleIds(patch.role_ids)
  if (patch.nodes) next.nodes = changes.nodes = normalizeNodes(patch.nodes)
  if (patch.component_ids) {
    if (!a.perms.has('income.view.all')) forbidden(MSG_COMPONENT_GRANTS)
    next.component_ids = changes.component_ids = checkComponentIds(patch.component_ids)
  }
  if (patch.is_active !== undefined) {
    next.is_active = changes.is_active = patch.is_active
    // 停用：会话和已识别设备都作废
    if (!patch.is_active) Object.assign(next, { active_sessions: 0, known_devices: 0 })
  }
  if (rebound) denyUnlessCoversBinding(a, permsOf(next), next.member_id, MSG_CANNOT_GRANT)
  else denyUnlessCovers(a, permsOf(next), next.member_id, false, MSG_CANNOT_GRANT)
  const all = USERS.map((u) => (u.id === id ? next : u))
  if (countFullAdmins(USERS) > 0 && countFullAdmins(all) === 0) badRequest('last_admin', '至少要保留一个拥有全部权限的启用账号')
  // 只记真的变了的字段；什么都没变就不写审计（同 iam.UpdateUser）。真的改到显示名以外的字段才要身份确认
  const changed = Object.fromEntries(Object.entries(changes).filter(([k, v]) => !same(v, before[k as keyof UserRecord])))
  if (Object.keys(changed).some((k) => k !== 'display_name')) requireStepUp()
  const saved = patchUser(id, next) ?? sampleNotFound('账号')
  // 停用账号一并吊销它全部的访问令牌
  if (changed.is_active === false) revokeTokensWithAudit(before.username, 'user_disabled')
  if (Object.keys(changed).length > 0) record(a, 'admin.user_updated', before.username, self ? { ...changed, self: true } : changed)
  // 改了自己绑定的成员：登录的身份跟着变（/api/auth/me 的 member_id，示例数据的本人范围按它）
  if (self && 'member_id' in changed) {
    const me = samplePrincipal().user
    me.member_id = saved.member_id
    me.member_name = MEMBERS.find((m) => m.id === saved.member_id)?.name ?? null
  }
  return viewFor(a, saved)
}

/** 清掉已结算的失败（iam.UnlockUser、ResetPassword 的 Throttle.ClearFailures）；成功登录的限速不动。 */
const UNLOCKED = { locked_until: null, failed_logins_24h: 0, reauth_locked_until: null, device_locked_until: null } as const

function sampleResetPassword(id: number): TempPassword {
  requireAny('admin.users')
  const a = actor()
  const user = manageableUser(a, id, false, '重置密码')
  requireStepUp()
  patchUser(id, { must_change_password: true, active_sessions: 0, known_devices: 0, ...UNLOCKED })
  revokeTokensWithAudit(user.username, 'password_reset')
  record(a, 'admin.password_reset', user.username)
  return { temp_password: sampleTempPassword() }
}

/** 本来就没有双因素身份认证、也没有会话时什么都不变，不写审计（iam.ResetTOTP）。 */
function sampleResetTotp(id: number): void {
  requireAny('admin.users')
  const a = actor()
  const user = manageableUser(a, id, false, '重置双因素身份认证')
  requireStepUp()
  const tokens = revokeAllSampleTokens(user.username, 'totp_reset')
  if (!user.totp_enabled && user.active_sessions === 0 && tokens === 0) return
  patchUser(id, { totp_enabled: false, active_sessions: 0 })
  record(a, 'admin.totp_reset', user.username, tokens > 0 ? { tokens } : undefined)
}

/** 本来就没有失败记录时什么都不变，不写审计（iam.UnlockUser）。 */
function sampleUnlock(id: number): void {
  requireAny('admin.users')
  const a = actor()
  const user = manageableUser(a, id, false, '解除登录锁定')
  requireStepUp()
  if (user.locked_until === null && user.reauth_locked_until === null && user.device_locked_until === null && user.failed_logins_24h === 0) return
  patchUser(id, UNLOCKED)
  record(a, 'admin.user_unlocked', user.username, { cleared: Math.max(1, user.failed_logins_24h) })
}

/** 会话和已识别设备一并作废；本来都没有时什么都不变，不写审计（iam.RevokeUserSessions）。 */
function sampleRevokeSessions(id: number): void {
  requireAny('admin.users')
  const a = actor()
  const user = manageableUser(a, id, false, '强制退出登录（自己的请用「退出其他地方的登录」）')
  requireStepUp()
  // 强制退出一并吊销这个人全部的访问令牌（个数记进同一条审计）
  const tokens = revokeAllSampleTokens(user.username, 'forced_logout')
  if (user.active_sessions === 0 && user.known_devices === 0 && tokens === 0) return
  patchUser(id, { active_sessions: 0, known_devices: 0 })
  const detail: Record<string, number> = { count: user.active_sessions }
  if (user.known_devices > 0) detail.devices = user.known_devices
  if (tokens > 0) detail.tokens = tokens
  record(a, 'admin.sessions_revoked', user.username, detail)
}

/** 删账号（iam.DeleteUser + 提交的收尾）：审计 admin.user_deleted（详情 username、display_name、roles、member_id 和连带没了的个数）。 */
function sampleDeleteUser(id: number): DeletedUser {
  requireAny('admin.users')
  const a = actor()
  const user = userRecordById(id) ?? sampleNotFound('账号')
  switch (deleteBlocker(a, user)) {
    case 'self':
      throw new ApiError(409, 'delete_self', '不能删除自己的账号')
    case 'last_admin':
      throw new ApiError(409, 'last_admin', '至少要保留一个拥有全部权限的启用账号')
    case 'not_manageable':
      forbidden(MSG_CANNOT_MANAGE)
  }
  requireStepUp()
  const tokens = dropSampleTokens(user.username)
  const cancelled = closeForDeletedUser(user.id)
  removeUser(user.id)
  // 指向他的四处置空并标上「已删除」（迁移 0027）
  markAuditUserDeleted(user.id)
  markShareCreatorDeleted(user.id)
  markRunRequesterDeleted(user.id)
  markDisputeResolverDeleted(user.id)
  const result: DeletedUser = {
    id: user.id,
    username: user.username,
    display_name: user.display_name,
    sessions: user.active_sessions,
    devices: user.known_devices,
    tokens,
    qq_bindings: 0,
    submissions_cancelled: cancelled,
  }
  record(a, 'admin.user_deleted', user.username, {
    username: user.username,
    display_name: user.display_name,
    roles: user.role_ids.map((r) => roleRecordById(r)?.name ?? String(r)),
    member_id: user.member_id,
    sessions: result.sessions,
    devices: result.devices,
    tokens,
    qq_bindings: 0,
    submissions_cancelled: cancelled,
  })
  return result
}

/** 改密码、重置、停用账号时的自动吊销：吊销了的另写一行 auth.tokens_revoked_all（操作人是做这件事的人）。 */
function revokeTokensWithAudit(username: string, reason: TokenRevokeReason): void {
  const count = revokeAllSampleTokens(username, reason)
  if (count > 0) record(actor(), 'auth.tokens_revoked_all', username, { count, reason })
}

function sampleUserTokens(userId: number): AccessToken[] {
  requireAny('admin.users')
  const user = userRecordById(userId) ?? sampleNotFound('账号')
  return sampleTokens(user.username)
}

function sampleRevokeUserToken(userId: number, tokenId: number): AccessToken {
  requireAny('admin.users')
  const a = actor()
  const user = userRecordById(userId) ?? sampleNotFound('账号')
  const before = sampleTokens(user.username).find((t) => t.id === tokenId) ?? sampleNotFound('访问令牌')
  if (user.id !== a.id) denyUnlessCovers(a, permsOf(user), user.member_id, user.component_ids.length > 0, MSG_CANNOT_MANAGE)
  requireStepUp()
  const t = revokeSampleToken(user.username, tokenId, 'admin') ?? before
  if (before.status !== 'revoked') record(a, 'admin.token_revoked', user.username, { token_id: t.id, name: t.name, prefix: t.prefix })
  return t
}

function cleanDescription(raw: string): string {
  const description = raw.trim()
  if (runes(description) > 200) badRequest('invalid_input', '描述不能超过 200 个字符')
  return description
}

function holdersOf(roleId: number): UserRecord[] {
  return USERS.filter((u) => u.role_ids.includes(roleId))
}

function checkHolders(a: Actor, holders: readonly UserRecord[], message: string): void {
  for (const h of holders) denyUnlessCovers(a, permsOf(h), h.member_id, h.component_ids.length > 0, message)
}

function sampleCreateRole(input: CreateRoleInput): AdminRole {
  requireAny('admin.roles')
  const a = actor()
  const displayName = cleanDisplayName(input.display_name)
  const description = cleanDescription(input.description ?? '')
  checkNodeLimits(input.nodes ?? [])
  const name = input.name.trim().toLowerCase()
  if (!/^[a-z][a-z0-9_-]{1,31}$/.test(name)) {
    badRequest('bad_role_name', '角色标识只能用小写字母开头的 2-32 位小写字母、数字、下划线或短横线')
  }
  if (ROLES.some((r) => r.name === name)) badRequest('role_exists', '角色标识已存在')
  const nodes = normalizeNodes(input.nodes ?? [])
  denyUnlessCovers(a, resolveWith(nodes, registryKeys()), null, false, MSG_CANNOT_GRANT)
  const role = addRole({ name, display_name: displayName, description, nodes })
  record(a, 'admin.role_created', name, { nodes })
  return roleView(role)
}

function sampleUpdateRole(id: number, patch: RolePatch): AdminRole {
  requireAny('admin.roles')
  const a = actor()
  const displayName = patch.display_name === undefined ? undefined : cleanDisplayName(patch.display_name)
  const description = patch.description === undefined ? undefined : cleanDescription(patch.description)
  if (patch.nodes) checkNodeLimits(patch.nodes)
  const role = roleRecordById(id) ?? sampleNotFound('角色')
  if (role.is_system) badRequest('system_role', '系统角色不能修改')
  const holders = holdersOf(id)
  checkHolders(a, holders, '这个角色分配给了权限比你多的账号，不能修改')
  const changes: Record<string, unknown> = {}
  const next = { ...role }
  if (displayName !== undefined) next.display_name = changes.display_name = displayName
  if (description !== undefined) next.description = description
  if (patch.nodes) next.nodes = changes.nodes = normalizeNodes(patch.nodes)
  denyUnlessCovers(a, patch.nodes ? resolveWith(next.nodes, registryKeys()) : new Set(), null, false, MSG_CANNOT_GRANT)
  // 改完再看一遍持有者（去掉否定写法会让持有者多出权限）、完整管理员
  const withRole = (u: UserRecord) => resolveWith([...u.role_ids.flatMap((r) => (r === id ? next.nodes : (roleRecordById(r)?.nodes ?? []))), ...u.nodes], registryKeys())
  for (const h of holders) denyUnlessCovers(a, withRole(h), h.member_id, h.component_ids.length > 0, MSG_CANNOT_GRANT)
  const fullAfter = USERS.filter((u) => u.is_active && withRole(u).size === registryKeys().length).length
  if (countFullAdmins(USERS) > 0 && fullAfter === 0) badRequest('last_admin', '至少要保留一个拥有全部权限的启用账号')
  // 改了权限（写法）才要身份确认；只改显示名、描述不要
  if (changes.nodes !== undefined && !same(next.nodes, role.nodes.toSorted())) requireStepUp()
  const saved = patchRole(id, next) ?? sampleNotFound('角色')
  record(a, 'admin.role_updated', role.name, changes)
  return roleView(saved)
}

function sampleDeleteRole(id: number): void {
  requireAny('admin.roles')
  const a = actor()
  const role = roleRecordById(id) ?? sampleNotFound('角色')
  if (role.is_system) badRequest('system_role', '系统角色不能删除')
  const holders = holdersOf(id)
  checkHolders(a, holders, '这个角色分配给了权限比你多的账号，不能删除')
  const without = (u: UserRecord) => ({ ...u, role_ids: u.role_ids.filter((r) => r !== id) })
  for (const h of holders) {
    const after = without(h)
    denyUnlessCovers(a, permsOf(after), h.member_id, h.component_ids.length > 0, MSG_CANNOT_GRANT)
  }
  if (countFullAdmins(USERS) > 0 && countFullAdmins(USERS.map(without)) === 0) {
    badRequest('last_admin', '至少要保留一个拥有全部权限的启用账号')
  }
  // 有人持有的角色删掉，持有者的权限跟着变：要身份确认
  if (holders.length > 0) requireStepUp()
  removeRole(id)
  record(a, 'admin.role_deleted', role.name)
}

/** 照 audit.List：各条件同时满足，总数不看翻页游标，参数超出范围时 400 invalid_input（文案相同）。 */
function sampleAudit(query: AuditQuery): AuditPage {
  requireAny('admin.audit')
  const limit = query.limit ?? 50
  if (!Number.isInteger(limit) || limit < 1 || limit > 200) badRequest('invalid_input', '每页条数应在 1–200 之间')
  const action = query.action ?? ''
  const exact = query.exact_action ?? ''
  const username = (query.username ?? '').toLowerCase()
  const target = (query.target ?? '').toLowerCase()
  if (runes(action) > 64 || runes(username) > 64 || runes(exact) > 64) badRequest('invalid_input', '筛选条件不能超过 64 个字符')
  if (runes(target) > 200) badRequest('invalid_input', '对象不能超过 200 个字符')
  const from = query.from ?? 0
  const to = query.to ?? 0
  if (from < 0 || to < 0 || (query.before_id ?? 0) < 0) badRequest('invalid_input', '时间和翻页游标不能是负数')
  if (from !== 0 && to !== 0 && from >= to) badRequest('invalid_input', '时间段的开始应早于结束')
  const matching = auditItems()
    .toReversed()
    .filter(
      (item) =>
        item.action.startsWith(action) &&
        (exact === '' || item.action === exact) &&
        (username === '' || (item.username ?? '').toLowerCase() === username) &&
        (target === '' || (item.target ?? '').toLowerCase() === target) &&
        (from === 0 || item.created_at >= from) &&
        (to === 0 || item.created_at < to),
    )
  const page = matching.filter((item) => query.before_id === undefined || item.id < query.before_id)
  const items = page.slice(0, limit)
  const last = items.at(-1)
  return { items, next_before_id: page.length > limit && last ? last.id : null, total: matching.length }
}
