/*
 * 权限节点与"一组写法实际放行了什么"的解析，规则与 internal/perm/perm.go 一致：
 *
 *   payments.manage        单个节点
 *   payments.*  /  *       通配（按整段匹配：payments.* 不匹配 paymentsx.view）
 *   -payments.view.all     否定，优先级高于任何授予，与先后顺序无关
 *
 * 结果总是对照下面的登记表来算，所以只含已知节点；以 .own / .all 结尾的是数据范围，
 * 有 .all 时自动带出 .own，除非 .own 被明确否定。
 *
 * 前端只用它决定显示什么（导航、按钮、页面入口），真正的权限判断在服务端。
 * 本文件没有运行时依赖，node --test 可以直接加载。
 */

/**
 * 登记表：节点名与 Go 的 perm.registry 完全一致，顺序也一致（后端增删节点时这里跟着改）。
 */
export const PERMISSION_NODES = [
  'balance.view.own',
  'balance.view.all',
  'payments.view.own',
  'payments.view.all',
  'payments.manage',
  'income.view.own',
  'income.view.all',
  'income.manage',
  'members.view',
  'members.manage',
  'items.view',
  'items.manage',
  'uploads.submit',
  'uploads.view.own',
  'uploads.view.all',
  'uploads.review',
  'works.operate',
  'promotions.view',
  'promotions.materials.own',
  'promotions.materials.all',
  'promotions.apply',
  'promotions.schedule',
  'sync.manage',
  'settings.netease',
  'settings.notify',
  'settings.brand',
  'admin.users',
  'admin.roles',
  'admin.audit',
] as const

export type PermissionNode = (typeof PERMISSION_NODES)[number]

/** 同时有 .own 和 .all 两档的节点族。 */
export type ScopedFamily = 'balance.view' | 'income.view' | 'payments.view' | 'promotions.materials' | 'uploads.view'

/** 数据范围：all 看所有成员的，own 只看账号绑定的那位成员的，none 完全不能看。 */
export type Scope = 'all' | 'own' | 'none'

const FAMILIES: readonly ScopedFamily[] = ['balance.view', 'income.view', 'payments.view', 'promotions.materials', 'uploads.view']

/** 不带 - 的写法 pattern 是否匹配节点 node。 */
function matches(pattern: string, node: string): boolean {
  if (pattern === '*') return true
  if (pattern.endsWith('.*')) {
    // 保留末尾的点再比前缀：payments.* 不应匹配到 paymentsx.view。
    return node.startsWith(pattern.slice(0, -1))
  }
  return pattern === node
}

/**
 * 算出一组写法实际放行的节点。写法不必事先校验：格式不对或匹配不到任何节点的会被忽略。
 * 服务端返回的已经是解析后的节点名，再解析一遍结果不变，所以两种输入都可以直接传进来。
 */
export function resolvePermissions(patterns: readonly string[]): ReadonlySet<PermissionNode> {
  const granted = new Set<PermissionNode>()
  const denied = new Set<PermissionNode>()
  for (const raw of patterns) {
    const negated = raw.startsWith('-')
    const body = negated ? raw.slice(1) : raw
    for (const node of PERMISSION_NODES) {
      if (matches(body, node)) (negated ? denied : granted).add(node)
    }
  }
  const effective = new Set<PermissionNode>()
  for (const node of granted) if (!denied.has(node)) effective.add(node)
  // 能看所有人的自然也能看自己的；放在否定之后，并且仍然尊重对 .own 的否定。
  for (const family of FAMILIES) {
    const own = `${family}.own` as const
    const all = `${family}.all` as const
    if (effective.has(all) && !denied.has(own)) effective.add(own)
  }
  return effective
}

/** 一个账号的生效权限。值不可变。 */
export type Permissions = {
  readonly nodes: ReadonlySet<PermissionNode>
  has(node: PermissionNode): boolean
  hasAny(...nodes: PermissionNode[]): boolean
  hasAll(...nodes: PermissionNode[]): boolean
  /** 在某个节点族上的数据范围，例如 scope('payments.view')。 */
  scope(family: ScopedFamily): Scope
}

export function makePermissions(patterns: readonly string[]): Permissions {
  const nodes = resolvePermissions(patterns)
  const has = (node: PermissionNode) => nodes.has(node)
  return {
    nodes,
    has,
    hasAny: (...list) => list.some(has),
    hasAll: (...list) => list.every(has),
    scope: (family) => {
      if (has(`${family}.all` as const)) return 'all'
      if (has(`${family}.own` as const)) return 'own'
      return 'none'
    },
  }
}

// ───────────────────────── 按服务端的登记表解析（账号与角色管理用）─────────────────────────
/*
 * 上面的函数对照前端自己的登记表，给导航和按钮用。
 * 账号与角色管理要和服务端算得一模一样（谁能授予什么、保存后账号实际有什么），
 * 所以下面这几个函数对照传进来的登记表（GET /api/auth/permission-nodes 的 key）计算，规则仍与 Go 的 perm 包相同。
 */

/** 不带 - 的写法是否匹配节点（通配按整段匹配）。 */
export function patternMatches(pattern: string, node: string): boolean {
  return matches(pattern, node)
}

/** 写法的形状（Go 的 patternRe）：单个节点、结尾的 .*、单独一个 *，前面可以加 - 表示否定。 */
const PATTERN_RE = /^-?(\*|[a-z_]+(\.[a-z_]+)*(\.\*)?)$/

/** .own 按账号（自己建的）、不按绑定的成员的节点族（Go 的 perm.byAccount）：uploads.view.own 是「查看自己的提交」。 */
export const BY_ACCOUNT: ReadonlySet<string> = new Set(['uploads.view'])

/** 同时有 .own 和 .all 两档的节点族（如 payments.view），由登记表推出。 */
export function scopedFamiliesOf(keys: readonly string[]): string[] {
  const all = new Set(keys)
  return keys
    .filter((k) => k.endsWith('.own') && all.has(`${k.slice(0, -'.own'.length)}.all`))
    .map((k) => k.slice(0, -'.own'.length))
}

/** 一组写法对照登记表 keys 实际放行的节点（Go 的 perm.Resolve）。格式不对、匹配不到的写法被忽略。 */
export function resolveWith(patterns: readonly string[], keys: readonly string[]): Set<string> {
  const granted = new Set<string>()
  const denied = new Set<string>()
  for (const raw of patterns) {
    const negated = raw.startsWith('-')
    const body = negated ? raw.slice(1) : raw
    for (const key of keys) if (matches(body, key)) (negated ? denied : granted).add(key)
  }
  const effective = new Set<string>()
  for (const key of granted) if (!denied.has(key)) effective.add(key)
  for (const family of scopedFamiliesOf(keys)) {
    if (effective.has(`${family}.all`) && !denied.has(`${family}.own`)) effective.add(`${family}.own`)
  }
  return effective
}

/**
 * 校验管理员填写的一条写法（Go 的 perm.Normalize，文案也相同）：去掉首尾空白，格式要对，
 * 还要至少匹配一个已知节点——拼错的写法存进去什么都不放行，管理员却会以为已经生效。
 */
export function normalizePattern(raw: string, keys: readonly string[]): { ok: true; pattern: string } | { ok: false; error: string } {
  const pattern = raw.trim()
  if (!PATTERN_RE.test(pattern)) return { ok: false, error: `权限节点格式不对：${raw}` }
  const body = pattern.startsWith('-') ? pattern.slice(1) : pattern
  if (!keys.some((key) => matches(body, key))) return { ok: false, error: `没有匹配任何已知权限的节点：${raw}` }
  return { ok: true, pattern }
}

/**
 * actor 覆盖不了 target 的地方（Go 的 perm.Covers 拆开来说）：
 * - missing：target 有而 actor 没有的节点；
 * - ownConflicts：target 在这些节点族上只有 .own、绑定的成员和 actor 的不同，而 actor 自己也只有 .own
 *   （.own 通向的是账号绑定的那位成员的数据，只能看自己的人不能让别人去看另一位成员的）。按账号的 .own（BY_ACCOUNT）不比。
 * 两项都为空才算覆盖。member 为 null 表示没绑定成员。
 */
export function coverageGaps(
  actor: ReadonlySet<string>,
  actorMember: number | null,
  target: ReadonlySet<string>,
  targetMember: number | null,
  keys: readonly string[],
): { missing: string[]; ownConflicts: string[] } {
  const missing = keys.filter((key) => target.has(key) && !actor.has(key))
  const ownConflicts: string[] = []
  if (missing.length === 0 && targetMember !== null) {
    for (const family of scopedFamiliesOf(keys)) {
      if (BY_ACCOUNT.has(family) || target.has(`${family}.all`) || !target.has(`${family}.own`)) continue
      if (!actor.has(`${family}.all`) && actorMember !== targetMember) ownConflicts.push(`${family}.own`)
    }
  }
  return { missing, ownConflicts }
}

/** actor 是否已经能看到、做到 target 的一切（Go 的 perm.Covers）。 */
export function coversWith(
  actor: ReadonlySet<string>,
  actorMember: number | null,
  target: ReadonlySet<string>,
  targetMember: number | null,
  keys: readonly string[],
): boolean {
  const gaps = coverageGaps(actor, actorMember, target, targetMember, keys)
  return gaps.missing.length === 0 && gaps.ownConflicts.length === 0
}
