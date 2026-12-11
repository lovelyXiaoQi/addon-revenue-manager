/*
 * 访问令牌的写法（设置 · 工具、账号管理、审计页共用）：范围、状态、吊销原因的叫法，本人够得着哪些范围，权限被撤了的范围，
 * 有效的个数，新建时名称的检查，服务端错误落在哪一格。不涉及 React，node --test 可以直接加载。
 */
import type { AccessToken, TokenLifetime, TokenRevokeReason, TokenScope, TokenStatus } from '@/types/auth'

/** 每人同时最多几个有效的（iam.MaxActiveTokens）。 */
export const MAX_ACTIVE_TOKENS = 5

export const TOKEN_LIFETIMES: readonly TokenLifetime[] = [7, 30, 90]

export const DEFAULT_LIFETIME: TokenLifetime = 30

/** 名称最多几个字（iam.maxTokenName）。 */
export const MAX_TOKEN_NAME = 60

/** 范围的叫法（同 iam 的 tokenScopes）。 */
export const SCOPE_LABEL: Record<TokenScope, string> = { 'uploads.read': '查看提交', 'uploads.write': '准备和提交上传', 'income.read': '查询流水' }

/** 上传的两个范围（准备和提交上传含查看提交：新建时二选一或不选）。 */
export type UploadScope = Extract<TokenScope, 'uploads.read' | 'uploads.write'>

export const isUploadScope = (s: TokenScope): s is UploadScope => s === 'uploads.read' || s === 'uploads.write'

export const STATUS_TAG: Record<TokenStatus, { tone: 'ok' | 'neutral'; label: string }> = {
  active: { tone: 'ok', label: '有效' },
  expired: { tone: 'neutral', label: '已过期' },
  revoked: { tone: 'neutral', label: '已吊销' },
}

/** 吊销的原因（短词）；后端以后加的原样显示。 */
export const REVOKE_REASON: Record<TokenRevokeReason, string> = {
  self: '本人吊销',
  admin: '管理员吊销',
  password_changed: '改密码',
  password_reset: '重置密码',
  totp_reset: '重置双因素身份认证',
  totp_disabled: '停用双因素身份认证',
  forced_logout: '强制退出',
  user_disabled: '账号停用',
}

export const reasonText = (reason: string | null): string => (reason === null ? '' : (REVOKE_REASON[reason as TokenRevokeReason] ?? reason))

/**
 * 本人此刻够得着的范围，准备和提交上传在前（同 iam 的规则：准备和提交上传要 uploads.submit；查看提交要 uploads.submit 或 uploads.view.own；
 * 查询流水要 income.view.own 或 income.view.all）。
 */
export function creatableScopes(perms: { has: (node: 'uploads.submit') => boolean; scope: (family: 'uploads.view' | 'income.view') => 'all' | 'own' | 'none' }): TokenScope[] {
  const out: TokenScope[] = perms.has('uploads.submit') ? ['uploads.write', 'uploads.read'] : perms.scope('uploads.view') === 'none' ? [] : ['uploads.read']
  if (perms.scope('income.view') !== 'none') out.push('income.read')
  return out
}

/** 新建时要发的范围：上传的那一个（没选时没有）加上查询流水；一项都没有时空数组（不能建）。先后同后端存的。 */
export function createScopes(upload: UploadScope | null, income: boolean): TokenScope[] {
  return [...(upload ? [upload] : []), ...(income ? (['income.read'] as const) : [])]
}

export const activeCount = (list: readonly Pick<AccessToken, 'status'>[]) => list.filter((t) => t.status === 'active').length

/** 一个范围包含的别的范围（同 tokenScopes 的 Implies）。 */
const IMPLIES: Partial<Record<TokenScope, readonly TokenScope[]>> = { 'uploads.write': ['uploads.read'] }

/** 范围一格的每一项：声明的范围，有效的令牌里此刻够不着的标 lost；声明的被撤了、被包含的还在时补上那一项（implied）。 */
export type ScopeItem = { scope: TokenScope; label: string; lost: boolean; implied: boolean }

export function scopeItems(t: Pick<AccessToken, 'scopes' | 'effective_scopes' | 'status'>): ScopeItem[] {
  const items: ScopeItem[] = t.scopes.map((scope) => ({ scope, label: SCOPE_LABEL[scope] ?? scope, lost: t.status === 'active' && !t.effective_scopes.includes(scope), implied: false }))
  if (t.status === 'active') {
    for (const scope of t.effective_scopes) {
      // 只补被撤了的那一项所包含的（准备和提交上传被撤了、查看提交还在）
      const fromLost = items.some((i) => i.lost && (IMPLIES[i.scope] ?? []).includes(scope))
      if (!t.scopes.includes(scope) && fromLost && !items.some((i) => i.scope === scope)) items.push({ scope, label: SCOPE_LABEL[scope] ?? scope, lost: false, implied: true })
    }
  }
  return items
}

/** 「名称（arris_pat_xxxxxxxx…）」：审计页、确认框里认出是哪一个。 */
export const tokenLabel = (name: string, prefix: string) => `${name}（${prefix}…）`

function invisible(ch: string): boolean {
  const c = ch.codePointAt(0) ?? 0
  return c < 0x20 || (c >= 0x7f && c <= 0x9f) || (c >= 0x200b && c <= 0x200f) || (c >= 0x2028 && c <= 0x202e) || c === 0xfeff
}

/** 名称：去掉首尾空白后 1–60 个字、没有控制字符；不对时给一句。 */
export function checkTokenName(raw: string): string | null {
  const name = raw.trim()
  const n = [...name].length
  if (n === 0) return '请填名称'
  if (n > MAX_TOKEN_NAME) return `最多 ${MAX_TOKEN_NAME} 个字`
  if ([...name].some(invisible)) return '不能有控制字符'
  return null
}

/** 新建时服务端的错误落在哪：名称、范围、有效期那一格，去启用双因素身份认证，或者整个表单一行。 */
export type CreateErrorTarget = 'name' | 'scope' | 'expiry' | 'totp' | 'form'

export function createErrorTarget(code: string): CreateErrorTarget {
  switch (code) {
    case 'bad_token_name':
      return 'name'
    case 'bad_scopes':
    case 'forbidden':
      return 'scope'
    case 'bad_expiry':
      return 'expiry'
    case 'totp_not_enabled':
      return 'totp'
    default:
      return 'form'
  }
}

// ───────────────────────── 令牌表的排序 ─────────────────────────

export type TokenSortKey = 'name' | 'scopes' | 'created' | 'expires' | 'used' | 'status'

/** 令牌表能排的列；账号详情里的窄表（compact）没有「建于」。 */
export function tokenColumns(compact: boolean) {
  return {
    name: 'asc',
    scopes: 'asc',
    ...(compact ? {} : { created: 'desc' }),
    expires: 'desc',
    used: 'desc',
    status: 'asc',
  } as const satisfies Partial<Record<TokenSortKey, 'asc' | 'desc'>>
}

/** 状态的先后：有效的在前，已过期、已吊销在后。 */
const STATUS_RANK: Record<TokenStatus, number> = { active: 0, expired: 1, revoked: 2 }

/** 令牌一行的值：范围按显示的名字（「、」连起来）；从没用过的最近使用是空值。 */
export function tokenSortValue(t: AccessToken, key: TokenSortKey): string | number | null {
  switch (key) {
    case 'name':
      return t.name
    case 'scopes':
      return scopeItems(t)
        .map((i) => i.label)
        .join('、')
    case 'created':
      return t.created_at
    case 'expires':
      return t.expires_at
    case 'used':
      return t.last_used_at
    case 'status':
      return STATUS_RANK[t.status]
  }
}
