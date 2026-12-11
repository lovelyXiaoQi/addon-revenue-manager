/*
 * 角色与权限的纯逻辑（账号页也用）：一组写法对每个节点的结论和出处（直接给、通配给、由 .all 带出、被否定去掉）、
 * 写法的说明和校验、谁能授予什么、角色改动前后的差异和对持有者的影响、角色能不能改。
 * 规则都与 internal/perm、internal/iam 相同（解析、覆盖、完整管理员），只是在这里给出「为什么」。
 * node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { AdminRole, AdminUser, PermissionNodeInfo } from '@/types/admin'

import { coverageGaps, normalizePattern, patternMatches, resolveWith, scopedFamiliesOf } from '../../lib/perm.ts'

// ───────────────────────── 写法和它的来处 ─────────────────────────

export type PatternSource = { kind: 'role'; id: number; name: string } | { kind: 'user' }

/** 一条写法，以及它是哪个角色的（或单独加给账号的）。 */
export type SourcedPattern = { pattern: string; source: PatternSource }

/** 几个角色的写法（按传入的顺序），角色不在列表里时跳过。 */
export function rolePatterns(roleIds: readonly number[], roles: readonly AdminRole[]): SourcedPattern[] {
  return roleIds.flatMap((id) => {
    const role = roles.find((r) => r.id === id)
    if (!role) return []
    return role.nodes.map((pattern) => ({ pattern, source: { kind: 'role', id: role.id, name: role.display_name } as const }))
  })
}

/** 账号的全部写法：所有角色的写法 + 单独加给账号的写法。 */
export function accountPatterns(roleIds: readonly number[], nodes: readonly string[], roles: readonly AdminRole[]): SourcedPattern[] {
  return [...rolePatterns(roleIds, roles), ...nodes.map((pattern) => ({ pattern, source: { kind: 'user' } as const }))]
}

export const patternsOf = (list: readonly SourcedPattern[]) => list.map((p) => p.pattern)

/** 写法来处的说法：「角色「财务」」「单独写法」。 */
export function sourceText(source: PatternSource): string {
  return source.kind === 'role' ? `角色「${source.name}」` : '单独写法'
}

// ───────────────────────── 每个节点的结论 ─────────────────────────

/**
 * - granted：有写法放行，且没被否定；
 * - derived：自己没被放行，但有同一族的 .all，于是带出 .own（.own 被否定时不带出）；
 * - denied：被否定写法去掉了（不管有没有写法放行它）；
 * - none：没有任何写法放行它。
 */
export type NodeState = 'granted' | 'derived' | 'denied' | 'none'

export type NodeExplain = {
  key: string
  state: NodeState
  /** 匹配到这个节点的放行写法（含被否定压过的）。 */
  grantedBy: SourcedPattern[]
  /** 匹配到这个节点的否定写法。 */
  deniedBy: SourcedPattern[]
  /** derived 时：带出它的那个 .all 节点。 */
  derivedFrom: string | null
}

/** 按登记表的顺序给出每个节点的结论。生效的（granted、derived）就是 resolveWith 的结果。 */
export function explainNodes(patterns: readonly SourcedPattern[], keys: readonly string[]): NodeExplain[] {
  const grantedBy = new Map<string, SourcedPattern[]>()
  const deniedBy = new Map<string, SourcedPattern[]>()
  for (const sp of patterns) {
    const negated = sp.pattern.startsWith('-')
    const body = negated ? sp.pattern.slice(1) : sp.pattern
    const target = negated ? deniedBy : grantedBy
    for (const key of keys) {
      if (patternMatches(body, key)) target.set(key, [...(target.get(key) ?? []), sp])
    }
  }
  const direct = new Set(keys.filter((key) => grantedBy.has(key) && !deniedBy.has(key)))
  const families = new Set(scopedFamiliesOf(keys))
  return keys.map((key) => {
    const g = grantedBy.get(key) ?? []
    const d = deniedBy.get(key) ?? []
    if (direct.has(key)) return { key, state: 'granted', grantedBy: g, deniedBy: d, derivedFrom: null }
    if (key.endsWith('.own') && d.length === 0) {
      const all = `${key.slice(0, -'.own'.length)}.all`
      if (families.has(key.slice(0, -'.own'.length)) && direct.has(all)) {
        return { key, state: 'derived', grantedBy: g, deniedBy: d, derivedFrom: all }
      }
    }
    return { key, state: d.length > 0 ? 'denied' : 'none', grantedBy: g, deniedBy: d, derivedFrom: null }
  })
}

export const isEffective = (n: Pick<NodeExplain, 'state'>) => n.state === 'granted' || n.state === 'derived'

function sourcesText(patterns: readonly SourcedPattern[], key: string): string {
  const parts = new Set<string>()
  for (const p of patterns) {
    const body = p.pattern.startsWith('-') ? p.pattern.slice(1) : p.pattern
    parts.add(body === key ? sourceText(p.source) : `${sourceText(p.source)}的 ${p.pattern}`)
  }
  const text = [...parts].join('、')
  // 以写法（英文）结尾时和后面的中文隔一个空格
  return /[!-~]$/.test(text) ? `${text} ` : text
}

/** 一个节点的出处，说成一句话。 */
export function provenanceText(node: NodeExplain, registry: readonly PermissionNodeInfo[]): string {
  switch (node.state) {
    case 'granted':
      return `来自${sourcesText(node.grantedBy, node.key)}`
    case 'derived':
      return `继承自「${labelOf(registry, node.derivedFrom ?? '')}」`
    case 'denied':
      return node.grantedBy.length > 0
        ? `被${sourcesText(node.deniedBy, node.key)}去掉（${sourcesText(node.grantedBy, node.key)}给了）`
        : `被${sourcesText(node.deniedBy, node.key)}去掉`
    case 'none':
      return ''
  }
}


// ───────────────────────── 节点的说明 ─────────────────────────

export type NodeGroup = { name: string; nodes: PermissionNodeInfo[] }

/** 按登记表的分组归拢（分组和组内节点都保持登记顺序）。 */
export function groupNodes(registry: readonly PermissionNodeInfo[]): NodeGroup[] {
  const out: NodeGroup[] = []
  for (const node of registry) {
    let group = out.find((g) => g.name === node.group)
    if (!group) {
      group = { name: node.group, nodes: [] }
      out.push(group)
    }
    group.nodes.push(node)
  }
  return out
}

export function labelOf(registry: readonly PermissionNodeInfo[], key: string): string {
  return registry.find((n) => n.key === key)?.label ?? key
}

/** 若干节点的说明，用顿号连起来（按登记表顺序）。 */
export function labelsOf(registry: readonly PermissionNodeInfo[], keys: Iterable<string>): string {
  const set = new Set(keys)
  return registry
    .filter((n) => set.has(n.key))
    .map((n) => `「${n.label}」`)
    .join('、')
}

/** .own / .all 节点的数据范围说明；不是数据范围节点时为 null。 */
export function scopeNote(key: string, keys: readonly string[]): { scope: 'own' | 'all'; text: string } | null {
  const families = scopedFamiliesOf(keys)
  if (key.endsWith('.own') && families.includes(key.slice(0, -'.own'.length))) {
    return { scope: 'own', text: '绑定成员的数据' }
  }
  if (key.endsWith('.all') && families.includes(key.slice(0, -'.all'.length))) {
    return { scope: 'all', text: '所有成员的数据，含「只看自己的」' }
  }
  return null
}

export function privilegedKeys(registry: readonly PermissionNodeInfo[]): Set<string> {
  return new Set(registry.filter((n) => n.privileged).map((n) => n.key))
}

// ───────────────────────── 写法的说明、校验、建议 ─────────────────────────

export type PatternInfo = {
  pattern: string
  negated: boolean
  /** 单个节点、通配、全部（*）。 */
  kind: 'node' | 'wildcard' | 'all'
  /** 它匹配到的节点（登记表顺序）；为空表示不认识（不放行、也不去掉任何东西）。 */
  matches: string[]
  /** 一句给人看的说明。 */
  text: string
}

export function describePattern(pattern: string, registry: readonly PermissionNodeInfo[]): PatternInfo {
  const negated = pattern.startsWith('-')
  const body = negated ? pattern.slice(1) : pattern
  const kind = body === '*' ? 'all' : body.endsWith('.*') ? 'wildcard' : 'node'
  const matches = registry.filter((n) => patternMatches(body, n.key)).map((n) => n.key)
  let text: string
  if (matches.length === 0) text = '不认识的写法'
  else if (kind === 'all') text = negated ? '去掉全部权限' : `全部权限（${matches.length} 项）`
  else if (kind === 'wildcard') {
    const what = `${body.slice(0, -2)} 开头的 ${matches.length} 项：${labelsOf(registry, matches)}`
    text = negated ? `去掉 ${what}` : what
  } else text = negated ? `去掉${labelsOf(registry, matches)}` : labelsOf(registry, matches)
  return { pattern, negated, kind, matches, text }
}

/** 写法里有没有通配、否定（角色列表里要特别标出来，免得只看勾选的节点以为没有）。 */
export function hasAdvancedPatterns(patterns: readonly string[]): boolean {
  return patterns.some((p) => p.startsWith('-') || p.endsWith('*'))
}

/** 不是「单个已知节点」的写法：通配、否定、不认识的。节点勾选框表达不了它们，单独列出。 */
export function advancedPatterns(patterns: readonly string[], keys: readonly string[]): string[] {
  const known = new Set(keys)
  return patterns.filter((p) => !known.has(p))
}

/** 加写法时的候选：* 、各级通配（payments.*、balance.view.*）、每个节点的否定。已经有的不列。 */
export function patternSuggestions(keys: readonly string[], existing: readonly string[]): string[] {
  const prefixes = new Set<string>()
  for (const key of keys) {
    const parts = key.split('.')
    for (let i = 1; i < parts.length; i++) prefixes.add(`${parts.slice(0, i).join('.')}.*`)
  }
  const have = new Set(existing)
  return ['*', ...prefixes, ...keys.map((k) => `-${k}`), ...[...prefixes].map((p) => `-${p}`)].filter((p) => !have.has(p))
}

/**
 * 能不能加上这条写法：格式要对、要认识（与服务端同样的检查和文案）；放行的写法不能含操作人自己没有的节点
 * （「不能授予你自己没有的权限」）。否定写法只会去掉权限，总是可以加。返回 null 表示可以。
 */
export function patternProblem(
  raw: string,
  actorPerms: ReadonlySet<string>,
  registry: readonly PermissionNodeInfo[],
): { pattern: string } | { error: string } {
  const keys = registry.map((n) => n.key)
  const normalized = normalizePattern(raw, keys)
  if (!normalized.ok) return { error: normalized.error }
  const { pattern } = normalized
  if (pattern.startsWith('-')) return { pattern }
  const missing = keys.filter((k) => patternMatches(pattern, k) && !actorPerms.has(k))
  if (missing.length > 0) return { error: `${pattern} 包含你自己没有的权限：${labelsOf(registry, missing)}（不能授予你自己没有的权限）` }
  return { pattern }
}

// ───────────────────────── 差异 ─────────────────────────

/** 写法的增减（按字母序）。 */
export function patternDiff(before: readonly string[], after: readonly string[]): { added: string[]; removed: string[] } {
  const b = new Set(before)
  const a = new Set(after)
  return { added: [...a].filter((p) => !b.has(p)).toSorted(), removed: [...b].filter((p) => !a.has(p)).toSorted() }
}

/** 生效权限的增减（按登记表顺序）。 */
export function permissionDiff(before: Iterable<string>, after: Iterable<string>, keys: readonly string[]): { gained: string[]; lost: string[] } {
  const b = new Set(before)
  const a = new Set(after)
  return { gained: keys.filter((k) => a.has(k) && !b.has(k)), lost: keys.filter((k) => b.has(k) && !a.has(k)) }
}

// ───────────────────────── 账号的权限（用同一份角色列表算前后）─────────────────────────

/** 账号按给定的角色列表算出来的生效权限（role 改动用 override 替换某个角色的写法；null = 删掉这个角色）。 */
export function accountPerms(
  user: Pick<AdminUser, 'roles' | 'nodes'>,
  roles: readonly AdminRole[],
  keys: readonly string[],
  override?: { roleId: number; nodes: readonly string[] | null },
): Set<string> {
  const patterns = user.roles.flatMap((ref) => {
    if (override && ref.id === override.roleId) return override.nodes ?? []
    return roles.find((r) => r.id === ref.id)?.nodes ?? []
  })
  return resolveWith([...patterns, ...user.nodes], keys)
}

export const holdersOf = (roleId: number, users: readonly AdminUser[]) => users.filter((u) => u.roles.some((r) => r.id === roleId))

export type HolderImpact = {
  user: AdminUser
  gained: string[]
  lost: string[]
  /** 改完以后有特权节点、又还没设置双因素身份认证：他下一次操作就会被带去设置。 */
  needsTotp: boolean
}

/** 改（nextNodes）或删（null）一个角色，对每个持有者的影响。 */
export function roleChangeImpact(
  roleId: number,
  nextNodes: readonly string[] | null,
  users: readonly AdminUser[],
  roles: readonly AdminRole[],
  registry: readonly PermissionNodeInfo[],
): HolderImpact[] {
  const keys = registry.map((n) => n.key)
  const privileged = privilegedKeys(registry)
  return holdersOf(roleId, users).map((user) => {
    const before = accountPerms(user, roles, keys)
    const after = accountPerms(user, roles, keys, { roleId, nodes: nextNodes })
    const diff = permissionDiff(before, after, keys)
    const needsTotp = !user.totp_enabled && [...after].some((k) => privileged.has(k))
    return { user, ...diff, needsTotp }
  })
}

/** 「拥有全部权限的启用账号」个数（iam.countFullAdmins），可以带上一个角色的改动。 */
export function countFullAdmins(
  users: readonly AdminUser[],
  roles: readonly AdminRole[],
  keys: readonly string[],
  override?: { roleId: number; nodes: readonly string[] | null },
): number {
  return users.filter((u) => u.is_active && accountPerms(u, roles, keys, override).size === keys.length).length
}

// ───────────────────────── 当前操作的人能做什么 ─────────────────────────

/** 当前登录的人：账号 id、绑定的成员、生效权限（对照服务端登记表解析过的）。 */
export type ActorInfo = { id: number; memberId: number | null; perms: ReadonlySet<string> }

/**
 * 操作人管不了这个账号的原因（iam.manageableUser 的防提权部分）；能管时为 null。
 * 账号有授权组件而操作人看不了全部流水，也算「权限比你多」。
 */
export function manageProblem(
  target: Pick<AdminUser, 'permissions' | 'member_id' | 'component_ids'>,
  actor: ActorInfo,
  registry: readonly PermissionNodeInfo[],
): string | null {
  const keys = registry.map((n) => n.key)
  const gaps = coverageGaps(actor.perms, actor.memberId, new Set(target.permissions), target.member_id, keys)
  if (gaps.missing.length > 0) return `超出你的权限：${labelsOf(registry, gaps.missing)}`
  if (gaps.ownConflicts.length > 0) return `指向另一位成员：${labelsOf(registry, gaps.ownConflicts)}`
  if (target.component_ids.length > 0 && !actor.perms.has('income.view.all')) return '有授权组件，需要「查看全部流水」'
  return null
}

export type RoleEditability = {
  /** 能改名称和说明。 */
  meta: boolean
  /** 能改权限写法。 */
  nodes: boolean
  /** 能删除。 */
  remove: boolean
  /** 为什么不能（按严重程度），给人看。 */
  reasons: string[]
}

/**
 * 当前的人能对这个角色做什么。holders 为 null 表示不知道持有者是谁（没有 admin.users 读不到账号列表），
 * 这时持有者那一条交给服务端判断。
 */
export function roleEditability(
  role: AdminRole,
  actor: ActorInfo,
  canManageRoles: boolean,
  holders: readonly AdminUser[] | null,
  registry: readonly PermissionNodeInfo[],
): RoleEditability {
  if (role.is_system) {
    return { meta: false, nodes: false, remove: false, reasons: ['系统角色'] }
  }
  if (!canManageRoles) return { meta: false, nodes: false, remove: false, reasons: ['无管理角色权限'] }
  const stronger = (holders ?? []).filter((h) => manageProblem(h, actor, registry) !== null)
  if (stronger.length > 0) {
    const names = stronger.map((h) => `「${h.display_name}」`).join('、')
    return { meta: false, nodes: false, remove: false, reasons: [`持有者权限比你多：${names}`] }
  }
  const missing = role.permissions.filter((k) => !actor.perms.has(k))
  if (missing.length > 0) {
    return {
      meta: true,
      nodes: false,
      remove: true,
      reasons: [`超出你的权限：${labelsOf(registry, missing)}`],
    }
  }
  return { meta: true, nodes: true, remove: true, reasons: [] }
}

/** 角色的一句话摘要：全部权限，或 N 项（其中 M 项要双因素身份认证）。 */
export function roleSummary(role: Pick<AdminRole, 'nodes' | 'permissions'>, registry: readonly PermissionNodeInfo[]): string {
  if (role.permissions.length === registry.length && registry.length > 0) return '全部权限'
  if (role.permissions.length === 0) return role.nodes.length === 0 ? '无权限' : '仅否定写法'
  const privileged = role.permissions.filter((k) => privilegedKeys(registry).has(k)).length
  return privileged > 0 ? `${role.permissions.length} 项 · 要双因素认证 ${privileged}` : `${role.permissions.length} 项`
}

// ───────────────────────── 角色表的排序 ─────────────────────────

export type RoleSortKey = 'name' | 'key' | 'description' | 'permissions' | 'holders'

export const ROLE_COLUMNS = { name: 'asc', key: 'asc', description: 'asc', permissions: 'desc', holders: 'desc' } as const

/** 角色一行的值：权限按实际有几项（「全部权限」是全部的项数）；没有说明的是空值。 */
export function roleSortValue(role: AdminRole, key: RoleSortKey): string | number | null {
  switch (key) {
    case 'name':
      return role.display_name
    case 'key':
      return role.name
    case 'description':
      return role.description || null
    case 'permissions':
      return role.permissions.length
    case 'holders':
      return role.user_count
  }
}
